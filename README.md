# S3 Bucket Browser

<p align="center"><img src="build/icon.svg" width="120" alt="S3 Bucket Browser" /></p>

**A unified desktop browser and CLI with Windows File Explorer and a WinSCP inspired interface for managing S3‑compatible cloud storages and remote file servers, offering comprehensive supporting S3 buckets/objects, SFTP/SCP, FTP/FTPS, WebDAV, and local folders, with robust versioning, bucket administration, and security, and cross‑storage migration capabilities.**

> **Status: beta — current pre-release 0.3.0-beta.4 (the 0.4.0-beta line, which drops the CLI command set and makes the terminal UI the first-class command-line face, is in progress; every release was renumbered to 0.x on 2026-12-20).** The project is in its Beta phase: core functionality is operational, but some features may exhibit partial functionality. 0.2 added a unified data-source hierarchy, OS clipboard/drag interop, credential import and a unified versioned-delete flow; 0.3 makes every data source exactly one root (an S3 source is one bucket — legacy accounts split automatically), adds a floating Search window across every source, engine-level transfer cycle guards, folder sizes in every view, guarded in-place editing (F4 / `s3b edit`), transfers that pause and resume mid-flight under a speed limiter, a Synchronize face that keeps any two sides a standing mirror, a dashboard-style admin panel, a nine-check connection doctor, an in-app viewer with gallery, an installer that asks all-users or per-user (plus `s3b setup` self-install on every OS), and fifteen languages — see the [CHANGELOG](CHANGELOG.md).

## Key Features of S3 Bucket Browser(s3b)

### ✔ Cross‑platform
- **Windows, Linux, macOS** — native desktop app  
- **Browser‑driven mode** — optional windowless UI accessible from any OS

### ✔ A full terminal UI — `s3b tui`
- **The whole browser in any modern terminal** — same sources, same engine; over SSH too, mouse included
- **No WebView, no extra dependencies** — pure-ANSI rendering shipped in every CLI build; the CLI-only build opens it on bare `s3b`

### ✔ Source‑available
- **PolyForm Internal Use** license  
- Transparent codebase, no proprietary lock‑in

### ✔ True Windows‑Explorer semantics
- Multi‑select: **Ctrl/Shift**, **Ctrl+A**, **Ctrl+I**, marquee selection  
- Type‑to‑jump, drag & drop everywhere  
- Context menus, breadcrumbs, folder tree  
- Sortable details grid with pickable, resizable, reorderable columns  
- Dual‑pane with any source on either side — S3, remote or local — and directory compare  
- Keyboard‑first operation (**F1** shows the full map)  
- Guarded exit: never drops running transfers or unsaved profile work  

### ✔ Edit in place, guarded
- **F4** opens any file the panes seat — S3, remote or local — in your editor  
- Every save uploads automatically, pushed under a lost-update guard  
- A remote that moved underneath you refuses honestly (Push anyway / Reload decide it)  
- CLI twin: `s3b edit s3://bucket/key` (with `--force` and `--editor CMD`)

### ✔ Every source in one app
- **S3‑compatible:** AWS, MinIO, Wasabi, Cloudflare R2, Backblaze B2, DigitalOcean Spaces, IBM COS, Hetzner, Ceph, Dell ECS, StorageGRID  
- **Remote servers:** SFTP/SCP, FTP/FTPS, WebDAV/WebDAVs  
- **Local folders**  
- Every source is exactly one root — an S3 source is one bucket (**New bucket…** creates the bucket and its data source in one step; legacy account-wide sources split automatically)  
- All color‑coded in one sidebar  
- Same UI and same CLI (`NAME://` URIs)

### ✔ A second window when you want one
- **File → New window** (Ctrl+N) or `s3b --new-instance` opens another full window beside the first, each on its own browser profile  
- A profile file open in one window is refused in another — two windows never edit the same container  
- One OS file/folder dialog per window: a second picker waits until the first closes — and every picker opens centered on the app and stays above it  
- Shared logs serialize: windows appending to one events.jsonl / transfers.log take turns through a lock file — never interleaved lines, never a blocked app  
- Without the verb, a second launch still just raises the running app

### ✔ Deep search, one window
- **Ctrl+Shift+F** — floating Search window (or tear it out as a native OS window)  
- Filters: name/glob, kind, size, age, extension, path  
- **All sources at once** or scoped to one folder — each source searched inside its own boundary  
- Source column with type badges on multi-origin runs; double-click jumps to the hit  
- Cancelable; results stream in page by page

### ✔ Migration across storage types
- Any‑to‑any transfers: drag rows between sources, panes, or the tree  
- CLI: `s3b cp s3://bucket/ sftp://dst/ -r`  
- Same‑source S3 copies run **server‑side**  
- Cross‑source copies stream through one transfer manager  
- Conflict pre‑checks, throttling, resumable operations
- **Engine-level cycle guard** — a destination inside the source's own subtree is refused before a byte moves  

### ✔ Transfers you can hold and point
- Pause and resume any job mid-flight — a pause may cost time, never bytes  
- Per-transfer speed limiter, set while the job runs  
- The manager shows every job's phase, progress and verdict; landed bytes verify  
- OS drag-out of rows to anywhere, and OS clipboard interop in both directions

### ✔ Synchronize any two sides
- One dialog keeps any two sides a standing mirror — local↔S3, S3↔S3, a remote server anywhere in the pair  
- The same predicate the CLI's `s3b sync` rides: missing or size-differing files copied, deletes an explicit opt-in  
- Preview first; the runs ride the existing gated transfers

### ✔ S3 versioning done right
- Per‑object timelines with restore‑as‑latest  
- Text diffs for versioned text objects  
- One‑click undo delete for markers  
- Three‑way Delete Window: marker / keep‑current / permanent  
- Version‑ and marker‑count badges  
- Folder‑level version overviews  
- Bulk purge of noncurrent versions  
- Force‑empty versioned buckets  

### ✔ Full bucket administration
- The admin panel seats every knob: policy (with JSON validation), CORS, lifecycle, encryption, public-access block, object lock, website, tags  
- A dashboard Overview with door-cards for the state of each — click through to the page that changes it  
- The versioning switch lives on Versions, beside its cleanup tools (purge, force-empty)

### ✔ Connection doctor
- Nine checks: DNS → TCP → TLS → clock skew → auth → policy/ACL → bucket access → credential identity → opt-in write round-trip  
- Plain-language remediation for every failure (`s3b doctor`, or Doctor… on the tree row)  
- Reports copy to the clipboard as JSON; masked keys never leak the credential

### ✔ Import your credentials
- AWS shared files (`~/.aws/credentials`, `~/.aws/config`)  
  - `endpoint_url` → auto‑mapped to MinIO/R2/Wasabi/etc.  
- rclone, JSON, `.env`, encrypted `.s3bprofile` containers  
- KMS/secrets services: Vault, AWS Secrets Manager, Azure Key Vault, GCP  
- Fully custom HTTP endpoints  
- Live bucket‑count test before saving

### ✔ Savable encrypted profiles
- **Ctrl+S** saves the entire workspace  
- All sources + connections stored in one encrypted `.s3bprofile`  
- **scrypt + AES‑256‑GCM**  
- Reopen, keep, or share securely

### ✔ Security
- Secrets stored in OS keyring:  
  - Windows Credential Manager  
  - macOS Keychain  
  - Linux SecretService  
- Secrets masked everywhere, never logged  
- Optional **Secure Storage** mode:  
  - Seals the entire store in an AES‑256‑GCM envelope  
  - Hardens temp workspaces  
- **Zero telemetry**  
- See `docs/security.md`

### ✔ Fast at scale
- Streaming page‑by‑page listings (Go holds one page at a time)  
- Seamless sliding window on every content view — first rows land while the first page still streams, further windows seat themselves as you scroll, and no "show more" control exists anywhere  
- Virtualized rendering — a ~30-row DOM pool and a bounded heap however much the view holds  
- Cancelable deep search  
- Any single content view holds toward **100‑million‑object buckets** without a stall (validated interactive at 110,000 held rows)
- Folder sizes fill in lazily in every view (cached usage walks)  
- The sidebar tree windows itself over ten-thousand-row sources — the keyboard never names a row no reader could see

### ✔ Yours to tune
- Fifteen languages, switchable in-app  
- Dark and light themes, high-contrast and forced-colors support  
- First-run onboarding and a first-launch license gate

*One binary, two faces: run `s3b` with no arguments for the GUI, with arguments for the CLI — same engine, full parity.*

## Why another S3 browser?

Because none of the existing ones do it all:

| Feature | S3 Bucket Browser | S3 Browser (CS) | Cyberduck | MSP360 | AWS Console |
|--------|--------------------|-----------------|-----------|--------|-------------|
| **Windows support** | ✔️ Yes | ✔️ Yes | ✔️ Yes | ✔️ Yes | ❌ No |
| **Linux support** | ✔️ Yes | ❌ No | ✔️ Yes | ❌ No | ❌ No |
| **Mac support** | ✔️ Yes | ❌ No | ✔️ Yes | ❌ No | ❌ No |
| **Browser support** | ✔️ Yes | ❌ No | ❌ No | ❌ No | ✔️ Yes |
| **Source-available** | ✔️ PolyForm | ❌ No | GPL | ❌ No | – |
| **Explorer-style multi-select, drag & drop** | ✔️ Full | ◑ Partial | ◑ Partial | ◑ Partial | ❌ No |
| **Versioning management** | ✔️ First-class | ◑ Partial | ◑ Partial | ◑ Partial | ❌ Clunky |
| **GUI + CLI in one binary** | ✔️ Yes | ❌ No | ❌ Separate | ❌ No | – |
| **Remote file servers (SFTP/FTP/WebDAV)** | ✔️ Yes | ❌ No | ✔️ Yes | ❌ No | ❌ No |
| **Provider-quirk awareness** | ✔️ Full | ◑ Minimal | ◑ Profiles | ◑ Minimal | AWS only |
| **Connection doctor** | ✔️ Yes | ❌ No | ❌ No | ❌ No | ❌ No |
| **Telemetry** | None | Unknown | ✔️ Yes | ✔️ Yes | ✔️ Yes |

Legend: ✔️ full support · ◑ partial · ❌ none.

See [docs/comparison.md](docs/comparison.md) for the full landscape and gap analysis.

## Supported operating systems & requirements

One binary per platform carries the GUI and the CLI together (`s3b` with no
arguments opens the desktop app; with arguments it is the CLI).

| Platform | Builds | Webview / runtime needed |
|---|---|---|
| **Windows 10/11** | amd64, arm64 | Microsoft Edge WebView2 (preinstalled on current Windows 10/11; a machine without it needs the free Evergreen runtime from Microsoft first) |
| **macOS 13+ (source build)** | arm64, amd64, universal | System WebKit; local execution verified on macOS 15.2 / arm64 |
| **Linux desktop** | amd64, arm64 | GTK3 + WebKitGTK 4.1 (what Ubuntu 24.04+, Mint and current Fedora ship) |
| **Linux servers (headless CLI)** | amd64, arm64 | none — the `-tags s3b_headless` build is a pure-Go CLI with no GUI libraries |
| **Any OS, browser-driven** | `-tags server` | none on the host — the same stack runs windowless and serves the UI over HTTP |

- Some operating system versions especially **beta** or **pre‑release** builds may still exhibit compatibility issues.  
- The application is primarily developed and tested in **Windows environments**.  
- Verification focuses on **application functionality**, not full OS‑level compatibility across all distributions.

**macOS: local source builds.** The release workflow does not currently
produce macOS artifacts. See the tested local build recipe in
[Build from source → macOS](docs/build.md#macos-13-intel-or-apple-silicon)
and the [local verification notes](docs/macos-build.md).

- **To run**: the portable editions need no install and no admin rights —
  releases ship a Windows NSIS installer that asks who it is for — all
  users of the computer (elevated, Program Files) or the current user only
  (no admin, per-user directories; silent deploys keep the pre-choice
  behavior with `/S /ALLUSERS` or pick explicitly with `/S /CURRENTUSER`) —
  plus a portable zip (Windows), and tarballs plus portable tarballs (Linux). Secrets use the OS keychain (Windows
  Credential Manager, macOS Keychain, Linux SecretService); keyring-less
  hosts fall back to a `0600` file.
- **To build from source**: Go **1.26+**, git and the platform compiler/libraries — the frontend is
  vanilla JS/CSS embedded via `go:embed` (no npm install, no bundler).
  Linux GUI builds additionally need `libgtk-3-dev` and
  `libwebkit2gtk-4.1-dev`. Per-OS recipes for every flavor — desktop
  GUI, headless CLI, browser-driven — live in
  [Build from source](docs/build.md);
  developer workflows live in [CONTRIBUTING.md](CONTRIBUTING.md).

## Install

Prebuilt artifacts are attached to every [`v*` release](https://github.com/MikkoP88/s3-bucket-browser/releases): a Windows NSIS installer (`s3b-setup-x.y.z.exe`, asks all-users or per-user on its first page, registers an App Paths entry so Win+R `s3b` works without touching PATH), and standalone zips/tarballs for Windows and Linux (amd64 and arm64) — all checksummed in `SHA256SUMS`, with a dependency report and SBOM (SPDX-JSON) per release (see [docs/security.md](docs/security.md)). Or [build from source](docs/build.md). The CLI also installs and uninstalls itself on every OS — `s3b setup install --user` (or `--system`), `s3b setup status`, `s3b setup uninstall`, all with `--json`; releases stamp the version into `s3b version`.

## Documentation

- **[GUI usage guide](docs/usage.md)** — the full walkthrough with screenshots (same content as the in-app guide)
- **[Terminal face guide](docs/tui.md)** — `s3b tui`: the whole browser in any terminal, built on the service the GUI binds — how it works, its keys and commands, how it is tested
- **[CLI quickstart](docs/cli-quickstart.md)** — connect, browse, transfer and the safety ladder, one guided page
- **[CLI reference](docs/cli.md)** — every command, generated from the cobra tree
- **[Build from source](docs/build.md)** — every flavor: Windows, Linux, macOS, headless CLI, browser-driven
- **[Server mode guide](docs/server.md)** — the app windowless, served over HTTP: run it, reach it from a browser tab, expose it safely, keep it running as a service
- **[Security model](docs/security.md)** — keyring, Secure Storage, safety ladder, supply chain
- **[Code signing guide](docs/signing.md)** — what to acquire for Authenticode, notarization and checksums, and where each plugs into the release
- **[Verification reports](docs/verification/)** — per-release evidence: the build, the OS, and the full action-verification matrix behind every tag
- **[Competitive comparison](docs/comparison.md)** — the S3-browser landscape, fact-checked
- **[CHANGELOG](CHANGELOG.md)** · **[CONTRIBUTING](CONTRIBUTING.md)** · **[Portable edition](README-portable.md)**

## Screenshots of S3 Bucket Browser(s3b)

![Main window](docs/screenshots/main-view.png)

More screenshots:

| | |
|---|---|
| ![Data sources](docs/screenshots/sources-tree.png) | ![Dual pane compare](docs/screenshots/dual-pane-compare.png) |
| ![Search window](docs/screenshots/search.png) | ![Transfer manager](docs/screenshots/transfers.png) |
| ![Versions](docs/screenshots/versions.png) | ![Delete window](docs/screenshots/delete-window.png) |
| ![Admin panel](docs/screenshots/admin-panel.png) | ![Connection doctor](docs/screenshots/doctor.png) |
| ![New bucket — bucket and data source in one step](docs/screenshots/new-bucket.png) | ![Credential import](docs/screenshots/import-credentials.png) |
| ![Edit in place](docs/screenshots/editor.png) | ![Synchronize](docs/screenshots/sync.png) |
| ![Viewer](docs/screenshots/viewer.png) | ![Dark theme](docs/screenshots/dark-theme.png) |

The full tour with screenshots lives in the **[GUI usage guide](docs/usage.md)**; the app carries the same guide (Help → User guide, F1).

## Relationship to s3-bucket-tester

This project builds on [s3-bucket-tester](https://github.com/MikkoP88/s3-bucket-tester) (MIT): its provider capability matrix, S3 diagnostics (DNS/TCP/TLS/auth/policy checks), SigV4 signing knowledge and error-remediation catalog are ported into this codebase with attribution. The upstream repository is treated as read-only source.

## License

[PolyForm Internal Use License 1.0.0](LICENSE) © 2026 Mikko Pesonen (MikkoP88) — source-available, with an Additional Use Grant. In short:

- **Allowed**: any person or company using, modifying and running the tool for their own operations — explicitly including buckets that back the company's own apps, websites and SaaS services offered to end customers.
- **Not allowed**: using the tool to operate storage that is offered or provisioned to others as a bucket/storage service (a storage provider's tenant/customer buckets), and redistributing the software.
- Versions up to and including v0.1.0 (published as v1.0.0, before the 2026-12-20 renumbering to 0.x) were released under MIT and remain MIT for their recipients. Third-party dependencies keep their own permissive licenses (MIT/Apache-2.0), unaffected by this change.
