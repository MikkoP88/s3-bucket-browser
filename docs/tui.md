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
| settings | `F12` or `:settings` — the language, glyphs, the conflict policy, the network timeouts, the transfer engine, the delete confirmations, the log file, secure storage (§3) |
| delete safely | `Del` opens the Delete Window — the service counts first and *Cancel* is the default; a versioned bucket offers the three delete types (the safe marker first), more than 50 objects or the *Require typing "delete"* switch demands the typed word, `Shift+Del` opens on the permanent type (§3) |
| speak your language | Settings → Appearance → **Language**: Auto follows the locale (`LC_ALL` / `LC_MESSAGES` / `LANG`, then the Windows UI language); `S3B_TUI_LANG=fi` overrides at boot; a saved choice seats the whole face at once (§3) |
| about | `:about` (the product, the license, the third-party inventory) and `:license` (the license page with the recorded acceptance) |
| learn the keys | `F1` — the Help sheet's *Keys* page (the key map, every key the face answers); `:help` opens its *Commands* page |
| find your way back | `Alt+Left` / `Alt+Right` — Back and Forward over the places you landed; `Backspace` / `Alt+Up` — the parent folder (§3) |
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
greeting — `:source-new` adds a source, `:import-legacy` seats the
sources the CLI-era store holds (their count once the store has been
read) — and that greeting is the status line's **resting text** until
the first source is seated: a toast stands over it for its four seconds
and gives way to it again, never to the key hints (whose every verb
needs a source to act on). Like the desktop face, the face starts from
an empty session — sources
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

### The dictionaries

Every word the face shows comes through `internal/tui/i18n` — pure
Go, no dependencies: two embedded JSON tables, the lookup a map read,
the language one atomic word the loop writes and any goroutine reads.
`T(key, args…)` answers a text with its `{name}` placeholders filled
by name; `N(stem, n, args…)` picks a counted text's `.one` / `.few` /
`.other` form by the language's own counting (the Slavic paucal is
carried by Polish and Russian). The answer passes through the glyph
mapper, so a translation's ellipsis and dash draw in the seated set and
the width the face measures is the width it draws. A key no dictionary
has answers **the key itself** — visible on the frame and red in a
test, never a silent blank. `En(key)` is the English text whatever the
face shows: the language of the logs, the error chains and the tests.

`shared.json` is **generated** from the desktop's dictionary
(`frontend/js/i18n.js`) by `node scripts/i18n-check.mjs --export` —
exactly the keys a Go string literal under `internal/tui` names — and
the same script's default mode refuses a stale export, so a shared
string is the desktop's translation, never a copy that drifted. The
face's own keys are hand-written, one JSON object per family
(`strings/commands|core|dialogs|keymap|profile|settings|sources.json`,
`{key: {lang: text}}`), and the same check covers them: every key in
every language, matching placeholders, no dead key, no key the desktop
already has (share it, do not copy it). The boot seats the language
(`Resolve`: the `S3B_TUI_LANG` override, the stored choice, the
environment) and the Settings sheet's Language row seats it again on
Save (`ResolveSaved`, §3).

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

<!-- keymap:start -->
**The key map.** The `F1` sheet's *Keys* page is this table, and so is the
dispatch: every key the face answers is one line of `internal/tui/keymap.go`,
in the order the dispatcher walks it. `keymap_test.go` regenerates this
block (`S3B_UPDATE_KEYMAP_DOCS=1 go test ./internal/tui -run TestKeymapDocsBlock`)
and refuses a drift between the table and this page, so a key that works is
a line here and a line here is a key that works. The *Desktop* column names
the desktop face's key where the two faces answer different keys.

### Navigate

| Keys | Does | Desktop |
| --- | --- | --- |
| `Alt+Left` | Back in the history |  |
| `Alt+Right` | Forward in the history |  |
| `Backspace` / `Alt+Up` | Go to the parent folder — the desktop's climb keys, anywhere outside typing |  |
| `/` / `Ctrl+F` | Filter the listing (Enter applies, Esc cancels) |  |
| `:` | Open the command bar — :help lists the commands |  |
| `Tab` / `Shift+Tab` | Move the keys: listing, sources, the open panels |  |
| `Up` / `Down` | Move the selection |  |
| `PgUp` / `PgDn` / `Home` / `End` | Jump a page, to the first or the last row |  |
| `Enter` | Open the folder; a file shows its properties |  |

### Select

| Keys | Does | Desktop |
| --- | --- | --- |
| `Ctrl+A` | Mark every row in the listing |  |
| `i` | Invert the marks — a terminal delivers Ctrl+I as Tab | Ctrl+I |
| `Esc` | Cancel the listing in flight, close the log drawer or panel, clear the filter, unmark |  |
| `Space` | Mark or unmark the selected row |  |

### Edit & transfer

| Keys | Does | Desktop |
| --- | --- | --- |
| `c` / `Ctrl+C` | Copy the marked S3 objects — Ctrl+C never quits |  |
| `v` / `Ctrl+V` | Paste into the open S3 folder |  |
| `u` / `Ctrl+U` | Upload files or a folder |  |
| `d` / `Ctrl+D` | Download the marked rows (the selected one otherwise) |  |
| `F7` | New folder — a terminal cannot tell Ctrl+Shift+N from Ctrl+N | Ctrl+Shift+N |
| `Del` | Delete the marked rows (the Delete Window counts first) |  |
| `Shift+Del` | Delete the marked rows permanently — every version and delete marker (the Delete Window opens on the permanent type) — a bucket without version history answers with the plain delete |  |
| `F2` | Rename |  |

### View

| Keys | Does | Desktop |
| --- | --- | --- |
| `Ctrl+L` | Toggle the event log drawer — a full repaint is :repaint |  |
| `F1` | This key map |  |
| `F3` | Toggle the transfers panel |  |
| `F5` / `r` | Refresh the listing |  |
| `F6` | Toggle the tasks panel |  |
| `F8` / `Alt+Enter` | Properties of the selected row — the desktop's F8 toggles its inspector panel instead |  |
| `F12` | Settings |  |
| `m` / `F10` | The context menu of the selected row | Menu / Shift+F10 |

### Sources (rail focused)

| Keys | Does | Desktop |
| --- | --- | --- |
| `m` / `F10` | The selected source's menu |  |
| `Del` | Remove the selected source |  |
| `a` | Add a data source |  |
| `e` | Edit the selected source |  |
| `t` | Test the selected source |  |
| `n` | New bucket on the selected S3 connection |  |
| `r` | Reconnect the selected source |  |

### Panels (focused)

| Keys | Does | Desktop |
| --- | --- | --- |
| `r` | Retry the failed items of the selected job |  |
| `p` / `Enter` / `Space` | Pause or resume the selected job |  |
| `x` | Cancel the selected job or task |  |
| `C` / `Del` | Clear the finished rows |  |

### Mouse

| Keys | Does | Desktop |
| --- | --- | --- |
| `Click` / `Double-click` | Select a row / open it |  |
| `Ctrl+Click` | Mark a row |  |
| `Right click` | The context menu of the row |  |
| `Wheel` | Scroll the fold |  |
| `Header click` | Sort by the column — S3B_TUI_MOUSE=0 turns the mouse off at boot |  |

### Session

| Keys | Does | Desktop |
| --- | --- | --- |
| `Ctrl+S` | Save the profile file (Save As when never saved) |  |
| `q` / `Ctrl+Q` | Quit — the exit guard asks first when work is in flight; :q is the same road |  |
| `Ctrl+Z` | Suspend the face (unix; fg returns) |  |

**Where the terminal answers a different key than the desktop** (the
lines above whose *Desktop* column is filled — every other key is the same on
both faces):

- Invert the marks — the desktop's `Ctrl+I` (a terminal delivers Ctrl+I as Tab)
- New folder — the desktop's `Ctrl+Shift+N` (a terminal cannot tell Ctrl+Shift+N from Ctrl+N)
- The context menu of the selected row — the desktop's `Menu / Shift+F10`

The text-entry modes (the filter bar, the command bar) and a modal sit
before the table: a dialog's own keys are its fields' and buttons', and the
bars take every key to their input. The toolkit's floor answers `Ctrl+Z`
(suspend, unix) and routes `Ctrl+Q` through the exit guard; the focused
widget's own keys (the arrows, the page keys, `Enter`, `Space`) are handed
on by the dispatch.
<!-- keymap:end -->

<!-- commands:start -->
**The command bar.** `:` opens it; the first word names the command, the rest
of the line is its argument (joined with one space — a path with spaces in it
is what you typed). The table is `internal/tui/commands.go` — the `F1` sheet's
*Commands* page renders it and the same test regenerates this block:

| Command | Does |
| --- | --- |
| **Navigate** | |
| `:cd` | Go to a location: a URI, or a path under the current one — argument: `s3://bucket/prefix \| NAME://dir \| sub/dir` |
| **Edit & transfer** | |
| `:mkdir` | New folder under the current one — argument: `NAME` |
| `:rm` | Delete the marked rows (the Delete Window counts first) |
| **View** | |
| `:xfers` | Toggle the transfers panel |
| `:clear-xfers` | Drop the finished transfers |
| `:tasks` | Toggle the tasks panel |
| `:clear-tasks` | Drop the finished tasks |
| `:log` | Toggle the event log drawer |
| `:clear-log` | Empty the event log ring |
| `:refresh` · `:r` | Re-list the seat (the fold and the selection stay) |
| `:repaint` | Repaint the whole frame (a torn or stale screen) |
| `:mouse` | How the mouse switch is set |
| **Sources** | |
| `:sources` | Focus the source rail; with a name, seat that source — argument: `[NAME]` |
| `:source-new` · `:add-source` | Add a data source (the source editor) |
| `:source-edit` | Edit the seated source |
| `:source-remove` | Remove the highlighted or seated source |
| `:source-test` | Test the seated source's connection |
| `:source-reconnect` | Reconnect the seated source |
| `:bucket-new` | New bucket on the seated S3 connection |
| `:copy-url` | Copy the marked rows' addresses (the clipboard seam) |
| `:import-legacy` | Seat the CLI-era profiles.json sources (session-only) |
| **Profile file** | |
| `:profile-new` | New profile file |
| `:profile-open` | Open a profile file |
| `:profile-save` · `:save` | Save the profile file (Save As when never saved) |
| `:profile-save-as` · `:save-as` | Save the profile file under a new name and password |
| `:profile-close` | Close the profile file |
| **Session** | |
| `:settings` | Settings |
| `:about` | About s3b (the About / License window) |
| `:license` | The license page |
| `:clear` · `:clear-all` | Clear All: reset the workspace (asks first) |
| `:help` | The help sheet (this page's sibling lists every key) |
| `:q` · `:quit` · `:exit` | Quit (the exit guard asks first when work is in flight) |

An unknown name is refused with the way out (`unknown command: … — try
:help`). `:help` opens the sheet's *Commands* page; `F1` opens its *Keys* page.
<!-- commands:end -->

**The help sheet.** `F1` opens the Help sheet on its *Keys* page and
`:help` on its *Commands* page — two tabs turned by `Alt+Left` /
`Alt+Right` (or `Ctrl+Left` / `Ctrl+Right`, the turn wrapping at the
ends, or a click on the tab), a page taller than the window folding
under `↑`/`↓` (a line), `PgUp`/`PgDn` (five), `Home`/`End` (the page's
ends) and the wheel, with the status line naming the fold (`↑/↓ fold ·
14-26 of 70 · Alt/Ctrl+Left/Right: pages`); a page that fits whole never
folds and the fold keys are left alone. The sheet takes the height the
terminal has (up to 40 rows), so a tall terminal folds least — and it is
laid out the moment it opens: the loop draws at the end of an event
batch, and a fold key that lands in the same batch as the `F1` that
opened the sheet (a pasted line, a slow link) must find the page's
geometry. The fold is
measured from the sheet's own layout, so a key that lands before the
first frame folds by the same facts the frame will show
(`TestHelpSheetFoldAndPages`). `Esc` or *Close* leaves. The sheet, the
dispatch and this page are the one table — `keymap_test.go` regenerates
the docs blocks above from it, refuses a drift, and walks the dispatch
itself: `Browser.HandleKey` carries no key literal of its own (an AST
pin — the table's `lookup` is the only road), the contexts are pinned
one by one (the listing, the rail, the panels), and every menu's
accelerator is read back from the same table.

Every write verb asks first with the selection named and the object
and folder counts the service counted — never a number the face
guessed. Delete is the desktop's Delete Window — next.

**The context menu.** A right click on a row, `m` or `F10` opens the
listing's menu — the desktop's object menu in the terminal's grammar:
every entry is the face's own verb with its key named beside it, read
off the key map (the menu and the F1 sheet cannot drift), and the write
entries rest on a read-only source: *Open*, *Properties*, *Rename…*,
*Delete…*, *Download…*, *Copy*, *Copy URL*, *Paste here*, *Upload…*,
*New folder…*, *Refresh*. By keyboard the menu opens on the selected
row. On the bucket list it is the desktop's bucket-row menu — *Open*,
*Delete bucket…*, *Refresh* — never an object's verbs under a
bucket's name. A panel row's menu carries the panel's own verbs (the
transfers panel: pause / resume, cancel, retry, clear finished; the
tasks panel: cancel, clear finished), and the rail's menu is the
sources'. `Esc` closes a menu without running anything; a pick runs
its verb through the same road the key takes.

**The Delete Window.** `Del`, `:rm` and the context menu's *Delete* open
the desktop's own delete window (`dialogs.js`'s `deleteWindow`) in the
terminal's grammar, on the service's **count-then-act** contract: the
window opens **at once** with *Cancel* focused while the service counts
off-loop — the frame says *Counting…* where the stats will land — and
the verb's button stays **unarmed** until the count lands (a press
before it is a no-op). `Esc`, *Cancel* or `Enter` on the focused
*Cancel* while counting closes the window and cancels the delete before
it starts — the count keeps flying and lands nowhere. The landed facts
grow the window in place:

- the **headline** is the victim: one row by its address
  (`s3://bucket/key`, `lab:/docs/a.txt`), a batch by its place
  (`NAME://bucket/prefix`; a remote engine's `NAME:prefix`, its root
  `lab:`);
- the **stats** are the service's counts in the desktop's order —
  objects, folders when there are any, bytes when there are any — and
  where folders stand in the selection the **walk total behind them**
  ("1 folder(s) · 51 object(s) in all · 2.1 KB"): the typed escalation
  must read as the count that caused it, never as "1 folder". A remote
  preview that could not walk some paths says how many ("2 object(s) ·
  1 unreadable");
- on a **versioned bucket** the three delete types the desktop offers,
  as a radio group with their hints, the safe one chosen first — *Delete
  (add delete marker)* ("Safe: objects stay in version history and can be
  restored"), *Delete all except current version*, *Delete permanently
  (all versions)*. A source with no history offers none and the amber
  consequence line says the truth it can vouch for — an unversioned
  bucket's "This source has no version history — deletion is final.", a
  local folder's or a remote engine's "Remote sources have no trash or
  versions — this cannot be undone." A bucket whose versioning the
  service could not read is read as having none (overstated never
  understated — the desktop's own conservative read);
- the **warn slot** under the radios carries the chosen type's own note
  (*Destroys every version and delete marker — cannot be undone.* /
  *Deletes all noncurrent versions and delete markers; current versions
  stay.*) and reserves the tallest note's rows, so choosing a type
  never moves the window; nothing for the safe type (its hint already
  says it);
- the **typed partition** — *Type "delete" to confirm:* — when the
  desktop's rules arm it: the Settings *Deleting* page's *Require typing
  "delete"* switch is on, the count crossed the force threshold (**more
  than 50 objects** — the desktop's L2 escalation, which the terminal
  keeps as a typed word whatever the switch says), or the verb names its
  own word (the bucket's name). The input's placeholder is the word;
  the verb's button arms only on a whole match (trimmed), and **Enter in
  the input submits when armed**.

`Shift+Del` is the desktop's preset: the window opens on *Delete
permanently (all versions)* where the bucket offers it — its note in the
slot, the word still owed by the same rules. **The ring is the HTML
radio group's law:** the group is **one tab stop** — Tab lands on the
*chosen* radio and leaves without changing it, so keep-current is
reachable by keyboard (`←` / `→` or `↑` / `↓` choose among the types,
Enter on a radio fires nothing); the order is the group → the typed
input, when there is one → *Cancel* → the verb's button → back, and
Backtab walks it backwards. With the keys on the buttons, typing routes
into the input. The landed count seats the keys where the desktop
focuses them — the typed input, else the chosen radio — but only for a
user who has not moved off *Cancel* meanwhile. The content folds under
the arrows and the wheel when the rows outnumber the box, the focused
stop kept whole (a radio travels with its hint). A count that fails
shows the service's error in place of the stats and leaves the verb
unarmed.

The confirmed window **is the force contract**: a destructive type or
an escalated count carries force to the service, which re-counts at act
time behind the same gate — an act whose fresh count crossed the
threshold without force is refused there, by name (the execute-time
gate). The act runs off-loop and lands its verdict the desktop's
`reportDeleteResult` way: a clean one its own line (*✓ Deleted 1
object(s)* — on a versioned bucket *… — restorable from version
history*; keep-current *Deleted the history of N item(s) — current
versions kept*; permanent *Destroyed N version(s)/marker(s)
permanently*), a partial one the count and the first errors, a failure a
warning — and a fresh listing either way.

**The bucket ladder.** `Del` on a marked bucket of the bucket list is
the desktop's *Delete bucket*: the service counts the bucket (objects;
versions and markers on a versioned one — never bytes), the window
names it and the consequence ("Removes the bucket AND all of its
contents — permanently." / "The bucket is empty; only the bucket itself
is removed.") and demands **the bucket's own name** as the typed word
whatever the setting says. The act empties and removes the bucket, and
a bucket-scoped source of that bucket leaves the rail with it (its root
is gone) — the seat re-homes to the nearest live source and the list
shows the bucket gone. A read-only source refuses the verb by name
before anything is asked.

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

**The history.** `Alt+Left` and `Alt+Right` are the desktop's Back and
Forward over the places you landed: every descent, climb, source dial
and `:cd` records its location — the source's NAME, the bucket and the
prefix — once it listed; a refresh, a re-seat of the same place and the
history's own walks record nothing (a re-seat keeps the forward stack);
a new place after going back cuts the forward stack (the Explorer law).
Back and Forward re-seat the place through the same road a dial takes
and list it from its first row; the ends answer aloud ("already at the
first location", "already at the latest location" — a dead key is not
this face's law); a source that left the workspace takes its seats out
of the history at the sources refresh, and a source that no longer
offers the recorded place (an account-wide source edited to a
bucket-scoped one, an S3 source turned into another engine) drops that
seat when the walk meets it — never a wrong view seated. The history
holds 200 places, the oldest leaving first; Clear All starts it over.
`TestNavigationHistory` pins the grammar and `TUI-26` walks it live.

**Climbing.** `Backspace` and `Alt+Up` go to the parent folder, answered
anywhere outside typing (a modal, the bars and the menus take their keys
first). A bucket-scoped S3 source's home is its bucket's contents: at
that root nothing sits above and the key answers "at the source root" —
the climb never widens a single-bucket source into the account. An
account-wide S3 source climbs from a bucket's root to the bucket list
and answers "already at the account root" there; a local folder and the
remote engines answer the root refusal at their own root. A refusal
keeps the fold and records nothing (`TestBucketScopedSourceRootClimb`).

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
batch. `TestMarkSurvivalLaw` pins it. `Ctrl+A` is the desktop's select
all over the listing as it stands — every row of the filtered, sorted
view the grid shows, a 10k-row listing included — and names the count
("marked 12 items"; an empty view answers "nothing to mark"); `i`
inverts the marks (the desktop's `Ctrl+I` — a terminal delivers Ctrl+I
as Tab), answering "no marks" when the flip leaves none. A filter
narrowed or widened keeps the marks by key like a re-list does — only
the view change drops them (`TestMarkAllAndInvert`, `TUI-26`).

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
the wrap takes; the label column is as wide as **the language's own
longest label** and keeps at least 24 cells for the
value column, so the longest label ("Secure storage (data at rest)")
reads whole wherever the screen has the room, in every language. A
dialog's box widens to its longest wrapped line the same way — the
license gate and its declined card measure their text before they size
the box — and a tab strip lays its tabs whole on as many rows as the
language and the width need. Every word is measured in **display
cells**: a CJK glyph claims two, and a write over one half of a wide
rune takes the rune whole — never a torn half on the frame. A text
input **follows
the caret**: an overflowing value paints from the window's left edge
and the window moves with typing, Home / End and a click — the caret
is never off-screen and a value seated by the dialog never blanks the
field. The status line's toast lives four seconds and **the frame
follows its expiry on an idle face too**; a glyph-set change re-seats
a standing toast in the new set, and so does a language switch.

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
as seven pages behind a tab strip — **Alt or Ctrl + Left/Right** turn the
pages (wrapping), a click on a tab names it:

| Page | Carries |
| --- | --- |
| Appearance | Language: Auto (locale) / the fifteen languages under their native names; Glyphs: Auto (locale) / Unicode / ASCII (7-bit) — the terminal face's own store, `tuiprefs.json` |
| File transfers | Conflict policy: Ask before every transfer / Overwrite / Skip existing / Rename (keep both) — read at gesture time; a preset never asks and never pre-checks |
| Network | Listing timeout, Compare timeout, S3 retry attempts |
| Transfer engine | Multipart part size, Parts in flight, Stall threshold — the desktop's steps; an off-step stored value is shown as itself, never rounded to a step |
| Deleting | *Require typing "delete"* — the typed word on every delete confirmation (the face's store, `tuiprefs.json`); the desktop's other two switches are this face's laws, said as an info row: the Delete window is *always used* and nothing deletes without it |
| Logging | Save logs to file (off / app folder / custom), the custom folder, and the levels / areas / sources filters — they gate the file, never the drawer |
| Security | Secure storage (data at rest), the secret store, the editor workspace and the transfer spool |

**The language.** The face speaks the desktop's fifteen languages —
English, Suomi, Svenska, Deutsch, Français, Español, Português,
Italiano, Nederlands, Polski, Русский, Türkçe, 中文（简体）, 日本語,
한국어 —
chosen on the Appearance page's first row. **Auto (locale)** follows
the environment: `LC_ALL`, then `LC_MESSAGES`, then `LANG` (the first
one set to more than C decides — `fi_FI.UTF-8`, `FI` and `pt-BR` all
reduce to their language), and on Windows the UI language when no
variable speaks; a language the face does not ship is English, never a
dictionary that is not there. **`S3B_TUI_LANG`** overrides every boot
— a code or a locale (`S3B_TUI_LANG=sv`, `=fi_FI.UTF-8`), the rig's
and the operator's one-off; an override naming a language the face
does not ship is ignored. The override decides the **boot only**: a
choice saved on the sheet seats the whole face at once whatever it
said — the rail, the listing, the dialogs, the F1 sheet and the toast
that says the settings were saved, all in the new language — and the
next boot resolves the override first again (the row is the live
control; a Save that changed nothing visible would be the surprise).
Under a standing override the row reads the **stored** choice, not the
session's: the row is the preference file. The stored choice lives in
`tuiprefs.json` (`lang`), and a fresh install stores nothing (Auto).
Every word the face shows comes through the dictionaries in
`internal/tui/i18n`: the keys it shares with the desktop are
**generated** from `frontend/js/i18n.js` (`node scripts/i18n-check.mjs
--export`; the same check refuses a stale export, so a shared string
is the desktop's translation, never a copy that drifted), and the
face's own keys — the rail, the panels, the command bar, the F1
sheet, the source editor, the profile file, the Settings sheet — are
hand-written in all fifteen languages (placeholders and the Slavic
paucal forms checked; no dead key; no key the desktop already has).
The face's English is therefore the desktop's own wording for every
shared string (*File transfers*, *Running tasks*, *Delete type:*, *Type
"delete" to confirm:*, *pasted 1 item*, *N buckets visible* …).
Service-side texts — `pkg/api`'s
errors, the exit guard's reason, a transfer's error — are English in
both faces; they reach the frame as the service wrote them.

The engine and log-file preferences are the service's own stores
(`appsettings.json`, `logsettings.json`); the language, the glyph set,
the conflict preset and the typed-delete switch are the face's
(`tuiprefs.json`). **Nothing
applies
until Save**, and the stores land only when they changed. *Reset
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
applies the glyph set and the language at once**: the rail and the
listing rows compose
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
seat for — the desktop's theme, auto-refresh, refresh-on-focus and
panes rows are not on it yet (they land with the parity waves). The
Delete Window keeps the desktop's template and parts with it in three
deliberate places, each toward the safer side: a count above the force
threshold demands the **typed word** whatever the switch says (the
desktop's L2 is a force flag on the act, not a typed prompt); the stats
row carries the **walk total** behind folder rows (the desktop counts
the rows it shows); and the desktop's *Deleting* page keeps one switch
here — the face has no "always use the Delete window" to turn off and
no "delete without prompting" at all (the charter's call). One
divergence runs the other way: the terminal face translates the
source editor's every label (*Add data source*, *Access key ID*,
*Path-style addressing*, *Read-only* …), which the desktop still shows
in English (`dialogs.js`'s editor window is hardcoded) — the shared
dictionary carries what the desktop translates, nothing is copied.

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
  `delete_test.go` pins the Delete Window over the hermetic S3 —
  `internal/apitest`'s fake grown the versioning wire for it
  (`SetVersioning`, versions and markers, `?versions` listings, the
  per-version GET and DELETE, `BucketNotEmpty` on a non-empty bucket,
  pinned by `TestVersioningWire`) — on the production wiring: the
  window's frame (the headline, the stats, the three types with their
  hints and the chosen one's note in the slot, the typed partition by
  the setting, by the escalation and by the verb), count-then-act (the
  button unarmed until the count lands, the honest Cancel, Esc on the
  count, a failed count's error line in place of the stats), Shift+Del's
  permanent preset, the three acts with the wire's own bodies as the
  oracle (a marker on top with the bytes intact, keep-current collapsing
  the timeline to the current version, permanent destroying every
  version and marker), the execute-time gate (a stale count refused by
  the service, by name), the read-only refusal, the context menu's verb,
  the ring law (the group one tab stop, the arrows choosing, Enter on a
  radio firing nothing, the input's Enter submitting armed, Backtab off
  the input seating the verb's button), the fold keeping the focused
  stop whole, and the bucket ladder over a **parked wire** — the count
  request held while the window is open, typing landing before the
  count, the landed count seating the typed input, the word arming the
  button, the act removing the bucket and a source scoped to it leaving
  the rail;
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
  stored glyph set, the stored values shown back on every page, the
  Deleting page's switch resting off under its hint and staged by
  Space, the security flip's
  round trip and its keyring-less rest, the log page's custom folder,
  every hint wrapped whole on every page — the nothing-cut law scoped to
  the sheet's own words, since a value cell shows a window of a path the
  environment made long (the macOS runner's temp folder found the wider
  oracle wrong; `TestSettingsInfoValueWindow` pins the window beside
  it)); `sources_test.go` pins the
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
  snapshot law); `keymap_test.go` pins the key map as one table (the
  invariants — every ID unique, every alternative parseable, the
  owner set exact, the sheet's sections in the dispatcher's order; the
  divergences exactly the three the terminal imposes; `parseKey`'s
  grammar with the wire forms proven through the key reader; the
  precedence in every context — the listing, the rail, the transfers
  and tasks panels — with the command bar swallowing every key; the AST
  pin that `HandleKey` carries no key literal of its own; the chain
  walked end to end — Ctrl+F, Ctrl+A, `i`, Tab / Backtab, Ctrl+U and
  Ctrl+D, the climb, the history's ends, Ctrl+N opening nothing; the
  help sheet's two pages matching the tables, its fold and page grammar
  including the before-first-frame batch; the command table — `:cd`'s
  relative and URI forms, the usages, the unknown name, the rail focus
  and its release; the history's full grammar with its bound and its
  dead seats; the bucket-scoped root rule; every menu's accelerator
  read back from the table; the docs blocks above regenerated from the
  same source and refused on drift); `i18nlaw_test.go` pins the
  translation law as an AST walk over the face's sources (every key a
  literal that resolves, no dead key in either dictionary, no English
  sentence — and no single word handed to a sink: a flash, a verb's
  verdict, a prompt, a form field, a table title — outside a `T` / `N`
  call; the key map's and the command table's registry columns carry
  keys the dictionaries have); `internal/tui/i18n`'s own
  `i18n_test.go` pins the dictionaries and the resolver (every key in
  every language with matching placeholders, the paucal forms carried by
  exactly the Slavic languages, `T` / `N` / the by-name fill,
  `Normalize`'s locale grammar, `Detect`'s precedence — the first
  variable set decides, an unshipped language is English, never the
  next variable's —, `Resolve`'s boot order with the override first and
  `ResolveSaved` giving the override no say over a saved choice, the
  glyph mapper carrying the dictionary's punctuation at the
  translation); `layout_test.go` pins the nothing-cut law in every
  language (`TestEveryLanguageLaysOut`: every window the face opens —
  the face itself, the seven Settings pages and their confirm, every
  source-editor type page, the gate, the declined card, the About
  window, the guards, the classic conflict, the Delete Window's ten
  states (plain, typed, remote, the three versioned types, the
  escalated count, the bucket, counting, a failed count) — rendered in
  all fifteen at
  100×24 and at 80×24, its box whole, every button on the footer, every
  label whole, every hint on the sheet row for row, no truncation
  marker inside); `screen_test.go`'s
  `TestSetCellWideRuneUnderWriteGoesWhole` pins the wide-rune law;
  `settings_test.go`'s `TestBootSeatsStoredLanguage` and
  `TestSettingsLanguageSwitch` pin the boot's resolve order and the
  row's live switch under a standing override (the whole face, the
  toast itself and `tuiprefs.json` saying the new language, the way
  back the same road); `browser_test.go`'s
  `TestEmptyRailRestingStatusIsTheGreeting` pins the empty rail's
  resting status line; `looplaw_test.go` pins the loop
  law; `etiquette_test.go`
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
- **The black-box TUI battery** (`TUI-01…28`, `scripts/verify.mjs`)
  drives the real headless binary over pipes with `S3B_TUI_FRAMES` as
  the frame oracle, against live engines — recorded in
  [`VERIFICATION.md`](VERIFICATION.md). The rig boots every row in
  English whatever the machine's locale (`S3B_TUI_LANG=en`, a
  `tuiDrive` default a row may override with another language or lift
  with an empty value), so a frame oracle is the dictionary's English
  text — for every shared string the desktop's own wording (*File
  transfers*, *Running tasks*, *Delete type:*, *N buckets visible*).
  The face boots from an empty
  session like the desktop, so every row that expects the store's world
  starts with `:import-legacy` (the rig's `seatLegacy`), and every row
  that is not about the gate seats an acceptance first (the rig's
  `licenseAccepted`); a row that bursts keys at the face waits for the
  frame that shows the face is ready for them (a fast listing shares
  the verdict's own flush, and the Delete Window's verb is unarmed until
  the count lands — its rows wait for the counted stats, never for a
  frame that merely shows the window). Every quit is the exit guard's
  (`quitGuarded`: `:q` →
  the dialog → Tab → Enter), because a row's session sources are
  unsaved by construction; the guard's own grammar is walked on a real
  job by its hermetic twin and in the battery's `TUI-15…18` (the guard
  on every quit key with Enter and Esc keeping the session, Ctrl+C ×10
  on a local source, the log drawer's commands, the tasks panel on a
  live upload). `TUI-19…24` walk this family live: the gate's terms and
  both answers on fresh installs (the record on disk, the next boot
  skipping the gate, decline writing nothing), the Settings sheet end
  to end (the seven pages under Alt / Ctrl + the arrows, the dirty
  confirm, Save's frame turning pure ASCII with `tuiprefs.json` storing
  it, the sheet reading it back clean, the Deleting page's switch staged
  by Space and stored beside the glyphs), the source editor on a local
  folder and against MinIO (the bucket picker listing the account, Test
  dialing the typed bucket, Save seating a bucket-scoped source,
  `:copy-url` presigning the selected row), the profile file over
  session sources, and the About / License window with Clear All.
  `TUI-25` walks the help sheet live (F1 on its *Keys* page — the
  section heads and the fold status line —, `End` on the last fold,
  `Home`, `Ctrl+Right` on the *Commands* page and its last fold, the
  turn wrapping, `Esc`, `:help` landing on *Commands* and `Ctrl+Left`
  back on *Keys*); `TUI-26` walks the key map's parity keys over its own
  seeded files (a full battery leaves the shared lab files consumed, so
  the row seeds its own and narrows by the filter with Enter applied —
  an open bar swallows the next key): Ctrl+F, Ctrl+A's count, `i` both
  ways, Space, the filter's Esc keeping the marks by key, Ctrl+U and
  Ctrl+D on the filtered file, the root's two climb refusals, a
  descent and a climb recorded, Back and Forward to both ends with the
  ends said, and Ctrl+N opening nothing. `TUI-27` walks the languages
  over three boots of one fresh installation: under `S3B_TUI_LANG=fi`
  the gate, the face and the Settings sheet are Finnish with no English
  leak (the four terms, Hyväksyn / En hyväksy, never a cancel; the rail,
  the column heads, the empty-rail greeting; Kieli reading Auto), the
  Language row stages English and a mouse press on Tallenna switches
  the whole face at once with `tuiprefs.json` storing `lang=en`; the
  next boot with the override lifted skips the gate and comes up English
  from the stored choice; a boot under `S3B_TUI_LANG=sv` answers the
  override over the stored choice while the sheet's row still reads the
  stored *English* — and a choice saved under that standing override
  seats the session anyway (Suomi, stored). `TUI-28` walks the Delete
  Window on a versioned bucket against MinIO — the row turns the
  bucket's versioning on itself and seeds an object with two versions
  (`versions rm --all` first, so a re-run starts from a clean timeline):
  a bucket-scoped source seated through the editor, `Del` on the
  versioned object opening the three types on the safe one with no
  typed word, Esc keeping it, `Shift+Del` opening on the permanent type
  with its note in the slot, Left choosing keep-current, Tab and Tab
  reaching the verb through Cancel without re-choosing and Enter firing
  the keep-current act — the timeline re-read collapsed to exactly one
  version and zero markers, the latest bytes intact —, and `Del` again
  with the safe default firing the marker act (the row leaving the
  listing, a marker on top of the live version, the plain object beside
  it untouched). `TUI-04` and `TUI-06` are re-pinned on the window's
  frame: the victim's headline with *Counting…* under Cancel, the stats
  growing in place over the no-history consequence line, Enter on
  Cancel keeping the file, and the batch window naming its place and
  its count. The oracles are the
  dictionaries' own words; a substring oracle names its word with its
  own air (*Objekt* is inside the Finnish *Objektit*). A
  modal blanks the frame except its own box, so a row's oracle for a
  dialog is the dialog alone — never "the confirm over the sheet".
- **The static build check** (`scripts/static-check.sh`, CI) proves the
  contract at the build level: six cgo-off cross-builds, statically
  linked ELF, and a boot/quit session inside `alpine` and
  `gcr.io/distroless/static`.
