package tui

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// The zero-dependency contract of the s3b terminal face: the binary
// runs in CLI-only environments with no dependencies — a static pure-Go
// build (no cgo, so no libc), no GUI runtime, no npm, and no external
// program REQUIRED to operate. These pins hold the contract at the
// source level; scripts/static-check.sh holds the build level (cross
// matrix, `go version -m`, alpine/distroless smoke).

// noDepsRoots are the packages whose transitive closure the contract
// covers. cmd/s3b joins the list in the CLI-drop round (it still links
// internal/cli today).
var noDepsRoots = []string{"./pkg/api", "./internal/tui"}

// crossTargets is the matrix scripts/static-check.sh builds. The source
// pins walk every one of them from whatever host runs the suite: a
// platform-specific dependency is only visible under its own GOOS
// (go-keyring reaches the macOS keychain through /usr/bin/security — a
// fact the Windows and Linux runs could not see).
var crossTargets = [][2]string{
	{"linux", "amd64"}, {"linux", "arm64"},
	{"darwin", "amd64"}, {"darwin", "arm64"},
	{"windows", "amd64"}, {"windows", "arm64"},
}

// execAllowList names every first-party file allowed to spawn or look
// up an external program — each an OPTIONAL integration that degrades
// honestly when the program is missing, never a prerequisite:
//
//	pkg/api/local.go         GUI conveniences: open file / open with / open
//	                         terminal / open in folder (explorer, open,
//	                         xdg-open, osascript …) — the TUI never calls
//	                         these verbs (they need a desktop).
//	pkg/api/openurl_other.go OpenURL on unix (open / xdg-open) — GUI-only.
//	pkg/api/instance.go     spawnInstance: the --new-instance second window.
//	internal/tui/editor.go  the edit verb's editor: $VISUAL, else $EDITOR,
//	                         else vi, run on the terminal handoff — only on
//	                         an explicit edit; a missing editor is an
//	                         honest error ("editor %q not found (set
//	                         $EDITOR)"), never a prerequisite.
var execAllowList = []string{
	"pkg/api/local.go",
	"pkg/api/openurl_other.go",
	"pkg/api/instance.go",
	"internal/tui/editor.go",
}

// execDepsAllowList names the third-party packages in the closure that
// may import os/exec, each with its optional-integration story:
//
//	github.com/godbus/dbus/v5                       the Secret Service keyring
//	                                               transport: without a session
//	                                               bus address it autolaunches
//	                                               dbus-launch — bounded by the
//	                                               keyring probe timeout, and a
//	                                               missing bus is the honest
//	                                               "keyring unavailable".
//	…/credentials/processcreds                    the AWS profile option
//	                                               credential_process — runs
//	                                               only a command the user
//	                                               configured in their own
//	                                               profile file.
//	github.com/zalando/go-keyring                 the OS keyring. Linux rides
//	                                               the Secret Service over
//	                                               godbus (above); macOS reaches
//	                                               the keychain through the
//	                                               system's own /usr/bin/security
//	                                               tool — an OS component, never
//	                                               a dependency to install, and
//	                                               when it is missing the bounded
//	                                               probe fails and the store
//	                                               falls back to the plaintext
//	                                               0600 file (or answers
//	                                               ErrSecureNeedsKeyring).
var execDepsAllowList = []string{
	"github.com/godbus/dbus/v5",
	"github.com/aws/aws-sdk-go-v2/credentials/processcreds",
	"github.com/zalando/go-keyring",
}

// spawnFuncs are the process-spawning call targets the pin forbids
// outside the allow-list: import path → function names.
var spawnFuncs = map[string][]string{
	"os/exec": {"Command", "CommandContext", "LookPath"},
	"os":      {"StartProcess"},
	"syscall": {"ForkExec", "StartProcess", "Exec"},
}

const modulePath = "github.com/MikkoP88/s3-bucket-browser"

// moduleRoot is the repo root as an absolute path (go list reports
// absolute directories; Rel needs both sides absolute).
func moduleRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// goList runs `go list` from the module root (the test's cwd is the
// package directory, where ./pkg/… would not resolve) and returns stdout.
func goList(t *testing.T, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("go", append([]string{"list"}, args...)...)
	cmd.Dir = moduleRoot(t)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			t.Fatalf("go list %s: %v\n%s", strings.Join(args, " "), err, ee.Stderr)
		}
		t.Fatalf("go list %s: %v", strings.Join(args, " "), err)
	}
	return string(out)
}

// closure resolves the dependency closure of noDepsRoots for one cross
// target (CGO off, exactly as the shipped binary is built) in the given
// format.
func closure(t *testing.T, target [2]string, format string) string {
	t.Helper()
	env := []string{"CGO_ENABLED=0", "GOOS=" + target[0], "GOARCH=" + target[1]}
	return goList(t, env, append([]string{"-deps", "-f", format}, noDepsRoots...)...)
}

// TestNoCgoInClosure pins, for every cross target, that the face's
// dependency closure is pure Go: with CGO_ENABLED=0 the resolved import
// set contains no runtime/cgo and no first-party package carries
// CgoFiles. The binary that ships is built exactly this way
// (scripts/static-check.sh).
func TestNoCgoInClosure(t *testing.T) {
	for _, target := range crossTargets {
		out := closure(t, target, `{{.ImportPath}}|{{len .CgoFiles}}`)
		sawRuntime := false
		for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
			pkgPath, cgo, _ := strings.Cut(line, "|")
			if pkgPath == "runtime" {
				sawRuntime = true
			}
			if pkgPath == "runtime/cgo" {
				t.Errorf("%s/%s: runtime/cgo is in the closure of %s — a dependency pulled in cgo; the TUI must stay pure Go", target[0], target[1], strings.Join(noDepsRoots, ", "))
			}
			if strings.HasPrefix(pkgPath, modulePath+"/") && cgo != "0" {
				t.Errorf("%s/%s: %s has CgoFiles — first-party code must not use cgo", target[0], target[1], pkgPath)
			}
		}
		if !sawRuntime {
			t.Errorf("%s/%s: go list returned no runtime package — the closure was not resolved:\n%s", target[0], target[1], out)
		}
	}
}

// TestNoExternalProgramsOutsideAllowList walks every non-test Go file
// of every first-party package in the face's closure — on every cross
// target — and forbids process spawning / program lookup outside
// execAllowList; and pins the third-party packages allowed to import
// os/exec at all. A new optional integration must be added to the list
// with its honest-degradation story, in the same change that
// introduces it.
func TestNoExternalProgramsOutsideAllowList(t *testing.T) {
	root := moduleRoot(t)
	allowed := map[string]bool{}
	for _, f := range execAllowList {
		allowed[filepath.FromSlash(f)] = true
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(f))); err != nil {
			t.Errorf("execAllowList entry %s no longer exists — keep the list honest", f)
		}
	}
	depsAllowed := map[string]bool{}
	for _, p := range execDepsAllowList {
		depsAllowed[p] = true
	}
	for _, target := range crossTargets {
		checkTarget(t, root, target, allowed, depsAllowed)
	}
}

// checkTarget runs the external-program pin for one cross target.
func checkTarget(t *testing.T, root string, target [2]string, allowed, depsAllowed map[string]bool) {
	t.Helper()
	osName, arch := target[0], target[1]
	out := closure(t, target, `{{.ImportPath}}|{{.Dir}}|{{join .GoFiles ","}}|{{join .Imports ","}}`)

	var offenders []string
	spawns := map[string]int{} // compiled allow-list files → spawn call count
	compiled := map[string]bool{}
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		parts := strings.Split(line, "|")
		if len(parts) != 4 {
			t.Fatalf("%s/%s: unexpected go list record: %q", osName, arch, line)
		}
		pkgPath, dir, files, imports := parts[0], parts[1], parts[2], parts[3]
		firstParty := strings.HasPrefix(pkgPath, modulePath+"/")
		if !firstParty && hasImport(imports, "os/exec") && !depsAllowed[pkgPath] {
			offenders = append(offenders, pkgPath+" (third-party) imports os/exec — it may spawn an external program; add it to execDepsAllowList with its optional-integration story or drop the dependency")
		}
		if !firstParty || files == "" {
			continue
		}
		fset := token.NewFileSet()
		for name := range strings.SplitSeq(files, ",") {
			path := filepath.Join(dir, name)
			rel, err := filepath.Rel(root, path)
			if err != nil {
				t.Fatal(err)
			}
			n := len(spawnCallsIn(t, fset, path))
			if allowed[rel] {
				compiled[rel] = true
				spawns[rel] += n
				continue
			}
			if n > 0 {
				offenders = append(offenders, filepath.ToSlash(rel)+" — external programs are optional integrations; add an honest degradation and list the file, or drop the call")
			}
		}
	}
	sort.Strings(offenders)
	for _, o := range offenders {
		t.Errorf("%s/%s: %s", osName, arch, o)
	}
	// Every allow-list entry this target compiles must still carry a
	// spawn — an entry whose call disappeared is a stale exemption.
	for rel := range compiled {
		if spawns[rel] == 0 {
			t.Errorf("%s/%s: execAllowList entry %s no longer spawns anything — remove it", osName, arch, filepath.ToSlash(rel))
		}
	}
	// At least one allow-list entry must be exercised on every target,
	// or the pin is vacuous there.
	if len(compiled) == 0 {
		t.Errorf("%s/%s: no allow-list file was compiled — the pin walked nothing", osName, arch)
	}
}

func hasImport(joined, imp string) bool {
	return slices.Contains(strings.Split(joined, ","), imp)
}

// spawnCallsIn parses one Go file and returns the "pkg.Func:line"
// strings of every forbidden spawn target it calls, resolved through
// the file's own import aliases.
func spawnCallsIn(t *testing.T, fset *token.FileSet, path string) []string {
	t.Helper()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	// import path → local identifier (the path's last element unless aliased).
	names := map[string]string{}
	for _, imp := range f.Imports {
		ip := strings.Trim(imp.Path.Value, `"`)
		id := ip
		if i := strings.LastIndex(ip, "/"); i >= 0 {
			id = ip[i+1:]
		}
		if imp.Name != nil {
			id = imp.Name.Name
		}
		names[ip] = id
	}
	var hits []string
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		x, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		for ip, fns := range spawnFuncs {
			if names[ip] != x.Name {
				continue
			}
			for _, fn := range fns {
				if sel.Sel.Name == fn {
					hits = append(hits, ip+"."+fn+":"+fset.Position(call.Pos()).String())
				}
			}
		}
		return true
	})
	return hits
}

// TestTUIImportsOnlyAPIAndInternal pins the face's own import graph:
// internal/tui reaches the engine through pkg/api and internal/* only
// — never pkg/core directly (that path bypasses every safety law the
// GUI gets from the service layer). The three core packages that remain
// are type carriers whose structs cross the service boundary
// (listing.Entry, profile.Source/profile.Profile, appsettings.Tuning and
// appsettings.TUIPrefs — the Settings dialog's snapshots): the face
// names the types, the service runs the engine. profile.Load — the one
// engine entry point a carrier exposes that the face still needs — has a
// single seat, legacy.go's read-only import of the CLI-era store.
func TestTUIImportsOnlyAPIAndInternal(t *testing.T) {
	out := goList(t, nil, "-f", `{{join .Imports "\n"}}`, "./internal/tui")
	typeCarriers := map[string]bool{
		modulePath + "/pkg/core/listing":     true,
		modulePath + "/pkg/core/profile":     true,
		modulePath + "/pkg/core/appsettings": true,
	}
	var bad []string
	for imp := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		if !strings.HasPrefix(imp, modulePath+"/") {
			continue
		}
		rest := strings.TrimPrefix(imp, modulePath+"/")
		switch {
		case rest == "pkg/api", strings.HasPrefix(rest, "internal/"):
		case typeCarriers[imp]:
		default:
			bad = append(bad, imp)
		}
	}
	for _, b := range bad {
		t.Errorf("internal/tui imports %s — only pkg/api, internal/* and the listing/profile/appsettings type carriers are allowed", b)
	}

	// profile.Load's one seat: legacy.go. Every other engine call into
	// the carriers is a law the loop pin (looplaw_test.go) also sees.
	dir, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Load" {
				return true
			}
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == "profile" && filepath.Base(path) != "legacy.go" {
				t.Errorf("%s: profile.Load outside legacy.go — the CLI-era store has one read-only seat", fset.Position(sel.Pos()))
			}
			return true
		})
	}
}
