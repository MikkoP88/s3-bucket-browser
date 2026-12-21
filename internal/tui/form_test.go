package tui

import (
	"strings"
	"testing"
)

// The Form's field grammars, driven through HandleKey the way a dialog's
// content hands keys over — every kind's keys, the dropdown's filter, the
// multi field's tick law, and the Tab ring Attach forms with a dialog's
// buttons.

// formRig is a form attached to a bare dialog with two buttons — the shape
// promptForm and the editors seat.
func formRig(fields ...*Field) (*Form, *Dialog) {
	f := NewForm()
	f.Fields = append(f.Fields, fields...)
	d := &Dialog{Title: "rig", Buttons: []DialogButton{{Label: "Cancel"}, {Label: "OK"}}}
	f.Attach(d)
	return f, d
}

func choicesOf(names ...string) []string { return append([]string(nil), names...) }

// typeForm types s into the form as plain runes.
func typeForm(f *Form, s string) {
	for _, r := range s {
		f.HandleKey(key(r))
	}
}

// TestFormMultiGrammar pins the tick-list field: Down/Enter/Space open the
// list, Space ticks the highlighted row and keeps the list open, typing
// filters, Backspace widens, Enter/Tab close (Tab walks on), the summary
// is the ticked choices in catalog order or the all-text, and a picked
// value outside the catalog never seats.
func TestFormMultiGrammar(t *testing.T) {
	fd := &Field{Label: "Areas", Kind: FieldMulti, Choices: choicesOf("transfer", "listing", "settings"), AllText: "All areas"}
	fd.Picked = []string{"listing"}
	after := &Field{Label: "Note", Kind: FieldText, Input: &TextInput{}}
	fired := 0
	fd.Changed = func(*Field) { fired++ }
	f, _ := formRig(fd, after)

	if got := fd.summary(); got != "listing" {
		t.Fatalf("summary must be the ticked choice, got %q", got)
	}
	if fd.Picked[0] != "listing" || fd.picked("transfer") {
		t.Fatalf("the seeded pick must seat: %v", fd.Picked)
	}

	// Down opens the list on the first row; Space ticks it, the list stays.
	f.HandleKey(KeyEvent{Key: KeyDown})
	if !fd.drop || len(fd.shown) != 3 || fd.pick != 0 {
		t.Fatalf("Down must open the list on every row, got drop=%v shown=%v pick=%d", fd.drop, fd.shown, fd.pick)
	}
	f.HandleKey(key(' '))
	if fd.Picked[0] != "listing" || len(fd.Picked) != 2 || !fd.picked("transfer") || !fd.drop {
		t.Fatalf("Space must tick the highlighted row and keep the list open: %v drop=%v", fd.Picked, fd.drop)
	}
	if got := fd.summary(); got != "transfer, listing" {
		t.Fatalf("the summary is in catalog order, got %q", got)
	}
	if fired != 1 {
		t.Fatalf("a tick fires Changed once, got %d", fired)
	}

	// Typing filters to the matching rows (a substring match); Backspace
	// widens back; an emptied query lists every row and keeps the list.
	f.HandleKey(KeyEvent{Key: KeyDown}) // the open list's arrow moves the highlight
	if fd.pick != 1 {
		t.Fatalf("Down on the open list must move the highlight, got %d", fd.pick)
	}
	typeForm(f, "ti")
	if fd.query != "ti" || len(fd.shown) != 2 || fd.Choices[fd.shown[0]] != "listing" || fd.Choices[fd.shown[1]] != "settings" || fd.pick != 0 {
		t.Fatalf("the query \"ti\" must list its two rows from the top, got %q %v pick=%d", fd.query, fd.shown, fd.pick)
	}
	f.HandleKey(KeyEvent{Key: KeyBackspace})
	if fd.query != "t" || len(fd.shown) != 3 {
		t.Fatalf("Backspace must widen the query, got %q %v", fd.query, fd.shown)
	}
	f.HandleKey(KeyEvent{Key: KeyBackspace})
	if fd.query != "" || len(fd.shown) != 3 || !fd.drop {
		t.Fatalf("an emptied query must list every row and keep the list open, got %q %v drop=%v", fd.query, fd.shown, fd.drop)
	}

	// End + Space ticks the last row; Enter closes and fires.
	f.HandleKey(KeyEvent{Key: KeyEnd})
	if fd.pick != 2 {
		t.Fatalf("End must highlight the last row, got %d", fd.pick)
	}
	f.HandleKey(key(' '))
	if !fd.picked("settings") || !fd.drop {
		t.Fatalf("End + Space must tick the last row and keep the list open: %v", fd.Picked)
	}
	fired = 0
	f.HandleKey(KeyEvent{Key: KeyEnter})
	if fd.drop || fired != 1 {
		t.Fatalf("Enter must close the list and fire once, got drop=%v fired=%d", fd.drop, fired)
	}
	if got := fd.summary(); got != "transfer, listing, settings" {
		t.Fatalf("every row ticked must read in catalog order, got %q", got)
	}

	// Tab off the list: closes, walks to the next field.
	f.HandleKey(KeyEvent{Key: KeyDown})
	f.HandleKey(KeyEvent{Key: KeyHome})
	f.HandleKey(key(' ')) // unticks transfer
	if fd.picked("transfer") || len(fd.Picked) != 2 {
		t.Fatalf("Space on a ticked row must untick it: %v", fd.Picked)
	}
	f.HandleKey(KeyEvent{Key: KeyTab})
	if fd.drop || f.FocusedField() != after {
		t.Fatalf("Tab must close the list and walk on, got drop=%v focus=%v", fd.drop, f.FocusedField())
	}

	// Esc on an open list closes the list only — the dialog's cancel is the
	// caller's (HandleKey answers true: the modal keeps the key).
	f.TakeFocus(false)
	f.HandleKey(KeyEvent{Key: KeyDown})
	if !f.HandleKey(KeyEvent{Key: KeyEsc}) || fd.drop {
		t.Fatal("Esc must close the list and stay the modal's key")
	}

	// PgDn/PgUp step the highlight by a page and clamp at the ends.
	f.HandleKey(KeyEvent{Key: KeyDown})
	f.HandleKey(KeyEvent{Key: KeyPgDn})
	if fd.pick != 2 {
		t.Fatalf("PgDn must clamp at the last row, got %d", fd.pick)
	}
	f.HandleKey(KeyEvent{Key: KeyPgUp})
	if fd.pick != 0 {
		t.Fatalf("PgUp must clamp at the first row, got %d", fd.pick)
	}

	// A picked value outside the catalog never seats; an empty pick reads
	// the all-text.
	f2 := NewForm()
	m2 := f2.Multi("Levels", choicesOf("info", "warn"), []string{"zzz", "warn"}, "All")
	if len(m2.Picked) != 1 || m2.Picked[0] != "warn" {
		t.Fatalf("an unknown picked value must be dropped, got %v", m2.Picked)
	}
	m2.togglePick("warn")
	if got := m2.summary(); got != "All" {
		t.Fatalf("nothing ticked must read the all-text, got %q", got)
	}
}

// TestFormChoiceToggleInfoGrammar pins the choice field (arrows cycle,
// the list picks, Space picks on the list), the toggle (Space/Enter flip,
// Left/Right set, the arrows walk) and the info row (a stop on the walk
// only).
func TestFormChoiceToggleInfoGrammar(t *testing.T) {
	ch := &Field{Label: "Policy", Kind: FieldChoice, Choices: choicesOf("Ask", "Overwrite", "Skip"), Choice: 0}
	tg := &Field{Label: "Read-only", Kind: FieldToggle}
	info := &Field{Label: "Secret store", Kind: FieldInfo, Text: "Windows Credential Manager"}
	cycled := 0
	ch.Changed = func(*Field) { cycled++ }
	flipped := 0
	tg.Changed = func(*Field) { flipped++ }
	f, d := formRig(ch, tg, info)

	if f.FocusedField() != ch || d.focusBtn != -1 {
		t.Fatalf("Attach must seat the keys on the first field, got %v btn=%d", f.FocusedField(), d.focusBtn)
	}
	f.HandleKey(KeyEvent{Key: KeyRight})
	if ch.Choice != 1 || cycled != 1 {
		t.Fatalf("Right must cycle the choice and fire, got %d fired=%d", ch.Choice, cycled)
	}
	f.HandleKey(KeyEvent{Key: KeyLeft})
	f.HandleKey(KeyEvent{Key: KeyLeft})
	if ch.Choice != 2 {
		t.Fatalf("Left must cycle backwards past the end, got %d", ch.Choice)
	}
	// Down lists; a typed query filters; Enter seats the highlighted row.
	f.HandleKey(KeyEvent{Key: KeyDown})
	if !ch.drop || ch.pick != 2 { // the list lands on the current value
		t.Fatalf("the list must open on the current value, got drop=%v pick=%d", ch.drop, ch.pick)
	}
	f.HandleKey(key('a'))
	if len(ch.shown) != 1 || ch.Choices[ch.shown[0]] != "Ask" {
		t.Fatalf("the query must filter the list, got %v", ch.shown)
	}
	f.HandleKey(KeyEvent{Key: KeyEnter})
	if ch.drop || ch.Choice != 0 || ch.ChoiceText() != "Ask" || cycled != 4 {
		t.Fatalf("Enter must seat the highlighted row, got drop=%v choice=%d fired=%d", ch.drop, ch.Choice, cycled)
	}
	// Space on the open list picks too (the choice kind's grammar).
	f.HandleKey(KeyEvent{Key: KeyDown})
	f.HandleKey(KeyEvent{Key: KeyEnd})
	f.HandleKey(key(' '))
	if ch.Choice != 2 || ch.drop {
		t.Fatalf("Space must pick the highlighted row off the list, got %d drop=%v", ch.Choice, ch.drop)
	}
	// A stray rune on a closed choice is not the field's: the modal's law.
	if f.HandleKey(key('x')) {
		t.Fatal("a closed choice field must not claim a rune")
	}

	// Tab walks to the toggle (Down on a choice is the list); Space flips;
	// Left/Right set; Up/Backtab walk.
	f.HandleKey(KeyEvent{Key: KeyDown})
	if !ch.drop {
		t.Fatal("Down on a closed choice must open its list")
	}
	f.HandleKey(KeyEvent{Key: KeyEsc})
	f.HandleKey(KeyEvent{Key: KeyTab})
	if f.FocusedField() != tg {
		t.Fatalf("Tab must walk to the toggle, got %v", f.FocusedField())
	}
	f.HandleKey(key(' '))
	if !tg.On || flipped != 1 {
		t.Fatalf("Space must flip the toggle on, got on=%v fired=%d", tg.On, flipped)
	}
	f.HandleKey(KeyEvent{Key: KeyEnter})
	if tg.On || flipped != 2 {
		t.Fatalf("Enter must flip the toggle back off, got on=%v fired=%d", tg.On, flipped)
	}
	f.HandleKey(KeyEvent{Key: KeyLeft})
	if tg.On || flipped != 3 {
		t.Fatalf("Left must switch off (and say so), got on=%v fired=%d", tg.On, flipped)
	}
	f.HandleKey(KeyEvent{Key: KeyRight})
	if !tg.On || flipped != 4 {
		t.Fatalf("Right must switch on, got on=%v fired=%d", tg.On, flipped)
	}
	if f.HandleKey(key('x')) {
		t.Fatal("a rune is not the toggle's")
	}
	f.HandleKey(KeyEvent{Key: KeyTab})
	if f.FocusedField() != info {
		t.Fatalf("Tab must walk to the info row, got %v", f.FocusedField())
	}
	if f.HandleKey(key('x')) {
		t.Fatal("an info row must not claim a rune")
	}
	// Enter on the info row walks forward with submit: off the last field
	// that fires the dialog's last button and the field keeps the keys (a
	// failed validation names its field).
	fired := 0
	d.Buttons[1].Action = func() { fired++ }
	f.HandleKey(KeyEvent{Key: KeyEnter})
	if fired != 1 || f.FocusedField() != info || d.focusBtn != -1 {
		t.Fatalf("Enter off the last field must fire the dialog's last button and keep the keys on the field, got fired=%d focus=%v btn=%d", fired, f.FocusedField(), d.focusBtn)
	}
	// Tab off the last field hands the keys to the FIRST button; Tab on the
	// last button and Backtab on the first hand them back to the fields —
	// the dialog's own keys once the buttons hold them.
	f.TakeFocus(false)
	d.HandleKey(KeyEvent{Key: KeyUp})
	if f.FocusedField() != nil || d.focusBtn != 1 {
		t.Fatalf("Up off the first field must hand the keys to the LAST button, got focus=%v btn=%d", f.FocusedField(), d.focusBtn)
	}
	d.HandleKey(KeyEvent{Key: KeyBacktab})
	if d.focusBtn != 0 {
		t.Fatalf("Backtab must walk the buttons backwards, got %d", d.focusBtn)
	}
	d.HandleKey(KeyEvent{Key: KeyBacktab})
	if f.FocusedField() != info || d.focusBtn != -1 {
		t.Fatalf("Backtab on the first button must hand the keys back to the LAST field (the ring's visual order), got focus=%v btn=%d", f.FocusedField(), d.focusBtn)
	}
	d.HandleKey(KeyEvent{Key: KeyTab}) // off the info row (the keys sit on it)
	if f.FocusedField() != nil || d.focusBtn != 0 {
		t.Fatalf("Tab off the last field must hand the keys to the FIRST button, got focus=%v btn=%d", f.FocusedField(), d.focusBtn)
	}
	d.HandleKey(KeyEvent{Key: KeyTab})
	if d.focusBtn != 1 {
		t.Fatalf("Tab must walk the buttons forward, got %d", d.focusBtn)
	}
	d.HandleKey(KeyEvent{Key: KeyTab})
	if f.FocusedField() != ch || d.focusBtn != -1 {
		t.Fatalf("Tab on the last button must hand the keys back to the first field, got focus=%v btn=%d", f.FocusedField(), d.focusBtn)
	}
	// While a field holds the keys the dialog's other keys stay the
	// dialog's: Esc is its cancel.
	cancelled := false
	d.OnCancel = func() { cancelled = true }
	d.HandleKey(KeyEvent{Key: KeyEsc})
	if !cancelled {
		t.Fatal("Esc on a field without an open list must be the dialog's cancel")
	}
}

// TestFormHiddenFieldsAndFold pins the walker skipping hidden rows and
// the fold keeping the focused field on screen.
func TestFormHiddenFieldsAndFold(t *testing.T) {
	a := &Field{Label: "A", Kind: FieldText, Input: &TextInput{}}
	hidden := &Field{Label: "H", Kind: FieldText, Input: &TextInput{}, Hidden: true}
	c := &Field{Label: "C", Kind: FieldText, Input: &TextInput{}}
	f, _ := formRig(a, hidden, c)
	f.HandleKey(KeyEvent{Key: KeyDown})
	if f.FocusedField() != c {
		t.Fatalf("the walker must skip a hidden field, got %v", f.FocusedField())
	}
	f.HandleKey(KeyEvent{Key: KeyUp})
	if f.FocusedField() != a {
		t.Fatalf("the walker must skip a hidden field backwards too, got %v", f.FocusedField())
	}
	// Eight rows in a three-row fold: walking down lifts the fold so the
	// focused row stays inside; the painter marks the hidden edges.
	fields := make([]*Field, 8)
	for i := range fields {
		fields[i] = &Field{Label: "F" + string(rune('0'+i)), Kind: FieldText, Input: &TextInput{}}
	}
	f, _ = formRig(fields...)
	app := NewScreen(40, 3, nil)
	f.SetRect(0, 0, 40, 3)
	f.Draw(app)
	if f.off != 0 {
		t.Fatalf("the fold must start at the top, got %d", f.off)
	}
	for i := 0; i < 6; i++ {
		f.HandleKey(KeyEvent{Key: KeyDown})
	}
	if f.FocusedField() != fields[6] {
		t.Fatalf("the walk must reach the seventh field, got %v", f.FocusedField())
	}
	f.Draw(app)
	if f.off != 4 || f.rowY[6] < 0 || f.rowY[6] >= 3 {
		t.Fatalf("the focused field must sit inside the fold: off=%d rows=%v", f.off, f.rowY)
	}
	if !strings.Contains(strings.Join(app.PlainLines(), "\n"), string(glUp)) {
		t.Fatalf("the fold's top edge must carry the up marker:\n%s", strings.Join(app.PlainLines(), "\n"))
	}
}

// TestFormComboGrammar pins the combo field: Down opens the list (a
// plain text field walks instead), Enter on the last text field submits,
// the list's pick seats the text and fires.
func TestFormComboGrammar(t *testing.T) {
	cb := &Field{Label: "Path", Kind: FieldCombo, Choices: choicesOf(`/a`, `/b`, `/c`), Choice: -1, Input: &TextInput{}}
	cb.Input.SetValue("/b")
	picked := 0
	cb.OnPick = func(fd *Field, choice string) { picked++; fd.SetValue(choice + "!") }
	last := &Field{Label: "Last", Kind: FieldText, Input: &TextInput{}}
	f, d := formRig(cb, last)
	f.HandleKey(KeyEvent{Key: KeyDown})
	if !cb.drop || cb.pick != 1 {
		t.Fatalf("Down must open the combo list on the current value, got drop=%v pick=%d", cb.drop, cb.pick)
	}
	f.HandleKey(KeyEvent{Key: KeyDown})
	f.HandleKey(KeyEvent{Key: KeyEnter})
	if cb.drop || cb.Value() != "/c!" || picked != 1 {
		t.Fatalf("Enter must seat the pick through OnPick, got drop=%v value=%q picked=%d", cb.drop, cb.Value(), picked)
	}
	// Enter on the last text field submits: the dialog's last button.
	fired := 0
	d.Buttons[1].Action = func() { fired++ }
	f.HandleKey(KeyEvent{Key: KeyDown})
	if !cb.drop || cb.pick != 0 { // the list lands on the typed value's match... "/c!" matches no row: the first
		t.Fatalf("Down on a combo with its list closed must open the list again, got drop=%v pick=%d", cb.drop, cb.pick)
	}
	f.HandleKey(KeyEvent{Key: KeyEsc})
	if cb.drop {
		t.Fatal("Esc must close the list")
	}
	f.HandleKey(KeyEvent{Key: KeyTab})
	if f.FocusedField() != last {
		t.Fatalf("Tab must reach the last field, got %v", f.FocusedField())
	}
	f.HandleKey(KeyEvent{Key: KeyEnter})
	if fired != 1 {
		t.Fatalf("Enter on the last text field must submit, got %d", fired)
	}
	// A combo's text is typed; the dropdown's query is not the value.
	f.TakeFocus(false)
	f.HandleKey(KeyEvent{Key: KeyDown})
	f.HandleKey(key('a'))
	if cb.Value() != "/c!" || cb.query != "a" {
		t.Fatalf("typing into the open list must filter, not edit the value, got value=%q query=%q", cb.Value(), cb.query)
	}
}
