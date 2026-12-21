// Package i18n is the terminal face's translations: the desktop's own
// dictionary (frontend/js/i18n.js) exported for the keys the face shares
// with the desktop, plus the face's own strings — every one of them in
// the desktop's fifteen languages. Pure Go, no dependencies: the
// dictionaries are embedded, the lookup is a map read, and the language
// is one atomic word the loop writes and any goroutine reads.
//
// Two files are embedded:
//
//	shared.json  GENERATED from frontend/js/i18n.js by
//	             `node scripts/i18n-check.mjs --export` — exactly the
//	             keys a Go string literal under internal/tui names; the
//	             default mode of the same script refuses a stale export,
//	             so a shared string is the desktop's translation, never a
//	             copy that drifted.
//	strings/     the face's own keys, hand-written, one JSON object per
//	             family: {key: {lang: text}}. The same script checks them
//	             (every language, placeholders, no dead key, no key the
//	             desktop already has).
//
// A text carries {name} placeholders the caller fills by name
// (T("key", "n", 3)); a plural is two or three keys under one stem
// (stem.one, stem.few, stem.other — N picks by the language's own
// counting). A key the dictionaries do not have answers the key itself,
// on the frame and in a test — never a silent blank. Service-side texts
// (pkg/api's errors, the exit reason) are English in both faces.
package i18n

import (
	"embed"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"sort"
	"strings"
	"sync/atomic"
)

//go:embed shared.json
var sharedFS embed.FS

//go:embed strings/*.json
var stringsFS embed.FS

// Language is one language: its code and its native name, in the
// desktop's own order.
type Language struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

// shared is the generated export's shape.
type shared struct {
	Langs []Language                   `json:"langs"`
	Keys  map[string]map[string]string `json:"keys"`
}

// dictionaries holds the merged, read-only tables: per language, key →
// text. Loaded once; never mutated.
type dictionaries struct {
	langs  []Language                   // the languages in the desktop's order
	byCode map[string]string            // code → native name
	table  map[string]map[string]string // language → key → text
	stems  map[string]bool              // plural stems (a key ending .one/.few/.other)
	shared map[string]bool              // the keys exported from the desktop's dictionary
	own    map[string]bool              // the face's own keys (plural forms included)
}

var lang atomic.Pointer[string]

var dicts = func() *dictionaries {
	d, err := load()
	if err != nil {
		panic("i18n: " + err.Error()) // the embedded dictionaries are a build artifact: a bad one is a build failure
	}
	return d
}()

// load merges the generated export and the face's own files.
func load() (*dictionaries, error) {
	var sh shared
	b, err := sharedFS.ReadFile("shared.json")
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &sh); err != nil {
		return nil, fmt.Errorf("shared.json: %w", err)
	}
	d := &dictionaries{byCode: map[string]string{}, table: map[string]map[string]string{}, stems: map[string]bool{}, shared: map[string]bool{}, own: map[string]bool{}}
	for _, l := range sh.Langs {
		d.langs = append(d.langs, l)
		d.byCode[l.Code] = l.Name
		d.table[l.Code] = map[string]string{}
	}
	for key, perLang := range sh.Keys {
		d.shared[key] = true
		d.note(key)
		for code, text := range perLang {
			if t := d.table[code]; t != nil {
				t[key] = text
			}
		}
	}
	entries, err := stringsFS.ReadDir("strings")
	if err != nil {
		return nil, err
	}
	seen := map[string]string{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := stringsFS.ReadFile("strings/" + e.Name())
		if err != nil {
			return nil, err
		}
		var obj map[string]map[string]string
		if err := json.Unmarshal(b, &obj); err != nil {
			return nil, fmt.Errorf("strings/%s: %w", e.Name(), err)
		}
		for key, perLang := range obj {
			if prev, dup := seen[key]; dup {
				return nil, fmt.Errorf("strings/%s: key %s already in %s", e.Name(), key, prev)
			}
			seen[key] = e.Name()
			if _, clash := sh.Keys[key]; clash {
				return nil, fmt.Errorf("strings/%s: key %s is the desktop's — share it, do not copy it", e.Name(), key)
			}
			d.own[key] = true
			d.note(key)
			for code, text := range perLang {
				if t := d.table[code]; t != nil {
					t[key] = text
				}
			}
		}
	}
	return d, nil
}

// note records a key and, for a plural form, its stem.
func (d *dictionaries) note(key string) {
	if i := strings.LastIndexByte(key, '.'); i > 0 {
		switch key[i+1:] {
		case "one", "few", "other":
			d.stems[key[:i]] = true
		}
	}
}

// Langs answers the languages in the desktop's order (English first).
func Langs() []Language { return dicts.langs }

// Name answers the language's native name, "" for a code the face does
// not ship.
func Name(code string) string { return dicts.byCode[code] }

// Has reports whether the dictionaries carry the key.
func Has(key string) bool { return dicts.shared[key] || dicts.own[key] }

// Shared answers the keys exported from the desktop's dictionary,
// sorted.
func Shared() []string { return sortedKeys(dicts.shared) }

// Own answers the face's own keys (plural forms included), sorted.
func Own() []string { return sortedKeys(dicts.own) }

// Keys answers every key the dictionaries carry, sorted.
func Keys() []string {
	all := map[string]bool{}
	maps.Copy(all, dicts.shared)
	maps.Copy(all, dicts.own)
	return sortedKeys(all)
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Codes answers every language code the dictionaries carry, in the
// desktop's order.
func Codes() []string {
	out := make([]string, 0, len(dicts.langs))
	for _, l := range dicts.langs {
		out = append(out, l.Code)
	}
	return out
}

// English answers the key's English text (the docs generator's and the
// tests' language), the key itself when no dictionary has it.
func English(key string) string { return text("en", key) }

// En answers the key's English text with its placeholders filled — the
// language of the logs, the error chains and the tests, whatever language
// the face shows (a refusal the face made is shown through T in the
// seated language and read through Error() in English). Never mapped by
// the glyph mapper.
func En(key string, args ...any) string { return fill(text("en", key), args) }

// Lang answers the language in effect (never "" — "en" when nothing
// chose one).
func Lang() string {
	if p := lang.Load(); p != nil && *p != "" {
		return *p
	}
	return "en"
}

// SetLang seats the language for the rest of the process: a code the
// face does not ship is English — never a dictionary that is not there.
// Safe to call again (the boot and a saved preference seat it through
// Resolve — the Settings sheet's Language row applies on Save). The
// caller resolves a stored choice through Resolve.
func SetLang(code string) {
	code = Normalize(code)
	if Name(code) == "" {
		code = "en"
	}
	lang.Store(&code)
}

// Resolve answers the language a session BOOTS in for a stored choice:
// the S3B_TUI_LANG override first (a code or a locale — the rig's and
// the operator's one-off), then the stored choice when it names a
// language, then the environment's own language. "" or "auto" stored
// follows the environment, as a fresh install does. The override
// decides every boot and nothing else: a language the Settings sheet
// saves mid-session seats the face through ResolveSaved.
func Resolve(stored string) string {
	if c := Normalize(os.Getenv("S3B_TUI_LANG")); c != "" && Name(c) != "" {
		return c
	}
	return ResolveSaved(stored)
}

// ResolveSaved answers the language for a choice just saved on the
// Settings sheet: the choice when it names a language, then the
// environment's own — the boot override has no say here, since it
// decided the boot and the row is the operator's live control (a Save
// that changed nothing visible would be the surprise). The next boot
// resolves through Resolve again, where the override speaks first.
func ResolveSaved(stored string) string {
	if c := Normalize(stored); c != "" && Name(c) != "" {
		return c
	}
	if c := Detect(); c != "" {
		return c
	}
	return "en"
}

// Normalize reduces a locale-shaped value (fi_FI.UTF-8, FI, pt-BR) to a
// two-letter language code, lower-cased; anything that is not a
// language code answers "".
func Normalize(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "auto" || v == "c" || v == "posix" {
		return ""
	}
	if i := strings.IndexAny(v, "_.@-"); i >= 0 {
		v = v[:i]
	}
	if len(v) != 2 {
		return ""
	}
	for i := range 2 {
		if v[i] < 'a' || v[i] > 'z' {
			return ""
		}
	}
	return v
}

// Detect answers the language the environment asks for: the unix locale
// variables in their precedence (LC_ALL, LC_MESSAGES, LANG) — the first
// one that is set to more than C decides, and a language the face does
// not ship answers "" there rather than the next variable's language —
// then the desktop's own UI language on Windows. "" means the caller
// falls back to English, never to a dictionary that is not there.
func Detect() string {
	pick := func(v string) (string, bool) {
		c := Normalize(v)
		if c == "" {
			return "", false // unset, C or POSIX: no preference
		}
		return c, true
	}
	for _, name := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		c, set := pick(os.Getenv(name))
		if !set {
			continue
		}
		if Name(c) != "" {
			return c
		}
		return ""
	}
	if c, set := pick(uiLanguage()); set && Name(c) != "" {
		return c
	}
	return ""
}

// text answers the key's text in the language, English standing in for
// a language that lacks it, the key itself when no dictionary has it.
func text(code, key string) string {
	if t := dicts.table[code]; t != nil {
		if s, ok := t[key]; ok {
			return s
		}
	}
	if s, ok := dicts.table["en"][key]; ok {
		return s
	}
	return key
}

// T answers the key's text in the current language with its {name}
// placeholders filled from the args — name, value pairs: T("k", "n", 3).
// An odd trailing arg is ignored; a placeholder nobody fills stays on
// the frame (visible, never a silent blank). The answer passes through
// the face's glyph mapper (MapGlyphs), so a translation's ellipsis and
// dash draw as the seated set's glyphs and the width the face measures
// is the width it draws.
func T(key string, args ...any) string {
	return glyphs(fill(text(Lang(), key), args))
}

// mapper is the face's punctuation mapper (a *strings.Replacer; before
// MapGlyphs seats one, identity).
var mapper atomic.Pointer[strings.Replacer]

// MapGlyphs seats the face's punctuation mapper — the ASCII glyph set's
// replacer, which carries the dictionary's "…", "—" and "·" onto the
// set's own glyphs — or nil for UTF-8. English() never maps: the docs
// are UTF-8 whatever the face draws.
func MapGlyphs(r *strings.Replacer) {
	if r == nil {
		r = strings.NewReplacer() // UTF-8: the texts are the design glyphs
	}
	mapper.Store(r)
}

func glyphs(s string) string {
	if p := mapper.Load(); p != nil {
		return p.Replace(s)
	}
	return s
}

// fill replaces each {name} with the value that follows its name.
func fill(s string, args []any) string {
	if len(args) < 2 || !strings.Contains(s, "{") {
		return s
	}
	for i := 0; i+1 < len(args); i += 2 {
		name := fmt.Sprint(args[i])
		if !strings.Contains(s, "{"+name+"}") {
			continue
		}
		s = strings.ReplaceAll(s, "{"+name+"}", fmt.Sprint(args[i+1]))
	}
	return s
}

// N answers a counted text: the stem's .one form when n is 1, its .few
// form when the language counts n as few and the dictionaries carry
// that form, else .other. {n} is filled with n; further args follow as
// name, value pairs.
func N(stem string, n int, args ...any) string {
	code := Lang()
	key := stem + ".other"
	switch {
	case n == 1:
		key = stem + ".one"
	case isFew(code, n):
		if _, ok := dicts.table[code][stem+".few"]; ok {
			key = stem + ".few"
		}
	}
	all := make([]any, 0, len(args)+2)
	all = append(all, "n", n)
	all = append(all, args...)
	return glyphs(fill(text(code, key), all))
}

// isFew reports whether the language counts n as "few" (the paucal the
// Slavic languages inflect between one and many): 2–4, never 12–14.
func isFew(code string, n int) bool {
	switch code {
	case "ru", "pl", "uk":
		n10, n100 := n%10, n%100
		return n10 >= 2 && n10 <= 4 && !(n100 >= 12 && n100 <= 14)
	}
	return false
}

// IsStem reports whether the dictionaries carry a plural stem.
func IsStem(stem string) bool { return dicts.stems[stem] }
