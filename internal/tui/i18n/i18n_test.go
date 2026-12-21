package i18n

import (
	"regexp"
	"sort"
	"strings"
	"testing"
)

// pin seats a language for a test and restores the ambient one.
func pin(t *testing.T, code string) {
	t.Helper()
	prev := Lang()
	SetLang(code)
	t.Cleanup(func() { SetLang(prev) })
}

func TestEveryKeyInEveryLanguage(t *testing.T) {
	codes := Codes()
	if len(codes) != 15 || codes[0] != "en" {
		t.Fatalf("languages = %v, want the desktop's fifteen with en first", codes)
	}
	for _, group := range []struct {
		name string
		keys []string
	}{{"shared", Shared()}, {"own", Own()}} {
		if len(group.keys) == 0 {
			t.Fatalf("%s: no keys embedded", group.name)
		}
		for _, k := range group.keys {
			if strings.HasSuffix(k, ".few") {
				checkFew(t, group.name, k, codes)
				continue
			}
			en, ok := dicts.table["en"][k]
			if !ok || strings.TrimSpace(en) == "" {
				t.Errorf("%s %s: no English text", group.name, k)
				continue
			}
			want := placeholders(en)
			for _, c := range codes {
				s, ok := dicts.table[c][k]
				if !ok || strings.TrimSpace(s) == "" {
					t.Errorf("%s %s: missing in %s", group.name, k, c)
					continue
				}
				if got := placeholders(s); got != want {
					t.Errorf("%s %s: %s placeholders {%s} ≠ en {%s}", group.name, k, c, got, want)
				}
			}
		}
	}
}

// fewLangs are the languages that count a "few" (the paucal) — the only
// ones a .few form serves; every other language reads the stem's .other
// there, as the checker's own law says.
var fewLangs = []string{"pl", "ru"}

// checkFew pins a .few form: carried by every few language, carried by
// nobody else but harmlessly, its placeholders the stem's .other's.
func checkFew(t *testing.T, group, key string, codes []string) {
	t.Helper()
	stem := strings.TrimSuffix(key, ".few")
	want := placeholders(dicts.table["en"][stem+".other"])
	for _, c := range fewLangs {
		if _, ok := dicts.table[c][key]; !ok {
			t.Errorf("%s %s: %s counts a few and must carry it", group, key, c)
		}
	}
	for _, c := range codes {
		s, ok := dicts.table[c][key]
		if !ok {
			continue
		}
		if got := placeholders(s); got != want {
			t.Errorf("%s %s: %s placeholders {%s} ≠ the stem's {%s}", group, key, c, got, want)
		}
	}
}

var placeholderRe = regexp.MustCompile(`\{(\w+)\}`)

func placeholders(s string) string {
	toks := placeholderRe.FindAllStringSubmatch(s, -1)
	names := make([]string, 0, len(toks))
	for _, m := range toks {
		names = append(names, m[1])
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

func TestT(t *testing.T) {
	pin(t, "en")
	if got := T("dlg.cancel"); got != "Cancel" {
		t.Errorf("T(dlg.cancel) = %q", got)
	}
	pin(t, "fi")
	if got := T("dlg.cancel"); got != "Peruuta" {
		t.Errorf("T(dlg.cancel) in fi = %q", got)
	}
	// a key no dictionary has answers itself — never a silent blank
	if got := T("no.such.key"); got != "no.such.key" {
		t.Errorf("unknown key = %q", got)
	}
}

func TestFill(t *testing.T) {
	pin(t, "en")
	cases := []struct {
		text string
		args []any
		want string
	}{
		{"{n} items", []any{"n", 3}, "3 items"},
		{"{a} and {b}", []any{"a", "x", "b", "y"}, "x and y"},
		{"{a} and {b}", []any{"b", "y", "a", "x"}, "x and y"}, // by name, not by position
		{"{a}", []any{"a", "x", "extra"}, "x"},                // an odd trailing arg is ignored
		{"{a} {z}", []any{"a", "x"}, "x {z}"},                 // an unfilled placeholder stays visible
		{"no placeholders", []any{"a", "x"}, "no placeholders"},
		{"{a}", nil, "{a}"},
		{"{a}{a}", []any{"a", 1}, "11"}, // every occurrence
	}
	for _, c := range cases {
		if got := fill(c.text, c.args); got != c.want {
			t.Errorf("fill(%q, %v) = %q, want %q", c.text, c.args, got, c.want)
		}
	}
}

func TestN(t *testing.T) {
	// every plural stem the face ships carries .one and .other in every
	// language, and a .few form never stands alone
	stems := make([]string, 0, len(dicts.stems))
	for stem := range dicts.stems {
		stems = append(stems, stem)
	}
	if len(stems) == 0 {
		t.Fatal("the face ships no plural")
	}
	sort.Strings(stems)
	for _, stem := range stems {
		for _, c := range Codes() {
			if _, ok := dicts.table[c][stem+".one"]; !ok {
				t.Errorf("%s.one missing in %s", stem, c)
			}
			if _, ok := dicts.table[c][stem+".other"]; !ok {
				t.Errorf("%s.other missing in %s", stem, c)
			}
		}
		if !IsStem(stem) {
			t.Errorf("%s is not a stem", stem)
		}
	}
	for _, lang := range Codes() {
		pin(t, lang)
		for _, stem := range stems {
			for _, n := range []int{0, 1, 2, 3, 5, 12, 22} {
				if got := N(stem, n); !strings.Contains(got, itoa(n)) || got == stem {
					t.Errorf("%s: N(%s, %d) = %q, want the count inside a text", lang, stem, n, got)
				}
			}
		}
	}
	pin(t, "en")
	if got := fill("{n} items", []any{"n", 1}); got != "1 items" {
		t.Errorf("fill = %q", got)
	}
	if got, want := isFew("ru", 2), true; got != want {
		t.Errorf("isFew(ru, 2) = %v", got)
	}
	for _, n := range []int{0, 1, 5, 11, 12, 14, 21, 25} {
		if isFew("ru", n) {
			t.Errorf("isFew(ru, %d) = true", n)
		}
	}
	for _, n := range []int{2, 3, 4, 22, 24, 102} {
		if !isFew("ru", n) {
			t.Errorf("isFew(ru, %d) = false", n)
		}
	}
	if isFew("en", 2) || isFew("fi", 3) {
		t.Error("English and Finnish have no paucal")
	}
}

func TestNormalize(t *testing.T) {
	cases := map[string]string{
		"fi": "fi", "FI": "fi", " fi ": "fi", "fi_FI.UTF-8": "fi", "fi-FI": "fi", "pt_BR@euro": "pt",
		"auto": "", "C": "", "POSIX": "", "": "", "english": "", "f": "", "zh-CN": "zh",
	}
	for in, want := range cases {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSetLang(t *testing.T) {
	prev := Lang()
	t.Cleanup(func() { SetLang(prev) })
	SetLang("sv")
	if Lang() != "sv" {
		t.Fatalf("Lang() = %q after SetLang(sv)", Lang())
	}
	SetLang("xx") // not shipped: English, never a dictionary that is not there
	if Lang() != "en" {
		t.Fatalf("Lang() = %q after SetLang(xx)", Lang())
	}
	SetLang("DE_de")
	if Lang() != "de" {
		t.Fatalf("Lang() = %q after SetLang(DE_de)", Lang())
	}
}

func TestDetect(t *testing.T) {
	for _, k := range []string{"S3B_TUI_LANG", "LC_ALL", "LC_MESSAGES", "LANG"} {
		t.Setenv(k, "")
	}
	if got := Detect(); got != "" && got != uiLanguage() {
		t.Fatalf("Detect() with nothing set = %q", got)
	}
	t.Setenv("LANG", "fi_FI.UTF-8")
	if got := Detect(); got != "fi" {
		t.Errorf("Detect() with LANG=fi_FI.UTF-8 = %q", got)
	}
	t.Setenv("LC_MESSAGES", "sv_SE")
	if got := Detect(); got != "sv" {
		t.Errorf("LC_MESSAGES outranks LANG: %q", got)
	}
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	if got := Detect(); got != "de" {
		t.Errorf("LC_ALL outranks LC_MESSAGES: %q", got)
	}
	// the first variable that is SET decides — a language the face does
	// not ship is English, never the next variable's language
	t.Setenv("LC_ALL", "hu_HU.UTF-8")
	if got := Detect(); got != "" {
		t.Errorf("an unshipped LC_ALL decides: %q", got)
	}
	t.Setenv("LC_ALL", "C.UTF-8") // C is no preference: the next variable speaks
	if got := Detect(); got != "sv" {
		t.Errorf("LC_ALL=C falls through to LC_MESSAGES: %q", got)
	}
}

func TestUILanguageShipped(t *testing.T) {
	// the Windows UI language is one of the fifteen or "" — never a code
	// the dictionaries do not carry
	if c := uiLanguage(); c != "" && Name(c) == "" {
		t.Errorf("uiLanguage() = %q, a language the face does not ship", c)
	}
}

func TestResolve(t *testing.T) {
	for _, k := range []string{"S3B_TUI_LANG", "LC_ALL", "LC_MESSAGES", "LANG"} {
		t.Setenv(k, "")
	}
	if got := Resolve(""); got != "en" && got != uiLanguage() {
		t.Errorf("Resolve(\"\") with no environment = %q", got)
	}
	t.Setenv("LANG", "fi_FI")
	if got := Resolve(""); got != "fi" {
		t.Errorf("a stored \"\" follows the locale: %q", got)
	}
	if got := Resolve("auto"); got != "fi" {
		t.Errorf("a stored auto follows the locale: %q", got)
	}
	if got := Resolve("de"); got != "de" {
		t.Errorf("a stored language outranks the locale: %q", got)
	}
	if got := Resolve("xx"); got != "fi" {
		t.Errorf("a stored language the face does not ship follows the locale: %q", got)
	}
	t.Setenv("S3B_TUI_LANG", "sv")
	if got := Resolve("de"); got != "sv" {
		t.Errorf("S3B_TUI_LANG outranks the stored choice: %q", got)
	}
	t.Setenv("S3B_TUI_LANG", "xx") // an override naming an unshipped language is ignored
	if got := Resolve("de"); got != "de" {
		t.Errorf("an unshipped override is ignored: %q", got)
	}
}

// The boot override decides the boot and nothing else: a choice saved on
// the Settings sheet seats the session whatever S3B_TUI_LANG said.
func TestResolveSaved(t *testing.T) {
	for _, k := range []string{"S3B_TUI_LANG", "LC_ALL", "LC_MESSAGES", "LANG"} {
		t.Setenv(k, "")
	}
	t.Setenv("LANG", "fi_FI")
	if got := ResolveSaved(""); got != "fi" {
		t.Errorf("a saved \"\" follows the locale: %q", got)
	}
	if got := ResolveSaved("auto"); got != "fi" {
		t.Errorf("a saved auto follows the locale: %q", got)
	}
	t.Setenv("S3B_TUI_LANG", "sv")
	if got := ResolveSaved("de"); got != "de" {
		t.Errorf("the boot override has no say over a saved choice: %q", got)
	}
	if got := ResolveSaved(""); got != "fi" {
		t.Errorf("the boot override has no say over a saved auto: %q", got)
	}
	if got := ResolveSaved("xx"); got != "fi" {
		t.Errorf("a saved language the face does not ship follows the locale: %q", got)
	}
	for _, k := range []string{"S3B_TUI_LANG", "LANG"} {
		t.Setenv(k, "")
	}
	if got := ResolveSaved(""); got != "en" && got != uiLanguage() {
		t.Errorf("ResolveSaved(\"\") with no environment = %q", got)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// The face's ASCII glyph set maps the dictionary's punctuation at the
// translation itself (so the width the face measures is the width it
// draws), the filled argument's punctuation included; English() and a
// nil mapper never map.
func TestMapGlyphs(t *testing.T) {
	pin(t, "en")
	t.Cleanup(func() { MapGlyphs(nil) })
	MapGlyphs(nil)
	if got := T("menu.clearAll"); got != "Clear All…" {
		t.Fatalf("under UTF-8 the ellipsis is the design glyph: %q", got)
	}
	MapGlyphs(strings.NewReplacer("…", "...", "—", "-"))
	if got := T("menu.clearAll"); got != "Clear All..." {
		t.Errorf("the ASCII mapper must carry the dictionary's ellipsis: %q", got)
	}
	if got := T("tui.err.desktopOnly"); got != "file dialogs are desktop-only - enter the path instead" {
		t.Errorf("the ASCII mapper must carry the dictionary's dash: %q", got)
	}
	if got := T("tui.edit.notFound", "name", "a — b…"); !strings.Contains(got, "editor a - b... not found") {
		t.Errorf("the mapper must run after the fill: %q", got)
	}
	if got := English("menu.clearAll"); got != "Clear All…" {
		t.Errorf("English() is the docs' UTF-8 text whatever the face draws: %q", got)
	}
	MapGlyphs(nil)
	if got := T("menu.clearAll"); got != "Clear All…" {
		t.Errorf("a nil mapper is identity: %q", got)
	}
}

func TestSortedKeysStable(t *testing.T) {
	a, b := Keys(), Keys()
	if strings.Join(a, ",") != strings.Join(b, ",") {
		t.Error("Keys() is not stable")
	}
	for i := 1; i < len(a); i++ {
		if a[i-1] >= a[i] {
			t.Fatalf("Keys() not sorted at %d: %q, %q", i, a[i-1], a[i])
		}
	}
	if !Has("dlg.cancel") {
		t.Error("dlg.cancel (a desktop key the face shares) must be embedded")
	}
}
