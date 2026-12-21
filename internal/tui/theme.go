package tui

import (
	"os"
	"strings"

	"github.com/MikkoP88/s3-bucket-browser/internal/tui/i18n"
)

// The design language: modern terminal minimalism in the newest CLI
// idiom — transparent background (the terminal's own theme shows
// through), rounded panels with dim slate borders that brighten on
// focus, one teal accent for selection and action, semantic ok/warn/
// danger tones reserved for state, full-row selection bars, and dim
// key hints in a segmented status bar. Everything degrades gracefully
// through 256 and 16 colors to plain attributes (NO_COLOR).

var theme = struct {
	// Panel chrome.
	Border      Color // resting panel border: dim slate
	BorderFocus Color // focused panel border: brightened slate
	BorderModal Color // dialog border: mid slate
	Overlay     Color // modal backdrop: near-black slate fill

	// Text tones (foregrounds; background stays terminal-default).
	Dim    Color // secondary text: hints, meta columns
	Bright Color // emphasis: titles, totals — painted bold on default fg

	// Semantic tones.
	Accent Color // teal — selection, action, "you are here"
	Ok     Color // green — connected, succeeded
	Warn   Color // amber — warnings, confirmations
	Danger Color // red — errors, destructive verbs
	Info   Color // blue — neutral facts, sizes, counts

	// Selection bar: full-row background with default fg.
	SelBg Color
}{
	Border:      RGB(0x38, 0x44, 0x58),
	BorderFocus: RGB(0x78, 0x91, 0xB4),
	BorderModal: RGB(0x5E, 0x76, 0x98),
	Overlay:     RGB(0x0A, 0x0E, 0x16),
	Dim:         RGB(0x82, 0x8C, 0x9E),
	Bright:      RGB(0xE6, 0xEA, 0xF2),
	Accent:      RGB(0x2D, 0xD4, 0xBF),
	Ok:          RGB(0x34, 0xD3, 0x99),
	Warn:        RGB(0xF5, 0x9E, 0x0B),
	Danger:      RGB(0xF8, 0x71, 0x71),
	Info:        RGB(0x7A, 0xA2, 0xF7),
	SelBg:       RGB(0x1E, 0x29, 0x3B),
}

// Style shorthands the widgets share (kept as functions so callers can
// chain further attributes without mutating shared state).
func stDim() Style    { return Style{Fg: theme.Dim} }
func stAccent() Style { return Style{Fg: theme.Accent} }
func stOk() Style     { return Style{Fg: theme.Ok} }
func stWarn() Style   { return Style{Fg: theme.Warn} }
func stDanger() Style { return Style{Fg: theme.Danger} }
func stInfo() Style   { return Style{Fg: theme.Info} }
func stSel() Style    { return Style{Bg: theme.SelBg, Fg: theme.Bright} }
func stPlain() Style  { return Style{} }

// Source-type badges: a glyph + tone per kind, mirroring the GUI's
// colored source dots. The tone carries the kind; the glyph is set by
// the glyph mode (setGlyphSet rebuilds the table).
type badge struct {
	Glyph rune
	Color Color
}

var typeBadges = map[string]badge{}

// Glyph vocabulary (single width — safe in every grid). Every chrome
// glyph the face draws comes from this table, so a 7-bit terminal gets
// a pure-ASCII face (setGlyphSet) without a single draw-site branch.
// Multi-cell entries are strings (the ellipsis is three cells in ASCII).
var (
	glTopLeft  = '╭'
	glTopRight = '╮'
	glBotLeft  = '╰'
	glBotRight = '╯'
	glHoriz    = '─'
	glVert     = '│'
	glCheck    = '✓'
	glCross    = '✗'
	glDot      = '•' // bullet
	glFolder   = '▸' // closed folder marker
	glMark     = '✓' // multi-select mark in the table gutter

	glyphEllipsis = "…" // truncation marker
	glSep         = "·" // separator inside hint lines
	glDash        = "—" // em dash inside chrome sentences
	glCrumb       = "›" // breadcrumb separator
	glUp          = "↑" // upload marker
	glDown        = "↓" // download marker
	glSwap        = "↔" // "switch between" marker in help
	glTimes       = "×" // "×2" multiplier in hints

	progressRamp = [...]rune{'▏', '▎', '▍', '▌', '▋', '▊', '▉', '█'}
)

// glyphASCII reports whether the ASCII set is active (tests, docs).
var glyphASCII bool

// asciiSafe maps the non-ASCII punctuation the service's own strings
// carry by design (the stored-secret mask's ellipsis, the em dash inside
// its messages, the arrow in a task label) onto the active glyph set, so
// an ASCII frame that shows one stays pure ASCII. Identity under UTF-8,
// where they are the design glyphs.
func asciiSafe(s string) string {
	if serviceGlyphs == nil {
		return s
	}
	return serviceGlyphs.Replace(s)
}

// serviceGlyphs is asciiSafe's table for the seated set (nil = UTF-8).
var serviceGlyphs *strings.Replacer

// setGlyphSet seats one whole glyph vocabulary. UTF-8 is the default;
// ASCII is chosen for a non-UTF-8 locale or S3B_TUI_ASCII=1 (see
// asciiWanted). The ramp's last entry doubles as the dim rail under a
// partial bar, so it must be a visible solid in both sets.
func setGlyphSet(ascii bool) {
	glyphASCII = ascii
	serviceGlyphs = nil
	if ascii {
		glTopLeft, glTopRight, glBotLeft, glBotRight = '+', '+', '+', '+'
		glHoriz, glVert = '-', '|'
		glCheck, glCross, glDot, glFolder, glMark = '*', 'x', '*', '>', '*'
		glyphEllipsis, glSep, glDash = "...", "|", "-"
		glCrumb, glUp, glDown, glSwap, glTimes = ">", "^", "v", "<>", "x"
		progressRamp = [...]rune{'.', ':', '-', '=', '+', '*', '%', '#'}
		typeBadges = map[string]badge{
			"s3":     {Glyph: '*', Color: theme.Accent},
			"local":  {Glyph: '#', Color: theme.Info},
			"sftp":   {Glyph: '@', Color: theme.Warn},
			"ftp":    {Glyph: '@', Color: theme.Warn},
			"webdav": {Glyph: '@', Color: theme.Info},
		}
		serviceGlyphs = strings.NewReplacer(
			"…", glyphEllipsis, "—", glDash, "·", glSep, "•", string(glDot),
			"✓", string(glCheck), "✗", string(glCross), "×", glTimes, "›", glCrumb,
			"↑", glUp, "↓", glDown, "↔", glSwap, "→", "->", "‹", "<",
		)
		i18n.MapGlyphs(serviceGlyphs) // the translations' punctuation rides the same table
		return
	}
	glTopLeft, glTopRight, glBotLeft, glBotRight = '╭', '╮', '╰', '╯'
	glHoriz, glVert = '─', '│'
	glCheck, glCross, glDot, glFolder, glMark = '✓', '✗', '•', '▸', '✓'
	glyphEllipsis, glSep, glDash = "…", "·", "—"
	glCrumb, glUp, glDown, glSwap, glTimes = "›", "↑", "↓", "↔", "×"
	progressRamp = [...]rune{'▏', '▎', '▍', '▌', '▋', '▊', '▉', '█'}
	typeBadges = map[string]badge{
		"s3":     {Glyph: '◈', Color: theme.Accent},
		"local":  {Glyph: '▣', Color: theme.Info},
		"sftp":   {Glyph: '◈', Color: theme.Warn},
		"ftp":    {Glyph: '◈', Color: theme.Warn},
		"webdav": {Glyph: '◈', Color: theme.Info},
	}
	i18n.MapGlyphs(nil)
}

func init() { setGlyphSet(false) }

// asciiWanted decides the glyph mode: S3B_TUI_ASCII=1 and S3B_TUI_UTF8=1
// are the explicit overrides; otherwise a non-UTF-8 locale (LC_ALL /
// LC_CTYPE / LANG — the first one set — naming C, POSIX or any codeset
// other than UTF-8) means a 7-bit terminal. No locale at all (a bare
// container, a Windows console) keeps UTF-8: Go writes UTF-8 bytes and
// the terminal, not the locale, decides what it can show.
func asciiWanted() bool {
	if os.Getenv("S3B_TUI_ASCII") == "1" {
		return true
	}
	if os.Getenv("S3B_TUI_UTF8") == "1" {
		return false
	}
	for _, name := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		v := os.Getenv(name)
		if v == "" {
			continue
		}
		return !strings.Contains(strings.ToUpper(v), "UTF-8") && !strings.Contains(strings.ToUpper(v), "UTF8")
	}
	return false
}
