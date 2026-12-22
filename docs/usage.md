# GUI usage guide

Everything you need to drive the s3b desktop app day to day. The same
content lives in the app (Help → **User guide**, F1) and in the
supported-sources overview (Help → **Supported data sources**); this
page is the long-form version with screenshots. The terminal face of
the same binary has its own [CLI quickstart](cli-quickstart.md) and
[CLI reference](cli.md).

```
Table of contents
  1. Getting started
  2. Supported data sources
  3. Browsing
  4. File transfers — and migrating between sources
  5. Versions & the safety ladder
  6. Bucket administration
  7. Security features
  8. Keyboard map
  9. CLI quick reference
```

---

## 1. Getting started

Install the [release artifact](https://github.com/MikkoP88/s3-bucket-browser/releases) for your platform (or
[build from source](build.md)) and start it: `s3b`
with no arguments opens the desktop app, `s3b <args>` is the CLI —
one binary, same engine.
The same binary also builds windowless — the app served over HTTP
and driven from a browser tab on any machine — see the
[server mode guide](server.md).

### Who gets the app: install scope

The Windows setup wizard asks who the install is for — **Current user
only** (recommended: `%LOCALAPPDATA%`, the user's own Start menu, no
administrator rights to install *or* uninstall) or **All users of this
computer** (Program Files and the all-users Start menu; Windows asks
for administrator approval once). The uninstaller follows the recorded
selection, so uninstalling a per-user install never asks for elevation.
Silent deploys: `/S /CURRENTUSER` or `/S /ALLUSERS` picks the scope
explicitly (a silent run with no flag still defaults to all users, the
behavior of every version before the choice existed), `/D=<dir>` names
the directory, and an existing install is upgraded in place — same
scope, same directory — unless a flag overrides.

The terminal face of the same law is `s3b setup`, on every supported
platform:

```bash
s3b setup install --user     # default — %LOCALAPPDATA%\s3b / ~/.local/bin
s3b setup install --system   # Program Files\s3b / /usr/local/bin (elevated)
s3b setup uninstall          # removes the install the same selection made
s3b setup status             # both seats, the PATH winner, foreign installs
```

An install replaces an existing seat in place; uninstall removes only
the binary and the directory when that directory is the app's own and
ends up empty (nothing parked next to the binary is touched). Windows
registers the seat with App Paths, so Win+R and ShellExecute find `s3b`
without touching PATH. `S3B_SETUP_USER_DIR=<dir>` relocates the user
seat (portable use, CI) and skips shell registration for it. The CLI
never touches the wizard's installs: `setup status` names a foreign
registration without following it, and an uninstall leaves it standing.

Reopening the app picks up where browsing left off: the main view
re-seats the last location — a bucket, one of its folders, a remote
directory, a workstation folder — while its source still exists; a
seat whose source has disappeared falls back to the first source’s
home.

![First launch — onboarding](screenshots/onboarding.png)

### Add a data source

Click the **+** next to *DATA SOURCES* in the sidebar (or the button on
the empty state). Every connection — an S3 bucket, an SFTP server, an
FTP site, a WebDAV share, a local folder — is a *data source*; click one
in the tree to browse it in the main view. Sources are color-coded, and
each carries a live connectivity ball (green = reachable). **File →
Data Sources…** opens the manager: every configured source in one
list with its type and target, Edit reopening the editor on the
row, Remove beside it, Add starting a fresh one.

The **+** opens the source editor: type the connection (endpoint,
region, keys, session token), tick the wire options — **Path-style
addressing** for MinIO-style endpoints, **Skip TLS verify** for
self-signed labs — and prove it before saving with the footer's
**Test** (a ✅/❌ verdict on the exact draft, nothing written). The
bucket field needs no typing either: **Pick…** opens a modal picker
listing every bucket the credentials can see, with a live filter and
a count, and choosing one seats it into the field. Tick **Read-only**
and the source mounts read-only: a 🔒 sits after its name in the
tree, and the app refuses every write on it before a wire is touched.
Every source type carries the same checkbox — S3, remote and local
alike.

![Data sources in the sidebar](screenshots/sources-tree.png)

### Import existing credentials

Don't retype what you already have. **S3 Credential** (File menu or
the welcome screen) reads:

- **AWS INI** — `~/.aws/credentials` + `~/.aws/config`; profiles with an
  `endpoint_url` become MinIO / R2 / Wasabi / … sources, plain profiles
  connect to Amazon S3
- **rclone** and **JSON** config files, `.env` files
- **Encrypted `.s3bprofile`** containers (your saved workspaces)
- **KMS / secrets services** — HashiCorp Vault, AWS Secrets Manager,
  Azure Key Vault, GCP Secret Manager — including fully custom HTTP
  endpoints (URL / JSON path / headers)
- **Manual entry** — *Enter manually…* types the fields directly: S3
  (endpoint, region, access keys, session token, an optional pinned
  bucket) or any remote protocol (host, port, username, password,
  start directory). Required fields are marked; the secret is stashed
  on the Go side like every other candidate, so the live test and the
  import path are exactly the file and service roads.

Every candidate is listed with a live **bucket-count test** before you
commit. Picks accumulate: add from several files and services in one
go, remove any row (or clear the list), then import the checked ones
— the imported bucket's content opens immediately.

The dialog is a manager in the Data Source idea: the S3 data sources
you already have seat at the top — endpoint and bucket scope on every
row — and **Remove** asks before it takes a source down (Cancel keeps
it), so a credential that outlived its usefulness leaves the same way
it arrived.

![Credential import with live test](screenshots/import-credentials.png)

### Save your workspace

Data sources live in the session until saved — the status bar counts
unsaved sources. **Ctrl+S** / File → *Save profile file* writes an
encrypted `.s3bprofile` (scrypt + AES-256-GCM, password of your
choice; a profile never saved yet — or one holding session-only
sources — takes Save through the save-as flow) you can reopen, keep
or share. New / Open / Close profile file ride the sidebar’s
background context menu (right-click the source tree). On first
launch the welcome screen disappears for good as soon as one source
exists.

**File → Clear All…** resets the workspace to a freshly opened state
(behind a Cancel / Clear confirm, like Exit): every dialog and
floating window closes, the dual pane closes and unbinds, selection,
clipboard and filter rest, the history empties, the remembered last
view goes with the rest of the session, and the view re-homes to the
first source. Saved settings, sources and preferences survive — and
running transfers keep running.

### Where secrets live

Keys and passwords go to the **OS keyring** — Windows Credential
Manager, macOS Keychain, Linux SecretService — with a `0600`-permission
file fallback on headless hosts. Secrets are masked in all output and
never written to logs. See [security.md](security.md) for the full
model, including the opt-in **Secure Storage** mode that encrypts the
whole source store as one AES-256-GCM envelope.

### If the app won't start

A launch with no window and no error is almost never a broken install —
it's leftover state from a hard-killed session. When the app is killed
outright (power loss, crash, force quit), its WebView2 helper processes
can survive and keep holding the browser-profile lockfile, and every
later launch used to block on that lock silently. The app now clears
those orphaned helpers itself before opening a window, and if the
window still hasn't appeared after 60 seconds it says so — a message
box (Windows) or terminal line (Linux/macOS) instead of an invisible
hang, with the details in the event log (**Ctrl+L**). Starting it
again after that message normally just works.

A second launch is also not a broken start — by default the app keeps
one window at a time on Windows: launching it again (double-click,
taskbar, a second shortcut) brings the instance that is already
running to the front, restoring it if it was minimised with its popout
windows lifted behind it, and the new process quietly exits. But a
second window is now a first-class thing, not a fight: **File → New
window** (**Ctrl+N**), `s3b --new-instance`, or S3B_MULTI_INSTANCE=1
before launching opens another full window beside the first. Every
opted-out window seats its browser state on its own per-instance
profile (the seats of windows that no longer run are swept at the next
boot), the windows share nothing that could hang, and they no longer
stack invisibly on the first window’s exact remembered position —
the OS cascades them. Two windows can still meet at the data, so two
seams are guarded: a profile file open in one window is refused in
another (its path stays locked while open — two windows can never edit
the same container), and each window opens one OS file/folder dialog
at a time — a second picker in the same window is refused until the
first closes, so two explorers can never overlap and trick a pick
into the wrong one. The pickers also know where they belong now:
every OS file/folder dialog opens centered on the app's window and
stays above it (owned by it — no more hunting for the explorer on
another monitor), and while one is up the app's other windows stand
back so a click meant for the dialog lands in the dialog. The shared
log files serialize the same honest way: every window appends to the
same events.jsonl and transfers.log, and the writes take turns
through a lock file beside the sink — under contention a line is
dropped rather than the app blocked, so two windows can never
interleave half-lines into the log.

Windows Server needs one thing client Windows has by default: the app’s
window is an Edge WebView2 view, and Server SKUs (and stripped-down
Windows installs) ship without the WebView2 Evergreen runtime. A launch on
such a machine used to die before any window existed — nothing happened
at all, no error anywhere. The app now checks for the runtime before it
tries to open a window and refuses loudly instead: a message box carrying
the fix (`winget install Microsoft.EdgeWebView2Runtime`, or the standalone
download from Microsoft’s WebView2 page). Install it once and the app
starts normally.

If that message box says another copy of the app is already running but
could not be raised, the previous instance is wedged — end the s3b
process in Task Manager (or reboot) and start again. And if Windows
itself warns about the build’s publisher or certificate, that is the
self-signed release identity: a one-time, per-machine import makes it
trusted — see [signing.md](signing.md), “Trusting the self-signed
certificate on a fleet machine”.

---

## 2. Supported data sources

One UI, one CLI, one transfer engine — the source type changes, nothing
else does.

| Kind | Protocols | Notes |
|---|---|---|
| S3-compatible | `s3://` | Amazon S3, MinIO/AIStor, Wasabi, Cloudflare R2, Backblaze B2, DigitalOcean Spaces, IBM COS, Hetzner Storage Boxes, Ceph RGW, Dell ECS, NetApp StorageGRID — provider quirks are detected and surfaced before a request fails |
| Remote filesystems | `sftp://` `scp://` | SSH; host, port 22 default, password auth, anchored root path |
| | `ftp://` `ftps://` | plain and TLS; ports 21/990 defaults |
| | `webdav://` `webdavs://` | RFC 4918 over HTTP(S); Apache, nginx, rclone serve webdav, Nextcloud, IIS |
| Local filesystem | — | the secondary pane (F9) browses local drives; any source type can be bound to it |

Every data source is exactly one root: an S3 source is one bucket, an
SFTP/FTP source is one server directory (or the whole host — still one
root), a WebDAV source is one endpoint path, a local source is one
folder. Nothing sits above a source's root — there are no
account-level sources. `s3b source add s3://my-bucket` (or the
`--bucket` option) is the bucket-scoped form the source editor
requires and credential imports build — one source per bucket, named
after it. Workspaces from older versions may still hold account-wide
S3 sources: each splits automatically — one bucket-scoped source per
visible bucket, named after the bucket — the first time the account is
reachable, while an unreachable account keeps its legacy source and is
retried on every sources refresh and reconnect (the editor's *Split
into one source per bucket…* button does it on demand, `s3b source
split NAME` on the CLI). **New bucket…** on the sidebar or an S3
source's context menu creates a bucket and seats its data source in
one step, and deleting a bucket removes its data source with it. On
the CLI every source is reachable as a URI (`team-files://docs/`,
`vault://media/…`) with the same flags everywhere.

All of them browse, upload, download, rename and delete like any other
source — and join the same transfer matrix (drag & drop, copy/paste,
directory compare) with S3 and the secondary pane.

Any of them can mount read-only — tick **Read-only** in the editor
(or `--read-only` on the CLI's `source add`): the source carries a 🔒
after its name in the tree, and the app refuses every write on it
before a wire is touched — uploads, pastes, renames, deletions, transfers in,
admin-panel mutations and version destruction all answer with the
read-only refusal, their buttons resting disabled, and a write
slipped past the resting buttons is refused at the bridge just the
same. A read-only seat is the safe posture for browsing and auditing
an account you must not disturb: nothing you can click mutates it.

---

## 3. Browsing

![Main window](screenshots/main-view.png)

- **Sidebar tree** — sources → folders; an S3 source IS the bucket. Every source wears
  its type as a bold text label (S3, SFTP, WebDAV, …) painted in its
  accent color — the same badge rides the breadcrumb roots and the
  source pickers. Click to navigate; right-click a node for
  Properties, the Admin panel, transfers and more. Folders expand
  lazily; a folder level that runs to thousands of rows renders a window
  of it — four hundred rows to start, grown a page at a time by the
  scroll seam, the walk or the strip under the tree whose **Show more**
  verb speaks how many rows are shown of how many exist, hidden while
  everything fits; buckets with versioning carry a 🔄 icon,
  object-lock buckets a 🔒 icon — hover one and its meaning surfaces
  as a soft tinted chip in the row's own color, never an underlined
  glyph (an underline strikes through an icon's feet and reads as an
  artifact). Drag the sidebar's right edge to
  resize it (double-click resets).
- **Data sources filter** — the funnel left of the **+** in the sidebar
  header narrows every data source at once. A plain word matches
  anywhere in a row's name (case-insensitive substring); `*` and `?`
  are wildcards (`prod-*`, `?ightly`); space- or comma-separated
  patterns OR together. Matches surface through the whole hierarchy —
  folders inside sources, not just source names — with
  pass-through ancestors dimmed, and the pattern narrows the Favorites
  list to matching buckets too. Everything the tree has loaded filters
  as you type; emptying the box restores the tree, Enter applies at
  once, and Escape closes the panel but keeps the pattern. The
  sidebar's bottom bar counts the tree at all times — *n* items with
  no filter, *n* shown while one narrows it — taking over the plain
  item count the window status bar used to carry (that bar now speaks
  only for a selection). When a pattern matches nothing loaded, the
  no-match note offers **Search all folders**: the walk loads the
  unloaded depths of every source in the background (the bottom bar
  names the source being scanned, and its Stop button cancels and
  opts back out) so deep matches appear without opening anything.
  The funnel icon and the bottom bar hide themselves when there are
  no data sources.
- **Connection status** — the ball beside a source's name says whether
  it is reachable: green connected, red connection problem, busy while
  a probe runs (hover for the exact state; right-click the source for
  Test / Reconnect). The source behind the view you are looking at is
  probed once a minute, so a connection that drops mid-session shows
  itself without any refresh: a slim strip appears above the content —
  *not connected — showing previous content* — while the rows you were
  browsing stay on screen. **Reconnect** (on the strip, on a failed
  view's error panel, or in the source's right-click menu)
  re-establishes the connection and reloads the view; a failed load
  names its cause ("Source not connected", "took too long to load")
  instead of a generic error; and when the connection comes back on
  its own, the strip clears, the view refreshes itself and a toast
  says so. The strip's × hides it until recovery.
- **Toasts** — confirmations, completions and errors land as brief
  toasts stacked in the window's bottom corner, raised clear of the
  content bar and the secondary pane's info bar so they never smother
  the counts under them, and each carries a ✕ to dismiss it on the
  spot instead of waiting out its timer.
- **Grid** — Windows-Explorer selection: click, Ctrl+click, Shift+click,
  Ctrl+A (all), Ctrl+I (invert), marquee drag-select, type-to-jump. The
  funnel row under the header filters per column; right-click the header
  to pick which columns show; Ctrl+F focuses the quick filter. The Type
  column names common file types ("PNG image", "Text document") in the
  UI language — anything else shows as an extension file ("DAT file") —
  and is on by default. Settings → View holds the one Columns
  partition for every view — main view, secondary pane, Search
  window — under a chooser: the full catalog as an ordered
  check-list where a tick shows a column, the list order is the
  column order (drag a row — or press Alt+Up / Alt+Down on a focused
  row — to move a column), each row names
  its data type (Text, Number, Date & time) and Name stays locked
  on; the out-of-box set is Name, Type, Size and Date modified —
  the same set, in the same order, that the Search window starts
  at.
  Opt-in columns: Date created (bucket views, WebDAV
  creationdate, Windows local birth times), Mode (local and SFTP
  permission bits), Storage class and ETag — via the header menu or
  Settings. One catalog seats every view: the main view, the
  secondary pane and the Search window carry the same column set
  through their headers, their header pickers and that Settings
  partition, and a column whose data an engine does not carry
  (Storage class outside S3, Mode outside local and SFTP, Date
  created where no birth time exists) shows empty cells — the
  column never hides itself. Folder rows follow the same
  presence-driven contract: a folder shows its date, class and ETag
  where its source reports them — a bucket's creation date in the
  buckets view, a folder marker's own metadata on S3, a directory's
  real timestamps and mode on local, SFTP and WebDAV — and Size fills
  in lazily for folders too: a listing cannot know a folder's content
  size without walking it, so the cell starts empty and fills from a
  background usage walk a moment after the listing settles (the same
  walk the content bar and Properties ride), painted in place — no
  re-sort, no lost selection — on every view: bucket lists, S3
  folders, remote engines, the workstation, the secondary pane and
  Search results alike; a folder the engine cannot answer stays an
  honest blank rather than a wrong number.
  Columns resize by dragging a header
  edge — the edge follows the pointer exactly, and growth beyond
  what the pane has becomes the horizontal scrollbar rather than
  squeezing the other columns (double-click resets; Arrow keys
  resize a focused edge) —
  and reorder by dragging the header itself; widths and order persist
  per pane, and the header picker's Reset columns brings the
  out-of-box set, order and widths back in one click.
- **Huge listings** — a content view that runs to millions of rows
  streams in seamlessly: the first rows land while the very first page
  still streams, further windows seat themselves as the viewport nears
  the loaded edge, and once the held model outgrows its budget the far
  edge above the viewport trims away behind a stable scroll height —
  climbing back refills from a checkpoint. No **Show more** control
  exists in the content view: scrolling is the whole continuation
  grammar. The DOM stays a small row pool however many rows the view
  holds, and the quick filter answers over the held rows.
- **Content bottom bar** — the strip along the bottom of the content
  view answers *how much is really here*, with the active data
  source's type badge and name in bold on the bar's right end (the
  same identity format every source presentation wears): with nothing selected
  it is the real
  recursive size of everything listed; select rows and it is the
  recursive size of the selection — a folder always counts its whole
  interior, WinSCP-style. It works on every source type the view
  hosts — bucket lists, S3 folders (versioned, suspended or plain)
  and every remote engine (SFTP, SCP, FTP(S), WebDAV), the
  workstation walking its real folder trees too (only the drive-roots
  view keeps the listing-level floor — no wholesale drive walks) —
  always
  for the one source you are browsing, never an aggregate across data
  sources. On buckets with versioning the history is priced in next
  to the live content (noncurrent version bytes and delete markers —
  the real storage bill). Walks run in the background
  ("calculating…" meanwhile), are cached per folder so revisiting is
  instant, and a failed walk falls back to listing-level sums marked
  *partial — at least this much* with the error on hover.
- **Global bar** — the slim bar under the menubar carries the
  controls that act on the app as a whole, not on one view:
  **Dual-pane** (F9), **Compare** and **Synchronize** (both need
  both panes by definition), the light/dark theme toggle and **?**
  (the keyboard
  map, F1). Each pane's own toolbar keeps only what acts on that
  pane — back, forward, refresh, Home, upload, download, new
  folder, new file, Search — the same set in the same order on both
  sides, so the main view and the secondary pane stay
  button-for-button twins of each other below the global bar.
  **Home** on the main side returns to the open data source's start
  view — its contents root, a remote's root (a legacy account-wide
  source's bucket list) — and to
  the workstation home folder when a local folder owns the main
  view; Home on the secondary pane is the Dual-pane picker's
  **Home view** — the workstation home folder. The seam between them
  drags to rebalance the pair — a session-only share, so resizing the
  window scales both panes together, every fresh launch opens them
  equally wide, and a double-click on the seam restores the even split.
- **Path bar** — the breadcrumb shows where you are; click it (or the
  edit icon) and it becomes an editable line holding the view's typed
  source address, `scheme://Name/folder/` —
  `s3://team-files/docs/`, the scheme speaking the source's type
  (visible only while editing; the workstation side stays a bare
  native path). The same line minus its scheme is the
  `Name/contents` form the Copy path action puts on the clipboard,
  and a bare source name means that source's home view (the bucket
  list, or a scoped source's root). The line is a
  universal address bar: the seeded typed form and the plain
  `Name/contents` form paste straight back — the scheme names the
  source's type, the first segment its name — and a bare local path (`C:\Projects`,
  `\\server\share`, `~`, a `file:///C:/Users/...` or
  `file:///home/...` URL), an `s3://bucket/key` URI or a connection
  URI (`ftp://user:pass@host:21/root`, `sftp://`, `webdav://`) opens
  where it points. A local address opens the workstation folder right
  in the main view: the breadcrumb walks the native path (a `C:` root
  crumb, or `\servershare` for a UNC root), rows carry sizes and
  timestamps, and the folder's context menus, properties, Find scope
  and size bar all speak local — Copy / Cut put real files on the OS
  clipboard, Paste and dropped files transfer in from any view, Delete
  and upload work as anywhere else, while rename, New folder and New
  file rest (no local API — Explorer's job, the toasts say so) and
  drags between two local spots stay Explorer's too. An `s3://` URI
  names a source outright when its first segment is one (else it
  resolves the source that owns the bucket); a connection URI no
  source matches stands its source up on the fly and opens its root. Back /
  forward
  history works like Explorer — including its finer rule: any climb
  to an ancestor (a breadcrumb segment, the data-source tree, the
  parent row, a typed path above the current one) leaves the deeper
  view one Forward away instead of cutting it, and re-listing the
  very same place moves no history at all. The parent-directory
  row ("..") is the
  first row of the listing itself, WinSCP Explorer-style — it scrolls
  with the content, one click climbs a level from any content view,
  and it floats over the empty-folder note so even an empty folder
  shows its parent. Where nothing sits above it — a source's top
  level, including a bucket-scoped source's root (its home IS the
  bucket's contents; the account bucket list is unreachable) — there
  is no row at all, and it steps aside while a loading,
  error or first-run panel owns the area. The feature is opt-in as a
  whole (Settings → View, off by default — the View menu carries the
  same toggle): while hidden there is no row anywhere and the climb
  keys rest; while shown, Alt+↑ and Backspace climb from the
  keyboard (the toolbar's Up button is retired), and
  back / forward wear arrow icons. The row wears the same folder glyph
  as every folder row — a backward-arrow badge riding its corner
  marks the climb — beside the `..` caption, seated in the Name
  column exactly where a folder's own name sits — resizing or
  reordering the columns never breaks the seat.
- **Favorites** — star a location for one-click jumps: an S3 bucket
  or folder, a remote directory, or a workstation folder, from any
  grid or tree context menu (the pinned row’s own menu opens or
  unpins without navigating). A favorite keeps its own source — a
  pinned folder jumps home even after you switch data sources — and
  favorites persist across reloads and Clear All.
- **Search** — Ctrl+Shift+F opens the Search window (also the toolbar
  button, View → Search, or *Search in this folder…* from a context
  menu — the menu presets the scope): WinSCP's Find window,
  modernized — a filter form pinned on top, and below it a results
  area wearing the app's own content-area chrome: the same column
  header, hairline rows and bottom bar as the main view, framed as a
  content panel by the app's standard hairline border, seated at the
  form's side inset. The window rides wider than the app's shared
  wide tier so the four-column table breathes, and the Source column
  carries the type badge plus a source/bucket pairing whole. **Name**
  and **Sources** sit side by side, always in view: Name is a
  substring or glob (Enter runs the search from any field),
  Sources is a flat list with no grouping — *All data sources*
  (the default: every data source from its root — an S3 source is one
  bucket, a remote source one host root) and each configured source
  by type and name
  (`S3 · team-files` — the type badge's text form; the pane's source
  picker labels its options the same way), an S3
  source searched in its one bucket (a legacy account-wide source,
  its every bucket), a remote source
  (local, SFTP, FTP, WebDAV) from its root. Every search honors
  each source's own boundary — a bucket-scoped S3 source is
  searched in its one bucket alone (buckets that belong to other
  sources over the same endpoint never leak in under its name), a
  legacy account-wide source keeps its every-bucket walk, and a folder
  preset scopes the walk itself to that folder — and two Search
  windows running at once never cross-paint: every page a window
  paints belongs to its own run's token. Everything else folds
  out under the *More filters* disclosure chip, whose label counts
  the filters you have set: **Kind** (any/files/folders),
  **Limit**, **Extension** (comma list, dot optional), **Path
  contains**, **Larger/smaller than** and **Older/newer than** —
  every filter works the same across S3 and remote sources
  (storage class never could, so it left the window). A **Clear**
  button resets the whole form. Results stream in as grid rows
  with type-matched icons (folder, image, video, archive,
  document …); clicking a column header sorts ascending, again
  descending — and the headers answer the keyboard: Tab seats the
  column sort row, the arrows walk the seats, Enter sorts the seated
  column (the search results carry the same grammar, their header
  cells also speaking the sort state to screen readers). The columns
  are the main view's own — the one
  catalog seats both views — and carry its whole mechanics:
  drag a boundary to resize (arrow keys resize from the keyboard,
  a double-click hands a column its standard width back), drag a
  header sideways to reorder, right-click one for the add/remove
  check-list (name always stays; *Reset columns* restores the
  out-of-box set) — the layout persists per window across runs,
  and the same choice lives in Settings → View's Columns
  partition: pick the Search window in the chooser to show, hide
  and order its columns there too. A
  run spanning several origins adds a **Source** column parked at
  the far edge — it resizes like any column, but never reorders
  and never lists in the check-list — and a single-source run
  drops it; a
  double-click (or Enter)
  jumps to the object and selects it. A run that matches more
  rows than any DOM should seat renders a window of the model: the
  status bar always speaks the true count, a strip under the list
  speaks how many rows are shown of how many exist, and its **Show
  more** button grows the window (sorting still orders the whole
  model; the arrow walk speaks the rendered window). Only the results
  scroll —
  the form stays put — and a running search can be stopped from
  the window.
  The secondary pane's own **Search** button opens the same window
  auto-selected on the pane's current location: one locked scope in the
  dropdown — the opened data source by NAME plus its path (a bucket, a
  remote folder, a workstation directory; at the source's own root the
  label is its typed name alone, no dangling slash), no *All data
  sources* and nothing else to pick, the Sources input itself disabled
  so the scope cannot be changed — and its dropdown arrow drops with
  it, so the dimmed input cannot read as a control that opens — and
  a pick lands on the pane and
  selects the
  row. A source named after its bucket (the credential import's own
  naming) reads once in the Source column and the scope labels — never
  doubled.

![Search](screenshots/search.png)

- **Edit in place** — right-click a file → *Edit* (F4) opens it in
  the app you pick (the OS "Open with" chooser) or the system default
  — any file the panes seat: S3 objects (the view source's or a named
  source's, in the main view or the dual pane), remote source files
  (FTP/SFTP/WebDAV/local-root), and workstation files (those just
  open; the file itself is the store). Every save uploads
  automatically, and on versioned buckets each save becomes a new
  version, so nothing is ever lost. Uploads are conditional: if the
  file changed on the server while you edited, the push refuses
  instead of overwriting it — the row turns ⟳ *changed on server*,
  and you decide: *Push anyway*, *Reload from server* (discarding
  your pending edits), or stop and discard. Both decisions seat a diff
first — your staged edit against the server's current bytes as one
unified view, red what leaves and green what lands, so the consent is
content-shaped rather than label-shaped (binary files show sizes;
identical contents say only the server clock moved; the first 256 KB
of each side is shown, noted when cut; a file the teammate deleted is
named — a forced push recreates it, a reload fails honestly). Remote
sources carry the
  same guard in their own grammar: the push checks the file's size
  and modification time as they were when the session pulled it. The
  CLI twin is `s3b edit PATH` — one guarded round trip in the
  terminal (`$VISUAL`/`$EDITOR`, a conflict refused with your edit
  kept, `--force` to overwrite, a missing file created on exit).
- **Preview files** — double-click an image or a text file (or
  right-click → *Preview*) to see it inside the app: a lightbox over
  everything, no download, nothing touches disk — the view reads a
  bounded slice through the bridge and seats it in place, images
  fitted (a click toggles actual size), text files (readme, config,
  CSV, log…) in a monospace scroll with Wrap and Copy verbs. Arrow
  keys walk the folder’s previewable files in grid order — text and
  images one union — and Esc closes. The same seat works everywhere
  files live: S3 objects, remote sources, workstation files and the
  dual pane. Files past 16 MiB are refused aloud — download those
  to view them.
- **Gallery view** — the 🖼 toolbar button (or the pane's own) trades
  the rows for tiles: a glyph and name per item, a live thumbnail for
  every image (a bounded preview sliver — no download), the same
  selection, verbs and context menus the rows own, and the arrow keys
  walking visual order with Enter activating, Home/End holding the
  ends and PgUp/PgDn striding a page. Tiles drag the way rows drag —
  drop files on a folder tile to transfer into it (same-bucket drops
  default to a move, Shift forces one anywhere, Ctrl keeps a copy),
  and drag a tile out to another app through the OS gesture. The pane
  face carries the keyboard too: focus inside the pane and the keys
  walk the pane tiles while the main view stands still. Typing
  answers in either face — letters jump to the first name that
  carries them, and a small chip in the listing’s corner says what
  the buffer holds while it lives. The choice is
  a preference and persists across sessions; both views share one
  listing, so filters and sorts speak in either. A bucket with more
  pictures than any DOM should seat renders a window of the model:
  three hundred tiles to start, a strip under the tiles speaking how
  many are shown of how many exist with a **Show more** button that
  grows the window, the scroll itself growing it as the end comes
  near, and the keyboard walk growing the seat it names (selection
  still speaks the whole model, exactly as the row pool does).
- **Inspector** — F8, the ℹ button on the global bar or the View
  menu seats the global inspector: a full-width details band — the
  second top bar — running under the global bar, above the split,
  one panel for the whole app (the panes carry no inspector of
  their own; the one toggle owns every seat). Whatever you select
  shows its facts the instant the selection changes — kind, size,
  modified, key — read from the row itself with no round trip, and
  every fact on the band is real selectable text — select it, copy
  it, paste it anywhere. The verbs sit in two professional groups
  at the band’s right edge: the primary group carries the seat’s
  main actions in the dialog-primary idiom (Preview or Open, Edit,
  Download… — Edit resting disabled when the source is read-only),
  the quiet secondary group the utilities (Copy path, Copy name,
  Properties…). Behind the instant facts, the storage facts the
  wire owns enrich asynchronously — an object’s ETag, content type
  and encryption, a folder’s object count and total size — behind a
  visible loading pulse, never blocking the band. A multi-selection
  aggregates (items, total size, common prefix, modified range),
  and with nothing selected the band summarizes the view — the
  location, item and size counts, the source. Whichever grid spoke
  last owns the band — the main view or the dual pane — and the
  choice persists across sessions. The deep facts (retention,
  versioning, the full admin state) stay one Properties… click
  away.
- **New file** — the WinSCP flow: Shift+F4, the 📄+ toolbar button or
  *New file…* in the context menu opens a small dialog for a file name
  and type (a dozen common extensions, or none). The empty file is
  created first, then handed to the editor you pick — the OS
  "Open with" chooser by default, respecting the Settings → Editing
  choice. Cancelling the picker, or having no app, still leaves the
  created empty file behind; nothing is lost. The dialog previews the
  exact object name live, and the name composes the way you expect
  (`notes` + `md` → `notes.md`; an extension already in the name is
  not doubled). Works the same on S3
  and on remote sources — on both, the created file is handed to the
  editor; shows as a 📄 *Creating* task in Running tasks.

- **Dual pane** — F9 or the **Dual-pane** button on the global bar
  opens an optional secondary pane beside the main view: a full
  twin of the content area — its own toolbar (back, forward,
  refresh, Home, upload, download, new folder, new file, search),
  interactive breadcrumb, quick filter,
  back/forward history, parent row and status line. Each app run
  opens it on the workstation's home folder (like the old Panes
  panel, never an empty stop); right-click any data source, bucket
  or folder in the tree and choose **Open on secondary pane** to land
  there directly, and if the remembered source ever disappears the
  pane's source picker stands up to choose another.
  The pane's path bar carries the main one's every function: click its
  empty area and the breadcrumb becomes an editable line holding the
  pane's typed source address (`scheme://Name/contents`, or the bare
  native path `C:\Users\...` when the workstation side is bound) — copy it out,
  paste any address the main bar takes
  and the pane goes there: another source's `Name/contents` path
  points the
  pane at it, a bare local path or `file:///` URL rebinds the pane to
  the workstation, an `s3://` URI or a connection URI binds it to
  that source (standing one up when none matches), Enter goes, Esc
  cancels.
  Any source type binds to it — S3, SFTP, FTP, WebDAV, local drives —
  and inside the run it remembers where you left it, reopening
  there (closing the app forgets: the next run starts over at the
  home folder). The pane’s empty-area **Paste** works even where the
  pane sits at an empty location: an S3 binding with no bucket open
  asks which bucket should take the paste (the pick navigates the pane
  there and the transfer lands in it; Cancel pastes nowhere), and a
  directory-less workstation side lands the paste in the workstation
  home. Drag between
  panes transfers, and **Compare** — on the global bar, since it
  needs both sides — color-codes newer / older / size-diff /
  only-here between the two sides, with the strip under the toolbar
  as its face: the pair named while the wire is out (the button
  parked), the verdict summarized on landing (“✓ 2 identical · ← 1
  only on left · …”, the details dialog stacking with every count),
  a failure with its own Retry, an X that clears the banner and both
  grids’ decorations, and a verdict that retires by itself when
  either side moves on. The **Dual-pane** button does
  what it says: with the pane open it closes the pane; with the pane
  closed it opens — unless the pane was left on a view that is not
  the default home, in which case a small picker appears under the
  button (the pane stays hidden) offering where the reopened pane
  should point — **Home view** (a house glyph) starts over at the
  workstation's home
  folder with the history cut clean, and **Return to last view**
  reopens straight on the remembered spot (through history, so Back
  undoes the jump). Escape or a click outside dismisses the picker
  and the pane stays hidden — F9 plain-toggles the pane either way,
  and the pane's × stays a closer. When the columns run narrow each
  toolbar folds on its own measured width — word labels go first
  (tooltips carry the full names), and the buttons themselves fold
  away only when that toolbar's own column is truly cramped, so an
  ordinary window with the split open keeps every button in glyph
  form on both sides.

![Dual pane with directory compare](screenshots/dual-pane-compare.png)

- **Synchronize** — the ⟳ **Synchronize** button on the global bar
  (View → Synchronize; it needs the dual pane open) plans a sync
  between any two sides the panes seat — a local folder, an S3 bucket
  folder, a remote source directory — and runs it: missing and
  size-differing files copy each way — mtimes never matter, and the
  run rides *skip* semantics, so whatever landed at the target in the
  meantime stays put. The plan dialog shows each direction as its own
  capped section (file, size) — upload/download wording for the
  local↔S3 pair, destination-worded "Copy to …" for every other
  pairing — a direction picker narrows the run to one side only, and
  *remove files that are not at the source* — off by default — adds
  the delete legs, which run one direction at a time through the same
  confirmation windows as every delete. The one refusal is the
  degenerate pair: both sides naming the same location. The same
  predicate the CLI's `s3b sync` rides computes the plan, and that
  CLI now takes the same operand grammar `cp` speaks (`s3b sync
  vault://media ./mirror`), so the faces agree on the whole matrix.
  *Keep synchronized* — off by default beside the remove-extras opt-in,
  with its own seconds field (30 by default) — turns the one-shot run
  into a standing mirror instead: the Run click is the standing
  consent, and every interval re-plans and re-runs the same legs
  headlessly — no further prompts, bulk deletions above the safety
  threshold skipped and named rather than forced, any hard failure
  stopping the loop with one honest note. It lives for the session
  only: reopen the Synchronize dialog to stop it (the button has
  become **Stop auto-sync**, and disarming reverts it in place). The
  CLI twin is `s3b sync --watch` (`--interval` to change the
  cadence), which re-runs the pair until Ctrl+C.

- **Floating windows** — the views you keep an eye on — File transfers,
  Running tasks, Search, the User guide, the keyboard map, the sources overview,
  the license information, the connection Doctor — open as draggable
  non-modal popouts: no
  grey-out mask, the app underneath stays fully usable while a transfer
  crawls or you read the guide. They resize from the corner grip,
  stack like real
  windows (any press raises one, Escape closes the topmost), each
  remembers where you left it — position **and** size survive every
  reopen, and only closing the app forgets them — and reopening a view
  just focuses its floating window instead of stacking a duplicate.
  Clicking **any** app window — the main one or a popout — brings the
  whole group forward above other applications (the clicked window on
  top, the rest keeping their stacking), so the app never ends up
  scattered window by window behind other programs.
  File transfers and Running tasks are the exceptions: their width is
  a fixed 490 px footprint that never moves (native windows are not
  user-resizable at all; the grip adjusts the height only), and what
  they remember between reopens is placement, not size.
  Native popout
  windows open centered on the display the app window is on
  (multi-display aware — they follow the app onto whatever monitor it
  lives on); Settings → View → *Popout windows open centered on* pins
  them to the app window's own center instead. A native popout carries
  only the OS window chrome — the in-page header stays hidden, so there
  is no second title bar or close icon.
- **Light/dark theme** and 15 built-in languages (English default,
  auto-detect optional) — switchable in Settings and, for the
  theme, straight from the global bar's toggle.
- **Settings commit on an explicit Save** — every control in the
  Settings dialog stages into a draft until you press Save (disabled
  until something changes; Save applies everything and closes the
  dialog). Closing with unsaved changes asks before discarding, and
  Reset to defaults stages the defaults without applying anything. The
  Security page is the one live control — enabling it rewrites the
  store on the spot.
- **Engine tuning in Settings** — Settings → Network sets the *Listing
  timeout* (cuts off listings, object stats, share-link generation and
  source tests on a silent endpoint; every page of data resets the clock
  — default 30 s), the *Compare timeout* for one deep pane-to-pane
  compare walk (default 5 min) and *S3 retry attempts* per request
  (default 3). Settings → File transfers → *Transfer engine* sets the
  multipart *Part size* and *Parts in flight* (Auto = SDK defaults) and
  the *Stall threshold* that flags a transfer row Stalled when no bytes
  move (default 10 s). Values persist in the config folder
  (`appsettings.json`), apply without a restart and clamp to safe
  ranges.

![Dark theme](screenshots/dark-theme.png)

---

## 4. File transfers — and migrating between sources

Every combination of the sources above transfers through the same
engine, which makes **migration** — S3 → SFTP, WebDAV → S3, local →
R2, MinIO → Wasabi — a drag or a `cp` away.

- **Upload** — the toolbar ▲ button and every context menu open one
  Upload flyout: **Files… (Ctrl+U)** picks files, **Folder…** a whole
  directory tree — or just drag files/folders from the OS anywhere onto
  the window.
- **Download** — toolbar ▼, Ctrl+D, Enter, or the context menu.
  Multistep transfers are multipart and resumable per file. Dragging rows
  **out of the window** is a download too: a plain drag of a files-only
  selection onto Explorer, Finder or the desktop drops real files (staged
  through the transfer engine and streamed — no modifier key); releasing
  the same gesture back over the app window is an internal move/copy.
- **Copy & move** — Ctrl+C / Ctrl+X / Ctrl+V, or drag rows onto folders,
  the tree, or the other pane. Same-source S3 copies run **server-side**
  (no traffic through you); hold Shift while dragging to force a move;
  cross-source drags spool through an encrypted temp workspace when
  Secure Storage is on.
- **Shared with File Explorer** — Ctrl+C in Explorer, Ctrl+V here: the
  copied files upload into the open folder. The other direction works
  too: Ctrl+C on remote rows quietly mirrors small selections (≤ 500
  files / 256 MB) onto the OS clipboard through a hidden staging
  download — never a row in File transfers, never an auto-opened window
  — so Ctrl+V in Explorer pastes real files; pasting inside the app
  still uses the reference copy and runs the transfer then. Copying
  real local files in the secondary pane's local view hands them to the OS
  clipboard directly. Cut never mirrors — an Explorer paste of a cut
  would move. **Last copy wins** on both sides. Machines that must not
  touch the OS clipboard can turn the whole bridge off: Settings →
  File transfers → *Explorer copy & paste* (on by default).
- **Text instead of files** — the context menu (or Edit → Copy as)
  copies names, normalized `Name/bucket/key` paths (the form the
  path bars paste straight back; local rows copy their bare native
  path) or URLs to the OS clipboard.
- **Conflicts & safety** — every transfer states a conflict policy
  (overwrite / skip / rename) with a live pre-check that lists exactly
  which files collide, and can be throttled (256 KB/s … 1000 MB/s, the same shelf Settings → Transfers edits). A
  transfer can never feed itself: a destination that sits inside the
  source's own subtree (a folder pasted into itself, a bucket into its
  own prefix) is refused by the engine before a byte moves — a move
  beneath itself would delete the fresh copies with the originals.
  And the gates themselves fail closed: a destination the server
  cannot be asked about — a probe that errors rather than answers
  — refuses the rename, fails the file under a skip or rename
  policy, and stops a `--no-clobber` CLI run, rather than reading
  the silence as free space; only the dialog’s gray-out pre-check
  stays advisory.
- **Transfer manager** — View → File transfers (or the status-bar
  counter) shows every job with per-file and byte-level progress, speed
  and cancel — in a floating window, so you can keep browsing while it
  runs. Multi-item jobs expand
A running job can also be **paused** — the button sits beside
  cancel, the in-flight file always settles first (a stream is never
  abandoned mid-write), the parked row wears a *Paused* chip, and
  **Resume** walks on at the very file that was next; cancel still
  reaches a parked job, and the Running tasks window says *Paused*
  on its merged row too. Multi-item jobs expand (the "+N more" link) into a per-item
  list that updates live — every top-level item’s state (waiting,
  transferring, done, failed, skipped) with its size, or its file
  count for a folder — held through to completion, so a finished
  batch still tells you which item was which. The window also opens **itself** the moment a transfer starts
  and closes itself when the batch ends cleanly (Settings → File
  transfers → *Transfer window auto open/close*, on by default). The
  automatic close is careful: a failed or canceled transfer keeps the
  window on screen, simultaneous transfers close it only when the last
  one finishes, and a window you opened by hand never closes on its
  own. A freshly opened window shows **what happened since it opened**;
  finished jobs from before the open sit behind a *Show history* toggle
  (with a count of hidden rows) — so a glance answers "what is running
  right now" without the noise of an all-day backlog. The toggle stays
  available whenever anything finished exists: *Hide history*
  collapses all finished rows on demand — including jobs that finished
  inside the open view — leaving just the live work. **Clear** removes
  the finished rows you can see (all of them once history is shown);
  running jobs always stay. A row that settled with failures offers
  **Retry failed** — one click resubmits exactly the failed items
  (a canceled job's unfinished ones) as a fresh job under skip
  semantics: what landed stays untouched, only what failed goes
  again, and the original row keeps its verdict. **Show destination** on a settled row opens where the bytes landed — the bucket folder, the remote directory or the local folder — in the main window, wherever the transfers window floats.
- **Running tasks** — View → Running tasks (or the status-bar ⚙
  indicator) is the everything-monitor. The ⚙ indicator always shows
  a live count of active tasks (e.g. "⚙ 2 tasks — search 3/10") and
  clicking it opens the Running tasks window. The list covers transfer
  jobs, searches, bulk deletes, version purges, bucket emptying,
  storage-class conversions, folder and file creation, bucket deletes,
  pane compares, doctor runs — every action
  the app is taking, each with progress and a **Cancel** button;
  merged transfer rows expand into the same live per-item list as
  File transfers. Kill a
  task that hangs or runs too long; destructive tasks count before they act, so canceling
  during the counting phase destroys nothing. Bulk operations run as
  tracked tasks with no fixed time limit — they finish, or you stop
  them. The window keeps the same session history as File transfers —
  pre-open finished rows hide behind *Show history*, *Hide history*
  collapses everything finished on demand, and **Clear** retires what
  is visible.

![Transfer manager](screenshots/transfers.png)

Closing the window or quitting while transfers or other tasks still
run — or with unsaved profile work — asks first; nothing is dropped
silently.

---

## 5. Versions & the safety ladder

The feature set most S3 tools treat as an afterthought.

- **Versioning** — enable it per bucket (Admin panel or
  `s3b bucket versioning s3://b on`). Versioned buckets show 🔄 in the
  tree; an object's context menu → **Versions** opens its timeline:
  restore a previous version as latest, view text diffs between
  versions, or destroy specific versions.

![Object version timeline](screenshots/versions.png)

- **Undo delete** — deleting on a versioned bucket leaves a *delete
  marker*; **Versions → undo delete** brings the object back in one
  click (bulk-select works in the marker window). Rows with markers in
  their history carry a ⛔ badge; a folder whose every file is
  delete-marked shows *all deleted*. The **Show delete marker icons**
  toggle (Settings → View, default off) hides delete-marker versions
  from every version view at once — the grid badges, the Versions and
  Content Versions windows and the Delete Marker window itself, which
  then lists nothing and offers the toggle inline (the context menu
  keeps opening it, so undo-delete stays reachable). Bucket admin
  version stats and pre-delete counts always show the true numbers.
- **One Delete Window for every destructive op** — every delete counts
  first and acts second, and every destructive flow — selection deletes,
  bucket delete, destroying a single version, purging noncurrent
  versions or markers, force-emptying a bucket — confirms in the same
  window: target, counted stats, an amber consequence line and the
  typed partition when the ladder asks for one. Selection deletes on
  versioned buckets choose between three types:
  1. **Add a delete marker** (default) — everything stays restorable
  2. **Delete all except current version** — keep the latest, clear
     the history
  3. **Delete permanently** — purge every version and marker
  The destructive types state their consequence in an amber line and ask
  for a typed `delete` when *Require typing "delete"* is on; Shift+Del
  jumps straight to the permanent path. Settings → Deleting →
  *Always use the delete window* (default on) routes everything through
  the window; with it off, plain deletes fall back to the classic
  compact confirm — the typed ladder applies either way.

![The Delete Window](screenshots/delete-window.png)

- **Object Lock** — enable at bucket creation only (permanent);
  per-version retention (GOVERNANCE / COMPLIANCE) and legal hold, with
  the same confirm gates as the CLI.
- **Bulk tools** — folder-level *Content Versions* overview, per-child
  version counts, bulk purge of noncurrent versions
  (`s3b versions purge`), and force-emptying a versioned bucket
  (markers included) via `rb --force`.

The ladder, formally:

| Level | Operations | Gate |
|---|---|---|
| L0 | delete selection, overwrite upload, purge ≤50 | count + confirm |
| L1 | ≥50 items, prefix delete, bulk class conversion | `--force` (CLI) / typed confirm (GUI¹) |
| L2 | empty/remove bucket, purge >50 | type the **bucket name** / `purge` |
| L3 | destroy versions & markers | explicit destructive choice + typed `delete`¹ |

¹ Every typed-`delete` gate follows Settings → Deleting → **Require
typing "delete"** (default off — the counted delete window / classic
confirm is the base guard; the setting adds the typed word everywhere,
window and classic alike). Typing the **bucket name** — and the `purge`
escalation word for >50-item purges — is an identity check, not a
delete guard, and always applies.

---

## 6. Bucket administration

A bucket is born with its data source in the same gesture: **New
bucket…** on the sidebar's background menu (right-click the data
sources area) or on an S3 source's context menu picks the
connection, creates the bucket, and seats its data source in the
tree — the newborn source opens on its empty contents immediately.
**Delete bucket** on a source removes the bucket *and* its data
source together, and the view re-homes to a surviving source: a
source whose bucket is gone never lingers.

![New bucket — the newborn source's empty landing](screenshots/new-bucket.png)

Right-click a bucket → **Admin panel**: one dialog whose tabs sit in a
category rail — General, Security & access, Data & content — real
buttons under a vertical tablist the arrow keys walk, with the bucket
name and its region headed above them and every pane opening under its
own title and one-line description. The Overview tab is a dashboard
of doors: five stat cards — versioning, public-access block, default
encryption, object lock (each tinted by its tone) and a Contents card
that fills from the bucket's version statistics — where every card is
a button that opens the page it describes, and a chips row beneath
them (Policy with its statement count, CORS, Lifecycle, Website,
Tags) lights the configured ones, each chip a door too. The bucket
identity keeps its Copy s3:// URI row; the versioning toggle lives on
the Versions page now, beside the versions it produces and the cleanup
tools; the Policy tab adds a Format JSON button and refuses to
save a policy that does not parse. The rest of the dialog rides
unchanged —
versioning, policy, ACL, CORS, lifecycle rules, default encryption,
public-access block, static website and tags — plus a versions overview
and the Object lock tab. Everything the CLI's `s3b bucket …` tree
offers, same confirm gates. Every change lands in the activity log —
one line per verb, scoped *admin*, sourced to the bucket: info for
what changed, warn for what was removed, error when the wire refuses
— and pausing or resuming a transfer says so in the same log under
the job's own source.

![Admin panel](screenshots/admin-panel.png)

- **Doctor** — Help → Doctor opens a picker of your S3 sources — pick one
  and the guided diagnosis runs: DNS → TCP → TLS → clock → auth →
  permissions → credential identity → storage hygiene → a write round-trip (the clock check
  compares your system time against the
  server's Date header and names the RequestTimeTooSkewed rejection
  before it ever fires), with plain-language remediation and one-click
  re-runs of individual checks — in a floating window that doesn't
  block the app while it runs. The write round-trip is opt-in, because
  it is the one check that writes: unticked by default, consented by
  its own checkbox or by `s3b doctor --write` on the terminal, and a
  run without consent reports the check as SKIP with its reason
  instead of touching the bucket. The storage-hygiene check is the
  incomplete-upload leg: a large transfer that dies mid-flight (a killed
  process, a canceled job, a dropped link) leaves its in-progress
  multipart upload on the provider — parts already streamed, invisible
  to any object listing, held until aborted or expired — so the check
  counts them, warns with the oldest's age and prescribes the cure,
  and the cure is one command: `s3b bucket uploads s3://bucket` lists
  them oldest-first (`--older-than 90m` narrows, `--id` picks one,
  `--json` for the machines) and `--abort --force` releases the parts —
  a bare `--abort` refuses to act, and aborting never touches
  completed objects. The prevention face is the lifecycle rule's
  `abortMpuDays`, which expires them automatically. The round-trip’s
  cleanup is verified,
  not assumed: after the delete the doctor lists the bucket for the probe
  across a settling window — a slow store can land a write after its
  delete — re-issuing the delete while the key still lists, and when a
  leftover cannot be ruled out it warns naming the key instead of
  passing. The checks sit grouped by category under
  a verdict banner (failing count, warning count, all-clear), the
  report header carries the region, the masked access key and the total
  run time, and a Copy report button puts the full JSON on the
  clipboard.
  Right-clicking a bucket or data source → **Doctor…** skips the picker
  and diagnoses that target directly (same checks). One Doctor window
  serves every ask: picking another source focuses the same window and
  re-seats it onto the new bucket — the checks boot afresh for it, and
  a second Doctor window never opens.
- **License** — Help → License shows the app's license identity (PolyForm
  Internal Use 1.0.0) and a third-party attribution summary pointing at
  the NOTICE file and release SBOM; the About box carries the same
  one-line identity from a single shared source.
- **Presign & storage class** — the context menu creates time-limited
  pre-signed URLs (computed locally): pick how long the link stays
  valid — 5 minutes to 7 days — and the URL mints for exactly that
  window on the spot (a different window is one reopen away).
  **Share** registers the link in the share registry and the button
  turns into **Stop share**; **View → Active shares** opens the
  shares window listing every live share — the object, shared when,
  valid until, Copy URL, Stop — and a presign dialog reopened on an
  already-shared object says so honestly. Stopping removes the share
  from the registry; the signed URL itself stays valid until it
  expires, because S3 pre-signs cannot be revoked server-side. The
  exit guard carries the same registry: quitting with a share still
  live asks first, the reason naming the active share(s) exactly the
  way it names unsaved data sources.
  The same menu converts objects between storage classes via
  server-side self-copy.
- **Properties** — the Windows file-properties shape: a top card
  naming what you are looking at (icon, name, subtitle) with
  category tabs beneath. Objects carry General (name, type, size in
  both grammars, modified, path), Details (ETag, storage class,
  content type, the full metadata set) and Security (SSE, retention,
  legal hold); buckets carry General, Versioning (the guard pills),
  Security and Configuration; a multi-selection answers with one
  summary card (items, total size); folders and sources keep their
  own faces. Every value is selectable text — from the context menu
  or **Alt+Enter** on the selection.

![Connection doctor](screenshots/doctor.png)

---

## 7. Security features

The short version of [security.md](security.md):

- **Secrets in the OS keyring** — never in files when a keyring exists;
  `0600` file fallback on headless hosts; masked in all output.
- **Encrypted profiles** — saved `.s3bprofile` workspaces are
  scrypt + AES-256-GCM containers.
- **Secure Storage** (Settings → Security) — opt-in mode that encrypts
  the whole source store as one AES-256-GCM envelope keyed from the OS
  keyring, moves temp workspaces into the protected config folder
  (wiped at every launch), turns file logging off, and auto-clears
  pre-signed URLs from the clipboard after 60 s. Built for terminal
  servers, jump boxes and USB-stick installs.

![Secure Storage in Settings](screenshots/settings.png)

- **Portable mode** — drop an empty `s3b-portable` marker file next to
  the binary and all settings stay beside it — perfect for USB sticks
  ([README-portable](../README-portable.md)).
- **No telemetry, ever** — no metrics, no crash reports, no update
  pings; the binary talks only to the endpoints you configure.

---

## 8. Keyboard map

The full map ships in the app (Help → Keyboard shortcuts). The ones
you'll use daily:

| Keys | Action |
|---|---|
| Ctrl+F | focus quick filter |
| Ctrl+Shift+F | search window |
| Ctrl+U / Ctrl+D | upload files / download selection |
| Ctrl+C / Ctrl+X / Ctrl+V | copy / cut / paste (in-app paste runs the real transfer; copy also mirrors small selections onto Explorer's clipboard) |
| Ctrl+A / Ctrl+I | select all / invert selection |
| PgUp / PgDn | jump a page in the listing (rows or tiles) |
| type letters | jump to the first name that starts with them (rows or tiles) |
| Del / Shift+Del | delete window / permanent path |
| F4 / Shift+F4 | edit the selected file / new file |
| Alt+Enter | properties of the selection (object, bucket or multi-selection aggregate) |
| ← / → (viewer) | walk the folder’s previewable files while the preview is open |
| F8 | inspector panel |
| F9 | dual pane |
| Ctrl+L | event log |
| Ctrl+S | save workspace profile |
| Ctrl+N | open a new window of the app (File → New window; the desktop app) |
| Ctrl+= / Ctrl+- / Ctrl+0 | text size: zoom in / out / reset (Ctrl+wheel steps the same ladder) |
| ← / → in a header | walk the column sort seats (Enter sorts the seated column) |
| F1 | help (in-app guide + key map) |
| Menu / Shift+F10 | open the context menu of the seated row or tile |
| Tree: arrows / Enter / Space / Menu | walk the tree, expand and fold, navigate, open the row’s verb menu |
| Menubar: Tab, arrows, Enter | open the menus, walk them, stride the bar with the arrows while one is open |

Keyboard walking is spoken as well as seen: every listing surface —
the rows, both gallery faces, the search results, the tree — exposes
its focused or selected item to screen readers through ARIA. The
grids name the walked row or tile via `aria-activedescendant` (no
per-row focus jumps), and the tree’s rows are `treeitem`s carrying
their level and expansion state, so assistive technology announces
the seat the keyboard moves to.

Context menus are keyboard surfaces too: the Menu key (Shift+F10
on keyboards without one) opens the verb menu of the walked row or
tile on every face, an open menu seats focus on its first enabled
item, the arrows walk it (Enter activates, Escape closes and
returns focus to where you were), and ArrowRight / ArrowLeft open
and fold the cascade flyouts.

The sidebar tree is a keyboard surface of its own: click into it
(or Tab to it) and the arrows walk the visible rows — Right
expands a folder (an unloaded one loads it, the road a
double-click owns) and walks into an open one, Left folds an open
folder or climbs to the parent of a collapsed one, Enter
navigates, Space toggles, and typing jumps by name prefix with
the buffer chip pinned to the tree.

The menu bar answers the keyboard like a desktop menubar: Tab
reaches it (the titles are one roving stop — the arrows stride
the closed bar), Enter, Space or ArrowDown opens a menu on its
first enabled item, the arrows walk the open menu with the
disabled skipped, ArrowRight opens a cascade — or, from a plain
item, moves to the next menu on the bar — ArrowLeft folds a
cascade or moves to the previous menu, Escape closes back onto
the title, and Enter runs the seated verb (checked items speak
their state and re-read it at every open).

Accessibility beyond the keyboard: the app honors the OS "reduce
motion" setting (transitions settle instantly, skeleton loaders rest,
nothing that carries meaning depends on animation), and under Windows
High Contrast (forced colors) every state keeps speaking — selections,
the keyboard walk seat, open menus and the active guide tab paint in
the system palette instead of the theme's, while disabled menu items
dim to the system's gray. Text size answers too: Ctrl+= / Ctrl+- /
Ctrl+0 zoom the whole interface (Ctrl+wheel steps the same ladder),
and the choice persists across boots and in floating windows. The
Tab order keeps its economy everywhere: rows and gallery tiles own no
stray stops (selection answers to Space on the walk), and nothing
claims to be a button without a keyboard path — the count badges and
the close × are pointer shortcuts whose verbs live in the row menu
and the Escape key.

---

## 9. CLI quick reference

Same binary, same engine, same sources — `s3b` with arguments is the
CLI. The guided tour is the [CLI quickstart](cli-quickstart.md); the
complete tree is in [cli.md](cli.md). The shape of it:

```bash
s3b profile add lab --endpoint http://localhost:9000 \
    --access-key minioadmin --secret-key minioadmin --default
s3b source add vault sftp://deploy@backups.example.com
s3b source split old-account                # legacy account → one source per bucket
s3b source add s3://prod-b --read-only      # mounted read-only (GUI writes refuse)

s3b ls            s3b ls vault://media      # any source, same flags
s3b cp ./site s3://b/site/ -r               # upload (or download, or copy)
s3b cp s3://src-b/ sftp://host/dst/ -r      # cross-source migration
s3b sync ./site s3://b/site/ --delete
s3b sync vault://media ./mirror             # any two sides, same rule
s3b edit s3://b/cfg/app.yml                # guarded edit in $EDITOR, ETag/If-Match
s3b edit vault://media/notes.md            # same round trip for any source file
s3b cat s3://b/logs/app.log                # stream one file to stdout, no download
s3b find s3://b --name 'backup*' --older 90d
s3b find s3://b --ext pdf,csv --path docs --larger 1MB
s3b find vault://media --name '*.md'        # any saved source, same filters
s3b doctor s3://my-bucket
s3b doctor s3://my-bucket --write       # include the opt-in write round-trip

s3b bucket uploads s3://b                 # orphaned parts of dead transfers
s3b bucket uploads s3://b --abort --force # release them (gated behind --force)

s3b versions ls s3://b/docs/report.pdf      # timeline, newest first
s3b versions undo s3://b/docs/report.pdf --version-id MARKER
s3b versions purge s3://b --mode noncurrent --dry-run
s3b rb s3://old-bucket --dry-run            # the removal plan, nothing deleted
s3b rb s3://old-bucket --force              # empties versioned buckets too
```

Every command takes `--json`, `--profile` and `--verbose`; shell
completions: `s3b completion bash|zsh|fish|powershell` — and they are
typed: source and profile names, the s3:// and NAME:// operand grammars
(the shell’s own file completion stays alive beside them on the transfer
verbs), storage classes, retention modes and the source-type list.

And the binary carries a third face: the interactive terminal —
see [section 10](#10-the-interactive-terminal-s3b-tui).

## 10. The interactive terminal (`s3b tui`)

The terminal face is a full-screen interactive browser that runs
in the terminal itself over the same service the GUI binds — one
implementation of every law behind two faces — with no WebView2
or any other desktop dependency, and nothing added to the binary's
dependency list. It works over SSH, in every modern terminal, on
every OS the binary builds for; mouse and keyboard both drive it.
The face's own guide — how it is built, how it talks to the
service, how it is tested — is [docs/tui.md](tui.md).

```bash
s3b tui        # start it from any build
```

The CLI-only (headless) build starts the same face on bare launch:
`s3b` with no arguments opens the browser, not a usage screen.

A source rail sits beside the listing — double-click (or Enter on
the rail) dials a source; Tab walks between rail and listing; the
crumb line names the seat. The listing is folders-first with
humanized sizes; `/` starts a live filter; `:` opens the command
bar (`cd s3://bucket/prefix`, `cd NAME://dir`, relative paths,
`mkdir NAME`, `rm`, `sources [NAME]`, `source-new`, `source-edit`,
`source-remove`, `source-test`, `source-reconnect`, `bucket-new`,
`copy-url`, `profile-new`, `profile-open`, `profile-save`,
`profile-save-as`, `profile-close`, `settings`, `about`, `license`,
`clear`, `xfers`, `clear-xfers`, `tasks`, `clear-tasks`, `log`,
`clear-log`, `repaint`, `refresh`, `import-legacy`, `help`, `q`).

| Key | Does |
| --- | --- |
| Enter | open folder · file properties |
| Backspace · Alt+Up · Alt+Left / Alt+Right | parent folder (a bucket-scoped source answers "at the source root") · Back / Forward over the places you landed (200 kept; the ends say so) |
| `/` · Ctrl+F · `:` | live filter (Enter applies, Esc clears) · live filter · command bar (`:help` lists the commands) |
| F2 · F7 · Del · Shift+Del | rename · new folder · delete — the GUI's Delete Window: the service counts first (*Cancel* the default, nothing armed until the count lands), a versioned bucket offers the three delete types (the safe marker first), more than 50 objects or the *Require typing "delete"* switch demands the typed word · the same window opened on *Delete permanently (all versions)* |
| `u` · `d` | upload · download (F3 the live transfers panel: p pause, x cancel, r retry, C clear; F6 the tasks panel) |
| `c` · `v` · Ctrl+C | copy · paste (S3) · copy — Ctrl+C never quits |
| Space · Ctrl+Click · Ctrl+A · `i` | mark items · select all of the filtered view (the count is said) · invert the marks (the GUI's Ctrl+I) |
| F8 · Alt+Enter · F1 · `:help` | properties · properties · the Help sheet's *Keys* page (every key by section, folding under the arrows) · its *Commands* page |
| F12 · Ctrl+S | Settings (seven pages — Alt or Ctrl + Left/Right turns them; the first row is the language, the Deleting page the typed-delete switch) · save the profile file |
| rail: `a` · `e` · `t` · `n` · `r` · Del | with the rail focused: add · edit · test · reconnect · new bucket · remove a source (F10 / `m` its menu) |
| F5 · `r` · Tab | refresh · refresh · rail ↔ listing |
| Esc | cancel a listing in flight · close · clear the filter · unmark |
| Ctrl+L · `:repaint` | event log drawer · full repaint (a torn frame, a stray line from a background job) |
| Ctrl+Z | suspend to the shell (unix; `fg` returns and repaints) |
| `q` · Ctrl+Q · `:q` | quit — the exit guard asks first when work is in flight (*Cancel* is the default) |

Marked items are what the write verbs act on; with nothing marked,
the selected row acts. A refresh keeps the marked batch, a view change
drops it. `d` asks for a destination folder that must already exist —
each file lands in it under its own name.

A fresh installation first asks the license question the GUI asks —
the terms under *License acceptance*, *I accept* the focused default
(Esc is no answer), *I decline* leaving Exit as the one verb — and
records the answer in the config folder, once; every launch after that
boots straight into the browser. The face carries the desktop's source
workflow: `a` on the rail opens the source editor (every engine the GUI
has, Test and the bucket / folder pickers over the typed connection,
Save seats the source — one bucket per S3 source); the profile file
(`:profile-new` / `:profile-open` / `:profile-save-as`, an encrypted
`.s3bprofile`; Ctrl+S saves; the header shows `profile: NAME ●` or
`● N unsaved sources`); `:copy-url` for the selected rows' addresses;
`F12` / `:settings` (the language, glyphs, the conflict policy, the timeouts, the
transfer engine, the log file, secure storage — nothing applies until
Save, and a dirty draft asks before it is dropped); `:about` /
`:license`; and `:clear`, the workspace back to a fresh boot's state
while running transfers keep running. Every dialog follows the GUI's
grammar: Cancel is the focused default on every guard, Enter takes the
focused button, Esc cancels, and a dialog with fields is one Tab ring
(the keys start on the first field; Tab off the last lands on the first
button).

Quitting is guarded the way the desktop's is: `q`, Ctrl+Q and `:q` all
ask first when a transfer, a task, an editor session or an unsaved
source is live — the dialog names what is running, *Cancel* is the
default (Enter and Esc both keep the session), and *Exit anyway* ends
the session with the teardown canceling and closing whatever is still
running. Ctrl+C is Copy, never quit. Colliding files at a destination
open the same per-file conflict dialog the GUI opens (overwrite / skip
/ rename per file, or one action for the checked rows; Cancel starts
nothing), and a read-only source refuses every write verb before a
prompt opens.

The mouse drives everything the keyboard does: click to select,
double-click to open, Ctrl+Click to mark, wheel to scroll, and a
column-header click sorts — click again to reverse. Press F1
inside for the full key map (`:help` opens the same sheet's *Commands* page; both tables are generated from the face's one key map in [docs/tui.md](tui.md#3-keys-and-commands)).

Automation and pipes: `S3B_TUI_SIZE=WxH` fixes the geometry and
`S3B_TUI_FRAMES=<path>` writes every rendered frame as JSON lines,
so scripts can drive the face without a terminal — the same hooks
the verification battery walks it black-box with — and
`S3B_TUI_LANG=en` seats one language for one boot (below), so a
script's frame oracles never ride the machine's locale.

### Terminals and environments

The terminal face is built for machines that have nothing but a
shell. The headless build (`-tags s3b_headless` — the server and
container edition) is one static binary, pure Go (no cgo, no libc),
no GUI runtime, no external program required to operate.
`scripts/static-check.sh` holds that contract on every CI run — six
static cross-builds with cgo off, statically linked ELF on Linux,
and a full boot/quit session inside `alpine` and
`gcr.io/distroless/static` — and `internal/tui/nodeps_test.go` holds
it at the source level for every one of the six targets, from whatever
host runs the suite (no process may be spawned outside three optional
GUI conveniences and the three optional integrations the engine already
owns — the D-Bus autolaunch, a profile's `credential_process`, and
macOS's own `/usr/bin/security` keychain tool).

**Signals.** A dropped SSH session (SIGHUP), a supervisor's SIGTERM
or `kill -INT` ends the session the way a quit does: the face is
torn down, the terminal restored, and the process exits with the
shell convention `128 + signo` (129, 143, 130) and no error line.
Ctrl+Z suspends to the shell on unix — the terminal is handed back
while the job is stopped and re-seated after `fg` with a full
repaint. Ctrl+L forces a full repaint at any time.

**Glyphs and locale.** The face draws with UTF-8 box and marker
glyphs; when the locale says the terminal cannot show them (the
first set of `LC_ALL`, `LC_CTYPE`, `LANG` names no UTF-8 — `C`,
`POSIX`, an ISO-8859 locale) it falls back to a pure-ASCII glyph
set (`+`, `-`, `|`, `*`, `x`, `...`) so nothing renders as garbage.
`S3B_TUI_ASCII=1` and `S3B_TUI_UTF8=1` force either set regardless
of locale, and Settings → Appearance → Glyphs stores the choice
(`tuiprefs.json`) and applies it at once — the rail and the listing
redraw in the chosen set. Colors negotiate `COLORTERM`/`TERM` (truecolor, 256, 16,
mono) and `NO_COLOR` is honored.

**Language.** The face speaks the GUI's fifteen languages. *Auto*
follows the locale — `LC_ALL`, then `LC_MESSAGES`, then `LANG` (a
`C` / `POSIX` value is no preference; on Windows the UI language
answers when nothing is set; `fi_FI.UTF-8` and `pt-BR` reduce to
their language) — and Settings → Appearance → Language stores a
choice (`tuiprefs.json`) that seats the whole face at once on Save,
the toast that confirms it included. `S3B_TUI_LANG=fi` overrides
every boot (a code or a locale; a language the face does not ship is
ignored) — the boot only: a choice saved under a standing override
still seats the session, and the next boot resolves the override
first again. Under an override the Language row shows the stored
choice, not the session's. The strings the two faces share are
generated from the GUI's own dictionary (so a shared string is the
GUI's translation, never a copy that drifted) and every string the
terminal adds is translated into all fifteen; the text the service
itself writes — an engine's error, the exit guard's reason — is
English in both faces.

**Mouse.** `S3B_TUI_MOUSE=0` turns SGR mouse tracking off for
terminals where it steals text selection (everything stays
keyboard-driven; the face boots, draws and quits normally).

**Slow links and small terminals.** Frame output is diffed (only
changed cells leave) and capped at one flush per 16 ms during a
burst, so a paste or a fast listing never floods a slow link. Below
40 columns × 8 rows the face draws one message — `terminal too
small` / `need at least 40x8` — instead of a torn layout, and lays
out again as soon as the window grows. A malformed or sub-20×5
`S3B_TUI_SIZE` is ignored, never a crash.

**The keyring.** The OS keyring is optional: without one, secrets
stay in the 0600 config file (and an encrypted store says so
honestly). The boot probe waits for the keyring under a bound
(20 s by default — enough to answer a real unlock prompt on a
desktop; `S3B_KEYRING_PROBE_MS=<ms>` tightens it for headless
fleets) and `S3B_NO_KEYRING=1` skips the keyring outright. A
keyring that never answers costs the bound and never the session:
the face boots without it.
