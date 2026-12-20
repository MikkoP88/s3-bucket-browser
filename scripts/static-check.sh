#!/usr/bin/env bash
# static-check.sh — the build-level half of the terminal face's zero-
# dependency contract (internal/tui/nodeps_test.go holds the source
# level). The `s3b` binary must run in CLI-only environments with
# nothing installed: every platform it ships on cross-builds with
# CGO_ENABLED=0 and -tags s3b_headless, the settings recorded in the
# binary say so, the Linux binaries are statically linked ELF (no
# interpreter, no libc), and — S3B_STATIC_SMOKE=1 on a host with docker
# — the Linux build boots and answers inside alpine and distroless/
# static (no libc, no shell, no D-Bus). CI runs it after the test step.
#
# Inputs:  S3B_STATIC_OUT      output directory (default: a temp dir)
#          S3B_STATIC_TARGETS  space-separated GOOS/GOARCH pairs
#          S3B_VERSION         version stamped into the binary
#          S3B_STATIC_SMOKE    1 = run the container smoke (needs docker)
#          S3B_SMOKE_PLATFORM  docker platform for the smoke (default linux/amd64)
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."
VERSION="${S3B_VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"
OUT="${S3B_STATIC_OUT:-$(mktemp -d)}"
TARGETS="${S3B_STATIC_TARGETS:-linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64}"
SMOKE_PLATFORM="${S3B_SMOKE_PLATFORM:-linux/amd64}"
LDFLAGS="-s -w -X main.version=${VERSION#v}"
mkdir -p "${OUT}"
fail=0

for target in ${TARGETS}; do
  os="${target%/*}"
  arch="${target#*/}"
  ext=""
  [ "${os}" = windows ] && ext=".exe"
  bin="${OUT}/s3b-${os}-${arch}${ext}"
  echo "==> ${os}/${arch}"
  CGO_ENABLED=0 GOOS="${os}" GOARCH="${arch}" go build -tags s3b_headless -trimpath \
    -ldflags "${LDFLAGS}" -o "${bin}" ./cmd/s3b

  # The settings recorded in the binary are the proof a later reader can
  # verify without this script: cgo off, the headless tag, the platform.
  settings="$(go version -m "${bin}")"
  for want in "CGO_ENABLED=0" "GOOS=${os}" "GOARCH=${arch}" "-tags=s3b_headless"; do
    if ! grep -q -- "build[[:space:]].*${want}" <<<"${settings}"; then
      echo "  FAIL: ${want} is not recorded in the build settings"
      fail=1
    fi
  done

  # Linux: statically linked — no program interpreter, nothing dynamic.
  if [ "${os}" = linux ]; then
    if command -v file >/dev/null 2>&1; then
      if ! file -b "${bin}" | grep -q "statically linked"; then
        echo "  FAIL: not statically linked: $(file -b "${bin}")"
        fail=1
      fi
    elif command -v readelf >/dev/null 2>&1; then
      if readelf -l "${bin}" | grep -q "INTERP"; then
        echo "  FAIL: carries a program interpreter (dynamically linked)"
        fail=1
      fi
    else
      echo "  SKIP: neither file nor readelf — static link not verified"
    fi
  fi
done

if [ "${fail}" -ne 0 ]; then
  echo "static-check: FAILED"
  exit 1
fi

if [ "${S3B_STATIC_SMOKE:-0}" != "1" ]; then
  echo "static-check: OK (${OUT}); set S3B_STATIC_SMOKE=1 for the container smoke"
  exit 0
fi

command -v docker >/dev/null 2>&1 || { echo "S3B_STATIC_SMOKE=1 but docker is not available"; exit 1; }
# The smoke always runs the Linux build of the smoke platform's arch.
case "${SMOKE_PLATFORM}" in
  linux/*) smoke_arch="${SMOKE_PLATFORM#*/}" ;;
  *) echo "S3B_SMOKE_PLATFORM must be linux/<arch>, got ${SMOKE_PLATFORM}"; exit 1 ;;
esac
# Docker Desktop on Windows needs a drive-letter mount path — and the
# MSYS path conversion must be off, or /dist inside the container
# becomes C:/Program Files/Git/dist on the host side of the argument.
# The whole output directory is mounted (single-file binds do not
# survive the Windows file sharing) and the binary is addressed inside.
mnt="${OUT}"
case "$(uname -s)" in MINGW*|MSYS*|CYGWIN*) mnt="$(cygpath -m "${OUT}")"; export MSYS_NO_PATHCONV=1 ;; esac
in_container="/dist/s3b-linux-${smoke_arch}"
# The smoke is one complete terminal session with no arguments — the
# form that survives the 0.4.0 command-surface change: a closed stdin
# is EOF at once, so the face boots, enters the alternate screen, draws,
# quits and restores the terminal, exit 0. (The `--version` line joins
# the smoke when the 0.4.0 flag exists; today the version verb is
# `s3b version`.)
for image in alpine:3.20 gcr.io/distroless/static:latest; do
  echo "==> smoke ${image}"
  out="$(docker run --rm --platform "${SMOKE_PLATFORM}" -e HOME=/tmp -e S3B_TUI_SIZE=80x24 \
    -v "${mnt}:/dist:ro" "${image}" "${in_container}" </dev/null)"
  for seq in $'\e[?1049h' $'\e[?1049l'; do
    if ! grep -q -F -- "${seq}" <<<"${out}"; then
      echo "  FAIL: the session did not ${seq:0:8} (alternate screen enter/restore)"
      fail=1
    fi
  done
  echo "  ok"
done
if [ "${fail}" -ne 0 ]; then
  echo "static-check: FAILED"
  exit 1
fi
echo "static-check: OK (${OUT})"
