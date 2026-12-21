package tui

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/MikkoP88/s3-bucket-browser/internal/tui/i18n"
)

// The tests run in English: the frame texts they pin are the English
// texts, whatever language the box itself speaks (a language test seats
// its own and restores this one).
func TestMain(m *testing.M) {
	os.Setenv("S3B_TUI_LANG", "en")
	i18n.SetLang("en")
	code := m.Run()
	i18n.SetLang("en")
	os.Exit(code)
}

// ── the translation law ─────────────────────────────────────────────────────
//
// Every word the face shows comes through i18n.T / i18n.N: the key is a
// literal (so the dictionaries can be checked against the source), the
// key resolves (a missing key would print itself on the frame), no key
// is dead, and no English sentence sits outside a translation call — the
// registry columns that are not prose (keys, command names, ids) are the
// only literals allowed to carry a space.

// litCtx is a string literal and its ancestry: the calls and the
// composite-literal fields it sits in, outermost first.
type litCtx struct {
	pos  string
	text string
	ctx  []string // "call:T", "field:Keys" …
}

func calleeName(e ast.Expr) string {
	switch f := e.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	case *ast.FuncLit:
		return "funclit"
	}
	return ""
}

// literalWalker collects every string literal with its context stack
// (ast.Walk visits nil once per node it entered: the pop).
type literalWalker struct {
	fset  *token.FileSet
	stack []string
	fns   []string // the enclosing function declarations, innermost last
	out   []litCtx
	keys  map[string]string // the first literal of every T / N / faceRefusal call → its position
	lits  map[string]string // every string literal → its first position (a registry column names its key this way)
	bad   []string          // T / N calls whose key is not a literal
}

// keyTranslators are the face's rendering helpers: the one place a key
// may reach T / N through a parameter. Each one's parameter is fed by a
// registry column the law checks as a key (keyFields below), by
// faceRefusal's literal, or by an unnamed registry column that
// TestRegistryKeysResolve pins against the dictionaries.
var keyTranslators = map[string]bool{
	"statusHintsLine": true, "(*command).what": true, "(*Binding).action": true,
	"(*Binding).note": true, "(*Binding).keysLabel": true, "sectionName": true, "faceText": true,
	"sourceTypeLabels": true, "sourceColorNames": true,
}

// TestRegistryKeysResolve pins the registries whose key columns are
// unnamed literals (so keyFields cannot see them): every key resolves.
func TestRegistryKeysResolve(t *testing.T) {
	for _, st := range sourceTypes {
		if !i18n.Has(st.Label) {
			t.Errorf("sourceTypes: %s carries %q, a key no dictionary has", st.Type, st.Label)
		}
	}
	for _, c := range sourceColors {
		if !i18n.Has(c.Name) {
			t.Errorf("sourceColors: %s carries %q, a key no dictionary has", c.Hex, c.Name)
		}
	}
}

// fn names the innermost enclosing function declaration ("" at a
// package-level literal).
func (w *literalWalker) fn() string {
	for i := len(w.fns) - 1; i >= 0; i-- {
		if w.fns[i] != "" {
			return w.fns[i]
		}
	}
	return ""
}

func (w *literalWalker) Visit(n ast.Node) ast.Visitor {
	if n == nil {
		w.stack = w.stack[:len(w.stack)-1]
		w.fns = w.fns[:len(w.fns)-1]
		return w
	}
	pushed, fn := "", ""
	switch v := n.(type) {
	case *ast.FuncDecl:
		if v.Recv != nil && len(v.Recv.List) > 0 {
			fn = "(" + recvString(v.Recv.List[0].Type) + ")." + v.Name.Name
		} else {
			fn = v.Name.Name
		}
	case *ast.CallExpr:
		name := calleeName(v.Fun)
		pushed = "call:" + name
		if name == "T" || name == "N" || name == "faceRefusal" {
			pos := w.fset.Position(v.Pos()).String()
			if len(v.Args) == 0 {
				w.bad = append(w.bad, pos+": "+name+"() without a key")
			} else if lit, ok := v.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				s, _ := strconv.Unquote(lit.Value)
				if _, dup := w.keys[s]; !dup {
					w.keys[s] = pos
				}
			} else if (name == "T" || name == "N") && keyTranslators[w.fn()] {
				// the rendering helpers translate a registry's key column
			} else {
				w.bad = append(w.bad, pos+": "+name+"() key must be a string literal (in "+w.fn()+")")
			}
		}
	case *ast.KeyValueExpr:
		pushed = "field:" + calleeName(v.Key)
	case *ast.BasicLit:
		if v.Kind == token.STRING {
			s, _ := strconv.Unquote(v.Value)
			pos := w.fset.Position(v.Pos()).String()
			if _, seen := w.lits[s]; !seen {
				w.lits[s] = pos
			}
			w.out = append(w.out, litCtx{pos: pos, text: s, ctx: append([]string{}, w.stack...)})
		}
	}
	w.stack = append(w.stack, pushed)
	w.fns = append(w.fns, fn)
	return w
}

// recvString renders a receiver type as the keyTranslators spell it.
func recvString(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.StarExpr:
		return "*" + exprString(v.X)
	case *ast.SelectorExpr:
		return exprString(v.X) + "." + v.Sel.Name
	case *ast.IndexExpr:
		return exprString(v.X)
	}
	return "?"
}

// faceSource parses every non-test file of the face and walks it.
func faceSource(t *testing.T) *literalWalker {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	w := &literalWalker{fset: token.NewFileSet(), keys: map[string]string{}, lits: map[string]string{}}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(w.fset, filepath.Join(".", name), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Walk(w, f)
	}
	if len(w.stack) != 0 {
		t.Fatalf("the walker's stack did not unwind: %v", w.stack)
	}
	return w
}

func TestTranslationKeysAreLiterals(t *testing.T) {
	w := faceSource(t)
	for _, b := range w.bad {
		t.Errorf("%s", b)
	}
}

func TestTranslationKeysResolve(t *testing.T) {
	w := faceSource(t)
	if len(w.keys) < 100 {
		t.Fatalf("only %d translation calls in the face — the conversion is incomplete", len(w.keys))
	}
	for k, pos := range w.keys {
		if !i18n.Has(k) && !i18n.IsStem(k) {
			t.Errorf("%s: no such key %q in the dictionaries", pos, k)
		}
	}
}

// TestNoDeadTranslationKeys: every own key is reached, every shared key is
// still named. A key is reached by a T / N call or by a registry column —
// the key map's sections, actions, notes and key names, the command table's
// What lines, the status hints' words, the source types and colors carry
// their keys as string literals that the rendering sites translate (the
// same rule scripts/i18n-check.mjs applies).
func TestNoDeadTranslationKeys(t *testing.T) {
	w := faceSource(t)
	reached := func(stem string) bool {
		_, called := w.keys[stem]
		_, column := w.lits[stem]
		return called || column
	}
	for _, k := range i18n.Own() {
		stem := k
		if strings.HasSuffix(k, ".one") || strings.HasSuffix(k, ".few") || strings.HasSuffix(k, ".other") {
			stem = k[:strings.LastIndexByte(k, '.')]
		}
		if !reached(stem) {
			t.Errorf("strings: %s is dead — nothing in the face says T/N(%q) nor carries it as a registry column", k, stem)
		}
	}
	for _, k := range i18n.Shared() {
		if !reached(k) {
			t.Errorf("shared.json: %s is stale — nothing in the face says T(%q) nor carries it as a registry column; run node scripts/i18n-check.mjs --export", k, k)
		}
	}
}

// The exemptions and the three sinks:
//
//   - a literal under one of proseFreeFields or proseFreeCalls is a key
//     cap, an id, a command name or an environment variable — never
//     translated;
//   - a literal in proseFreeLiterals is a format, a protocol token, a
//     key cap or a product name (each one named, so a new entry is a
//     decision);
//   - a literal under one of keyFields is a registry column that carries
//     a translation KEY instead of prose (the key map's and the command
//     table's Section / Action / Note / What): it must name a key the
//     dictionaries carry — the rendering sites translate it through T,
//     and keymap_test.go pins the sheet against the dictionaries;
//   - a literal that is a sentence (a space and a letter) anywhere else,
//     OR the direct argument of a UI sink (flash, a verb's verdict, a
//     prompt, a form field, a table title), OR the value of a UI field
//     (Title, Label, Hint…) must sit inside a T / N call — single words
//     included, since "Cancel" shown untranslated is as wrong as a
//     sentence.
var (
	proseFreeFields   = map[string]bool{"ID": true, "Keys": true, "Desktop": true, "Owner": true, "Name": true, "Aliases": true, "Args": true, "Env": true, "Flag": true}
	proseFreeCalls    = map[string]bool{"Getenv": true, "LookupEnv": true, "Setenv": true, "Unsetenv": true}
	keyFields         = map[string]bool{"Section": true, "Action": true, "Note": true, "What": true, "word": true}
	proseFreeLiterals = map[string]bool{
		"%d B": true, "%.1f %ciB": true, // the byte format's units are universal
		"%s: %w": true, "%s: %v": true, "%s %s %s": true, // pure formats: every word they carry is translated by the caller
		" s3b ":             true,                         // the product's name in the frame's header
		"S3 ":               true,                         // the protocol's name in the new-bucket dialog's connection row
		" Tab ":             true,                         // a key cap in a footer hint
		" +%d":              true,                         // the extra-count suffix of a multi-file job label
		"[x]":               true,                         // the tick column's key cap on the conflict dialog
		"event loop closed": true, "terminated by ": true, // the toolkit's own error texts (a loop that has quit, the signal behind an exit code) — never the face's words on a frame
		"2006-01-02 15:04": true, "01-02 15:04": true, "15:04": true, "2006-01-02": true, // time layouts
	}
	uiSinks = map[string]bool{"flash": true, "toast": true, "toastRaw": true, "runVerb": true, "setStatus": true, "promptInput": true, "promptConfirm": true, "promptForm": true, "promptConflict": true, "promptConflicts": true,
		"Text": true, "Secret": true, "Toggle": true, "Choice": true, "Combo": true, "Multi": true, "Info": true, "NewTable": true}
	uiFields = map[string]bool{"Title": true, "Label": true, "Hint": true, "Text": true, "Message": true,
		"Desc": true, "Description": true, "Help": true, "Status": true, "Caption": true, "Options": true, "Choices": true, "Words": true, "AllText": true, "Placeholder": true, "Sub": true, "Body": true}
)

// hardcodedProse answers the face's literals that would reach the frame
// untranslated.
func hardcodedProse(t *testing.T) []litCtx {
	t.Helper()
	var out []litCtx
	for _, l := range faceSource(t).out {
		if l.text == "" {
			continue
		}
		inT, free := false, false
		for _, c := range l.ctx {
			if c == "call:T" || c == "call:N" {
				inT = true
			}
			if strings.HasPrefix(c, "field:") && proseFreeFields[strings.TrimPrefix(c, "field:")] {
				free = true
			}
			if strings.HasPrefix(c, "call:") && proseFreeCalls[strings.TrimPrefix(c, "call:")] {
				free = true
			}
		}
		if inT || free || proseFreeLiterals[l.text] {
			continue
		}
		last := ""
		if len(l.ctx) > 0 {
			last = l.ctx[len(l.ctx)-1]
		}
		sentence := strings.Contains(l.text, " ") && strings.ContainsFunc(l.text, unicode.IsLetter)
		sink := strings.HasPrefix(last, "call:") && uiSinks[strings.TrimPrefix(last, "call:")]
		field := strings.HasPrefix(last, "field:") && uiFields[strings.TrimPrefix(last, "field:")]
		if strings.HasPrefix(last, "field:") && keyFields[strings.TrimPrefix(last, "field:")] && !i18n.Has(l.text) {
			t.Errorf("%s: %s carries %q, a key no dictionary has (it would print itself on the frame)", l.pos, strings.TrimPrefix(last, "field:"), l.text)
			continue
		}
		if sentence || sink || field {
			out = append(out, l)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].pos < out[j].pos })
	return out
}

func TestNoHardcodedEnglish(t *testing.T) {
	for _, l := range hardcodedProse(t) {
		t.Errorf("%s: English outside a translation: %q", l.pos, l.text)
	}
}
