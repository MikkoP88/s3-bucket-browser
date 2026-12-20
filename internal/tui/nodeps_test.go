package tui

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
var execAllowList = []string{
	"pkg/api/local.go",
	"pkg/api/openurl_other.go",
	"pkg/api/instance.go",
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
var execDepsAllowList = []string{
	"github.com/godbus/dbus/v5",
	"github.com/aws/aws-sdk-go-v2/credentials/processcreds",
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

// TestNoCgoInClosure pins that the face's dependency closure is pure
// Go: with CGO_ENABLED=0 the resolved import set contains no runtime/
// cgo and no first-party package carries CgoFiles. The binary that
// ships is built exactly this way (scripts/static-check.sh).
func TestNoCgoInClosure(t *testing.T) {
	out := goList(t, []string{"CGO_ENABLED=0"}, append([]string{"-deps", "-f", `{{.ImportPath}}|{{len .CgoFiles}}`}, noDepsRoots...)...)
	sawRuntime := false
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		pkgPath, cgo, _ := strings.Cut(line, "|")
		if pkgPath == "runtime" {
			sawRuntime = true
		}
		if pkgPath == "runtime/cgo" {
			t.Fatalf("runtime/cgo is in the closure of %s — a dependency pulled in cgo; the TUI must stay pure Go", strings.Join(noDepsRoots, ", "))
		}
		if strings.HasPrefix(pkgPath, modulePath+"/") && cgo != "0" {
			t.Fatalf("%s has CgoFiles — first-party code must not use cgo", pkgPath)
		}
	}
	if !sawRuntime {
		t.Fatalf("go list returned no runtime package — the closure was not resolved:\n%s", out)
	}
}

// TestNoExternalProgramsOutsideAllowList walks every non-test Go file
// of every first-party package in the face's closure and forbids
// process spawning / program lookup outside execAllowList; and pins
// the third-party packages allowed to import os/exec at all. A new
// optional integration must be added to the list with its honest-
// degradation story, in the same change that introduces it.
func TestNoExternalProgramsOutsideAllowList(t *testing.T) {
	root := moduleRoot(t)
	out := goList(t, nil, append([]string{"-deps", "-f", `{{.ImportPath}}|{{.Dir}}|{{join .GoFiles ","}}|{{join .Imports ","}}`}, noDepsRoots...)...)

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

	var offenders []string
	spawns := map[string]int{} // compiled allow-list files → spawn call count
	compiled := map[string]bool{}
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		parts := strings.Split(line, "|")
		if len(parts) != 4 {
			t.Fatalf("unexpected go list record: %q", line)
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
		for _, name := range strings.Split(files, ",") {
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
		t.Error(o)
	}
	// Every allow-list entry this GOOS compiles must still carry a spawn
	// — an entry whose call disappeared is a stale exemption.
	for rel := range compiled {
		if spawns[rel] == 0 {
			t.Errorf("execAllowList entry %s no longer spawns anything — remove it", filepath.ToSlash(rel))
		}
	}
	// At least one allow-list entry must be exercised on every platform,
	// or the pin is vacuous.
	if len(compiled) == 0 {
		t.Fatalf("no allow-list file was compiled under GOOS=%s — the pin walked nothing", goos())
	}
}

func hasImport(joined, imp string) bool {
	for _, s := range strings.Split(joined, ",") {
		if s == imp {
			return true
		}
	}
	return false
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
// GUI gets from the service layer). Today's direct core imports are
// listed as the known debt the re-seat round removes.
func TestTUIImportsOnlyAPIAndInternal(t *testing.T) {
	out := goList(t, nil, "-f", `{{join .Imports "\n"}}`, "./internal/tui")
	knownDebt := map[string]bool{
		modulePath + "/pkg/core/listing":  true,
		modulePath + "/pkg/core/profile":  true,
		modulePath + "/pkg/core/remotefs": true,
		modulePath + "/pkg/core/s3client": true,
		modulePath + "/pkg/core/transfer": true,
	}
	var bad []string
	for imp := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		if !strings.HasPrefix(imp, modulePath+"/") {
			continue
		}
		rest := strings.TrimPrefix(imp, modulePath+"/")
		switch {
		case rest == "pkg/api", strings.HasPrefix(rest, "internal/"):
		case knownDebt[imp]:
			t.Logf("known debt (removed by the re-seat): %s", imp)
		default:
			bad = append(bad, imp)
		}
	}
	for _, b := range bad {
		t.Errorf("internal/tui imports %s — only pkg/api and internal/* are allowed", b)
	}
}

func goos() string { return runtime.GOOS }
