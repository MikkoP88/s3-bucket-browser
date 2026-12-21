package tui

import (
	"strings"

	"github.com/MikkoP88/s3-bucket-browser/internal/tui/i18n"
)

// ── Form ──────────────────────────────────────────────────────────────────

// FieldKind is how one form row is edited.
type FieldKind uint8

const (
	FieldText   FieldKind = iota // free text
	FieldSecret                  // free text painted masked (the value is intact)
	FieldToggle                  // on / off
	FieldChoice                  // one of a fixed list: ←/→ cycle, ↓/Space/Enter list them
	FieldCombo                   // free text + a list that filters as you type
	FieldMulti                   // any of a fixed list: ↓/Enter list them, Space ticks, Enter closes
	FieldInfo                    // a read-only line the walker steps over
)

// dropRows is how many list rows a choice's dropdown shows at once.
const dropRows = 8

// Field is one row of a Form. The text kinds carry an Input; Changed
// fires on every edit (a keystroke, a toggle, a pick); OnOpen runs when
// the dropdown is asked for — a picker may dial for its choices there
// and show them from the verdict through Form.ShowDrop.
type Field struct {
	Label   string
	Kind    FieldKind
	Input   *TextInput
	On      bool
	Choices []string
	Choice  int      // choice / combo: the picked index into Choices (-1 = none)
	Picked  []string // multi: the ticked choices (empty = all — AllText says so)
	AllText string   // multi: the value cell's text while nothing is ticked
	Hint    string
	Text    string
	Hidden  bool // skipped by the walker and the painter

	Changed func(f *Field)
	OnOpen  func(f *Field)
	// OnPick, when set, seats a listed row itself (a folder picker joins
	// the row onto the typed path instead of replacing it); the default
	// seats the choice as the text kinds' value.
	OnPick func(f *Field, choice string)
	// Show maps a choice to its row text ("" = the choice itself).
	Show func(choice string) string
	// ValueStyle paints a choice's value cell (the color picker's swatch).
	ValueStyle func(f *Field) Style

	drop    bool   // the dropdown is open
	query   string // the dropdown's filter (typed while it is open)
	pick    int    // the highlighted row (into shown)
	shown   []int  // indices into Choices currently listed
	dropOff int
}

// Value answers the text kinds' current text ("" otherwise).
func (fd *Field) Value() string {
	if fd.Input != nil {
		return fd.Input.Value()
	}
	return ""
}

// SetValue seats a text kind's text.
func (fd *Field) SetValue(v string) {
	if fd.Input != nil {
		fd.Input.SetValue(v)
	}
}

// ChoiceText answers the picked choice ("" when none).
func (fd *Field) ChoiceText() string {
	if fd.Choice >= 0 && fd.Choice < len(fd.Choices) {
		return fd.Choices[fd.Choice]
	}
	return ""
}

func (fd *Field) fire() {
	if fd.Changed != nil {
		fd.Changed(fd)
	}
}

func (fd *Field) cycle(dir int) {
	if n := len(fd.Choices); n > 0 {
		fd.Choice = ((fd.Choice+dir)%n + n) % n
		fd.fire()
	}
}

// show answers a choice's row text.
func (fd *Field) show(choice string) string {
	if fd.Show != nil {
		if s := fd.Show(choice); s != "" {
			return s
		}
	}
	return choice
}

// movePick moves the highlighted dropdown row by delta inside the list.
func (fd *Field) movePick(delta int) {
	if n := len(fd.shown); n > 0 {
		fd.pick = min(max(fd.pick+delta, 0), n-1)
	}
}

// refilter rebuilds the listed rows from the query and seats the pick on
// the first match.
func (fd *Field) refilter() {
	fd.shown = fd.shown[:0]
	q := strings.ToLower(strings.TrimSpace(fd.query))
	for i, c := range fd.Choices {
		if q == "" || strings.Contains(strings.ToLower(c), q) {
			fd.shown = append(fd.shown, i)
		}
	}
	fd.pick, fd.dropOff = 0, 0
}

// Form is a dialog's body: label/value rows, one focused field, the
// focus ring it forms with its dialog's buttons (Attach), and a fold
// that keeps the focused field on screen. The fields ARE the state — a
// commit reads them at commit time, never a value captured earlier.
type Form struct {
	BaseWidget
	// LabelW is the label column's width; 0 asks for the widest label
	// among the visible fields (autoLabelW) — the column that fits every
	// language's longest label whole.
	LabelW int
	Fields []*Field
	// HintW is the width the field hints wrap at — the dialog's nominal
	// inner width, so every screen wide enough lays the rows out the same
	// way and the fold reserves what the wrap takes. A narrower terminal
	// narrows the wrap with the box (fitHints) and the dialog's height
	// follows — a hint is never cut. 0 paints a hint as one row, cut with
	// an ellipsis.
	HintW int

	// OnLeave: the walk ran off the last (forward) or first field — the
	// dialog's buttons take the keys. OnSubmit: Enter on the last text
	// field — the form is done (Attach wires it to the dialog's last
	// button, the save). OnTake runs when the fields take the keys back
	// (Attach clears the dialog's button focus — one focus on the frame).
	OnLeave  func(forward bool)
	OnSubmit func()
	OnTake   func()

	sel   int         // the focused field; -1 = the buttons hold the keys
	off   int         // the fold's first field
	rowY  map[int]int // field → screen row of the last Draw (hit tests)
	last  [2]int      // the last Draw's value column (x, w) for the dropdown
	hintW int         // the wrap width in effect: HintW narrowed to the form's own width
}

func NewForm() *Form {
	return &Form{LabelW: 14, sel: 0, rowY: map[int]int{}}
}

func (f *Form) add(fd *Field) *Field {
	if fd.Input != nil {
		fd.Input.OnChange = func(string) { fd.fire() }
	}
	f.Fields = append(f.Fields, fd)
	return fd
}

func (f *Form) Text(label, v string) *Field {
	fd := &Field{Label: label, Kind: FieldText, Input: &TextInput{}}
	fd.Input.SetValue(v)
	return f.add(fd)
}

// Secret is a password field: painted masked, the placeholder names the
// stored secret (the service re-attaches an empty or masked value).
func (f *Form) Secret(label, v, placeholder string) *Field {
	fd := &Field{Label: label, Kind: FieldSecret, Input: &TextInput{Placeholder: placeholder}}
	fd.Input.SetValue(v)
	return f.add(fd)
}

func (f *Form) Toggle(label string, on bool) *Field {
	return f.add(&Field{Label: label, Kind: FieldToggle, On: on})
}

func (f *Form) Choice(label string, choices []string, sel int) *Field {
	return f.add(&Field{Label: label, Kind: FieldChoice, Choices: choices, Choice: sel})
}

func (f *Form) Combo(label, v string, choices []string) *Field {
	fd := &Field{Label: label, Kind: FieldCombo, Choices: choices, Choice: -1, Input: &TextInput{}}
	fd.Input.SetValue(v)
	return f.add(fd)
}

// Multi is a tick-list field (the desktop's multi-select): any number of
// the choices; an empty pick means all of them, and allText says so in
// the value cell.
func (f *Form) Multi(label string, choices, picked []string, allText string) *Field {
	fd := &Field{Label: label, Kind: FieldMulti, Choices: choices, AllText: allText}
	for _, p := range picked {
		if fd.has(p) {
			fd.Picked = append(fd.Picked, p)
		}
	}
	return f.add(fd)
}

// has reports whether c is one of the field's choices.
func (fd *Field) has(c string) bool {
	for _, x := range fd.Choices {
		if x == c {
			return true
		}
	}
	return false
}

// picked reports whether c is ticked.
func (fd *Field) picked(c string) bool {
	for _, x := range fd.Picked {
		if x == c {
			return true
		}
	}
	return false
}

// togglePick ticks or unticks c — immediately (a tick is the value; there
// is nothing to confirm).
func (fd *Field) togglePick(c string) {
	if fd.picked(c) {
		kept := fd.Picked[:0]
		for _, x := range fd.Picked {
			if x != c {
				kept = append(kept, x)
			}
		}
		fd.Picked = kept
	} else {
		fd.Picked = append(fd.Picked, c)
	}
}

// summary is the value cell's text: the ticked choices in catalog order,
// or the all-text while nothing is ticked.
func (fd *Field) summary() string {
	if len(fd.Picked) == 0 {
		return fd.AllText
	}
	var parts []string
	for _, c := range fd.Choices {
		if fd.picked(c) {
			parts = append(parts, c)
		}
	}
	return strings.Join(parts, ", ")
}

func (f *Form) Info(label, text string) *Field {
	return f.add(&Field{Label: label, Kind: FieldInfo, Text: text})
}

// SetFields replaces the rows (a type switch in an editor) and keeps
// the fold at the top. The keys never land on a hidden row: when the
// focused index is hidden or gone on the new page, the first visible
// field takes them (the buttons keep them only when they had them).
func (f *Form) SetFields(fields []*Field) {
	f.Fields = fields
	f.off = 0
	f.closeDrops()
	if f.sel >= len(fields) {
		f.sel = len(fields) - 1
	}
	if f.sel >= 0 && f.Fields[f.sel].Hidden {
		f.sel = -1
		for i, fd := range fields {
			if !fd.Hidden {
				f.sel = i
				break
			}
		}
		// The ring follows the keys: a seated field clears the button
		// focus, no visible field hands them to the first button.
		if f.sel >= 0 {
			if f.OnTake != nil {
				f.OnTake()
			}
		} else if f.OnLeave != nil {
			f.OnLeave(true)
		}
	}
}

// FocusedField answers the field that holds the keys (nil when the
// dialog's buttons do).
func (f *Form) FocusedField() *Field {
	if f.sel < 0 || f.sel >= len(f.Fields) {
		return nil
	}
	return f.Fields[f.sel]
}

// Focus seats the keys on one field (a validation names its field) — the
// buttons lose the painted focus with it.
func (f *Form) Focus(target *Field) {
	for i, fd := range f.Fields {
		if fd == target && !fd.Hidden {
			f.sel = i
			if f.OnTake != nil {
				f.OnTake()
			}
			return
		}
	}
}

// TakeFocus seats the keys on the first (or last) visible field — the
// ring's seam from the buttons back into the form.
func (f *Form) TakeFocus(last bool) {
	f.sel = -1
	if f.OnTake != nil {
		f.OnTake()
	}
	if last {
		for i := len(f.Fields) - 1; i >= 0; i-- {
			if !f.Fields[i].Hidden {
				f.sel = i
				return
			}
		}
		return
	}
	for i, fd := range f.Fields {
		if !fd.Hidden {
			f.sel = i
			return
		}
	}
}

// Release hands the keys back to the dialog's buttons.
func (f *Form) Release() {
	f.sel = -1
	f.closeDrops()
}

func (f *Form) closeDrops() {
	for _, fd := range f.Fields {
		fd.drop, fd.query = false, ""
	}
}

// Attach seats the form in a dialog under the ring law: the fields and
// the buttons are one Tab ring in visual order — Tab off the last field
// hands the keys to the FIRST button, Backtab off the first to the
// LAST; Tab on the last button and Backtab on the first hand them back
// to the fields. Enter on the last text field fires the dialog's last
// button (the form submits). While a field holds the keys the content
// sees every key first; Esc with no dropdown open is the dialog's own
// cancel. The first field starts with the keys.
func (f *Form) Attach(d *Dialog) {
	f.OnLeave = func(forward bool) {
		if n := len(d.Buttons); n > 0 {
			if forward {
				d.focusBtn = 0
			} else {
				d.focusBtn = n - 1
			}
		}
	}
	f.OnSubmit = func() {
		if n := len(d.Buttons); n > 0 {
			d.Buttons[n-1].Action()
		}
	}
	f.OnTake = func() { d.focusBtn = -1 }
	d.focusBtn = -1
	d.OnKey = func(k KeyEvent, _ *Dialog) bool {
		if f.sel >= 0 {
			return f.HandleKey(k)
		}
		last := len(d.Buttons) - 1
		if k.Key == KeyTab && d.focusBtn == last {
			f.TakeFocus(false)
			return true
		}
		if k.Key == KeyBacktab && d.focusBtn <= 0 {
			f.TakeFocus(true)
			return true
		}
		return false
	}
	f.TakeFocus(false)
}

// PasteTarget answers the text input pasted text goes to (nil when the
// keys are not on a text field or a dropdown is open).
func (f *Form) PasteTarget() *TextInput {
	fd := f.FocusedField()
	if fd == nil || fd.drop || fd.Input == nil {
		return nil
	}
	return fd.Input
}

// walk moves the keys dir fields over the visible ones; off the last it
// submits when submit is set, else hands the keys to the buttons; off
// the first it hands them to the buttons backwards.
func (f *Form) walk(dir int, submit bool) {
	f.closeDrops()
	for i := f.sel + dir; i >= 0 && i < len(f.Fields); i += dir {
		if f.Fields[i].Hidden {
			continue
		}
		f.sel = i
		return
	}
	if submit && dir > 0 && f.OnSubmit != nil {
		f.OnSubmit() // the field keeps the keys: a failed validation names its field
		return
	}
	f.sel = -1
	if f.OnLeave != nil {
		f.OnLeave(dir > 0)
	}
}

// Unfold is the request to list a field's choices: OnOpen may fill them
// first (synchronously) or dial for them and call ShowDrop from the
// verdict.
func (f *Form) Unfold(fd *Field) {
	if fd.OnOpen != nil {
		fd.OnOpen(fd)
	}
	f.ShowDrop(fd)
}

// ShowDrop opens the list with whatever choices the field has now; the
// pick lands on the current value, else the first row.
func (f *Form) ShowDrop(fd *Field) {
	if f.FocusedField() != fd || len(fd.Choices) == 0 {
		return
	}
	fd.query = ""
	fd.refilter()
	if len(fd.shown) == 0 {
		return
	}
	fd.drop = true
	// The highlight lands on the current value: a combo's typed text, a
	// choice's own index.
	cur, curIdx := fd.Value(), fd.Choice
	for i, ci := range fd.shown {
		if fd.Choices[ci] == cur || (fd.Kind == FieldChoice && ci == curIdx) {
			fd.pick = i
			break
		}
	}
}

// chooseShown seats the highlighted row as the field's value.
func (fd *Field) chooseShown() {
	if fd.pick < 0 || fd.pick >= len(fd.shown) {
		return
	}
	ci := fd.shown[fd.pick]
	fd.Choice = ci
	if fd.OnPick != nil {
		fd.OnPick(fd, fd.Choices[ci])
	} else if fd.Input != nil {
		fd.Input.SetValue(fd.Choices[ci])
	}
	fd.drop, fd.query = false, ""
	fd.fire()
}

func (f *Form) dropKey(k KeyEvent, fd *Field) bool {
	n := len(fd.shown)
	switch k.Key {
	case KeyEsc:
		fd.drop, fd.query = false, ""
	case KeyUp:
		fd.movePick(-1)
	case KeyDown:
		fd.movePick(1)
	case KeyPgUp:
		fd.movePick(-dropRows)
	case KeyPgDn:
		fd.movePick(dropRows)
	case KeyHome:
		if n > 0 {
			fd.pick = 0
		}
	case KeyEnd:
		if n > 0 {
			fd.pick = n - 1
		}
	case KeyEnter, KeyTab:
		if fd.Kind == FieldMulti {
			fd.drop, fd.query = false, "" // the ticks are the value; Enter only closes
			fd.fire()
		} else {
			fd.chooseShown()
		}
		if k.Key == KeyTab {
			f.walk(1, false)
		}
	case KeyRune:
		switch {
		case k.Rune == ' ' && k.Mod == 0 && fd.Kind == FieldChoice:
			fd.chooseShown()
		case k.Rune == ' ' && k.Mod == 0 && fd.Kind == FieldMulti:
			// Space ticks the highlighted row and keeps the list open.
			if fd.pick >= 0 && fd.pick < len(fd.shown) {
				fd.togglePick(fd.Choices[fd.shown[fd.pick]])
				fd.fire()
			}
		case k.Mod == 0 || k.Mod == ModShift:
			if q := string(printable([]rune{k.Rune})); q != "" {
				fd.query += q
				fd.refilter()
			}
		}
	case KeyBackspace:
		q := []rune(fd.query)
		if len(q) == 0 {
			fd.drop = false
		} else {
			fd.query = string(q[:len(q)-1])
			fd.refilter()
		}
	}
	return true // an open list swallows everything else (the modal's law)
}

func (f *Form) HandleKey(k KeyEvent) bool {
	fd := f.FocusedField()
	if fd == nil {
		return false
	}
	if fd.drop {
		return f.dropKey(k, fd)
	}
	space := k.Key == KeyRune && k.Rune == ' ' && k.Mod == 0
	switch fd.Kind {
	case FieldText, FieldSecret, FieldCombo:
		switch k.Key {
		case KeyUp, KeyBacktab:
			f.walk(-1, false)
			return true
		case KeyDown:
			// A combo's Down asks for its list — with the choices it has,
			// or through OnOpen when a picker dials for them.
			if fd.Kind == FieldCombo && (len(fd.Choices) > 0 || fd.OnOpen != nil) {
				f.Unfold(fd)
			} else {
				f.walk(1, false)
			}
			return true
		case KeyTab:
			f.walk(1, false)
			return true
		case KeyEnter:
			if fd.Kind == FieldCombo {
				for i, c := range fd.Choices {
					if c == fd.Value() {
						fd.Choice = i
						break
					}
				}
			}
			f.walk(1, true)
			return true
		case KeyEsc:
			return false // the dialog's cancel
		}
		fd.Input.HandleKey(k)
		return true
	case FieldToggle:
		switch {
		case space || k.Key == KeyEnter:
			fd.On = !fd.On
			fd.fire()
		case k.Key == KeyLeft:
			fd.On = false
			fd.fire()
		case k.Key == KeyRight:
			fd.On = true
			fd.fire()
		case k.Key == KeyUp || k.Key == KeyBacktab:
			f.walk(-1, false)
		case k.Key == KeyDown || k.Key == KeyTab:
			f.walk(1, false)
		default:
			return false
		}
		return true
	case FieldChoice:
		switch {
		case k.Key == KeyLeft:
			fd.cycle(-1)
		case k.Key == KeyRight:
			fd.cycle(1)
		case k.Key == KeyDown || k.Key == KeyEnter || space:
			f.Unfold(fd)
		case k.Key == KeyUp || k.Key == KeyBacktab:
			f.walk(-1, false)
		case k.Key == KeyTab:
			f.walk(1, false)
		default:
			return false
		}
		return true
	case FieldMulti:
		switch {
		case k.Key == KeyDown || k.Key == KeyEnter || space:
			f.Unfold(fd)
		case k.Key == KeyUp || k.Key == KeyBacktab:
			f.walk(-1, false)
		case k.Key == KeyTab:
			f.walk(1, false)
		case k.Key == KeyLeft || k.Key == KeyRight:
			// a tick-list has no cycle: the arrows are inert, not a walk
		default:
			return false
		}
		return true
	default: // FieldInfo: the row is a stop on the walk only
		switch k.Key {
		case KeyUp, KeyBacktab, KeyLeft:
			f.walk(-1, false)
			return true
		case KeyDown, KeyTab, KeyRight:
			f.walk(1, false)
			return true
		case KeyEnter:
			f.walk(1, true)
			return true
		}
		return false
	}
}

// rows is how many screen rows a field takes (its hint rows included).
func (f *Form) rows(fd *Field) int {
	if fd.Hint == "" {
		return 1
	}
	return 1 + len(f.hintLines(fd))
}

// hintLines is a hint's painted rows: wrapped at HintW when the form
// names one (the dialog's nominal width — the same rows on every screen
// wide enough, and the count the fold and the dialog's height reserve),
// narrowed to the form's own width on a narrower terminal (fitHints — a
// dialog's Measure sizes the box to these rows), else the one row the
// painter cuts at the edge.
func (f *Form) hintLines(fd *Field) []string {
	hw := f.hintW
	if hw <= 0 {
		hw = f.HintW
	}
	if hw <= 0 {
		return []string{fd.Hint}
	}
	return wrapText(fd.Hint, hw)
}

// fitHints narrows the wrap width to the form's actual width — the rows
// a small terminal draws are the rows its dialog reserved (the dialog's
// Measure runs this with the width it is about to be given, Draw runs it
// with the width it got).
func (f *Form) fitHints(w int) {
	f.hintW = f.HintW
	if f.HintW > 0 && w > 0 && w < f.HintW {
		f.hintW = w
	}
}

// Rows is the visible row count at the form's current hint width.
func (f *Form) Rows() int {
	n := 0
	for _, fd := range f.Fields {
		if !fd.Hidden {
			n += f.rows(fd)
		}
	}
	return n
}

// autoLabelW is the widest label among the visible fields — the same
// column on every row and across the fold, so a language's longest label
// is whole wherever the walk stands.
func (f *Form) autoLabelW() int {
	w := 0
	for _, fd := range f.Fields {
		if !fd.Hidden {
			w = max(w, StringWidth(fd.Label))
		}
	}
	return w
}

// clampFold keeps the focused field inside the fold.
func (f *Form) clampFold(h int) {
	if f.sel < 0 {
		return
	}
	if f.sel < f.off {
		f.off = f.sel
	}
	for f.off <= f.sel {
		used, found := 0, false
		for i := f.off; i < len(f.Fields); i++ {
			if f.Fields[i].Hidden {
				continue
			}
			if i == f.sel {
				found = used+f.rows(f.Fields[i]) <= h
				break
			}
			used += f.rows(f.Fields[i])
		}
		if found {
			return
		}
		f.off++ // the selection sits below the fold: lift the fold one field
	}
}

func (f *Form) Draw(s *Screen) {
	x, y, w, h := f.Rect()
	if w < 10 || h < 1 {
		return
	}
	f.fitHints(w)
	if f.off >= len(f.Fields) {
		f.off = 0
	}
	f.rowY = map[int]int{}
	f.clampFold(h)
	lw := f.LabelW
	if lw <= 0 {
		lw = f.autoLabelW() // the language's own longest label whole
	}
	// the label column keeps at least 24 cells for the value column
	lw = min(lw, max(w-24, 6))
	vx, vw := x+lw+1, w-lw-1
	f.last = [2]int{vx, vw}
	yy, more := y, false
	for i, fd := range f.Fields {
		if fd.Hidden || i < f.off {
			continue
		}
		if yy+f.rows(fd) > y+h {
			more = true
			break
		}
		f.rowY[i] = yy
		f.drawField(s, i, fd, x, yy, w, lw, vx, vw)
		yy += f.rows(fd)
	}
	// The fold's edges: a marker where more fields sit above or below.
	if f.off > 0 && y < y+h {
		s.TextRight(x+w-1, y, string(glUp), stDim())
	}
	if more && y+h-1 >= y {
		s.TextRight(x+w-1, y+h-1, string(glDown), stDim())
	}
	f.drawDrop(s, y, h, vx, vw)
}

func (f *Form) drawField(s *Screen, i int, fd *Field, x, yy, w, lw, vx, vw int) {
	focused := i == f.sel
	lst := stDim()
	if focused {
		lst = stAccent()
	}
	s.Text(x, yy, truncateFits(fd.Label, lw), lst)
	if vw >= 2 && focused {
		s.FillRect(vx, yy, vw, 1, stSel())
	}
	switch fd.Kind {
	case FieldText, FieldSecret, FieldCombo:
		if vw < 3 {
			break
		}
		if fd.drop {
			// The open list's filter: the query with its caret, so the
			// user sees what the rows are being narrowed by.
			s.Text(vx+1, yy, truncateFits(fd.query, vw-3), stSel().Bold())
			s.SetCell(vx+1+StringWidth(truncateFits(fd.query, vw-3)), yy, ' ', Style{Bg: theme.SelBg, Attrs: AttrReverse})
			break
		}
		fd.Input.Mask = 0
		if fd.Kind == FieldSecret {
			fd.Input.Mask = glDot
		}
		fd.Input.Style = stPlain()
		fd.Input.Focused = focused
		if focused {
			fd.Input.Style = Style{Fg: theme.Bright, Bg: theme.SelBg}
		}
		fd.Input.SetRect(vx+1, yy, vw-2, 1)
		fd.Input.Draw(s)
	case FieldToggle:
		if vw < 4 {
			break
		}
		box, state := "[ ]", i18n.T("tui.toggle.off")
		st := Style{Fg: theme.Bright}
		if fd.On {
			box, state, st = "[x]", i18n.T("tui.toggle.on"), Style{Fg: theme.Ok}
		}
		if focused {
			st.Bg = theme.SelBg
		}
		s.Text(vx+1, yy, box+" "+state, st)
	case FieldChoice, FieldMulti:
		if vw < 4 {
			break
		}
		st := stPlain()
		if fd.ValueStyle != nil {
			st = fd.ValueStyle(fd)
		}
		if focused {
			st.Bg = theme.SelBg
		}
		val := fd.show(fd.ChoiceText())
		if fd.Kind == FieldMulti {
			val = fd.summary()
		}
		s.Text(vx+1, yy, truncateFits(val, vw-4), st)
		ds := stDim()
		if focused {
			ds = stSel()
		}
		s.Text(vx+vw-2, yy, string(glDown), ds)
	default:
		if vw >= 2 {
			st := stPlain()
			if focused {
				st = stSel()
			}
			s.Text(vx+1, yy, truncateFits(fd.Text, vw-2), st)
		}
	}
	if fd.Hint != "" && w > 0 {
		for i, hl := range f.hintLines(fd) {
			s.Text(x, yy+1+i, truncateFits(hl, w), stDim())
		}
	}
}

// drawDrop paints the focused field's open list over the rows below it
// (above, when the fold's bottom is too close), the pick on the bar.
func (f *Form) drawDrop(s *Screen, y, h, vx, vw int) {
	fd := f.FocusedField()
	if fd == nil || !fd.drop || vw < 6 {
		return
	}
	ry, ok := f.rowY[f.sel]
	if !ok {
		return
	}
	n := min(len(fd.shown), dropRows)
	top := ry + f.rows(fd)
	if top+n+2 > y+h {
		top = ry - (n + 2)
	}
	if top < y {
		top = y
	}
	bs := Style{Fg: theme.BorderModal}
	s.FillRect(vx, top, vw, n+2, Style{Bg: theme.Overlay})
	s.HLine(vx, top, vw, glHoriz, bs)
	s.HLine(vx, top+n+1, vw, glHoriz, bs)
	s.VLine(vx, top+1, n, glVert, bs)
	s.VLine(vx+vw-1, top+1, n, glVert, bs)
	fd.dropOff = clampWindow(fd.dropOff, fd.pick, len(fd.shown), n)
	for vi := range n {
		ri := fd.dropOff + vi
		if ri >= len(fd.shown) {
			break
		}
		yy := top + 1 + vi
		st := Style{Fg: theme.Bright}
		if ri == fd.pick {
			s.FillRect(vx+1, yy, vw-2, 1, stSel())
			st = stSel()
		}
		choice := fd.Choices[fd.shown[ri]]
		tx, tw := vx+2, vw-4
		if fd.Kind == FieldMulti {
			// the table's gutter grammar: a mark on the ticked rows
			if fd.picked(choice) {
				s.SetCell(tx, yy, glMark, st)
			}
			tx, tw = tx+2, tw-2
		}
		s.Text(tx, yy, truncateFits(fd.show(choice), tw), st)
	}
}

// fieldAtY maps a screen row to the field painted there.
func (f *Form) fieldAtY(yy int) int {
	for i, ry := range f.rowY {
		if yy >= ry && yy < ry+f.rows(f.Fields[i]) {
			return i
		}
	}
	return -1
}

// dropRect answers the open dropdown's list rows' geometry (top row and
// count), mirroring drawDrop.
func (f *Form) dropRect(fd *Field) (top, n int, ok bool) {
	ry, have := f.rowY[f.sel]
	if !have {
		return 0, 0, false
	}
	_, y, _, h := f.Rect()
	n = min(len(fd.shown), dropRows)
	top = ry + f.rows(fd)
	if top+n+2 > y+h {
		top = ry - (n + 2)
	}
	if top < y {
		top = y
	}
	return top, n, true
}

func (f *Form) HandleMouse(m MouseEvent) bool {
	x, y, w, h := f.Rect()
	if m.X < x || m.X >= x+w || m.Y < y || m.Y >= y+h {
		return false
	}
	if fd := f.FocusedField(); fd != nil && fd.drop {
		top, n, _ := f.dropRect(fd)
		switch m.Type {
		case MouseWheelUp:
			fd.movePick(-1)
		case MouseWheelDown:
			fd.movePick(1)
		case MousePress:
			row := m.Y - top - 1
			if row >= 0 && row < n && fd.dropOff+row < len(fd.shown) {
				fd.pick = fd.dropOff + row
				if fd.Kind == FieldMulti {
					fd.togglePick(fd.Choices[fd.shown[fd.pick]]) // a click ticks; the list stays open
					fd.fire()
				} else {
					fd.chooseShown()
				}
			} else {
				fd.drop, fd.query = false, ""
			}
		}
		return true
	}
	if m.Type != MousePress {
		return true
	}
	i := f.fieldAtY(m.Y)
	if i < 0 || i >= len(f.Fields) {
		return true
	}
	f.sel = i
	if f.OnTake != nil {
		f.OnTake()
	}
	switch fd := f.Fields[i]; fd.Kind {
	case FieldToggle:
		fd.On = !fd.On
		fd.fire()
	case FieldChoice, FieldCombo, FieldMulti:
		f.Unfold(fd)
	}
	return true
}
