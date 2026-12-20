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
| open the browser | `s3b tui` (or `s3b` on the headless build) |
| seat the CLI-era store's sources | `:import-legacy` — reads `profiles.json`, seats every source for this session and tells you so; save them to a profile file to keep them |
| learn the keys | `F1` — the key map dialog; `:help` opens the same |
| leave | `q`, `Ctrl+Q` or `:q` — a session with work in flight asks first (*Cancel* is the default; §3) |
| drive it from a script | `S3B_TUI_SIZE=WxH` fixes the geometry, `S3B_TUI_FRAMES=<path>` writes every frame as JSON lines |
| force a look | `S3B_TUI_ASCII=1` / `S3B_TUI_UTF8=1` pick the glyph set, `S3B_TUI_MOUSE=0` keeps mouse tracking off |

A fresh install opens on an empty source rail with one greeting: the
command that seats the sources the CLI-era store holds. Like the
desktop face, the face starts from an empty session — sources live in
the session until they are saved to a profile file — and `profiles.json`
(the store the CLI owned until 0.4) is read on demand: `:import-legacy`
seats every source it finds for this session and says so. The face's
own source editor and profile file are on the roadmap; until they
land, that command is the one road in from disk.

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
`CancelTask`, and the exit ladder's two (`ExitBusyReason` reads
in-memory state only; `ConfirmExit` releases the guard — the desktop
shell it would also ask is nil under the terminal). `Startup` and
`Shutdown` run before the loop starts and after it ends, on the boot
goroutine.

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
| `SetPickers`, `SetProfileDialogs` | native file dialogs | an honest refusal ("file dialogs are desktop-only — enter the path instead") — the face's own path prompts land with the source editor |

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
| `sources` | focus the source rail |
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
  ← / → walk, Enter takes the focused one, Esc cancels);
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
  `nodeps_test.go` pins the zero-dependency contract.
- **The black-box TUI battery** (`TUI-01…`, `scripts/verify.mjs`) drives
  the real headless binary over pipes with `S3B_TUI_FRAMES` as the frame
  oracle, against live engines — recorded in
  [`VERIFICATION.md`](VERIFICATION.md). The face boots from an empty
  session like the desktop, so every row that expects the store's world
  starts with `:import-legacy` (the rig's `seatLegacy`); a row that
  bursts keys at the face waits for the frame that shows the face is
  ready for them (a fast listing shares the verdict's own flush, and
  the delete button is unarmed until the count lands). Every quit is
  the exit guard's (`quitGuarded`: `:q` → the dialog → Tab → Enter),
  because a row's session sources are unsaved by construction; the
  guard's own grammar is walked on a real job by its hermetic twin and
  in the battery's `TUI-15…18` (the guard on every quit key with Enter
  and Esc keeping the session, Ctrl+C ×10 on a local source, the log
  drawer's commands, the tasks panel on a live upload).
- **The static build check** (`scripts/static-check.sh`, CI) proves the
  contract at the build level: six cgo-off cross-builds, statically
  linked ELF, and a boot/quit session inside `alpine` and
  `gcr.io/distroless/static`.
