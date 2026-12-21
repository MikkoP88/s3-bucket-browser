# The terminal face — `s3b tui`

The terminal face is the whole browser in any modern terminal: a
full-screen, keyboard-and-mouse front end over the **same service the
desktop face binds** — the same source store, the same engines, the
same safety laws. It runs where nothing else will: over SSH, inside
tmux, in a container's console, on a server with no desktop and no
package manager. One static pure-Go binary, no WebView, no cgo, no
external program required to operate.

```bash
s3b tui        # every build
s3b            # the headless (CLI-only) build opens the same face
```

The quick tour, the key table and the terminals-and-environments notes
(channels, glyphs, signals, suspend) live in the usage guide's
[§10 — The interactive terminal](usage.md#10-the-interactive-terminal-s3b-tui).
This page is the face's own guide: how it is built, how it talks to
the service, and how it is tested — the facts a contributor or an
operator needs to trust what the terminal shows.

---

## 1. Getting started

| You want to | Do |
| --- | --- |
| open the browser | `s3b tui` (or `s3b` on the headless build) — a fresh installation first asks the license question (below) |
| add a data source | `a` on the source rail, or `:source-new` — the desktop's source editor: every engine, Test and Pick over the typed connection, Save seats it (§3) |
| seat the CLI-era store's sources | `:import-legacy` — reads `profiles.json`, seats every source for this session and tells you so; save them to a profile file to keep them |
| keep the sources | `:profile-new` / `:profile-open` / `:profile-save-as` — an encrypted `.s3bprofile` container; `Ctrl+S` saves, the header shows the session marker (§3) |
| settings | `F12` or `:settings` — glyphs, the conflict policy, the network timeouts, the transfer engine, the log file, secure storage (§3) |
| about | `:about` (the product, the license, the third-party inventory) and `:license` (the license page with the recorded acceptance) |
| learn the keys | `F1` — the key map dialog; `:help` opens the same |
| leave | `q`, `Ctrl+Q` or `:q` — a session with work in flight asks first (*Cancel* is the default; §3) |
| drive it from a script | `S3B_TUI_SIZE=WxH` fixes the geometry, `S3B_TUI_FRAMES=<path>` writes every frame as JSON lines |
| force a look | `S3B_TUI_ASCII=1` / `S3B_TUI_UTF8=1` pick the glyph set, `S3B_TUI_MOUSE=0` keeps mouse tracking off |

**The first launch.** A fresh installation boots behind the desktop's
own license gate — *License acceptance*: the product, the four terms
of the PolyForm Internal Use License, the license line and the
copyright, and two answers. *I accept* is the focused default; `Esc`
is no answer at all (the question has no cancel — the desktop's law);
*I decline* swaps in the *License declined* card, whose one verb is
Exit, and nothing is written, so the next launch asks again. Accepting
records the acceptance through the service (`license.json` in the
config folder, face `tui`) and the face unlocks; a write that fails
keeps the gate and says why. Every launch after that boots straight
into the browser. `Ctrl+Q` behind the gate is the exit guard's road
like everywhere else — the modal claims every key, so the gate answers
it itself and a fresh session quits at once.

Behind the gate the face opens on an empty source rail with one
greeting: the command that seats the sources the CLI-era store holds.
Like the desktop face, the face starts from an empty session — sources
live in the session until they are saved to a profile file — and
`profiles.json` (the store the CLI owned until 0.4) is read on demand:
`:import-legacy` seats every source it finds for this session and says
so. Sources added in the face are saved to a profile file (or kept for
the session — the header's `● N unsaved sources` marker says which),
and the exit guard asks before a session with unsaved sources ends.

---

## 2. How the face is built — one service, two faces

The desktop face (Wails) and the terminal face are two thin front ends
over **`pkg/api`**, the service layer: 186 methods that own every law —
conflict policy, the delete ladders, read-only and versioning guards,
the exit guard, the editor sessions, the task registry, the event log.
The terminal face constructs that service itself and drives the same
methods the GUI binds; nothing is re-implemented in the terminal, so
nothing can drift from the desktop's behavior.

```
cmd/s3b  ──►  internal/tui.Run(version)
                │  NewApp()          the toolkit: terminal, screen, event loop
                │  Boot(app, ver)    api.New + the headless seams + Startup + Browser
                │  app.Run()         the loop: keys, mouse, messages, frames
                │  Teardown(svc, b)  seams down, listing dropped, Shutdown bounded
                ▼
           pkg/api  ──►  pkg/core (profile store, engines, listing, transfer)
```

### The loop law

Everything that can touch a wire, a disk or a shell runs on a worker
goroutine; the loop goroutine only routes events and draws. A service
call in the terminal face is therefore always inside a *work closure*
handed to one of the worker roads:

| Road | Shape | The verdict |
| --- | --- | --- |
| `App.Go(work, then)` | `func() error` on its own goroutine | `then(err)` runs **on the loop** (`MsgGoDone` rides the blocking `Post`) |
| `goValue(app, work, then)` | `func() (T, error)` | `then(v, err)` on the loop |
| `runVerb(okMsg, fn)` | a verb: `fn` answers an error | the toast (`✓ okMsg` / `✗ err`) and one re-list — a verb that failed midway may have changed the view |
| `goList(seq, work)` | a whole listing | lands through the `listSeq` stale guard |
| `startJob(label, start)` | a transfer's registration call | the job id lands on the panel row |

The closure reads no face state: the seat's facts (source, bucket,
prefix, the selection) are snapshotted into locals on the loop before
the road is taken. The few service calls the loop makes directly are
the **instant allow-list** — registry reads, registry flags and
by-token cancels that never block: `ActiveTransfers`, `ListSources`,
`SetViewSource`, `CancelList`, `ClearFinishedTransfers`, `RunningTasks`,
`ClearFinishedTasks`, `PauseTransfer`, `ResumeTransfer`, `CancelTransfer`,
`CancelTask`, `GetProfileFileState` (the profile-file marker: an
in-memory snapshot under its mutex, no file is touched), and the exit
ladder's two (`ExitBusyReason` reads in-memory state only; `ConfirmExit`
releases the guard — the desktop shell it would also ask is nil under
the terminal). `Startup` and `Shutdown` run before the loop starts and
after it ends, on the boot goroutine.

The law is pinned at the source level by `TestLoopLaw`
(`internal/tui/looplaw_test.go`), an AST walk over every non-test file
of the package: every `*api.App` is named `svc`, every call on one is
either inside a road's work closure or on the allow-list, every road is
in use, and every allow-list entry is in use. A service call parked on
the loop fails the suite.

### The event mailbox and the snapshot law

The service speaks through one event bus (`api.SetEventSink`). The
terminal face seats a **mailbox**: every event is appended to a buffer
and one lossy nudge (`MsgEngine`, through `TryPost`) is posted per
burst. When the loop drains the mailbox it dispatches each event
(`list:page` folds in; `log:line` appends to the ring; `s3:changed` and
`remote:changed` for the viewed seat raise the reload flag) and then
takes **one fresh snapshot**: the transfer rows are re-read from
`ActiveTransfers()` and the view re-lists at most once. That is why a
dropped nudge loses nothing — the snapshot is the truth, the nudge only
says "look".

### The listing stream

S3 listings stream (`ListSourceObjectsStream` answers a token; pages
arrive as `list:page`, the last one carrying `Done`). Three facts keep
a stream honest:

- **The stale-sequence guard.** Every listing (streamed or whole)
  carries the `listSeq` of the view that asked for it; a result for an
  older view is dropped, and a stream start that outlived its view is
  retired and canceled by token.
- **Early pages park.** The stream goroutine can emit a page before the
  worker returns the token; a page of an unknown token parks until the
  verdict names the live stream, then folds exactly its own pages.
- **Retired streams stay retired.** A canceled token is remembered (the
  last 32) so its late pages — a `context canceled` error page, a
  trailing batch — can never fail or pollute the listing that replaced
  it.

A listing that fails clears the rows: a new crumb over the previous
view's rows is a lie, so the error is shown and the grid is empty until
a listing lands. Tokens are minted from a clock stamp **plus a process
counter** — a nanosecond stamp alone repeats within one clock tick on
every platform with a coarse timer, and two back-to-back listings
sharing a token made the second stream uncancellable and dropped its
pages (`pkg/api` pins it: `TestStreamTokensUniqueBackToBack`).

### The headless seams

The service reaches the desktop shell through a handful of seams; the
terminal face seats each one before `Startup`:

| Seam | Desktop | Terminal |
| --- | --- | --- |
| `SetEventSink` | Wails events | the mailbox above |
| `SetClipboardTextSink` | the OS clipboard | the text is kept in-process (`copiedText`, for a manual-copy dialog) **and** written to the terminal as an OSC 52 sequence — the one clipboard road a pure-Go program has over SSH and tmux; a terminal that ignores it loses nothing |
| `SetEditorLauncher` | the OS "open with" | **the edit handoff** (below) |
| `SetPickers`, `SetProfileDialogs` | native file dialogs | still seated with an honest refusal ("file dialogs are desktop-only — enter the path instead") — the face never calls the desktop's `Pick*` / profile-dialog methods; its own dialogs carry the picker as a **path combo**: `↓` on the field lists the folders (and `.s3bprofile` files where the question is one) beside the typed path, `..` walks up, Enter on a listed folder makes it the new base. The source editor's folder fields, the profile file's open / save-as paths and the log folder all share the one grammar |

### The edit handoff

`Edit` in the terminal is the one external program the face ever runs,
and only on an explicit edit: the staged file is handed to `$VISUAL`,
else `$EDITOR`, else `vi`. The loop performs a **handoff**: the
alternate screen is left and cooked mode restored, the key reader parks
(and acknowledges the park, bounded by a 2 s wait on a stdin that
cannot be woken), the editor runs with the terminal's own stdio on the
loop goroutine while every other event waits, and when it exits the
face re-enters raw mode and the alternate screen and repaints in full.
The service's watcher sees the save exactly as it does on the desktop
and pushes it back to the source; a missing editor is reported ("editor
"vi" not found (set $EDITOR)"), never claimed as an edit. The
application-chooser variant of Edit refuses honestly — it is a desktop
gesture.

### The legacy bridge

Until 0.4 the CLI owned `profiles.json` and seeded its sources at
every boot. The terminal face never seeds silently: it reads the store
once at boot for the empty-rail greeting (the count it will seat), and
`:import-legacy` seats every source in the session registry on demand
— one verdict, a source that fails to save names itself — and says so
in the toast: *session only until saved to a profile file*. The store's
secret law holds through the import (a masked secret is inherited by
name, so the keyring entry keeps serving it).

---

## 3. Keys and commands

The key map is the dialog `F1` opens (and the table in the usage guide's
§10). The command bar (`:`) speaks:

| Command | Does |
| --- | --- |
| `cd s3://bucket/prefix` · `cd NAME://dir` · `cd sub/dir` | navigate — an app path, a typed source address, or a relative path |
| `mkdir NAME` | new folder in the seat |
| `rm` | the delete confirmation for the selection |
| `refresh` · `r` | re-list the seat |
| `sources` · `sources NAME` | focus the source rail; with a name, seat that source (case-insensitive; an unknown name is said) |
| `source-new` · `add-source` | the source editor on a new source (`a` on the rail) |
| `source-edit` | the editor on the seated source (`e` on the rail) |
| `source-remove` | the remove confirm for the seated source (`Del` on the rail) |
| `source-test` · `source-reconnect` | the seated source's probe / reconnect (`t` / `r` on the rail) |
| `bucket-new` | a new bucket on an S3 connection, seated as its own bucket source (`n` on the rail) |
| `copy-url` | the desktop's Copy → URL on the selection — S3 objects presigned, remote rows `scheme://user@host/path`, local rows `file:///` — onto the clipboard seam |
| `profile-new` · `profile-open` | a new encrypted profile file / open one by path and password |
| `profile-save` · `save` (`Ctrl+S`) | save the open container — a never-saved one or a session with sources runs Save As |
| `profile-save-as` · `save-as` | save to a path (an optional new password; `.s3bprofile` appended) |
| `profile-close` | close the container — unsaved changes or session sources are discarded only through the confirm |
| `settings` | the Settings sheet (`F12`) |
| `about` · `license` | the About / License window on its first / second page |
| `clear` · `clear-all` | the desktop's Clear All… — the workspace back to a fresh boot's state |
| `xfers` | toggle the transfers panel (`F3`) |
| `clear-xfers` | drop the finished transfer rows (and the service's finished jobs with them) |
| `tasks` | toggle the tasks panel (`F6`) |
| `clear-tasks` | drop the finished task and transfer rows (the service's finished jobs and tasks with them) |
| `log` | toggle the event log drawer (`Ctrl+L`) |
| `clear-log` | empty the log ring |
| `repaint` | paint every cell again (a torn frame, a stray line from a background job) |
| `mouse` | says that mouse tracking is a boot-time setting (`S3B_TUI_MOUSE=0`) |
| `import-legacy` | seat the CLI-era `profiles.json` sources for this session |
| `help` | the key map |
| `q` · `quit` · `exit` | leave — through the exit guard |

Every write verb asks first with the selection named and the object
and folder counts the service counted — never a number the face
guessed. Delete refuses while its count is still running and refuses
the unarmed press; `Esc` on the count cancels the delete before it
starts.

**The exit guard.** `q`, `Ctrl+Q` and `:q` are one road: the service's
exit ladder answers first (`ExitBusyReason` — an instant read of the
registries: running transfers, running tasks, dirty editors, an unsaved
profile file, unsaved sources, active shares). A clean session quits
now. A busy one gets the desktop's own dialog — the reason ("2 transfer
job(s) still running: …"), the question *Exit anyway?* and two answers:
**Cancel**, focused, so `Enter` and `Esc` both keep the session and the
work; **Exit anyway**, which releases the guard, and the bounded
`Shutdown` in `Teardown` cancels and closes whatever is still running —
nothing keeps writing after the face is gone. `Ctrl+C` is never a quit
key in this face: it is **Copy**, the desktop's grammar (`c`), and
hammering it on a local source only earns the refusal toast.

**The Esc ladder.** Each `Esc` dismisses the one thing that is on, the
thing in motion first: a listing in flight is canceled by token (the
rows that already landed stay — a streamed page is truth — and a
listing that had not landed leaves an honest empty grid under its
crumb), then the log drawer closes, a focused panel releases its focus,
the filter clears, and last the marks go.

**The bottom panels.** `F3` opens the transfers panel mirrored from the
service's job registry — every job with its label, bytes, speed and a
tail that reads `✓ done`, `✗ failed`, `✗ canceled` or a percentage (a
paused job says so). With the panel focused: `↑`/`↓`/`PgUp`/`PgDn`/
`Home`/`End` move, `Enter`/`Space`/`p` pause or resume the selected job,
`x` cancels it (a live job only — a settled row answers "… is not
running"), `r` retries a failed job's items, `C` or `Del` clears the
finished rows. A new transfer brings a hidden panel back; a landing job
re-lists the view once. `F6` opens the tasks panel — the merged
snapshot of every job and every tracked engine task (a listing, a
search, a remote walk): `x` cancels, `C` clears the finished rows (both
registries — a transfer row whose job is gone would be a dead one).
Clearing the last row closes the transfers panel and releases a focused
tasks panel's keys; a panel a resize squeezed off the screen never
swallows them.

**The conflict policy.** Before a transfer starts, the face runs the
service's pre-check (`CheckConflicts`) and answers the way the desktop
does. Colliding files open the **per-file dialog**: one row per file
with the source's and the destination's size and time, every row
checked with *overwrite* as its action (the desktop's default); `o`/`s`/`r`
set the cursor row's action, `O`/`S`/`R` apply one action to the checked
rows, `Space` toggles the cursor row's check and `a` toggles them all.
*Start* answers the decisions under the overwrite policy — exactly the
desktop's `{ policy: 'overwrite', decisions }` — and *Cancel*, the focused
default, starts nothing. When the pre-check cannot run (more files than
the plan or row caps allow), the **whole-transfer fallback** asks for one
policy for the job: *Cancel* (focused), *Skip*, *Overwrite*, *Rename*. A
pre-check that failed for a real reason is never dressed up as a cap:
its error is shown and nothing starts. `pkg/api` pins the cap sentinels
(`TestCheckConflictsCaps`).

**Read-only mounts and honest failures.** On a read-only source every
write affordance rests: the verb refuses before a prompt opens, with
the source named ("lab is read-only — upload refused") — the service
refuses the write anyway, and the face refusing first is the desktop's
law: no prompt that cannot end well. A verb that fails says so in the
toast and the event log, and re-lists once (a verb that failed midway
may have changed the view); a paste runs the same pre-check as an
upload (the into-itself law included) and a refused paste never reaches
the wire.

**Marks and the selection.** `Space` (or Ctrl+Click) marks rows; the
write verbs act on the marked rows, and when nothing is marked they act
on the selected row — what you see is what acts. A re-list keeps the
marked batch by each entry's full path (a listing that lands while you
mark the next batch must not drop it) and never turns the selection into
a mark; a view change (descent, ascent, `:cd`, a source dial) drops the
batch. `TestMarkSurvivalLaw` pins it.

**Downloads land flat.** `d` asks for a destination folder that must
already exist — the service refuses to invent one (the desktop picker
always answers a real folder) and the toast names the refusal. Each
file lands in that folder under its own name, whatever its key's
prefix — the desktop's `DownloadRefs` law — and the service refuses a
local override that is not a relative name (`TestDownloadLocalOverrideLaw`);
the face ships exactly the name (`TestS3DownloadLandsFlat`).

**Dialogs, forms and the modal law.** A modal owns the frame: everything
behind it is blank except its own box, so **one dialog is on the frame
at a time** — the confirm a dirty Settings sheet opens replaces the
sheet, and *Cancel* returns the sheet with its draft intact. The dialog
law every guard rides: a fresh dialog focuses its **first button**
(*Cancel* on every guard and every confirm, the desktop's safe
default), Tab / Backtab / ← / → walk the footer, `Enter` takes the
focused one, `Esc` is the cancel. A dialog with fields is a **Form**:
its fields and the dialog's buttons form **one focus ring** — the keys
start on the first field, Tab off the last field lands on the first
button (*Reset to defaults* on the sheet, *Cancel* on an editor), Tab
on the last button hands them back to the fields, `Enter` on the last
text field submits (the dialog's last button — *Save*, *Create*,
*Open*), and a validation that refuses **names its field and seats
the keys there**. The field kinds are the desktop's: text, secret
(painted masked; the placeholder names the law), toggle, choice
(`←`/`→` cycle the entries), combo (a typed path with `↓` listing the
folders beside it), multi (a tick list — the desktop's multi-select,
`Space` toggles a row) and info (a fact, not an input). Every hint
**wraps whole** at the dialog's nominal inner width — a screen wide
enough never sees one cut with an ellipsis, and the fold reserves what
the wrap takes; the label column keeps at least 24 cells for the
value column, so the longest label ("Secure storage (data at rest)")
reads whole wherever the screen has the room. A text input **follows
the caret**: an overflowing value paints from the window's left edge
and the window moves with typing, Home / End and a click — the caret
is never off-screen and a value seated by the dialog never blanks the
field. The status line's toast lives four seconds and **the frame
follows its expiry on an idle face too**; a glyph-set change re-seats
a standing toast in the new set.

**The source editor.** `a` on the rail or `:source-new` opens *Add
data source*: Name, Type (the desktop's eight engines in its order and
wording), the type's own fields (S3: bucket, endpoint URL, region,
access key ID, secret access key, an optional session token, path-style
addressing, skip TLS verify; the remote engines: host, port, username,
password, start directory; a local folder: its path), the read-only
flag (not for a local root) and the accent color — the choice row is
painted in the
color itself, the list its own swatch. The name is **suggested from
the connection details until the user types one**; a Type change
rebuilds the page and the old verdict goes with it. `↓` on **Bucket**
lists the buckets the typed connection can see (the probe *Test*
runs); the folder fields list the subfolders of the typed path, `..`
walks up. **Test** rides the service on the form's values, saved or
not — `TestS3Draft` for S3 (a masked secret re-attaches by name), a
root listing for the other engines — and the verdict is the dialog's
status line. **Save** refuses a bucket-less S3 source by name
("Bucket is required — an S3 data source is one bucket"): a source is
one bucket, and a legacy account-wide source's editor carries **Split**
instead — the one-time migration to one source per bucket. A saved
source is seated **by name** (the rail is name-sorted — never "the
last entry"), and the rail shows it with its type badge, its scope
(`name /bucket`) and its read-only tag.

With the rail focused (Tab to it), the desktop's tree-menu verbs are
single keys on the selected source: `a` add, `e` edit, `t` test, `n`
new bucket, `r` reconnect, `Del` remove, `m` / F10 the menu (open,
refresh, reconnect, test, edit, remove, new bucket, add). **Remove**
asks with the desktop's grammar — "The connection is removed from the
workspace. Stored credentials will be deleted." — with *Cancel* the
default, and a source that owned the view takes the view with it: the
nearest live source is seated, an empty rail leaves an honest empty
grid under no stale crumb. **New bucket** picks the connection (every
S3 source), names the bucket, creates it there and seats it as its
own bucket source; a read-only connection refuses by name before
anything is asked. **Reconnect** re-saves the stored source (the
cached engine drops), probes, and reloads the view when the source
owns it. **Copy URL** (`:copy-url`) is the desktop's Copy → URL on the
selection: S3 objects answer their endpoint-resolved, presigned
addresses, remote rows `scheme://user@host[:port]/path`, local rows a
`file:///` URL — onto the one clipboard seam (§2).

**The profile file.** The File menu's verbs are commands:
`:profile-new` asks a name and the password **twice** (the container
is AES-256-GCM encrypted — a mistyped password would lock every
source inside away); `:profile-open` asks the path (a combo defaulting
to the config folder) and the password — a wrong password and a
corrupted file are indistinguishable **by design**, in the service's
own message; `Ctrl+S` / `:profile-save` saves the open container, and
a never-saved container or a session with sources runs Save As
instead (nothing to save is a silent no-op — the key is global);
`:profile-save-as` asks the destination (`.s3bprofile` appended) and
an optional new password — empty keeps the current one, and session
sources becoming a container need one, a refusal the face gives before
the service moves anything; `:profile-close` discards unsaved changes
or session sources only through its confirm ("Discard & close"). A
failed verdict keeps the dialog open under the service's message with
the typed path and password still in it. The header carries the
desktop's session marker: `profile: NAME ●` for an open container (●
= unsaved changes) or `● N unsaved sources` for session-only sources.

**Settings.** `F12` or `:settings` opens the desktop's Settings sheet
as six pages behind a tab strip — **Alt or Ctrl + Left/Right** turn the
pages (wrapping), a click on a tab names it:

| Page | Carries |
| --- | --- |
| Appearance | Glyphs: Auto (locale) / Unicode / ASCII (7-bit) — the terminal face's own store, `tuiprefs.json` |
| File transfers | Conflict policy: Ask before every transfer / Overwrite / Skip existing / Rename (keep both) — read at gesture time; a preset never asks and never pre-checks |
| Network | Listing timeout, Compare timeout, S3 retry attempts |
| Transfer engine | Multipart part size, Parts in flight, Stall threshold — the desktop's steps; an off-step stored value is shown as itself, never rounded to a step |
| Logging | Save logs to file (off / app folder / custom), the custom folder, and the levels / areas / sources filters — they gate the file, never the drawer |
| Security | Secure storage (data at rest), the secret store, the editor workspace and the transfer spool |

The engine and log-file preferences are the service's own stores
(`appsettings.json`, `logsettings.json`); the glyph set and the
conflict preset are the face's (`tuiprefs.json`). **Nothing applies
until Save**, and the three stores land only when they changed. *Reset
to defaults* stages the defaults into the draft ("defaults staged —
Save applies them") and every page turn keeps an edit. A dirty draft
replaces the page-turn hint with `• unsaved changes`, and Esc or
*Cancel* on it ask *Discard unsaved changes?* — *Cancel* focused, the
sheet returning with the draft. **Security is live**, the desktop's
one exception to the draft model: enabling secure storage is an
operation with on-disk consequences and round-trips the service the
moment it is flipped — enabling turns file logging off, and that
truth is folded into the draft so it never reads as a change; without
an OS keyring the toggle rests on the on-disk truth and the status
line says "OS keyring unavailable — secure storage needs it". **Save
applies the glyph set at once**: the rail and the listing rows compose
again under the new set (a row bakes its glyphs in when it is
composed; marks survive by key), a standing toast re-seats, and the
frame that follows is pure ASCII under the 7-bit set — the service's
own punctuation included, landed in the seated set at the frame's
boundary (the em dash, the ellipsis, the arrows). The sheet opens with
the keys on its first field, never on no button.

**About / License window.** `:about` and `:license` open the desktop's
License window: three pages — *About s3b* (version, publisher,
license, project), *License* (the copyright, the license and where its
full text ships, and the recorded acceptance when there is one) and
*Third-party components* (where the attribution inventory lives). A
terminal has no links: the addresses are the text, and **Copy URL**
puts the page's address on the clipboard (OSC 52); *Close* is the
focused button, so Tab reaches *Copy URL*. Alt or Ctrl + Left/Right
turn the pages, a click on a tab names it, and a page taller than the
window folds under the arrows, Page Up / Down and the wheel
("↑/↓ more (N rows)") — on a 24-row terminal every page fits whole.

**Clear All.** `:clear` is the desktop's Clear All… — a danger
confirm: *Reset the workspace to a freshly opened state? Running
transfers keep running; saved settings and sources are kept.* *Clear*
closes every modal, panel and drawer, drops the clipboard, the marks,
the filter (all three of its seats) and the toast, re-reads the
sources and seats the first exactly as a boot does (an empty rail
explains itself with the boot's own hint). Nothing on disk changes;
the transfers panel keeps its live rows — the work keeps running — and
the event log keeps its ring: it is the record of what happened, not
workspace state.

**Divergences from the desktop face in this family** (terminal-imposed,
each named): native file pickers are path combos; links are Copy URL;
`F12` is not delivered by every terminal, so `:settings` is the second
road; the Settings sheet carries the categories the face has a real
seat for — the desktop's language, theme, auto-refresh, refresh-on-
focus and panes rows are not on it yet (the language row lands with
the face's languages, the next round; the rest with the parity waves).

---

## 4. Testing the face

Three layers hold the terminal face, and every round that touches it
runs all three:

- **Hermetic Go rigs** (`internal/tui`, `internal/apitest`) on the
  production wiring — the same `boot` the entry point calls, a pipe-
  backed terminal, a scratch config dir, local roots and a stateful
  fake S3. `browser_test.go` walks the live browser (boot, navigation,
  the stale-seq guard, filter and sort, verbs with honest cancels, the
  count-then-act delete ladder against a fake S3 with the wire's own
  `?delete` bodies as the oracle, the conflict dialog's button order);
  `safety_test.go` pins the safety core, one twin per guard — the exit
  guard on a real job in flight (every quit key asks, *Cancel* is the
  default, Esc keeps the session and the job, *Exit anyway* quits and
  the teardown cancels the job, its staged partial gone), Ctrl+C never
  quits, a read-only source resting every write affordance, the transfer
  and tasks panels' verbs on live work (pause and resume, cancel, retry,
  clear finished), Esc canceling a listing in flight, a byte-exact round
  trip through the fake S3, the paste pre-check with its refusals, and
  the log drawer's commands; `widgets_test.go` pins the dialog law every
  guard rides (a fresh dialog focuses its first button, Tab / Backtab /
  ← / → walk, Enter takes the focused one, Esc cancels) and the text
  input's caret-follow (an overflowing value's window moves with
  typing, Home / End and a click, and a value seated by the dialog
  never blanks the field); `form_test.go` pins the Form grammar (the
  multi list's tick-and-stay, the choice / toggle / info rows, the
  hidden field and the fold that keeps the focused field on screen,
  the combo's list-and-pick); `license_test.go` pins the gate (a fresh
  install boots behind it and no key reaches the face, Enter on
  *I accept* records the acceptance on face `tui` and unlocks — the
  empty-rail greeting returning once that toast expires —, decline
  blocks the face with Exit alone, a refused write keeps asking, Ctrl+Q
  rides the exit guard), the About / License window (the desktop's
  pages and pairs, every page whole at 100×24, the fold at 100×19 under
  the arrows, Page Up / Down and the wheel, Copy URL's address) and
  Clear All (every drawer closed, the first source re-seated, the
  filter cleared, the live transfer rows kept);
  `settings_test.go` pins the Settings sheet (the draft model: nothing
  applies until Save, the three stores landing only when they changed,
  the page turns keeping edits, the dirty draft's confirm with Cancel
  keeping the draft, Reset staging the defaults, the glyph set and the
  conflict preset following the stored truth at once — the listing
  recomposing pure ASCII with its marks intact —, the boot seating a
  stored glyph set, the stored values shown back, the security flip's
  round trip and its keyring-less rest, the log page's custom folder,
  every hint wrapped whole on every page); `sources_test.go` pins the
  source editor (every type's page, Test and Pick over the typed
  connection, the folder pickers, the bucket-less refusal, Save seating
  by name, new bucket on a connection and its needs-an-S3-source
  refusal, remove re-homing under the one-root rule, a read-only source
  refusing its verbs by name); `profilefile_test.go` pins the profile
  file (the session-source refusals in the service's own words, new /
  save-as over the session's sources, the path picker's grammar);
  `bridge_test.go` pins the service bridge (the job snapshot's
  projection into the panel, the clipboard seam with its OSC 52 bytes,
  the editor handoff end to end with this test binary standing in as
  `$EDITOR`, the log ring, the listing stream's page grammar, the
  snapshot law); `looplaw_test.go` pins the loop law; `etiquette_test.go`
  (including every chrome state — the panels, the conflict dialogs, the
  exit guard — pure ASCII under the ASCII glyph set) and
  `signals_unix_test.go` pin the terminal etiquette;
  `term_other_test.go` pins the stdin wrapper's ownership law (fd 0 is
  wrapped in one pollable `*os.File` per process — a per-boot wrapper's
  finalizer would close whichever descriptor inherited the number);
  `nodeps_test.go` pins the zero-dependency contract. `pkg/api` pins
  the license record (`license_test.go`: a fresh install requires the
  acceptance, the face is recorded, a record covers only its own
  version, a failed write keeps the gate shut) and
  `pkg/core/appsettings` the terminal face's preference file
  (`tuiprefs_test.go`: defaults when missing, the round trip, a torn
  file falling back, every field vetted, the conflict policy answering
  only real presets).
- **The black-box TUI battery** (`TUI-01…24`, `scripts/verify.mjs`)
  drives the real headless binary over pipes with `S3B_TUI_FRAMES` as
  the frame oracle, against live engines — recorded in
  [`VERIFICATION.md`](VERIFICATION.md). The face boots from an empty
  session like the desktop, so every row that expects the store's world
  starts with `:import-legacy` (the rig's `seatLegacy`), and every row
  that is not about the gate seats an acceptance first (the rig's
  `licenseAccepted`); a row that bursts keys at the face waits for the
  frame that shows the face is ready for them (a fast listing shares
  the verdict's own flush, and the delete button is unarmed until the
  count lands). Every quit is the exit guard's (`quitGuarded`: `:q` →
  the dialog → Tab → Enter), because a row's session sources are
  unsaved by construction; the guard's own grammar is walked on a real
  job by its hermetic twin and in the battery's `TUI-15…18` (the guard
  on every quit key with Enter and Esc keeping the session, Ctrl+C ×10
  on a local source, the log drawer's commands, the tasks panel on a
  live upload). `TUI-19…24` walk this family live: the gate's terms and
  both answers on fresh installs (the record on disk, the next boot
  skipping the gate, decline writing nothing), the Settings sheet end
  to end (the six pages under Alt / Ctrl + the arrows, the dirty
  confirm, Save's frame turning pure ASCII with `tuiprefs.json` storing
  it, the sheet reading it back clean), the source editor on a local
  folder and against MinIO (the bucket picker listing the account, Test
  dialing the typed bucket, Save seating a bucket-scoped source,
  `:copy-url` presigning the selected row), the profile file over
  session sources, and the About / License window with Clear All. A
  modal blanks the frame except its own box, so a row's oracle for a
  dialog is the dialog alone — never "the confirm over the sheet".
- **The static build check** (`scripts/static-check.sh`, CI) proves the
  contract at the build level: six cgo-off cross-builds, statically
  linked ELF, and a boot/quit session inside `alpine` and
  `gcr.io/distroless/static`.
