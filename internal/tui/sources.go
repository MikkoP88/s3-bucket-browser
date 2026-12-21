package tui

import (
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/MikkoP88/s3-bucket-browser/pkg/api"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/listing"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/profile"
)

// ── data sources: the editor, the rail menu, the verbs ────────────────────
//
// The desktop face's source editor (dialogs.js sourceEditor) in the
// terminal's grammar: one Form over Name, Type, the type's own fields and
// the accent color, a status line for the Test and Pick verdicts, and the
// footer verbs — Split (a legacy account-wide source only), Test, Save,
// Cancel. Every dial rides the service: TestS3Draft for S3 (the form's
// values, saved or not — masked secrets re-attach by name), RemoteListDraft
// for the remote and local engines. Pick lists the buckets the connection
// can see (the probe Test runs), and the folder fields list the subfolders
// of the typed path (".." walks up). The name is suggested from the
// connection details until the user types one — the same law as the
// desktop's.

// sourceTypes is the Type list in the desktop's order and wording.
var sourceTypes = []struct{ Type, Label string }{
	{profile.TypeS3, "Amazon S3 / S3-compatible"},
	{profile.TypeSFTP, "SFTP"},
	{profile.TypeSCP, "SCP (SFTP engine)"},
	{profile.TypeFTP, "FTP"},
	{profile.TypeFTPS, "FTPS"},
	{profile.TypeWebDAV, "WebDAV"},
	{profile.TypeWebDAVS, "WebDAVS (HTTPS)"},
	{profile.TypeLocal, "Local folder"},
}

// sourceColors is the desktop's SOURCE_COLORS; the choice row is painted
// in the color itself, so the list is its own swatch.
var sourceColors = []struct{ Name, Hex string }{
	{"blue", "#0b63ce"},
	{"green", "#1b7f3b"},
	{"red", "#b3261e"},
	{"amber", "#9a6700"},
	{"purple", "#7c3aed"},
	{"teal", "#0e7490"},
	{"pink", "#be185d"},
	{"gray", "#57606a"},
}

func hexRGB(hex string) Color {
	hex = strings.TrimPrefix(hex, "#")
	if len(hex) != 6 {
		return Color{}
	}
	v, err := strconv.ParseUint(hex, 16, 32)
	if err != nil {
		return Color{}
	}
	return RGB(uint8(v>>16), uint8(v>>8), uint8(v))
}

func typeIndex(t string) int {
	for i, st := range sourceTypes {
		if st.Type == t {
			return i
		}
	}
	return 0
}

func colorIndex(hex string) int {
	for i, c := range sourceColors {
		if strings.EqualFold(c.Hex, hex) {
			return i
		}
	}
	return 0
}

// upDir is the folder pickers' parent row.
const upDir = ".."

// sourceEdit is the editor dialog's state. Every mutation happens on the
// loop goroutine (the form IS the state — Save reads the fields at commit
// time, never a captured value); the dials run on workers and land their
// verdicts as messages.
type sourceEdit struct {
	b         *Browser
	form      *Form
	dlg       *Dialog
	stored    profile.Source // the stored (masked) view; zero for a new source
	status    string
	ok        bool // the status line's tone: verdict ok, else a failure
	dim       bool // the status line is a progress note (Listing…, Testing…)
	busy      bool // a Test, Pick or Save dial is in flight — one at a time
	nameTyped bool

	fName, fType, fColor *Field
	// s3
	fBucket, fEndpoint, fRegion, fAccess, fSecret, fToken, fPathStyle, fInsecure, fRO *Field
	// remote engines
	fHost, fPort, fUser, fPass, fRoot *Field
	// local
	fLocal *Field
}

// PasteTarget is the paste-owner road (activeInput): the form's focused
// text field.
func (ed *sourceEdit) PasteTarget() *TextInput { return ed.form.PasteTarget() }

// editSource opens the editor on one source (exists = a stored source;
// its secrets arrive masked and are re-attached by the service).
func (b *Browser) editSource(src profile.Source, exists bool) {
	ed := &sourceEdit{b: b, stored: src}
	f := NewForm()
	f.LabelW = 23
	f.HintW = 82 // the editor's nominal inner width: a hint wraps, never cut
	ed.form = f

	ed.fName = f.Text("Name", src.Name)
	labels := make([]string, len(sourceTypes))
	for i, st := range sourceTypes {
		labels[i] = st.Label
	}
	ed.fType = f.Choice("Type", labels, typeIndex(src.Type))

	s3 := src.S3
	ed.fBucket = f.Combo("Bucket", src.Bucket, nil)
	ed.fBucket.Input.Placeholder = "the bucket this source opens (required)"
	ed.fBucket.Hint = string(glDown) + " lists the buckets the connection can see (connects with the values below)"
	ed.fEndpoint = f.Text("Endpoint URL", "")
	ed.fEndpoint.Input.Placeholder = "https://s3.amazonaws.com (empty = AWS)"
	ed.fRegion = f.Text("Region", "")
	ed.fRegion.Input.Placeholder = "us-east-1"
	ed.fAccess = f.Text("Access key ID", "")
	ed.fSecret = f.Secret("Secret access key", "", "secret access key")
	ed.fToken = f.Secret("Session token", "", "optional (temporary credentials)")
	ed.fPathStyle = f.Toggle("Path-style addressing", false)
	ed.fInsecure = f.Toggle("Skip TLS verify", false)
	if s3 != nil {
		ed.fEndpoint.SetValue(s3.Endpoint)
		ed.fRegion.SetValue(s3.Region)
		ed.fAccess.SetValue(s3.AccessKeyID)
		if m := asciiSafe(s3.SecretKey); m != "" {
			ed.fSecret.Input.Placeholder = m // the stored mask names the stored secret
		}
		if m := asciiSafe(s3.SessionToken); m != "" {
			ed.fToken.Input.Placeholder = m
		}
		ed.fPathStyle.On, ed.fInsecure.On = s3.PathStyle, s3.Insecure
	}

	ed.fHost = f.Text("Host", src.Host)
	ed.fHost.Input.Placeholder = "server.example.com"
	ed.fPort = f.Text("Port", "")
	if src.Port != 0 {
		ed.fPort.SetValue(strconv.Itoa(src.Port))
	}
	ed.fPort.Input.Placeholder = "type default"
	ed.fUser = f.Text("Username", src.Username)
	ed.fPass = f.Secret("Password", "", "password")
	if src.Password != "" {
		ed.fPass.Input.Placeholder = asciiSafe(src.Password)
	}
	ed.fRoot = f.Combo("Start directory", src.Root, nil)
	ed.fRoot.Input.Placeholder = "starting directory (optional)"
	ed.fRoot.Hint = string(glDown) + " lists the folders under the typed path; .. walks up"

	ed.fLocal = f.Combo("Folder", src.LocalRoot, nil)
	ed.fLocal.Input.Placeholder = `C:\data or /home/user/data`
	ed.fLocal.Hint = string(glDown) + " lists the folders under the typed path; .. walks up"
	ed.fRO = f.Toggle("Read-only", src.ReadOnly)

	colors := make([]string, len(sourceColors))
	for i, c := range sourceColors {
		colors[i] = c.Name
	}
	ed.fColor = f.Choice("Accent color", colors, colorIndex(src.Color))
	ed.fColor.ValueStyle = func(fd *Field) Style {
		if fd.Choice >= 0 && fd.Choice < len(sourceColors) {
			return Style{Fg: hexRGB(sourceColors[fd.Choice].Hex)}
		}
		return stPlain()
	}

	// The name law: suggested from the connection details until the user
	// types one; clearing it re-enables the suggestion.
	ed.nameTyped = strings.TrimSpace(src.Name) != ""
	ed.fName.Changed = func(fd *Field) { ed.nameTyped = strings.TrimSpace(fd.Value()) != "" }
	for _, fd := range []*Field{ed.fBucket, ed.fEndpoint, ed.fHost, ed.fRoot, ed.fLocal} {
		fd.Changed = func(*Field) { ed.applySuggest() }
	}
	ed.fType.Changed = func(*Field) {
		// A verdict belongs to the form it was spoken on: the page rebuilds
		// under another type, and the old page's status line (a refusal, a
		// test result) would otherwise hang over fields it never described.
		ed.status, ed.ok, ed.dim = "", false, false
		ed.rebuild()
	}
	ed.fBucket.OnOpen = func(fd *Field) { ed.listBuckets(fd) }
	ed.fRoot.OnOpen = func(fd *Field) { ed.listFolders(fd, false) }
	ed.fRoot.OnPick = func(fd *Field, name string) { fd.SetValue(remoteChild(fd.Value(), name)) }
	ed.fLocal.OnOpen = func(fd *Field) { ed.listFolders(fd, true) }
	ed.fLocal.OnPick = func(fd *Field, name string) { fd.SetValue(localChild(fd.Value(), name)) }

	title := "Add data source"
	if exists {
		title = "Edit source " + glDash + " " + src.Name
	}
	dlg := &Dialog{
		Title: title,
		Width: 84,
		Data:  ed,
		ContentMouse: func(m MouseEvent) bool {
			return f.HandleMouse(m)
		},
		Content: func(s *Screen, x, y, w, h int) {
			if h < 3 {
				return
			}
			f.SetRect(x, y, w, h-2)
			f.Draw(s)
			st := stDanger()
			switch {
			case ed.dim:
				st = stDim()
			case ed.ok:
				st = stOk()
			}
			s.Text(x, y+h-1, truncateFits(ed.status, w), st)
		},
		OnCancel: func() { b.app.PopModal() },
	}
	ed.dlg = dlg
	ed.rebuild()
	if !ed.nameTyped {
		ed.fName.SetValue(ed.suggestName())
	}

	buttons := []DialogButton{{Label: "Cancel", Action: func() { b.app.PopModal() }}}
	if exists && src.Type == profile.TypeS3 && src.Bucket == "" {
		// a legacy account-wide source has one better move than editing:
		// the one-time migration to one source per bucket
		buttons = append(buttons, DialogButton{Label: "Split per bucket", Action: ed.split})
	}
	buttons = append(buttons,
		DialogButton{Label: "Test", Action: ed.test},
		DialogButton{Label: "Save", Action: ed.save},
	)
	dlg.Buttons = buttons
	f.Attach(dlg)
	b.app.PushModal(dlg)
}

// addSource opens the editor on a fresh S3 source (the rail's a).
func (b *Browser) addSource() {
	b.editSource(profile.Source{Type: profile.TypeS3, Color: sourceColors[0].Hex}, false)
}

// editSeated opens the editor on the seated source (the rail's e).
func (b *Browser) editSeated() {
	if !b.seated() {
		b.flash("no source selected", false)
		return
	}
	b.editSource(b.sources[b.sel], true)
}

// rebuild seats the type's own fields between Name/Type and the accent
// color, and sizes the dialog to them.
func (ed *sourceEdit) rebuild() {
	head := []*Field{ed.fName, ed.fType}
	var tail []*Field
	switch ed.typeOf() {
	case profile.TypeS3:
		tail = []*Field{ed.fBucket, ed.fEndpoint, ed.fRegion, ed.fAccess, ed.fSecret, ed.fToken, ed.fPathStyle, ed.fInsecure, ed.fRO}
	case profile.TypeLocal:
		tail = []*Field{ed.fLocal}
	default:
		tail = []*Field{ed.fHost, ed.fPort, ed.fUser, ed.fPass, ed.fRoot, ed.fRO}
	}
	ed.form.SetFields(append(append(head, tail...), ed.fColor))
	rows := 0
	for _, fd := range ed.form.Fields {
		rows += ed.form.rows(fd)
	}
	ed.dlg.Height = rows + 6 // + the blank row, the status line and the dialog's frame and footer
	ed.applySuggest()
}

func (ed *sourceEdit) typeOf() string { return sourceTypes[max(ed.fType.Choice, 0)].Type }

func (ed *sourceEdit) colorHex() string {
	if ed.fColor.Choice >= 0 && ed.fColor.Choice < len(sourceColors) {
		return sourceColors[ed.fColor.Choice].Hex
	}
	return sourceColors[0].Hex
}

func trim(fd *Field) string { return strings.TrimSpace(fd.Value()) }

// name is the draft's name: the typed one, else the suggestion, else
// "draft" (the desktop's dial name law — masked secrets re-attach by it).
func (ed *sourceEdit) name() string {
	if n := trim(ed.fName); n != "" {
		return n
	}
	if n := ed.suggestName(); n != "" {
		return n
	}
	return "draft"
}

// s3Dial reads the connection fields into the exact shape the service's
// dial expects — one definition for Pick, Test and Save so the field list
// can never drift between them.
func (ed *sourceEdit) s3Dial(name string) *profile.Profile {
	return &profile.Profile{
		Name:         name,
		Endpoint:     trim(ed.fEndpoint),
		Region:       trim(ed.fRegion),
		AccessKeyID:  trim(ed.fAccess),
		SecretKey:    ed.fSecret.Value(),
		SessionToken: ed.fToken.Value(),
		PathStyle:    ed.fPathStyle.On,
		Insecure:     ed.fInsecure.On,
	}
}

func (ed *sourceEdit) port() int {
	n, _ := strconv.Atoi(trim(ed.fPort))
	return max(n, 0)
}

// draftSource is the Source the form describes right now (the remote and
// local Test dial and the folder pickers).
func (ed *sourceEdit) draftSource() profile.Source {
	src := profile.Source{ID: ed.stored.ID, Name: ed.name(), Type: ed.typeOf()}
	switch src.Type {
	case profile.TypeLocal:
		src.LocalRoot = trim(ed.fLocal)
	case profile.TypeS3:
	default:
		src.Host, src.Port = trim(ed.fHost), ed.port()
		src.Username, src.Password, src.Root = trim(ed.fUser), ed.fPass.Value(), trim(ed.fRoot)
	}
	return src
}

// cleanName drops control characters and collapses whitespace — names are
// display-only (IDs key the keyring and the workspace), so "host - dir"
// must survive as typed.
func cleanName(s string) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		if unicode.IsControl(r) {
			continue
		}
		if unicode.IsSpace(r) {
			space = b.Len() > 0
			continue
		}
		if space {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// suggestName is the auto-filled name: the S3 bucket, else the endpoint's
// full hostname; the local folder's last segment; "<host> - <start
// directory>" for remotes, the host alone until a directory is set.
func (ed *sourceEdit) suggestName() string {
	switch ed.typeOf() {
	case profile.TypeS3:
		if bk := trim(ed.fBucket); bk != "" {
			return cleanName(bk)
		}
		if u, err := url.Parse(trim(ed.fEndpoint)); err == nil && u.Hostname() != "" {
			return cleanName(u.Hostname())
		}
		return ""
	case profile.TypeLocal:
		segs := strings.FieldsFunc(ed.fLocal.Value(), func(r rune) bool { return r == '/' || r == '\\' })
		if len(segs) == 0 {
			return ""
		}
		return cleanName(segs[len(segs)-1])
	}
	h := trim(ed.fHost)
	dir := strings.TrimRight(trim(ed.fRoot), "/")
	if dir == "/" {
		dir = ""
	}
	switch {
	case h != "" && dir != "":
		return cleanName(h + " - " + dir)
	case h != "":
		return cleanName(h)
	case dir != "":
		return cleanName(dir)
	}
	return ""
}

// applySuggest sets AND clears the suggested name (a stale suggestion
// describing nothing the form still holds is worse than an empty name).
func (ed *sourceEdit) applySuggest() {
	if ed.nameTyped {
		return
	}
	ed.fName.SetValue(ed.suggestName())
}

func (ed *sourceEdit) setStatus(msg string, ok, dim bool) {
	ed.status, ed.ok, ed.dim = asciiSafe(msg), ok, dim
}

// live reports that the editor is still the top modal (a verdict that
// landed after it closed lands nowhere).
func (ed *sourceEdit) live() bool { return ed.b.app.TopModal() == ed.dlg }

// listBuckets is the bucket field's Pick: dial the form (TestS3Draft,
// no bucket typed → the account's bucket list) and show the list. The
// list is fetched once per editor — Test refills it.
func (ed *sourceEdit) listBuckets(fd *Field) {
	if ed.busy {
		return
	}
	if len(fd.Choices) > 0 {
		return // the list is already there; ShowDrop follows OnOpen
	}
	ed.busy = true
	ed.setStatus("Listing buckets"+glyphEllipsis, false, true)
	draft := profile.Source{ID: ed.stored.ID, Name: ed.name(), Type: profile.TypeS3, S3: ed.s3Dial(ed.name())}
	goValue(ed.b.app, func() (api.TestResult, error) {
		return ed.b.svc.TestS3Draft(draft), nil
	}, func(res api.TestResult, _ error) {
		ed.busy = false
		if !ed.live() {
			return
		}
		switch {
		case res.OK && len(res.Buckets) > 0:
			ed.setStatus(fmt.Sprintf("%d bucket(s) visible", len(res.Buckets)), true, false)
			fd.Choices = res.Buckets
			ed.form.ShowDrop(fd)
		case res.OK:
			ed.setStatus(res.Message+" (no buckets visible)", true, false)
		default:
			ed.setStatus(res.Message, false, false)
		}
	})
}

// remoteChild joins a listed folder onto the typed start directory (".."
// walks up); localChild is the local folder's own join (the host's path
// grammar — backslashes on Windows).
func remoteChild(base, name string) string {
	if name == upDir {
		p := strings.TrimRight(strings.ReplaceAll(base, "\\", "/"), "/")
		if p == "" || p == "/" || !strings.Contains(p, "/") {
			return "/"
		}
		return path.Dir(p)
	}
	return cleanRemote(joinKey(strings.TrimPrefix(base, "/"), name))
}

func localChild(base, name string) string {
	if name == upDir {
		return filepath.Dir(base)
	}
	return filepath.Join(base, name)
}

// listFolders is a folder field's Pick: dial the draft with the typed path
// as its root and list the folders under it (RemoteListDraft covers every
// remote engine and the local one; an empty local path starts at the
// user's home directory).
func (ed *sourceEdit) listFolders(fd *Field, local bool) {
	if ed.busy {
		return
	}
	base := trim(fd)
	draft := ed.draftSource()
	if local {
		if base == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				ed.setStatus(err.Error(), false, false)
				return
			}
			base = home
		}
		draft.LocalRoot = base
	} else {
		if base == "" {
			base = "/"
		}
		draft.Root = strings.Trim(base, "/")
	}
	ed.busy = true
	fd.Choices = nil // the typed path decides the list: nothing stale shows while the dial runs
	ed.setStatus("Listing folders"+glyphEllipsis, false, true)
	goValue(ed.b.app, func() ([]listing.Entry, error) {
		return ed.b.svc.RemoteListDraft(draft, "/")
	}, func(entries []listing.Entry, err error) {
		ed.busy = false
		if !ed.live() {
			return
		}
		if err != nil {
			ed.setStatus(err.Error(), false, false)
			return
		}
		names := []string{upDir}
		for _, e := range entries {
			if e.IsDir && e.Name != "." && e.Name != upDir {
				names = append(names, e.Name)
			}
		}
		sort.Strings(names[1:])
		ed.setStatus(fmt.Sprintf("%d folder(s) under %s", len(names)-1, base), true, false)
		fd.Choices = names
		ed.form.ShowDrop(fd)
	})
}

// test dials the form's values, saved or not: S3 through TestS3Draft (a
// bucket typed → a HEAD on it, else the account's bucket list — which
// also fills Pick), every other engine through a root listing of the
// draft. One test in flight at a time.
func (ed *sourceEdit) test() {
	if ed.busy {
		return
	}
	ed.busy = true
	ed.setStatus("Testing"+glyphEllipsis, false, true)
	if ed.typeOf() == profile.TypeS3 {
		draft := profile.Source{ID: ed.stored.ID, Name: ed.name(), Type: profile.TypeS3, Bucket: trim(ed.fBucket), S3: ed.s3Dial(ed.name())}
		goValue(ed.b.app, func() (api.TestResult, error) {
			return ed.b.svc.TestS3Draft(draft), nil
		}, func(res api.TestResult, _ error) {
			ed.busy = false
			if !ed.live() {
				return
			}
			ed.setStatus(res.Message, res.OK, false)
			if res.OK && len(res.Buckets) > 0 {
				ed.fBucket.Choices = res.Buckets // Test fills the same list Pick shows
			}
		})
		return
	}
	draft := ed.draftSource()
	goValue(ed.b.app, func() (int, error) {
		entries, err := ed.b.svc.RemoteListDraft(draft, "/")
		return len(entries), err
	}, func(n int, err error) {
		ed.busy = false
		if !ed.live() {
			return
		}
		if err != nil {
			ed.setStatus(err.Error(), false, false)
			return
		}
		ed.setStatus(fmt.Sprintf("connected %s %d entries at the source root", glDash, n), true, false)
	})
}

// save validates what the service would refuse with a worse message,
// saves off-loop, and lands on the saved source. A second Save while the
// first is in flight is ignored (two saves would race two sources under
// one name).
func (ed *sourceEdit) save() {
	if ed.busy {
		return
	}
	t := ed.typeOf()
	src := profile.Source{ID: ed.stored.ID, Name: trim(ed.fName), Type: t, Color: ed.colorHex()}
	switch t {
	case profile.TypeS3:
		if trim(ed.fBucket) == "" {
			ed.setStatus("Bucket is required "+glDash+" an S3 data source is one bucket", false, false)
			ed.form.Focus(ed.fBucket)
			return
		}
		src.Bucket = trim(ed.fBucket)
		src.S3 = ed.s3Dial(src.Name)
	case profile.TypeLocal:
		src.LocalRoot = trim(ed.fLocal)
	default:
		src.Host, src.Port, src.Username, src.Password, src.Root = trim(ed.fHost), ed.port(), trim(ed.fUser), ed.fPass.Value(), trim(ed.fRoot)
	}
	if t != profile.TypeLocal {
		src.ReadOnly = ed.fRO.On
	}
	ed.busy = true
	ed.setStatus("Saving"+glyphEllipsis, false, true)
	goValue(ed.b.app, func() (struct{}, error) {
		return struct{}{}, ed.b.svc.SaveSource(src)
	}, func(_ struct{}, err error) {
		ed.busy = false
		if !ed.live() {
			return
		}
		if err != nil {
			ed.setStatus(err.Error(), false, false)
			return
		}
		ed.b.app.PopModal()
		ed.b.sourceSaved(src.Name)
	})
}

// split is the legacy account-wide source's one better move: the one-time
// migration to one source per bucket.
func (ed *sourceEdit) split() {
	if ed.busy {
		return
	}
	id := ed.stored.ID
	if id == "" {
		id = ed.stored.Name
	}
	ed.busy = true
	ed.setStatus("Splitting"+glyphEllipsis, false, true)
	goValue(ed.b.app, func() (api.SplitResult, error) {
		return ed.b.svc.SplitAccountSource(id)
	}, func(res api.SplitResult, err error) {
		ed.busy = false
		if !ed.live() {
			return
		}
		if err != nil {
			ed.setStatus(err.Error(), false, false)
			return
		}
		ed.b.app.PopModal()
		ed.b.sourceSplit(res)
	})
}

// homeSource re-reads the workspace and seats the named source (the
// desktop's afterSourceSaved: the list is name-sorted, so "the last entry"
// is NOT the source just saved).
func (b *Browser) homeSource(name string) {
	b.refreshSources()
	for i, src := range b.sources {
		if src.Name == name {
			b.dial(i)
			return
		}
	}
	b.reload()
}

func (b *Browser) sourceSaved(name string) {
	b.homeSource(name)
	b.flash(string(glCheck)+" Source saved", true)
}

func (b *Browser) sourceSplit(res api.SplitResult) {
	home := res.Source
	if len(res.Created) > 0 {
		home = res.Created[0].Name
	}
	b.homeSource(home)
	n := len(res.Created) + len(res.Matched)
	b.flash(fmt.Sprintf("%s Split %s into %d data sources", string(glCheck), res.Source, n), true)
}

// ── remove source ─────────────────────────────────────────────────────────

// promptRemoveSource asks with the desktop's grammar (Remove is the
// danger verb; Cancel is the safe default), then removes off-loop and
// re-homes under the one-root rule: a source that owned the view takes
// the view with it.
func (b *Browser) promptRemoveSource() {
	if !b.seated() {
		b.flash("no source selected", false)
		return
	}
	src := b.sources[b.sel]
	wasView := true
	svc := b.svc
	b.promptConfirm("Remove source "+src.Name+"?",
		"The connection is removed from the workspace.\nStored credentials will be deleted.",
		true, "Remove", func() {
			goValue(b.app, func() (struct{}, error) {
				return struct{}{}, svc.RemoveSource(src.ID)
			}, func(_ struct{}, err error) {
				if err != nil {
					b.flash("Remove failed: "+err.Error(), false)
					return
				}
				b.refreshSources()
				if wasView {
					b.reHome()
				}
			})
		})
}

// reHome seats the nearest live source after the seated one went away
// (the one-root rule's re-home); an empty rail leaves no seat, and the
// listing under the old crumb is cleared — nothing stale stays on screen.
func (b *Browser) reHome() {
	if len(b.sources) == 0 {
		b.cancelList()
		b.dialed, b.bucket, b.prefix = false, "", "/"
		b.entries, b.view = nil, nil
		b.setFilter("")
		b.src.Sel = 0
		// An empty rail explains itself (the boot's own hint): nothing on
		// screen names the removed source any more.
		b.flash("No sources yet "+glDash+" a adds one "+glSep+" :import-legacy seats the profiles.json sources", false)
		return
	}
	b.dial(min(b.sel, len(b.sources)-1))
}

// ── new bucket ────────────────────────────────────────────────────────────

// bucketAsk is the new-bucket dialog: the connection (every S3 source)
// and the bucket's name.
type bucketAsk struct {
	form *Form
	conn []profile.Source
}

func (ask *bucketAsk) PasteTarget() *TextInput { return ask.form.PasteTarget() }

// promptNewBucket is the desktop's newBucketUi: pick the S3 connection,
// name the bucket, create it there and seat it as its own bucket source.
func (b *Browser) promptNewBucket(fromName string) {
	var conns []profile.Source
	for _, src := range b.sources {
		if src.Type == profile.TypeS3 {
			conns = append(conns, src)
		}
	}
	if len(conns) == 0 {
		b.flash(string(glCross)+" Add an S3 data source first", false)
		return
	}
	def := 0
	for i, src := range conns {
		if src.Name == fromName || (fromName == "" && i == b.sel) {
			def = i
			break
		}
	}
	labels := make([]string, len(conns))
	for i, src := range conns {
		labels[i] = "S3 " + glSep + " " + src.Name
	}
	ask := &bucketAsk{conn: conns}
	f := NewForm()
	f.LabelW = 14
	ask.form = f
	f.Choice("Connection", labels, def)
	name := f.Text("Bucket name", "")
	name.Input.Placeholder = "globally unique, DNS-safe"
	create := func() {
		askI := f.Fields[0].Choice
		nm := strings.TrimSpace(name.Value())
		if nm == "" || askI < 0 || askI >= len(conns) {
			f.Focus(name)
			return
		}
		conn := conns[askI]
		if b.refuseReadOnlyFor(conn, "create bucket") {
			return // the dialog stays: another connection is one Left away
		}
		b.app.PopModal()
		goValue(b.app, func() (api.SplitCreated, error) {
			if err := b.svc.CreateBucketInSource(conn.ID, nm, ""); err != nil {
				return api.SplitCreated{}, err
			}
			return b.svc.CreateBucketSource(conn.ID, nm)
		}, func(created api.SplitCreated, err error) {
			if err != nil {
				b.flash(string(glCross)+" Create bucket failed: "+err.Error(), false)
				return
			}
			b.homeSource(created.Name)
			b.flash(fmt.Sprintf("%s Bucket %s created", string(glCheck), created.Name), true)
		})
	}
	dlg := &Dialog{
		Title:        "New bucket",
		Width:        64,
		Height:       11,
		Data:         ask,
		ContentMouse: func(m MouseEvent) bool { return f.HandleMouse(m) },
		Content: func(s *Screen, x, y, w, h int) {
			f.SetRect(x, y, w, h)
			f.Draw(s)
		},
		OnCancel: func() { b.app.PopModal() },
		Buttons: []DialogButton{
			{Label: "Cancel", Action: func() { b.app.PopModal() }},
			{Label: "Create", Action: create},
		},
	}
	f.Attach(dlg)
	b.app.PushModal(dlg)
}

// refuseReadOnlyFor is refuseReadOnly for a source that is not the seat.
func (b *Browser) refuseReadOnlyFor(src profile.Source, verb string) bool {
	if !src.ReadOnly {
		return false
	}
	b.flash(string(glCross)+" "+src.Name+" is read-only "+glDash+" "+verb+" refused", false)
	return true
}

// ── the source menu and the rail keys ─────────────────────────────────────

// openSourceMenu is the rail's context menu — the desktop's tree menu on
// a source node: open, refresh, reconnect, test, edit, remove, new bucket,
// and add. A right click names the row under it (without seating it).
func (b *Browser) openSourceMenu(mx, my int) {
	if b.src.Sel < 0 || b.src.Sel >= len(b.sources) {
		return
	}
	i := b.src.Sel
	src := b.sources[i]
	if mx < 0 || my < 0 {
		mx, my = b.src.x+b.src.w/3, b.src.y+2+b.src.Sel-b.src.Off+1
	}
	open := "Open root"
	if src.Type == profile.TypeS3 {
		open = "Open buckets"
		if src.Bucket != "" {
			open = "Open"
		}
	}
	seated := b.seated() && b.sel == i
	items := []menuAction{
		{MenuItem{Label: open, Accelerator: "Enter"}, func() { b.dial(i) }},
		{MenuItem{Separator: true}, nil},
		{MenuItem{Label: "Refresh", Accelerator: "F5"}, func() { b.dialIfSeated(i, b.reload) }},
		{MenuItem{Label: "Reconnect", Accelerator: "r"}, func() { b.reconnect(i) }},
		{MenuItem{Label: "Test connection" + glyphEllipsis, Accelerator: "t"}, func() { b.testSource(i) }},
		{MenuItem{Separator: true}, nil},
		{MenuItem{Label: "Edit source" + glyphEllipsis, Accelerator: "e"}, func() { b.editSource(src, true) }},
		{MenuItem{Label: "Remove source" + glyphEllipsis, Accelerator: "Del", Danger: true}, func() {
			b.sel, b.src.Sel = i, i // the verb acts on the menu's row
			b.promptRemoveSource()
		}},
	}
	if src.Type == profile.TypeS3 && src.Bucket == "" && !src.ReadOnly {
		items = append(items, menuAction{MenuItem{Label: "New bucket on this connection" + glyphEllipsis, Accelerator: "n"}, func() { b.promptNewBucket(src.Name) }})
	}
	items = append(items, menuAction{MenuItem{Separator: true}, nil},
		menuAction{MenuItem{Label: "Add data source" + glyphEllipsis, Accelerator: "a"}, b.addSource})
	_ = seated
	b.openMenu(items, mx, my)
}

// dialIfSeated runs a verb on a row only when it is the seat (refresh on
// another row would re-list the wrong view).
func (b *Browser) dialIfSeated(i int, fn func()) {
	if b.seated() && b.sel == i {
		fn()
		return
	}
	b.dial(i)
}

// railKeys is the source rail's own grammar (the rail holds the keys):
// a add, e edit, t test, n new bucket, r reconnect, Del remove, m/F10 the
// menu — the desktop's tree menu verbs as single keys on the selected
// source. Everything else stays the table's.
func (b *Browser) railKeys(k KeyEvent) bool {
	if k.Key == KeyF10 {
		b.openSourceMenu(-1, -1)
		return true
	}
	if k.Key == KeyDelete {
		b.promptRemoveSource()
		return true
	}
	if k.Key != KeyRune || k.Mod != 0 || len(b.sources) == 0 || b.src.Sel < 0 || b.src.Sel >= len(b.sources) {
		return false
	}
	i := b.src.Sel
	src := b.sources[i]
	switch k.Rune {
	case 'a':
		b.addSource()
	case 'e':
		b.editSource(src, true)
	case 't':
		b.testSource(i)
	case 'n':
		if src.Type != profile.TypeS3 {
			b.flash("new bucket needs an S3 source", false)
			return true
		}
		if src.Bucket != "" {
			b.promptNewBucket(src.Name) // a bucket-scoped source: its connection gets the bucket
			return true
		}
		b.promptNewBucket(src.Name)
	case 'r':
		b.reconnect(i)
	case 'm':
		b.openSourceMenu(-1, -1)
	default:
		return false
	}
	return true
}

// testSource probes a source with the desktop's grammar: S3 through the
// service's own probe (a bucket-scoped source gets a HEAD on ITS bucket),
// the other engines through a root listing — the verdict is a toast.
func (b *Browser) testSource(i int) {
	if i < 0 || i >= len(b.sources) {
		return
	}
	src := b.sources[i]
	if src.Type == profile.TypeS3 {
		id := src.ID
		if id == "" {
			id = src.Name
		}
		goValue(b.app, func() (api.TestResult, error) {
			return b.svc.TestSource(id), nil
		}, func(res api.TestResult, _ error) {
			mark, ok := string(glCross), false
			if res.OK {
				mark, ok = string(glCheck), true
			}
			b.flash(mark+" "+res.Message, ok)
		})
		return
	}
	id := src.ID
	if id == "" {
		id = src.Name
	}
	name := src.Name
	goValue(b.app, func() (struct{}, error) {
		_, err := b.svc.RemoteList(id, "/")
		return struct{}{}, err
	}, func(_ struct{}, err error) {
		if err != nil {
			b.flash(string(glCross)+" "+err.Error(), false)
			return
		}
		b.flash(string(glCheck)+" "+name+" reachable", true)
	})
}

// reconnect re-saves the stored source (drops cached engines), probes,
// and — when the source owns the view — reloads it (the desktop's
// reconnectSource).
func (b *Browser) reconnect(i int) {
	if i < 0 || i >= len(b.sources) {
		return
	}
	src := b.sources[i]
	id, name := src.ID, src.Name
	if id == "" {
		id = name
	}
	seated := b.seated() && b.sel == i
	goValue(b.app, func() (api.TestResult, error) {
		if err := b.svc.SaveSource(src); err != nil {
			// a failed save leaves the old engine in place — the probe decides
			if src.Type == profile.TypeS3 {
				return b.svc.TestSource(id), nil
			}
			_, err2 := b.svc.RemoteList(id, "/")
			return api.TestResult{OK: err2 == nil, Message: fmt.Sprint(err2)}, nil
		}
		if src.Type == profile.TypeS3 {
			return b.svc.TestSource(id), nil
		}
		_, err2 := b.svc.RemoteList(id, "/")
		return api.TestResult{OK: err2 == nil, Message: fmt.Sprint(err2)}, nil
	}, func(res api.TestResult, err error) {
		if err != nil {
			b.fail(err)
			return
		}
		if !res.OK {
			b.flash(fmt.Sprintf("%s Could not reconnect to %s", string(glCross), name), false)
			return
		}
		b.flash(fmt.Sprintf("%s Reconnected %s", string(glCheck), name), true)
		if seated {
			b.reload()
		}
	})
}

// ── Copy As URL ───────────────────────────────────────────────────────────

// fileURL is the local rows' real address (the desktop's copyAsText law:
// slashes, encoded, a UNC path keeps its //server/share authority).
func fileURL(native string) string {
	p := strings.ReplaceAll(native, "\\", "/")
	p = (&url.URL{Path: p}).EscapedPath()
	if strings.HasPrefix(p, "//") {
		return "file:" + p
	}
	return "file:///" + strings.TrimLeft(p, "/")
}

// copyUrls is the desktop's "Copy → URL" on the selection: S3 objects
// answer their endpoint-resolved https addresses (the service presigns
// them), remote rows scheme://user@host[:port]/path, local rows a file:///
// URL — every road lands on the one clipboard seam (OSC 52 + the buffer).
func (b *Browser) copyUrls() {
	if !b.seated() {
		b.flash("no source selected", false)
		return
	}
	ents := b.selectedEntries()
	if len(ents) == 0 {
		b.flash("nothing selected", false)
		return
	}
	src := b.sources[b.sel]
	keys := make([]string, len(ents))
	for i, e := range ents {
		keys[i] = b.remotePath(e)
		if b.s3 && e.Key != "" {
			keys[i] = e.Key
		}
	}
	isS3, name, bucket := b.s3, src.Name, b.bucket
	local := src.Type == profile.TypeLocal
	root := src.LocalRoot
	goValue(b.app, func() ([]string, error) {
		switch {
		case local:
			urls := make([]string, len(keys))
			for i, k := range keys {
				urls[i] = fileURL(filepath.Join(root, strings.TrimPrefix(k, "/")))
			}
			return urls, nil
		case isS3:
			return b.svc.SourceObjectUrls(name, bucket, keys)
		default:
			return b.svc.RemoteUrls(name, keys)
		}
	}, func(urls []string, err error) {
		if err != nil {
			b.flash(string(glCross)+" Copy failed: "+err.Error(), false)
			return
		}
		text := strings.Join(urls, "\n")
		goValue(b.app, func() (struct{}, error) {
			return struct{}{}, b.svc.ClipboardSetText(text)
		}, func(_ struct{}, err error) {
			if err != nil {
				b.flash(string(glCross)+" Copy failed: "+err.Error(), false)
				return
			}
			b.flash(fmt.Sprintf("%s Copied %d URL%s", string(glCheck), len(urls), plural(len(urls))), true)
		})
	})
}
