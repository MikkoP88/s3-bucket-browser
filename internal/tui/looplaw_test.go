package tui

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The loop law, pinned at the source level. The face's goroutine model
// has two halves:
//
//  1. The worker half — every service call (a method on *api.App) sits
//     inside the work closure handed to one of the worker roads: App.Go,
//     goValue, or the browser's thin wrappers that pass that closure
//     straight to them (runVerb, goList, startJob, runDelete). The closure reads
//     no face state — the seat's facts are snapshotted into locals on
//     the loop before the road is taken. A named function handed to a
//     road (a method value) is worker code whole.
//  2. The loop half — the service calls the loop goroutine makes
//     directly are the instant allow-list only: registry reads and
//     by-token cancels that never touch a wire, a disk or a shell. The
//     verdict callbacks (then) run on the loop and are held to it too.
//
// The compiler sees neither; this walk does. The receiver of every
// service call is named svc (or b.svc) so the walk — and the reader —
// can see the boundary. Before the loop starts and after it ends there
// is no loop to block: boot and Teardown own Startup and Shutdown.

// instantCalls are the service methods the loop goroutine may call
// directly, each with the reason it is instant. Every entry must be in
// use — an unused entry is a stale law.
var instantCalls = map[string]string{
	"ActiveTransfers":        "jobs registry snapshot",
	"SetViewSource":          "stores the canonical name — no dial",
	"ListSources":            "registry read",
	"CancelList":             "cancels the listing stream by token",
	"ClearFinishedTransfers": "registry prune",
	"ExitBusyReason":         "the exit ladder reads in-memory state only",
	"ConfirmExit":            "sets the exit flag (the desktop shell is nil under the TUI)",
	"RunningTasks":           "jobs + tasks registry snapshot",
	"PauseTransfer":          "registry flag + log line",
	"ResumeTransfer":         "registry flag + log line",
	"CancelTransfer":         "by-id cancel of a registered job",
	"CancelTask":             "by-id cancel of a job, task, search or listing stream",
	"ClearFinishedTasks":     "prunes both registries",
	"GetProfileFileState":    "in-memory profile-file snapshot under its mutex — no file is touched",
}

// The worker roads and the position of the argument that carries the
// work: Go(work, then); goValue(app, work, then); goList(seq, work);
// runVerb(okMsg, fn); startJob(label, start); runDelete(act, okLine,
// after). The then callbacks run on the loop and are never roads.
var (
	selectorRoads = map[string]int{"Go": 0, "goList": 1, "runVerb": 1, "startJob": 1, "runDelete": 0}
	identRoads    = map[string]int{"goValue": 1}
)

// offLoopFuncs run before the loop starts and after it ends: the
// service's Startup and Shutdown sit there, on the boot goroutine —
// never on a live loop.
var offLoopFuncs = map[string]bool{"boot": true, "Teardown": true}

func TestLoopLaw(t *testing.T) {
	root := moduleRoot(t)
	methods := apiMethods(t, filepath.Join(root, "pkg", "api"))
	if len(methods) < 100 {
		t.Fatalf("only %d *api.App methods found — the walk parsed the wrong directory", len(methods))
	}
	dir, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	type source struct {
		path string
		file *ast.File
	}
	var sources []source
	decls := map[string]bool{} // every function and method name in the package
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		sources = append(sources, source{path: path, file: f})
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok {
				decls[fd.Name.Name] = true
			}
		}
	}
	if len(sources) < 5 {
		t.Fatalf("only %d source files found — the walk globbed the wrong directory", len(sources))
	}

	// Pass 1: the work argument of every road call — a literal, or a
	// named function/method of this package (its body is worker whole).
	workerLits := map[*ast.FuncLit]bool{}
	workerDecls := map[string]bool{}
	roadsSeen := map[string]int{}
	for _, src := range sources {
		walkFuncs(src.file, nil, func(n ast.Node, enclosing *ast.FuncDecl) {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return
			}
			road, idx, ok := roadOf(call)
			if !ok {
				return
			}
			roadsSeen[road]++
			if len(call.Args) <= idx {
				t.Errorf("%s:%s: worker road %s needs %d arguments, got %d", filepath.Base(src.path), fset.Position(call.Pos()), road, idx+1, len(call.Args))
				return
			}
			arg := call.Args[idx]
			switch a := arg.(type) {
			case *ast.FuncLit:
				workerLits[a] = true
			case *ast.Ident:
				if decls[a.Name] {
					workerDecls[a.Name] = true
					return
				}
				if enclosing != nil && isParam(enclosing, a.Name) {
					return // a wrapper forwarding its own work parameter
				}
				t.Errorf("%s:%s: worker road %s takes a function literal or a named function, got %s", filepath.Base(src.path), fset.Position(a.Pos()), road, a.Name)
			case *ast.SelectorExpr:
				if !decls[a.Sel.Name] {
					t.Errorf("%s:%s: worker road %s takes a method this package declares, got %s", filepath.Base(src.path), fset.Position(a.Pos()), road, exprString(a))
					return
				}
				workerDecls[a.Sel.Name] = true
			default:
				t.Errorf("%s:%s: worker road %s takes a function literal as its work, got %T", filepath.Base(src.path), fset.Position(arg.Pos()), road, arg)
			}
		})
	}

	// Pass 2: every service call, classified by the closure it sits in.
	workerCalls := 0
	loopCalls := map[string]int{}
	for _, src := range sources {
		checkLoopLaw(t, fset, src.path, src.file, methods, workerLits, workerDecls, &workerCalls, loopCalls)
	}
	// Vacuity guards: the walk must have seen the worker roads busy and
	// every named road in use (a road nobody takes is a stale law).
	if workerCalls < 10 {
		t.Errorf("only %d worker-road service calls found — the walk is not seeing the face", workerCalls)
	}
	roads := make([]string, 0, len(selectorRoads)+len(identRoads))
	for road := range selectorRoads {
		roads = append(roads, road)
	}
	for road := range identRoads {
		roads = append(roads, road)
	}
	sort.Strings(roads)
	for _, road := range roads {
		if roadsSeen[road] == 0 {
			t.Errorf("worker road %s is never taken — remove it from the road lists or use it", road)
		}
	}
	if len(loopCalls) == 0 {
		t.Errorf("no instant allow-list call found — the loop half of the law is vacuous")
	}
	// Every instant entry must exist on the service and be in use — a
	// retired or unused method in the allow-list is a stale law.
	stale := make([]string, 0, len(instantCalls))
	for name := range instantCalls {
		if !methods[name] {
			stale = append(stale, name+" (not a *api.App method)")
		} else if loopCalls[name] == 0 {
			stale = append(stale, name+" (never called on the loop)")
		}
	}
	sort.Strings(stale)
	for _, name := range stale {
		t.Errorf("instantCalls entry is stale: %s", name)
	}
	used := make([]string, 0, len(loopCalls))
	for name := range loopCalls {
		used = append(used, name)
	}
	sort.Strings(used)
	t.Logf("worker-road service calls: %d; instant calls on the loop: %s", workerCalls, strings.Join(used, ", "))
}

// apiMethods answers the method names of *api.App across the service's
// non-test files.
func apiMethods(t *testing.T, dir string) map[string]bool {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	out := map[string]bool{}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Recv == nil || len(fd.Recv.List) != 1 {
				continue
			}
			star, ok := fd.Recv.List[0].Type.(*ast.StarExpr)
			if !ok {
				continue
			}
			if id, ok := star.X.(*ast.Ident); ok && id.Name == "App" {
				out[fd.Name.Name] = true
			}
		}
	}
	return out
}

// roadOf answers the worker road a call is and the position of its work
// argument (ok false when it is no road).
func roadOf(call *ast.CallExpr) (road string, workArg int, ok bool) {
	switch fn := call.Fun.(type) {
	case *ast.SelectorExpr:
		if idx, hit := selectorRoads[fn.Sel.Name]; hit {
			return fn.Sel.Name, idx, true
		}
	case *ast.Ident:
		if idx, hit := identRoads[fn.Name]; hit {
			return fn.Name, idx, true
		}
	}
	return "", 0, false
}

// walkFuncs visits n and its descendants in source order, handing each
// the innermost enclosing FuncDecl (nil at package level; a literal
// does not change it).
func walkFuncs(n ast.Node, enclosing *ast.FuncDecl, fn func(ast.Node, *ast.FuncDecl)) {
	if n == nil {
		return
	}
	fn(n, enclosing)
	for _, child := range childNodes(n) {
		if fd, ok := child.(*ast.FuncDecl); ok {
			walkFuncs(child, fd, fn)
			continue
		}
		walkFuncs(child, enclosing, fn)
	}
}

// isParam reports that name is one of fd's parameters.
func isParam(fd *ast.FuncDecl, name string) bool {
	if fd.Type.Params == nil {
		return false
	}
	for _, field := range fd.Type.Params.List {
		for _, id := range field.Names {
			if id.Name == name {
				return true
			}
		}
	}
	return false
}

// isAPIApp reports that a field's type is *api.App — the service. The
// toolkit's own *App (unqualified) is not it.
func isAPIApp(expr ast.Expr) bool {
	star, ok := expr.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "api" && sel.Sel.Name == "App"
}

// isSvcReceiver reports that expr is `svc` or `<anything>.svc`.
func isSvcReceiver(expr ast.Expr) bool {
	switch x := expr.(type) {
	case *ast.Ident:
		return x.Name == "svc"
	case *ast.SelectorExpr:
		return x.Sel.Name == "svc"
	}
	return false
}

func checkLoopLaw(t *testing.T, fset *token.FileSet, path string, f *ast.File, methods map[string]bool, workerLits map[*ast.FuncLit]bool, workerDecls map[string]bool, workerCalls *int, loopCalls map[string]int) {
	t.Helper()
	rel := filepath.Base(path)

	var visit func(n ast.Node, inWorker bool)
	visit = func(n ast.Node, inWorker bool) {
		switch x := n.(type) {
		case *ast.FuncDecl:
			if offLoopFuncs[x.Name.Name] {
				return // before the loop starts / after it ends
			}
			inWorker = inWorker || workerDecls[x.Name.Name]
		case *ast.FuncLit:
			inWorker = inWorker || workerLits[x]
		case *ast.Field:
			if isAPIApp(x.Type) {
				for _, name := range x.Names {
					if name.Name != "svc" {
						t.Errorf("%s:%s: a *api.App is named %s — the loop law's receiver is svc", rel, fset.Position(name.Pos()), name.Name)
					}
				}
			}
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok && methods[sel.Sel.Name] {
				pos := fset.Position(sel.Pos())
				if !isSvcReceiver(sel.X) {
					t.Errorf("%s:%s: service call %s.%s(…) on a receiver that is not svc — name the *api.App svc", rel, pos, exprString(sel.X), sel.Sel.Name)
					return
				}
				if inWorker {
					*workerCalls++
					return
				}
				if _, instant := instantCalls[sel.Sel.Name]; !instant {
					t.Errorf("%s:%s: %s(…) runs on the loop goroutine — take a worker road (App.Go / goValue) or, if it is instant, add it to instantCalls with its reason", rel, pos, sel.Sel.Name)
					return
				}
				loopCalls[sel.Sel.Name]++
			}
		}
		for _, child := range childNodes(n) {
			visit(child, inWorker)
		}
	}
	visit(f, false)
}

// childNodes answers n's direct children in source order.
func childNodes(n ast.Node) []ast.Node {
	var out []ast.Node
	first := true
	ast.Inspect(n, func(c ast.Node) bool {
		if first {
			first = false
			return true
		}
		if c != nil {
			out = append(out, c)
		}
		return false
	})
	return out
}

func exprString(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return exprString(x.X) + "." + x.Sel.Name
	}
	return "?"
}
