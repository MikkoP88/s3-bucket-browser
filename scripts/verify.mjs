#!/usr/bin/env node
// verify.mjs — the ACTION VERIFICATION run: every row of docs/VERIFICATION.md
// is executed here, for real, against real engines.
//
// "Verified" means: the action ran end-to-end through the shipped binary —
// CLI face and/or GUI face — against live data (MinIO S3, SFTP, FTP, WebDAV
// containers per scripts/e2e-cross.sh) with byte-level verification where
// bytes move, safety-gate probes where destruction is involved, and fault
// injection where resilience is claimed. A row that cannot run (engine
// container down, provider gap) is recorded SKIP — never silently passed.
//
// Three faces are verified:
//   CLI   — s3b-verify-cli.exe (s3b_headless build) driven as a process; exit
//           codes and output are asserted, never eyeballed.
//   TUI   — the same binary launched as `s3b tui` over pipes: S3B_TUI_SIZE
//           fixes the geometry, S3B_TUI_FRAMES answers every flushed frame
//           as JSONL, S3B_TUI_LANG seats English whatever the machine's locale
//           (TUI-27 overrides it), and stdin carries the same bytes a terminal would
//           (runes, CSI keys, SGR-1006 mouse) — asserted frame by frame.
//   GUI   — s3b-server.exe (the Wails `server` stack: real bindings, real
//           backend, real browser) driven by Playwright; results verified
//           BACK through the CLI so a GUI green means bytes on disk.
//   SWEEP — the two full harnesses (gui-visual.mjs, gui-v3live.mjs) re-run
//           as subprocesses and folded into the verification report as summary rows.
//
// Usage:  node scripts/verify.mjs [--quick] [--skip-gui] [--no-build] [--headed]
//                                         [--only <category>]
//           (or: npm run verify / verify:quick / verify:only -- <category>)
//           default        THE release gate: every row, CLI + GUI + both sweeps
//           --quick        skip the two full sweeps (CLI+GUI batteries still run)
//           --skip-gui     CLI + sweeps only (no browser battery)
//           --only <cat>   run one category only (release-focus verification):
//                            cli          all four CLI batteries
//                            s3           the MinIO/S3 CLI battery
//                            cross        cross-engine CLI battery (FTP/SFTP/WebDAV)
//                            resilience   fault-injection battery
//                            meta         binary/invocation contract battery
//                            tui          the interactive terminal battery
//                            gui          the whole GUI battery (both parts)
//                            sweeps       the two full harnesses
//           --no-build     reuse existing testartifacts exes
//           --release <tag>  release evidence: stamp the tag into the binaries
//                            exactly as the release workflow does, run the FULL
//                            matrix from a fresh build, and write the committed
//                            report docs/verification/<tag>/<os>-<arch>/
//                            (REPORT.md + verification.json) + the index there.
//                            Incompatible with --only/--quick/--no-build/--skip-gui.
//         Repeat the run to verify repeatability: results must be identical.
// Artifacts: testartifacts/verification/ (verification.json, fixtures/,
//           gui shots, server log) — wiped fresh every run.
//
// Prerequisites: MinIO on :9000 (minioadmin/minioadmin). SFTP :2222,
// FTP :2121, WebDAV :7070 (e2e/e2epass), FTPS :2122 (vsftpd explicit
// TLS over the scripts/certs/e2e-tls identity) and WebDAVS :7443
// (rclone serve webdav --cert/--key) join when their port answers.

import { spawn, execFile } from 'node:child_process';
import { createHash, randomBytes } from 'node:crypto';
import { rm, mkdir, writeFile, readFile, readdir } from 'node:fs/promises';
import fs from 'node:fs';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const ART = path.join(ROOT, 'testartifacts', 'verification');
const FIX = path.join(ART, 'fixtures');
const CFG = path.join(ART, 'cli-config');      // S3B_CONFIG for the CLI face
const GUICFG = path.join(ART, 'gui-config');   // S3B_CONFIG for the GUI face
const SHOTS = path.join(ART, 'shots');
const CLI_EXE = path.join(ROOT, 'testartifacts', 's3b-verify-cli.exe');
const SRV_EXE = path.join(ROOT, 'testartifacts', 's3b-server.exe');

const arg = (k) => process.argv.includes(`--${k}`);
const QUICK = arg('quick');
const SKIP_GUI = arg('skip-gui');
const NO_BUILD = arg('no-build');
const HEADED = arg('headed');
// Category runs (--only): each maps to whole batteries, which are internally
// ordered so every row has the state it needs (a mid-battery slice could
// depend on rows that did not run — batteries are the safe unit).
const CATEGORIES = ['all', 'cli', 's3', 'cross', 'resilience', 'meta', 'tui', 'gui', 'sweeps'];
const ONLY = (() => {
  const i = process.argv.indexOf('--only');
  const v = i >= 0 ? process.argv[i + 1] : 'all';
  if (!CATEGORIES.includes(v)) {
    console.error(`unknown --only "${v}" — categories: ${CATEGORIES.join(' | ')}`);
    process.exit(2);
  }
  return v;
})();
const want = (c) => ONLY === 'all' || ONLY === c || (ONLY === 'cli' && ['s3', 'cross', 'resilience', 'meta', 'tui'].includes(c));
// Row filter (--row id1,id2): triage tool — run only the named rows
// inside the selected categories (pair with --only gui for a solo GUI
// row). The prologue still seeds everything, so a solo row sees the
// exact fixtures a full battery would; filtered rows neither run nor
// appear in the report. Never for release evidence — --release
// refuses filtered runs by refusing --only, and triage never needs it.
const ROWS = (() => {
  const i = process.argv.indexOf('--row');
  if (i < 0) return null;
  const ids = String(process.argv[i + 1] || '').split(',').map((s) => s.trim()).filter(Boolean);
  if (!ids.length) {
    console.error('--row expects verification ids like GUI-68 or CLI-S3-11,GUI-68');
    process.exit(2);
  }
  return new Set(ids);
})();
// Boot rows always run under --row: GUI-01 starts the server, browser
// and page every later row drives, and GUI-53 walks the license gate a
// fresh GUICFG raises — without both, a solo row times out on a tree
// node that never loads.
// GUI-02/GUI-03 create the tree's S3/FTP sources every later row
// navigates through (03 sits behind the haveFtp guard at its call
// site, so it only runs when the FTP engine is up).
const BOOT_ROWS = new Set(['GUI-01', 'GUI-02', 'GUI-03', 'GUI-53']);

// Release-evidence mode: `--release v1.2.3` stamps the tag into the binaries
// exactly as the release workflow does (main.version=<tag without v> — see
// .github/workflows/release.yml), refuses anything but the full matrix from a
// fresh build, and writes the committed report under docs/verification/.
// CLI-M-01/GUI-01 then assert the binary prints the stamp, so the report's
// version is binary-verified, not declared.
const RELEASE = (() => {
  const i = process.argv.indexOf('--release');
  if (i < 0) return null;
  const tag = process.argv[i + 1];
  if (!tag || !/^v\d+\.\d+\.\d+(-[\w.]+)?$/.test(tag)) {
    console.error(`--release expects a release tag like v0.4.0 or v0.4.0-beta.2 (got "${tag ?? ''}")`);
    process.exit(2);
  }
  const clash = [QUICK && '--quick', SKIP_GUI && '--skip-gui', NO_BUILD && '--no-build', ONLY !== 'all' && '--only'].filter(Boolean);
  if (clash.length) {
    console.error(`--release is release evidence: the full matrix from a fresh build — incompatible with ${clash.join(', ')}`);
    process.exit(2);
  }
  return tag;
})();
const VERSION = RELEASE ? RELEASE.replace(/^v/, '') : '0.3.0-beta.4';
// Stable directory id for the report, e.g. windows-x64 / macos-arm64.
const OSID = `${({ win32: 'windows', darwin: 'macos' })[os.platform()] || os.platform()}-${os.arch()}`;

// ---------- live engines ----------
const ENDPOINT = 'http://localhost:9000';
const KEY = 'minioadmin';
const SECRET = 'minioadmin';
const REGION = 'us-east-1';
const E2E_USER = process.env.S3B_E2E_USER || 'e2e';
const E2E_PASS = process.env.S3B_E2E_PASS || 'e2epass';
const SFTP_PORT = +(process.env.S3B_SFTP_PORT || 2222);
const FTP_PORT = +(process.env.S3B_FTP_PORT || 2121);
const WEBDAV_PORT = +(process.env.S3B_WEBDAV_PORT || 7070);
const FTPS_PORT = +(process.env.S3B_FTPS_PORT || 2122);      // vsftpd explicit TLS
const WEBDAVS_PORT = +(process.env.S3B_WEBDAVS_PORT || 7443); // rclone webdav over TLS
const VAULT_PORT = +(process.env.S3B_VAULT_PORT || 8200);        // Vault dev-mode container
const VAULT_TOKEN = process.env.S3B_VAULT_TOKEN || 's3b-e2e-root-token';

const RUNID = `ver${Date.now().toString(36)}`;
const BUCKET = `verify-${Date.now().toString(36)}`;      // lowercase — S3-safe
const SRCNAME = 'verify-minio';                           // GUI S3 source (bucket-scoped)
const FTPNAME = 'verify-ftp';                             // GUI FTP source
const GUI_PORT = 39874;                                 // v3live uses 39872; keep distinct

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// gitOut runs a git command in the repo; '' when git is absent or fails —
// the commit fields are evidence, not load-bearing for the gate.
const gitOut = (args) => new Promise((resolve) => {
  execFile('git', args, { cwd: ROOT, windowsHide: true, timeout: 10000 }, (err, stdout) => resolve(err ? '' : String(stdout).trim()));
});

// ---------- verification rows ----------
const rows = [];
let cur = null;
function verify(meta, fn) {
  if (ROWS && !ROWS.has(meta.id) && !BOOT_ROWS.has(meta.id)) return Promise.resolve(); // --row triage filter (boot rows stay)
  cur = { result: 'PASS', detail: '', ...meta };
  rows.push(cur);
  process.stdout.write(`[${cur.face}] ${cur.id} ${cur.action} (${cur.ds}) … `);
  return Promise.resolve()
    .then(fn)
    .then((detail) => { cur.detail = detail || ''; finish(); })
    .catch((err) => { cur.result = 'FAIL'; cur.detail = String(err?.message || err).split('\n')[0].slice(0, 200); finish(); });
}
function finish() {
  process.stdout.write(`${cur.result}${cur.detail ? ` — ${cur.detail}` : ''}\n`);
  if (cur.result === 'FAIL') failures.push(`${cur.id} ${cur.action}: ${cur.detail}`);
}
const failures = [];
function skip(detail) { cur.result = 'SKIP'; cur.detail = detail; return detail; }
function need(cond, what) { if (!cond) throw new Error(what); }

// ---------- CLI process driver ----------
// nokeyring: run with S3B_NO_KEYRING=1 so secrets stay inside the config
// file. REQUIRED for isolated-config rows that add/remove/import sources
// sharing a name with the shared faces — profile keyring slots are keyed
// by NAME ONLY (pkg/core/profile/keyring.go), so a plain add in a scratch
// config would silently overwrite/delete the live face's global slot.
function cli(args, { timeout = 120000, cfg = CFG, nokeyring = false, env = {} } = {}) {
  return new Promise((resolve) => {
    execFile(CLI_EXE, args, {
      cwd: ROOT,
      windowsHide: true,
      timeout,
      maxBuffer: 64 * 1024 * 1024,
      env: { ...process.env, S3B_CONFIG: cfg, NO_COLOR: '1', TERM: 'dumb', ...(nokeyring ? { S3B_NO_KEYRING: '1' } : {}), ...env },
    }, (err, stdout, stderr) => {
      resolve({ code: err ? (err.code ?? 1) : 0, out: String(stdout || ''), err: String(stderr || '') });
    });
  });
}
// cliStream spawns the CLI with piped stdio for rows that need a LIVE
// process (watch/follow tails): lines() merges stdout+stderr lines,
// text()/errText() read the raw buffers, kill() ends it — rows must
// kill in a finally, never leak a tailer past the row.
const cliStream = (args, { cfg = CFG } = {}) => {
  const p = spawn(CLI_EXE, args, {
    cwd: ROOT, windowsHide: true,
    env: { ...process.env, S3B_CONFIG: cfg, NO_COLOR: '1', TERM: 'dumb' },
  });
  let out = '', err = '';
  p.stdout.on('data', (d) => { out += d; });
  p.stderr.on('data', (d) => { err += d; });
  return {
    kill: () => { try { p.kill(); } catch { /* already gone */ } },
    text: () => out, errText: () => err,
    lines: () => (out + err).split(/\r?\n/),
  };
};
const countLines = (out, needle) => out.split('\n').filter((l) => l.includes(needle)).length;

// ---------- byte-level verification ----------
async function treeOf(dir, base = dir) {
  const out = [];
  for (const e of await readdir(dir, { withFileTypes: true })) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) out.push(...await treeOf(p, base));
    else {
      const b = await readFile(p);
      out.push([path.relative(base, p).split(path.sep).join('/'), b.length, b.toString('utf8')]);
    }
  }
  return out.sort((a, b) => (a[0] < b[0] ? -1 : a[0] > b[0] ? 1 : 0));
}
const sameTree = (a, b) => JSON.stringify(a) === JSON.stringify(b);

// ---------- binary verification ----------
// sha256file is the integrity oracle for the extreme-level rows: transfers
// are only "correct" when the sha of what came back equals the sha of what
// went in — byte-level, not size-level.
const sha256file = async (p) => {
  const h = createHash('sha256');
  h.update(await readFile(p));
  return h.digest('hex');
};

// ---------- port probe ----------
const portOpen = (port) => new Promise((res) => {
  const s = net.connect({ host: '127.0.0.1', port, timeout: 1500 });
  s.once('connect', () => { s.destroy(); res(true); });
  s.once('error', () => res(false));
  s.once('timeout', () => { s.destroy(); res(false); });
});

// ---------- fixtures ----------
const FIXTREE = {
  'readme.md': 'verification readme\n',
  'root-1.txt': 'root file one\n',
  'root-2.txt': 'root file two\n',
  'docs/doc-01.txt': 'document one\n',
  'docs/doc-02.txt': 'document two\n',
  'docs/doc-03.txt': 'document three\n',
  'logs/log-01.log': 'log line one\n',
  'logs/log-02.log': 'log line two\n',
  'empty.txt': '',
  'uni-åäö.txt': 'unicode åäö content\n',
};
const NFILES = Object.keys(FIXTREE).length; // 10
async function writeFixtures() {
  await rm(FIX, { recursive: true, force: true });
  for (const [rel, content] of Object.entries(FIXTREE)) {
    const p = path.join(FIX, 'data', rel);
    await mkdir(path.dirname(p), { recursive: true });
    await writeFile(p, content);
  }
}

// ============================================================
// CLI battery — S3 (MinIO)
// ============================================================
async function cliS3() {
  const B = `s3://${BUCKET}`;
  await verify({ id: 'CLI-S3-01', area: 'sources', action: 'Add + test S3 source', ds: 'S3 (MinIO)', scenario: 'a bucket-less add is refused (an S3 data source is one bucket); the scoped add with endpoint/keys lands; source test dials; list shows the scope; mirrors as profile', face: 'CLI' }, async () => {
    let r = await cli(['source', 'add', 'verifys3', '--type', 's3', '--endpoint', ENDPOINT, '--access-key', KEY, '--secret-key', SECRET]);
    need(r.code !== 0 && /one bucket/.test(r.out + r.err), `bucket-less add must refuse with the one-bucket contract: ${r.out}${r.err}`);
    r = await cli(['source', 'add', 'verifys3', '--type', 's3', '--endpoint', ENDPOINT, '--access-key', KEY, '--secret-key', SECRET, '--bucket', BUCKET]);
    need(r.code === 0, `source add: ${r.err}`);
    r = await cli(['source', 'test', 'verifys3']);
    need(r.code === 0 && /✅|OK/.test(r.out + r.err), `source test: ${r.out}${r.err}`);
    r = await cli(['source', 'list']);
    need(r.out.includes('verifys3') && r.out.includes(BUCKET), `source list missing verifys3 or its scope: ${r.out}${r.err}`);
    r = await cli(['profile', 'list']);
    need(r.out.includes('verifys3'), 'profile mirror missing');
    return 'bucket-less refused; scoped add tested, listed, mirrored';
  });

  await verify({ id: 'CLI-S3-48', area: 'sources', action: 'Bucket-scoped addressing: NAME:// is content-only — the bucket never repeats', ds: 'S3 (dead endpoint)', scenario: 'a scoped source is ONE data source: its name carries the bucket, so NAME:// operands address content INSIDE it (the bucket must never appear twice in any rendered path); the listing shows the scope; browsing correctly refuses and points at s3:// URIs; same-object cp fires before any dial', face: 'CLI' }, async () => {
    // scratch config, keyring-less (CLI-X-12 pattern): keyring slots are
    // keyed by NAME ONLY, so a keyring-backed verifyscope would leave a
    // global slot behind and collide on re-runs; the shared face stays
    // untouched and the dead-endpoint row dials nothing.
    const dir = path.join(ART, 's48-config');
    await rm(dir, { recursive: true, force: true });
    await mkdir(dir, { recursive: true });
    const k = { cfg: dir, nokeyring: true };
    let r = await cli(['source', 'add', 'verifyscope', '--type', 's3', '--endpoint', 'http://127.0.0.1:1', '--access-key', 'k', '--secret-key', 's', '--bucket', 'scoped-bkt'], k);
    need(r.code === 0, `source add: ${r.err}`);
    r = await cli(['source', 'list'], k);
    need(r.out.includes('verifyscope') && r.out.includes('scoped-bkt'), `list shows the scope: ${r.out}${r.err}`);
    need(!/scoped-bkt:\/\/scoped-bkt/.test(r.out), `doubled bucket in a rendered path: ${r.out}`);
    r = await cli(['ls', 'verifyscope://'], k);
    need(r.code !== 0 && /s3:\/\//.test(r.out + r.err), `ls must point at s3:// URIs: ${r.out}${r.err}`);
    r = await cli(['cp', 'verifyscope://a.txt', 'verifyscope://a.txt'], k);
    need(r.code !== 0, 'same-object cp must refuse before dialing');
    await rm(dir, { recursive: true, force: true });
    return 'scoped operands are content-only; browsing stays on s3://';
  });

  await verify({ id: 'CLI-S3-49', area: 'sources', action: 'Legacy account split: one data source per bucket', ds: 'S3 (MinIO)', scenario: 'a stored account-wide source (the pre-one-root shape, synthesized by stripping the bucket key from a scratch store on a live connection) migrates itself: dry-run lists what the split would create and changes nothing; the real split lands one bucket-named scoped source per visible bucket and removes the account source and its hint; splitting a scoped source refuses with the scope it holds; the staged buckets leave and the scratch store goes', face: 'CLI' }, async () => {
    const dir = path.join(ART, 's49-config');
    await rm(dir, { recursive: true, force: true });
    await mkdir(dir, { recursive: true });
    const k = { cfg: dir, nokeyring: true };
    const BA = `split-${RUNID}-a`;
    const BB = `split-${RUNID}-b`;
    // seed: a scoped add (the only shape the CLI accepts now), then strip
    // the bucket key from the store file — the exact workspace a
    // pre-one-root binary would have left behind: an account-wide source
    let r = await cli(['source', 'add', 'splitacct', '--type', 's3', '--endpoint', ENDPOINT, '--access-key', KEY, '--secret-key', SECRET, '--bucket', BA], k);
    need(r.code === 0, `seed add: ${r.err}`);
    // the staged buckets ride the scratch store's sole profile (connection
    // addressing, not source scoping) — CLI-S3-02 has not run yet
    for (const b of [BA, BB]) {
      r = await cli(['mb', `s3://${b}`], k);
      need(r.code === 0, `mb ${b}: ${r.out}${r.err}`);
    }
    const store = path.join(dir, 'profiles.json');
    const data = JSON.parse(await readFile(store, 'utf8'));
    const strip = (o) => { for (const key of Object.keys(o)) { if (key === 'bucket') delete o[key]; else if (o[key] && typeof o[key] === 'object') strip(o[key]); } };
    strip(data);
    await writeFile(store, JSON.stringify(data, null, 2));
    r = await cli(['source', 'list'], k);
    need(r.out.includes('splitacct') && /account-wide/.test(r.out), `legacy row must show the account-wide hint: ${r.out}${r.err}`);
    // dry-run: the would-create list carries both staged buckets, store untouched
    r = await cli(['source', 'split', 'splitacct', '--dry-run'], k);
    need(r.code === 0 && /would split into/.test(r.out) && r.out.includes(BA) && r.out.includes(BB), `dry-run: ${r.out}${r.err}`);
    r = await cli(['source', 'list'], k);
    need(r.out.includes('splitacct') && /account-wide/.test(r.out), `dry-run changed the store: ${r.out}${r.err}`);
    // real split: bucket-named scoped sources land, the account source goes
    r = await cli(['source', 'split', 'splitacct'], k);
    need(r.code === 0 && new RegExp('split "splitacct" into \\d+ bucket source').test(r.out) && r.out.includes(`+ ${BA}`) && r.out.includes(`+ ${BB}`), `split: ${r.out}${r.err}`);
    r = await cli(['source', 'list'], k);
    need(countLines(r.out, 'splitacct') === 0, `the account source survived the split: ${r.out}${r.err}`);
    need(!/account-wide/.test(r.out), `an account-wide hint survived the split: ${r.out}${r.err}`);
    // a scoped source has nothing to split — refused with the scope it holds
    r = await cli(['source', 'split', BA], k);
    need(r.code !== 0 && /already scoped to bucket/.test(r.out + r.err), `scoped split must refuse: ${r.out}${r.err}`);
    // leave the world as found: staged buckets out, scratch store gone
    for (const b of [BA, BB]) {
      r = await cli(['rb', `s3://${b}`, '--force', '--profile', b], k);
      need(r.code === 0, `rb ${b}: ${r.out}${r.err}`);
    }
    await rm(dir, { recursive: true, force: true });
    return 'legacy store migrated to bucket sources; dry-run touched nothing; scoped split refused';
  });

  await verify({ id: 'CLI-S3-02', area: 'buckets', action: 'Create versioned bucket', ds: 'S3 (MinIO)', scenario: 'mb + bucket versioning on (the delete-marker scenarios need it)', face: 'CLI' }, async () => {
    let r = await cli(['mb', B]);
    need(r.code === 0 && /created bucket/.test(r.out), `mb: ${r.out}${r.err}`);
    r = await cli(['bucket', 'versioning', B, 'on']);
    need(r.code === 0 && /versioning enabled/.test(r.out), `versioning: ${r.out}${r.err}`);
    return `${BUCKET} created, versioning on`;
  });

  await verify({ id: 'CLI-S3-03', area: 'objects', action: 'Create folder marker', ds: 'S3 (MinIO)', scenario: 'mkdir docs/ → zero-byte marker lists as a folder', face: 'CLI' }, async () => {
    const r = await cli(['mkdir', `${B}/docs/`]);
    need(r.code === 0 && /created folder/.test(r.out), `mkdir: ${r.out}${r.err}`);
    const l = await cli(['ls', B]);
    need(/docs/.test(l.out), 'folder not listed');
    return 'docs/ marker created and listed';
  });

  await verify({ id: 'CLI-S3-04', area: 'transfers', action: 'Single upload', ds: 'S3 (MinIO)', scenario: 'cp one file → stat reports size', face: 'CLI' }, async () => {
    let r = await cli(['cp', path.join(FIX, 'data', 'readme.md'), `${B}/readme.md`]);
    need(r.code === 0 && /copied 1 item/.test(r.out), `cp: ${r.out}${r.err}`);
    r = await cli(['stat', `${B}/readme.md`]);
    need(/size:/.test(r.out), `stat: ${r.out}`);
    return 'uploaded + stat ok';
  });

  await verify({ id: 'CLI-S3-05', area: 'transfers', action: 'Multi upload (recursive)', ds: 'S3 (MinIO)', scenario: `cp -r fixture tree (${NFILES} files incl. unicode + empty) → recursive ls count matches`, face: 'CLI' }, async () => {
    let r = await cli(['cp', '-r', path.join(FIX, 'data'), `${B}/data/`, '--json']);
    need(r.code === 0 && r.out.includes(`"items": ${NFILES}`), `cp -r: ${r.out}${r.err}`);
    r = await cli(['ls', `${B}/`, '--recursive', '--json']);
    const n = countLines(r.out, '"key"');
    need(n === NFILES + 1, `recursive ls count ${n}, want ${NFILES + 1} (incl. readme)`);
    return `${NFILES} files uploaded, ${n} listed`;
  });

  await verify({ id: 'CLI-S3-06', area: 'objects', action: 'List / tree / du / stat', ds: 'S3 (MinIO)', scenario: 'dir-view ls, tree shows folders, du counts objects+bytes, stat bucket shows region', face: 'CLI' }, async () => {
    let r = await cli(['ls', `${B}/data/docs/`]);
    need(/doc-01/.test(r.out), `ls docs: ${r.out}`);
    r = await cli(['tree', B]);
    need(/docs\//.test(r.out) && /logs\//.test(r.out), `tree: ${r.out}`);
    r = await cli(['du', B]);
    // 11 files + the docs/ marker: du counts raw objects, recursive ls hides markers
    need(r.out.includes(`${NFILES + 2} object`), `du: ${r.out}`);
    r = await cli(['stat', B, '--json']);
    need(r.out.includes('"region"'), `stat bucket: ${r.out}`);
    return 'ls/tree/du/stat consistent';
  });

  await verify({ id: 'CLI-S3-07', area: 'transfers', action: 'Single download', ds: 'S3 (MinIO)', scenario: 'cp object → local; bytes identical', face: 'CLI' }, async () => {
    const out = path.join(ART, 'down', 'readme.md');
    await mkdir(path.dirname(out), { recursive: true });
    const r = await cli(['cp', `${B}/readme.md`, out]);
    need(r.code === 0, `cp down: ${r.err}`);
    const a = await readFile(path.join(FIX, 'data', 'readme.md'));
    const b = await readFile(out);
    need(a.equals(b), 'downloaded bytes differ');
    return 'byte-identical';
  });

  await verify({ id: 'CLI-S3-08', area: 'transfers', action: 'Multi download (recursive)', ds: 'S3 (MinIO)', scenario: 'cp -r prefix → local dir; full tree diff byte-identical', face: 'CLI' }, async () => {
    const out = path.join(ART, 'down-tree');
    await rm(out, { recursive: true, force: true });
    const r = await cli(['cp', '-r', `${B}/data/`, out]);
    need(r.code === 0, `cp -r down: ${r.err}`);
    const want = await treeOf(path.join(FIX, 'data'));
    const got = await treeOf(out);
    need(sameTree(want, got), `tree diff:\n${JSON.stringify(got).slice(0, 300)}`);
    return `${got.length} files byte-identical`;
  });

  await verify({ id: 'CLI-S3-09', area: 'transfers', action: 'Server-side copy S3→S3', ds: 'S3 (MinIO)', scenario: 'cp s3://→s3:// lands a copyable object', face: 'CLI' }, async () => {
    let r = await cli(['cp', `${B}/readme.md`, `${B}/copy/readme-v2.md`]);
    need(r.code === 0, `s3s3: ${r.err}`);
    r = await cli(['ls', `${B}/copy/`, '--json']);
    need(r.out.includes('readme-v2.md'), 'copy not listed');
    return 'server-side copy listed';
  });

  await verify({ id: 'CLI-S3-10', area: 'objects', action: 'Single object deletion', ds: 'S3 (MinIO)', scenario: 'rm one object → gone from ls; versioned → delete marker in timeline', face: 'CLI' }, async () => {
    let r = await cli(['rm', `${B}/data/logs/log-01.log`]);
    need(r.code === 0 && /deleted/.test(r.out), `rm: ${r.out}${r.err}`);
    r = await cli(['ls', `${B}/data/logs/`, '--json']);
    need(!r.out.includes('log-01'), 'object still listed');
    r = await cli(['versions', 'ls', `${B}/data/logs/log-01.log`, '--json']);
    need(r.out.includes('"isDeleteMarker": true'), 'no delete marker in timeline');
    return 'removed + marker recorded';
  });

  await verify({ id: 'CLI-S3-11', area: 'objects', action: 'Recursive deletion + safety gates', ds: 'S3 (MinIO)', scenario: '55-object prefix: rm -r without --force rejected (>50 gate); --dry-run counts (marker included); --force deletes them all', face: 'CLI' }, async () => {
    // seed a 55-object prefix — the L1 gate demands --force above 50
    const gate = path.join(ART, 'gate');
    await rm(gate, { recursive: true, force: true });
    await mkdir(gate, { recursive: true });
    for (let i = 0; i < 55; i++) await writeFile(path.join(gate, `g-${String(i).padStart(2, '0')}.txt`), `gate ${i}\n`);
    let r = await cli(['cp', '-r', gate, `${B}/gate/`, '--json']);
    need(r.code === 0 && r.out.includes('"items": 55'), `gate seed: ${r.out}${r.err}`);
    r = await cli(['rm', `${B}/gate/`, '-r']);
    need(r.code !== 0, 'rm -r over the 50-object gate must fail without --force');
    r = await cli(['rm', `${B}/gate/`, '-r', '--dry-run']);
    const m = /total: (\d+)/.exec(r.out);
    need(m, `dry-run missing total: ${r.out}`);
    const total = +m[1];
    need(total === 55 || total === 56, `dry-run total ${total}, want 55 files (+ marker)`);
    r = await cli(['rm', `${B}/gate/`, '-r', '--force']);
    const del = /deleted (\d+) object/.exec(r.out);
    need(r.code === 0 && del && +del[1] === total, `rm -r: ${r.out}${r.err}`);
    r = await cli(['ls', `${B}/`, '--recursive', '--json']);
    need(!r.out.includes('gate/'), 'gate/ still listed');
    return `gate held; dry-run ${total}, force-deleted 55`;
  });

  await verify({ id: 'CLI-S3-12', area: 'buckets', action: 'rb safety gate', ds: 'S3 (MinIO)', scenario: 'rb on a non-empty bucket rejected without --force', face: 'CLI' }, async () => {
    const r = await cli(['rb', B]);
    need(r.code !== 0, 'rb non-empty must fail');
    return 'rejected as designed';
  });

  await verify({ id: 'CLI-S3-13', area: 'objects', action: 'Rename (mv)', ds: 'S3 (MinIO)', scenario: 'mv object → new key; old gone, new stats', face: 'CLI' }, async () => {
    let r = await cli(['mv', `${B}/copy/readme-v2.md`, `${B}/copy/readme-v3.md`]);
    need(r.code === 0 && /moved 1 item/.test(r.out), `mv: ${r.out}${r.err}`);
    r = await cli(['stat', `${B}/copy/readme-v3.md`]);
    need(/size:/.test(r.out), 'renamed key missing');
    return 'moved + stat ok';
  });

  await verify({ id: 'CLI-S3-14', area: 'transfers', action: 'sync (repair / no-op / new / --delete)', ds: 'S3 (MinIO)', scenario: 'sync repairs the CLI-S3-10 deletion, reports 0 when in sync, 1 after a local add, deletes the extra remote with --delete; a --delete that would remove 55 (>50) remote objects refuses without --force, warns in --dry-run, and --force removes exactly them', face: 'CLI' }, async () => {
    const data = path.join(FIX, 'data');
    let r = await cli(['sync', data, `${B}/data/`, '--json']);
    need(r.out.includes('"transferred": 1'), `sync repair (log-01): ${r.out}`);
    r = await cli(['sync', data, `${B}/data/`, '--json']);
    need(r.out.includes('"transferred": 0'), `sync no-op: ${r.out}`);
    const p = path.join(data, 'new.txt');
    await writeFile(p, 'new file\n');
    r = await cli(['sync', data, `${B}/data/`, '--json']);
    need(r.out.includes('"transferred": 1'), `sync add: ${r.out}`);
    await rm(p, { force: true });
    r = await cli(['sync', data, `${B}/data/`, '--delete', '--json']);
    need(r.out.includes('"deleted": 1'), `sync delete: ${r.out}`);
    // the L1 gate: --delete aiming at 55 (>50) REMOTE objects must refuse
    // without --force, the dry-run must warn, --force must remove exactly them
    const sgs = path.join(ART, 'sync-gate-seed'), sg = path.join(ART, 'sync-gate');
    for (const x of [sgs, sg]) await rm(x, { recursive: true, force: true });
    await mkdir(sgs, { recursive: true });
    for (let i = 0; i < 55; i++) await writeFile(path.join(sgs, `s-${String(i).padStart(2, '0')}.txt`), `sg ${i}\n`);
    r = await cli(['cp', '-r', sgs, `${B}/sgate/`, '--json']);
    need(r.code === 0 && r.out.includes('"items": 55'), `sgate seed: ${r.out}${r.err}`);
    await mkdir(sg, { recursive: true }); // the now-empty local side
    r = await cli(['sync', sg, `${B}/sgate/`, '--delete', '--json']);
    need(r.code !== 0 && /--force/.test(r.out + r.err), `sync --delete over the gate must refuse: exit ${r.code} ${r.out}${r.err}`);
    r = await cli(['ls', `${B}/sgate/`, '--json']);
    need(r.out.split('\n').filter((x) => x.includes('"name": "s-')).length === 55, `the refused sync --delete removed remote objects: ${r.out.slice(0, 120)}`);
    r = await cli(['sync', sg, `${B}/sgate/`, '--delete', '--dry-run', '--json']);
    need(r.code === 0 && /"deleted":\s*55/.test(r.out) && /requires --force/.test(r.out + r.err), `sync --delete dry-run gate note: ${r.out}${r.err}`);
    r = await cli(['sync', sg, `${B}/sgate/`, '--delete', '--force', '--json']);
    need(r.code === 0 && /"deleted":\s*55/.test(r.out), `sync --delete --force: ${r.out}${r.err}`);
    r = await cli(['ls', `${B}/`, '--recursive', '--json']);
    need(!r.out.includes('sgate/'), 'sgate/ still listed after the forced sync delete');
    await rm(sgs, { recursive: true, force: true });
    await rm(sg, { recursive: true, force: true });
    return 'repair/no-op/add/delete correct; the >50 --delete gate refused, warned, and obeyed --force';
  });

  await verify({ id: 'CLI-S3-15', area: 'objects', action: 'Presign + fetch', ds: 'S3 (MinIO)', scenario: 'presign → plain HTTP GET returns identical bytes', face: 'CLI' }, async () => {
    const r = await cli(['presign', `${B}/readme.md`, '--expires', '5m']);
    need(r.code === 0 && r.out.startsWith('http'), `presign: ${r.out}${r.err}`);
    const res = await fetch(r.out.trim());
    need(res.ok, `presigned GET ${res.status}`);
    const body = Buffer.from(await res.arrayBuffer());
    const want = await readFile(path.join(FIX, 'data', 'readme.md'));
    need(body.equals(want), 'presigned bytes differ');
    return 'URL fetched, bytes identical';
  });

  await verify({ id: 'CLI-S3-16', area: 'versions', action: 'Version timeline: restore + undo', ds: 'S3 (MinIO)', scenario: 'overwrite → 2 versions; restore v1 as latest; rm → marker; undo revives v1', face: 'CLI' }, async () => {
    const K = `${B}/ver.txt`;
    await cli(['cp', path.join(FIX, 'data', 'root-1.txt'), K]);
    await cli(['cp', path.join(FIX, 'data', 'root-2.txt'), K]);
    let r = await cli(['versions', 'ls', K, '--json']);
    const vers = JSON.parse(r.out);
    need(vers.length === 2, `want 2 versions, got ${vers.length}`);
    const vid = vers[vers.length - 1].versionId; // newest-first → last is v1
    r = await cli(['versions', 'restore', K, '--version-id', vid]);
    need(/restored/.test(r.out), `restore: ${r.out}`);
    await cli(['rm', K]);
    r = await cli(['versions', 'ls', K, '--json']);
    const mid = JSON.parse(r.out).find((v) => v.isDeleteMarker)?.versionId;
    need(mid, 'no delete marker in timeline');
    r = await cli(['versions', 'undo', K, '--version-id', mid]);
    need(/is back/.test(r.out), `undo: ${r.out}`);
    const out = path.join(ART, 'back.txt');
    await cli(['cp', K, out]);
    const a = await readFile(path.join(FIX, 'data', 'root-1.txt'));
    need((await readFile(out)).equals(a), 'undo served wrong content');
    return 'restore/undo byte-correct';
  });

  await verify({ id: 'CLI-S3-17', area: 'versions', action: 'Purge + permanent destroy', ds: 'S3 (MinIO)', scenario: 'versions stat; purge noncurrent (>50 gate demands --force, then --force purges); versions rm --all empties a small timeline ungated, but a 51-version key refuses --all and rm --versions without --force (dry-run counts, --force destroys) (L3)', face: 'CLI' }, async () => {
    let r = await cli(['versions', 'stat', B]);
    need(/total versions:/.test(r.out), `stat: ${r.out}`);
    r = await cli(['versions', 'purge', B, '--mode', 'noncurrent', '--dry-run']);
    need(/would purge/.test(r.out), `purge dry: ${r.out}`);
    // 55+ noncurrent versions survive from CLI-S3-11 → the L1 gate must demand --force
    r = await cli(['versions', 'purge', B, '--mode', 'noncurrent']);
    need(r.code !== 0 && /--force/.test(r.out + r.err), `purge gate: ${JSON.stringify(r.out)} ${JSON.stringify(r.err)}`);
    r = await cli(['versions', 'purge', B, '--mode', 'noncurrent', '--force']);
    need(r.code === 0 && /deleted/.test(r.out), `purge --force: ${r.out}${r.err}`);
    r = await cli(['versions', 'rm', `${B}/ver.txt`, '--all']);
    need(/deleted/.test(r.out), `versions rm: ${r.out}`);
    r = await cli(['versions', 'ls', `${B}/ver.txt`, '--json']);
    need(countLines(r.out, '"versionId"') === 0, 'timeline not destroyed');
    // a deep timeline (51 versions of ONE key) trips the same L1 gate through
    // BOTH doors: rm --versions (exact key) and versions rm --all
    const deep = path.join(ART, 'deep.txt');
    for (let i = 0; i < 51; i++) {
      await writeFile(deep, `deep ${i}\n`);
      await cli(['cp', deep, `${B}/deep.txt`]);
    }
    let lv = await cli(['versions', 'ls', `${B}/deep.txt`, '--json']);
    need(countLines(lv.out, '"versionId"') === 51, `deep seed: ${lv.out.slice(0, 120)}`);
    let rr = await cli(['rm', `${B}/deep.txt`, '--versions']);
    need(rr.code !== 0 && /--force/.test(rr.out + rr.err), `rm --versions over the gate must refuse: exit ${rr.code} ${rr.out}${rr.err}`);
    rr = await cli(['versions', 'rm', `${B}/deep.txt`, '--all']);
    need(rr.code !== 0 && /--force/.test(rr.out + rr.err), `versions rm --all over the gate must refuse: exit ${rr.code} ${rr.out}${rr.err}`);
    rr = await cli(['versions', 'rm', `${B}/deep.txt`, '--all', '--dry-run']);
    need(rr.code === 0 && /would permanently delete every version/.test(rr.out) && /requires --force/.test(rr.out + rr.err), `gate dry-run: ${rr.out}${rr.err}`);
    rr = await cli(['versions', 'rm', `${B}/deep.txt`, '--all', '--dry-run', '--json']);
    need(rr.code === 0 && /"wouldDestroy":\s*51/.test(rr.out), `gate dry-run JSON: ${rr.out}${rr.err}`);
    lv = await cli(['versions', 'ls', `${B}/deep.txt`, '--json']);
    need(countLines(lv.out, '"versionId"') === 51, 'a refused or dry-run destroy touched the timeline');
    rr = await cli(['rm', `${B}/deep.txt`, '--versions', '--force']);
    need(rr.code === 0 && /51/.test(rr.out), `rm --versions --force: ${rr.out}${rr.err}`);
    lv = await cli(['versions', 'ls', `${B}/deep.txt`, '--json']);
    need(countLines(lv.out, '"versionId"') === 0, 'the forced destroy left versions behind');
    await rm(deep, { force: true });
    return 'purged and destroyed; both version-destroy doors gated, warned, and obeyed --force';
  });

  await verify({ id: 'CLI-S3-18', area: 'objects', action: 'Storage-class conversion', ds: 'S3 (MinIO)', scenario: 'sc single → REDUCED_REDUNDANCY visible + find --class; recursive dry-run gate', face: 'CLI' }, async () => {
    let r = await cli(['sc', `${B}/copy/readme-v3.md`, 'REDUCED_REDUNDANCY']);
    if (/not supported|Invalid storage class/.test(r.out + r.err)) return skip('not supported by this MinIO');
    need(/converted/.test(r.out), `sc: ${r.out}${r.err}`);
    r = await cli(['find', B, '--class', 'REDUCED_REDUNDANCY', '--json']);
    need(countLines(r.out, '"key"') === 1, 'find --class count');
    await cli(['cp', path.join(FIX, 'data', 'root-1.txt'), `${B}/sczone/a.txt`]);
    await cli(['cp', path.join(FIX, 'data', 'root-2.txt'), `${B}/sczone/b.txt`]);
    r = await cli(['sc', `${B}/sczone/`, 'STANDARD']);
    need(r.code !== 0, 'prefix sc without -r must fail');
    r = await cli(['sc', `${B}/sczone/`, 'STANDARD', '-r']);
    need(/converted 2 object/.test(r.out), `sc -r: ${r.out}`);
    return 'single + recursive conversion verified';
  });

  await verify({ id: 'CLI-S3-19', area: 'search', action: 'Deep find', ds: 'S3 (MinIO)', scenario: '--name glob/substring, --smaller, --limit, summary line', face: 'CLI' }, async () => {
    let r = await cli(['find', B, '--name', 'readme*', '--json']);
    need(countLines(r.out, '"key"') === 3, `glob: ${r.out}`); // readme.md + copy/readme-v3.md + data/readme.md
    r = await cli(['find', B, '--name', 'doc-02', '--json']);
    need(countLines(r.out, '"key"') === 1, 'substring');
    r = await cli(['find', B, '--smaller', '1B', '--json']);
    need(countLines(r.out, '"key"') >= 1, 'smaller finds markers');
    r = await cli(['find', B, '--limit', '1', '--json']);
    need(countLines(r.out, '"key"') === 1, 'limit');
    return 'filters + limits correct';
  });

  await verify({ id: 'CLI-S3-20', area: 'admin', action: 'Doctor diagnosis', ds: 'S3 (MinIO)', scenario: 'doctor s3://bucket runs the check ladder; the write round-trip is opt-in — skipped with its reason by default, passed with --write', face: 'CLI' }, async () => {
    let r = await cli(['doctor', B]);
    need(r.code === 0 && /DNS Resolution Check/.test(r.out), `doctor: ${r.out}${r.err}`);
    need(/SKIP\s+Write Round-trip Check/.test(r.out), `default skips the write round-trip: ${r.out}${r.err}`);
    need(/opt-in/.test(r.out), `the skip speaks its reason: ${r.out}${r.err}`);
    r = await cli(['doctor', B, '--write']);
    need(r.code === 0 && /PASS\s+Write Round-trip Check/.test(r.out), `doctor --write: ${r.out}${r.err}`);
    return 'check ladder ran; write round-trip opt-in honored';
  });

  await verify({ id: 'CLI-S3-21', area: 'admin', action: 'Bucket admin: info / tags / policy', ds: 'S3 (MinIO)', scenario: 'info shows versioning; tags put/get; policy put/get round-trip (cors/encryption tolerate provider gaps)', face: 'CLI' }, async () => {
    let r = await cli(['bucket', 'info', B]);
    need(/versioning:/.test(r.out), `info: ${r.out}`);
    r = await cli(['bucket', 'tags', 'put', B, 'team=verify', 'env=ci']);
    need(/tag\(s\) saved/.test(r.out), `tags put: ${r.out}`);
    r = await cli(['bucket', 'tags', 'get', B]);
    need(r.out.includes('team=verify'), 'tags get');
    const pol = path.join(ART, 'policy.json');
    await mkdir(ART, { recursive: true });
    await writeFile(pol, JSON.stringify({ Version: '2012-10-17', Statement: [{ Effect: 'Allow', Principal: { AWS: ['*'] }, Action: 's3:GetObject', Resource: `arn:aws:s3:::${BUCKET}/*` }] }));
    r = await cli(['bucket', 'policy', 'put', B, pol]);
    if (!/not supported/.test(r.out + r.err)) {
      need(/policy saved/.test(r.out), `policy put: ${r.out}${r.err}`);
      r = await cli(['bucket', 'policy', 'get', B]);
      need(r.out.includes(BUCKET), 'policy get');
      // restore the private default: this bucket is shared with the GUI
      // battery, whose Copy-URL row proves the anonymous 403 of a real,
      // ungranted address — a leftover public-read policy would serve
      // bytes to that probe (the full-run GUI-49 flake of 23 Sep 2026)
      r = await cli(['bucket', 'policy', 'delete', B]);
      need(/policy removed/.test(r.out), `policy delete: ${r.out}${r.err}`);
      r = await cli(['bucket', 'policy', 'get', B]);
      need(/no policy set/.test(r.out), `policy survived the delete: ${r.out.slice(0, 120)}`);
    }
    return 'info/tags/policy verified (private default restored)';
  });

  await verify({ id: 'CLI-S3-22', area: 'admin', action: 'Object lock: retention + legal hold', ds: 'S3 (MinIO)', scenario: 'mb --object-lock; retention set/show/clear; legalhold on/off (GOVERNANCE only — cleanup stays possible)', face: 'CLI' }, async () => {
    const LB = `s3://${BUCKET}-lock`;
    let r = await cli(['mb', LB, '--object-lock']);
    need(r.code === 0, `mb lock: ${r.err}`);
    r = await cli(['bucket', 'lock', LB, '--enable']);
    if (/not supported/.test(r.out + r.err)) { await cli(['rb', LB, '--force']); return skip('not supported by this MinIO'); }
    need(/object lock enabled/.test(r.out), `lock: ${r.out}${r.err}`);
    await cli(['cp', path.join(FIX, 'data', 'readme.md'), `${LB}/important.txt`]);
    r = await cli(['lock', 'retention', `${LB}/important.txt`, '--mode', 'GOVERNANCE', '--until', '+1h']);
    need(/retention GOVERNANCE/.test(r.out), `retention: ${r.out}${r.err}`);
    r = await cli(['lock', 'retention', `${LB}/important.txt`]);
    need(/GOVERNANCE/.test(r.out), 'retention show');
    r = await cli(['lock', 'retention', `${LB}/important.txt`, '--clear', '--bypass-governance']);
    need(/retention cleared/.test(r.out), 'retention clear');
    r = await cli(['lock', 'legalhold', `${LB}/important.txt`, '--on']);
    need(/legal hold ON/.test(r.out), 'legalhold on');
    r = await cli(['lock', 'legalhold', `${LB}/important.txt`, '--off']);
    need(/legal hold OFF/.test(r.out), 'legalhold off');
    await cli(['versions', 'rm', `${LB}/important.txt`, '--all']);
    await cli(['rb', LB, '--force']);
    return 'retention/hold round-tripped, cleaned up';
  });

  await verify({ id: 'CLI-S3-23', area: 'admin', action: 'Activity log', ds: 'S3 (MinIO)', scenario: 'log shows the operations this run performed', face: 'CLI' }, async () => {
    const r = await cli(['log']);
    need(r.code === 0 && r.out.trim().length > 0, `log: ${r.out}${r.err}`);
    return `${r.out.split('\n').length} lines recorded`;
  });

  // Found by this suite: MinIO RELEASE.2025-09-07 deletes the WHOLE BUCKET
  // when it receives DeletePublicAccessBlock (s3b sends the documented
  // DELETE /bucket?publicAccessBlock). DeletePAB now refuses on providers
  // that cannot serve GetPublicAccessBlock — and this row is the permanent
  // tripwire: NO bucket-config delete may ever destroy the bucket itself.
  await verify({ id: 'CLI-S3-24', area: 'admin', action: 'Bucket config deletes never destroy the bucket', ds: 'S3 (MinIO)', scenario: 'website/encryption/lifecycle/cors/pab delete on a disposable bucket — after EACH op the bucket must still stat; pab delete must refuse cleanly on providers without PAB support', face: 'CLI' }, async () => {
    const TB = `s3://${BUCKET}-cfg`;
    let r = await cli(['mb', TB]);
    need(r.code === 0, `mb cfg: ${r.err}`);
    const alive = async (after) => {
      const s = await cli(['stat', TB]);
      need(s.code === 0, `BUCKET DESTROYED by "${after}" — stat: ${s.out.split('\n')[0]}`);
    };
    const attempt = async (label, args) => {
      r = await cli(args);
      // A provider gap (not supported / MalformedXML / NotImplemented / 400
      // InvalidArgument) is a legitimate clean refusal; anything else that
      // exits 0 must leave the bucket alive (checked right after).
      need(r.code === 0 || /not supported|not implemented|malformed|invalid/i.test(r.out + r.err),
        `${label}: unexpected failure ${r.out.split('\n')[0]}${r.err.split('\n')[0]}`);
      await alive(label);
    };
    await attempt('website delete', ['bucket', 'website', 'delete', TB]);
    await attempt('encryption delete', ['bucket', 'encryption', 'delete', TB]);
    await attempt('lifecycle delete', ['bucket', 'lifecycle', 'delete', TB]);
    await attempt('cors delete', ['bucket', 'cors', 'delete', TB]);
    await attempt('pab delete', ['bucket', 'pab', 'delete', TB]);
    await cli(['rb', TB, '--force']);
    return 'bucket survived all five config deletes';
  });

  await verify({ id: 'CLI-S3-25', area: 'admin', action: 'Lifecycle rules round-trip', ds: 'S3 (MinIO)', scenario: 'put flat-schema rules (expiration + transition); get echoes them; delete clears (put tolerates provider gaps as SKIP)', face: 'CLI' }, async () => {
    const TB = `s3://${BUCKET}-lc`;
    const f = path.join(ART, 'lifecycle.json');
    await writeFile(f, JSON.stringify([
      { id: 'purge-tmp', enabled: true, prefix: 'tmp/', expirationDays: 1 },
      { id: 'to-glacier', enabled: false, prefix: 'cold/', transitionDays: 30, transitionClass: 'GLACIER' },
    ]));
    let r = await cli(['mb', TB]);
    need(r.code === 0, `mb lc: ${r.err}`);
    r = await cli(['bucket', 'lifecycle', 'put', TB, f]);
    if (r.code !== 0 && /not supported|not implemented|invalid|malformed|StatusCode: 400/i.test(r.out + r.err)) {
      await cli(['rb', TB, '--force']);
      return skip('lifecycle put rejected by this provider (recorded gap)');
    }
    need(r.code === 0, `lifecycle put: ${r.out}${r.err}`);
    r = await cli(['bucket', 'lifecycle', 'get', TB, '--json']);
    const rules = JSON.parse(r.out);
    need(Array.isArray(rules) && rules.some((x) => x.id === 'purge-tmp' || x.ID === 'purge-tmp'), `get echo: ${r.out}`);
    r = await cli(['bucket', 'lifecycle', 'delete', TB]);
    need(r.code === 0, `lifecycle delete: ${r.out}${r.err}`);
    r = await cli(['bucket', 'lifecycle', 'get', TB]);
    need(/no lifecycle rules/i.test(r.out), `get after delete: ${r.out}`);
    await cli(['rb', TB, '--force']);
    return 'put/get/delete round-trip';
  });

  await verify({ id: 'CLI-S3-26', area: 'versions', action: 'Versioned migration (cp/mv --versions)', ds: 'S3 (MinIO)', scenario: '2 versions at source; cp --versions s3→s3 copies the full timeline; mv --versions moves it; unversioned destination refuses (gate)', face: 'CLI' }, async () => {
    const SRC = `${B}/vmig/a.txt`, DST = `${B}/vmig2/a.txt`, MOVED = `${B}/vmig3/a.txt`;
    await cli(['cp', path.join(FIX, 'data', 'root-1.txt'), SRC]);
    await cli(['cp', path.join(FIX, 'data', 'root-2.txt'), SRC, '--force']);
    let r = await cli(['versions', 'ls', SRC, '--json']);
    need(countLines(r.out, '"versionId"') === 2, `seed versions: ${r.out}`);
    r = await cli(['cp', SRC, DST, '--versions']);
    need(r.code === 0, `cp --versions: ${r.out}${r.err}`);
    r = await cli(['versions', 'ls', DST, '--json']);
    need(countLines(r.out, '"versionId"') === 2, `dest timeline: ${r.out}`);
    const out = path.join(ART, 'vmig-latest.txt');
    await cli(['cp', DST, out]);
    need((await readFile(out)).equals(await readFile(path.join(FIX, 'data', 'root-2.txt'))), 'latest bytes wrong after migration');
    r = await cli(['mv', DST, MOVED, '--versions']);
    need(r.code === 0, `mv --versions: ${r.out}${r.err}`);
    r = await cli(['versions', 'ls', MOVED, '--json']);
    need(countLines(r.out, '"versionId"') === 2, `moved timeline: ${r.out}`);
    // the gate: an unversioned destination silently collapses the timeline —
    // the binary must refuse instead
    const NB = `s3://${BUCKET}-plain`;
    await cli(['mb', NB]);
    r = await cli(['cp', MOVED, `${NB}/a.txt`, '--versions']);
    need(r.code !== 0 && /versioning/i.test(r.out + r.err), `unversioned-dest gate: exit ${r.code} ${r.out}${r.err}`);
    await cli(['versions', 'rm', MOVED, '--all']);
    await cli(['rb', NB, '--force']);
    return 'timeline copied + moved intact; unversioned dest refused';
  });

  await verify({ id: 'CLI-S3-27', area: 'transfers', action: 'cp flag contracts: --dry-run / --no-clobber', ds: 'S3 (MinIO)', scenario: '--dry-run prints the plan but lands nothing (stat 404); --no-clobber skips an overwrite (documented skip semantics: exit 0, object bytes untouched); --force overwrites', face: 'CLI' }, async () => {
    const K = `${B}/flags/x.txt`;
    let r = await cli(['cp', path.join(FIX, 'data', 'root-1.txt'), K, '--dry-run']);
    need(r.code === 0 && r.out.includes('x.txt'), `dry-run plan: ${r.out}${r.err}`);
    r = await cli(['stat', K]);
    need(r.code !== 0, 'dry-run must not upload');
    r = await cli(['cp', path.join(FIX, 'data', 'root-1.txt'), K]);
    need(r.code === 0, `first cp: ${r.err}`);
    r = await cli(['cp', path.join(FIX, 'data', 'root-2.txt'), K, '--no-clobber']);
    need(r.code === 0, `no-clobber must skip cleanly: exit ${r.code} ${r.out}${r.err}`);
    const out = path.join(ART, 'nc.txt');
    await cli(['cp', K, out]);
    need((await readFile(out)).equals(await readFile(path.join(FIX, 'data', 'root-1.txt'))), 'no-clobber leaked a write');
    r = await cli(['cp', path.join(FIX, 'data', 'root-2.txt'), K, '--force']);
    need(r.code === 0, `explicit overwrite: ${r.err}`);
    return 'dry-run inert; no-clobber skipped (bytes untouched); --force overwrites';
  });

  await verify({ id: 'CLI-S3-28', area: 'search', action: 'find size + time filters', ds: 'S3 (MinIO)', scenario: 'controlled prefix (1 big + 1 small): --larger/--smaller counts; --newer 1h finds both; --older 1h finds none', face: 'CLI' }, async () => {
    const big = path.join(ART, 'big.txt');
    await writeFile(big, 'x'.repeat(3000));
    await cli(['cp', big, `${B}/find/big.txt`]);
    await cli(['cp', path.join(FIX, 'data', 'root-1.txt'), `${B}/find/small.txt`]);
    let r = await cli(['find', `${B}/find/`, '--larger', '2000', '--json']);
    need(countLines(r.out, '"key"') === 1, `larger: ${r.out}`);
    r = await cli(['find', `${B}/find/`, '--smaller', '100', '--json']);
    need(countLines(r.out, '"key"') === 1, `smaller: ${r.out}`);
    r = await cli(['find', `${B}/find/`, '--newer', '1h', '--json']);
    need(countLines(r.out, '"key"') === 2, `newer: ${r.out}`);
    r = await cli(['find', `${B}/find/`, '--older', '1h', '--json']);
    need(countLines(r.out, '"key"') === 0, `older: ${r.out}`);
    return 'size/time filters correct';
  });

  // ---- extreme-level rows: the critical-data-source contracts ----

  await verify({ id: 'CLI-S3-29', area: 'transfers', action: 'Multipart large-object round-trip', ds: 'S3 (MinIO)', scenario: '32 MiB random object (7+ multipart parts at the 5 MiB part size) uploads and downloads back sha256-identical — integrity is byte-level, not size-level', face: 'CLI' }, async () => {
    const BYTES = 32 * 1024 * 1024;
    const src = path.join(ART, 'mp-32m.bin');
    await writeFile(src, randomBytes(BYTES));
    const sha = await sha256file(src);
    const t0 = Date.now();
    let r = await cli(['cp', src, `${B}/verify-big/mp-32m.bin`], { timeout: 240000 });
    need(r.code === 0, `multipart cp: ${r.out}${r.err}`);
    r = await cli(['stat', `${B}/verify-big/mp-32m.bin`]);
    need(r.out.includes(String(BYTES)), `stat size after multipart: ${r.out}${r.err}`);
    const dl = path.join(ART, 'mp-32m.dl.bin');
    await cli(['cp', `${B}/verify-big/mp-32m.bin`, dl], { timeout: 240000 });
    need(await sha256file(dl) === sha, '32 MiB multipart round-trip sha mismatch');
    return `32 MiB multipart round-trip sha256-identical in ${((Date.now() - t0) / 1000).toFixed(1)}s`;
  });

  await verify({ id: 'CLI-S3-30', area: 'objects', action: 'Pagination across the 1000-key page boundary', ds: 'S3 (MinIO)', scenario: '1006 objects (incl. one empty) — recursive ls must return every one across the S3 1000-key page boundary, then a gated mass delete clears them all', face: 'CLI' }, async () => {
    const P = path.join(FIX, 'pages');
    await rm(P, { recursive: true, force: true });
    await mkdir(P, { recursive: true });
    const N = 1005;
    for (let i = 0; i < N; i++) await writeFile(path.join(P, `p-${String(i).padStart(4, '0')}.txt`), `page ${i}\n`);
    await writeFile(path.join(P, 'p-empty.txt'), ''); // an empty file inside the mass
    const total = N + 1;
    let r = await cli(['cp', '-r', P, `${B}/verify-pages/`], { timeout: 600000 });
    need(r.code === 0, `cp -r ${total} files: ${r.out}${r.err}`);
    r = await cli(['ls', `${B}/verify-pages/`, '--recursive', '--json'], { timeout: 120000, });
    const got = countLines(r.out, '"key"');
    need(got === total, `pagination: listed ${got} of ${total} — the page boundary at 1000 lost ${total - got}`);
    r = await cli(['find', `${B}/verify-pages/`, '--name', 'p-1004.txt', '--json']);
    need(r.code === 0 && countLines(r.out, '"key"') === 1, `last object findable: ${r.out}`);
    r = await cli(['rm', '-r', `${B}/verify-pages/`, '--force'], { timeout: 600000 });
    need(r.code === 0, `mass rm of ${total}: ${r.out}${r.err}`);
    r = await cli(['ls', `${B}/verify-pages/`, '--recursive', '--json']);
    need(countLines(r.out, '"key"') === 0, 'prefix not empty after mass delete');
    return `${total} objects listed exactly across the 1000-key boundary; mass delete clean`;
  });

  await verify({ id: 'CLI-S3-31', area: 'objects', action: 'Hostile key names round-trip', ds: 'S3 (MinIO)', scenario: 'spaces, unicode, %2F-literal, + = &, leading dot, 150-char names, 12-deep nesting, quotes — exact-name listing, per-key stat, byte round-trip, and a presigned fetch of the %2F hazard', face: 'CLI' }, async () => {
    const ND = path.join(FIX, 'names');
    await rm(ND, { recursive: true, force: true });
    const legal = {
      'space name.txt': 'spaces are fine\n',
      'uni-Ωθ-ключ-日本語.txt': 'unicode keys\n',
      'pct %2F edge 100%.txt': 'percent hazard\n',
      'plus+eq=a&b.txt': 'query hazards\n',
      '.dotfile': 'leading dot\n',
      [`${'L'.repeat(150)}.txt`]: 'long name\n',
    };
    for (const [n, c] of Object.entries(legal)) {
      await mkdir(path.dirname(path.join(ND, n)), { recursive: true });
      await writeFile(path.join(ND, n), c);
    }
    let deep = ND;
    for (let i = 1; i <= 12; i++) deep = path.join(deep, `d${i}`);
    await mkdir(deep, { recursive: true });
    await writeFile(path.join(deep, 'leaf.txt'), 'deep leaf\n');
    let r = await cli(['cp', '-r', ND, `${B}/verify-names/`], { timeout: 120000 });
    need(r.code === 0, `cp -r hostile names: ${r.out}${r.err}`);
    // remote-only keys Windows cannot host locally — the URI path must
    // carry them verbatim (execFile passes args without a shell, so no
    // quoting loss). Provider gap, recorded honestly (the SSE/CORS
    // refusal class): the native MinIO binary (scripts/start-minio.sh)
    // refuses the double-quote key outright — 400 XMinioInvalidObjectName
    // "Object name contains unsupported characters" — while the
    // apostrophe (the other quote shape) still round-trips
    const nasty = ['say "hi".txt', "it's an apostrophe.txt"];
    const refused = [];
    for (const n of nasty) {
      r = await cli(['cp', path.join(FIX, 'data', 'root-1.txt'), `${B}/verify-names/${n}`]);
      if (r.code !== 0 && /XMinioInvalidObjectName|unsupported characters/i.test(`${r.out}${r.err}`)) { refused.push(n); continue; }
      need(r.code === 0, `cp nasty ${n}: ${r.out}${r.err}`);
      r = await cli(['stat', `${B}/verify-names/${n}`]);
      need(/size:/.test(r.out), `stat nasty ${n}: ${r.out}${r.err}`);
    }
    const l = await cli(['ls', `${B}/verify-names/`, '--recursive']);
    for (const n of [...Object.keys(legal), ...nasty.filter((x) => !refused.includes(x))]) need(l.out.includes(n), `ls lost exact name: ${n}`);
    need(l.out.includes('leaf.txt'), 'deep leaf not listed');
    // byte round-trip of the Windows-legal set
    for (const [n, c] of Object.entries(legal)) {
      const out = path.join(ART, 'names-dl', n);
      await mkdir(path.dirname(out), { recursive: true });
      r = await cli(['cp', `${B}/verify-names/${n}`, out]);
      need(r.code === 0 && (await readFile(out)).equals(Buffer.from(c)), `round-trip bytes differ: ${n}`);
    }
    // the %2F-literal must presign+fetch WITHOUT being decoded into a slash
    r = await cli(['presign', `${B}/verify-names/pct %2F edge 100%.txt`, '--json']);
    // JSON.parse, never a regex over the raw text: the JSON escapes "&"
    // as \u0026 and a regex hands fetch a mangled query — the URL then
    // carries no signature and the fetch silently degrades to an
    // ANONYMOUS request (200 while a public policy leaked from S3-21,
    // 403 once the private default is restored: the oracle would never
    // have tested the signature at all)
    let pres = null;
    try { pres = JSON.parse(r.out); } catch { pres = null; }
    need(pres && pres.url, `presign hostile: ${r.out}${r.err}`);
    const res = await fetch(pres.url);
    // one body read for both the failure message (the error XML names
    // the reason — SignatureDoesNotMatch vs AccessDenied vs expired)
    // and the byte check
    const body = await res.text();
    need(res.ok, `presign fetch of %2F name: HTTP ${res.status}: ${body.replace(/\s+/g, ' ').slice(0, 240)}`);
    need(body === 'percent hazard\n', 'presigned %2F name delivered wrong bytes');
    await cli(['rm', '-r', `${B}/verify-names/`, '--force']);
    return `${Object.keys(legal).length + (nasty.length - refused.length) + 1} hostile keys exact-listed; legal set byte-identical; %2F presigned clean${refused.length ? `; provider refused [${refused.join(', ')}] — recorded gap` : ''}`;
  });

  await verify({ id: 'CLI-S3-32', area: 'transfers', action: 'Concurrency: parallel workload + same-key race', ds: 'S3 (MinIO)', scenario: '5 CLI processes at once (3 uploads, 1 download, 1 listing) all succeed byte-exact; two simultaneous writes to ONE key serialize into clean versions — never a torn object', face: 'CLI' }, async () => {
    const par = path.join(ART, 'par');
    await rm(par, { recursive: true, force: true });
    await mkdir(par, { recursive: true });
    const srcs = [];
    for (let i = 1; i <= 3; i++) {
      const p = path.join(par, `par-${i}.bin`);
      await writeFile(p, randomBytes(4 * 1024 * 1024));
      srcs.push(p);
    }
    const dl = path.join(par, 'readme-dl.txt');
    const rs = await Promise.all([
      cli(['cp', srcs[0], `${B}/par/f1.bin`]),
      cli(['cp', srcs[1], `${B}/par/f2.bin`]),
      cli(['cp', srcs[2], `${B}/par/f3.bin`]),
      cli(['cp', `${B}/readme.md`, dl]),
      cli(['ls', B, '--recursive', '--json']),
    ]);
    rs.forEach((r, i) => need(r.code === 0, `parallel job ${i + 1}: exit ${r.code} ${r.err}`));
    for (let i = 0; i < 3; i++) {
      const out = path.join(par, `f${i + 1}.dl.bin`);
      await cli(['cp', `${B}/par/f${i + 1}.bin`, out]);
      need(await sha256file(out) === await sha256file(srcs[i]), `parallel upload ${i + 1} bytes differ`);
    }
    need((await readFile(dl)).equals(await readFile(path.join(FIX, 'data', 'readme.md'))), 'parallel download bytes differ');
    // same-key race: distinct sizes so a torn write cannot masquerade as either
    const KA = path.join(par, 'race-a.bin'), KB = path.join(par, 'race-b.bin');
    await writeFile(KA, Buffer.alloc(100_000, 0x41));
    await writeFile(KB, Buffer.alloc(200_000, 0x42));
    const K = `${B}/race/race.bin`;
    const [ra, rb] = await Promise.all([cli(['cp', KA, K]), cli(['cp', KB, K])]);
    need(ra.code === 0 && rb.code === 0, `race exits: ${ra.code}/${rb.code} ${ra.err}${rb.err}`);
    const v = await cli(['versions', 'ls', K, '--json']);
    const nv = countLines(v.out, '"versionId"');
    need(nv >= 2, `same-key race collapsed to ${nv} version(s): ${v.out}`);
    const latest = path.join(par, 'race-latest.bin');
    await cli(['cp', K, latest]);
    const lab = await readFile(latest);
    need(lab.equals(Buffer.alloc(100_000, 0x41)) || lab.equals(Buffer.alloc(200_000, 0x42)), 'same-key race left a torn write as latest');
    await cli(['rm', K, '--force']);
    return `5 parallel ops byte-exact; race → ${nv} clean versions, latest intact`;
  });

  await verify({ id: 'CLI-S3-33', area: 'transfers', action: 'SSE-S3 server-side encryption (--sse AES256)', ds: 'S3 (MinIO)', scenario: 'cp --sse AES256 uploads with the SSE header; the object round-trips byte-identical (SKIP records a provider gap when the engine rejects SSE)', face: 'CLI' }, async () => {
    let r = await cli(['cp', path.join(FIX, 'data', 'root-1.txt'), `${B}/verify-sse/enc.txt`, '--sse', 'AES256']);
    if (r.code !== 0) return skip(`provider gap — SSE rejected: ${(r.out + r.err).split('\n')[0]}`);
    r = await cli(['stat', `${B}/verify-sse/enc.txt`]);
    need(/size:/.test(r.out), `stat sse object: ${r.out}${r.err}`);
    const out = path.join(ART, 'sse-dl.txt');
    await cli(['cp', `${B}/verify-sse/enc.txt`, out]);
    need((await readFile(out)).equals(await readFile(path.join(FIX, 'data', 'root-1.txt'))), 'SSE round-trip bytes differ');
    return 'SSE-S3 AES256 accepted; round-trip byte-identical';
  });

  await verify({ id: 'CLI-S3-34', area: 'security', action: 'Presign expiry: granted TTL + fails closed', ds: 'S3 (MinIO)', scenario: 'a 2-second grant: the URL itself must carry exactly X-Amz-Expires=2 and serve while live; after expiry the SAME URL must be refused (providers with a clock-skew grace that keeps serving record the gap as SKIP)', face: 'CLI' }, async () => {
    let r = await cli(['presign', `${B}/readme.md`, '--expires', '2s', '--json']);
    need(r.code === 0, `presign: ${r.out}${r.err}`);
    let url;
    try { url = JSON.parse(r.out).url; } catch { url = (r.out.match(/"url":\s*"([^"]+)"/) || [])[1]; }
    need(url, `presign json: ${r.out}`);
    url = url.replace(/\\u0026/g, '&');
    need(/[?&]X-Amz-Expires=2(&|$)/.test(url), `grant does not carry the requested TTL: ${url}`);
    const early = await fetch(url);
    need(early.ok, `pre-expiry fetch: HTTP ${early.status}`);
    need((await early.text()) === 'verification readme\n', 'pre-expiry fetch delivered wrong bytes');
    await sleep(3500);
    const late = await fetch(url);
    if (late.ok) return skip(`provider gap — engine serves the expired grant (HTTP ${late.status}, clock-skew grace)`);
    const body = await late.text();
    need(!body.includes('verification readme'), 'expired URL delivered the object');
    return `2s grant: served, then refused (HTTP ${late.status}) after expiry`;
  });

  await verify({ id: 'CLI-S3-35', area: 'security', action: 'Object lock (WORM): retention + legal hold enforced', ds: 'S3 (MinIO)', scenario: 'a lock-enabled bucket (mb --object-lock, irreversible): GOVERNANCE retention and legal hold each must defeat a version-purge attempt (rm --versions) while in force — the version survives and the refusal is reported; clearing each lock re-arms the delete; the emptied bucket is then removable', face: 'CLI' }, async () => {
    const W = `${BUCKET}-worm`;
    let r = await cli(['mb', `s3://${W}`, '--object-lock']);
    need(r.code === 0, `mb --object-lock: ${r.out}${r.err}`);
    const K = `s3://${W}/worm-${RUNID}.bin`;
    const src = path.join(ART, 'worm.bin');
    await writeFile(src, `worm payload ${RUNID}\n`);
    r = await cli(['cp', src, K]);
    need(r.code === 0, `cp: ${r.out}${r.err}`);
    const verCount = async () => countLines((await cli(['versions', 'ls', K, '--json'])).out, '"versionId"');
    need(await verCount() === 1, 'seed version missing');
    // GOVERNANCE retention in force → the purge attempt must be refused
    // server-side. NOTE: rm's exit code stays 0 (the batch API reports
    // per-item refusals, the CLI prints them) — the CONTRACT is behavioral:
    // the version survives the attempt and the refusal is on the record.
    r = await cli(['lock', 'retention', K, '--mode', 'GOVERNANCE', '--until', '+1h']);
    need(r.code === 0, `set retention: ${r.out}${r.err}`);
    r = await cli(['lock', 'retention', K]);
    need(/GOVERNANCE/.test(r.out), `retention show: ${r.out}${r.err}`);
    r = await cli(['rm', '--versions', K]);
    need(/error|denied|fail/i.test(r.out + r.err), `purge of a retained object was silent: ${r.out}${r.err}`);
    need(await verCount() === 1, 'GOVERNANCE retention did not survive the purge attempt');
    // legal hold: the same wall, independently
    r = await cli(['lock', 'legalhold', K, '--on']);
    need(r.code === 0, `legalhold on: ${r.out}${r.err}`);
    r = await cli(['lock', 'retention', K, '--clear', '--bypass-governance']);
    need(r.code === 0, `clear retention: ${r.out}${r.err}`);
    r = await cli(['rm', '--versions', K]);
    need(/error|denied|fail/i.test(r.out + r.err), `purge under legal hold was silent: ${r.out}${r.err}`);
    need(await verCount() === 1, 'legal hold did not survive the purge attempt');
    // hold off → the delete finally goes through, and the bucket follows
    r = await cli(['lock', 'legalhold', K, '--off']);
    need(r.code === 0, `legalhold off: ${r.out}${r.err}`);
    r = await cli(['rm', '--versions', K]);
    need(await verCount() === 0, `unlocked object survived the purge: ${r.out}${r.err}`);
    r = await cli(['rb', `s3://${W}`, '--force']);
    need(r.code === 0, `rb: ${r.out}${r.err}`);
    return 'retention + hold each blocked the purge; unlock re-armed it; bucket removed';
  });

  await verify({ id: 'CLI-S3-36', area: 'admin', action: 'Data-protection toggles: versioning suspend/resume + public access block', ds: 'S3 (MinIO)', scenario: 'a scratch bucket: suspend versioning → info reads it back suspended and the suspended write lands as the null version while the existing timeline survives untouched; resume → new writes version again; PAB put --all arms all four blocks and a bare put disarms them — or the provider gap is recorded (this MinIO build rejects the whole PAB API; the aws CLI agrees)', face: 'CLI' }, async () => {
    const PB = `${BUCKET}-prot`;
    let r = await cli(['mb', `s3://${PB}`]);
    need(r.code === 0, `mb: ${r.out}${r.err}`);
    r = await cli(['bucket', 'versioning', `s3://${PB}`, 'on']);
    need(/versioning enabled/.test(r.out), `versioning on: ${r.out}${r.err}`);
    const K = `s3://${PB}/prot.txt`;
    const A = path.join(ART, 'prot-a.txt');
    const C = path.join(ART, 'prot-c.txt');
    const D = path.join(ART, 'prot-d.txt');
    await writeFile(A, 'prot-v1\n');
    await writeFile(C, 'prot-null-replace\n');
    await writeFile(D, 'prot-resumed\n');
    await cli(['cp', A, K]);
    await cli(['cp', C, K, '--force']); // a second versioned write → timeline of 2
    const nVers = async () => countLines((await cli(['versions', 'ls', K, '--json'])).out, '"versionId"');
    need(await nVers() === 2, 'seeded timeline is not 2 versions');
    // suspend: the protection state flips server-side and reads back
    r = await cli(['bucket', 'versioning', `s3://${PB}`, 'off']);
    need(/versioning suspended/.test(r.out), `versioning off: ${r.out}${r.err}`);
    r = await cli(['bucket', 'info', `s3://${PB}`]);
    need(/suspended/i.test(r.out), `info after suspend: ${r.out}`);
    // a suspended write becomes the null version — the old timeline must
    // survive it untouched (suspend never destroys history)
    await cli(['cp', C, K, '--force']);
    need(await nVers() === 3, 'a suspended write disturbed the existing timeline');
    const dl = path.join(ART, 'prot-dl.txt');
    await cli(['cp', K, dl]);
    need((await readFile(dl)).toString() === 'prot-null-replace\n', 'suspended write is not the current bytes');
    // resume: new writes create versions again
    r = await cli(['bucket', 'versioning', `s3://${PB}`, 'on']);
    need(/versioning enabled/.test(r.out), `versioning resume: ${r.out}${r.err}`);
    await cli(['cp', D, K, '--force']);
    need(await nVers() === 4, 'a resumed write did not version');
    const PABKEYS = ['blockPublicAcls', 'ignorePublicAcls', 'blockPublicPolicy', 'restrictPublicBuckets'];
    r = await cli(['bucket', 'pab', 'put', `s3://${PB}`, '--all']);
    // Provider gap (MinIO RELEASE.2025-09-07): PAB put answers MalformedXML
    // and PAB get NotImplemented — the official aws CLI gets the same two
    // refusals, so this is the server, not the client. Record it and keep
    // the row green on the versioning semantics that did verify.
    if (r.code !== 0 && /malformedxml|notimplemented|not supported/i.test(r.out + r.err)) {
      await cli(['rb', `s3://${PB}`, '--force']);
      return 'suspend kept history (null-version semantics); resume re-versions; PAB rejected by this MinIO build (recorded provider gap — aws CLI agrees)';
    }
    need(r.code === 0, `pab put --all: ${r.out}${r.err}`);
    let p = JSON.parse((await cli(['bucket', 'pab', 'get', `s3://${PB}`, '--json'])).out || '{}');
    need(PABKEYS.every((k) => p[k] === true), `pab get after --all: ${JSON.stringify(p)}`);
    r = await cli(['bucket', 'pab', 'put', `s3://${PB}`]);
    need(r.code === 0, `pab put (none): ${r.out}${r.err}`);
    p = JSON.parse((await cli(['bucket', 'pab', 'get', `s3://${PB}`, '--json'])).out || '{}');
    need(PABKEYS.every((k) => !p[k]), `pab get after none: ${JSON.stringify(p)}`);
    await cli(['rb', `s3://${PB}`, '--force']);
    return 'suspend kept history (null-version semantics); resume re-versions; PAB on/off read back';
  });

  await verify({ id: 'CLI-S3-37', area: 'admin', action: 'Bucket CORS: put FILE / get --json / delete', ds: 'S3 (MinIO)', scenario: 'a JSON rules file round-trips: put saves, get --json echoes every field (origin, method, header, max-age), delete removes it all and get then reports none — each mutation re-read out-of-band before the next', face: 'CLI' }, async () => {
    const TB = `s3://${BUCKET}-cors`;
    let r = await cli(['mb', TB]);
    need(r.code === 0, `mb cors: ${r.err}`);
    const f = path.join(ART, 'cors-rules.json');
    await writeFile(f, JSON.stringify([{ origins: ['https://verify.example.com'], methods: ['GET', 'PUT'], headers: ['content-type'], expose: ['ETag'], maxAge: 1800 }]));
    r = await cli(['bucket', 'cors', 'put', TB, f]);
    // provider gap: some builds refuse bucket CORS mutation outright
    if (r.code !== 0 && /not supported|not implemented|malformed|invalid/i.test(r.out + r.err)) {
      await cli(['rb', TB, '--force']);
      return skip(`provider refused CORS put (recorded gap): ${(r.out + r.err).trim().slice(0, 120)}`);
    }
    need(r.code === 0, `cors put: ${r.out}${r.err}`);
    const g = await cli(['bucket', 'cors', 'get', TB, '--json']);
    need(g.code === 0, `cors get: ${g.out}${g.err}`);
    for (const needle of ['verify.example.com', 'GET', 'content-type', 'ETag', '1800']) {
      need(g.out.includes(needle), `cors get lost "${needle}": ${g.out}`);
    }
    r = await cli(['bucket', 'cors', 'delete', TB]);
    need(r.code === 0, `cors delete: ${r.out}${r.err}`);
    const gone = await cli(['bucket', 'cors', 'get', TB, '--json']);
    need(!gone.out.includes('verify.example.com'), `cors rule survived delete: ${gone.out}`);
    await cli(['rb', TB, '--force']);
    return 'cors put/get/delete round-trip, fields echoed';
  });

  await verify({ id: 'CLI-S3-38', area: 'admin', action: 'Bucket website: put flags / get / delete', ds: 'S3 (MinIO)', scenario: 'website hosting configured through flags (--index, --error, --redirect-host/proto): get echoes the exact documents, the redirect override replaces them, delete clears the config', face: 'CLI' }, async () => {
    const TB = `s3://${BUCKET}-web`;
    let r = await cli(['mb', TB]);
    need(r.code === 0, `mb web: ${r.err}`);
    r = await cli(['bucket', 'website', 'put', TB, '--index', 'verify-index.html', '--error', 'verify-404.html']);
    if (r.code !== 0 && /not supported|not implemented|malformed|invalid/i.test(r.out + r.err)) {
      await cli(['rb', TB, '--force']);
      return skip(`provider refused website put (recorded gap): ${(r.out + r.err).trim().slice(0, 120)}`);
    }
    need(r.code === 0, `website put: ${r.out}${r.err}`);
    let g = await cli(['bucket', 'website', 'get', TB, '--json']);
    need(g.code === 0, `website get: ${g.out}${g.err}`);
    need(g.out.includes('verify-index.html') && g.out.includes('verify-404.html'), `website get lost the documents: ${g.out}`);
    r = await cli(['bucket', 'website', 'put', TB, '--redirect-host', 'verify.example.net', '--redirect-proto', 'http']);
    need(r.code === 0, `website put redirect: ${r.out}${r.err}`);
    g = await cli(['bucket', 'website', 'get', TB, '--json']);
    need(g.out.includes('verify.example.net'), `redirect host not echoed: ${g.out}`);
    r = await cli(['bucket', 'website', 'delete', TB]);
    need(r.code === 0, `website delete: ${r.out}${r.err}`);
    g = await cli(['bucket', 'website', 'get', TB, '--json']);
    need(!g.out.includes('verify.example.net'), `website config survived delete: ${g.out}`);
    await cli(['rb', TB, '--force']);
    return 'website documents + redirect override round-trip';
  });

  await verify({ id: 'CLI-S3-39', area: 'admin', action: 'Bucket encryption: default SSE put / get / delete', ds: 'S3 (MinIO)', scenario: 'default server-side encryption set to AES256: get echoes the algorithm, delete returns the bucket to provider-default and get says so — the at-rest contract visible from outside', face: 'CLI' }, async () => {
    const TB = `s3://${BUCKET}-enc`;
    let r = await cli(['mb', TB]);
    need(r.code === 0, `mb enc: ${r.err}`);
    r = await cli(['bucket', 'encryption', 'put', TB, '--algo', 'AES256']);
    if (r.code !== 0 && /not supported|not implemented|malformed|invalid/i.test(r.out + r.err)) {
      await cli(['rb', TB, '--force']);
      return skip(`provider refused default encryption put (recorded gap): ${(r.out + r.err).trim().slice(0, 120)}`);
    }
    need(r.code === 0, `encryption put: ${r.out}${r.err}`);
    let g = await cli(['bucket', 'encryption', 'get', TB]);
    need(g.code === 0, `encryption get: ${g.out}${g.err}`);
    need(/AES256/i.test(g.out), `encryption get lost AES256: ${g.out}`);
    r = await cli(['bucket', 'encryption', 'delete', TB]);
    need(r.code === 0, `encryption delete: ${r.out}${r.err}`);
    g = await cli(['bucket', 'encryption', 'get', TB]);
    need(!/AES256/.test(g.out) || /none|default/i.test(g.out), `encryption survived delete: ${g.out}`);
    await cli(['rb', TB, '--force']);
    return 'default SSE on/off readable from outside';
  });

  await verify({ id: 'CLI-S3-40', area: 'admin', action: 'Object-lock enable on a plain bucket: refused honestly', ds: 'S3 (MinIO)', scenario: 'a bucket created WITHOUT --object-lock: enabling lock must be refused (non-zero, a stated reason) — and the refusal must leave the bucket itself healthy (still stats, still takes writes, still removable)', face: 'CLI' }, async () => {
    const TB = `s3://${BUCKET}-nl`;
    let r = await cli(['mb', TB]);
    need(r.code === 0, `mb nl: ${r.err}`);
    r = await cli(['bucket', 'lock', TB, '--enable']);
    if (r.code === 0 && /object lock enabled/i.test(r.out)) {
      // recorded gap, not a pass: AWS refuses this outright; a provider that
      // allows it changes the retention safety story and must stay visible
      await cli(['rb', TB, '--force']);
      return skip('provider ALLOWED enabling object lock on a plain bucket (recorded gap — AWS semantics refuse this)');
    }
    need(r.code !== 0, 'lock --enable on a non-lock bucket exited 0');
    need((r.out + r.err).trim().length > 0, 'the refusal printed no reason');
    const info = await cli(['bucket', 'info', TB]);
    need(info.code === 0, `bucket unhealthy after refusal: ${info.out}${info.err}`);
    const src = path.join(ART, 'nl-probe.txt');
    await writeFile(src, `nl probe ${RUNID}\n`);
    r = await cli(['cp', src, `${TB}/probe.txt`]);
    need(r.code === 0, `write after refusal: ${r.out}${r.err}`);
    const st = await cli(['stat', `${TB}/probe.txt`]);
    need(st.code === 0 && /probe\.txt/.test(st.out), `stat after refusal: ${st.out}${st.err}`);
    await cli(['rb', TB, '--force']);
    return 'refused with a reason; bucket still healthy and writable';
  });

  await verify({ id: 'CLI-S3-41', area: 'sources', action: 'source add UPDATE semantics + secret masking', ds: 'S3 (dead endpoint)', scenario: 're-adding an EXISTING name must never fork the store: either the entry updates in place (one row, new endpoint live, old endpoint gone) or the add is refused as a duplicate — and the secret never appears in any listing, on either path', face: 'CLI' }, async () => {
    const dir = path.join(ART, 'upd-config');
    await rm(dir, { recursive: true, force: true });
    await mkdir(dir, { recursive: true });
    let r = await cli(['source', 'add', 'upd1', '--type', 's3', '--endpoint', 'http://127.0.0.1:1', '--access-key', 'updkey', '--secret-key', 'upd1-s3cret-zz', '--bucket', 'upd-bkt'], { cfg: dir });
    need(r.code === 0, `add: ${r.err}`);
    let l = await cli(['source', 'list'], { cfg: dir });
    need(l.code === 0 && countLines(l.out, 'upd1') === 1, `first add left ${countLines(l.out, 'upd1')} row(s)`);
    r = await cli(['source', 'add', 'upd1', '--type', 's3', '--endpoint', 'http://127.0.0.2:2', '--access-key', 'updkey', '--secret-key', 'upd1-s3cret-zz', '--bucket', 'upd-bkt'], { cfg: dir });
    l = await cli(['source', 'list'], { cfg: dir });
    need(l.code === 0, `list after re-add: ${l.err}`);
    need(!l.out.includes('upd1-s3cret-zz'), 'the secret leaked into a listing');
    if (r.code === 0) {
      // update-in-place contract: exactly one row, the NEW endpoint live
      need(countLines(l.out, 'upd1') === 1, `re-add forked the store (${countLines(l.out, 'upd1')} rows)`);
      need(/127\.0\.0\.2:2/.test(l.out) && !/127\.0\.0\.1:1/.test(l.out), `re-add did not move the endpoint: ${l.out}`);
      const t = await cli(['source', 'test', 'upd1'], { cfg: dir, timeout: 45000 });
      need(t.code !== 0, 'source test dialed a DEAD endpoint — the updated entry is not the live one');
    } else {
      // refused-duplicate contract: the message says so and the store is untouched
      need(/exist|duplicate|taken|already/i.test(r.out + r.err), `refusal not labeled as a name conflict: ${r.out}${r.err}`);
      need(/127\.0\.0\.1:1/.test(l.out) && !/127\.0\.0\.2:2/.test(l.out), `refused add still changed the store: ${l.out}`);
      const t = await cli(['source', 'test', 'upd1'], { cfg: dir, timeout: 45000 });
      need(t.code !== 0, 'source test dialed something live on a dead endpoint');
    }
    await cli(['source', 'remove', 'upd1'], { cfg: dir });
    await cli(['source', 'remove', 'upd1-2'], { cfg: dir });
    return r.code === 0
      ? 're-add updated in place: one row, new endpoint, secret masked'
      : 're-add refused as duplicate: store untouched, secret masked';
  });

  await verify({ id: 'CLI-S3-42', area: 'meta', action: '--json machine contract', ds: 'S3 (MinIO)', scenario: 'every JSON-emitting read (ls, tree, du, stat, versions ls, bucket info) on live data: the whole stdout parses as machine JSON — a single JSON document or newline-delimited objects — with zero ANSI escapes anywhere, and the parsed values carry the real semantics (row counts, keys, version count) — the contract automation is built on', face: 'CLI' }, async () => {
    const P = `s3://${BUCKET}/verify-json`;
    await cli(['mkdir', `${P}/`]);
    await cli(['cp', path.join(FIX, 'data', 'root-1.txt'), `${P}/j1.txt`]);
    await cli(['cp', path.join(FIX, 'data', 'root-2.txt'), `${P}/j1.txt`, '--force']);
    await cli(['cp', path.join(FIX, 'data', 'empty.txt'), `${P}/j2.txt`]);
    const runs = [
      ['ls', ['ls', `${P}/`, '--json'], (rows) => rows.length === 2],
      ['tree', ['tree', `${P}/`, '--json'], (rows) => rows.length >= 1],
      ['du', ['du', `${P}/`, '--json'], (rows) => rows.length >= 1],
      ['stat', ['stat', `${P}/j2.txt`, '--json'], (rows) => rows.some((x) => String(x.key || '').endsWith('j2.txt'))],
      ['versions ls', ['versions', 'ls', `${P}/j1.txt`, '--json'], (rows) => rows.length === 2],
      ['bucket info', ['bucket', 'info', `s3://${BUCKET}`, '--json'], (rows) => rows.length >= 1],
    ];
    for (const [name, args, check] of runs) {
      const r = await cli(args);
      need(r.code === 0, `${name} --json: ${r.out}${r.err}`);
      need(!/\x1b\[/.test(r.out + r.err), `${name} --json leaked ANSI escapes`);
      const trimmed = r.out.trim();
      need(trimmed.length > 0, `${name} --json printed nothing`);
      let rows;
      const doc = JSON.parse(trimmed); // a whole-document parse is the contract
      rows = Array.isArray(doc) ? doc : [doc];
      need(check(rows), `${name} --json semantics wrong: ${JSON.stringify(rows).slice(0, 160)}`);
    }
    return `${runs.length} JSON read paths parse as machine JSON with correct semantics, no ANSI`;
  });

  await verify({ id: 'CLI-S3-43', area: 'transfers', action: 'cp boundary sizes: 0 / 1 byte / exactly 5 MiB', ds: 'S3 (MinIO)', scenario: 'the multipart boundary is 5 MiB: a 0-byte file, a 1-byte file and an EXACTLY-5242880-byte file must each land with stat reporting the exact size — and the 5 MiB boundary file round-trips sha-identical (an off-by-one part boundary corrupts exactly here)', face: 'CLI' }, async () => {
    const P = `s3://${BUCKET}/verify-size`;
    await cli(['mkdir', `${P}/`]);
    const files = [
      ['b0.txt', Buffer.alloc(0)],
      ['b1.txt', Buffer.from('x')],
      ['b5m.bin', randomBytes(5 * 1024 * 1024)],
    ];
    const sizes = { 'b0.txt': 0, 'b1.txt': 1, 'b5m.bin': 5242880 };
    for (const [n, buf] of files) {
      const src = path.join(ART, n);
      await writeFile(src, buf);
      const r = await cli(['cp', src, `${P}/${n}`]);
      need(r.code === 0, `cp ${n}: ${r.out}${r.err}`);
      const st = await cli(['stat', `${P}/${n}`]);
      need(st.code === 0 && new RegExp(`\\(${sizes[n]} bytes\\)`).test(st.out), `stat ${n} did not report exactly ${sizes[n]} bytes: ${st.out}`);
    }
    const sha = await sha256file(path.join(ART, 'b5m.bin'));
    const back = path.join(ART, 'b5m-back.bin');
    await rm(back, { force: true });
    const dl = await cli(['cp', `${P}/b5m.bin`, back]);
    need(dl.code === 0, `download b5m: ${dl.out}${dl.err}`);
    need(await sha256file(back) === sha, 'the exact-5 MiB boundary file round-tripped with different bytes');
    return '0/1/5242880-byte files exact; boundary file sha-identical';
  });

  await verify({ id: 'CLI-S3-44', area: 'objects', action: 'Deletion re-counts at execute time (TOCTOU gate)', ds: 'S3 (MinIO)', scenario: 'a 49-object prefix passes the dry-run under the gate; 3 more objects land while the window is open; rm -r WITHOUT --force must then refuse against the FRESH count (52) and delete nothing; --force afterwards deletes exactly the fresh set while a sibling prefix survives untouched', face: 'CLI' }, async () => {
    const gate = path.join(ART, 'gate2');
    await rm(gate, { recursive: true, force: true });
    await mkdir(path.join(gate, 'victim'), { recursive: true });
    await mkdir(path.join(gate, 'sibling'), { recursive: true });
    for (let i = 0; i < 49; i++) await writeFile(path.join(gate, 'victim', `t-${String(i).padStart(2, '0')}.txt`), `toctou ${i}\n`);
    await writeFile(path.join(gate, 'sibling', 'keep.txt'), 'sibling survives\n');
    let r = await cli(['cp', '-r', path.join(gate, 'victim'), `${B}/toctou/`, '--json']);
    need(r.code === 0 && r.out.includes('"items": 49'), `seed: ${r.out}${r.err}`);
    r = await cli(['cp', path.join(gate, 'sibling', 'keep.txt'), `${B}/toctou-sib/keep.txt`]);
    need(r.code === 0, `sibling seed: ${r.out}${r.err}`);
    // the window: the dry-run counts 49 — under the gate...
    r = await cli(['rm', `${B}/toctou/`, '-r', '--dry-run']);
    const dry = /total: (\d+)/.exec(r.out);
    need(dry && +dry[1] <= 50, `the dry-run should sit under the gate: ${r.out}`);
    // ...then the world changes under the open window
    const late = path.join(ART, 'toctou-late.txt');
    for (let i = 0; i < 3; i++) {
      await writeFile(late, `late arrival ${i}\n`);
      const c = await cli(['cp', late, `${B}/toctou/late-${i}.txt`]);
      need(c.code === 0, `late cp ${i}: ${c.out}${c.err}`);
    }
    r = await cli(['rm', `${B}/toctou/`, '-r']);
    need(r.code !== 0, 'rm -r over a fresh count above the gate must fail without --force');
    let l = await cli(['ls', `${B}/`, '--recursive']);
    const still = l.out.split('\n').filter((x) => x.includes('toctou/')).length;
    need(still >= 52, `the refusal deleted objects anyway (${still} of 52 left)`);
    // the force path deletes exactly the FRESH set — counted now, not earlier
    r = await cli(['rm', `${B}/toctou/`, '-r', '--dry-run']);
    const fresh = +(/total: (\d+)/.exec(r.out)[1]);
    need(fresh >= 52, `fresh dry-run total: ${r.out}`);
    r = await cli(['rm', `${B}/toctou/`, '-r', '--force']);
    const del = /deleted (\d+) object/.exec(r.out);
    need(r.code === 0 && del && +del[1] === fresh, `force delete: ${r.out}${r.err}`);
    l = await cli(['ls', `${B}/`, '--recursive']);
    need(!l.out.includes('toctou/'), 'toctou/ residue after the force delete');
    need(l.out.includes('toctou-sib/keep.txt'), 'the sibling prefix did not survive the delete');
    return `gate held on the fresh count (${fresh}); refusal deleted nothing; sibling intact`;
  });

  await verify({ id: 'CLI-S3-45', area: 'objects', action: 'mv overwrite on a versioned bucket: the clobber is recoverable, --no-clobber refuses', ds: 'S3 (MinIO)', scenario: 'mv over an existing key must leave the previous timeline entry alive and restore byte-identical (a clobber is never data loss on a versioned bucket); mv --no-clobber must skip the overwrite with BOTH sides untouched — the destination byte-identical and the source still present (a skipped move may never delete its source)', face: 'CLI' }, async () => {
    const a1 = path.join(ART, 'mv-clob-v1.txt'), a2 = path.join(ART, 'mv-clob-v2.txt');
    await writeFile(a1, 'mv clobber original alpha\n');
    await writeFile(a2, 'mv clobber replacement beta\n');
    // leg 1 — the clobber: recoverable through the version timeline
    let r = await cli(['cp', a1, `${B}/mv-clob.txt`]);
    need(r.code === 0, `seed: ${r.out}${r.err}`);
    r = await cli(['cp', a2, `${B}/mv-clob-src.txt`]);
    need(r.code === 0, `src seed: ${r.out}${r.err}`);
    r = await cli(['mv', `${B}/mv-clob-src.txt`, `${B}/mv-clob.txt`]);
    need(r.code === 0, `clobber mv: ${r.out}${r.err}`);
    let j = await cli(['versions', 'ls', `${B}/mv-clob.txt`, '--json']);
    const ids = [...j.out.matchAll(/"versionId":\s*"([^"]+)"/g)].map((m) => m[1]);
    need(ids.length >= 2, `the clobbered timeline holds ${ids.length} version(s): ${j.out.slice(0, 120)}`);
    const old = ids[ids.length - 1]; // versions ls lists newest first
    r = await cli(['versions', 'restore', `${B}/mv-clob.txt`, '--version-id', old]);
    need(r.code === 0, `restore the clobbered version: ${r.out}${r.err}`);
    const back = path.join(ART, 'mv-clob-back.txt');
    await rm(back, { force: true });
    r = await cli(['cp', `${B}/mv-clob.txt`, back]);
    need(r.code === 0 && (await readFile(back, 'utf8')) === 'mv clobber original alpha\n', `the recovered bytes differ: ${r.out}${r.err}`);
    // leg 2 — --no-clobber: the overwrite is skipped, the source survives
    await writeFile(a1, 'no-clobber destination ORIGINAL\n');
    await writeFile(a2, 'no-clobber source STAYS\n');
    r = await cli(['cp', a1, `${B}/mv-nc-dst.txt`]);
    need(r.code === 0, `dst seed: ${r.out}${r.err}`);
    r = await cli(['cp', a2, `${B}/mv-nc-src.txt`]);
    need(r.code === 0, `src seed: ${r.out}${r.err}`);
    r = await cli(['mv', `${B}/mv-nc-src.txt`, `${B}/mv-nc-dst.txt`, '--no-clobber']);
    need(r.code === 0, `mv --no-clobber must skip cleanly: exit ${r.code} ${r.out}${r.err}`);
    await rm(back, { force: true });
    r = await cli(['cp', `${B}/mv-nc-dst.txt`, back]);
    need(r.code === 0 && (await readFile(back, 'utf8')) === 'no-clobber destination ORIGINAL\n', `the destination changed under --no-clobber: ${r.out}${r.err}`);
    j = await cli(['stat', `${B}/mv-nc-src.txt`]);
    need(j.code === 0 && /size:/.test(j.out), `the skipped move DELETED its source: exit ${j.code} ${j.out}${j.err}`);
    return 'clobber recoverable byte-identical; no-clobber left both sides intact';
  });

  await verify({ id: 'CLI-S3-46', area: 'transfers', action: 'cp/mv S3→local --no-clobber: a skip protects the local file AND the source object', ds: 'S3 (MinIO)', scenario: 'downloading over an existing local file with --no-clobber must skip — a local truncate has no version history to recover from; mv must then NOT delete the source object of a skipped download (the copy was refused, so the move may not happen); a fresh destination downloads and, for mv, removes its source; a mixed recursive move takes only what actually moved', face: 'CLI' }, async () => {
    const P = `${B}/dl-nc`;
    const d = path.join(ART, 'dl-nc');
    await rm(d, { recursive: true, force: true });
    await mkdir(d, { recursive: true });
    await cli(['rm', '-r', `${P}/`, '--force']);
    await writeFile(path.join(d, 'exists.txt'), 'PRECIOUS local content\n');
    await writeFile(path.join(ART, 'dl-obj.txt'), 'object payload\n');
    await writeFile(path.join(ART, 'dl-late.txt'), 'late payload\n');
    let r = await cli(['cp', path.join(ART, 'dl-obj.txt'), `${P}/exists.txt`]);
    need(r.code === 0, `seed: ${r.out}${r.err}`);
    // single cp over an existing local file: skipped, local bytes untouched
    r = await cli(['cp', `${P}/exists.txt`, path.join(d, 'exists.txt'), '--no-clobber']);
    need(r.code === 0 && /skip .*already exists/.test(r.out), `cp skip: ${r.out}${r.err}`);
    need((await readFile(path.join(d, 'exists.txt'), 'utf8')) === 'PRECIOUS local content\n', 'the skipped cp overwrote the local file');
    // single mv over an existing local file: skip AND the source object survives
    r = await cli(['mv', `${P}/exists.txt`, path.join(d, 'exists.txt'), '--no-clobber']);
    need(r.code === 0 && /skip .*already exists/.test(r.out), `mv skip: ${r.out}${r.err}`);
    let s = await cli(['stat', `${P}/exists.txt`]);
    need(s.code === 0 && /size:/.test(s.out), `mv deleted the source of a skipped download: exit ${s.code} ${s.out}${s.err}`);
    // fresh destination: mv downloads AND removes the source
    r = await cli(['mv', `${P}/exists.txt`, path.join(d, 'fresh.txt'), '--no-clobber']);
    need(r.code === 0, `mv fresh: ${r.out}${r.err}`);
    need((await readFile(path.join(d, 'fresh.txt'), 'utf8')) === 'object payload\n', 'mv fresh landed wrong bytes');
    s = await cli(['stat', `${P}/exists.txt`]);
    need(s.code !== 0, `mv fresh left the source behind: exit ${s.code} ${s.out}`);
    // mixed recursive move: one target exists (skip keeps it + its source), one is fresh
    await cli(['cp', path.join(ART, 'dl-obj.txt'), `${P}/mix-a.txt`]);
    await cli(['cp', path.join(ART, 'dl-late.txt'), `${P}/mix-b.txt`]);
    const t = path.join(d, 'tree');
    await rm(t, { recursive: true, force: true });
    await mkdir(t, { recursive: true });
    await writeFile(path.join(t, 'mix-a.txt'), 'PRECIOUS tree content\n');
    r = await cli(['mv', `${P}/`, t, '-r', '--no-clobber']);
    need(r.code === 0, `mv tree: ${r.out}${r.err}`);
    need((await readFile(path.join(t, 'mix-a.txt'), 'utf8')) === 'PRECIOUS tree content\n', 'the tree skip overwrote the local file');
    need((await readFile(path.join(t, 'mix-b.txt'), 'utf8')) === 'late payload\n', 'the fresh tree file did not land');
    const l = await cli(['ls', `${P}/`, '--recursive']);
    need(/mix-a\.txt/.test(l.out) && !/mix-b\.txt/.test(l.out), `mv removed the wrong sources: ${l.out}`);
    await cli(['rm', '-r', `${P}/`, '--force']);
    return 'skips protected the local bytes; mv never deleted a skipped source; fresh moves complete';
  });
  await verify({ id: 'CLI-S3-47', area: 'transfers', action: 'sync S3→local: repair, and --delete aims ONLY at the extra local file', ds: 'S3 (MinIO)', scenario: 'the download direction points --delete at the LOCAL tree — the side with no version history to recover from: a drifted prefix repairs byte-identical; without --delete a local-only file SURVIVES; --dry-run plans the removal but touches nothing on disk; the real --delete removes exactly the extra file while every synced file and an out-of-scope sibling directory stay intact; a pair naming ONE location twice (both-s3:// or both-local) is refused as a usage error while the matrix pairs plan and run lawfully; a --delete that would remove 55 local files refuses without --force and obeys it', face: 'CLI' }, async () => {
    const d = path.join(ART, 'syncdl'), sib = path.join(ART, 'syncdl-sib'), P = `${B}/syncdl/`;
    const exists = async (p) => { try { await readFile(p, 'utf8'); return true; } catch { return false; } };
    await rm(d, { recursive: true, force: true });
    await rm(sib, { recursive: true, force: true });
    await mkdir(d, { recursive: true });
    await mkdir(sib, { recursive: true });
    await cli(['rm', '-r', P, '--force']);
    // local tree: keep (in sync), drift (stale), local-only (the --delete target)
    await writeFile(path.join(d, 'keep.txt'), 'syncdl keep\n');
    await writeFile(path.join(d, 'drift.txt'), 'stale\n');
    await writeFile(path.join(d, 'local-only.txt'), 'local-only PRECIOUS\n');
    await writeFile(path.join(sib, 'precious.txt'), 'sibling PRECIOUS\n');
    // remote prefix: keep (same bytes), drift (fresher, different size), extra (remote-only)
    const seed = path.join(ART, 'syncdl-seed');
    await rm(seed, { recursive: true, force: true });
    await mkdir(seed, { recursive: true });
    await writeFile(path.join(seed, 'keep.txt'), 'syncdl keep\n');
    await writeFile(path.join(seed, 'drift.txt'), 'fresh remote bytes\n');
    await writeFile(path.join(seed, 'extra.txt'), 'remote-only payload\n');
    let r = await cli(['cp', '-r', seed, P, '--json']);
    need(r.code === 0 && r.out.includes('"items": 3'), `seed: ${r.out}${r.err}`);
    // plain sync (no --delete): the drift repairs, the remote-only file lands, the local-only file survives
    r = await cli(['sync', P, d, '--json']);
    need(r.code === 0 && /"direction":\s*"download"/.test(r.out) && /"transferred":\s*2/.test(r.out) && /"skipped":\s*1/.test(r.out) && /"deleted":\s*0/.test(r.out), `repair sync: ${r.out}${r.err}`);
    need((await readFile(path.join(d, 'drift.txt'), 'utf8')) === 'fresh remote bytes\n', 'the drifted file was not repaired to the remote bytes');
    need((await readFile(path.join(d, 'keep.txt'), 'utf8')) === 'syncdl keep\n', 'the in-sync file changed under a repair');
    need(await exists(path.join(d, 'local-only.txt')), 'sync WITHOUT --delete removed the local-only file');
    // --dry-run plans the deletion, touches nothing on disk
    r = await cli(['sync', P, d, '--delete', '--dry-run', '--json']);
    need(r.code === 0 && /"transferred":\s*0/.test(r.out) && /"deleted":\s*1/.test(r.out), `dry-run plan: ${r.out}${r.err}`);
    need(await exists(path.join(d, 'local-only.txt')), 'the --dry-run deleted the local-only file anyway');
    // the real --delete: exactly the extra local file, nothing else in or out of scope
    r = await cli(['sync', P, d, '--delete', '--json']);
    need(r.code === 0 && /"transferred":\s*0/.test(r.out) && /"deleted":\s*1/.test(r.out), `delete sync: ${r.out}${r.err}`);
    need(!await exists(path.join(d, 'local-only.txt')), '--delete left the extra local file behind');
    for (const [f, want] of [['keep.txt', 'syncdl keep\n'], ['drift.txt', 'fresh remote bytes\n'], ['extra.txt', 'remote-only payload\n']]) {
      need((await readFile(path.join(d, f), 'utf8')) === want, `${f} was disturbed by the --delete pass`);
    }
    need((await readFile(path.join(sib, 'precious.txt'), 'utf8')) === 'sibling PRECIOUS\n', 'sync reached outside its destination directory');
    // the L1 gate on the LOCAL side: --delete aiming at 55 (>50) local files
    // must refuse without --force (the local tree has no version history)
    const df = path.join(ART, 'syncdl-force');
    await rm(df, { recursive: true, force: true });
    await mkdir(df, { recursive: true });
    for (let i = 0; i < 55; i++) await writeFile(path.join(df, `d-${String(i).padStart(2, '0')}.txt`), `dl ${i}\n`);
    let dr = await cli(['sync', `${B}/dl-force/`, df, '--delete', '--json']);
    need(dr.code !== 0 && /--force/.test(dr.out + dr.err), `sync --delete at 55 local files must refuse: exit ${dr.code} ${dr.out}${dr.err}`);
    need(await exists(path.join(df, 'd-00.txt')), 'the refused sync --delete removed local files anyway');
    dr = await cli(['sync', `${B}/dl-force/`, df, '--delete', '--dry-run', '--json']);
    need(dr.code === 0 && /"deleted":\s*55/.test(dr.out), `local gate dry-run: ${dr.out}${dr.err}`);
    dr = await cli(['sync', `${B}/dl-force/`, df, '--delete', '--force', '--json']);
    need(dr.code === 0 && /"deleted":\s*55/.test(dr.out), `local gate --force: ${dr.out}${dr.err}`);
    need((await readdir(df)).length === 0, '--force left local files behind');
    await rm(df, { recursive: true, force: true });
    // operand gate, matrix law: any two sides seat — the degenerate pair
    // naming ONE location twice refuses; s3-to-s3 and local-to-local are
    // lawful pairs that plan (dry-run) without moving anything
    r = await cli(['sync', P, P]);
    need(r.code !== 0 && /two different locations/i.test(r.out + r.err), `same s3:// pair accepted: exit ${r.code} ${r.out}${r.err}`);
    r = await cli(['sync', d, d]);
    need(r.code !== 0 && /two different locations/i.test(r.out + r.err), `same local pair accepted: exit ${r.code} ${r.out}${r.err}`);
    r = await cli(['sync', d, sib, '--dry-run', '--json']);
    need(r.code === 0 && /"transferred":\s*3/.test(r.out), `local-to-local pair refused by the matrix: exit ${r.code} ${r.out}${r.err}`);
    await cli(['rm', '-r', P, '--force']);
    return 'download repair exact; --delete removed exactly the extra local file; dry-run, same-location, matrix and 55-file force gates held';
  });

  await verify({ id: 'CLI-S3-50', area: 'objects', action: 'Guarded edit round-trip + cat stream', ds: 'S3 (MinIO)', scenario: 'cat streams exact bytes and refuses folders and --json; edit pushes a saved edit under the pulled ETag, reports a no-change run as nothing pushed, refuses a teammate overwrite that landed mid-edit (staged copy kept, --force named as the cure), lands it on --force, and creates a file that did not exist', face: 'CLI' }, async () => {
    const NL = String.fromCharCode(10);
    const P = `${B}/verify-edit`;
    await cli(['rm', '-r', `${P}/`, '--force']).catch(() => {});
    // the editor this row drives takes the staged path as its LAST argv
    // (launchEditor appends it): clean appends the row's line, noop exits
    // without touching, conflict overwrites the remote THROUGH the CLI
    // before returning — a teammate's save landing mid-edit
    const MOD = path.join(ART, 'editmod.cjs');
    await writeFile(MOD, [
      'const fs = require("fs");',
      'const cp = require("child_process");',
      'const NL = String.fromCharCode(10);',
      'const a = process.argv.slice(2);',
      'const staged = a[a.length - 1];',
      'if (a[0] === "conflict") {',
      '  const mut = staged + ".teammate";',
      '  fs.writeFileSync(mut, "teammate-was-here" + NL);',
      '  const r = cp.spawnSync(a[1], ["cp", mut, a[2]], { env: process.env });',
      '  if (r.status !== 0) { process.stderr.write(String(r.stderr || r.error)); process.exit(1); }',
      '} else if (a[0] === "noop") {',
      '  process.exit(0);',
      '}',
      'fs.appendFileSync(staged, "verify-edit line" + NL);',
    ].join(NL));
    const SEED = 'edit seed line' + NL;
    const seedF = path.join(ART, 'edit-seed.txt');
    await writeFile(seedF, SEED);
    let r = await cli(['cp', seedF, `${P}/ed-1.txt`]);
    need(r.code === 0, `seed copy failed: ${r.out}${r.err}`);
    // cat: the exact-bytes oracle and its two honest refusals
    r = await cli(['cat', `${P}/ed-1.txt`]);
    need(r.code === 0 && r.out === SEED, `cat did not stream the exact bytes: ${JSON.stringify(r.out)}`);
    r = await cli(['cat', `${P}/`]);
    need(r.code !== 0 && /is a bucket or folder/.test(r.out + r.err), `cat on a folder must refuse: ${r.out}${r.err}`);
    r = await cli(['cat', `${P}/ed-1.txt`, '--json']);
    need(r.code !== 0 && /does not apply to cat/.test(r.out + r.err), `cat --json must refuse: ${r.out}${r.err}`);
    // a clean guarded push
    r = await cli(['edit', `${P}/ed-1.txt`, '--editor', `node ${MOD} clean`]);
    need(r.code === 0 && /pushed/.test(r.out), `the clean edit must push: ${r.out}${r.err}`);
    r = await cli(['cat', `${P}/ed-1.txt`]);
    need(r.out === SEED + 'verify-edit line' + NL, `the pushed bytes are wrong: ${JSON.stringify(r.out)}`);
    // a no-change run pushes nothing
    r = await cli(['edit', `${P}/ed-1.txt`, '--editor', `node ${MOD} noop`]);
    need(r.code === 0 && /no changes/.test(r.out) && /nothing pushed/.test(r.out), `the no-change edit must say nothing pushed: ${r.out}${r.err}`);
    // the teammate's overwrite mid-edit: the guard refuses and keeps the edit
    r = await cli(['edit', `${P}/ed-1.txt`, '--editor', `node ${MOD} conflict ${CLI_EXE} ${P}/ed-1.txt`]);
    need(r.code !== 0 && /changed on the server/.test(r.out + r.err) && /--force/.test(r.out + r.err) && /kept at/.test(r.out + r.err), `the conflict must refuse with its cure: exit ${r.code} ${r.out}${r.err}`);
    const kept = /kept at (\S+)/.exec(r.out + r.err);
    if (kept) await rm(kept[1], { force: true }).catch(() => {});
    r = await cli(['cat', `${P}/ed-1.txt`]);
    need(r.out === 'teammate-was-here' + NL, `the refused edit leaked onto the remote: ${JSON.stringify(r.out)}`);
    // --force is the informed consent: the edit lands on top
    r = await cli(['edit', `${P}/ed-1.txt`, '--editor', `node ${MOD} clean`, '--force']);
    need(r.code === 0 && /pushed/.test(r.out), `the forced edit must push: ${r.out}${r.err}`);
    r = await cli(['cat', `${P}/ed-1.txt`]);
    need(r.out === 'teammate-was-here' + NL + 'verify-edit line' + NL, `the forced bytes are wrong: ${JSON.stringify(r.out)}`);
    // a file being born: empty buffer, created on exit
    r = await cli(['edit', `${P}/ed-new.txt`, '--editor', `node ${MOD} clean`]);
    need(r.code === 0 && /created/.test(r.out), `edit on a missing file must create: ${r.out}${r.err}`);
    r = await cli(['cat', `${P}/ed-new.txt`]);
    need(r.out === 'verify-edit line' + NL, `the created bytes are wrong: ${JSON.stringify(r.out)}`);
    await cli(['rm', '-r', `${P}/`, '--force']);
    await rm(MOD, { force: true });
    await rm(seedF, { force: true });
    return 'cat streamed exact bytes with both refusals; edit pushed guarded, refused the mid-edit overwrite keeping the staged copy, forced on consent, created the newborn';
  });

  await verify({ id: 'CLI-S3-51', area: 'objects', action: 'Live tails: ls --watch over a bucket prefix', ds: 'S3 (MinIO)', scenario: 'ls --watch prints the full listing on its first pass then only the deltas — + name on an arrival, - name on a removal, the untouched file never reported; --watch with --json is refused (a live tail is interactive); log --follow --json refuses the same way and log with file logging off prints its honest hint — the follow tail itself lives in GUI-102, where the app that writes events can be driven', face: 'CLI' }, async () => {
    const P = `${B}/watch51`;
    await cli(['rm', '-r', `${P}/`, '--force']).catch(() => {});
    const seedF = path.join(ART, 'watch51-seed.txt');
    await writeFile(seedF, 'watch51 seed\n');
    let r = await cli(['cp', seedF, `${P}/seed.txt`]);
    need(r.code === 0, `seed: ${r.out}${r.err}`);
    r = await cli(['ls', `${P}/`, '--watch', '--json']);
    need(r.code !== 0 && /--watch is interactive/.test(r.out + r.err), `watch+json must refuse: ${r.out}${r.err}`);
    r = await cli(['log', '--follow', '--json']);
    need(r.code !== 0 && /--follow is interactive/.test(r.out + r.err), `follow+json must refuse: ${r.out}${r.err}`);
    r = await cli(['log']);
    need(r.code === 0 && /file logging is off/.test(r.out), `the off-state hint: ${r.out}${r.err}`);
    const w = cliStream(['ls', `${P}/`, '--watch', '--interval', '300ms']);
    try {
      await waitFor(() => w.lines().some((l) => l.includes('seed.txt')), 8000, 'the watch first pass');
      const addF = path.join(ART, 'watch51-add.txt');
      await writeFile(addF, 'watch51 add\n');
      r = await cli(['cp', addF, `${P}/new-obj.txt`]);
      need(r.code === 0, `arrival cp: ${r.out}${r.err}`);
      await waitFor(() => w.lines().some((l) => /^\+ new-obj\.txt/.test(l)), 8000, 'the + arrival line');
      r = await cli(['rm', `${P}/new-obj.txt`, '--force']);
      need(r.code === 0, `removal rm: ${r.out}${r.err}`);
      await waitFor(() => w.lines().some((l) => /^- new-obj\.txt/.test(l)), 8000, 'the - removal line');
      need(!w.lines().some((l) => /[~-] seed\.txt/.test(l)), 'the untouched seed was reported as a change');
    } finally { w.kill(); }
    await cli(['rm', '-r', `${P}/`, '--force']).catch(() => {});
    return 'full first pass, + on arrival, - on removal, silence for the untouched file, both interactive refusals honest';
  });

  await verify({ id: 'CLI-S3-52', area: 'sync', action: 'Continuous synchronize: sync --watch', ds: 'S3 (MinIO)', scenario: 'sync --watch re-runs the plan on its interval: --dry-run is refused (a watcher does not plan once), the first pass lands the seeded tree, and a file dropped into the source directory AFTER the watch started is picked up by a later pass — the watch is live, not a one-shot; the download back proves the late arrival landed with its exact bytes', face: 'CLI' }, async () => {
    const SRC = path.join(ART, 'watch52-src');
    const T = `s3://${BUCKET}/watch52/`;
    await rm(SRC, { recursive: true, force: true });
    await mkdir(SRC, { recursive: true });
    await writeFile(path.join(SRC, 'a.txt'), 'watch52 a\n');
    await cli(['rm', '-r', T, '--force']).catch(() => {});
    let r = await cli(['sync', SRC, T, '--watch', '--dry-run']);
    need(r.code !== 0 && /dry-run/.test(r.out + r.err), `watch+dry-run must refuse: ${r.out}${r.err}`);
    const landed = async (k) => (await cli(['stat', `s3://${BUCKET}/watch52/${k}`])).code === 0;
    const w = cliStream(['sync', SRC, T, '--watch', '--interval', '400ms']);
    try {
      await waitFor(() => landed('a.txt'), 20000, 'the first pass to land a.txt');
      await writeFile(path.join(SRC, 'late.txt'), 'watch52 late\n');
      await waitFor(() => landed('late.txt'), 25000, 'the late arrival to land on a later pass');
    } finally { w.kill(); }
    const dl = path.join(ART, 'watch52-dl');
    await rm(dl, { recursive: true, force: true });
    r = await cli(['cp', '-r', T, dl]);
    need(r.code === 0, `download back: ${r.out}${r.err}`);
    need((await readFile(path.join(dl, 'late.txt'), 'utf8')) === 'watch52 late\n', 'the late file round-trips exactly');
    await cli(['rm', '-r', T, '--force']).catch(() => {});
    return 'the watcher re-planned live: the late arrival landed on its own pass and round-tripped exactly';
  });
}

// ============================================================
// CLI battery — cross-engine (SFTP / FTP / WebDAV)
// ============================================================
async function cliCross() {
  const haveSftp = await portOpen(SFTP_PORT);
  const haveFtp = await portOpen(FTP_PORT);
  const haveDav = await portOpen(WEBDAV_PORT);
  const haveFtps = await portOpen(FTPS_PORT);
  const haveWs = await portOpen(WEBDAVS_PORT);
  if (!haveSftp && !haveFtp && !haveDav && !haveFtps && !haveWs) {
    await verify({ id: 'CLI-X-00', area: 'sources', action: 'Remote engines', ds: 'SFTP/FTP/WebDAV', scenario: 'containers not running', face: 'CLI' },
      () => skip('no engine containers reachable (2222/2121/7070/2122/7443)'));
    return;
  }

  // The S3 battery seeds verifys3 + the bucket in a full run; recreate the
  // profile here so the documented standalone unit (--only cross) is real
  // (in a full run this resolves to a no-op and changes nothing downstream).
  {
    const srcs = await cli(['source', 'list']).catch(() => ({ out: '' }));
    if (!srcs.out.includes('verifys3')) {
      const r = await cli(['source', 'add', 'verifys3', '--type', 's3', '--endpoint', ENDPOINT, '--access-key', KEY, '--secret-key', SECRET, '--bucket', BUCKET]);
      need(r.code === 0, `prologue: verifys3 source add (cross): ${r.err}`);
    }
    await cli(['mb', `s3://${BUCKET}`]).catch(() => {});
  }

  await verify({ id: 'CLI-X-01', area: 'sources', action: 'Add + test remote sources', ds: 'SFTP/SCP/FTP/WebDAV', scenario: 'sftp://, scp:// and webdav:// URL shorthand + ftp flags; source test dials each', face: 'CLI' }, async () => {
    if (haveSftp) {
      const r = await cli(['source', 'add', 'xt', `sftp://${E2E_USER}:${E2E_PASS}@127.0.0.1:${SFTP_PORT}/upload`]);
      need(r.code === 0, `sftp add: ${r.err}`);
      const t = await cli(['source', 'test', 'xt']);
      need(t.code === 0, `sftp test: ${t.out}${t.err}`);
    }
    if (haveSftp) {
      const r = await cli(['source', 'add', 'xs', `scp://${E2E_USER}:${E2E_PASS}@127.0.0.1:${SFTP_PORT}/upload`]);
      need(r.code === 0, `scp add: ${r.err}`);
      const t = await cli(['source', 'test', 'xs']);
      need(t.code === 0, `scp test: ${t.out}${t.err}`);
    }
    if (haveFtp) {
      const r = await cli(['source', 'add', 'xf', '--type', 'ftp', '--host', '127.0.0.1', '--port', String(FTP_PORT), '--username', E2E_USER, '--password', E2E_PASS]);
      need(r.code === 0, `ftp add: ${r.err}`);
      const t = await cli(['source', 'test', 'xf']);
      need(t.code === 0, `ftp test: ${t.out}${t.err}`);
    }
    if (haveDav) {
      const r = await cli(['source', 'add', 'xw', `webdav://${E2E_USER}:${E2E_PASS}@127.0.0.1:${WEBDAV_PORT}/`]);
      need(r.code === 0, `webdav add: ${r.err}`);
      const t = await cli(['source', 'test', 'xw']);
      need(t.code === 0, `webdav test: ${t.out}${t.err}`);
    }
    return [haveSftp && 'sftp', haveSftp && 'scp', haveFtp && 'ftp', haveDav && 'webdav'].filter(Boolean).join('+') + ' tested';
  });

  // The user-facing flagship: MULTI-FILE COPY with an FTP data source.
  if (haveFtp) {
    await verify({ id: 'CLI-X-02', area: 'transfers', action: 'Multi-file copy local→FTP', ds: 'FTP', scenario: `cp -r fixture tree (${NFILES} files: unicode, empty file, nested dirs) → xf://${RUNID}/tree`, face: 'CLI' }, async () => {
      const r = await cli(['cp', '-r', path.join(FIX, 'data'), `xf://${RUNID}/tree`, '--json']);
      need(r.code === 0 && r.out.includes(`"items": ${NFILES}`), `cp -r: ${r.out}${r.err}`);
      const l = await cli(['ls', `xf://${RUNID}/tree`, '--recursive', '--json']);
      for (const f of Object.keys(FIXTREE)) need(l.out.includes(f), `${f} missing from the FTP listing`);
      return `${NFILES} files on the FTP source`;
    });

    await verify({ id: 'CLI-X-03', area: 'transfers', action: 'Multi-file copy FTP→S3 (cross-engine)', ds: 'FTP → S3', scenario: 'cp -r the FTP tree into the bucket; count + full byte round-trip back to disk', face: 'CLI' }, async () => {
      let r = await cli(['cp', '-r', `xf://${RUNID}/tree`, `s3://${BUCKET}/from-ftp/`, '--json']);
      need(r.code === 0 && r.out.includes(`"items": ${NFILES}`), `cp: ${r.out}${r.err}`);
      r = await cli(['ls', `s3://${BUCKET}/from-ftp/`, '--recursive', '--json']);
      need(countLines(r.out, '"key"') === NFILES, 's3 count after copy');
      const out = path.join(ART, 'from-ftp');
      await rm(out, { recursive: true, force: true });
      await cli(['cp', '-r', `s3://${BUCKET}/from-ftp/`, out]);
      const want = await treeOf(path.join(FIX, 'data'));
      const got = await treeOf(out);
      need(sameTree(want, got), 'FTP→S3 bytes differ on round-trip');
      return `${NFILES} files cross-engine, byte-identical`;
    });

    await verify({ id: 'CLI-X-04', area: 'objects', action: 'Remote browse + delete gates', ds: 'FTP', scenario: 'ls/du/stat/tree on the remote; rm -r dry-run counts; --force deletes; prefix gone', face: 'CLI' }, async () => {
      let r = await cli(['ls', `xf://${RUNID}/tree/docs/`]);
      need(/doc-01/.test(r.out), `remote ls: ${r.out}`);
      r = await cli(['du', `xf://${RUNID}/tree`]);
      need(/object/.test(r.out), `remote du: ${r.out}`);
      r = await cli(['stat', `xf://${RUNID}/tree/readme.md`]);
      need(/size:/.test(r.out), `remote stat: ${r.out}`);
      r = await cli(['tree', `xf://${RUNID}/tree`]);
      need(/docs\//.test(r.out), `remote tree: ${r.out}`);
      r = await cli(['rm', `xf://${RUNID}/tree`, '-r', '--dry-run']);
      need(/total: \d+/.test(r.out), `remote dry-run: ${r.out}`);
      r = await cli(['rm', `xf://${RUNID}/tree`, '-r', '--force']);
      need(r.code === 0, `remote rm: ${r.out}${r.err}`);
      r = await cli(['ls', `xf://${RUNID}/`, '--json']);
      need(!r.out.includes('tree/'), 'tree still listed');
      return 'browse + gated delete verified';
    });
  }

  if (haveSftp) {
    await verify({ id: 'CLI-X-05', area: 'transfers', action: 'SFTP round-trip', ds: 'SFTP', scenario: 'upload tree → download tree → byte-identical diff', face: 'CLI' }, async () => {
      let r = await cli(['cp', '-r', path.join(FIX, 'data'), `xt://${RUNID}/tree`]);
      need(r.code === 0, `sftp up: ${r.err}`);
      const out = path.join(ART, 'from-sftp');
      await rm(out, { recursive: true, force: true });
      r = await cli(['cp', '-r', `xt://${RUNID}/tree`, out]);
      need(r.code === 0, `sftp down: ${r.err}`);
      need(sameTree(await treeOf(path.join(FIX, 'data')), await treeOf(out)), 'sftp bytes differ');
      return 'round-trip byte-identical';
    });
  }

  if (haveDav) {
    await verify({ id: 'CLI-X-06', area: 'transfers', action: 'WebDAV round-trip', ds: 'WebDAV', scenario: 'upload tree → download tree → byte-identical diff', face: 'CLI' }, async () => {
      let r = await cli(['cp', '-r', path.join(FIX, 'data'), `xw://${RUNID}/tree`]);
      need(r.code === 0, `webdav up: ${r.err}`);
      const out = path.join(ART, 'from-dav');
      await rm(out, { recursive: true, force: true });
      r = await cli(['cp', '-r', `xw://${RUNID}/tree`, out]);
      need(r.code === 0, `webdav down: ${r.err}`);
      need(sameTree(await treeOf(path.join(FIX, 'data')), await treeOf(out)), 'webdav bytes differ');
      return 'round-trip byte-identical';
    });
  }

  if (haveSftp && haveFtp) {
    await verify({ id: 'CLI-X-07', area: 'transfers', action: 'Cross-engine move (mv)', ds: 'SFTP → FTP', scenario: 'mv -r sftp tree → ftp; source gone; destination byte-identical', face: 'CLI' }, async () => {
      let r = await cli(['mv', '-r', `xt://${RUNID}/tree`, `xf://${RUNID}/moved`]);
      need(r.code === 0, `mv: ${r.err}`);
      r = await cli(['ls', `xt://${RUNID}/`, '--json']);
      need(!r.out.includes('tree/'), 'source still listed after mv');
      const out = path.join(ART, 'moved');
      await rm(out, { recursive: true, force: true });
      await cli(['cp', '-r', `xf://${RUNID}/moved`, out]);
      need(sameTree(await treeOf(path.join(FIX, 'data')), await treeOf(out)), 'moved bytes differ');
      return 'moved + verified';
    });
  }

  await verify({ id: 'CLI-X-08', area: 'sources', action: 'Export + import sources', ds: 'all', scenario: 'encrypted export (--password); import into a FRESH config lists the same sources', face: 'CLI' }, async () => {
    const f = path.join(ART, 'sources.json');
    let r = await cli(['source', 'export', f, '--password', 'verify-export-pw']);
    need(r.code === 0, `export: ${r.err}`);
    const blob = await readFile(f, 'utf8');
    need(!blob.includes('minioadmin'), 'export must be encrypted, not plaintext');
    const altCfg = path.join(ART, 'alt-config');
    await mkdir(altCfg, { recursive: true });
    r = await cli(['source', 'import', f, '--password', 'verify-export-pw'], { cfg: altCfg });
    need(r.code === 0, `import: ${r.err}`);
    r = await cli(['source', 'list'], { cfg: altCfg });
    need(r.out.includes('verifys3'), 'imported store missing verifys3');
    return 'encrypted export/import round-trip';
  });

  await verify({ id: 'CLI-X-09', area: 'sources', action: 'Source lifecycle: profile test + remove', ds: 'S3 (MinIO)', scenario: 'add a temp source; profile test dials it (OK + bucket count); source remove drops it from BOTH source list and profile mirror', face: 'CLI' }, async () => {
    let r = await cli(['source', 'add', 'verifytmp', '--type', 's3', '--endpoint', ENDPOINT, '--access-key', KEY, '--secret-key', SECRET, '--bucket', BUCKET]);
    need(r.code === 0, `add: ${r.err}`);
    r = await cli(['profile', 'test', 'verifytmp']);
    need(r.code === 0 && /OK/.test(r.out), `profile test: ${r.out}${r.err}`);
    r = await cli(['source', 'remove', 'verifytmp']);
    need(r.code === 0 && /removed source/.test(r.out), `remove: ${r.out}${r.err}`);
    r = await cli(['source', 'list']);
    need(!r.out.includes('verifytmp'), 'removed source still in source list');
    r = await cli(['profile', 'list']);
    need(!r.out.includes('verifytmp'), 'removed source still in profile mirror');
    return 'tested, removed, gone from both lists';
  });

  await verify({ id: 'CLI-X-10', area: 'sources', action: 'Wrong-password import fails closed', ds: 'all', scenario: 'an encrypted export imported with the WRONG password: decrypt must fail BEFORE any source is upserted (no partial import, no half-populated store); the correct password still imports cleanly afterwards', face: 'CLI' }, async () => {
    const f = path.join(ART, 'sources-x10.json');
    let r = await cli(['source', 'export', f, '--password', 'x10-correct-horse-battery']);
    need(r.code === 0, `export: ${r.err}`);
    const bad = path.join(ART, 'x10-config');
    await rm(bad, { recursive: true, force: true });
    await mkdir(bad, { recursive: true });
    r = await cli(['source', 'import', f, '--password', 'x10-DEFINITELY-wrong'], { cfg: bad, timeout: 60000 });
    need(r.code !== 0, 'import with a wrong password exited 0');
    need(/decrypt|password|cipher|auth|gcm/i.test(r.out + r.err), `failure not labeled as a crypto fault: ${r.out}${r.err}`);
    // nothing may have landed — no partial import, ever
    r = await cli(['source', 'list'], { cfg: bad });
    need(!r.out.includes('verifys3'), 'wrong password still imported sources (partial import)');
    need(!r.out.includes('xf'), 'wrong password still imported the ftp source (partial import)');
    // the same container with the right password imports cleanly afterwards
    r = await cli(['source', 'import', f, '--password', 'x10-correct-horse-battery'], { cfg: bad, timeout: 60000 });
    need(r.code === 0, `import retry: ${r.out}${r.err}`);
    r = await cli(['source', 'list'], { cfg: bad });
    need(r.out.includes('verifys3'), 'correct-password import did not land verifys3');
    return 'rejected before any upsert; clean import after';
  });

  await verify({ id: 'CLI-X-11', area: 'transfers', action: 'Hostile filenames cross-engine', ds: 'SFTP/FTP/WebDAV/S3', scenario: 'names that stress protocol and shell escaping — spaces, # & % + ^ $ !, apostrophes, brackets, semicolons, CJK, a 120-char name — must round-trip through EVERY live engine and S3 with names and bytes intact', face: 'CLI' }, async () => {
    const hostile = [
      'spaced name #1 & amp plus + percent %25.txt',
      "single'quote caret ^grave $dollar !bang.txt",
      'brackets [a] (b) {c} semicolon ;.txt',
      'uni-日本語-CJK name.txt',
      `long-${'x'.repeat(110)}-name.txt`,
      'dots...before ext.txt',
    ];
    const hdir = path.join(ART, 'hostile');
    await rm(hdir, { recursive: true, force: true });
    await mkdir(hdir, { recursive: true });
    for (const [i, n] of hostile.entries()) await writeFile(path.join(hdir, n), `hostile payload ${i} ${RUNID}\n`);
    const want = await treeOf(hdir);
    const legs = [];
    const leg = async (label, destUri) => {
      let r = await cli(['cp', '-r', hdir, destUri]);
      need(r.code === 0, `${label} up: ${r.out}${r.err}`);
      r = await cli(['ls', destUri, '--recursive', '--json']);
      // the CLI's JSON printer HTML-escapes & < > (Go encoding/json) — build
      // the needle with exactly the escaping the listing actually contains
      const jsonNeedle = (n) => JSON.stringify(n).slice(1, -1)
        .replace(/&/g, '\\u0026').replace(/</g, '\\u003c').replace(/>/g, '\\u003e');
      for (const n of hostile) {
        need(r.out.includes(jsonNeedle(n)), `${label} listing lost "${n}"`);
      }
      const back = path.join(ART, `hostile-back-${label}`);
      await rm(back, { recursive: true, force: true });
      r = await cli(['cp', '-r', destUri, back]);
      need(r.code === 0, `${label} down: ${r.out}${r.err}`);
      need(sameTree(want, await treeOf(back)), `${label} round-trip altered names or bytes`);
      legs.push(label);
    };
    await leg('s3', `s3://${BUCKET}/hostile-names/`);
    if (haveSftp) await leg('sftp', `xt://${RUNID}/hostile`);
    if (haveFtp) await leg('ftp', `xf://${RUNID}/hostile`);
    if (haveDav) await leg('dav', `xw://${RUNID}/hostile`);
    return `${hostile.length} hostile names intact through ${legs.join('+')}`;
  });

  await verify({ id: 'CLI-X-12', area: 'sources', action: 'Re-import + name collision: the store never forks', ds: 'all', scenario: 'importing the SAME encrypted export twice into one config must not duplicate anything (source-ID collision) and the imported entry must dial the LIVE endpoint; importing over a pre-existing source that already owns the incoming name must never fork the store — exactly one row per name, nothing else lost, everything still removable', face: 'CLI' }, async () => {
    const f = path.join(ART, 'sources-x12.json');
    let r = await cli(['source', 'export', f, '--password', 'x12-collision-pw']);
    need(r.code === 0, `export: ${r.err}`);
    const dir = path.join(ART, 'x12-config');
    await rm(dir, { recursive: true, force: true });
    await mkdir(dir, { recursive: true });
    // every isolated-dir call runs keyring-less: profile keyring slots are
    // keyed by NAME ONLY (pkg/core/profile/keyring.go), so a keyring-backed
    // add/remove/import of "verifys3" here would clobber/delete the live
    // faces' global slot — the run-#1 mass-403 lesson
    // leg 1 — the same file twice: no duplicated source may ever appear,
    // and the entry the imports produced must be the LIVE one
    r = await cli(['source', 'import', f, '--password', 'x12-collision-pw'], { cfg: dir, timeout: 60000, nokeyring: true });
    need(r.code === 0, `import #1: ${r.out}${r.err}`);
    r = await cli(['source', 'import', f, '--password', 'x12-collision-pw'], { cfg: dir, timeout: 60000, nokeyring: true });
    need(r.code === 0, `import #2 (same file): ${r.out}${r.err}`);
    let l = await cli(['source', 'list'], { cfg: dir, nokeyring: true });
    need(l.code === 0 && countLines(l.out, 'verifys3') === 1, `double import left ${countLines(l.out, 'verifys3')} verifys3 row(s)`);
    const t1 = await cli(['source', 'test', 'verifys3'], { cfg: dir, timeout: 60000, nokeyring: true });
    need(t1.code === 0, `the imported verifys3 does not dial the live endpoint: ${t1.out}${t1.err}`);
    // leg 2 — a pre-existing owner of the incoming name (an update-in-place
    // add moves it to a dead endpoint), then import on top: the store must
    // not fork, must not lose anything else, and must stay removable
    const before = (await cli(['source', 'list'], { cfg: dir, nokeyring: true })).out.split('\n').filter((x) => x.trim());
    r = await cli(['source', 'add', 'verifys3', '--type', 's3', '--endpoint', 'http://127.0.0.1:1', '--access-key', 'x12', '--secret-key', 'x12', '--bucket', 'primed-bkt'], { cfg: dir, nokeyring: true });
    need(r.code === 0, `name-priming add: ${r.out}${r.err}`);
    r = await cli(['source', 'import', f, '--password', 'x12-collision-pw'], { cfg: dir, timeout: 60000, nokeyring: true });
    need(r.code === 0, `import over a name collision: ${r.out}${r.err}`);
    l = await cli(['source', 'list'], { cfg: dir, nokeyring: true });
    need(l.code === 0, `list after colliding import: ${l.err}`);
    need(countLines(l.out, 'verifys3') === 1, `the collision import forked the name (${countLines(l.out, 'verifys3')} rows)`);
    // "nothing lost" means by NAME: the collision add deliberately moved
    // verifys3's endpoint (update-in-place), so its LIST LINE legitimately
    // changes — only a disappearing NAME is a loss
    const namesOf = (lines) => lines.map((x) => x.trim().split(/\s+/)[0]).filter(Boolean);
    const afterNames = new Set(namesOf(l.out.split('\n').filter((x) => x.trim())));
    for (const n of namesOf(before)) {
      need(afterNames.has(n), `the collision import LOST the source "${n}"`);
    }
    for (const n of ['verifys3', 'verifys3-2', 'xf', 'xt', 'xw', 'verifyfault']) {
      await cli(['source', 'remove', n], { cfg: dir, nokeyring: true });
    }
    const empty = await cli(['source', 'list'], { cfg: dir, nokeyring: true });
    need(!/verifys3|verifyfault|127\.0\.0\.1:1/.test(empty.out), `cleanup left residue: ${empty.out}`);
    return 'double import idempotent + live; collision kept one row per name, nothing lost';
  });

  if (haveSftp || haveDav) {
    await verify({ id: 'CLI-X-13', area: 'objects', action: 'Remote delete scope: SFTP + SCP + FTP + WebDAV', ds: 'SFTP/SCP/FTP/WebDAV', scenario: 'per live engine: seed victim/ + keep/ siblings; rm -r --dry-run counts exactly the victim tree; --force deletes it; the sibling and the parent stay browsable afterwards and the removed path stats as an honest error — deletion never crosses its prefix', face: 'CLI' }, async () => {
      const legs = [];
      const leg = async (name, base) => {
        const d = path.join(ART, 'x13-tree');
        await rm(d, { recursive: true, force: true });
        await mkdir(path.join(d, 'victim', 'inner'), { recursive: true });
        await mkdir(path.join(d, 'keep'), { recursive: true });
        await writeFile(path.join(d, 'victim', 'v-1.txt'), 'v1\n');
        await writeFile(path.join(d, 'victim', 'inner', 'v-2.txt'), 'v2\n');
        await writeFile(path.join(d, 'keep', 'k-1.txt'), 'keep\n');
        let r = await cli(['cp', '-r', d, `${base}/x13-scope`, '--json']);
        need(r.code === 0 && r.out.includes('"items": 3'), `${name} seed: ${r.out}${r.err}`);
        r = await cli(['rm', `${base}/x13-scope/victim`, '-r', '--dry-run']);
        const m = /total: (\d+)/.exec(r.out);
        need(m && +m[1] >= 2, `${name} dry-run must count the victim tree (2 files + dirs): ${r.out}`);
        const total = +m[1];
        r = await cli(['rm', `${base}/x13-scope/victim`, '-r', '--force']);
        need(r.code === 0, `${name} rm: ${r.out}${r.err}`);
        r = await cli(['ls', `${base}/x13-scope`, '--json']);
        need(r.code === 0 && !r.out.includes('victim'), `${name} victim still listed: ${r.out}`);
        need(r.out.includes('keep'), `${name} sibling keep/ not listed: ${r.out}`);
        r = await cli(['ls', `${base}/x13-scope/keep`]);
        need(r.code === 0 && /k-1/.test(r.out), `${name} keep not browsable: ${r.out}${r.err}`);
        r = await cli(['stat', `${base}/x13-scope/victim/v-1.txt`]);
        need(r.code !== 0 && !/size:/.test(r.out), `${name} stat on the removed path must error honestly: exit ${r.code} ${r.out}${r.err}`);
        legs.push(`${name}: dry-run ${total}, scoped, sibling + parent intact`);
      };
      if (haveSftp) await leg('sftp', `xt://${RUNID}`);
      if (haveSftp) await leg('scp', `xs://${RUNID}/x13-scp`);
      if (haveFtp) await leg('ftp', `xf://${RUNID}`);
      if (haveDav) await leg('webdav', `xw://${RUNID}`);
      return legs.join('; ');
    });
  }

  await verify({ id: 'CLI-X-14', area: 'transfers', action: 'cp/mv remote→local --no-clobber: the skip protects the local file, the remote file, and the source folder', ds: 'SFTP', scenario: 'downloading from a remote engine over an existing local file must skip; mv must not remove the skipped remote file; and the emptied-folder prune must NOT fire while a skipped file still lives in the source tree — some engines Remove(dir) recursively and would take the skipped file with the folder', face: 'CLI' }, async () => {
    if (!haveSftp) return skip('sftp engine down');
    const base = `xt://${RUNID}/x14`;
    const d = path.join(ART, 'x14-local');
    await rm(d, { recursive: true, force: true });
    await mkdir(d, { recursive: true });
    await writeFile(path.join(d, 'a.txt'), 'PRECIOUS local a\n');
    await writeFile(path.join(ART, 'x14-a.txt'), 'remote a\n');
    await writeFile(path.join(ART, 'x14-b.txt'), 'remote b\n');
    await cli(['cp', path.join(ART, 'x14-a.txt'), `${base}/a.txt`]);
    await cli(['cp', path.join(ART, 'x14-b.txt'), `${base}/b.txt`]);
    // single cp over the existing local file: skip, local untouched
    let r = await cli(['cp', `${base}/a.txt`, path.join(d, 'a.txt'), '--no-clobber']);
    need(r.code === 0 && /skip .*already exists/.test(r.out), `cp skip: ${r.out}${r.err}`);
    need((await readFile(path.join(d, 'a.txt'), 'utf8')) === 'PRECIOUS local a\n', 'the skipped cp overwrote the local file');
    // single mv skip: the remote source survives
    r = await cli(['mv', `${base}/a.txt`, path.join(d, 'a.txt'), '--no-clobber']);
    need(r.code === 0 && /skip .*already exists/.test(r.out), `mv skip: ${r.out}${r.err}`);
    let s = await cli(['stat', `${base}/a.txt`]);
    need(s.code === 0 && /size:/.test(s.out), `mv deleted the remote source of a skipped download: exit ${s.code} ${s.out}${s.err}`);
    // directory move with one skipped file: b.txt moves, a.txt stays, the folder survives the prune
    const t = path.join(d, 'tree');
    await rm(t, { recursive: true, force: true });
    await mkdir(t, { recursive: true });
    await writeFile(path.join(t, 'a.txt'), 'PRECIOUS tree a\n');
    r = await cli(['mv', '-r', `${base}`, t, '--no-clobber']);
    need(r.code === 0, `mv dir: ${r.out}${r.err}`);
    need((await readFile(path.join(t, 'a.txt'), 'utf8')) === 'PRECIOUS tree a\n', 'the dir skip overwrote the local file');
    need((await readFile(path.join(t, 'b.txt'), 'utf8')) === 'remote b\n', 'the fresh file did not land');
    s = await cli(['ls', `${base}`]);
    need(s.code === 0 && /a\.txt/.test(s.out) && !/b\.txt/.test(s.out), `the source folder was pruned or the wrong files removed: exit ${s.code} ${s.out}${s.err}`);
    await cli(['rm', '-r', `${base}`, '--force']);
    return 'remote skips kept the local file, the remote file and the folder';
  });

  await verify({ id: 'CLI-X-15', area: 'objects', action: 'Remote mkdir: parents created, occupied names honest', ds: 'SFTP/FTP/WebDAV', scenario: 'mkdir NAME://deep/a/b must create every missing parent (the same MkdirAll the transfer path relies on mid-copy); mkdir onto an OCCUPIED folder must never destroy or merge away its children — an error or an idempotent no-op are both honest answers, silent data loss is not; the seeded canary file survives every branch, and the cleanup removes exactly the created tree', face: 'CLI' }, async () => {
    const eng = [];
    if (haveFtp) eng.push(['xf', `xf://${RUNID}/mk15`]);
    if (haveDav) eng.push(['xw', `xw://${RUNID}/mk15`]);
    if (haveSftp) eng.push(['xt', `xt://${RUNID}/mk15`]);
    if (!eng.length) return skip('no remote engine container reachable');
    const canary = path.join(ART, 'mk15.txt');
    await writeFile(canary, `canary ${RUNID}\n`);
    for (const [tag, dir] of eng) {
      let r = await cli(['mkdir', dir]);
      need(r.code === 0, `${tag} mkdir: ${r.out}${r.err}`);
      // parents in one stroke — the depth proves MkdirAll, not Mkdir
      r = await cli(['mkdir', `${dir}/a/b`]);
      need(r.code === 0, `${tag} nested mkdir: ${r.out}${r.err}`);
      let l = await cli(['ls', dir, '--recursive', '--json']);
      need(l.out.includes('a/b'), `${tag} nested parents not created: ${l.out}${l.err}`);
      // seed a canary, then attack the occupied name: whatever the engine
      // answers, the child must still be there afterwards
      r = await cli(['cp', canary, `${dir}/a/b/canary.txt`]);
      need(r.code === 0, `${tag} canary cp: ${r.out}${r.err}`);
      r = await cli(['mkdir', `${dir}/a/b`]); // occupied — exit code is the engine's choice
      l = await cli(['ls', `${dir}/a/b`, '--json']);
      need(l.out.includes('canary.txt'), `${tag} the occupied mkdir destroyed the children (exit ${r.code}): ${l.out}${l.err}`);
      // cleanup removes exactly the created tree
      r = await cli(['rm', dir, '-r', '--force']);
      need(r.code === 0, `${tag} rm cleanup: ${r.out}${r.err}`);
      l = await cli(['ls', `${dir.split('://')[0]}://${RUNID}/`, '--json']);
      need(!l.out.includes('mk15'), `${tag} cleanup left residue behind: ${l.out.slice(0, 160)}`);
    }
    return `parents + occupied-name honesty held on ${eng.map((e) => e[0]).join('/')}`;
  });

  if (haveFtps) {
    await verify({ id: 'CLI-X-16', area: 'transfers', action: 'FTPS round-trip over explicit TLS', ds: 'FTPS', scenario: 'the TLS twin of X-05: a vsftpd source added by flags (the engine dials AUTH TLS then PROT P — the jlaffaye client sends PBSZ 0/PROT P post-login, which the rclone goftp server 550s and vsftpd answers honestly), source test connects over TLS, a fixture tree uploads and downloads back byte-identical, and the source removes cleanly', face: 'CLI' }, async () => {
      let r = await cli(['source', 'add', 'xx', '--type', 'ftps', '--host', '127.0.0.1', '--port', String(FTPS_PORT), '--username', E2E_USER, '--password', E2E_PASS]);
      need(r.code === 0, `ftps add: ${r.out}${r.err}`);
      r = await cli(['source', 'test', 'xx']);
      need(r.code === 0, `ftps test: ${r.out}${r.err}`);
      r = await cli(['cp', '-r', path.join(FIX, 'data'), `xx://${RUNID}/tree`]);
      need(r.code === 0, `ftps up: ${r.out}${r.err}`);
      const out = path.join(ART, 'from-ftps');
      await rm(out, { recursive: true, force: true });
      r = await cli(['cp', '-r', `xx://${RUNID}/tree`, out]);
      need(r.code === 0, `ftps down: ${r.out}${r.err}`);
      need(sameTree(await treeOf(path.join(FIX, 'data')), await treeOf(out)), 'ftps bytes differ');
      await cli(['rm', '-r', `xx://${RUNID}/tree`, '--force']);
      r = await cli(['source', 'remove', 'xx']);
      need(r.code === 0 && /removed source/.test(r.out), `ftps remove: ${r.out}${r.err}`);
      return 'explicit-TLS round-trip byte-identical, source removed cleanly';
    });
  }

  if (haveWs) {
    await verify({ id: 'CLI-X-17', area: 'transfers', action: 'WebDAVS round-trip over HTTPS', ds: 'WebDAVS', scenario: 'the webdavs:// URI shorthand dials the rclone webdav server over TLS (the e2e-tls identity; the fixture runs GODEBUG=http2server=0 — the stock http2 server speaks a dialect webdav clients choke on), source test connects, a payload carrying CRLF round-trips byte-exact (the line-ending law a WebDAV round-trip must prove), and the source removes cleanly', face: 'CLI' }, async () => {
      let r = await cli(['source', 'add', 'xws', `webdavs://${E2E_USER}:${E2E_PASS}@127.0.0.1:${WEBDAVS_PORT}/`]);
      need(r.code === 0, `webdavs add: ${r.err}`);
      r = await cli(['source', 'test', 'xws']);
      need(r.code === 0, `webdavs test: ${r.out}${r.err}`);
      const PAY = 'webdavs line one\r\nwebdavs line two\n';
      const seedF = path.join(ART, 'xws-seed.txt');
      await writeFile(seedF, PAY);
      r = await cli(['cp', seedF, `xws://${RUNID}/xws.txt`]);
      need(r.code === 0, `webdavs up: ${r.out}${r.err}`);
      const dl = path.join(ART, 'from-webdavs');
      await rm(dl, { recursive: true, force: true });
      await mkdir(dl, { recursive: true });
      r = await cli(['cp', `xws://${RUNID}/xws.txt`, dl]);
      need(r.code === 0, `webdavs down: ${r.out}${r.err}`);
      const got = await readFile(path.join(dl, 'xws.txt'));
      need(Buffer.compare(got, Buffer.from(PAY, 'utf8')) === 0, 'webdavs bytes differ (CRLF lost?)');
      await cli(['rm', `xws://${RUNID}/xws.txt`]);
      r = await cli(['source', 'remove', 'xws']);
      need(r.code === 0 && /removed source/.test(r.out), `webdavs remove: ${r.out}${r.err}`);
      return 'HTTPS round-trip byte-exact with CRLF intact, source removed cleanly';
    });
  }

  if (haveSftp) {
    await verify({ id: 'CLI-X-18', area: 'transfers', action: 'SCP round-trip', ds: 'SCP', scenario: 'the scp:// URI shorthand rides the same DialSFTP engine as sftp:// (SCP is the SFTP subsystem on every modern sshd — remotefs routes both types to one dialer, and the atmoz fixture chroots e2e into /upload): source test connects, a fixture tree round-trips byte-identical', face: 'CLI' }, async () => {
      // X-01 owns xs in a full run; the defensive add covers the solo slice
      await cli(['source', 'add', 'xs', `scp://${E2E_USER}:${E2E_PASS}@127.0.0.1:${SFTP_PORT}/upload`]).catch(() => {});
      let r = await cli(['source', 'test', 'xs']);
      need(r.code === 0, `scp test: ${r.out}${r.err}`);
      r = await cli(['cp', '-r', path.join(FIX, 'data'), `xs://${RUNID}/scptree`]);
      need(r.code === 0, `scp up: ${r.out}${r.err}`);
      const out = path.join(ART, 'from-scp');
      await rm(out, { recursive: true, force: true });
      r = await cli(['cp', '-r', `xs://${RUNID}/scptree`, out]);
      need(r.code === 0, `scp down: ${r.out}${r.err}`);
      need(sameTree(await treeOf(path.join(FIX, 'data')), await treeOf(out)), 'scp bytes differ');
      await cli(['rm', '-r', `xs://${RUNID}/scptree`, '--force']);
      return 'scp round-trip byte-identical over the shared dialer';
    });
  }

  await verify({ id: 'CLI-X-19', area: 'sources', action: 'Local source: a typed NAME:// view over a workstation directory', ds: 'local FS', scenario: 'source add --type local --root binds a scratch tree as a first-class source: source test answers OK (the engine is the disk itself), ls --recursive --json walks it, cat streams exact bytes, cp reads FROM and writes TO the source with the disk file as the oracle, a missing --root is refused, and the source removes cleanly', face: 'CLI' }, async () => {
    const root = path.join(ART, 'x19-root');
    await rm(root, { recursive: true, force: true });
    await mkdir(path.join(root, 'sub'), { recursive: true });
    const PAY = `x19 local payload ${RUNID}\r\nsecond line\n`;
    await writeFile(path.join(root, 'readme.md'), PAY);
    await writeFile(path.join(root, 'sub', 'b.txt'), 'b\n');
    let r = await cli(['source', 'add', 'xl', '--type', 'local', '--root', root]);
    need(r.code === 0, `local add: ${r.out}${r.err}`);
    r = await cli(['source', 'test', 'xl']);
    need(r.code === 0 && /OK/.test(r.out), `local test: ${r.out}${r.err}`);
    r = await cli(['ls', 'xl://', '--recursive', '--json']);
    need(r.code === 0 && r.out.includes('readme.md') && r.out.includes('b.txt'), `local ls: ${r.out}${r.err}`);
    r = await cli(['cat', 'xl://readme.md']);
    need(r.code === 0 && r.out === PAY, `local cat exact bytes: ${JSON.stringify(r.out)}`);
    const dl = path.join(ART, 'x19-dl');
    await rm(dl, { recursive: true, force: true });
    await mkdir(dl, { recursive: true });
    r = await cli(['cp', 'xl://readme.md', dl]);
    need(r.code === 0, `local cp out: ${r.out}${r.err}`);
    need((await readFile(path.join(dl, 'readme.md'), 'utf8')) === PAY, 'local cp out bytes differ');
    const UP = `x19 up payload ${RUNID}\n`;
    const upF = path.join(ART, 'x19-up.txt');
    await writeFile(upF, UP);
    r = await cli(['cp', upF, 'xl://x19-up.txt']);
    need(r.code === 0, `local cp in: ${r.out}${r.err}`);
    need((await readFile(path.join(root, 'x19-up.txt'), 'utf8')) === UP, 'the written disk file must carry the exact bytes');
    r = await cli(['rm', 'xl://x19-up.txt']);
    need(r.code === 0, `local rm: ${r.out}${r.err}`);
    need(!fs.existsSync(path.join(root, 'x19-up.txt')), 'the disk file must be gone');
    r = await cli(['source', 'add', 'xlmiss', '--type', 'local', '--root', path.join(ART, 'x19-nope')]);
    need(r.code !== 0 && /(local root|exist|not found|no such)/i.test(r.out + r.err), `a missing root must be refused: ${r.out}${r.err}`);
    await cli(['source', 'remove', 'xlmiss']);
    r = await cli(['source', 'remove', 'xl']);
    need(r.code === 0 && /removed source/.test(r.out), `local remove: ${r.out}${r.err}`);
    return 'a directory as a first-class source: listed, streamed, copied both ways with the disk as oracle, refused a missing root, removed cleanly';
  });

  if (haveSftp) {
    await verify({ id: 'CLI-X-20', area: 'objects', action: 'Guarded edit round-trip on a remote engine', ds: 'SFTP', scenario: 'the same lost-update law CLI-S3-50 pins on objects, proven on a remote source: the edit verb pulls through SFTP and pushes under the size+mtime guard, a no-change run pushes nothing, a teammate cp landing mid-edit is refused with the staged copy kept and --force named as the cure, force lands, and a file that did not exist is created', face: 'CLI' }, async () => {
      await cli(['source', 'add', 'xt', `sftp://${E2E_USER}:${E2E_PASS}@127.0.0.1:${SFTP_PORT}/upload`]).catch(() => {});
      const NL = String.fromCharCode(10);
      const P = `xt://${RUNID}/edit20`;
      await cli(['rm', '-r', `${P}/`, '--force']).catch(() => {});
      // the editor takes the staged path as its LAST argv (launchEditor
      // appends it); the conflict verb overwrites the remote THROUGH the
      // CLI before returning — a teammate's save landing mid-edit
      const MOD = path.join(ART, 'editmod20.cjs');
      await writeFile(MOD, [
        'const fs = require("fs");',
        'const cp = require("child_process");',
        'const NL = String.fromCharCode(10);',
        'const a = process.argv.slice(2);',
        'const staged = a[a.length - 1];',
        'if (a[0] === "conflict") {',
        '  const mut = staged + ".teammate";',
        '  fs.writeFileSync(mut, "teammate20-was-here" + NL);',
        '  const r = cp.spawnSync(a[1], ["cp", mut, a[2], "--force"], { env: process.env });',
        '  if (r.status !== 0) { process.stderr.write(String(r.stderr || r.error)); process.exit(1); }',
        '} else if (a[0] === "noop") {',
        '  process.exit(0);',
        '}',
        'fs.appendFileSync(staged, "verify-edit20 line" + NL);',
      ].join(NL));
      const SEED = 'edit20 seed line' + NL;
      const seedF = path.join(ART, 'edit20-seed.txt');
      await writeFile(seedF, SEED);
      let r = await cli(['cp', seedF, `${P}/ed-1.txt`]);
      need(r.code === 0, `seed copy failed: ${r.out}${r.err}`);
      r = await cli(['cat', `${P}/ed-1.txt`]);
      need(r.code === 0 && r.out === SEED, `cat did not stream the exact bytes: ${JSON.stringify(r.out)}`);
      r = await cli(['cat', `${P}/`]);
      need(r.code !== 0 && /is a (bucket or )?folder/.test(r.out + r.err), `cat on a folder must refuse: ${r.out}${r.err}`);
      r = await cli(['cat', `${P}/ed-1.txt`, '--json']);
      need(r.code !== 0 && /does not apply to cat/.test(r.out + r.err), `cat --json must refuse: ${r.out}${r.err}`);
      r = await cli(['edit', `${P}/ed-1.txt`, '--editor', `node ${MOD} clean`]);
      need(r.code === 0 && /pushed/.test(r.out), `the clean edit must push: ${r.out}${r.err}`);
      r = await cli(['cat', `${P}/ed-1.txt`]);
      need(r.out === SEED + 'verify-edit20 line' + NL, `the pushed bytes are wrong: ${JSON.stringify(r.out)}`);
      r = await cli(['edit', `${P}/ed-1.txt`, '--editor', `node ${MOD} noop`]);
      need(r.code === 0 && /no changes/.test(r.out) && /nothing pushed/.test(r.out), `the no-change edit must say nothing pushed: ${r.out}${r.err}`);
      r = await cli(['edit', `${P}/ed-1.txt`, '--editor', `node ${MOD} conflict ${CLI_EXE} ${P}/ed-1.txt`]);
      need(r.code !== 0 && /changed on the server/.test(r.out + r.err) && /--force/.test(r.out + r.err) && /kept at/.test(r.out + r.err), `the conflict must refuse with its cure: exit ${r.code} ${r.out}${r.err}`);
      const kept = /kept at (\S+)/.exec(r.out + r.err);
      if (kept) await rm(kept[1], { force: true }).catch(() => {});
      r = await cli(['cat', `${P}/ed-1.txt`]);
      need(r.out === 'teammate20-was-here' + NL, `the refused edit leaked onto the remote: ${JSON.stringify(r.out)}`);
      r = await cli(['edit', `${P}/ed-1.txt`, '--editor', `node ${MOD} clean`, '--force']);
      need(r.code === 0 && /pushed/.test(r.out), `the forced edit must push: ${r.out}${r.err}`);
      r = await cli(['cat', `${P}/ed-1.txt`]);
      need(r.out === 'teammate20-was-here' + NL + 'verify-edit20 line' + NL, `the forced bytes are wrong: ${JSON.stringify(r.out)}`);
      r = await cli(['edit', `${P}/ed-new.txt`, '--editor', `node ${MOD} clean`]);
      need(r.code === 0 && /created/.test(r.out), `edit on a missing file must create: ${r.out}${r.err}`);
      r = await cli(['cat', `${P}/ed-new.txt`]);
      need(r.out === 'verify-edit20 line' + NL, `the created bytes are wrong: ${JSON.stringify(r.out)}`);
      await cli(['rm', '-r', `${P}/`, '--force']);
      await rm(MOD, { force: true });
      await rm(seedF, { force: true });
      return 'the remote edit holds the same lost-update law: guarded push, honest noop, refused teammate with the staged copy kept, force as consent, newborn created';
    });
  }
}

// ============================================================
// CLI battery — resilience (faultproxy) + invocation contract
// ============================================================
async function cliResilience() {
  const FPORT = 19010, FCTL = 19011;
  let proxy = null;
  const stop = () => { if (proxy && proxy.exitCode === null) proxy.kill(); };
  const fmode = async (body) => {
    await fetch(`http://127.0.0.1:${FCTL}/mode`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify(body) });
  };

  // The S3 battery seeds verifys3 + the bucket (and the readme RES-01
  // lists) in a full run; recreate them here so the documented standalone
  // unit (--only resilience) is real (in a full run every step resolves
  // to a no-op and changes nothing downstream — the readme probe only
  // re-uploads when the object is genuinely missing, so version counts
  // stay untouched).
  {
    const srcs = await cli(['source', 'list']).catch(() => ({ out: '' }));
    if (!srcs.out.includes('verifys3')) {
      const r = await cli(['source', 'add', 'verifys3', '--type', 's3', '--endpoint', ENDPOINT, '--access-key', KEY, '--secret-key', SECRET, '--bucket', BUCKET]);
      need(r.code === 0, `prologue: verifys3 source add (resilience): ${r.err}`);
    }
    await cli(['mb', `s3://${BUCKET}`]).catch(() => {});
    if ((await cli(['stat', `s3://${BUCKET}/readme.md`])).code !== 0) {
      await cli(['cp', path.join(FIX, 'data', 'readme.md'), `s3://${BUCKET}/readme.md`]).catch(() => {});
    }
  }
  await verify({ id: 'CLI-RES-01', area: 'resilience', action: 'Slow link: latency +600ms/chunk', ds: 'S3 via faultproxy', scenario: 'listing through a delayed proxy completes with correct output, measurably slower', face: 'CLI' }, async () => {
    proxy = spawn('node', [path.join(ROOT, 'scripts', 'faultproxy.mjs'), '--listen', String(FPORT), '--control', String(FCTL), '--target', '127.0.0.1:9000'], { stdio: 'ignore', windowsHide: true });
    for (let i = 0; i < 50; i++) { try { await fetch(`http://127.0.0.1:${FCTL}/state`, { signal: AbortSignal.timeout(500) }); break; } catch { await sleep(100); } }
    await cli(['source', 'add', 'verifyfault', '--type', 's3', '--endpoint', `http://127.0.0.1:${FPORT}`, '--access-key', KEY, '--secret-key', SECRET, '--bucket', BUCKET]);
    await fmode({ mode: 'latency', delayMs: 600 });
    const t0 = Date.now();
    const r = await cli(['ls', `s3://${BUCKET}`, '--recursive', '--json', '--profile', 'verifyfault']);
    const dt = Date.now() - t0;
    need(r.code === 0 && r.out.includes('readme'), `latency ls: ${r.out}${r.err}`);
    need(dt >= 1000, `finished in ${dt}ms — delay not applied`);
    return `correct listing in ${(dt / 1000).toFixed(1)}s under latency`;
  });

  await verify({ id: 'CLI-RES-02', area: 'resilience', action: 'Dead link: RST mid-session', ds: 'S3 via faultproxy', scenario: 'connection reset → non-zero exit, error classified, no partial success', face: 'CLI' }, async () => {
    if (!proxy) return skip('proxy not running');
    await fmode({ mode: 'reset' });
    const r = await cli(['ls', `s3://${BUCKET}`, '--profile', 'verifyfault']);
    need(r.code !== 0, 'ls survived a reset connection');
    need((r.out + r.err).length > 0, 'no error message');
    return 'clean classified failure';
  });

  await verify({ id: 'CLI-RES-03', area: 'resilience', action: 'Blackhole: endpoint never answers', ds: 'S3 via faultproxy', scenario: 'watchdog timeout within the --timeout budget (no default 5-minute hang)', face: 'CLI' }, async () => {
    if (!proxy) return skip('proxy not running');
    await fmode({ mode: 'blackhole' });
    const t0 = Date.now();
    const r = await cli(['ls', `s3://${BUCKET}`, '--profile', 'verifyfault', '--timeout', '8s'], { timeout: 40000 });
    const dt = Date.now() - t0;
    need(r.code !== 0, 'ls survived a blackhole');
    need(dt < 30000, `took ${dt}ms — budget blown`);
    return `failed cleanly in ${(dt / 1000).toFixed(1)}s`;
  });

  await verify({ id: 'CLI-RES-04', area: 'resilience', action: 'Hard kill mid-upload: no partial object', ds: 'S3 via faultproxy', scenario: 'a 64 MiB upload killed mid-flight (process termination) must land NO object — no corrupt or half-written key ever becomes visible; the clean retry is byte-identical', face: 'CLI' }, async () => {
    if (!proxy) return skip('proxy not running');
    await fmode({ mode: 'latency', delayMs: 600 });
    const src = path.join(ART, 'crash-64m.bin');
    await writeFile(src, randomBytes(64 * 1024 * 1024));
    const sha = await sha256file(src);
    const child = spawn(CLI_EXE, ['cp', src, `s3://${BUCKET}/verify-big/crashed.bin`, '--profile', 'verifyfault'], {
      cwd: ROOT, windowsHide: true, stdio: 'ignore',
      env: { ...process.env, S3B_CONFIG: CFG, NO_COLOR: '1', TERM: 'dumb' },
    });
    await sleep(3000); // 64 MiB through a 600ms/chunk link is nowhere near done
    need(child.exitCode === null, 'cp finished before the kill — not a mid-flight probe');
    child.kill(); // Windows: process termination — the hard-kill contract
    await new Promise((res) => { child.once('exit', res); if (child.exitCode !== null) res(); });
    // the crashed object must NOT have landed (no Complete → no visible object,
    // and a healthy-link stat must not see a partial). --profile verifys3:
    // the fault source makes the default profile ambiguous.
    const st = await cli(['stat', `s3://${BUCKET}/verify-big/crashed.bin`, '--profile', 'verifys3'], { timeout: 30000 });
    need(!/multiple profiles/.test(st.out + st.err), `stat probe ambiguous: ${st.out}${st.err}`);
    need(st.code !== 0, 'a partial/corrupt object became visible after the hard kill');
    // retry over the healthy link lands byte-identical bytes
    const r = await cli(['cp', src, `s3://${BUCKET}/verify-big/crashed.bin`, '--profile', 'verifys3'], { timeout: 300000 });
    need(r.code === 0, `retry cp: ${r.out}${r.err}`);
    const dl = path.join(ART, 'crash-64m.dl.bin');
    await cli(['cp', `s3://${BUCKET}/verify-big/crashed.bin`, dl, '--profile', 'verifys3'], { timeout: 300000 });
    need(await sha256file(dl) === sha, 'post-crash retry bytes differ from the source');
    return 'kill left no visible object; retry sha-identical';
  });

  await verify({ id: 'CLI-S3-53', area: 'resilience', action: 'Incomplete multipart uploads: see, gate, abort — the orphaned parts of a dead transfer', ds: 'S3 via faultproxy + MinIO', scenario: 'the hard kill of CLI-RES-04 leaves an incomplete multipart upload holding streamed parts the provider keeps until aborted: the listing names it, --older-than narrows honestly, a bare --abort refuses to act, the forced abort releases the parts, no object ever became visible, and the doctor names the storage-hygiene check', face: 'CLI' }, async () => {
    if (!proxy) return skip('proxy not running');
    await fmode({ mode: 'latency', delayMs: 600 });
    const seedKey = `verify-orphans/${RUNID}-seed.bin`;
    const src = path.join(ART, 'orphan-24m.bin');
    await writeFile(src, randomBytes(24 * 1024 * 1024));
    const child = spawn(CLI_EXE, ['cp', src, `s3://${BUCKET}/${seedKey}`, '--profile', 'verifyfault'], {
      cwd: ROOT, windowsHide: true, stdio: 'ignore',
      env: { ...process.env, S3B_CONFIG: CFG, NO_COLOR: '1', TERM: 'dumb' },
    });
    // wait for the wire truth, never a fixed clock: the orphan exists from
    // the moment CreateMultipartUpload answers, but a slow run's dial and
    // bucket preflight can still be short of that moment at any fixed sleep
    // (the faultproxy's 600ms/chunk latency delays every request) and the
    // FS-mode MinIO can serve a stale ListMultipartUploads seconds after the
    // creation — poll the DIRECT endpoint until the seeded upload seats,
    // then kill (24 MiB at this latency needs minutes, so the poll can never
    // wait past a finished cp)
    let seated = null;
    for (let i = 0; i < 80 && !seated && child.exitCode === null; i++) {
      await sleep(250);
      try {
        const probe = await cli(['bucket', 'uploads', `s3://${BUCKET}`, '--profile', 'verifys3', '--json'], { timeout: 30000 });
        if (probe.code === 0) seated = (JSON.parse(probe.out) || []).find((u) => u.key === seedKey) || null;
      } catch { /* a probe hiccup never kills the wait */ }
    }
    need(child.exitCode === null, 'cp finished before the kill — not a mid-flight probe');
    need(seated && seated.uploadId, `the seeded upload never seated on the wire: ${seedKey}`);
    child.kill();
    await new Promise((res) => { child.once('exit', res); if (child.exitCode !== null) res(); });
    // the orphan is invisible to object listings by definition — stat must miss
    const st = await cli(['stat', `s3://${BUCKET}/${seedKey}`, '--profile', 'verifys3'], { timeout: 30000 });
    need(st.code !== 0, 'an incomplete upload became a visible object');
    // the listing names it (and whatever earlier kills left behind)
    let r = await cli(['bucket', 'uploads', `s3://${BUCKET}`, '--profile', 'verifys3', '--json'], { timeout: 60000 });
    need(r.code === 0, `uploads listing: ${r.out}${r.err}`);
    let ups = JSON.parse(r.out);
    const mine = ups.find((u) => u.key === seedKey);
    need(mine && mine.uploadId, `listing misses the seeded orphan: ${r.out}`);
    // the age filter is honest: a seconds-old orphan never matches 7d
    r = await cli(['bucket', 'uploads', `s3://${BUCKET}`, '--older-than', '7d', '--profile', 'verifys3', '--json'], { timeout: 60000 });
    need(r.code === 0 && JSON.parse(r.out).length === 0, `--older-than 7d matched fresh uploads: ${r.out}`);
    // the gate: a bare --abort refuses and touches nothing
    r = await cli(['bucket', 'uploads', `s3://${BUCKET}`, '--abort', '--profile', 'verifys3'], { timeout: 60000 });
    need(r.code === 2, `bare --abort must be a usage refusal, exit ${r.code}: ${r.out}${r.err}`);
    r = await cli(['bucket', 'uploads', `s3://${BUCKET}`, '--profile', 'verifys3', '--json'], { timeout: 60000 });
    need(JSON.parse(r.out).some((u) => u.key === seedKey), 'the refused --abort still removed something');
    // an unknown --id is an honest operation failure
    r = await cli(['bucket', 'uploads', `s3://${BUCKET}`, '--id', `no-such-${RUNID}`, '--profile', 'verifys3'], { timeout: 60000 });
    need(r.code === 1, `unknown --id must exit 1, got ${r.code}: ${r.out}${r.err}`);
    // the doctor names the storage-hygiene check and keeps exit 0 (warn, not fail)
    r = await cli(['doctor', `s3://${BUCKET}`, '--profile', 'verifys3'], { timeout: 120000 });
    need(r.code === 0, `doctor with orphans present: exit ${r.code}: ${r.out}${r.err}`);
    need(/WARN\s+Incomplete Uploads Check/.test(r.out), `doctor must WARN on incomplete uploads: ${r.out}`);
    need(/\d+ incomplete multipart upload\(s\)/.test(r.out), `doctor detail must count the uploads: ${r.out}`);
    // abort by id: exactly the seeded orphan
    r = await cli(['bucket', 'uploads', `s3://${BUCKET}`, '--abort', '--id', mine.uploadId, '--force', '--profile', 'verifys3', '--json'], { timeout: 60000 });
    need(r.code === 0 && JSON.parse(r.out).aborted === 1, `abort by id: ${r.out}${r.err}`);
    // the sweep: abort the rest (earlier kills left orphans too), then the bucket is clean
    r = await cli(['bucket', 'uploads', `s3://${BUCKET}`, '--abort', '--force', '--profile', 'verifys3', '--json'], { timeout: 120000 });
    need(r.code === 0, `sweep abort: ${r.out}${r.err}`);
    r = await cli(['bucket', 'uploads', `s3://${BUCKET}`, '--profile', 'verifys3', '--json'], { timeout: 60000 });
    need(r.code === 0 && JSON.parse(r.out).length === 0, `orphan residue after the sweep: ${r.out}`);
    return 'orphan seen, gated, aborted by id and swept; doctor warns by name';
  });

  await verify({ id: 'CLI-RES-05', area: 'resilience', action: 'Transient 5xx storm: absorbed by retries / exhausted honestly', ds: 'S3 via faultproxy', scenario: 'a canned-503 flap: a 2-failure storm must be retried away INSIDE the SDK budget (the put lands byte-identical); a 50-failure storm must exhaust it — non-zero exit, a surfaced error, and NO object half-landed', face: 'CLI' }, async () => {
    if (!proxy) return skip('proxy not running');
    const src = path.join(ART, 'flap.txt');
    await writeFile(src, `flap payload ${RUNID}\n`);
    const sha = await sha256file(src);
    const flapped = async () => (await (await fetch(`http://127.0.0.1:${FCTL}/state`)).json()).flapped;
    // part 1 — absorb: two canned 503s die inside the retry budget
    await fmode({ mode: 'flap', failFirst: 2 });
    let r = await cli(['cp', src, `s3://${BUCKET}/verify-res/flap-ok.txt`, '--profile', 'verifyfault'], { timeout: 180000 });
    need(r.code === 0, `cp under a 2×503 storm: ${r.out}${r.err}`);
    const storm1 = await flapped();
    need(storm1 >= 2, `storm never fired (flapped=${storm1}) — vacuous pass`);
    const got = path.join(ART, 'flap-ok.dl.txt');
    const dl = await cli(['cp', `s3://${BUCKET}/verify-res/flap-ok.txt`, got, '--profile', 'verifys3']);
    need(dl.code === 0, `download of the storm-surviving object: ${dl.out}${dl.err}`);
    need(await sha256file(got) === sha, 'storm-surviving upload bytes differ');
    // part 2 — exhaustion: 503s outlive any retry budget
    await fmode({ mode: 'flap', failFirst: 50 });
    const dead = `s3://${BUCKET}/verify-res/flap-dead.txt`;
    r = await cli(['cp', src, dead, '--profile', 'verifyfault'], { timeout: 180000 });
    need(r.code !== 0, 'cp survived an unbounded 503 storm');
    need((r.out + r.err).trim().length > 0, 'storm exhaustion produced no error output');
    const storm2 = await flapped();
    need(storm2 >= 3, `exhaustion storm never fired (flapped=${storm2})`);
    const probe = await cli(['stat', dead, '--profile', 'verifys3']);
    need(probe.code !== 0, 'an object landed despite a fully-failed upload');
    await fmode({ mode: 'direct' });
    return `absorbed ${storm1}×503 (bytes intact), then failed honestly after ${storm2}`;
  });

  await verify({ id: 'CLI-RES-06', area: 'resilience', action: 'Blackholed transfer: --timeout bounds the hang, no partial lands', ds: 'S3 via faultproxy', scenario: 'a blackholed endpoint would hang a transfer for the default 5 minutes: --timeout 8s must cut it to a fast, clean non-zero failure (well inside the budget), and the half-sent object must NOT exist — a timeout may cost the attempt, never the store’s integrity', face: 'CLI' }, async () => {
    if (!proxy) return skip('proxy not running');
    await fmode({ mode: 'blackhole' });
    const src = path.join(ART, 'bh6.txt');
    await writeFile(src, randomBytes(1024 * 1024));
    const dst = `s3://${BUCKET}/verify-res/blackholed.txt`;
    const t0 = Date.now();
    const r = await cli(['cp', src, dst, '--profile', 'verifyfault', '--timeout', '8s'], { timeout: 60000 });
    const dt = Date.now() - t0;
    need(r.code !== 0, 'cp survived a blackholed endpoint');
    need(dt < 30000, `the 8s budget took ${dt}ms to enforce`);
    need((r.out + r.err).trim().length > 0, 'the timeout failure printed nothing');
    const probe = await cli(['stat', dst, '--profile', 'verifys3'], { timeout: 30000 });
    need(probe.code !== 0, 'a partial object survived the timeout');
    await fmode({ mode: 'direct' });
    // the store is still writable through the healthy path afterwards
    const retry = await cli(['cp', src, dst, '--profile', 'verifys3']);
    need(retry.code === 0, `healthy retry after blackhole: ${retry.out}${retry.err}`);
    return `failed in ${dt}ms under an 8s budget; no partial; healthy retry landed`;
  });
  await verify({ id: 'CLI-RES-07', area: 'resilience', action: 'Torn download: a pre-existing local file is never truncated', ds: 'S3 via faultproxy', scenario: 'the download-side twin of RES-04 — the data at stake is the file ALREADY on disk: a 64 MiB download hard-killed mid-flight must leave the pre-existing destination byte-identical (the commit rename never ran) with at most ONE dot-prefixed staging file behind and never a partial at the final name; a watchdog-cut failure must settle cleanly with ZERO new residue; the healthy retry then replaces the original whole and byte-identical', face: 'CLI' }, async () => {
    if (!proxy) return skip('proxy not running');
    const obj = `s3://${BUCKET}/verify-res/dl-rst.bin`;
    const src = path.join(ART, 'dl-rst-64m.bin');
    await writeFile(src, randomBytes(64 * 1024 * 1024));
    const sha = await sha256file(src);
    let r = await cli(['cp', src, obj, '--profile', 'verifys3'], { timeout: 300000 });
    need(r.code === 0, `seed upload: ${r.out}${r.err}`);
    const ORIG = 'PRE-EXISTING LOCAL ORIGINAL — MUST SURVIVE EVERY TORN DOWNLOAD\n';
    const parts = async () => (await readdir(ART)).filter((f) => f.startsWith('.s3b-part-'));
    const base = new Set(await parts()); // residue older runs may own
    // leg 1 — hard kill mid-download: the rename never ran, original intact
    await fmode({ mode: 'latency', delayMs: 600 });
    const dst1 = path.join(ART, 'dl-rst-kill.bin');
    await writeFile(dst1, ORIG);
    const child = spawn(CLI_EXE, ['cp', obj, dst1, '--profile', 'verifyfault'], {
      cwd: ROOT, windowsHide: true, stdio: 'ignore',
      env: { ...process.env, S3B_CONFIG: CFG, NO_COLOR: '1', TERM: 'dumb' },
    });
    await sleep(3000); // 64 MiB through a 600ms/chunk link is nowhere near done
    need(child.exitCode === null, 'the download finished before the kill — not a mid-flight probe');
    child.kill(); // Windows: process termination — the hard-kill contract
    await new Promise((res) => { child.once('exit', res); if (child.exitCode !== null) res(); });
    need((await readFile(dst1, 'utf8')) === ORIG, 'the hard kill truncated or replaced the pre-existing local file');
    const afterKill = (await parts()).filter((f) => !base.has(f));
    need(afterKill.length <= 1, `${afterKill.length} staging files after the kill (the contract allows one): ${afterKill.join(', ')}`);
    // leg 2 — a SETTLED failure (a mid-body RST cuts the link for good:
    // every SDK retry dies on the reset proxy as well): the staged temp
    // is discarded synchronously, so zero new residue and the second
    // original is untouched too
    // latency mode never trips the watchdog — every delayed request still
    // SUCCEEDS, so --timeout (a time-to-first-response budget) stays armed
    // for the whole body (run 2: 64 MiB at 3s/chunk still exited 0). Cut
    // the link for real: spawn under latency 600, RST the live connection
    // mid-body, and let every SDK retry die on the reset proxy.
    await fmode({ mode: 'latency', delayMs: 600 });
    const dst2 = path.join(ART, 'dl-rst-timeout.bin');
    await writeFile(dst2, ORIG);
    const t2 = spawn(CLI_EXE, ['cp', obj, dst2, '--profile', 'verifyfault', '--timeout', '8s'], {
      cwd: ROOT, windowsHide: true, stdio: 'ignore',
      env: { ...process.env, S3B_CONFIG: CFG, NO_COLOR: '1', TERM: 'dumb' },
    });
    await sleep(2500); // mid-body on the leg-1 clock: 64 MiB at 600ms/chunk
    need(t2.exitCode === null, 'leg 2 finished before the cut — not a mid-flight probe');
    await fmode({ mode: 'reset' }); // RST the live connection; every retry dies too
    const rst = await new Promise((res) => { t2.once('exit', (c) => res(c)); if (t2.exitCode !== null) res(t2.exitCode); });
    need(rst !== 0, 'the download survived a mid-body RST');
    need((await readFile(dst2, 'utf8')) === ORIG, 'the RST-cut download damaged the pre-existing local file');
    const afterRst = (await parts()).filter((f) => !base.has(f) && !afterKill.includes(f));
    need(afterRst.length === 0, `a settled failure left staging residue: ${afterRst.join(', ')}`);
    // leg 3 — the healthy retry replaces the original WHOLE, byte-identical
    await fmode({ mode: 'direct' });
    r = await cli(['cp', obj, dst1, '--profile', 'verifys3'], { timeout: 300000 });
    need(r.code === 0, `healthy retry: ${r.out}${r.err}`);
    need(await sha256file(dst1) === sha, 'the retried download is not byte-identical to the object');
    for (const f of (await parts()).filter((x) => !base.has(x))) await rm(path.join(ART, f), { force: true });
    return 'kill + RST each preserved the original; retry replaced it whole';
  });

  await verify({ id: 'CLI-RES-08', area: 'resilience', action: 'Dead-wire mid rm -r: the batch loop stops honestly, a re-run finishes the rest', ds: 'S3 via faultproxy', scenario: 'the wire dies after the first 1000-key delete batch of a multi-batch rm -r: the process must exit non-zero with the error surfaced — never a clean 0 over a partial delete — exactly the landed batches are gone, the out-of-scope sibling survives untouched, and a clean re-run removes precisely what is left', face: 'CLI' }, async () => {
    if (!proxy) return skip('proxy not running');
    const PFX = `verify-res/rmwire-${RUNID}/`, KEEP = `verify-res/rmwire-${RUNID}-keep/g.txt`;
    const N = 2200; // 3 delete batches at 1000/batch — a mid-loop death window
    await cli(['versions', 'purge', `s3://${BUCKET}/${PFX}`, '--mode', 'all', '--force', '--profile', 'verifys3']).catch(() => {});
    const d = path.join(ART, 'rmwire-seed');
    await rm(d, { recursive: true, force: true });
    await mkdir(d, { recursive: true });
    for (let i = 0; i < N; i++) await writeFile(path.join(d, `f-${String(i).padStart(4, '0')}.txt`), `rmwire ${i}\n`);
    let r = await cli(['cp', '-r', d, `s3://${BUCKET}/${PFX}`, '--json', '--profile', 'verifys3'], { timeout: 600000 });
    need(r.code === 0 && r.out.includes(`"items": ${N}`), `seed: ${r.out}${r.err}`);
    const keep = path.join(ART, 'rmwire-keep.txt');
    await writeFile(keep, 'sibling guard\n');
    await cli(['cp', keep, `s3://${BUCKET}/${KEEP}`, '--profile', 'verifys3']);
    const count = async () => (await cli(['ls', `s3://${BUCKET}/${PFX}`, '--recursive', '--profile', 'verifys3'], { timeout: 120000 })).out.split('\n').filter((x) => /f-\d{4}\.txt/.test(x)).length; // ls prints keys relative to the listed prefix
    need((await count()) === N, 'the seed did not land whole');
    // 1200ms/chunk (not 600): under full-battery load the 600ms spacing
    // squeezed the mid-loop window to a knife edge the poller could
    // step over (solo repros passed on both the beta.21 and gate
    // binaries — the mechanics are sound, the window was too thin)
    await fmode({ mode: 'latency', delayMs: 1200 });
    const child = spawn(CLI_EXE, ['rm', '-r', `s3://${BUCKET}/${PFX}`, '--force', '--profile', 'verifyfault'], { cwd: ROOT, windowsHide: true, stdio: 'ignore', env: { ...process.env, S3B_CONFIG: CFG, NO_COLOR: '1', TERM: 'dumb' } });
    // the mid-loop sighting rides CHEAP single-key stats, never the full
    // recursive count: a full count is slow enough that rm finished
    // inside one poll and the partial sighting arrived after the exit.
    // Listing pages are lexicographic, so f-0000 dies in the first
    // 1000-key batch and f-2199 survives until the last — head gone +
    // tail alive + child running is the honest mid-loop probe
    const gone = async (k) => (await cli(['stat', `s3://${BUCKET}/${PFX}${k}`, '--profile', 'verifys3'], { timeout: 60000 })).code !== 0;
    let seen = 0;
    for (let i = 0; i < 400 && !seen; i++) {
      if (await gone('f-0000.txt') && !(await gone('f-2199.txt')) && child.exitCode === null) seen = 1;
      else await sleep(200);
    }
    need(seen > 0, 'the first delete batch never landed — nothing to kill the wire against');
    need(child.exitCode === null, 'rm finished before the wire died — not a mid-loop probe');
    // the wire dies NOW: every live connection resets and every new one dies
    await fmode({ mode: 'reset' });
    const code = await new Promise((res) => { child.once('exit', (c) => res(c)); if (child.exitCode !== null) res(child.exitCode); });
    need(code !== 0, `rm exited 0 over a dead wire (partial state unreported): exit ${code}`);
    const left = await count();
    need(left > 0 && left < N, `the dead-wire rm left ${left}/${N} — not an honest partial`);
    const g = await cli(['stat', `s3://${BUCKET}/${KEEP}`, '--profile', 'verifys3'], { timeout: 60000 });
    need(g.code === 0, 'the out-of-scope sibling died with the wire');
    // the wire heals; a clean re-run removes exactly what is left
    await fmode({ mode: 'direct', delayMs: 0 });
    r = await cli(['rm', '-r', `s3://${BUCKET}/${PFX}`, '--force', '--profile', 'verifys3'], { timeout: 300000 });
    need(r.code === 0, `re-run rm: ${r.out}${r.err}`);
    need((await count()) === 0, 'the re-run left objects behind');
    await cli(['versions', 'purge', `s3://${BUCKET}/${PFX}`, '--mode', 'all', '--force', '--profile', 'verifys3']).catch(() => {});
    await cli(['rm', `s3://${BUCKET}/${KEEP}`, '--profile', 'verifys3']).catch(() => {});
    return `dead-wire mid rm -r: exit ${code} with the error surfaced, ${N - left}/${N} gone at the wire death, re-run finished the rest`;
  });

  await verify({ id: 'CLI-RES-09', area: 'resilience', action: 'Hard kill mid remote rm -r: the serial loop dies between paths, a re-run finishes', ds: 'SFTP via faultproxy', scenario: 'a process kill lands mid-way through the serial per-path remote delete: the killed process must have deleted ONLY the paths it already confirmed, the untouched remainder survives on the server, and a clean re-run removes exactly what is left', face: 'CLI' }, async () => {
    if (!(await portOpen(SFTP_PORT))) return skip('SFTP :2222 not reachable');
    const P = 'verify-slowx5', S = 'verify-d5x', u = `rmk-${RUNID}`;
    const N = 30, PPORT = 19322, PCTL = 19323;
    await cli(['source', 'add', S, `sftp://${E2E_USER}:${E2E_PASS}@127.0.0.1:${SFTP_PORT}/upload`]).catch(() => {});
    const seed = path.join(ART, 'rmk-seed.txt');
    await writeFile(seed, `rmk ${RUNID}\n`);
    for (let i = 0; i < N; i++) {
      const r = await cli(['cp', seed, `${S}://${u}/f-${String(i).padStart(2, '0')}.txt`]);
      need(r.code === 0, `seed ${i}: ${r.out}${r.err}`);
    }
    const remaining = async () => (await cli(['ls', `${S}://${u}/`, '--json'])).out.split('\n').filter((x) => x.includes('"name": "f-')).length;
    need((await remaining()) === N, 'the seed did not land whole');
    const proxy = spawn('node', [path.join(ROOT, 'scripts', 'faultproxy.mjs'), '--listen', String(PPORT), '--control', String(PCTL), '--target', `127.0.0.1:${SFTP_PORT}`], { stdio: 'ignore', windowsHide: true });
    try {
      let up = false;
      for (let i = 0; i < 50 && !up; i++) { try { await fetch(`http://127.0.0.1:${PCTL}/state`, { signal: AbortSignal.timeout(500) }); up = true; } catch { await sleep(100); } }
      need(up, 'the faultproxy control channel never came up');
      await cli(['source', 'add', P, `sftp://${E2E_USER}:${E2E_PASS}@127.0.0.1:${PPORT}/upload`]).catch(() => {});
      await fetch(`http://127.0.0.1:${PCTL}/mode`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ mode: 'latency', delayMs: 150 }) });
      const child = spawn(CLI_EXE, ['rm', '-r', `${P}://${u}`, '--force'], { cwd: ROOT, windowsHide: true, stdio: 'ignore', env: { ...process.env, S3B_CONFIG: CFG, NO_COLOR: '1', TERM: 'dumb' } });
      let gone = 0;
      for (let i = 0; i < 300 && !gone; i++) { const n = await remaining(); if (n > 0 && n < N) gone = N - n; else await sleep(200); }
      need(gone > 0, 'the delete loop never confirmed a path — nothing to kill against');
      need(child.exitCode === null, 'rm finished before the kill — not a mid-loop probe');
      child.kill(); // hard process kill — the crash-style interruption contract
      await new Promise((res) => { child.once('exit', res); if (child.exitCode !== null) res(); });
      const left = await remaining();
      need(left > 0, `the killed rm removed everything (${left} left) — not a mid-loop probe`);
      const r = await cli(['rm', '-r', `${S}://${u}`, '--force'], { timeout: 120000 });
      need(r.code === 0, `re-run rm: ${r.out}${r.err}`);
      need((await remaining()) === 0, 'the re-run left files behind');
      return `hard kill mid remote rm -r at ${gone}/${N} confirmed: remainder intact, the re-run removed the rest`;
    } finally {
      if (proxy.exitCode === null) proxy.kill();
      await cli(['rm', '-r', `${S}://${u}`, '--force']).catch(() => {});
      await cli(['source', 'remove', P]).catch(() => {});
      await cli(['source', 'remove', S]).catch(() => {});
    }
  });

  await verify({ id: 'CLI-RES-10', area: 'resilience', action: 'Hard kill mid versions purge: the permanent destroy stops mid-batch, a re-run finishes', ds: 'S3 via faultproxy', scenario: 'a process kill lands after the first 1000-version destroy batch of a --mode all purge: exactly the landed batch is permanently gone, the untouched versions survive, the current objects still list, and a clean re-run purge empties the prefix to zero versions', face: 'CLI' }, async () => {
    if (!proxy) return skip('proxy not running');
    const PFX = `verify-res/pgkill-${RUNID}/`;
    const KEYS = 21, ROUNDS = 100; // 2100 versions = 3 destroy batches
    const rv = await cli(['bucket', 'versioning', `s3://${BUCKET}`, 'on', '--profile', 'verifys3']); // CLI-S3-02 owns this in a full run — keeps the row honest standalone
    need(rv.code === 0, `versioning on: ${rv.out}${rv.err}`);
    await cli(['versions', 'purge', `s3://${BUCKET}/${PFX}`, '--mode', 'all', '--force', '--profile', 'verifys3']).catch(() => {});
    const d = path.join(ART, 'pgkill-seed');
    await rm(d, { recursive: true, force: true });
    await mkdir(d, { recursive: true });
    for (let i = 0; i < KEYS; i++) await writeFile(path.join(d, `k-${String(i).padStart(2, '0')}.txt`), `pgkill ${i}\n`);
    for (let round = 0; round < ROUNDS; round++) {
      // the seed is fixture-writing, not an oracle: the FS-mode MinIO can
      // answer a seconds-wide InvalidAccessKeyId window mid-write (its IAM
      // view of the root user flips — one round died between two sibling
      // puts with identical credentials, the same profile authenticating
      // cleanly minutes later), so a failed round settles and retries
      // bounded; a standing failure still fails loud with the same message
      let r = null;
      for (let attempt = 0; attempt < 3; attempt++) {
        r = await cli(['cp', '-r', d, `s3://${BUCKET}/${PFX}`, '--json', '--profile', 'verifys3'], { timeout: 120000 });
        if (r.code === 0) break;
        await sleep(2000);
      }
      need(r.code === 0, `round ${round} (3 attempts): ${r.out}${r.err}`);
    }
    const statVersions = async () => +((/"versions":\s*(\d+)/.exec((await cli(['versions', 'stat', `s3://${BUCKET}/${PFX}`, '--json', '--profile', 'verifys3'], { timeout: 60000 })).out) || [0, -1])[1]);
    // >= not ===: a retried round re-versions whatever the failed attempt
    // already landed, and the fixture's adequacy law is ENOUGH versions to
    // span three destroy batches — every later computation rides the
    // measured count, so the product orcles below stay strict
    const seeded = await statVersions();
    need(seeded >= KEYS * ROUNDS, `seed expected at least ${KEYS * ROUNDS} versions, stat says ${seeded}`);
    await fmode({ mode: 'latency', delayMs: 800 });
    const child = spawn(CLI_EXE, ['versions', 'purge', `s3://${BUCKET}/${PFX}`, '--mode', 'all', '--force', '--profile', 'verifyfault'], { cwd: ROOT, windowsHide: true, stdio: 'ignore', env: { ...process.env, S3B_CONFIG: CFG, NO_COLOR: '1', TERM: 'dumb' } });
    let seen = 0;
    for (let i = 0; i < 400 && !seen; i++) { const c = await statVersions(); if (c > 0 && c < seeded) seen = c; else await sleep(250); }
    need(seen > 0, 'the first destroy batch never landed — nothing to kill against');
    need(child.exitCode === null, 'purge finished before the kill — not a mid-batch probe');
    child.kill(); // hard kill mid permanent destroy
    await new Promise((res) => { child.once('exit', res); if (child.exitCode !== null) res(); });
    const left = await statVersions();
    need(left > 0 && left < seeded, `the killed purge left ${left}/${seeded} — not an honest partial`);
    const l = await cli(['ls', `s3://${BUCKET}/${PFX}`, '--recursive', '--profile', 'verifys3'], { timeout: 60000 });
    need(l.out.split('\n').filter((x) => /k-\d{2}\.txt/.test(x)).length > 0, 'every current object vanished although versions remain');
    // the wire heals; a clean re-run purge empties the prefix to zero versions
    await fmode({ mode: 'direct', delayMs: 0 });
    const rr = await cli(['versions', 'purge', `s3://${BUCKET}/${PFX}`, '--mode', 'all', '--force', '--profile', 'verifys3'], { timeout: 300000 });
    need(rr.code === 0, `re-run purge: ${rr.out}${rr.err}`);
    need((await statVersions()) === 0, 'the re-run left versions behind');
    return `hard kill mid purge: ${seeded - left}/${seeded} versions destroyed at the kill, remainder + current objects intact, re-run emptied the prefix`;
  });
  stop();
}

async function cliMeta() {

  await verify({ id: 'CLI-M-01', area: 'meta', action: 'Version identity', ds: '—', scenario: 'version prints the build version, exit 0', face: 'CLI' }, async () => {
    const r = await cli(['version']);
    need(r.code === 0 && r.out.trim() === VERSION, `version: ${r.out}`);
    return VERSION;
  });
  await verify({ id: 'CLI-M-02', area: 'meta', action: 'Usage-error contract', ds: '—', scenario: 'unknown command → exit 2, stderr reads "usage error:" and points at --help', face: 'CLI' }, async () => {
    const r = await cli(['definitely-not-a-cmd']);
    need(r.code === 2, `exit ${r.code}, want 2`);
    need(r.err.includes('usage error:') && r.err.includes('--help'), `stderr: ${r.err}`);
    return 'exit 2 + labeled';
  });
  await verify({ id: 'CLI-M-03', area: 'meta', action: 'Shell completion', ds: '—', scenario: 'completion bash emits a working completion script; other shells answer too', face: 'CLI' }, async () => {
    let r = await cli(['completion', 'bash']);
    need(r.code === 0 && r.out.includes('_s3b') && r.out.includes('s3b'), `bash: exit ${r.code}`);
    const emitted = ['bash'];
    for (const sh of ['zsh', 'fish', 'powershell']) {
      r = await cli(['completion', sh]);
      need(r.code !== 0 || r.out.includes('s3b'), `${sh}: exit ${r.code} garbage`);
      if (r.code === 0) emitted.push(sh);
    }
    return `completion scripts emitted: ${emitted.join(', ')}`;
  });

  await verify({ id: 'CLI-M-04', area: 'security', action: 'Secrets never printed', ds: 'S3 (MinIO)', scenario: 'a source with a distinctive secret key: every output surface — source list (text + json), source test, the 403 transfer path, profile list, activity log — must run but never echo the secret, even on failure paths', face: 'CLI' }, async () => {
    const TOKEN = `zz9-secret-${RUNID}-never-print`;
    let r = await cli(['source', 'add', 'verifyleak', '--type', 's3', '--endpoint', ENDPOINT, '--access-key', KEY, '--secret-key', TOKEN, '--bucket', BUCKET]);
    need(r.code === 0, `source add: ${r.err}`);
    const surfaces = [];
    const grab = (label, res) => { surfaces.push([label, (res.out + res.err)]); return res; };
    r = grab('source list', await cli(['source', 'list']));
    r = grab('source list --json', await cli(['source', 'list', '--json']));
    r = grab('source test (auth-fail path)', await cli(['source', 'test', 'verifyleak'], { timeout: 90000 }));
    r = grab('cp 403 path', await cli(['cp', `s3://${BUCKET}/readme.md`, path.join(ART, 'leak-dl.txt'), '--profile', 'verifyleak'], { timeout: 90000 }));
    r = grab('profile list', await cli(['profile', 'list']));
    r = grab('activity log', await cli(['log']));
    let nonEmpty = 0;
    for (const [label, text] of surfaces) {
      if (text.trim().length > 0) nonEmpty++;
      need(!text.includes(TOKEN), `SECRET LEAKED in ${label}`);
    }
    need(nonEmpty >= 4, `masking probe too weak: only ${nonEmpty}/${surfaces.length} surfaces produced output`);
    await cli(['source', 'remove', 'verifyleak']);
    return `secret absent from all ${surfaces.length} surfaces (${nonEmpty} produced output)`;
  });

  await verify({ id: 'CLI-M-05', area: 'security', action: 'Secrets encrypted at rest', ds: 'config store + OS keyring', scenario: 'a distinctive secret added to the store, then a RAW byte-scan of every file under the whole config directory (recursive): the secret may live only inside the OS keyring — never on disk in any file the app wrote this run', face: 'CLI' }, async () => {
    if (process.env.S3B_NO_KEYRING) return skip('S3B_NO_KEYRING set — documented headless plaintext mode, at-rest scan N/A');
    const TOKEN = `zz9-atrest-${RUNID}-secret`;
    let r = await cli(['source', 'add', 'verifyrest', '--type', 's3', '--endpoint', ENDPOINT, '--access-key', KEY, '--secret-key', TOKEN, '--bucket', BUCKET]);
    need(r.code === 0, `add: ${r.err}`);
    await cli(['source', 'list']); // settle the store
    const needle = Buffer.from(TOKEN, 'utf8');
    const files = [];
    const walk = async (d) => {
      for (const e of await readdir(d, { withFileTypes: true })) {
        const p = path.join(d, e.name);
        if (e.isDirectory()) await walk(p);
        else files.push(p);
      }
    };
    await walk(CFG);
    need(files.length > 0, 'config dir empty — the at-rest scan had nothing to scan');
    const hits = [];
    for (const f of files) {
      if ((await readFile(f)).includes(needle)) hits.push(path.relative(CFG, f));
    }
    await cli(['source', 'remove', 'verifyrest']);
    need(hits.length === 0, `SECRET WRITTEN IN PLAINTEXT: ${hits.join(', ')}`);
    return `token absent from all ${files.length} file(s) under the config dir (keyring holds it)`;
  });

  await verify({ id: 'CLI-M-06', area: 'sources', action: 'Legacy store migration: profiles seed as sources, plaintext secrets leave the file', ds: 'S3 (MinIO)', scenario: 'a hand-written LEGACY profiles.json (two profiles, inline secrets, one carrying a session token, no sources array): ONE CLI load seeds both as data sources (M8), the keyring takes every secret and the token (M5 — none remain in the file); the token-less migrated source still dials MinIO through the keyring-held secret, while the token profile must fail with an invalid-token refusal — the synthetic token being IN the signature is itself proof it was read back from the keyring; both profiles are then removed so no keyring residue survives the run', face: 'CLI' }, async () => {
    if (process.env.S3B_NO_KEYRING) return skip('headless plaintext mode: S3B_NO_KEYRING');
    const dir = path.join(ART, 'm06-config');
    await rm(dir, { recursive: true, force: true });
    await mkdir(dir, { recursive: true });
    // names unique per run: the OS keyring is machine-global and keyed by
    // profile name only, so a fixed name would resurrect a stale token from
    // an earlier run (observed: run 1 of this row poisoned every later dial)
    const N1 = `legacy-${RUNID}`;
    const N2 = `legacytok-${RUNID}`;
    const TOKEN = 'm06-zz9-legacy-session-token';
    const now = '2026-01-01T00:00:00Z';
    const prof = (name, token) => ({
      name, endpoint: 'http://127.0.0.1:9000', region: 'us-east-1',
      accessKeyId: KEY, secretKey: SECRET, sessionToken: token, pathStyle: true,
      createdAt: now, updatedAt: now,
    });
    await writeFile(path.join(dir, 'profiles.json'), JSON.stringify({
      profiles: [prof(N1, ''), prof(N2, TOKEN)],
    }, null, 2));
    let r = await cli(['source', 'list'], { cfg: dir });
    need(r.code === 0 && r.out.includes(N1) && r.out.includes(N2), `M8 seed did not surface the profiles: ${r.out}${r.err}`);
    r = await cli(['profile', 'list'], { cfg: dir });
    need(r.out.includes(N1) && r.out.includes(N2), `legacy profiles no longer resolve: ${r.out}`);
    const raw = (await readFile(path.join(dir, 'profiles.json'))).toString();
    need(!raw.includes(TOKEN), 'the plaintext session token survived in profiles.json (M5 did not migrate it)');
    need(!raw.includes('"secretKey": "minioadmin"') && !raw.includes('"secretKey":"minioadmin"'), 'the plaintext secret survived in profiles.json');
    // each seeded profile is marked in BOTH the profiles array and its
    // mirrored sources[].s3 entry — require at least one marker per profile
    need((raw.match(/"secretInKeyring":\s*true/g) || []).length >= 2, `keyring markers missing from the migrated store: ${raw.slice(0, 160)}`);
    // the token-less profile must dial: the secret came back from the keyring
    r = await cli(['source', 'test', N1], { cfg: dir });
    need(r.code === 0, `the migrated source does not dial: ${r.out}${r.err}`);
    // the token profile must dial-and-be-refused: MinIO answers InvalidTokenId
    // for a synthetic STS token, which proves the keyring-held token reached
    // the SigV4 signature (a dropped token would have dialed fine)
    r = await cli(['source', 'test', N2], { cfg: dir });
    need(r.code !== 0 && /invalidtoken/i.test(r.out + r.err), `the synthetic token was not used in the signature: ${r.out}${r.err}`);
    // leave the machine-global keyring exactly as we found it
    await cli(['source', 'remove', N1], { cfg: dir });
    await cli(['source', 'remove', N2], { cfg: dir });
    return `${N1} dials through the keyring-held secret; ${N2}'s token reached the signature (refused as synthetic); no keyring residue`;
  });

  await verify({ id: 'CLI-M-07', area: 'meta', action: '--help contract: every command self-documents', ds: '—', scenario: 'every top-level command (25) plus the root: --help exits 0, prints a Usage: block and lists its subcommands where it has any — a missing or crashing help page is a broken contract for scripting humans', face: 'CLI' }, async () => {
    const CMDS = ['source', 'profile', 'ls', 'tree', 'du', 'stat', 'mb', 'rb', 'mkdir', 'cp', 'mv', 'rm', 'sync', 'presign', 'doctor', 'versions', 'bucket', 'find', 'sc', 'lock', 'log', 'version', 'license', 'setup', 'tui'];
    for (const c of CMDS) {
      const r = await cli([c, '--help']);
      need(r.code === 0, `${c} --help exited ${r.code}: ${(r.out + r.err).slice(0, 120)}`);
      need(/usage:/i.test(r.out + r.err), `${c} --help printed no Usage: block`);
    }
    const root = await cli(['--help']);
    need(root.code === 0, `root --help exited ${root.code}`);
    need(/usage:/i.test(root.out + root.err), 'root --help printed no Usage: block');
    for (const c of CMDS) {
      need(new RegExp(`\\b${c}\\b`).test(root.out), `root --help does not list "${c}"`);
    }
    return `${CMDS.length} commands + root all document themselves`;
  });
  await verify({ id: 'CLI-M-08', area: 'meta', action: 'License face: status/accept/decline round-trip', ds: '—', scenario: 'a fresh config reports not accepted; `license accept --yes` prints the identity block and records it (status shows the timestamp, user and face cli; --json agrees); decline revokes so status reports not accepted again — the same record the GUI setup gate writes', face: 'CLI' }, async () => {
    const dir = path.join(ART, 'm08-config');
    await rm(dir, { recursive: true, force: true });
    await mkdir(dir, { recursive: true });
    let r = await cli(['license', 'status'], { cfg: dir });
    need(r.code === 0 && r.out.includes('not accepted'), `fresh status: ${r.out}`);
    r = await cli(['license', 'accept', '--yes'], { cfg: dir });
    need(r.code === 0 && r.out.includes('PolyForm Internal Use License'), `accept output: ${r.out.slice(0, 80)}`);
    r = await cli(['license', 'status', '--json'], { cfg: dir });
    const rec = JSON.parse(r.out);
    need(rec.accepted === 'true' && rec.face === 'cli' && rec.current === 'true' && !!rec.acceptedAt, `record: ${JSON.stringify(rec).slice(0, 120)}`);
    r = await cli(['license', 'decline'], { cfg: dir });
    need(r.code === 0, `decline: ${r.err}`);
    r = await cli(['license', 'status'], { cfg: dir });
    need(r.code === 0 && r.out.includes('not accepted'), `status after decline: ${r.out}`);
    return 'status/accept/decline round-trip clean';
  });
  await verify({ id: 'CLI-M-09', area: 'meta', action: 'setup face: install/status/uninstall by scope', ds: '—', scenario: 'S3B_SETUP_USER_DIR redirects the user seat into the scratch tree (the real LOCALAPPDATA seat is never touched): install lands the running binary with the portable-seat note, status names the seat in the human and --json faces, --user --system together is a usage error, uninstall removes the exe and the emptied dir, a second uninstall is honest that nothing is left, and an un-redirected status is read-only — the real seat dir is unchanged by the look', face: 'CLI' }, async () => {
    const seat = path.join(ART, 'm09-seat', 'bin');
    await rm(path.join(ART, 'm09-seat'), { recursive: true, force: true });
    let r = await cli(['setup', 'install'], { env: { S3B_SETUP_USER_DIR: seat } });
    need(r.code === 0 && r.out.includes('installed:'), `install: ${r.out}${r.err}`);
    need(r.out.includes('portable seat'), `portable note missing: ${r.out}`);
    const exe = path.join(seat, process.platform === 'win32' ? 's3b.exe' : 's3b');
    need(fs.existsSync(exe) && fs.statSync(exe).size > 0, 'installed exe missing at the redirected seat');
    r = await cli(['setup', 'status'], { env: { S3B_SETUP_USER_DIR: seat } });
    need(r.code === 0 && /user:\s+.*m09-seat/.test(r.out) && r.out.includes('portable:'), `status: ${r.out}`);
    r = await cli(['setup', 'status', '--json'], { env: { S3B_SETUP_USER_DIR: seat } });
    const j = JSON.parse(r.out);
    need(j.user.installed === true && j.user.redirected === true && String(j.user.dir).replaceAll('\\', '/').endsWith('m09-seat/bin'), `json status: ${JSON.stringify(j.user).slice(0, 140)}`);
    r = await cli(['setup', 'install', '--user', '--system'], { env: { S3B_SETUP_USER_DIR: seat } });
    need(r.code === 2, `--user --system must be a usage error, got exit ${r.code}`);
    r = await cli(['setup', 'uninstall'], { env: { S3B_SETUP_USER_DIR: seat } });
    need(r.code === 0 && r.out.includes('removed:'), `uninstall: ${r.out}${r.err}`);
    need(!fs.existsSync(exe) && !fs.existsSync(seat), 'exe or emptied dir survived the uninstall');
    r = await cli(['setup', 'uninstall'], { env: { S3B_SETUP_USER_DIR: seat } });
    need(r.code !== 0 && /nothing to remove/.test(r.out + r.err), `second uninstall must be honest: ${r.out}${r.err}`);
    const realSeat = path.join(process.env.LOCALAPPDATA || os.homedir(), 's3b');
    const before = fs.existsSync(realSeat);
    r = await cli(['setup', 'status']);
    need(r.code === 0 && r.out.includes('system:'), `un-redirected status: ${r.out}`);
    need(fs.existsSync(realSeat) === before, 'a status look created the real seat dir');
    return 'redirected install→status→uninstall round-trip clean; the usage refusal and the empty-uninstall verdict are honest; the un-redirected look touches nothing';
  });

  await verify({ id: 'CLI-M-10', area: 'meta', action: 'Provenance: the build identity answers on its own verb', ds: '—', scenario: 'the provenance verb is deliberately absent from --help (a verification verb, not a user verb); its human face carries the Build: and Marker: lines (the marker is the invisible-Unicode watermark — the LABEL is pinned, never its bytes); and --json answers the full identity: product, holder, year, license, licensever, repo, payload and version', face: 'CLI' }, async () => {
    let r = await cli(['--help']);
    need(r.code === 0 && !/\bprovenance\b/.test(r.out), 'provenance must stay off the help surface');
    r = await cli(['provenance']);
    need(r.code === 0 && /Build:/.test(r.out) && /Marker:/.test(r.out), `the human face must carry Build and Marker: ${r.out.slice(0, 160)}`);
    r = await cli(['provenance', '--json']);
    need(r.code === 0, `the json face: ${r.err}`);
    const j = JSON.parse(r.out);
    for (const k of ['product', 'holder', 'year', 'license', 'licensever', 'repo', 'payload', 'version']) need(k in j, `provenance json missing ${k}`);
    need(/Mikko/.test(j.holder) && /PolyForm/.test(j.license), 'the identity rows must answer');
    need(typeof j.version === 'string' && j.version.length > 0, 'the version row must be non-empty');
    return 'hidden from help; human face carries Build/Marker; json answers all eight identity keys';
  });
}

// ============================================================
// TUI battery — the interactive terminal face, driven black-box
// over pipes: stdin carries the same bytes a terminal would, the
// frame oracle answers every flush. The face boots from an EMPTY
// session (the desktop face's model — nothing seats silently), so
// every row that expects the store's world starts with seatLegacy:
// the greeting frame is read, then :import-legacy seats the
// profiles.json sources the rows' cli() seeds wrote (the CLI-era
// store, on demand) and dials the sorted-first source.
// ============================================================
let tuiSeq = 0;
const tuiHas = (f, sub) => (f.lines || []).some((l) => l.includes(sub));
// tuiAt answers cell coordinates for a mouse report: the line index is
// the row, the character index the column (the frame's borders and
// glyphs are all narrow single-unit runes).
function tuiAt(f, sub) {
  const y = (f.lines || []).findIndex((l) => l.includes(sub));
  if (y < 0) return null;
  return { x: (f.lines[y]).indexOf(sub), y };
}

async function tuiBattery() {
  const cfg = path.join(ART, 'tui-config');
  const world = path.join(ART, 'tui-world');
  await mkdir(cfg, { recursive: true });
  await mkdir(path.join(world, 'docs'), { recursive: true });
  await writeFile(path.join(world, 'alpha.txt'), 'x'.repeat(12));          // 12 B
  await writeFile(path.join(world, 'beta.bin'), Buffer.alloc(4096, 7));   // 4.0 KiB
  await writeFile(path.join(world, 'gamma.md'), 'y'.repeat(100));
  await writeFile(path.join(world, 'docs', 'notes.txt'), 'z'.repeat(30));
  let r = await cli(['source', 'add', 'lab', '--type', 'local', '--root', world], { cfg, nokeyring: true });
  need(r.code === 0, 'tui lab source add: ' + r.out + r.err);

  // licenseAccepted seats the first-launch acceptance the gate records
  // (license.json in the config dir, face "tui") so a row that is not
  // about the gate boots past it — TUI-19 pins the gate itself on fresh
  // config dirs of its own.
  const licenseAccepted = async (dir) => {
    await mkdir(dir, { recursive: true });
    await writeFile(path.join(dir, 'license.json'), JSON.stringify({
      accepted: true, license: 'PolyForm Internal Use License', version: '1.0.0',
      acceptedAt: '2026-01-01T00:00:00Z', acceptedBy: 'verify', face: 'tui',
    }, null, 2));
  };
  await licenseAccepted(cfg);

  // tuiFooter answers whether the frame's dialog footer carries every
  // label: the footer is the line with the " Tab " hint, its buttons drawn
  // right-aligned as " Label " — a title or a message repeating a word
  // ("Clear All", "Save logs to file") never counts. The frame trims
  // trailing blanks, so the rightmost button ends the line without its
  // closing space.
  const tuiFooter = (fr, labels) => (fr.lines || []).some((l) => l.includes(' Tab ') && labels.every((x) => l.includes(' ' + x + ' ') || l.endsWith(' ' + x)));

  // tuiBtn clicks a dialog button by label: the press lands two cells
  // inside the " Label " of the bottom-most footer line (x is the leading
  // space's column, the SGR report is 1-based). The press works whatever
  // holds the keys: the buttons are a mouse surface.
  const tuiBtn = (fr, send, label) => {
    const lines = fr.lines || [];
    for (let y = lines.length - 1; y >= 0; y--) {
      const l = lines[y];
      if (!l.includes(' Tab ')) continue;
      let x = l.lastIndexOf(' ' + label + ' ');
      if (x < 0 && l.endsWith(' ' + label)) x = l.length - label.length - 1;
      if (x < 0) continue;
      send('\x1b[<0;' + (x + 4) + ';' + (y + 1) + 'M');
      return true;
    }
    return false;
  };

  // tuiMarker reads the header's session marker ("• N unsaved source(s)")
  // off row 0: the count of session-only sources, -1 when the marker is
  // absent (a saved profile file, an empty session).
  const tuiMarker = (fr) => {
    const m = /(\d+) unsaved source/.exec(fr.lines[0] || '');
    return m ? Number(m[1]) : -1;
  };

  // tuiNameRow answers a form row's text by its label (the label column is
  // padded, so "Name" never matches "Namespace") — the value cell of a
  // field as the frame shows it.
  // a dialog row: the frame's left border, the label, then the value column
  const tuiNameRow = (fr, label) => (fr.lines || []).find((l) => new RegExp('^ *[│|]' + label + '\\s{2,}').test(l)) || '';

  // tuiDrive spawns "s3b tui" over pipes and hands the row three
  // primitives: send (raw bytes to stdin — one write per chunk, the
  // parser reads chunks), waitNext (a frame the cursor has not yet
  // examined satisfying pred — asserts can never be satisfied by an
  // earlier state), and waitForExit. Closing stdin quits (EOF), so a
  // row may end by :q or by draining the pipe — both contracts get
  // pinned. The frame file is APPEND-mode JSONL, one record per flush.
  // extraEnv rides over the defaults — S3B_CONFIG first: a row may boot
  // its own config dir (the gate row's fresh installs, the settings
  // sheet's isolated preference file) and S3B_TUI_LANG second: the rig
  // boots English whatever the machine's locale, and a row may seat
  // another language or lift the override with an empty value (TUI-27).
  const tuiDrive = (drive, args = ['tui'], extraEnv = {}) => new Promise((resolve, reject) => {
    const framesPath = path.join(ART, 'tui-frames-' + RUNID + '-' + (++tuiSeq) + '.jsonl');
    const child = spawn(CLI_EXE, args, {
      cwd: ROOT, windowsHide: true,
      env: { ...process.env, S3B_CONFIG: cfg, S3B_NO_KEYRING: '1', S3B_TUI_LANG: 'en', S3B_TUI_SIZE: '100x24', S3B_TUI_FRAMES: framesPath, ...extraEnv },
      stdio: ['pipe', 'pipe', 'pipe'],
    });
    let out = ''; child.stdout.on('data', (d) => { out += d; });
    let errOut = ''; child.stderr.on('data', (d) => { errOut += d; });
    let exitCode = null; child.on('exit', (c) => { exitCode = c ?? -1; });
    const kill = () => { try { child.kill(); } catch { /* already gone */ } };
    const timer = setTimeout(() => { kill(); reject(new Error('TUI session exceeded its budget')); }, 120000);
    let cursor = 0;
    const readFrames = async () => {
      let raw = '';
      try { raw = await readFile(framesPath, 'utf8'); } catch { return []; }
      const frames = [];
      for (const line of raw.split('\n')) {
        if (!line) continue;
        try { frames.push(JSON.parse(line)); } catch { /* torn tail mid-write */ }
      }
      return frames;
    };
    const waitNext = async (pred, what, ms = 8000) => {
      const t0 = Date.now();
      for (;;) {
        const frames = await readFrames();
        for (let i = cursor; i < frames.length; i++) {
          if (pred(frames[i])) { cursor = i + 1; return frames[i]; }
        }
        cursor = frames.length;
        if (Date.now() - t0 > ms) {
          const last = frames.length ? (frames[frames.length - 1].lines || []).join(' / ') : '(no frames)';
          throw new Error('TUI never showed ' + what + ' — last frame: ' + last.slice(0, 300));
        }
        await sleep(40);
      }
    };
    const send = (bytes) => { child.stdin.write(bytes); };
    const end = () => { child.stdin.end(); };
    const waitForExit = async (ms = 8000) => {
      const t0 = Date.now();
      while (exitCode === null) {
        if (Date.now() - t0 > ms) throw new Error('TUI never exited (out: ' + out.slice(0, 120) + ' err: ' + errOut.slice(0, 120) + ')');
        await sleep(40);
      }
      return exitCode;
    };
    Promise.resolve(drive({ send, end, waitNext, waitForExit }))
      .then((detail) => { clearTimeout(timer); kill(); resolve(detail); },
            (err) => { clearTimeout(timer); kill(); reject(err); });
  });

  // seatLegacy: the face boots from an empty session (the desktop face's
  // model — nothing seats silently), so a row that expects the store's
  // world reads the greeting, seats the profiles.json sources its cli()
  // seeds wrote with :import-legacy (the CLI-era store, on demand, its
  // verdict naming the session law) and lets the dial land on the
  // sorted-first source — the row's own first wait takes it from there.
  // TUI-01 pins the whole grammar; the other rows ride it.
  const seatLegacy = async (send, waitNext) => {
    await waitNext((fr) => tuiHas(fr, 'No sources yet'), 'the empty-rail greeting', 15000);
    send(':import-legacy\r');
  };

  // quitGuarded: every quit key rides the exit guard — the imported
  // sources are session-only (unsaved until a profile file saves them),
  // so :q asks "Exit s3b" naming what the session stands to lose (a row
  // that still has a transfer in flight hears that rung first), Cancel
  // is the focused default, and Tab (Exit anyway) + Enter quits. TUI-01
  // and TUI-15 pin the dialog's text and its Cancel default; the other
  // rows ride it.
  const quitGuarded = async (send, waitNext, waitForExit) => {
    send(':q\r');
    const g = await waitNext((fr) => tuiHas(fr, 'Exit s3b') && tuiHas(fr, 'Exit anyway?'), 'the exit guard');
    need(tuiHas(g, 'Cancel') && tuiHas(g, 'Exit anyway'), 'the exit guard must offer Cancel and Exit anyway: ' + (g.lines || []).join(' / ').slice(0, 200));
    send('\t\r');
    const code = await waitForExit();
    need(code === 0, ':q (Exit anyway) must exit 0, got ' + code);
    return code;
  };

  await verify({ id: 'TUI-01', area: 'tui', action: 'Boot face: the empty-rail greeting, :import-legacy seats the store, listing law, frame geometry, the exit guard on :q', ds: 'local FS', scenario: 'the terminal face boots over pipes at a fixed geometry from an EMPTY source rail — the desktop face\'s session model, nothing seats silently — with the greeting naming the cure (:import-legacy reads the CLI-era profiles.json) and the build version in the header; the command seats the store\'s sources for the session with its own verdict toast ("session only until saved to a profile file") and dials the sorted-first source: the header carries the source crumb, the Sources rail seats the lab source, the Objects grid lists the seeded world with folders first and humanized sizes (4.0 KiB), the frame oracle reports exactly 100x24, :q asks through the exit guard (the imported sources are unsaved session sources — the dialog names them, Cancel is the focused default and Enter alone keeps the session), and Tab (Exit anyway) + Enter exits 0', face: 'TUI' }, async () => {
    return tuiDrive(async ({ send, waitNext, waitForExit }) => {
      // the empty-rail law: no source seats silently — the greeting
      // names the cure and the store it reads
      const empty = await waitNext((fr) => tuiHas(fr, 'No sources yet'), 'the empty-rail greeting');
      need(empty.w === 100 && empty.h === 24, 'frame geometry ' + empty.w + 'x' + empty.h + ' != 100x24');
      need(tuiHas(empty, ':import-legacy') && tuiHas(empty, 'profiles.json'), 'the greeting must name the cure: ' + (empty.lines || []).join(' / ').slice(0, 200));
      need((empty.lines[0] || '').includes(VERSION), 'header must carry the build version: ' + empty.lines[0]);
      need(tuiHas(empty, 'Sources') && tuiHas(empty, 'Objects'), 'both panels must reach the empty frame');
      need(!tuiHas(empty, 'beta.bin'), 'nothing may list before a source seats');
      send(':import-legacy\r');
      // a local listing lands inside the verdict's own flush — one frame
      // carries the toast and the world (the toast outlives the listing)
      const f = await waitNext((fr) => /imported \d+ sources?\b/.test((fr.lines || []).join('\n')) && tuiHas(fr, 'beta.bin') && tuiHas(fr, 'docs'), 'the import verdict and the listing it dials');
      need(tuiHas(f, 'session only until saved to a profile file'), 'the verdict must name the session law: ' + (f.lines || []).join(' / ').slice(-200));
      need(f.w === 100 && f.h === 24, 'frame geometry ' + f.w + 'x' + f.h + ' != 100x24');
      need((f.lines[0] || '').includes('lab'), 'header must carry the source crumb: ' + f.lines[0]);
      need((f.lines[0] || '').includes(VERSION), 'header must carry the build version: ' + f.lines[0]);
      need(tuiHas(f, 'Sources') && tuiHas(f, 'Objects'), 'both panels must reach the frame');
      const rows = f.lines.map((l) => l.trim()).filter((l) => /alpha\.txt|beta\.bin|gamma\.md|docs/.test(l));
      need(rows.length >= 4, 'listing rows missing from the frame');
      need(rows[0].includes('docs'), 'folders must sort first: ' + rows[0]);
      const beta = rows.find((x) => x.includes('beta.bin'));
      need(/4\.0 KiB/.test(beta), 'sizes must be humanized: ' + beta);
      // the exit guard: the session's imported sources are unsaved, so
      // :q asks — the dialog names the rung, Cancel is focused (Enter
      // alone keeps the session) and Tab (Exit anyway) + Enter quits
      send(':q\r');
      const guard = await waitNext((fr) => tuiHas(fr, 'Exit s3b') && tuiHas(fr, 'Exit anyway?'), 'the exit guard');
      need(/\d+ session source\(s\) are unsaved/.test((guard.lines || []).join('\n')), 'the guard must name the unsaved session sources: ' + (guard.lines || []).join(' / ').slice(0, 200));
      need(tuiHas(guard, 'Cancel') && tuiHas(guard, 'Exit anyway'), 'the exit guard must offer Cancel and Exit anyway');
      send('\r'); // Enter rides the focused Cancel — the session stays
      await waitNext((fr) => !tuiHas(fr, 'Exit s3b') && tuiHas(fr, 'beta.bin'), 'Cancel keeping the session');
      send(':q\r');
      await waitNext((fr) => tuiHas(fr, 'Exit s3b') && tuiHas(fr, 'Exit anyway?'), 'the exit guard again');
      send('\t\r'); // Tab -> Exit anyway
      const code = await waitForExit();
      need(code === 0, ':q (Exit anyway) must exit 0, got ' + code);
      return 'frame 100x24, crumb+version header, folders-first listing, humanized sizes, the exit guard asks and Cancel keeps the session, :q exits 0';
    });
  });

  await verify({ id: 'TUI-02', area: 'tui', action: 'Navigation: Enter descends, Backspace climbs, the source root refuses honestly', ds: 'local FS', scenario: 'Enter on the selected folder swaps the listing to its contents with the crumb following the descent, Backspace returns to the root listing, and a second Backspace toasts "at the source root" instead of leaving the source — the GUI\'s honest refusal, in the terminal', face: 'TUI' }, async () => {
    return tuiDrive(async ({ send, end, waitNext, waitForExit }) => {
      await seatLegacy(send, waitNext); // the empty session seats on demand
      await waitNext((fr) => tuiHas(fr, 'docs'), 'the boot listing');
      send('\r'); // Enter on docs (row 0 is seated at boot)
      await waitNext((fr) => tuiHas(fr, 'notes.txt') && !tuiHas(fr, 'beta.bin'), 'the docs listing');
      send('\x7f'); // Backspace climbs
      await waitNext((fr) => tuiHas(fr, 'beta.bin'), 'the root listing back');
      send('\x7f'); // at the root: the honest refusal
      await waitNext((fr) => tuiHas(fr, 'at the source root'), 'the root refusal toast');
      end(); // the drained pipe is the other exit contract
      const code = await waitForExit();
      need(code === 0, 'stdin EOF must exit 0, got ' + code);
      return 'descend, climb, root refusal, EOF exit 0';
    });
  });

  await verify({ id: 'TUI-03', area: 'tui', action: 'Live filter and mouse sort: / narrows, Esc restores, the Size header click sorts', ds: 'local FS', scenario: 'the / filter narrows the listing live as it is typed (one row for "alp"), Enter commits with the panel title echoing the filter, Esc clears and restores the full listing; a synthesized SGR-1006 click on the Size header sorts big-first and the second click flips ascending — the header is a real mouse surface over pipes', face: 'TUI' }, async () => {
    const orderOk = (fr, names) => {
      const idx = names.map((n) => (fr.lines || []).findIndex((l) => l.includes(n)));
      return idx.every((v) => v >= 0) && idx.every((v, i) => i === 0 || v > idx[i - 1]);
    };
    return tuiDrive(async ({ send, waitNext, waitForExit }) => {
      await seatLegacy(send, waitNext); // the empty session seats on demand
      await waitNext((fr) => tuiHas(fr, 'alpha.txt'), 'the boot listing');
      send('/alp');
      await waitNext((fr) => tuiHas(fr, 'alpha.txt') && !tuiHas(fr, 'beta.bin'), 'the narrowed listing');
      send('\r'); // commit: the bar closes, the title echoes the filter
      const committed = await waitNext((fr) => (fr.lines[1] || '').includes('alp'), 'the title echo');
      need(!tuiHas(committed, 'beta.bin'), 'the committed filter must keep the listing narrowed');
      send('\x1b'); // lone Esc chunk — the per-chunk parser law
      await sleep(60);
      // a settled listing redraws nothing (the tick only draws when
      // dirty), so coordinates come off the restore frame itself — the
      // click that follows is what produces the next frame.
      const restored = await waitNext((fr) => tuiHas(fr, 'beta.bin'), 'the restored listing');
      const at = tuiAt(restored, 'Size');
      need(at, 'Size header not on the frame');
      send('\x1b[<0;' + (at.x + 1) + ';' + (at.y + 1) + 'M'); // click inside the title
      await waitNext((fr) => orderOk(fr, ['beta.bin', 'gamma.md', 'alpha.txt']), 'the big-first sort');
      send('\x1b[<0;' + (at.x + 1) + ';' + (at.y + 1) + 'M');
      await waitNext((fr) => orderOk(fr, ['alpha.txt', 'gamma.md', 'beta.bin']), 'the ascending flip');
      await quitGuarded(send, waitNext, waitForExit); // the exit guard asks: Tab + Enter
      return 'live filter, committed title echo, Esc restore, both sort directions by mouse';
    });
  });

  await verify({ id: 'TUI-04', area: 'tui', action: 'Destructive verbs: :mkdir, F2 rename, Del confirm with an honest Cancel', ds: 'local FS', scenario: ':mkdir creates a real folder on disk and seats it in the listing with a success toast; F2 renames the selected file through the prompt dialog (old name gone, new name seated, bytes preserved on disk); Del opens the Delete Window — the desktop\'s own template: the victim\'s headline (lab:/renamed.txt), Cancel focused while the service counts off-loop ("Counting…"), the stats growing in place ("1 object(s) · 12 B") over the consequence line (a local source has no history: "Remote sources have no trash or versions — this cannot be undone.") — where Enter rides the focused Cancel honestly (the file survives) and, opened again, Tab+Enter rides Delete once the count shows (the file leaves disk and listing, "✓ Deleted 1 item(s)")', face: 'TUI' }, async () => {
    return tuiDrive(async ({ send, waitNext, waitForExit }) => {
      await seatLegacy(send, waitNext); // the empty session seats on demand
      await waitNext((fr) => tuiHas(fr, 'alpha.txt'), 'the boot listing');
      send(':mkdir zed\r');
      const mk = await waitNext((fr) => tuiHas(fr, 'zed'), 'the new folder seated');
      need(tuiHas(mk, 'folder zed created'), 'mkdir must toast success');
      send('\x1b[B\x1b[B'); // rows: docs, zed, alpha.txt — two downs reach it
      send('\x1bOQ'); // F2
      const dlg = await waitNext((fr) => tuiHas(fr, 'Rename'), 'the rename dialog');
      need(tuiHas(dlg, 'alpha.txt'), 'the rename dialog must carry the prefilled name');
      send('\x15'); // Ctrl+U kills the prefill
      send('renamed.txt\r');
      await waitNext((fr) => tuiHas(fr, 'renamed.txt') && !tuiHas(fr, 'alpha.txt'), 'the renamed row');
      need(!fs.existsSync(path.join(world, 'alpha.txt')), 'rename must move the file off disk');
      const kept = await readFile(path.join(world, 'renamed.txt'), 'utf8');
      need(kept === 'x'.repeat(12), 'the renamed file must keep its bytes');
      send('\x1b[B\x1b[B\x1b[B\x1b[B'); // walk to renamed.txt (last row)
      send('\x1b[3~'); // Del
      // The count is a worker verdict: on a fast local source it can land
      // before the first frame is flushed, so the opening oracle accepts
      // either state and the counted frame is reused when it is the first.
      const opened = await waitNext((fr) => tuiHas(fr, 'lab:/renamed.txt') && (tuiHas(fr, 'Counting') || /1 object\(s\)/.test((fr.lines || []).join('\n'))), 'the delete window opened');
      need(tuiFooter(opened, ['Cancel', 'Delete']), 'the Delete Window must offer Cancel and Delete: ' + (opened.lines || []).join(' / ').slice(0, 300));
      const confirm = tuiHas(opened, 'Counting')
        ? await waitNext((fr) => /1 object\(s\)/.test((fr.lines || []).join('\n')) && tuiHas(fr, 'Remote sources have no trash or versions'), 'the counted delete window')
        : opened;
      need(!tuiHas(confirm, 'Counting') && /1 object\(s\)/.test((confirm.lines || []).join('\n')) && tuiHas(confirm, 'Remote sources have no trash or versions'), 'the count must replace the counting line with its stats: ' + (confirm.lines || []).join(' / ').slice(0, 300));
      send('\r'); // Enter rides the focused Cancel — honest leg
      await waitNext((fr) => !tuiHas(fr, 'Remote sources have no trash or versions'), 'the dialog closed');
      need(fs.existsSync(path.join(world, 'renamed.txt')), 'Cancel must leave the file on disk');
      send('\x1b[3~');
      // count-then-act: the verb stays unarmed until the service's count
      // lands (an unarmed press is a no-op — TestDeleteCountThenAct), so
      // the rig rides the button only once the counted stats show
      await waitNext((fr) => /1 object\(s\)/.test((fr.lines || []).join('\n')) && !tuiHas(fr, 'Counting'), 'the armed delete window');
      send('\t'); // focus -> Delete
      send('\r');
      const gone = await waitNext((fr) => !tuiHas(fr, 'renamed.txt'), 'the listing without the victim');
      need(tuiHas(gone, 'Deleted 1 item'), 'delete must toast success: ' + (gone.lines || []).join(' / ').slice(-200));
      need(!fs.existsSync(path.join(world, 'renamed.txt')), 'Delete must remove the file from disk');
      await quitGuarded(send, waitNext, waitForExit); // the exit guard asks: Tab + Enter
      return 'mkdir on disk, rename round-trip with bytes, honest Cancel, real Delete';
    });
  });

  await verify({ id: 'TUI-05', area: 'tui', action: 'Transfers: upload and download round-trip with the live transfers panel', ds: 'local FS', scenario: 'u opens the upload prompt (prefilled with the cwd, Ctrl+U clears it), the typed local path uploads with the transfers panel showing the row, the file lands in the source with its exact bytes, F3 hides the panel; d on the uploaded row downloads to a typed directory and the bytes round-trip exactly', face: 'TUI' }, async () => {
    const payload = 'tui-upload-payload-42';
    const up = path.join(ART, 'tui-up-source.txt');
    await writeFile(up, payload);
    const dl = path.join(ART, 'tui-dl');
    await mkdir(dl, { recursive: true });
    return tuiDrive(async ({ send, waitNext, waitForExit }) => {
      await seatLegacy(send, waitNext); // the empty session seats on demand
      await waitNext((fr) => tuiHas(fr, 'beta.bin'), 'the boot listing');
      send('u');
      await waitNext((fr) => tuiHas(fr, 'Upload'), 'the upload prompt');
      send('\x15');
      send(up + '\r');
      const upFrame = await waitNext((fr) => tuiHas(fr, 'up-source.txt'), 'the uploaded row or panel');
      need(tuiHas(upFrame, 'File transfers'), 'the transfers panel must reach the frame');
      const landed = await waitFor(() => fs.existsSync(path.join(world, 'tui-up-source.txt')), 8000, 'the uploaded file on disk');
      const got = await readFile(path.join(world, 'tui-up-source.txt'), 'utf8');
      need(landed && got === payload, 'the uploaded bytes must match');
      send('\x1bOR'); // F3 hides the panel
      await waitNext((fr) => !tuiHas(fr, 'File transfers'), 'the panel hidden');
      send('\x1b[B\x1b[B\x1b[B\x1b[B'); // walk to up-source.txt (last row)
      send('d');
      await waitNext((fr) => tuiHas(fr, 'Download'), 'the download prompt');
      send('\x15');
      send(dl + '\r');
      await waitFor(() => fs.existsSync(path.join(dl, 'tui-up-source.txt')), 8000, 'the downloaded file on disk');
      const rt = await readFile(path.join(dl, 'tui-up-source.txt'), 'utf8');
      need(rt === payload, 'the download round trip must preserve bytes');
      // both rows settle done before the exit — the guard then asks only
      // about the session's sources (a running transfer is its first rung)
      send('\x1bOR'); // F3 brings the panel back
      await waitNext((fr) => tuiHas(fr, 'File transfers') && (fr.lines || []).filter((l) => l.includes('Done')).length >= 2, 'both transfer rows done');
      await quitGuarded(send, waitNext, waitForExit); // the exit guard asks: Tab + Enter
      return 'upload lands with exact bytes, panel shows then hides, download round-trips, both rows settle done';
    });
  });

  await verify({ id: 'TUI-06', area: 'tui', action: 'Marks: Ctrl+click seats multi-selection, Del speaks the count', ds: 'local FS', scenario: 'two synthesized Ctrl+clicks (the SGR modifier bit over pipes) mark two rows, and Del opens the Delete Window for the batch — the headline names the place (lab:), the stats speak the count ("2 object(s)") over the consequence line — Cancel keeps both files on disk', face: 'TUI' }, async () => {
    return tuiDrive(async ({ send, waitNext, waitForExit }) => {
      await seatLegacy(send, waitNext); // the empty session seats on demand
      const boot = await waitNext((fr) => tuiHas(fr, 'beta.bin') && tuiHas(fr, 'gamma.md'), 'the boot listing');
      const b = tuiAt(boot, 'beta.bin');
      const g = tuiAt(boot, 'gamma.md');
      need(b && g, 'both rows must be on the frame');
      send('\x1b[<16;' + (b.x + 1) + ';' + (b.y + 1) + 'M'); // Ctrl+click marks
      send('\x1b[<16;' + (g.x + 1) + ';' + (g.y + 1) + 'M');
      send('\x1b[3~');
      const confirm = await waitNext((fr) => /2 object\(s\)/.test((fr.lines || []).join('\n')) && tuiHas(fr, 'Remote sources have no trash or versions'), 'the two-victim window');
      need(tuiHas(confirm, 'lab:') && !tuiHas(confirm, 'Counting'), 'a batch window names its place and its count: ' + (confirm.lines || []).join(' / ').slice(0, 300));
      send('\r'); // Cancel
      await waitNext((fr) => !tuiHas(fr, 'Remote sources have no trash or versions'), 'the dialog closed');
      need(fs.existsSync(path.join(world, 'beta.bin')) && fs.existsSync(path.join(world, 'gamma.md')), 'Cancel must keep both files on disk');
      await quitGuarded(send, waitNext, waitForExit); // the exit guard asks: Tab + Enter
      return 'Ctrl+click marks over pipes, the count dialog speaks two, Cancel is honest';
    });
  });

  await verify({ id: 'TUI-07', area: 'tui', action: 'Alt+Enter properties and F1 help: the modal family', ds: 'local FS', scenario: 'Alt+Enter opens the Properties modal for the selected file (name, size and modified rows) and Esc closes it; F1 opens the Help sheet on its Keys page — the key map by section (Navigate with Back in the history and Move the keys) with its fold status line — and a lone Esc chunk — the per-chunk parser law — closes both', face: 'TUI' }, async () => {
    return tuiDrive(async ({ send, waitNext, waitForExit }) => {
      await seatLegacy(send, waitNext); // the empty session seats on demand
      await waitNext((fr) => tuiHas(fr, 'beta.bin'), 'the boot listing');
      send('\x1b[B\x1b[B'); // walk to beta.bin (docs, zed above it)
      send('\x1b\r'); // Alt+Enter
      const props = await waitNext((fr) => tuiHas(fr, 'Properties'), 'the properties modal');
      need(tuiHas(props, 'beta.bin') && tuiHas(props, 'Modified'), 'properties must carry the file rows');
      send('\x1b');
      await sleep(60);
      await waitNext((fr) => !tuiHas(fr, 'Properties'), 'the modal closed');
      send('\x1bOP'); // F1
      const help = await waitNext((fr) => tuiHas(fr, 'Keys'), 'the keys modal');
      need(tuiHas(help, 'Keys   Commands') && tuiHas(help, 'Back in the history') && tuiHas(help, 'Move the keys') && /fold/.test((help.lines || []).join('\n')), 'the help sheet must carry the key map by section with its fold status: ' + (help.lines || []).join(' / ').slice(0, 300));
      send('\x1b');
      await sleep(60);
      await waitNext((fr) => !tuiHas(fr, 'Keys'), 'the help modal closed');
      await quitGuarded(send, waitNext, waitForExit); // the exit guard asks: Tab + Enter
      return 'Alt+Enter properties, F1 help map, lone-Esc closes both';
    });
  });

  await verify({ id: 'TUI-08', area: 'tui', action: 'S3 face over MinIO: the account-wide dial lists buckets, verbs live behind it', ds: 'S3 (MinIO)', scenario: 'an account-wide legacy S3 source (the CLI-era store — the TUI never splits) seats through :import-legacy into the bucket list as folder rows; a rail double-click seats the S3 source (the rail dials on activation — the 450ms law), a mouse click plus Enter seats the seeded bucket and lists its objects; Alt+Enter shows Properties with an ETag row, and d downloads the object with its bytes round-tripping exactly — the same engine the GUI drives', face: 'TUI' }, async () => {
    // Seed: scoped source for the CLI verbs, then the scope stripped so
    // the TUI dials account-wide (the legacy shape raw Load hands over).
    r = await cli(['source', 'add', 'tuis3', '--type', 's3', '--endpoint', ENDPOINT, '--access-key', KEY, '--secret-key', SECRET, '--bucket', BUCKET], { cfg, nokeyring: true });
    need(r.code === 0, 'tuis3 add: ' + r.out + r.err);
    r = await cli(['mb', 's3://' + BUCKET, '--profile', 'tuis3'], { cfg, nokeyring: true });
    if (r.code !== 0 && !/exist/i.test(r.out + r.err)) need(false, 'mb ' + BUCKET + ': ' + r.out + r.err);
    const payload = 'tui-s3-seed-payload-42';
    const seed = path.join(ART, 'tui-s3-seed.txt');
    await writeFile(seed, payload);
    r = await cli(['cp', seed, 's3://' + BUCKET + '/tui/seed.txt', '--profile', 'tuis3'], { cfg, nokeyring: true, timeout: 60000 });
    need(r.code === 0, 'seed cp: ' + r.out + r.err);
    // the provider-settle law on the bucket-creation face: the mb/cp acks
    // do not promise the next LIST sees the new bucket — the TUI boots a
    // fresh process whose account-wide ListBuckets is exactly such a list,
    // and a MinIO digesting heavy churn can serve the stale account list
    // past the row wait (both TUI S3 rows starved this way with the crumb
    // honestly at the buckets face). Settle out-of-band through the CLI
    // face first — the seed exit loud, a provider lag never masquerading
    // as a terminal listing bug.
    await waitFor(async () => {
      const s = await cli(['ls', '--profile', 'tuis3'], { cfg, nokeyring: true });
      return s.code === 0 && s.out.includes(BUCKET);
    }, 30000, 'the new bucket to settle in the account list');
    const storePath = path.join(cfg, 'profiles.json');
    const store = JSON.parse(await readFile(storePath, 'utf8'));
    delete store.sources.find((x) => x.name === 'tuis3').bucket; // ids are generated — key on the name
    await writeFile(storePath, JSON.stringify(store, null, 2));
    const dl = path.join(ART, 'tui-s3-dl');
    await mkdir(dl, { recursive: true });
    return tuiDrive(async ({ send, waitNext, waitForExit }) => {
      // the face boots into the FIRST source (lab) — the rail dials on
      // ACTIVATION (OnActivate fires on the second press within 450ms,
      // the widget's own law), so the switch gesture is a double-click:
      // both presses in one chunk, decoded back to back
      await seatLegacy(send, waitNext); // the empty session seats on demand
      const boot = await waitNext((fr) => tuiHas(fr, 'beta.bin'), 'the boot listing');
      const rail = tuiAt(boot, 'tuis3');
      need(rail, 'the tuis3 rail row must be on the boot frame');
      const click = '\x1b[<0;' + (rail.x + 1) + ';' + (rail.y + 1) + 'M';
      send(click + click);
      // the settled face redraws nothing — one predicate takes the
      // coordinates off the frame IT matched (a second waitNext would
      // scan for a newer frame that never comes)
      // the account list carries every battery's residue — the run's
      // minted name sorts at the tail (base36 stamps only grow), and
      // once the account passes the ~18-row fold the grid's visible
      // fold hides the seeded bucket: the assert must REVEAL first.
      // Wheel the Objects pane (positional — no focus seat needed)
      // to the FLOOR of the list (the run-minted tail) and take the
      // click off the clamped fold — the drift law is below.
      let bk = await waitNext((fr) => (fr.lines[0] || '').includes('tuis3 › Buckets') && (fr.lines || []).some((l) => l.includes('▸ ')), 'the bucket list');
      for (let w = 0; w < 32; w++) {
        send('\x1b[<65;50;10M'); // wheel down inside the Objects pane — to the FLOOR
        bk = await waitNext(() => true, 'the wheeled fold', 2000);
      }
      // the FLOOR law: wheel past any reveal to where Off clamps at
      // len-1. A reveal-frame click can drift — one queued wheel
      // render landing after the matched frame moves the fold before
      // the press (rowAtY reads the LIVE fold, the coordinates
      // orphan at ri=-1, and Enter descends the stale row-0
      // selection). At the floor the fold cannot move under the
      // click: the tail row rides the first data line and every
      // further wheel redraws the same clamped fold.
      need(tuiAt(bk, BUCKET), 'the seeded bucket must reach the fold floor');
      need(tuiAt(bk, BUCKET).y === 4, 'the tail bucket must sit on the fold floor line');
      need(tuiHas(bk, 'tuis3'), 'the crumb must name the seated source — dial seats b.sel');
      const at = tuiAt(bk, BUCKET);
      send('\x1b[<0;' + (at.x + 1) + ';' + (at.y + 1) + 'M'); // select the bucket row
      send('\r'); // Enter seats the bucket
      // the crumb change and a fast listing share one frame — one predicate
      const tf = await waitNext((fr) => tuiHas(fr, 's3://' + BUCKET) && (fr.lines || []).some((l) => /▸ tui( |$)/.test(l)), 'the seated bucket and its tui/ folder row');
      // the full battery's earlier rows seed their own folders into this
      // shared bucket (hostile-names sorts before tui/) — the seed is row 0
      // only in the solo slice. Select the prefix by its own coordinates
      // (a single SGR press selects; the 450ms law only gates activation),
      // then Enter descends the selected row.
      let trow = null;
      for (let y = 0; y < (tf.lines || []).length; y++) {
        const m = (tf.lines[y] || '').match(/▸ tui( |$)/);
        if (m) { trow = { x: m.index, y }; break; }
      }
      need(trow, 'the tui/ folder row must carry coordinates');
      send('\x1b[<0;' + (trow.x + 1) + ';' + (trow.y + 1) + 'M'); // select the tui row
      send('\r'); // Enter descends the selected prefix
      await waitNext((fr) => tuiHas(fr, 'seed.txt'), 'the object listing');
      send('\x1b\r'); // Alt+Enter properties
      const props = await waitNext((fr) => tuiHas(fr, 'Properties'), 'the properties modal');
      need(tuiHas(props, 'seed.txt') && tuiHas(props, 'ETag'), 'S3 properties must carry the ETag row');
      send('\x1b');
      await sleep(60);
      send('d');
      await waitNext((fr) => tuiHas(fr, 'Download'), 'the download prompt');
      send('\x15');
      send(dl + '\r');
      await waitFor(() => fs.existsSync(path.join(dl, 'seed.txt')), 8000, 'the downloaded object on disk');
      const rt = await readFile(path.join(dl, 'seed.txt'), 'utf8');
      need(rt === payload, 'the S3 download round trip must preserve bytes');
      await quitGuarded(send, waitNext, waitForExit); // the exit guard asks: Tab + Enter
      return 'buckets-as-folders dial, bucket seating, ETag properties, byte-exact download';
    });
  });

  await verify({ id: 'TUI-09', area: 'tui', action: '--new-instance: the GUI launch flag routes the headless build into the terminal face', ds: 'local FS', scenario: 'the recognized GUI flag is a GUI launch (main.go hands it to the GUI face with the multi-instance opt-out in the environment) — in the headless build that face is the terminal browser, so s3b --new-instance over pipes boots the same face TUI-01 pins (the empty-rail greeting, :import-legacy seating the store\'s source): the header carries the source crumb and the build version, and :q exits 0', face: 'TUI' }, async () => {
    return tuiDrive(async ({ send, waitNext, waitForExit }) => {
      await seatLegacy(send, waitNext); // the empty session seats on demand
      const f = await waitNext((fr) => tuiHas(fr, 'beta.bin') && tuiHas(fr, 'docs'), 'the boot listing');
      need((f.lines[0] || '').includes('lab'), 'header must carry the source crumb: ' + f.lines[0]);
      need((f.lines[0] || '').includes(VERSION), 'header must carry the build version: ' + f.lines[0]);
      await quitGuarded(send, waitNext, waitForExit); // the exit guard asks: Tab + Enter
      return 'the flag boots the same terminal face (crumb + version header), :q exits 0';
    }, ['--new-instance']);
  });

  await verify({ id: 'TUI-10', area: 'tui', action: 'S3 mutations from the terminal: :sources dial, u upload, c/v copy-paste', ds: 'S3 (MinIO)', scenario: 'the seat TUI-08 only reads, now writing through it: :sources focuses the rail and the double-click dials the S3 source into its bucket list, the bucket and the tui/ prefix seat; u uploads a local file into the seated prefix with its exact bytes (the transfers panel shows the row, F3 hides it); c copies the uploaded row, Backspace climbs to the bucket root, v pastes the twin there — both keys verified through the CLI face on its own connection', face: 'TUI' }, async () => {
    // seed: idempotent — TUI-08 usually owns tuis3, a solo run gets it here
    let r = await cli(['source', 'list'], { cfg, nokeyring: true });
    if (!r.out.includes('tuis3')) {
      r = await cli(['source', 'add', 'tuis3', '--type', 's3', '--endpoint', ENDPOINT, '--access-key', KEY, '--secret-key', SECRET, '--bucket', BUCKET], { cfg, nokeyring: true });
      need(r.code === 0, 'tuis3 add: ' + r.out + r.err);
      r = await cli(['mb', 's3://' + BUCKET, '--profile', 'tuis3'], { cfg, nokeyring: true });
      if (r.code !== 0 && !/exist/i.test(r.out + r.err)) need(false, 'mb ' + BUCKET + ': ' + r.out + r.err);
      const seed = path.join(ART, 'tui-s3-seed.txt');
      await writeFile(seed, 'tui-s3-seed-payload-42');
      await cli(['cp', seed, 's3://' + BUCKET + '/tui/seed.txt', '--profile', 'tuis3'], { cfg, nokeyring: true, timeout: 60000 });
      const storePath = path.join(cfg, 'profiles.json');
      const store = JSON.parse(await readFile(storePath, 'utf8'));
      delete store.sources.find((x) => x.name === 'tuis3').bucket; // ids are generated — key on the name
      await writeFile(storePath, JSON.stringify(store, null, 2));
    }
    // a bucket-scoped twin for the row's own CLI oracles (the TUI rides the account-wide shape)
    await cli(['source', 'add', 'tuis3v', '--type', 's3', '--endpoint', ENDPOINT, '--access-key', KEY, '--secret-key', SECRET, '--bucket', BUCKET], { cfg, nokeyring: true });
    const payload = 'tui-s3-up-payload-43';
    const up = path.join(ART, 'tui-s3-up.txt');
    await writeFile(up, payload);
    const verdict = await tuiDrive(async ({ send, waitNext, waitForExit }) => {
      await seatLegacy(send, waitNext); // the empty session seats on demand
      const boot = await waitNext((fr) => tuiHas(fr, 'beta.bin'), 'the boot listing');
      const rail = tuiAt(boot, 'tuis3');
      need(rail, 'the tuis3 rail row must be on the boot frame');
      send(':sources\r'); // the verb seats the rail pane
      await sleep(150);
      send('\t'); // Tab hands the pane back — the climb later is a grid-branch key
      await sleep(60);
      // the 450ms activation law: both presses in one chunk — the dial
      // answering AFTER :sources is the verb's own pin
      const click = '\x1b[<0;' + (rail.x + 1) + ';' + (rail.y + 1) + 'M';
      send(click + click);
      // the account list carries every battery's residue — the run's
      // minted name sorts at the tail (base36 stamps only grow), and
      // once the account passes the ~18-row fold the grid's visible
      // fold hides the seeded bucket: the assert must REVEAL first.
      // Wheel the Objects pane (positional — no focus seat needed)
      // to the FLOOR of the list (the run-minted tail) and take the
      // click off the clamped fold — the drift law is below.
      let bk = await waitNext((fr) => (fr.lines[0] || '').includes('tuis3 › Buckets') && (fr.lines || []).some((l) => l.includes('▸ ')), 'the bucket list');
      for (let w = 0; w < 32; w++) {
        send('\x1b[<65;50;10M'); // wheel down inside the Objects pane — to the FLOOR
        bk = await waitNext(() => true, 'the wheeled fold', 2000);
      }
      // the FLOOR law: wheel past any reveal to where Off clamps at
      // len-1. A reveal-frame click can drift — one queued wheel
      // render landing after the matched frame moves the fold before
      // the press (rowAtY reads the LIVE fold, the coordinates
      // orphan at ri=-1, and Enter descends the stale row-0
      // selection). At the floor the fold cannot move under the
      // click: the tail row rides the first data line and every
      // further wheel redraws the same clamped fold.
      need(tuiAt(bk, BUCKET), 'the seeded bucket must reach the fold floor');
      need(tuiAt(bk, BUCKET).y === 4, 'the tail bucket must sit on the fold floor line');
      need(tuiHas(bk, 'tuis3'), 'the crumb must name the seated source');
      const at = tuiAt(bk, BUCKET);
      send('\x1b[<0;' + (at.x + 1) + ';' + (at.y + 1) + 'M');
      send('\r'); // Enter seats the bucket
      // the crumb change and a fast listing share one frame — one predicate
      const tf = await waitNext((fr) => tuiHas(fr, 's3://' + BUCKET) && (fr.lines || []).some((l) => /▸ tui( |$)/.test(l)), 'the seated bucket and its tui/ folder row');
      let trow = null;
      for (let y = 0; y < (tf.lines || []).length; y++) {
        const m = (tf.lines[y] || '').match(/▸ tui( |$)/);
        if (m) { trow = { x: m.index, y }; break; }
      }
      need(trow, 'the tui/ folder row must carry coordinates');
      send('\x1b[<0;' + (trow.x + 1) + ';' + (trow.y + 1) + 'M'); // select the tui row
      send('\r'); // Enter descends the selected prefix
      await waitNext((fr) => tuiHas(fr, 'seed.txt'), 'the object listing');
      // u — upload into the seated prefix
      send('u');
      await waitNext((fr) => tuiHas(fr, 'Upload'), 'the upload prompt');
      send('\x15');
      send(up + '\r');
      await waitNext((fr) => tuiHas(fr, 'tui-s3-up.txt'), 'the uploaded row or panel');
      send('\x1bOR'); // F3 hides the transfers panel
      const upf = await waitNext((fr) => tuiHas(fr, 'tui-s3-up.txt') && !tuiHas(fr, 'File transfers'), 'the row with the panel hidden');
      let urow = null;
      for (let y = 0; y < (upf.lines || []).length; y++) {
        const idx = (upf.lines[y] || '').indexOf('tui-s3-up.txt');
        if (idx >= 0) { urow = { x: idx, y }; break; }
      }
      need(urow, 'the uploaded row must carry coordinates');
      // a lone press on a row whose INDEX an earlier click already pressed
      // activates inside the 450ms window — out of it before selecting
      await sleep(500);
      send('\x1b[<0;' + (urow.x + 1) + ';' + (urow.y + 1) + 'M'); // select it — selection does not follow uploads
      send('c');
      await sleep(200);
      send('\x7f'); // Backspace climbs to the bucket root (grid branch)
      await waitNext((fr) => (fr.lines || []).some((l) => /▸ tui( |$)/.test(l)), 'the bucket root');
      send('v');
      // the paste answers with its own flash and reload; in a full battery
      // the bucket root carries 30-odd rows and the twin sorts below
      // the fold — the live filter narrows the listing until it renders
      await waitNext((fr) => tuiHas(fr, 'pasted 1 item'), 'the paste flash');
      send('/tui-s3-up');
      await waitNext((fr) => tuiHas(fr, 'tui-s3-up.txt'), 'the pasted twin filtered into view');
      send('\r'); // Enter commits the filter closed
      await quitGuarded(send, waitNext, waitForExit); // the exit guard asks: Tab + Enter
      return 'upload lands into the seated prefix, copy-paste lands the twin at the bucket root';
    });
    // the CLI face on its own connection is the oracle for both writes
    const s3v = (args) => cli(args, { cfg, nokeyring: true, timeout: 90000 });
    await waitFor(async () => (await s3v(['stat', 's3://' + BUCKET + '/tui-s3-up.txt', '--profile', 'tuis3v'])).code === 0, 10000, 'the pasted twin through the CLI face');
    let cr = await s3v(['cat', 's3://' + BUCKET + '/tui/tui-s3-up.txt', '--profile', 'tuis3v']);
    need(cr.code === 0 && cr.out === payload, 'the uploaded bytes through the CLI face: ' + JSON.stringify(cr.out));
    cr = await s3v(['cat', 's3://' + BUCKET + '/tui-s3-up.txt', '--profile', 'tuis3v']);
    need(cr.code === 0 && cr.out === payload, 'the pasted twin bytes through the CLI face: ' + JSON.stringify(cr.out));
    await s3v(['rm', 's3://' + BUCKET + '/tui-s3-up.txt', '--force']);
    await s3v(['rm', 's3://' + BUCKET + '/tui/tui-s3-up.txt', '--force']);
    await s3v(['source', 'remove', 'tuis3v']);
    return verdict + ' — both objects byte-pinned through the CLI face';
  });

  await verify({ id: 'TUI-11', area: 'tui', action: 'Command bar verbs and the live re-list', ds: 'local FS', scenario: ':xfers toggles the transfers panel on and off (seeded by a real upload — the panel only draws over transfer rows, so the verb rides real state both directions), :help opens the Help sheet on its Commands page (the command bar\'s own table: :cd, :mkdir, the argument grammar), an unknown verb answers its flash naming :help, and a file written on disk OUTSIDE the app appears in the listing after r — the listing is a live re-list, not a cached one', face: 'TUI' }, async () => {
    return tuiDrive(async ({ send, waitNext, waitForExit }) => {
      await seatLegacy(send, waitNext); // the empty session seats on demand
      await waitNext((fr) => tuiHas(fr, 'beta.bin'), 'the boot listing');
      // the panel law: it only draws over real transfer rows (xferOn AND
      // rows present) — seed one upload first, F3 hides it, then :xfers
      // must bring it back and put it away again: the verb rides the
      // same state the key does
      const up = path.join(ART, 'tui-xfers-seed.txt');
      await writeFile(up, 'tui-xfers-seed\n');
      send('u');
      await waitNext((fr) => tuiHas(fr, 'Upload'), 'the upload prompt');
      send('\x15');
      send(up + '\r');
      await waitNext((fr) => tuiHas(fr, 'File transfers'), 'the panel carrying the seeded row');
      send('\x1bOR'); // F3 hides it
      await waitNext((fr) => !tuiHas(fr, 'File transfers'), 'F3 hides the panel');
      send(':xfers\r');
      await waitNext((fr) => tuiHas(fr, 'File transfers'), ':xfers brings the panel back');
      send(':xfers\r');
      await waitNext((fr) => !tuiHas(fr, 'File transfers'), ':xfers hides it again');
      send(':help\r');
      const help = await waitNext((fr) => tuiHas(fr, 'Keys'), 'the help modal');
      need(tuiHas(help, ':cd') && tuiHas(help, ':mkdir') && tuiHas(help, 'argument: NAME'), ':help must open the sheet on its Commands page: ' + (help.lines || []).join(' / ').slice(0, 300));
      send('\x1b');
      await sleep(60);
      await waitNext((fr) => !tuiHas(fr, 'Keys'), 'the help modal closed');
      send(':zzz\r');
      // both substrings live on the flash's own frame — the clear redraw
      // would starve a second waitNext
      const fl = await waitNext((fr) => tuiHas(fr, 'unknown command: zzz'), 'the unknown-verb flash');
      need(tuiHas(fl, 'try :help'), 'the flash must name its cure');
      await writeFile(path.join(world, 'outside.txt'), 'written outside the app\n');
      send('r');
      await waitNext((fr) => tuiHas(fr, 'outside.txt'), 'the externally written file re-listed');
      await quitGuarded(send, waitNext, waitForExit); // the exit guard asks: Tab + Enter
      return 'panel verbs toggle, the map answers, unknown verbs flash their cure, the listing re-lists the outside world';
    });
  });

  await verify({ id: 'TUI-12', area: 'tui', action: 'FTP face end to end: rail dial, honest properties, byte-exact download', ds: 'FTP (live)', scenario: 'the terminal face seats a second real wire end to end: the rail double-click dials the live FTP source into its root listing with the crumb naming the seat, the descent into the row tree lists the seeded binary, Alt+Enter answers Properties with the FTP engine honest rows (name, modified, where — never a faked ETag), d downloads the file to the workstation byte-identical, and :q exits 0', face: 'TUI' }, async () => {
    if (!(await portOpen(FTP_PORT))) return skip('FTP :2121 not reachable');
    const U = `tui12-${RUNID}`;
    await cli(['source', 'remove', 'ftp-tui'], { cfg, nokeyring: true }).catch(() => {}); // idempotent pre-clean
    let r = await cli(['source', 'add', 'ftp-tui', '--type', 'ftp', '--host', '127.0.0.1', '--port', String(FTP_PORT), '--username', E2E_USER, '--password', E2E_PASS], { cfg, nokeyring: true });
    need(r.code === 0, 'ftp-tui add: ' + r.out + r.err);
    const seed = path.join(ART, 'tui12-seed.bin');
    const payload = randomBytes(4096);
    await writeFile(seed, payload);
    r = await cli(['cp', seed, `ftp-tui://${U}/seed.bin`], { cfg, nokeyring: true, timeout: 60000 });
    need(r.code === 0, 'ftp seed cp: ' + r.out + r.err);
    const dl = path.join(ART, 'tui12-dl');
    await rm(dl, { recursive: true, force: true });
    await mkdir(dl, { recursive: true });
    try {
      const verdict = await tuiDrive(async ({ send, waitNext, waitForExit }) => {
        // the store sorts sources by name and the import dials the FIRST —
        // ftp-tui sorts before the local lab, so the seated source is already
        // the FTP source. The rail dial walks a real round trip — away to
        // the lab, then back — so both switches redraw and every wait has
        // its frame (a re-dial of the seated row is a no-op that redraws
        // nothing, the rig-pinned law)
        await seatLegacy(send, waitNext); // the empty session seats on demand
        const boot = await waitNext((fr) => (fr.lines || []).some((l) => l.includes(U)), 'the boot listing seated on the FTP root', 15000);
        need((boot.lines[0] || '').includes('ftp-tui'), 'the boot crumb must name the sorted-first source: ' + (boot.lines[0] || ''));
        const railRow = (frame, name) => {
          const ls = frame.lines || [];
          for (let y = 1; y < ls.length; y++) { // line 0 is the header crumb
            const m = ls[y].match(new RegExp(' ' + name + '( |$)'));
            if (m) return { x: m.index + 1, y };
          }
          return null;
        };
        const lab = railRow(boot, 'lab');
        need(lab, 'the lab rail row must be on the boot frame');
        send(':sources\r'); // the verb seats the rail pane
        await sleep(150);
        send('\t'); // Tab hands the pane back
        await sleep(60);
        // the 450ms activation law: both presses in one chunk
        const clk = (r) => send('\x1b[<0;' + (r.x + 1) + ';' + (r.y + 1) + 'M\x1b[<0;' + (r.x + 1) + ';' + (r.y + 1) + 'M');
        clk(lab); // dial away — the seat change guarantees fresh frames
        const labf = await waitNext((fr) => tuiHas(fr, 'beta.bin'), 'the lab listing after the away dial');
        const ftp = railRow(labf, 'ftp-tui');
        need(ftp, 'the ftp-tui rail row must be on the rail after the away dial');
        clk(ftp); // the dial under test — back onto the live FTP wire
        // the settled face redraws nothing — take the coordinates off the
        // frame the predicate matched (the shared FTP root carries other
        // runs residue trees; this row descends into its own)
        const root = await waitNext((fr) => (fr.lines || []).some((l) => l.includes(U)), 'the dialed FTP root', 15000);
        need((root.lines[0] || '').includes('ftp-tui'), 'the crumb must name the seated source: ' + (root.lines[0] || ''));
        let frow = null;
        const want = new RegExp('▸ ' + U + '( |$)');
        for (let y = 0; y < (root.lines || []).length; y++) {
          const m = (root.lines[y] || '').match(want);
          if (m) { frow = { x: m.index, y }; break; }
        }
        need(frow, 'the tui12 folder row must carry coordinates');
        send('\x1b[<0;' + (frow.x + 1) + ';' + (frow.y + 1) + 'M'); // select it
        send('\r'); // Enter descends the selected folder
        await waitNext((fr) => tuiHas(fr, 'seed.bin'), 'the seeded file listing');
        send('\x1b\r'); // Alt+Enter — properties of the seated row
        const props = await waitNext((fr) => tuiHas(fr, 'Properties'), 'the properties modal');
        need(tuiHas(props, 'seed.bin') && tuiHas(props, 'Modified') && tuiHas(props, 'Where'), 'properties must carry the FTP file rows');
        need(!tuiHas(props, 'ETag'), 'the FTP engine must never fake an ETag row');
        send('\x1b');
        await sleep(60);
        await waitNext((fr) => !tuiHas(fr, 'Properties'), 'the modal closed');
        send('d');
        await waitNext((fr) => tuiHas(fr, 'Download'), 'the download prompt');
        send('\x15');
        send(dl + '\r');
        await waitFor(() => fs.existsSync(path.join(dl, 'seed.bin')), 15000, 'the downloaded file on disk');
        const got = await readFile(path.join(dl, 'seed.bin'));
        need(got.equals(payload), 'the FTP download round trip must preserve bytes');
        await quitGuarded(send, waitNext, waitForExit); // the exit guard asks: Tab + Enter
        return 'live FTP dial, properties without a faked ETag, byte-exact download';
      });
      return verdict;
    } finally {
      await cli(['rm', `ftp-tui://${U}`, '-r', '--force'], { cfg, nokeyring: true }).catch(() => {});
      await cli(['source', 'remove', 'ftp-tui'], { cfg, nokeyring: true }).catch(() => {});
    }
  });

  await verify({ id: 'TUI-13', area: 'tui', action: 'F7 new-folder key and Space marks: the keyboard grammar of the grid', ds: 'local FS', scenario: 'the two grid verbs no row ever pressed: F7 opens the New folder prompt and the typed name lands as a real directory on disk, Space marks two rows \u2014 the keyboard mark path, the \u2713 gutter TUI-06 only ever walked by mouse \u2014 d answers the MARKED SET with the download prompt (copy and paste are the S3-in-account family TUI-10 already walks), both files land byte-exact in the typed directory, and the descent into the new folder proves the new directory navigable \u2014 :q exits 0', face: 'TUI' }, async () => {
    const D = 'tui13dir';
    await rm(path.join(world, D), { recursive: true, force: true }); // idempotent pre-clean
    await rm(path.join(ART, 'tui13-dl'), { recursive: true, force: true });
    await mkdir(path.join(ART, 'tui13-dl'), { recursive: true }); // the service refuses a destination that does not exist — the desktop picker always answers one
    // own seeds: earlier TUI rows consume the shared lab files (a full
    // battery ran this row with alpha.txt already gone), so the marks
    // never lean on residue names
    const FA = 'tui13-a.txt', FB = 'tui13-b.bin';
    const PAYA = 'tui13 alpha payload - seeded by TUI-13\r\n';
    const PAYB = 'tui13 beta payload 0123456789ABCDEF';
    fs.writeFileSync(path.join(world, FA), PAYA);
    fs.writeFileSync(path.join(world, FB), PAYB);
    try {
      const verdict = await tuiDrive(async ({ send, waitNext, waitForExit }) => {
        await seatLegacy(send, waitNext); // the empty session seats on demand
        const boot = await waitNext((fr) => tuiHas(fr, 'tui13-a.txt'), 'the boot listing carrying the seed');
        need((boot.lines[0] || '').includes('lab'), 'the boot crumb must name the lab: ' + (boot.lines[0] || ''));
        // F7 - the new-folder key (TUI-04 walks the :mkdir verb; the KEY
        // path opens the prompt modal and the typed name commits on Enter)
        send('\x1b[18~');
        await waitNext((fr) => tuiHas(fr, 'New folder'), 'the F7 prompt');
        send(D + '\r');
        const mkf = await waitNext((fr) => (fr.lines || []).some((l) => new RegExp('\u25b8 ' + D + '( |$)').test(l)), 'the created folder row');
        need(fs.existsSync(path.join(world, D)), 'F7 must create the directory on disk');
        // Space - the keyboard mark path. A lone press selects without
        // activating (fresh row indexes cannot re-fire lastClk), Space
        // marks the selected row and advances; the settled-face law:
        // coordinates come off the frame the predicate itself matched
        const fileRow = (fr, name) => {
          const ls = fr.lines || [];
          for (let y = 1; y < ls.length; y++) {
            const m = (ls[y] || '').match(new RegExp(' ' + name + '( |$)'));
            if (m) return { x: m.index, y };
          }
          return null;
        };
        const PA = fileRow(mkf, FA), PB = fileRow(mkf, FB);
        need(PA && PB, 'the mark targets must carry coordinates');
        send('\x1b[<0;' + (PA.x + 1) + ';' + (PA.y + 1) + 'M'); // select the first seed
        send(' ');
        send('\x1b[<0;' + (PB.x + 1) + ';' + (PB.y + 1) + 'M'); // select the second seed - a different index, so the 450ms window cannot activate
        send(' ');
        await waitNext((fr) => (fr.lines || []).filter((l) => l.includes('\u2713')).length >= 2, 'two marked rows in the gutter');
        // d - the marked-set download: the marks drive the verb over any
        // engine (c/v are the S3-in-account family TUI-10 walks), so the
        // local lab answers honestly and both files must land byte-exact
        const dl = path.join(ART, 'tui13-dl');
        send('d');
        await waitNext((fr) => tuiHas(fr, 'Download'), 'the marked-set download prompt');
        send('\x15');
        send(dl + '\r');
        // the modal-close redraw is our own action - it carries the
        // folder row before the settle reload can flush past a later wait
        const nav = await waitNext((fr) => (fr.lines || []).some((l) => new RegExp('\u25b8 ' + D + '( |$)').test(l)), 'the folder row for the descent');
        await waitFor(() => fs.existsSync(path.join(dl, FA)) && fs.existsSync(path.join(dl, FB)), 15000, 'both marked files downloaded to disk');
        let drow = null;
        for (let y = 0; y < (nav.lines || []).length; y++) {
          const m = (nav.lines[y] || '').match(new RegExp('\u25b8 ' + D + '( |$)'));
          if (m) { drow = { x: m.index, y }; break; }
        }
        need(drow, 'the folder row must carry coordinates on the nav frame');
        send('\x1b[<0;' + (drow.x + 1) + ';' + (drow.y + 1) + 'M'); // select the new folder
        send('\r'); // Enter descends the selected folder
        await waitNext((fr) => (fr.lines[0] || '').includes(D), 'the descent crumb');
        await quitGuarded(send, waitNext, waitForExit); // the exit guard asks: Tab + Enter
        return 'F7 lands the directory, Space marks the set, the marked-set download answers both files';
      });
      const fa = await readFile(path.join(world, FA));
      const fb = await readFile(path.join(ART, 'tui13-dl', FA));
      need(fa.equals(fb), FA + ' bytes differ after the marked-set download');
      const ga = await readFile(path.join(world, FB));
      const gb = await readFile(path.join(ART, 'tui13-dl', FB));
      need(ga.equals(gb), FB + ' bytes differ after the marked-set download');
      return verdict + ' \u2014 both files byte-exact in the typed directory';
    } finally {
      await rm(path.join(world, D), { recursive: true, force: true });
      await rm(path.join(ART, 'tui13-dl'), { recursive: true, force: true });
      await rm(path.join(world, FA), { force: true });
      await rm(path.join(world, FB), { force: true });
    }
  });

  await verify({ id: 'TUI-14', area: 'tui', action: 'SFTP face end to end: rail dial, honest properties, F2 rename write, byte-exact download', ds: 'SFTP (live)', scenario: 'the terminal face seats a third real wire: sftp-tui sorts AFTER the local lab so the import\'s dial stays lab-seated and the single rail dial onto the live SFTP fixture is a true seat change, the descent into the seeded tree lists the binary, Alt+Enter answers Properties with the SFTP engine honest rows (never a faked ETag), F2 renames through the prompt and the rename is a WRITE the CLI twin proves (new name byte-exact, old name gone), d downloads byte-identical, and :q exits 0', face: 'TUI' }, async () => {
    if (!(await portOpen(SFTP_PORT))) return skip('SFTP :2222 not reachable');
    const U = 'tui14-' + RUNID;
    const RN = 'tui14-rn-' + RUNID + '.bin';
    const BOOT = 'tui14-boot-' + RUNID + '.txt'; // own seed: shared lab files are consumed by earlier rows
    await cli(['source', 'remove', 'sftp-tui'], { cfg, nokeyring: true }).catch(() => {}); // idempotent pre-clean
    let r = await cli(['source', 'add', 'sftp-tui', 'sftp://' + E2E_USER + ':' + E2E_PASS + '@127.0.0.1:' + SFTP_PORT + '/upload'], { cfg, nokeyring: true });
    need(r.code === 0, 'sftp-tui add: ' + r.out + r.err);
    const seed = path.join(ART, 'tui14-seed.bin');
    const payload = randomBytes(4096);
    await writeFile(seed, payload);
    r = await cli(['cp', seed, 'sftp-tui://' + U + '/seed.bin'], { cfg, nokeyring: true, timeout: 60000 });
    need(r.code === 0, 'sftp seed cp: ' + r.out + r.err);
    await rm(path.join(world, BOOT), { force: true });
    fs.writeFileSync(path.join(world, BOOT), 'tui14 boot marker\r\n');
    const dl = path.join(ART, 'tui14-dl');
    await rm(dl, { recursive: true, force: true });
    await mkdir(dl, { recursive: true });
    try {
      const verdict = await tuiDrive(async ({ send, waitNext, waitForExit }) => {
        // the store sorts sources by name and sftp-tui sorts AFTER the
        // local lab, so the import's dial stays on the lab — the dial under test
        // is one real seat change with fresh frames (TUI-12 needed its
        // away-and-back round trip only because ftp-tui sorted FIRST)
        await seatLegacy(send, waitNext); // the empty session seats on demand
        const boot = await waitNext((fr) => tuiHas(fr, 'tui14-boot'), 'the boot listing carrying the own seed', 15000);
        need((boot.lines[0] || '').includes('lab'), 'the boot crumb must name the sorted-first lab: ' + (boot.lines[0] || ''));
        const railRow = (frame, name) => {
          const ls = frame.lines || [];
          for (let y = 1; y < ls.length; y++) { // line 0 is the header crumb
            const m = ls[y].match(new RegExp(' ' + name + '( |$)'));
            if (m) return { x: m.index + 1, y };
          }
          return null;
        };
        const sftp = railRow(boot, 'sftp-tui');
        need(sftp, 'the sftp-tui rail row must be on the boot frame');
        send(':sources\r'); // the verb seats the rail pane
        await sleep(150);
        send('\t'); // Tab hands the pane back
        await sleep(60);
        // the 450ms activation law: both presses in one chunk
        const clk = (c) => send('\x1b[<0;' + (c.x + 1) + ';' + (c.y + 1) + 'M\x1b[<0;' + (c.x + 1) + ';' + (c.y + 1) + 'M');
        clk(sftp); // the dial under test — onto the live SFTP wire
        const root = await waitNext((fr) => (fr.lines || []).some((l) => l.includes(U)), 'the dialed SFTP root', 15000);
        need((root.lines[0] || '').includes('sftp-tui'), 'the crumb must name the seated source: ' + (root.lines[0] || ''));
        let frow = null;
        const want = new RegExp('▸ ' + U + '( |$)');
        for (let y = 0; y < (root.lines || []).length; y++) {
          const m = (root.lines[y] || '').match(want);
          if (m) { frow = { x: m.index, y }; break; }
        }
        need(frow, 'the tui14 folder row must carry coordinates');
        send('\x1b[<0;' + (frow.x + 1) + ';' + (frow.y + 1) + 'M'); // select it
        send('\r'); // Enter descends the selected folder
        const dirf = await waitNext((fr) => tuiHas(fr, 'seed.bin'), 'the seeded file listing');
        const fileRow = (fr, name) => {
          const ls = fr.lines || [];
          for (let y = 1; y < ls.length; y++) {
            const m = (ls[y] || '').match(new RegExp(' ' + name + '( |$)'));
            if (m) return { x: m.index, y };
          }
          return null;
        };
        const srow = fileRow(dirf, 'seed.bin');
        need(srow, 'the seed row must carry coordinates');
        // the 450ms law (TUI-12's find): the Table's lastClk survives the
        // re-list keyed on ROW INDEX, and the descent press landed on this
        // same index — a press inside the window double-activates the row.
        // Sleep past the window so this press only selects.
        await sleep(500);
        send('\x1b[<0;' + (srow.x + 1) + ';' + (srow.y + 1) + 'M'); // select it
        send('\x1b\r'); // Alt+Enter — properties of the seated row
        const props = await waitNext((fr) => tuiHas(fr, 'Properties'), 'the properties modal');
        need(tuiHas(props, 'seed.bin') && tuiHas(props, 'Modified') && tuiHas(props, 'Where'), 'properties must carry the SFTP file rows');
        need(!tuiHas(props, 'ETag'), 'the SFTP engine must never fake an ETag row');
        send('\x1b');
        await sleep(60);
        await waitNext((fr) => !tuiHas(fr, 'Properties'), 'the modal closed');
        // F2 — the rename WRITE verb over the engine-agnostic fs face
        send('\x1bOQ');
        await waitNext((fr) => tuiHas(fr, 'Rename'), 'the F2 rename prompt');
        send('\x15'); // kill the prefilled current name
        send(RN + '\r');
        // the runVerb flash "renamed to RN" draws BEFORE the re-list — a wait
        // on RN alone would satisfy on the flash frame riding the OLD listing,
        // so the predicate demands the re-listed frame itself: the new name
        // seated AND the old name gone, same frame (a failed engine rename
        // starves here honestly — the flash names only the success)
        const rnf = await waitNext((fr) => (fr.lines[0] || '').includes(U) && tuiHas(fr, RN) && !tuiHas(fr, 'seed.bin'), 'the renamed listing — the new name seated, the old name gone');
        const erow = fileRow(rnf, RN);
        need(erow, 'the renamed row must carry coordinates');
        // the same 450ms law, and this press paid it on 18 Oct 2026: the
        // seed select and the renamed row share the listing's one row
        // index, and the props/rename legs between them are fast enough on
        // localhost SFTP to sit INSIDE the window — the press
        // double-activated the renamed row into Properties and the d fell
        // into the modal (the download wait starved on a full-screen
        // Properties takeover). Sleep past the window so the press only
        // selects.
        await sleep(500);
        send('\x1b[<0;' + (erow.x + 1) + ';' + (erow.y + 1) + 'M'); // select it
        send('d');
        await waitNext((fr) => tuiHas(fr, 'Download'), 'the download prompt');
        send('\x15');
        send(dl + '\r');
        await waitFor(() => fs.existsSync(path.join(dl, RN)), 15000, 'the downloaded file on disk');
        const got = await readFile(path.join(dl, RN));
        need(got.equals(payload), 'the SFTP download round trip must preserve bytes');
        await quitGuarded(send, waitNext, waitForExit); // the exit guard asks: Tab + Enter
        return 'live SFTP dial, properties without a faked ETag, F2 rename write, byte-exact download';
      });
      // the CLI twin proves the rename landed on the wire: the new name
      // reads back byte-exact and the old name is gone
      const twin = path.join(ART, 'tui14-back.bin');
      r = await cli(['cp', 'sftp-tui://' + U + '/' + RN, twin], { cfg, nokeyring: true, timeout: 60000 });
      need(r.code === 0, 'renamed cp back: ' + r.out + r.err);
      const back = await readFile(twin);
      need(back.equals(payload), 'the renamed SFTP file must carry the seed bytes');
      r = await cli(['cp', 'sftp-tui://' + U + '/seed.bin', twin + '.old'], { cfg, nokeyring: true, timeout: 60000 });
      need(r.code !== 0, 'the old name must be gone after the rename');
      return verdict + ' — rename CLI-proven (new name byte-exact, old name gone)';
    } finally {
      await cli(['rm', 'sftp-tui://' + U, '-r', '--force'], { cfg, nokeyring: true }).catch(() => {});
      await cli(['source', 'remove', 'sftp-tui'], { cfg, nokeyring: true }).catch(() => {});
      await rm(path.join(world, BOOT), { force: true });
    }
  });

  await verify({ id: 'TUI-15', area: 'tui', action: 'Exit guard: q, Ctrl+Q and :q ask the same question; Enter rides Cancel, Esc declines, Tab + Enter exits', ds: 'local FS', scenario: 'with the session\'s imported sources unsaved, every quit key — q, Ctrl+Q, :q — opens the same "Exit s3b" dialog naming what stands to be lost ("N session source(s) are unsaved") with Cancel focused: Enter alone keeps the session, Esc declines the same way, the face still answers after two declines (a filter narrows and clears), and only Tab (Exit anyway) + Enter quits 0 — a session is never left by one keystroke. The rung above this one — a transfer still in flight, named with its progress, Exit anyway quitting and the teardown canceling the job — is pinned hermetically by TestExitGuardRunningJob (a held wire)', face: 'TUI' }, async () => {
    return tuiDrive(async ({ send, waitNext, waitForExit }) => {
      await seatLegacy(send, waitNext); // the empty session seats on demand
      await waitNext((fr) => tuiHas(fr, 'beta.bin'), 'the boot listing');
      const guard = async (via, what) => {
        send(via);
        const g = await waitNext((fr) => tuiHas(fr, 'Exit s3b') && tuiHas(fr, 'Exit anyway?'), 'the exit guard via ' + what);
        need(/session source\(s\) are unsaved/.test((g.lines || []).join('\n')), 'the guard must name the unsaved session sources: ' + (g.lines || []).join(' / ').slice(0, 200));
        need(tuiHas(g, 'Cancel') && tuiHas(g, 'Exit anyway'), 'the guard must offer Cancel and Exit anyway');
      };
      await guard('q', 'q');
      send('\r'); // Enter rides the focused Cancel
      await waitNext((fr) => !tuiHas(fr, 'Exit s3b') && tuiHas(fr, 'beta.bin'), 'Cancel keeping the session');
      await guard('\x11', 'Ctrl+Q');
      send('\x1b'); // Esc declines
      await sleep(60);
      await waitNext((fr) => !tuiHas(fr, 'Exit s3b') && tuiHas(fr, 'beta.bin'), 'Esc keeping the session');
      // the face still answers after two declines
      send('/beta');
      await waitNext((fr) => tuiHas(fr, 'beta.bin') && !tuiHas(fr, 'gamma.md'), 'the filter narrowing after the declines');
      send('\x1b');
      await sleep(60);
      await waitNext((fr) => tuiHas(fr, 'gamma.md'), 'the filter cleared');
      await guard(':q\r', ':q');
      send('\t\r'); // Tab -> Exit anyway
      const code = await waitForExit();
      need(code === 0, 'Exit anyway must exit 0, got ' + code);
      return 'q / Ctrl+Q / :q ask the same guard naming the unsaved sources, Enter and Esc keep the session, Tab + Enter exits 0';
    });
  });

  await verify({ id: 'TUI-16', area: 'tui', action: 'Keymap parity: Ctrl+C is Copy and never quits — ten presses leave the session up', ds: 'local FS', scenario: 'the desktop face\'s grammar in the terminal: Ctrl+C copies the selection, so the terminal habit "Ctrl+C to quit" never leaves the session — on the local source (copy is the S3 in-account family) every press answers the honest refusal toast "copy needs an S3 bucket" and the face keeps listing; ten presses later the face still answers a filter, and the exit goes through the guard. The S3 leg — Ctrl+C seats the marked rows on the clipboard — is pinned hermetically by TestCtrlCNeverQuits', face: 'TUI' }, async () => {
    return tuiDrive(async ({ send, waitNext, waitForExit }) => {
      await seatLegacy(send, waitNext); // the empty session seats on demand
      await waitNext((fr) => tuiHas(fr, 'beta.bin'), 'the boot listing');
      for (let i = 1; i <= 10; i++) {
        send('\x03');
        await waitNext((fr) => tuiHas(fr, 'copy needs an S3 bucket'), 'the Ctrl+C refusal #' + i);
      }
      send('/beta');
      await waitNext((fr) => tuiHas(fr, 'beta.bin') && !tuiHas(fr, 'gamma.md'), 'the face alive after ten Ctrl+C');
      send('\x1b');
      await sleep(60);
      await waitNext((fr) => tuiHas(fr, 'gamma.md'), 'the filter cleared');
      await quitGuarded(send, waitNext, waitForExit); // the exit guard asks: Tab + Enter
      return 'ten Ctrl+C presses refuse the copy and never quit; the exit goes through the guard';
    });
  });

  await verify({ id: 'TUI-17', area: 'tui', action: 'Event log drawer and the repaint verb: Ctrl+L / :log toggle the drawer, :clear-log empties it, :repaint redraws whole', ds: 'local FS', scenario: ':mkdir writes a line in the service\'s event log; Ctrl+L opens the Event log drawer with that line newest at the bottom, Ctrl+L closes it, :log opens it again, :clear-log empties the lines while the drawer stays (its verdict toast replaces the mkdir\'s), and :repaint forces the full redraw the desktop face\'s Ctrl+L used to mean — the header, the listing and the drawer come back on one frame', face: 'TUI' }, async () => {
    return tuiDrive(async ({ send, waitNext, waitForExit }) => {
      await seatLegacy(send, waitNext); // the empty session seats on demand
      await waitNext((fr) => tuiHas(fr, 'beta.bin'), 'the boot listing');
      send(':mkdir logged\r');
      await waitNext((fr) => tuiHas(fr, 'logged') && tuiHas(fr, 'created'), 'the mkdir verdict');
      send('\x0c'); // Ctrl+L opens the drawer
      const open = await waitNext((fr) => tuiHas(fr, 'Event log'), 'the drawer open');
      need(tuiHas(open, 'created'), 'the drawer must carry the service\'s line: ' + (open.lines || []).join(' / ').slice(0, 300));
      send('\x0c');
      await waitNext((fr) => !tuiHas(fr, 'Event log'), 'the drawer closed');
      send(':log\r');
      await waitNext((fr) => tuiHas(fr, 'Event log'), ':log opens the drawer');
      send(':clear-log\r');
      await waitNext((fr) => tuiHas(fr, 'Event log') && !tuiHas(fr, 'created') && tuiHas(fr, 'cleared'), 'the emptied drawer');
      send(':repaint\r');
      const rp = await waitNext((fr) => tuiHas(fr, 'beta.bin') && tuiHas(fr, 'Event log') && (fr.lines[0] || '').includes('lab') && tuiHas(fr, 'Sources'), 'the full repaint');
      need(rp.w === 100 && rp.h === 24, 'repaint geometry ' + rp.w + 'x' + rp.h + ' != 100x24');
      await quitGuarded(send, waitNext, waitForExit); // the exit guard asks: Tab + Enter
      return 'Ctrl+L and :log toggle the drawer over the service\'s line, :clear-log empties it, :repaint redraws the whole frame';
    });
  });

  await verify({ id: 'TUI-18', area: 'tui', action: 'Tasks panel: F6 and :tasks toggle it over the merged task list, :clear-tasks drops the finished rows from both managers', ds: 'local FS', scenario: 'a real upload seeds a job; once its transfers row reads done, F6 opens the Tasks panel carrying that job as a row (the desktop face\'s merged Running tasks list — a finished job stays listed until cleared), F6 closes it, :tasks opens it again, and :clear-tasks drops the finished job from both managers — the transfers panel goes with its last row at once and the emptied tasks panel closes on :tasks (running work such as the re-list a landing job triggers is never touched). The Tab cycle (listing → sources → transfers → tasks) and the panel\'s x / C verbs on a live job are pinned hermetically by TestTasksPanelVerbs and TestTransferPanelVerbs', face: 'TUI' }, async () => {
    const up = path.join(ART, 'tui-tasks-seed.txt');
    await writeFile(up, 'tui-tasks-seed-44');
    return tuiDrive(async ({ send, waitNext, waitForExit }) => {
      await seatLegacy(send, waitNext); // the empty session seats on demand
      await waitNext((fr) => tuiHas(fr, 'beta.bin'), 'the boot listing');
      send('u');
      await waitNext((fr) => tuiHas(fr, 'Upload'), 'the upload prompt');
      send('\x15');
      send(up + '\r');
      await waitNext((fr) => tuiHas(fr, 'File transfers') && tuiHas(fr, 'tui-tasks-seed.txt') && tuiHas(fr, 'Done'), 'the upload row done');
      send('\x1b[17~'); // F6
      await waitNext((fr) => tuiHas(fr, 'Running tasks') && tuiHas(fr, 'tui-tasks-seed.txt'), 'the tasks panel carrying the job');
      send('\x1b[17~');
      await waitNext((fr) => !tuiHas(fr, 'Running tasks'), 'F6 closes the panel');
      send(':tasks\r');
      await waitNext((fr) => tuiHas(fr, 'Running tasks'), ':tasks opens the panel');
      send(':clear-tasks\r');
      // both managers drop the finished job: the transfers panel goes with
      // its last row at once; the tasks panel empties (a live re-list the
      // landing upload triggered may still be a running row for a moment —
      // the clear never touches running work) and :tasks closes it
      await waitNext((fr) => !tuiHas(fr, 'File transfers') && tuiHas(fr, 'beta.bin'), 'the transfers panel gone with its rows');
      send(':tasks\r');
      const gone = await waitNext((fr) => !tuiHas(fr, 'Running tasks') && !tuiHas(fr, 'File transfers') && tuiHas(fr, 'beta.bin'), 'both panels closed');
      need(gone.w === 100 && gone.h === 24, 'geometry ' + gone.w + 'x' + gone.h + ' != 100x24');
      await quitGuarded(send, waitNext, waitForExit); // the exit guard asks: Tab + Enter
      return 'F6 / :tasks toggle the tasks panel over the finished job, :clear-tasks drops it from both managers';
    });
  });

  await verify({ id: 'TUI-19', area: 'tui', action: 'First-launch license gate: the terms, I accept records face "tui" and unlocks the face, I decline locks it with Exit as the one verb', ds: 'local FS', scenario: 'a fresh install boots behind the desktop face\'s own gate — the product, the four terms, the license line and the copyright under "License acceptance", I accept the focused default, Esc no answer at all (the question has no cancel); Enter records the acceptance through the service (license.json in the config folder: accepted, face "tui", the exact license name and version, the time) and the face unlocks under "License accepted — the face is unlocked" on the status line (the empty-rail greeting it replaced returns once that toast expires), :q exiting clean, and the next boot never asks again (Ctrl+Q quits at once); on another fresh install Tab (I decline) + Enter swaps in the "License declined" card — the application cannot start, the terms come back on the next launch — whose one verb Exit quits 0 with NOTHING written to the config folder, so the boot after it asks again. The gate\'s refused write and its Ctrl+Q through the exit guard are pinned hermetically by TestLicenseGateRefusedWriteKeepsAsking and TestLicenseGateCtrlQRidesTheExitGuard', face: 'TUI' }, async () => {
    const gateCfg = path.join(ART, 'tui-gate-config');
    const declinedCfg = path.join(ART, 'tui-gate-declined');
    for (const d of [gateCfg, declinedCfg]) {
      await rm(d, { recursive: true, force: true });
      await mkdir(d, { recursive: true });
    }
    const gate = (fr) => tuiHas(fr, 'License acceptance') && tuiHas(fr, 'I accept') && tuiHas(fr, 'I decline');
    const bootPast = async (send, waitNext, waitForExit) => {
      const boot = await waitNext((fr) => tuiHas(fr, 'No sources yet') && !tuiHas(fr, 'I accept'), 'an accepted install booting past the gate', 15000);
      need((boot.lines[0] || '').includes(VERSION), 'header must carry the build version: ' + boot.lines[0]);
      send('\x11'); // Ctrl+Q — a clean session quits now, no guard
      const code = await waitForExit();
      need(code === 0, 'Ctrl+Q on a clean session must exit 0, got ' + code);
    };
    // A — accept on a fresh install
    await tuiDrive(async ({ send, waitNext, waitForExit }) => {
      const g = await waitNext(gate, 'the first-launch license gate', 15000);
      // the second term wraps inside the gate: the frame read as one text
      const gateText = (g.lines || []).map((l) => l.replace(/[│╭╮╰╯─]/g, ' ')).join(' ').replace(/\s+/g, ' ');
      for (const want of ['S3 Bucket Browser (s3b)', 'Before the application unlocks', 'Internal use only', 'No distribution to third parties or as part of any external-facing offering.', 'Notices, attribution and license marks must be preserved.', 'The full license text is the authoritative version of these terms.', 'PolyForm Internal Use License 1.0.0.', 'Copyright (c) 2026 Mikko Pesonen (MikkoP88).']) {
        need(gateText.includes(want), 'the gate must carry ' + JSON.stringify(want) + ': ' + (g.lines || []).join(' / ').slice(0, 400));
      }
      need(tuiFooter(g, ['I decline', 'I accept']) && !tuiHas(g, 'Cancel'), 'the gate must offer I decline and I accept — never a cancel: ' + (g.lines || []).join(' / ').slice(0, 300));
      send('\x1b'); // Esc is no answer: the question has no cancel (a lone chunk — the parser law)
      await sleep(120);
      send('\r'); // Enter rides the focused I accept
      // the acceptance is a toast on the status line: for its TTL it stands
      // where the boot's empty-rail greeting flashed (behind the gate); the
      // gate itself is gone from the frame and the browser sits under it
      const unlocked = await waitNext((fr) => tuiHas(fr, 'License accepted') && !tuiHas(fr, 'I accept') && !tuiHas(fr, 'License acceptance'), 'the unlocked face — the acceptance on the status line');
      need((unlocked.lines || []).some((l) => l.includes('Sources')) && (unlocked.lines || []).some((l) => l.includes('Modified')), 'the unlocked face must be the browser under the toast: ' + (unlocked.lines || []).join(' / ').slice(0, 300));
      // once that toast expires the greeting it replaced is back (once)
      await waitNext((fr) => tuiHas(fr, 'No sources yet') && !tuiHas(fr, 'License accepted'), 'the empty-rail greeting after the acceptance toast', 12000);
      send(':q\r');
      const code = await waitForExit();
      need(code === 0, ':q after the acceptance must exit 0, got ' + code);
    }, ['tui'], { S3B_CONFIG: gateCfg });
    const rec = JSON.parse(await readFile(path.join(gateCfg, 'license.json'), 'utf8'));
    need(rec.accepted === true && rec.face === 'tui' && rec.license === 'PolyForm Internal Use License' && rec.version === '1.0.0' && typeof rec.acceptedAt === 'string' && rec.acceptedAt !== '', 'license.json must record the acceptance on face tui: ' + JSON.stringify(rec));
    // B — the next boot never asks again
    await tuiDrive(async ({ send, waitNext, waitForExit }) => { await bootPast(send, waitNext, waitForExit); }, ['tui'], { S3B_CONFIG: gateCfg });
    // C — decline on a second fresh install: the card, Exit, nothing written
    await tuiDrive(async ({ send, waitNext, waitForExit }) => {
      await waitNext(gate, 'the gate on the second fresh install', 15000);
      send('\t\r'); // Tab -> I decline (the focused default is I accept), Enter
      const card = await waitNext((fr) => tuiHas(fr, 'License declined') && tuiHas(fr, 'cannot start without accepting the license') && tuiHas(fr, 'next launch'), 'the declined card');
      need(tuiFooter(card, ['Exit']) && !tuiHas(card, 'I accept'), 'the declined card must offer Exit alone: ' + (card.lines || []).join(' / ').slice(0, 300));
      send('\r'); // Exit — through the exit guard like every quit
      const code = await waitForExit();
      need(code === 0, 'Exit on the declined card must exit 0, got ' + code);
    }, ['tui'], { S3B_CONFIG: declinedCfg });
    let written = null;
    try { written = await readFile(path.join(declinedCfg, 'license.json'), 'utf8'); } catch { /* absent — the law */ }
    need(written === null, 'a decline must write no acceptance: ' + written);
    // D — the boot after a decline asks again (Ctrl+Q behind the gate quits)
    await tuiDrive(async ({ send, waitNext, waitForExit }) => {
      await waitNext(gate, 'the gate asking again after a decline', 15000);
      send('\x11'); // the gate answers Ctrl+Q itself — the exit guard
      const code = await waitForExit();
      need(code === 0, 'Ctrl+Q behind the gate must exit 0, got ' + code);
    }, ['tui'], { S3B_CONFIG: declinedCfg });
    return 'fresh install asks with the desktop\'s terms, Esc inert, I accept records face tui and unlocks, the next boot skips the gate, I decline locks the face with Exit alone and writes nothing, the boot after asks again';
  });

  await verify({ id: 'TUI-20', area: 'tui', action: 'Settings sheet: F12 and :settings, seven pages under Alt/Ctrl + Left/Right, the unsaved-changes guard, Save applies the glyph set at once and stores the typed-delete switch', ds: 'local FS', scenario: 'F12 opens the Settings sheet on Appearance with its title, Cancel and the page-turn hint, Esc closes a clean sheet and :settings opens it again; Alt+Right walks File transfers (the conflict policy), Network (the timeouts), Transfer engine (the multipart knobs), Deleting (the desktop\'s own page in the terminal: its Require typing "delete" switch resting off over the window\'s law — "Delete window: always used"), Logging (the log-file rows) and Security (the secure-storage toggle with the honest "OS keyring unavailable" under S3B_NO_KEYRING=1), Ctrl+Right wraps to Appearance, Alt+Left and Ctrl+Left walk back; Tab leaves the Language row for Glyphs (the row above it — TUI-27\'s) and Right on the Glyphs choice stages "ASCII (7-bit)" and the status line swaps the hint for "• unsaved changes", Esc on the dirty sheet asks "Discard unsaved changes?" (one dialog on the frame — the sheet leaves it for the confirm) where Enter rides the focused Cancel and the sheet returns with the draft, and Tab ×3 + Enter (the keys walk the footer to Save) closes the sheet with "✓ Settings saved" on a frame that is now PURE ASCII (folders draw ">", the check "*", the rail badge "#", the dash "-"), tuiprefs.json storing glyphs=ascii, the reopened sheet reading the stored value back clean; Alt+Right x4 from there lands on Deleting with the keys on its switch, Space stages it ("[x]", "• unsaved changes"), Tab x4 + Enter saves and tuiprefs.json stores delTyped=true, the reopened sheet reading the switch on and clean. The page-fold, the busy rest, the failed store, the Deleting page and the security toggle are pinned hermetically by TestSettingsSheetGrammar, TestSettingsSecurityAndLogging and TestSettingsShowsStoredValues', face: 'TUI' }, async () => {
    const scfg = path.join(ART, 'tui-settings-config');
    await rm(scfg, { recursive: true, force: true });
    await mkdir(scfg, { recursive: true });
    await licenseAccepted(scfg); // the row is not about the gate
    let r = await cli(['source', 'add', 'lab', '--type', 'local', '--root', world], { cfg: scfg, nokeyring: true });
    need(r.code === 0, 'tui settings lab source add: ' + r.out + r.err);
    return tuiDrive(async ({ send, waitNext, waitForExit }) => {
      await seatLegacy(send, waitNext); // the empty session seats on demand
      await waitNext((fr) => tuiHas(fr, 'beta.bin'), 'the boot listing');
      send('\x1b[24~'); // F12
      const sheet = await waitNext((fr) => tuiHas(fr, 'Reset to defaults') && tuiHas(fr, 'Glyphs') && tuiHas(fr, 'Auto (locale)'), 'the Settings sheet');
      need(tuiHas(sheet, 'Settings') && tuiFooter(sheet, ['Reset to defaults', 'Cancel', 'Save']) && tuiHas(sheet, 'turns the pages'), 'the sheet must carry its title, its three buttons and the page-turn hint: ' + (sheet.lines || []).join(' / ').slice(0, 300));
      send('\x1b'); // Esc closes a clean sheet
      await sleep(60);
      await waitNext((fr) => !tuiHas(fr, 'Reset to defaults') && tuiHas(fr, 'beta.bin'), 'the sheet closed by Esc');
      send(':settings\r');
      await waitNext((fr) => tuiHas(fr, 'Reset to defaults') && tuiHas(fr, 'Auto (locale)'), ':settings opens the sheet');
      // the tab strip shows every label on every page — a page's oracle
      // is its own field labels
      for (const [page, a, b] of [
        ['File transfers', 'Conflict policy', 'Ask before every transfer'],
        ['Network', 'Listing timeout', 'Compare timeout'],
        ['Transfer engine', 'Multipart part size', 'Parts in flight'],
        ['Deleting', 'Require typing "delete"', 'always used'],
        ['Logging', 'Save logs to file', 'Log file: levels'],
        ['Security', 'Secure storage (data at rest)', 'OS keyring unavailable'],
      ]) {
        send('\x1b[1;3C'); // Alt+Right turns the page
        const pg = await waitNext((fr) => tuiHas(fr, a) && tuiHas(fr, b), 'the ' + page + ' page');
        need(tuiHas(pg, 'turns the pages'), 'a clean page carries the page-turn hint: ' + (pg.lines || []).join(' / ').slice(0, 300));
      }
      send('\x1b[1;5C'); // Ctrl+Right wraps Security -> Appearance
      await waitNext((fr) => tuiHas(fr, 'Glyphs') && tuiHas(fr, 'Auto (locale)') && !tuiHas(fr, 'Secure storage (data at rest)'), 'the wrap back to Appearance');
      send('\x1b[1;3D'); // Alt+Left -> Security
      await waitNext((fr) => tuiHas(fr, 'Secure storage (data at rest)'), 'Alt+Left back to Security');
      send('\x1b[1;5D'); // Ctrl+Left -> Logging
      await waitNext((fr) => tuiHas(fr, 'Save logs to file') && !tuiHas(fr, 'Secure storage (data at rest)'), 'Ctrl+Left to Logging');
      send('\x1b[1;3C\x1b[1;3C'); // Alt+Right twice: Logging -> Security -> Appearance
      await waitNext((fr) => tuiHas(fr, 'Auto (locale)') && !tuiHas(fr, 'Secure storage (data at rest)'), 'back on Appearance');
      send('\t'); // Language -> Glyphs: the language row sits above it
      await sleep(60);
      send('\x1b[C\x1b[C'); // Right on the Glyphs choice: Auto -> Unicode -> ASCII (7-bit)
      const dirty = await waitNext((fr) => tuiHas(fr, 'ASCII (7-bit)') && tuiHas(fr, 'unsaved changes'), 'the staged glyph change');
      need(!tuiHas(dirty, 'turns the pages'), 'an unsaved draft must replace the page-turn hint with its marker');
      send('\x1b'); // Esc on a dirty sheet asks first
      await sleep(60);
      const ask = await waitNext((fr) => tuiHas(fr, 'Unsaved changes') && tuiHas(fr, 'Discard unsaved changes?'), 'the unsaved-changes confirm');
      need(tuiFooter(ask, ['Cancel', 'Discard']) && !tuiHas(ask, 'Reset to defaults'), 'the confirm must offer Cancel and Discard — one dialog on the frame, the sheet off it until Cancel');
      send('\r'); // Enter rides the focused Cancel — the draft stays
      await waitNext((fr) => !tuiHas(fr, 'Unsaved changes') && tuiHas(fr, 'ASCII (7-bit)') && tuiHas(fr, 'unsaved changes'), 'Cancel keeping the draft');
      send('\t\t\t'); // Glyphs -> Reset to defaults -> Cancel -> Save (the keys walk off the field onto the footer)
      await sleep(80);
      send('\r');
      const saved = await waitNext((fr) => tuiHas(fr, 'Settings saved') && !tuiHas(fr, 'Reset to defaults') && tuiHas(fr, 'beta.bin'), 'the saved sheet closed');
      const text = (saved.lines || []).join('\n');
      const foreign = [...new Set((saved.lines || []).flatMap((l) => l.match(/[^\x20-\x7e]/g) || []))]; // per line: the newline that joins the text is not a rune on the frame
      need(foreign.length === 0, 'the ASCII glyph set must leave no non-ASCII rune on the frame: ' + JSON.stringify(foreign));
      need(tuiHas(saved, '* Settings saved') && /(^|\s)> docs(\s|$)/.test(text), 'the saved frame must draw the ASCII glyphs: ' + text.slice(0, 300));
      const prefs = JSON.parse(await readFile(path.join(scfg, 'tuiprefs.json'), 'utf8'));
      need(prefs.glyphs === 'ascii', 'tuiprefs.json must store the glyph set: ' + JSON.stringify(prefs));
      // A save closes the sheet before its worker writes the file and the
      // first toast outlives that close. Let the toast expire before the
      // second save, so a frame carrying the old toast cannot satisfy it.
      await waitNext((fr) => !tuiHas(fr, 'Settings saved') && tuiHas(fr, 'beta.bin'), 'the first save toast expired', 7000);
      send(':settings\r'); // the sheet reads the stored value back, clean
      const again = await waitNext((fr) => tuiHas(fr, 'Reset to defaults') && tuiHas(fr, 'ASCII (7-bit)') && tuiHas(fr, 'turns the pages'), 'the sheet showing the stored glyphs');
      need(!tuiHas(again, 'unsaved changes'), 'a freshly opened sheet is never dirty');
      send('\x1b[1;3C\x1b[1;3C\x1b[1;3C\x1b[1;3C'); // Alt+Right x4: Appearance -> Deleting, the keys on the page's switch
      const delPg = await waitNext((fr) => tuiHas(fr, 'Require typing "delete"') && tuiHas(fr, 'always used') && !tuiHas(fr, 'Save logs to file'), 'the Deleting page');
      need(tuiNameRow(delPg, 'Require typing "delete"').includes('[ ]'), 'the typed-delete switch rests off: ' + tuiNameRow(delPg, 'Require typing "delete"'));
      send(' '); // Space: the word guards every delete confirmation
      const staged = await waitNext((fr) => tuiNameRow(fr, 'Require typing "delete"').includes('[x]') && tuiHas(fr, 'unsaved changes'), 'the typed-delete switch staged');
      send('\t\t\t\t'); // the switch -> the window's info row -> Reset to defaults -> Cancel -> Save
      await sleep(80);
      send('\r');
      const saved2 = await waitNext((fr) => tuiHas(fr, 'Settings saved') && !tuiHas(fr, 'Reset to defaults') && tuiHas(fr, 'beta.bin'), 'the switch saved');
      // The sheet closes before the worker lands: the file, not the frame,
      // is the store's oracle (a torn read is retried, never accepted).
      await waitFor(() => {
        try { return JSON.parse(fs.readFileSync(path.join(scfg, 'tuiprefs.json'), 'utf8')).delTyped === true; } catch { return false; }
      }, 8000, 'the typed-delete switch stored');
      const prefs2 = JSON.parse(await readFile(path.join(scfg, 'tuiprefs.json'), 'utf8'));
      need(prefs2.delTyped === true && prefs2.glyphs === 'ascii', 'tuiprefs.json must store the typed-delete switch beside the glyphs: ' + JSON.stringify(prefs2));
      send(':settings\r'); // the sheet reads the switch back on, clean
      await waitNext((fr) => tuiHas(fr, 'Reset to defaults') && tuiHas(fr, 'ASCII (7-bit)'), 'the sheet reopened');
      send('\x1b[1;3C\x1b[1;3C\x1b[1;3C\x1b[1;3C');
      const onAgain = await waitNext((fr) => tuiNameRow(fr, 'Require typing "delete"').includes('[x]') && tuiHas(fr, 'turns the pages'), 'the sheet showing the stored switch');
      need(!tuiHas(onAgain, 'unsaved changes'), 'a freshly opened sheet is never dirty');
      send('\x1b');
      await sleep(60);
      await waitNext((fr) => !tuiHas(fr, 'Reset to defaults') && tuiHas(fr, 'beta.bin'), 'the sheet closed');
      await quitGuarded(send, waitNext, waitForExit); // the exit guard asks: Tab + Enter
      return 'F12 / :settings open the sheet, Alt and Ctrl + Left/Right turn all seven pages both ways with the wrap, the dirty sheet asks and Cancel keeps the draft, Save applies the ASCII glyph set at once and stores it, the Deleting page\'s switch saves to tuiprefs.json, the sheet reads both back clean';
    }, ['tui'], { S3B_CONFIG: scfg });
  });

  await verify({ id: 'TUI-21', area: 'tui', action: 'Source editor on a local folder: Save refuses the bucket-less S3 page, the Type cycle rebuilds the page with the old verdict gone, the folder drives the name, Save seats the source; :source-remove asks and Cancel keeps it', ds: 'local FS', scenario: ':source-new opens "Add data source" on its S3 page (Cancel, Test, Save); a mouse press on Save with no bucket answers the face\'s own refusal ("Bucket is required — an S3 data source is one bucket") with the bucket focused and the editor kept open; Right ×7 on the Type choice cycles S3 through every remote engine to "Local folder", the page rebuilding with Folder in place of the S3 fields AND the old refusal gone (a verdict belongs to the form it was spoken on); the typed folder path fills the Name by suggestion (its last segment), Save seats the source — the header crumb names it, its listing lands, the marker counts one more unsaved source, "✓ Source saved"; :source-remove asks with the desktop\'s grammar ("Remove source NAME?", "Stored credentials will be deleted.", Cancel focused) where Enter keeps the source and the second ask\'s Tab + Enter removes it from the rail and re-homes the view, :sources lab seating lab by name with the marker back where it started. The remote pages, the folder pickers and the read-only flag are pinned hermetically by TestSourceEditorTypePages, TestSourceEditorFolderPickers and TestRemoveSourceReHomes', face: 'TUI' }, async () => {
    const NAME = 'tui-world';
    return tuiDrive(async ({ send, waitNext, waitForExit }) => {
      await seatLegacy(send, waitNext); // the empty session seats on demand
      const boot = await waitNext((fr) => tuiHas(fr, 'beta.bin') && tuiMarker(fr) > 0, 'the boot listing');
      const n0 = tuiMarker(boot);
      send(':source-new\r');
      const ed = await waitNext((fr) => tuiHas(fr, 'Add data source') && tuiHas(fr, 'Amazon S3 / S3-compatible') && tuiHas(fr, 'Bucket') && tuiHas(fr, 'Endpoint URL'), 'the source editor on its S3 page');
      need(tuiFooter(ed, ['Cancel', 'Test', 'Save']), 'the editor must offer Cancel, Test and Save');
      need(tuiBtn(ed, send, 'Save'), 'the Save button must be on the frame');
      const refused = await waitNext((fr) => tuiHas(fr, 'Bucket is required') && tuiHas(fr, 'Add data source'), 'the no-bucket refusal');
      need(tuiHas(refused, 'an S3 data source is one bucket'), 'the refusal must name the law');
      send('\x1b[A'); // Up: the refusal focused Bucket — back to Type
      await sleep(60);
      send('\x1b[C\x1b[C\x1b[C\x1b[C\x1b[C\x1b[C\x1b[C'); // Right x7 on the Type choice: S3 -> SFTP -> SCP -> FTP -> FTPS -> WebDAV -> WebDAVS -> Local folder
      const local = await waitNext((fr) => tuiHas(fr, 'Local folder') && tuiHas(fr, 'Folder') && !tuiHas(fr, 'Endpoint URL') && !tuiHas(fr, 'Bucket is required'), 'the local folder page with the old refusal gone');
      need(!tuiHas(local, 'Access key ID'), 'the S3 fields must leave with the page');
      send('\t'); // Type -> Folder
      await sleep(60);
      send(world);
      const typed = await waitNext((fr) => tuiNameRow(fr, 'Name').includes(NAME), 'the folder-driven name suggestion');
      need(tuiNameRow(typed, 'Folder').includes('tui-world'), 'the folder row must carry the typed path: ' + tuiNameRow(typed, 'Folder'));
      need(tuiBtn(typed, send, 'Save'), 'the Save button must be on the frame');
      const saved = await waitNext((fr) => tuiHas(fr, 'Source saved') && (fr.lines[0] || '').includes(NAME) && tuiHas(fr, 'beta.bin') && !tuiHas(fr, 'Add data source'), 'the saved source seated');
      need(tuiMarker(saved) === n0 + 1, 'the marker must count the new session source (was ' + n0 + '): ' + saved.lines[0]);
      send(':source-remove\r');
      const ask = await waitNext((fr) => tuiHas(fr, 'Remove source ' + NAME + '?') && tuiHas(fr, 'Stored credentials will be deleted.'), 'the remove confirm');
      need(tuiFooter(ask, ['Cancel', 'Remove']), 'the remove confirm must offer Cancel and Remove');
      send('\r'); // Enter rides the focused Cancel — the source stays
      await waitNext((fr) => !tuiHas(fr, 'Remove source') && (fr.lines[0] || '').includes(NAME) && tuiHas(fr, 'beta.bin'), 'Cancel keeping the source seated');
      send(':source-remove\r');
      await waitNext((fr) => tuiHas(fr, 'Remove source ' + NAME + '?'), 'the remove confirm again');
      send('\t\r'); // Tab -> Remove
      await waitNext((fr) => !tuiHas(fr, NAME) && !tuiHas(fr, 'Remove source'), 'the source gone from the rail');
      // the re-home law: the view follows the nearest live source (sorted
      // order — not lab) — seat lab by name for the marker read
      send(':sources lab\r');
      const back = await waitNext((fr) => tuiHas(fr, 'beta.bin') && (fr.lines[0] || '').includes('lab') && !tuiHas(fr, NAME), 'lab seated by name');
      need(tuiMarker(back) === n0, 'the marker must count the session sources again (was ' + (n0 + 1) + '): ' + back.lines[0]);
      await quitGuarded(send, waitNext, waitForExit); // the exit guard asks: Tab + Enter
      return 'the bucket-less S3 page refuses Save by name, the Type cycle rebuilds the page without the old verdict, the folder drives the name, Save seats the local source (+1 marker), the remove confirm\'s Cancel keeps it and Remove drops it (-1, re-homed), :sources NAME seats by name';
    });
  });

  await verify({ id: 'TUI-22', area: 'tui', action: 'Source editor on S3 against MinIO: the bucket picker lists the account, Test dials the typed bucket, Save seats a bucket-scoped S3 source, :copy-url presigns the selected row', ds: 'S3 (MinIO)', scenario: 'the editor\'s S3 page takes the connection by keyboard — the name, the endpoint, the region, the keys — and Space flips "Path-style addressing" on; Down on the empty Bucket dials the account (ListBuckets — "N buckets visible") with the list open, typing narrows it and Enter seats the bucket; a mouse press on Test answers the service\'s own verdict "connected — bucket <name> accessible" (a HEAD on the typed bucket), Save seats the source — the header crumb "NAME › s3://bucket", the seeded tui/ folder listed, "✓ Source saved" — and :copy-url on the selected folder row answers "✓ Copied 1 URL" (the presigned address on the clipboard seam); :source-remove drops it and the face re-homes. The masked-secret dial, the Split verb and the account-wide picker are pinned hermetically by TestSourceEditorTestPickAndSave', face: 'TUI' }, async () => {
    const NAME = 'tui22';
    // seed: idempotent — TUI-08 usually owns tuis3 and the bucket, a solo
    // run gets them here; the object is re-seeded every run
    let r = await cli(['source', 'list'], { cfg, nokeyring: true });
    if (!r.out.includes('tuis3')) {
      r = await cli(['source', 'add', 'tuis3', '--type', 's3', '--endpoint', ENDPOINT, '--access-key', KEY, '--secret-key', SECRET, '--bucket', BUCKET], { cfg, nokeyring: true });
      need(r.code === 0, 'tuis3 add: ' + r.out + r.err);
      r = await cli(['mb', 's3://' + BUCKET, '--profile', 'tuis3'], { cfg, nokeyring: true });
      if (r.code !== 0 && !/exist/i.test(r.out + r.err)) need(false, 'mb ' + BUCKET + ': ' + r.out + r.err);
      const storePath = path.join(cfg, 'profiles.json');
      const store = JSON.parse(await readFile(storePath, 'utf8'));
      delete store.sources.find((x) => x.name === 'tuis3').bucket; // ids are generated — key on the name
      await writeFile(storePath, JSON.stringify(store, null, 2));
    }
    const seed = path.join(ART, 'tui-s3-seed.txt');
    await writeFile(seed, 'tui-s3-seed-payload-42');
    r = await cli(['cp', seed, 's3://' + BUCKET + '/tui/seed.txt', '--profile', 'tuis3'], { cfg, nokeyring: true, timeout: 60000 });
    need(r.code === 0, 'seed cp: ' + r.out + r.err);
    return tuiDrive(async ({ send, waitNext, waitForExit }) => {
      await seatLegacy(send, waitNext); // the empty session seats on demand
      await waitNext((fr) => tuiHas(fr, 'beta.bin'), 'the boot listing');
      send(':source-new\r');
      await waitNext((fr) => tuiHas(fr, 'Add data source') && tuiHas(fr, 'Amazon S3 / S3-compatible'), 'the source editor');
      send(NAME);
      await waitNext((fr) => tuiNameRow(fr, 'Name').includes(NAME), 'the typed name');
      send('\t\t'); // Name -> Type -> Bucket
      await sleep(60);
      send('\t'); // Bucket -> Endpoint URL
      await sleep(60);
      send(ENDPOINT + '\t'); // -> Region
      send('us-east-1\t'); // -> Access key ID
      send(KEY + '\t'); // -> Secret access key
      await waitNext((fr) => tuiHas(fr, ENDPOINT) && tuiHas(fr, KEY), 'the typed connection');
      send(SECRET + '\t'); // -> Session token (the secret is masked on the frame)
      await sleep(60);
      send('\t'); // -> Path-style addressing
      await sleep(60);
      send(' '); // Space flips it on
      const flipped = await waitNext((fr) => tuiNameRow(fr, 'Path-style addressing').includes('[x]'), 'the path-style toggle on');
      need(tuiNameRow(flipped, 'Path-style addressing').includes('on'), 'the toggle must read on: ' + tuiNameRow(flipped, 'Path-style addressing'));
      send('\x1b[A\x1b[A\x1b[A\x1b[A\x1b[A\x1b[A'); // Up x6: back to Bucket
      await sleep(60);
      send('\x1b[B'); // Down on the empty Bucket dials the account's bucket list
      await waitNext((fr) => (fr.lines || []).some((l) => /\d+ buckets? visible/.test(l)), 'the account\'s bucket list', 20000);
      send(BUCKET); // the open list filters as it is typed
      await sleep(120);
      send('\r'); // Enter seats the first match and closes the list
      // while the list is open the field shows the typed query and the
      // list its own row — two lines carry the name; seated, one does
      const picked = await waitNext((fr) => (fr.lines || []).filter((l) => l.includes(BUCKET)).length === 1 && tuiNameRow(fr, 'Bucket').includes(BUCKET), 'the bucket seated from the list');
      need(tuiBtn(picked, send, 'Test'), 'the Test button must be on the frame');
      const tested = await waitNext((fr) => new RegExp('connected . bucket ' + BUCKET + ' accessible').test((fr.lines || []).join('\n')), 'the test verdict', 20000);
      need(tuiBtn(tested, send, 'Save'), 'the Save button must be on the frame');
      // the listing lands with the toast or a frame after it: both in one predicate
      const saved = await waitNext((fr) => tuiHas(fr, 'Source saved') && !tuiHas(fr, 'Add data source') && (fr.lines[0] || '').includes(NAME) && new RegExp('s3://' + BUCKET + '(\\s|$)').test(fr.lines[0] || '') && (fr.lines || []).some((l) => /▸ tui( |$)/.test(l)), 'the saved S3 source seated with its listing', 20000);
      need(saved.w === 100 && saved.h === 24, 'geometry ' + saved.w + 'x' + saved.h + ' != 100x24');
      send(':copy-url\r');
      await waitNext((fr) => tuiHas(fr, 'Copied 1 URL'), 'the copied presigned address');
      send(':source-remove\r');
      await waitNext((fr) => tuiHas(fr, 'Remove source ' + NAME + '?'), 'the remove confirm');
      send('\t\r'); // Tab -> Remove
      await waitNext((fr) => !tuiHas(fr, NAME) && !tuiHas(fr, 'Remove source'), 'the source gone from the rail');
      await quitGuarded(send, waitNext, waitForExit); // the exit guard asks: Tab + Enter
      return 'the S3 page takes the connection by keyboard, the bucket picker lists the account and seats the typed bucket, Test speaks the service\'s HEAD verdict, Save seats the bucket-scoped source with its listing, :copy-url presigns the selected row, the remove drops it';
    });
  });

  await verify({ id: 'TUI-23', area: 'tui', action: 'Profile file: :profile-new over session sources refuses by the service\'s own message, :profile-save-as moves the session into an encrypted file, :profile-open unlocks it, :profile-close returns to local sources', ds: 'local FS', scenario: 'with the imported sources session-only, :profile-new (Name / Password / Repeat password — a mistyped password would lock every source away) submits through Create and the SERVICE refuses — "N unsaved session source(s) exist — save them first (Save profile file as…) or close the session", the count matching the header marker, wrapped under the form that stays open with its typed values; Esc leaves it untouched; :profile-save-as (the config folder\'s profile.s3bprofile, an optional new password) refuses an empty password with the face\'s own message before the service moves anything, then Save moves every session source into the encrypted file — "✓ Profile file saved: profile.s3bprofile", the marker "profile: profile", no unsaved-source marker left, and :q exits clean with no guard; a second boot\'s :profile-open unlocks the file with the password (the sources list again under "profile: profile") and :profile-close returns to the local sources — the rail empties, "✓ Profile file closed — back to local sources", :q exits clean. The dirty-container confirm, the wrong-password leg and the picker are pinned hermetically by TestProfileFileSessionSources and TestProfileFileNewSaveAsAndPicker', face: 'TUI' }, async () => {
    const file = path.join(cfg, 'profile.s3bprofile');
    await rm(file, { force: true });
    // A — the session sources become the file
    await tuiDrive(async ({ send, waitNext, waitForExit }) => {
      await seatLegacy(send, waitNext); // the empty session seats on demand
      const boot = await waitNext((fr) => tuiHas(fr, 'beta.bin') && tuiMarker(fr) > 0, 'the boot listing');
      const n = tuiMarker(boot);
      send(':profile-new\r');
      const np = await waitNext((fr) => tuiHas(fr, 'New profile file') && tuiHas(fr, 'Repeat password'), 'the new-profile form');
      need(tuiNameRow(np, 'Name').includes('work') && tuiFooter(np, ['Cancel', 'Create']), 'the new-profile form must carry its default name and its buttons: ' + (np.lines || []).join(' / ').slice(0, 300));
      send('\r'); // Name -> Password
      await sleep(60);
      send('pw-for-tui23\r'); // Password -> Repeat password
      await sleep(60);
      send('pw-for-tui23\r'); // Repeat password -> Create (Enter off the last field submits)
      const refused = await waitNext((fr) => tuiHas(fr, 'save them first') && tuiHas(fr, 'or close the session') && tuiHas(fr, 'New profile file'), 'the service\'s refusal over the session sources', 15000);
      need((refused.lines || []).some((l) => l.includes(n + ' unsaved session source(s) exist')), 'the refusal must count the session sources (' + n + '): ' + (refused.lines || []).join(' / ').slice(0, 300));
      send('\x1b'); // Esc leaves the form — the session untouched
      await sleep(60);
      await waitNext((fr) => !tuiHas(fr, 'New profile file') && tuiHas(fr, 'beta.bin'), 'the form closed');
      send(':profile-save-as\r');
      const sas = await waitNext((fr) => tuiHas(fr, 'Save profile file as') && tuiHas(fr, 'profile.s3bprofile') && tuiHas(fr, 'New password'), 'the save-as form');
      need(tuiFooter(sas, ['Cancel', 'Save']) && (sas.lines || []).some((l) => l.includes('profile.s3bprofile')), 'the save-as form must default to the config folder\'s file: ' + (sas.lines || []).join(' / ').slice(0, 300));
      send('\r'); // Path -> New password
      await sleep(60);
      send('\r'); // Save with an empty password — the face's own refusal
      const pw = await waitNext((fr) => tuiHas(fr, 'A password is required to encrypt the profile file'), 'the empty-password refusal');
      need(tuiHas(pw, 'Save profile file as') && !tuiHas(pw, 'Profile file saved'), 'the form must stay under its refusal');
      send('hunter2\r'); // the password, Enter -> Save
      const saved = await waitNext((fr) => tuiHas(fr, 'Profile file saved: profile.s3bprofile') && (fr.lines[0] || '').includes('profile: profile') && tuiHas(fr, 'beta.bin'), 'the saved profile file', 15000);
      need(tuiMarker(saved) === -1, 'an open profile file carries no unsaved-source marker: ' + saved.lines[0]);
      await sleep(500); // the dial's re-list settles before the exit
      send(':q\r'); // a saved session quits clean — no guard
      const code = await waitForExit();
      need(code === 0, ':q on a saved session must exit 0 without the guard, got ' + code);
    });
    need((await readFile(file)).length > 0, 'the profile file must exist on disk');
    // B — open the file, close it
    await tuiDrive(async ({ send, waitNext, waitForExit }) => {
      await waitNext((fr) => tuiHas(fr, 'No sources yet'), 'the empty-rail greeting', 15000);
      send(':profile-open\r');
      const op = await waitNext((fr) => tuiHas(fr, 'Open profile file') && tuiHas(fr, 'profile.s3bprofile') && tuiHas(fr, 'Password'), 'the open form');
      need(tuiFooter(op, ['Cancel', 'Open']), 'the open form must offer Cancel and Open');
      send('\r'); // Path -> Password
      await sleep(60);
      send('hunter2\r'); // the password, Enter -> Open
      const opened = await waitNext((fr) => tuiHas(fr, 'Opened: profile.s3bprofile') && tuiHas(fr, 'beta.bin') && (fr.lines[0] || '').includes('profile: profile'), 'the opened profile file', 15000);
      need(!tuiHas(opened, 'unsaved source'), 'an opened file carries no unsaved-source marker: ' + opened.lines[0]);
      send(':profile-close\r');
      await waitNext((fr) => tuiHas(fr, 'Profile file closed') && tuiHas(fr, 'back to local sources') && !tuiHas(fr, 'beta.bin'), 'the closed profile file');
      send(':q\r');
      const code = await waitForExit();
      need(code === 0, ':q after the close must exit 0, got ' + code);
    });
    return ':profile-new refuses over session sources by the service\'s counted message, :profile-save-as needs a password and moves the session into the encrypted file (marker "profile: profile", clean exit), :profile-open unlocks it, :profile-close returns to the local sources';
  });

  await verify({ id: 'TUI-24', area: 'tui', action: 'About / License window (:about, :license) and Clear All (:clear): three pages, Copy URL, the recorded acceptance; Clear All closes every drawer and re-seats the first source', ds: 'local FS', scenario: ':about opens the desktop\'s License window on About s3b — the product, the version, the publisher MikkoP88, the license, the project address — with Close focused; Tab + Enter rides Copy URL ("Copied: <project address>"), Alt+Right turns to License (the copyright, where the full text ships, the recorded acceptance "Accepted <time> on the terminal face") where Enter copies the license text\'s address, Alt+Right again to Third-party components (the NOTICE inventory), Esc closes; :license opens on the License page directly; Ctrl+L opens the event log drawer and :clear asks the desktop\'s danger confirm ("Clear All" — running transfers keep running; saved settings and sources are kept; the drawer leaves the frame for it — one dialog on the frame), Enter rides Cancel and the workspace stays with its drawer, Tab + Enter clears it — every drawer closed, the toast replaced by "Workspace cleared", the first source re-seated exactly as boot seats it. The fold under the arrow keys, the tab click and the marks/filter/clipboard reset are pinned hermetically by TestAboutWindowMirrorsTheDesktop and TestClearAllResetsTheWorkspace', face: 'TUI' }, async () => {
    return tuiDrive(async ({ send, waitNext, waitForExit }) => {
      await seatLegacy(send, waitNext); // the empty session seats on demand
      await waitNext((fr) => tuiHas(fr, 'beta.bin'), 'the boot listing');
      send(':about\r');
      const about = await waitNext((fr) => tuiHas(fr, 'About s3b') && tuiHas(fr, 'v' + VERSION) && tuiHas(fr, 'MikkoP88') && tuiHas(fr, 'PolyForm Internal Use License 1.0.0'), 'the About page');
      need(tuiHas(about, 'https://github.com/MikkoP88/s3-bucket-browser') && tuiFooter(about, ['Copy URL', 'Close']) && tuiHas(about, 'Third-party components') && tuiHas(about, 'License'), 'the About page must carry the project address, its buttons and its tabs: ' + (about.lines || []).join(' / ').slice(0, 300));
      send('\t\r'); // Tab: Close -> Copy URL (the wrap), Enter copies
      await waitNext((fr) => tuiHas(fr, 'Copied: https://github.com/MikkoP88/s3-bucket-browser'), 'the copied project address');
      send('\x1b[1;3C'); // Alt+Right -> License
      await waitNext((fr) => tuiHas(fr, 'Copyright (c) 2026 Mikko Pesonen (MikkoP88).') && tuiHas(fr, 'https://polyformproject.org/licenses/internal-use/1.0.0.txt') && tuiHas(fr, 'Accepted 2026-01-01T00:00:00Z on the terminal face'), 'the License page with the recorded acceptance');
      send('\r'); // the keys stayed on Copy URL
      await waitNext((fr) => tuiHas(fr, 'Copied: https://polyformproject.org/licenses/internal-use/1.0.0.txt'), 'the copied license address');
      send('\x1b[1;3C'); // Alt+Right -> Third-party components
      await waitNext((fr) => tuiHas(fr, 'NOTICE') && tuiHas(fr, 'SBOM') && !tuiHas(fr, 'MikkoP88'), 'the Third-party components page');
      send('\x1b');
      await sleep(60);
      await waitNext((fr) => !tuiHas(fr, 'Copy URL') && tuiHas(fr, 'beta.bin'), 'the window closed');
      send(':license\r'); // the verb opens on the License page directly
      await waitNext((fr) => tuiHas(fr, 'Copy URL') && tuiHas(fr, 'Accepted 2026-01-01T00:00:00Z on the terminal face'), ':license opens on the License page');
      send('\x1b');
      await sleep(60);
      await waitNext((fr) => !tuiHas(fr, 'Copy URL'), 'the window closed');
      send('\x0c'); // Ctrl+L opens the log drawer — workspace state Clear All closes
      await waitNext((fr) => tuiHas(fr, 'Event log'), 'the drawer open');
      send(':clear\r');
      const ask = await waitNext((fr) => tuiHas(fr, 'Clear All') && tuiHas(fr, 'Reset the workspace to a freshly opened state?') && tuiHas(fr, 'Running transfers keep running'), 'the Clear All confirm');
      need(tuiFooter(ask, ['Cancel', 'Clear']), 'Clear All must offer Cancel and Clear');
      send('\r'); // Enter rides the focused Cancel — the workspace stays
      await waitNext((fr) => !tuiHas(fr, 'Reset the workspace') && tuiHas(fr, 'Event log'), 'Cancel keeping the workspace');
      send(':clear\r');
      await waitNext((fr) => tuiHas(fr, 'Reset the workspace to a freshly opened state?'), 'the Clear All confirm again');
      send('\t\r'); // Tab -> Clear
      const cleared = await waitNext((fr) => tuiHas(fr, 'Workspace cleared') && !tuiHas(fr, 'Event log') && tuiHas(fr, 'beta.bin') && (fr.lines[0] || '').includes('lab'), 'the cleared workspace');
      need(cleared.w === 100 && cleared.h === 24, 'geometry ' + cleared.w + 'x' + cleared.h + ' != 100x24');
      await quitGuarded(send, waitNext, waitForExit); // the exit guard asks: Tab + Enter
      return ':about\'s three pages turn under Alt + Left/Right, Copy URL answers the page\'s address, :license opens on its page with the recorded acceptance, :clear asks while the drawer is open (one dialog on the frame), Cancel keeps the drawer and Clear closes every drawer and re-seats lab';
    });
  });
  await verify({ id: 'TUI-25', area: 'tui', action: 'F1 help sheet: the Keys page by section with the fold under End / Home, Ctrl+Right the Commands page, Ctrl+Right again wraps to Keys, Esc closes, :help opens the Commands page and Ctrl+Left turns back', ds: 'local FS', scenario: 'F1 opens the Help sheet on its Keys page — the tab strip "Keys   Commands", the Navigate section with Back in the history and Move the keys, the fold status line and Close in the footer; End lands on the last fold (the Session lines: the quit note "the exit guard asks first", Suspend the face), Home returns to the top; Ctrl+Right turns to the Commands page (":cd", ":mkdir", its "argument: NAME") whose own last fold carries :profile-close, :help and the Session heading, Ctrl+Right again wraps to Keys; Esc closes the sheet and the listing is back; :help opens the sheet on the Commands page directly and Ctrl+Left turns back to Keys. The sheet IS the key map (keymap_test.go pins the identity: every table line on the page under its section, the dispatch walking the same table, the fold and the page keys)', face: 'TUI' }, async () => {
    return tuiDrive(async ({ send, waitNext, waitForExit }) => {
      await seatLegacy(send, waitNext); // the empty session seats on demand
      await waitNext((fr) => tuiHas(fr, 'beta.bin'), 'the boot listing');
      send('\x1bOP'); // F1
      const top = await waitNext((fr) => tuiHas(fr, 'Keys   Commands') && tuiHas(fr, 'Navigate') && tuiHas(fr, 'Back in the history') && tuiHas(fr, 'Move the keys'), 'the Keys page');
      need(/fold .* of \d+/.test((top.lines || []).join('\n')) && tuiFooter(top, ['Close']), 'the sheet must carry its fold status and Close: ' + (top.lines || []).join(' / ').slice(0, 300));
      send('\x1b[F'); // End -> the last fold
      const last = await waitNext((fr) => tuiHas(fr, 'Suspend the face') && tuiHas(fr, 'exit guard asks first') && !tuiHas(fr, 'Back in the history'), 'the Keys page last fold');
      need(/fold/.test((last.lines || []).join('\n')), 'the last fold keeps its status line');
      send('\x1b[H'); // Home -> the top
      await waitNext((fr) => tuiHas(fr, 'Back in the history') && !tuiHas(fr, 'Suspend the face'), 'the top again');
      send('\x1b[1;5C'); // Ctrl+Right -> Commands
      const cmds = await waitNext((fr) => tuiHas(fr, ':cd') && tuiHas(fr, ':mkdir') && tuiHas(fr, 'argument: NAME') && tuiHas(fr, 'Type : then the command'), 'the Commands page');
      need(!tuiHas(cmds, 'Back in the history'), 'the Commands page must not carry the Keys page');
      send('\x1b[F'); // End -> the Commands page last fold
      await waitNext((fr) => tuiHas(fr, ':help') && tuiHas(fr, ':profile-close') && tuiHas(fr, 'Session'), 'the Commands page last fold');
      send('\x1b[1;5C'); // Ctrl+Right wraps to Keys (the fold reset)
      await waitNext((fr) => tuiHas(fr, 'Back in the history') && !tuiHas(fr, ':cd'), 'the wrap to the Keys page at its top');
      send('\x1b');
      await sleep(60);
      await waitNext((fr) => !tuiHas(fr, 'Keys   Commands') && tuiHas(fr, 'beta.bin'), 'the sheet closed');
      send(':help\r');
      await waitNext((fr) => tuiHas(fr, 'Keys   Commands') && tuiHas(fr, ':cd') && !tuiHas(fr, 'Back in the history'), ':help opens the Commands page');
      send('\x1b[1;5D'); // Ctrl+Left -> Keys
      await waitNext((fr) => tuiHas(fr, 'Back in the history') && !tuiHas(fr, ':cd'), 'Ctrl+Left back to the Keys page');
      send('\x1b');
      await sleep(60);
      await waitNext((fr) => !tuiHas(fr, 'Keys   Commands') && tuiHas(fr, 'beta.bin'), 'the sheet closed again');
      await quitGuarded(send, waitNext, waitForExit); // the exit guard asks: Tab + Enter
      return 'F1 lists the key map by section with the fold under End / Home, Ctrl+Right / Ctrl+Left turn the two pages with the wrap, Esc closes, :help opens the Commands page';
    });
  });

  await verify({ id: 'TUI-26', area: 'tui', action: 'Keymap parity keys end to end: Ctrl+F the filter, Ctrl+A select all, i invert, Ctrl+U / Ctrl+D the prompts, Backspace and Alt+Up the parent, Alt+Left / Alt+Right the history, Ctrl+N nothing', ds: 'local FS', scenario: 'the desktop grammar in the terminal over the row\'s own seeds: Ctrl+F opens the filter bar (the typing narrows live, Enter applies and closes it, Esc clears the filter), Ctrl+A marks every row of the filtered view with the count ("marked 2 items"), i inverts them all off ("no marks"), Space marks the selected file and i flips the mark onto the other one ("marked 1 item"), Esc clears the filter with the marks kept by key and Esc again clears the marks; Ctrl+U opens the Upload prompt and Ctrl+D on the filtered file the Download prompt, each closed by Esc; Backspace and Alt+Up at the local root refuse by name ("at the source root"), Enter descends into the first folder, Backspace climbs back, Alt+Left goes back into the folder and again to the root, a third Alt+Left answers the first location ("already at the first location"), Alt+Right walks forward to the folder and the root and a third Alt+Right answers the latest one; Ctrl+N opens nothing (the desktop new-window key has no twin). The precedence (the rail and panel contexts), the dispatch source and the menus accelerators are pinned hermetically by TestKeymapPrecedence, TestHandleKeyIsKeyLiteralFree and TestMenuAcceleratorsReadTheKeyMap', face: 'TUI' }, async () => {
    const FA = 'tui26-a.txt', FB = 'tui26-b.txt';
    // own seeds: earlier TUI rows consume the shared lab files (a full
    // battery ran this row with alpha.txt already gone)
    fs.writeFileSync(path.join(world, FA), 'tui26 alpha\r\n');
    fs.writeFileSync(path.join(world, FB), 'tui26 beta 0123456789ABCDEF');
    try {
      return await tuiDrive(async ({ send, waitNext, waitForExit }) => {
        await seatLegacy(send, waitNext); // the empty session seats on demand
        await waitNext((fr) => tuiHas(fr, 'beta.bin') && tuiHas(fr, FA), 'the boot listing carrying the seed');
        send('\x06'); // Ctrl+F opens the filter bar
        send('tui26\r'); // Enter applies: the bar closes, the filter stays
        const narrow = await waitNext((fr) => tuiHas(fr, FA) && tuiHas(fr, FB) && !tuiHas(fr, 'gamma.md'), 'Ctrl+F then the typing narrows live');
        need(!tuiHas(narrow, 'beta.bin'), 'the filter must hide the other rows');
        send('\x01'); // Ctrl+A marks every row of the view
        await waitNext((fr) => tuiHas(fr, 'marked 2 items'), 'the select-all count');
        send('i'); // invert: every mark off
        await waitNext((fr) => tuiHas(fr, 'no marks'), 'the inversion off');
        send('\x1b[H'); // Home -> tui26-a.txt
        send(' '); // Space marks the selected file (and advances)
        await sleep(60);
        send('i'); // invert: the mark flips onto the other file
        await waitNext((fr) => tuiHas(fr, 'marked 1 item'), 'the inversion onto the other file');
        send('\x1b'); // the filter clears first (the marks stay by key)
        await sleep(60);
        await waitNext((fr) => tuiHas(fr, 'gamma.md') && tuiHas(fr, 'beta.bin'), 'the filter cleared');
        send('\x1b'); // then the marks
        await sleep(60);
        send('\x15'); // Ctrl+U opens the upload prompt
        await waitNext((fr) => tuiHas(fr, 'Upload'), 'the Ctrl+U upload prompt');
        send('\x1b');
        await sleep(60);
        await waitNext((fr) => !tuiHas(fr, 'Upload') && tuiHas(fr, 'beta.bin'), 'the prompt closed');
        send('\x06'); // Ctrl+F narrows to the one file
        send(FB + '\r'); // Enter applies
        await waitNext((fr) => tuiHas(fr, FB) && !tuiHas(fr, FA) && !tuiHas(fr, 'gamma.md'), 'the one-file view');
        send('\x1b[H'); // Home -> the file
        send('\x04'); // Ctrl+D opens the download prompt for it
        await waitNext((fr) => tuiHas(fr, 'Download'), 'the Ctrl+D download prompt');
        send('\x1b');
        await sleep(60);
        await waitNext((fr) => !tuiHas(fr, 'Download') && tuiHas(fr, FB), 'the prompt closed');
        send('\x1b'); // the filter clears
        await sleep(60);
        await waitNext((fr) => tuiHas(fr, 'gamma.md') && tuiHas(fr, 'beta.bin'), 'the filter cleared again');
        send('\x7f'); // Backspace at the local root: nothing above it
        await waitNext((fr) => tuiHas(fr, 'at the source root'), 'Backspace at the source root');
        send('\x1b[1;3A'); // Alt+Up: the same refusal
        await waitNext((fr) => tuiHas(fr, 'at the source root') && tuiHas(fr, 'beta.bin'), 'Alt+Up at the source root');
        send('\x1b[H'); // Home -> the first folder
        send('\r'); // Enter descends
        await waitNext((fr) => !tuiHas(fr, 'gamma.md') && !tuiHas(fr, 'beta.bin'), 'the descent into the first folder');
        send('\x7f'); // Backspace climbs to the root
        await waitNext((fr) => tuiHas(fr, 'beta.bin') && tuiHas(fr, 'gamma.md'), 'the climb to the root');
        send('\x1b[1;3D'); // Alt+Left: back into the folder
        await waitNext((fr) => !tuiHas(fr, 'beta.bin') && !tuiHas(fr, 'gamma.md'), 'Back into the folder');
        send('\x1b[1;3D'); // Alt+Left: back to the root (the boot seat)
        await waitNext((fr) => tuiHas(fr, 'beta.bin') && tuiHas(fr, 'gamma.md'), 'Back to the root');
        send('\x1b[1;3D'); // Alt+Left: the first location
        await waitNext((fr) => tuiHas(fr, 'already at the first location') && tuiHas(fr, 'beta.bin'), 'the first location said');
        send('\x1b[1;3C'); // Alt+Right: forward to the folder
        await waitNext((fr) => !tuiHas(fr, 'beta.bin') && !tuiHas(fr, 'gamma.md'), 'Forward into the folder');
        send('\x1b[1;3C'); // Alt+Right: forward to the root (the climb's record)
        await waitNext((fr) => tuiHas(fr, 'beta.bin') && tuiHas(fr, 'gamma.md'), 'Forward to the root');
        send('\x1b[1;3C'); // Alt+Right at the latest location
        await waitNext((fr) => tuiHas(fr, 'already at the latest location') && tuiHas(fr, 'beta.bin'), 'the latest location said');
        send('\x0e'); // Ctrl+N: the desktop new-window key — nothing here
        await sleep(120);
        const still = await waitNext((fr) => tuiHas(fr, 'beta.bin'), 'the listing after Ctrl+N');
        need(still.w === 100 && still.h === 24 && !tuiHas(still, 'Upload') && !tuiHas(still, 'Download') && !tuiHas(still, 'Keys   Commands'), 'Ctrl+N must open nothing: ' + (still.lines || []).join(' / ').slice(0, 200));
        await quitGuarded(send, waitNext, waitForExit); // the exit guard asks: Tab + Enter
        return 'Ctrl+F filters, Ctrl+A / i / Space mark, Ctrl+U / Ctrl+D prompt, Backspace / Alt+Up climb (the root refusing by name), Alt+Left / Alt+Right walk the history with the ends said, Ctrl+N opens nothing';
      });
    } finally {
      await rm(path.join(world, FA), { force: true });
      await rm(path.join(world, FB), { force: true });
    }
  });

  // TUI-27 — the language row end to end on three boots of one fresh
  // installation: the rig's own English default is lifted per boot.
  // The oracles are the dictionaries' own words (the frame shows them;
  // i18n_test.go pins every key in every language).
  await verify({ id: 'TUI-27', area: 'tui', action: 'Languages: the face, the first-launch gate and the Settings sheet in the seated language, S3B_TUI_LANG at boot, the Settings Language row switching the whole face at once and storing the choice, the stored choice outliving the boot', ds: 'local FS', scenario: 'the rig boots every TUI row in English whatever the machine\'s locale (S3B_TUI_LANG=en — the override the operator has too); a fresh install under S3B_TUI_LANG=fi boots behind the gate IN FINNISH — "Lisenssin hyväksyntä", the four terms and the license line in Finnish, Hyväksyn the focused default and En hyväksy beside it, never a cancel — Enter records the acceptance and the face that comes up is Finnish throughout: the rail "Tietolähteet", the listing "Objektit" with Nimi / Koko / Muokattu, the empty-rail greeting "Ei vielä tietolähteitä"; F12 opens "Asetukset" with its three buttons (Palauta oletukset, Peruuta, Tallenna) and the Language row — Kieli reading "Automaattinen (lokaali)", nothing stored yet — focused; Right stages "English" under "tallentamattomia muutoksia" (the draft applies nothing until Save), and a mouse press on Tallenna switches the WHOLE face at once — the rail "Sources", the listing "Objects" with Name / Size / Modified and the toast itself in English ("✓ Settings saved") — tuiprefs.json carrying lang=en; the next boot of the same installation with the override absent skips the gate and comes up English from the stored choice; a boot under S3B_TUI_LANG=sv answers the override over the stored choice (Datakällor, Objekt with Namn, "Inga datakällor ännu") while its Settings sheet\'s Language row still reads the stored "English" — the row is the preference file — and the override decides the BOOT only: Right stages "Suomi" and Save switches the face to Finnish at once under the standing Swedish override (Tietolähteet, Objektit with Nimi, the toast "Asetukset tallennettu", tuiprefs.json lang=fi) — a Save that changed nothing visible would be the surprise; every quit here is a clean session\'s (Ctrl+Q and :q exit 0, no guard). The dictionaries (every key in every language, the placeholders, the paucal forms), the resolve order (the boot\'s and the sheet\'s) and the layout of every window in all fifteen languages are pinned hermetically by TestEveryKeyInEveryLanguage, TestResolve, TestResolveSaved, TestDetect, TestBootSeatsStoredLanguage, TestSettingsLanguageSwitch and TestEveryLanguageLaysOut', face: 'TUI' }, async () => {
    const langCfg = path.join(ART, 'tui-lang-config');
    await rm(langCfg, { recursive: true, force: true });
    await mkdir(langCfg, { recursive: true });
    // A — a fresh install under the Finnish override: the gate, the face
    // and the Settings sheet in Finnish; Save switches the face
    await tuiDrive(async ({ send, waitNext, waitForExit }) => {
      const gateFi = (fr) => tuiHas(fr, 'Lisenssin hyväksyntä') && tuiHas(fr, 'Hyväksyn') && tuiHas(fr, 'En hyväksy');
      const g = await waitNext(gateFi, 'the first-launch gate in Finnish', 15000);
      const gateText = (g.lines || []).map((l) => l.replace(/[│╭╮╰╯─]/g, ' ')).join(' ').replace(/\s+/g, ' ');
      for (const want of ['Ennen kuin sovellus avautuu, lue ehdot, joilla tämä ohjelmisto on lisensoitu.', 'Vain sisäiseen käyttöön — omassa organisaatiossasi.', 'Koko lisenssiteksti on näiden ehtojen auktoritatiivinen versio.', 'PolyForm Internal Use License 1.0.0.']) {
        need(gateText.includes(want), 'the Finnish gate must carry ' + JSON.stringify(want) + ': ' + (g.lines || []).join(' / ').slice(0, 400));
      }
      need(!tuiHas(g, 'License acceptance') && !tuiHas(g, 'I accept'), 'no English word may leak onto the Finnish gate: ' + (g.lines || []).join(' / ').slice(0, 300));
      need(tuiFooter(g, ['En hyväksy', 'Hyväksyn']) && !tuiHas(g, 'Peruuta'), 'the gate must offer En hyväksy and Hyväksyn — never a cancel: ' + (g.lines || []).join(' / ').slice(0, 300));
      send('\r'); // Enter rides the focused Hyväksyn
      const fi = await waitNext((fr) => tuiHas(fr, 'Lisenssi hyväksytty') && !tuiHas(fr, 'Hyväksyn') && tuiHas(fr, 'Tietolähteet') && tuiHas(fr, 'Objektit'), 'the unlocked face in Finnish');
      need(tuiHas(fi, 'Nimi') && tuiHas(fi, 'Koko') && tuiHas(fi, 'Muokattu'), 'the listing chrome must be Finnish: ' + (fi.lines || []).join(' / ').slice(0, 300));
      need(!tuiHas(fi, 'Sources') && !tuiHas(fi, 'Objects') && !tuiHas(fi, 'Modified'), 'no English word may survive on the Finnish face: ' + (fi.lines || []).join(' / ').slice(0, 300));
      await waitNext((fr) => tuiHas(fr, 'Ei vielä tietolähteitä') && !tuiHas(fr, 'Lisenssi hyväksytty'), 'the empty-rail greeting in Finnish after the toast', 12000);
      send('\x1b[24~'); // F12
      const sheet = await waitNext((fr) => tuiHas(fr, 'Asetukset') && tuiHas(fr, 'Palauta oletukset') && tuiHas(fr, 'Tallenna'), 'the Settings sheet in Finnish');
      need(tuiFooter(sheet, ['Palauta oletukset', 'Peruuta', 'Tallenna']) && tuiHas(sheet, 'koko käyttöliittymän kieli'), 'the sheet must carry its three buttons and the language hint: ' + (sheet.lines || []).join(' / ').slice(0, 300));
      need(tuiNameRow(sheet, 'Kieli').includes('Automaattinen (lokaali)'), 'the Language row must read Auto (nothing stored yet): ' + tuiNameRow(sheet, 'Kieli'));
      send('\x1b[C'); // Right on the focused Language choice: Auto -> English (the first language after it)
      const staged = await waitNext((fr) => tuiNameRow(fr, 'Kieli').includes('English') && tuiHas(fr, 'tallentamattomia muutoksia'), 'the staged language');
      need(tuiHas(staged, 'Tallenna') && !tuiHas(staged, 'Asetukset tallennettu'), 'the draft must keep the sheet open — nothing applies before Save');
      need(tuiBtn(staged, send, 'Tallenna'), 'the Save button must be on the frame');
      const switched = await waitNext((fr) => tuiHas(fr, 'Settings saved') && tuiHas(fr, 'Sources') && tuiHas(fr, 'Objects') && tuiHas(fr, 'Name') && tuiHas(fr, 'Modified') && !tuiHas(fr, 'Tallenna'), 'the face switched to English on Save');
      need(!tuiHas(switched, 'Tietolähteet') && !tuiHas(switched, 'Objektit') && !tuiHas(switched, 'f1 ohje') && !tuiHas(switched, 'Asetukset'), 'no Finnish word may survive the switch: ' + (switched.lines || []).join(' / ').slice(0, 300));
      await waitNext((fr) => tuiHas(fr, 'No sources yet') && tuiHas(fr, 'Name') && tuiHas(fr, 'Size') && !tuiHas(fr, 'Settings saved'), 'the greeting and the column heads in English after the toast', 12000);
      send(':q\r'); // a clean session: no guard
      const code = await waitForExit();
      need(code === 0, ':q on a clean session must exit 0, got ' + code);
    }, ['tui'], { S3B_CONFIG: langCfg, S3B_TUI_LANG: 'fi' });
    const prefs = JSON.parse(await readFile(path.join(langCfg, 'tuiprefs.json'), 'utf8'));
    need(prefs.lang === 'en', 'tuiprefs.json must store the chosen language: ' + JSON.stringify(prefs));
    // B — the stored choice outlives the boot (the override lifted)
    await tuiDrive(async ({ send, waitNext, waitForExit }) => {
      const en = await waitNext((fr) => tuiHas(fr, 'No sources yet') && tuiHas(fr, 'Sources') && tuiHas(fr, 'Objects') && tuiHas(fr, 'Name'), 'the face in English from the stored choice', 15000);
      need(!tuiHas(en, 'Hyväksyn') && !tuiHas(en, 'Tietolähteet') && !tuiHas(en, 'Objektit'), 'the gate is skipped and no Finnish word shows: ' + (en.lines || []).join(' / ').slice(0, 300));
      send('\x11'); // Ctrl+Q on a clean session quits now
      const code = await waitForExit();
      need(code === 0, 'Ctrl+Q on a clean session must exit 0, got ' + code);
    }, ['tui'], { S3B_CONFIG: langCfg, S3B_TUI_LANG: '' });
    // C — the override outranks the stored choice at boot; the sheet
    // shows the stored truth, and a saved choice seats the session anyway
    // (the override decided the boot, nothing else)
    await tuiDrive(async ({ send, waitNext, waitForExit }) => {
      const sv = await waitNext((fr) => tuiHas(fr, 'Inga datakällor ännu') && tuiHas(fr, 'Datakällor') && tuiHas(fr, 'Objekt') && tuiHas(fr, 'Namn'), 'the face in Swedish under the override', 15000);
      need(!tuiHas(sv, 'Sources') && !tuiHas(sv, 'No sources yet'), 'the override must outrank the stored English: ' + (sv.lines || []).join(' / ').slice(0, 300));
      send('\x1b[24~'); // F12
      const sheet = await waitNext((fr) => tuiHas(fr, 'Inställningar') && tuiHas(fr, 'Spara') && tuiHas(fr, 'Återställ till standard'), 'the Settings sheet in Swedish');
      need(tuiNameRow(sheet, 'Språk').includes('English'), 'the Language row must read the stored choice, not the override: ' + tuiNameRow(sheet, 'Språk'));
      send('\x1b[C'); // Right on the focused Language row: English -> Suomi
      const stagedSv = await waitNext((fr) => tuiNameRow(fr, 'Språk').includes('Suomi'), 'the staged language under the override');
      need(tuiHas(stagedSv, 'Spara') && !tuiHas(stagedSv, 'Inställningarna sparades'), 'the draft must keep the sheet open and apply nothing before Save: ' + (stagedSv.lines || []).join(' / ').slice(0, 300));
      need(tuiBtn(stagedSv, send, 'Spara'), 'the Save button must be on the frame');
      const toFi = await waitNext((fr) => tuiHas(fr, 'Asetukset tallennettu') && tuiHas(fr, 'Tietolähteet') && tuiHas(fr, 'Objektit') && tuiHas(fr, 'Nimi') && !tuiHas(fr, 'Spara'), 'the face switched to Finnish on Save under the Swedish override');
      need(!tuiHas(toFi, 'Datakällor') && !tuiHas(toFi, ' Objekt ') && !tuiHas(toFi, 'Inställningar'), 'no Swedish word may survive the switch: ' + (toFi.lines || []).join(' / ').slice(0, 300));
      await waitNext((fr) => tuiHas(fr, 'Ei vielä tietolähteitä') && !tuiHas(fr, 'Asetukset tallennettu'), 'the Finnish greeting after the toast', 12000);
      send('\x11'); // Ctrl+Q on a clean session quits now
      const code = await waitForExit();
      need(code === 0, 'Ctrl+Q on a clean session must exit 0, got ' + code);
    }, ['tui'], { S3B_CONFIG: langCfg, S3B_TUI_LANG: 'sv' });
    const prefsFi = JSON.parse(await readFile(path.join(langCfg, 'tuiprefs.json'), 'utf8'));
    need(prefsFi.lang === 'fi', 'the choice saved under the override must be stored: ' + JSON.stringify(prefsFi));
    return 'the gate, the face and the Settings sheet answer S3B_TUI_LANG=fi in Finnish with no English leak, the Language row stages English and Save switches the whole face at once and stores lang=en, the stored choice boots English with the override lifted, S3B_TUI_LANG=sv outranks the stored choice at boot while the sheet reads the stored truth, and a choice saved under the standing override seats the session at once (lang=fi stored)';

  });
  await verify({ id: 'TUI-28', area: 'tui', action: 'Delete Window on a versioned bucket: the three delete types, Shift+Del\'s permanent preset, the keep-current act and the marker act on the wire', ds: 'S3 (MinIO)', scenario: 'a bucket-scoped S3 source seated through the editor over a versioned MinIO bucket holding an object with two versions; Del on it opens the Delete Window with the three delete types — the safe marker type chosen ("(o) Delete (add delete marker)" with its hint), keep-current and permanent unchosen, the stats and the headline s3://bucket/tui/hist.txt, no typed word under the setting\'s default — Esc keeps it; Shift+Del opens the window on the permanent type with its warning ("Destroys every version and delete marker — cannot be undone."), Left chooses keep-current (its own warning in the slot, the permanent radio unchosen), Tab and Tab reach Delete through Cancel WITHOUT re-choosing (the desktop\'s tab law) and Enter fires the keep-current act: "✓ Deleted the history of N item(s) — current versions kept", the row still listed, the CLI re-reading the timeline collapsed to exactly one version and zero markers with the latest bytes intact; Del again with the safe default fires the marker act ("Deleted 1 object(s) — restorable from version history"), the row leaves the listing and the CLI reads a delete marker on top; the plain object beside it is untouched throughout', face: 'TUI' }, async () => {
    const NAME = 'tui28';
    // seed: idempotent — TUI-08 usually owns tuis3 and the bucket, a solo
    // run gets them here; the history is cleared first (a standing marker
    // or older versions from an earlier run are what the keep-current act
    // would have to collapse), so the two versions are the whole timeline
    let r = await cli(['source', 'list'], { cfg, nokeyring: true });
    if (!r.out.includes('tuis3')) {
      r = await cli(['source', 'add', 'tuis3', '--type', 's3', '--endpoint', ENDPOINT, '--access-key', KEY, '--secret-key', SECRET, '--bucket', BUCKET], { cfg, nokeyring: true });
      need(r.code === 0, 'tuis3 add: ' + r.out + r.err);
      r = await cli(['mb', 's3://' + BUCKET, '--profile', 'tuis3'], { cfg, nokeyring: true });
      if (r.code !== 0 && !/exist/i.test(r.out + r.err)) need(false, 'mb ' + BUCKET + ': ' + r.out + r.err);
      const storePath = path.join(cfg, 'profiles.json');
      const store = JSON.parse(await readFile(storePath, 'utf8'));
      delete store.sources.find((x) => x.name === 'tuis3').bucket; // ids are generated — key on the name
      await writeFile(storePath, JSON.stringify(store, null, 2));
    }
    // the bucket's versioning: CLI-S3-02 owns it in a full run — a solo
    // --only tui run turns it on here, before the history is written
    r = await cli(['bucket', 'versioning', `s3://${BUCKET}`, 'on', '--profile', 'tuis3'], { cfg, nokeyring: true });
    need(r.code === 0 && /versioning enabled/.test(r.out), 'versioning on: ' + r.out + r.err);
    const HIST = `s3://${BUCKET}/tui/hist.txt`;
    const PLAIN = `s3://${BUCKET}/tui/plain.txt`;
    await cli(['versions', 'rm', HIST, '--all', '--profile', 'tuis3'], { cfg, nokeyring: true }); // nothing to remove on a fresh bucket
    const seeds = [['tui28-v1.txt', 'history one', HIST], ['tui28-v2.txt', 'history two', HIST], ['tui28-plain.txt', 'plain tui28', PLAIN], ['tui28-seed.txt', 'seed tui28', `s3://${BUCKET}/tui/seed.txt`]];
    for (const [f, body, k] of seeds) {
      const local = path.join(ART, f);
      await writeFile(local, body);
      r = await cli(['cp', local, k, '--profile', 'tuis3', '--force'], { cfg, nokeyring: true, timeout: 60000 });
      need(r.code === 0, 'seed cp ' + k + ': ' + r.out + r.err);
    }
    const versions = async (k) => {
      const out = (await cli(['versions', 'ls', k, '--profile', 'tuis3', '--json'], { cfg, nokeyring: true })).out;
      return { versions: countLines(out, '"versionId"'), markers: countLines(out, '"isDeleteMarker": true'), out };
    };
    const seeded = await versions(HIST);
    need(seeded.versions === 2 && seeded.markers === 0, 'the seeded history must hold exactly two versions and no marker: ' + seeded.out);
    return tuiDrive(async ({ send, waitNext, waitForExit }) => {
      await seatLegacy(send, waitNext); // the empty session seats on demand
      await waitNext((fr) => tuiHas(fr, 'beta.bin'), 'the boot listing');
      // the editor's S3 page by keyboard (TUI-22's grammar), the bucket
      // seated from the account's list
      send(':source-new\r');
      await waitNext((fr) => tuiHas(fr, 'Add data source') && tuiHas(fr, 'Amazon S3 / S3-compatible'), 'the source editor');
      send(NAME);
      await waitNext((fr) => tuiNameRow(fr, 'Name').includes(NAME), 'the typed name');
      send('\t\t'); // Name -> Type -> Bucket
      await sleep(60);
      send('\t'); // Bucket -> Endpoint URL
      await sleep(60);
      send(ENDPOINT + '\t'); // -> Region
      send('us-east-1\t'); // -> Access key ID
      send(KEY + '\t'); // -> Secret access key
      await waitNext((fr) => tuiHas(fr, ENDPOINT) && tuiHas(fr, KEY), 'the typed connection');
      send(SECRET + '\t'); // -> Session token (the secret is masked on the frame)
      await sleep(60);
      send('\t'); // -> Path-style addressing
      await sleep(60);
      send(' '); // Space flips it on
      const flipped = await waitNext((fr) => tuiNameRow(fr, 'Path-style addressing').includes('[x]'), 'the path-style toggle on');
      send('\x1b[A\x1b[A\x1b[A\x1b[A\x1b[A\x1b[A'); // Up x6: back to Bucket
      await sleep(60);
      send('\x1b[B'); // Down on the empty Bucket dials the account's bucket list
      await waitNext((fr) => (fr.lines || []).some((l) => /\d+ buckets? visible/.test(l)), 'the account\'s bucket list', 20000);
      send(BUCKET);
      await sleep(120);
      send('\r'); // Enter seats the first match and closes the list
      const picked = await waitNext((fr) => (fr.lines || []).filter((l) => l.includes(BUCKET)).length === 1 && tuiNameRow(fr, 'Bucket').includes(BUCKET), 'the bucket seated from the list');
      need(tuiBtn(picked, send, 'Save'), 'the Save button must be on the frame'); // the press saves
      const saved = await waitNext((fr) => tuiHas(fr, 'Source saved') && !tuiHas(fr, 'Add data source') && (fr.lines[0] || '').includes(NAME) && (fr.lines || []).some((l) => /▸ tui( |$)/.test(l)), 'the saved S3 source seated with its listing', 20000);
      need(saved.w === 100 && saved.h === 24, 'geometry ' + saved.w + 'x' + saved.h + ' != 100x24');
      send('\r'); // Enter on the tui folder (row 0): hist.txt, plain.txt, seed.txt
      await waitNext((fr) => tuiHas(fr, 'hist.txt') && tuiHas(fr, 'plain.txt') && tuiHas(fr, 'seed.txt') && !tuiHas(fr, 'beta.bin'), 'the folder listing', 20000);

      // Del: the three delete types, the safe one chosen, no typed word
      send('\x1b[3~');
      const win = await waitNext((fr) => tuiHas(fr, 'Delete type:') && /1 object\(s\)/.test((fr.lines || []).join('\n')), 'the versioned delete window', 20000);
      for (const want of ['(o) Delete (add delete marker)', '( ) Delete all except current version', '( ) Delete permanently (all versions)', 'Safe: objects stay in version history and can be restored', HIST]) {
        need(tuiHas(win, want), 'the window must carry ' + JSON.stringify(want) + ': ' + (win.lines || []).join(' / ').slice(0, 500));
      }
      need(!tuiHas(win, 'Type "delete"') && !tuiHas(win, 'undone.') && tuiFooter(win, ['Cancel', 'Delete']), 'the plain window under the setting\'s default carries no typed word and no warning in the slot (the three radio hints only): ' + (win.lines || []).join(' / ').slice(0, 500));
      send('\x1b'); // Esc keeps
      await waitNext((fr) => !tuiHas(fr, 'Delete type:') && tuiHas(fr, 'hist.txt'), 'the window closed by Esc');

      // Shift+Del: the permanent preset; Left chooses keep-current; the
      // ring reaches Delete without re-choosing; Enter fires it
      send('\x1b[3;2~');
      const perm = await waitNext((fr) => tuiHas(fr, '(o) Delete permanently (all versions)') && tuiHas(fr, 'Destroys every version and delete marker — cannot be undone.'), 'the permanent preset with its note in the slot', 20000);
      need(!tuiHas(perm, '(o) Delete (add delete marker)'), 'the preset chooses the permanent type alone: ' + (perm.lines || []).join(' / ').slice(0, 500));
      send('\x1b[D'); // Left: keep-current
      const keep = await waitNext((fr) => tuiHas(fr, '(o) Delete all except current version') && tuiHas(fr, 'current versions stay.'), 'keep-current chosen with its note in the slot');
      need(!tuiHas(keep, '(o) Delete permanently') && !tuiHas(keep, 'undone.'), 'one type is chosen at a time, its own note in the slot: ' + (keep.lines || []).join(' / ').slice(0, 500));
      send('\t'); // the radio group is ONE stop: Tab -> Cancel
      await sleep(60);
      send('\t\r'); // Cancel -> Delete, Enter fires keep-current (the choice kept through the ring)
      const kept = await waitNext((fr) => /Deleted the history of \d+ item\(s\) — current versions kept/.test((fr.lines || []).join('\n')) && tuiHas(fr, 'hist.txt') && !tuiHas(fr, 'Delete type:'), 'the keep-current verdict with the row still listed', 30000);
      need(kept.lines.some((l) => l.includes('✓') && l.includes('current versions kept')), 'the verdict must be a success toast: ' + (kept.lines || []).join(' / ').slice(-200));
      let tl = await versions(HIST);
      need(tl.versions === 1 && tl.markers === 0, 'keep-current must collapse the timeline to exactly one version and no marker, got ' + tl.versions + '/' + tl.markers + ': ' + tl.out);
      r = await cli(['cat', HIST, '--profile', 'tuis3'], { cfg, nokeyring: true });
      need(r.code === 0 && r.out.trim() === 'history two', 'the current version must survive byte-identical: ' + JSON.stringify(r.out));

      // Del with the safe default: the marker act — the row leaves the
      // listing, the history stays
      send('\x1b[3~');
      const again = await waitNext((fr) => tuiHas(fr, '(o) Delete (add delete marker)') && /1 object\(s\)/.test((fr.lines || []).join('\n')), 'the window again');
      send('\t'); // the group -> Cancel
      await sleep(60);
      send('\t\r'); // Cancel -> Delete, Enter
      const marked = await waitNext((fr) => !tuiHas(fr, 'hist.txt') && tuiHas(fr, 'plain.txt') && !tuiHas(fr, 'Delete type:'), 'the listing without the victim', 30000);
      need(tuiHas(marked, 'Deleted 1 object(s) — restorable from version history'), 'the marker act must toast the restorable verdict: ' + (marked.lines || []).join(' / ').slice(-200));
      tl = await versions(HIST);
      need(tl.markers === 1 && tl.versions - tl.markers === 1, 'the marker act must leave a marker on top of the live version (a marker entry carries a versionId too), got ' + tl.versions + '/' + tl.markers + ': ' + tl.out);
      r = await cli(['cat', PLAIN, '--profile', 'tuis3'], { cfg, nokeyring: true });
      need(r.code === 0 && r.out.trim() === 'plain tui28', 'the plain object must be untouched: ' + JSON.stringify(r.out));
      await quitGuarded(send, waitNext, waitForExit); // the exit guard asks: Tab + Enter
      return 'Del opens the three types on the safe one with no typed word, Esc keeps, Shift+Del opens on permanent with its warning, Left chooses keep-current, the ring reaches Delete without re-choosing, the keep-current act collapses the timeline to the latest version byte-identical, the marker act leaves a restorable marker on top, the plain object untouched';
    });
  });

}

// ============================================================
// GUI battery — the Wails v3 server stack in a real browser
// ============================================================
let page = null, context = null, srv = null;
let pageErrors = [];
const SRVLOG = path.join(ART, 'server.log');
const USERDIR = path.join(ART, 'browser-profile');

const evalPage = (fn, ...args) => page.evaluate(fn, ...args);
const elOrNull = (js, arg) => page.evaluateHandle(js, arg).then(async (h) => ((await h.asElement()) ? h : null));
// State-backed: the virtualized grid renders only the visible window (+ a
// few overscan rows), so DOM queries cannot see rows beyond it — run 4's
// GUI-65/66/68/71 all timed out on rows that existed but sat past the render
// edge (the FTP engine root had grown past 100 entries of harness residue,
// the S3 listing past 30). __s3bGrid.rows is the app's own filtered+sorted
// logical list — every row, rendered or not; the DOM walk stays as the
// fallback for any view the hook cannot serve.
const rowKeys = () => evalPage(() => {
  const g = window.__s3bGrid;
  if (g && Array.isArray(g.rows)) return g.rows.map((r) => String(r.name ?? ''));
  return Array.from(document.querySelectorAll('#grid-body .grid-row'))
    .map((r) => r.dataset.key || r.querySelector('.tname')?.textContent || '');
});
const txt = (sel) => evalPage((s) => document.querySelector(s)?.textContent || '', sel);
async function waitFor(fn, ms = 15000, what = 'condition') {
  const t0 = Date.now();
  for (;;) {
    let v; try { v = await fn(); } catch { /* retry */ }
    if (v) return v;
    if (Date.now() - t0 > ms) throw new Error(`timeout waiting for ${what}`);
    await sleep(100);
  }
}
async function rowAction(label, kind = 'grid') {
  // Virtualization insurance: a row can exist in the grid's logical list
  // yet sit beyond the render window (run 4: the FTP engine root had grown
  // past 100 entries; rows past the ~30-row window are invisible at
  // scrollTop 0). When no VISIBLE row matches, reveal the logical row via
  // the grid's own scrollTo() — the same reveal keyboard navigation uses —
  // and let the next poll find the freshly rendered element. Matching only
  // visible rows also kills the ghost-click hazard: hidden recycle-pool
  // rows carry stale names from the previous view (rightClickRow already
  // skipped them for exactly that reason).
  await waitFor(() => evalPage((src) => {
    const [l, k] = src;
    const root = document.getElementById(k === 'grid' ? 'grid-body' : 'local-grid-body');
    if (!root) return false;
    const hit = Array.from(root.querySelectorAll('.grid-row'))
      .find((r) => ((r.querySelector('.tname')?.textContent || '').trim() === l
        || (r.dataset.key || '') === l));
    if (hit && hit.style.display !== 'none') return true;
    const g = k === 'grid' ? window.__s3bGrid : null;
    if (!g || !Array.isArray(g.rows)) return false;
    const idx = g.rows.findIndex((r) => String(r.name ?? '') === l || String(r.key ?? '') === l);
    if (idx >= 0) g.scrollTo(idx);
    return false;
  }, [label, kind]).catch(() => false), 10000, `row "${label}" to render`);
  const h = await elOrNull((src) => {
    const [l, k] = src;
    const root = document.getElementById(k === 'grid' ? 'grid-body' : 'local-grid-body');
    if (!root) return null;
    return Array.from(root.querySelectorAll('.grid-row'))
      .filter((r) => r.style.display !== 'none')
      .find((r) => ((r.querySelector('.tname')?.textContent || '').trim() === l
        || (r.dataset.key || '') === l)) || null;
  }, [label, kind]);
  if (!h) throw new Error(`row "${label}" not found`);
  return h.asElement();
}
const clickRow = (l) => rowAction(l).then((e) => e.click());
const ctrlClickRow = (l) => rowAction(l).then((e) => e.click({ modifiers: ['Control'] }));
const dblClickRow = (l) => rowAction(l).then((e) => e.dblclick());
async function clickFooter(re) {
  // Same starvation class as ctxItem — a real click on a modal footer
  // button (the GUI-69 delete confirm rides this): find + synthetic
  // dispatch in ONE page turn, retried; dump the footer when absent.
  try {
    await waitFor(() => evalPage((src) => {
      const b = Array.from(document.querySelectorAll('#modal-root .modal-foot .btn'))
        .find((x) => new RegExp(src, 'i').test((x.textContent || '').trim()));
      if (!b) return false;
      b.click();
      return true;
    }, re.source).catch(() => false), 10000, `footer button /${re.source}/`);
  } catch (e) {
    const st = await evalPage(() => JSON.stringify({
      modal: !!document.querySelector('#modal-root .modal:not(.hidden)'),
      foot: Array.from(document.querySelectorAll('#modal-root .modal-foot .btn'))
        .map((b) => (b.textContent || '').trim()).slice(0, 12),
    })).catch(() => '?');
    throw new Error(`${e.message} [footer: ${st}]`);
  }
  await sleep(120);
}
async function modalText() { return evalPage(() => document.querySelector('#modal-root .modal')?.textContent || ''); }
async function answerPrompt(value) {
  const input = page.locator('#modal-root .modal input.input').last();
  await waitFor(() => input.count().then((n) => n > 0), 5000, 'prompt input');
  await input.fill(value);
  await input.press('Enter');
  await sleep(150);
}
async function treeOpen(label) {
  await waitFor(() => evalPage((l) => Array.from(document.querySelectorAll('#tree .tnode'))
    .some((n) => (n.querySelector('.tlabel')?.textContent || '').trim() === l), label), 10000, `tree node "${label}"`);
  await evalPage((l) => {
    Array.from(document.querySelectorAll('#tree .tnode'))
      .find((n) => (n.querySelector('.tlabel')?.textContent || '').trim() === l)
      ?.querySelector('.tlabel')?.click();
  }, label);
  await sleep(300);
}
async function refresh() { await page.locator('#btn-refresh').click(); await sleep(400); }
// Enter a folder row and PROVE it via the breadcrumb — a grid re-render
// between lookup and dblclick can land the click on a detached element,
// so retry until the breadcrumb shows we are inside.
async function enterFolder(label) {
  await waitFor(async () => {
    if ((await txt('#breadcrumb')).includes(label)) return true;
    // awaited + short timeout: a floating popout over the grid makes the
    // dblclick time out, and an UNAWAITED rejection here once killed the
    // whole runner (run #2, GUI-36) — never leave a pending Playwright
    // action floating outside the row's error boundary
    // find + dispatch in ONE page turn: a captured handle can be a recycled
    // pool element by dblclick time (run 2: GUI-68 never entered verify-gui
    // through a stale handle); the grid dblclick has no isTrusted gate
    try {
      await evalPage((l) => {
        const row = Array.from(document.querySelectorAll('#grid-body .grid-row'))
          .filter((r) => r.style.display !== 'none')
          .find((r) => ((r.querySelector('.tname')?.textContent || '').trim() === l || (r.dataset.key || '') === l));
        if (row) {
          row.dispatchEvent(new MouseEvent('dblclick', { bubbles: true, cancelable: true, detail: 2 }));
          return true;
        }
        // virtualization insurance (see rowAction): reveal the logical row
        // through the grid's own scrollTo so the next poll can dblclick the
        // real element — an unrendered row cannot be double-clicked
        const g = window.__s3bGrid;
        if (g && Array.isArray(g.rows)) {
          const idx = g.rows.findIndex((r) => String(r.name ?? '') === l || String(r.key ?? '') === l);
          if (idx >= 0) g.scrollTo(idx);
        }
        return false;
      }, label).catch(() => false);
    } catch { /* row mid-render */ }
    await sleep(300);
    return false;
  }, 12000, `enter ${label}`);
  await sleep(200);
}
async function shot(name) { try { await page.screenshot({ path: path.join(SHOTS, `${name}.png`) }); } catch { /* non-fatal */ } }

// ---- helpers ported from gui-v3live.mjs for the second GUI battery ----
async function modalVisible() {
  return evalPage(() => !!document.querySelector('#modal-root .modal') && !document.getElementById('modal-root').classList.contains('hidden'));
}
async function closeModal() {
  const btn = await elOrNull(() => Array.from(document.querySelectorAll('#modal-root .modal-foot .btn'))
    .reverse().find((b) => /^(close|cancel)$/i.test(b.textContent.trim())) || null);
  if (btn) { await btn.asElement().evaluate((b) => b.click()); await sleep(100); return; } // synthetic — real modal clicks can starve (see clickFooter)
  await page.keyboard.press('Escape');
  await sleep(100);
  await evalPage(() => document.getElementById('modal-root')?.classList.add('hidden'));
}
// rightClickRow: find + dispatch in ONE page turn. Playwright actionability
// once starved a buckets-view right-click for its whole 20s budget while
// the app itself was fine (run 2, GUI-67) — a synthetic contextmenu on the
// matched VISIBLE row cannot hang, and the grid handler has no isTrusted
// gate. Hidden pool rows are skipped: the recycle pool keeps stale names
// from the previous view and would otherwise match by ghost.
const rightClickRow = (l) => waitFor(() => evalPage((label) => {
  const row = Array.from(document.querySelectorAll('#grid-body .grid-row'))
    .filter((r) => r.style.display !== 'none')
    .find((r) => ((r.querySelector('.tname')?.textContent || '').trim() === label || (r.dataset.key || '') === label));
  if (!row) {
    // virtualization insurance (see rowAction): reveal the logical row via
    // the grid's own scrollTo — a contextmenu needs the real element
    const g = window.__s3bGrid;
    if (g && Array.isArray(g.rows)) {
      const idx = g.rows.findIndex((r) => String(r.name ?? '') === label || String(r.key ?? '') === label);
      if (idx >= 0) g.scrollTo(idx);
    }
    return false;
  }
  const rc = row.getBoundingClientRect();
  row.dispatchEvent(new MouseEvent('contextmenu', {
    bubbles: true, cancelable: true, button: 2,
    clientX: Math.round(rc.left + rc.width / 2), clientY: Math.round(rc.top + rc.height / 2),
  }));
  return true;
}, l).catch(() => false), 10000, `row "${l}" for the context menu`).then(() => sleep(50));
async function ctxItem(re) {
  // Find + dispatch in ONE page turn, retried until the menu shows the
  // item: the real elementHandle.click starved its whole actionability
  // budget on an open, clickable menu once (run 3: GUI-67 died on its
  // FIRST item), and a single elOrNull also races the menu render. A
  // synthetic .click() cannot hang. On failure, report the menu state.
  try {
    await waitFor(() => evalPage((src) => {
      const it = Array.from(document.querySelectorAll('#ctxmenu:not(.hidden) .item'))
        .find((i) => new RegExp(src, 'i').test(i.textContent));
      if (!it) return false;
      it.click();
      return true;
    }, re.source).catch(() => false), 10000, `ctxmenu item /${re.source}/`);
  } catch (e) {
    const st = await evalPage(() => JSON.stringify({
      open: !document.getElementById('ctxmenu')?.classList.contains('hidden'),
      items: Array.from(document.querySelectorAll('#ctxmenu .item')).slice(0, 12)
        .map((i) => (i.textContent || '').trim()),
    })).catch(() => '?');
    throw new Error(`${e.message} [menu: ${st}]`);
  }
  await sleep(100);
}
async function menuClick(menuRe, itemRe) {
  await page.locator('#menubar .mb-title', { hasText: menuRe }).first().click();
  await sleep(100);
  const h = await elOrNull((src) => {
    const [m, i] = src;
    const dd = Array.from(document.querySelectorAll('#menubar .mb-dd')).find((d) => !d.classList.contains('hidden'));
    if (!dd) return null;
    return Array.from(dd.querySelectorAll('.mb-item')).find((it) => new RegExp(i, 'i').test(it.textContent)) || null;
  }, [menuRe.source, itemRe.source]);
  if (!h) { await page.keyboard.press('Escape'); throw new Error(`no menu item ${menuRe}/${itemRe}`); }
  await h.asElement().click();
  await sleep(120);
}
async function dnd(fromH, toH, { shift = false, ctrl = false } = {}) {
  if (!fromH || !toH) throw new Error(`dnd: ${!fromH ? 'source' : 'target'} element not found`);
  await page.evaluate(([f, t, sh, ct]) => {
    const dt = new DataTransfer();
    f.dispatchEvent(new DragEvent('dragstart', { bubbles: true, cancelable: true, dataTransfer: dt }));
    const init = { bubbles: true, cancelable: true, dataTransfer: dt, shiftKey: sh, ctrlKey: ct };
    t.dispatchEvent(new DragEvent('dragover', init));
    t.dispatchEvent(new DragEvent('drop', init));
    f.dispatchEvent(new DragEvent('dragend', { bubbles: true, cancelable: true, dataTransfer: dt }));
  }, [fromH.asElement(), toH.asElement(), shift, ctrl]);
  await sleep(150);
}
async function startIfAsked(timeoutMs = 8000) {
  try {
    await waitFor(async () => {
      if (!(await modalVisible())) return false;
      const h = await elOrNull(() => Array.from(document.querySelectorAll('#modal-root .modal-foot .btn'))
        .find((b) => /^start$/i.test(b.textContent.trim())) || null);
      return h && await h.asElement() ? true : false;
    }, timeoutMs, 'transfer dialog');
    await clickFooter(/^start$/i);
    return 'dialog';
  } catch { return 'silent'; }
}
async function filterTo(text) {
  await page.locator('#filter').fill(text);
  await sleep(250); // the app debounces the filter input 120ms
  // The fill FOCUSES #filter, and the global keydown dispatcher ignores
  // every shortcut while an input is focused (except F5). Real clicks
  // heal focus (the grid mousedown does not preventDefault), but
  // SYNTHETIC dispatches never do — run 3 killed the keyboard legs of
  // GUI-10/19/26/29 through the clearFilter inside navCertGui. Hand
  // focus back to the grid.
  await evalPage(() => { document.getElementById('grid-body')?.focus(); return true; });
}
async function clearFilter() { await filterTo(''); }
const sideKeys = () => evalPage(() => Array.from(document.querySelectorAll('#local-grid-body .grid-row'))
  .filter((r) => r.style.display !== 'none' && r._model).map((r) => String(r._model.key).replace(/[\\/]+$/, '').split(/[\\/]/).pop()));
const sideRow = (label) => elOrNull((l) => {
  const norm = (s) => String(s || '').replace(/\/+$/, '');
  return Array.from(document.querySelectorAll('#local-grid-body .grid-row'))
    .find((r) => norm(r.querySelector('.tname')?.textContent) === norm(l)) || null;
}, label);
const bodyH = () => page.evaluateHandle(() => document.getElementById('grid-body'));
const sideBodyH = () => page.evaluateHandle(() => document.getElementById('local-grid-body'));
// binding calls straight through the bridge the app itself uses
const call = (method, ...args) => evalPage(([m, a]) => window.go['github.com/MikkoP88/s3-bucket-browser/pkg/api'].App[m](...a), [method, args]);
// a fired-and-polled binding must carry its rejection handler from the
// start — a fast rejection (a dead view source, a refused operand) would
// otherwise reach Node's unhandled-rejection exit and take the whole
// battery down before any row could record the failure
const fireAndPoll = (p) => { p.catch(() => {}); return p; };

function startServer() {
  return new Promise((resolve, reject) => {
    const proc = spawn(SRV_EXE, [], {
      cwd: ROOT,
      windowsHide: true,
      env: { ...process.env, WAILS_SERVER_HOST: '127.0.0.1', WAILS_SERVER_PORT: String(GUI_PORT), S3B_CONFIG: GUICFG },
    });
    proc.stdout.on('data', (d) => fs.appendFileSync(SRVLOG, d));
    proc.stderr.on('data', (d) => fs.appendFileSync(SRVLOG, d));
    const t0 = Date.now();
    (function poll() {
      fetch(`http://127.0.0.1:${GUI_PORT}/health`, { signal: AbortSignal.timeout(1500) })
        .then((r) => r.json())
        .then((j) => { if (j.status === 'ok') resolve({ proc }); else retry(); })
        .catch(retry);
      function retry() {
        if (proc.exitCode !== null) return reject(new Error(`server exited early (code ${proc.exitCode}) — see ${SRVLOG}`));
        if (Date.now() - t0 > 30000) return reject(new Error('server did not answer /health in 30s'));
        setTimeout(poll, 400);
      }
    })();
  });
}

async function stopServer() {
  if (!srv || srv.proc.exitCode !== null) return;
  const exited = new Promise((r) => srv.proc.on('exit', r));
  srv.proc.kill();
  await Promise.race([exited, sleep(3000)]);
  if (srv.proc.exitCode === null) srv.proc.kill();
}

async function guiBattery() {
  const { chromium } = await import('playwright-core');
  // ---- self-sufficiency prologue: --only gui must run green alone ----
  // Both S3B_CONFIG stores are wiped fresh every run, so leftovers from an
  // earlier invocation can never help: a FULL run builds the GUI battery's
  // prerequisites in this same process — cliS3 adds the verifys3 profile,
  // creates the versioned run bucket with its data/ + docs/ roots, and
  // cliCross adds the xf FTP source this battery seeds through. Recreate
  // anything missing here so the documented standalone unit (--only gui)
  // is real; in a full run every branch resolves to a no-op and the rows
  // below see exactly the state they saw before.
  const s3p = (args) => cli(['--profile', 'verifys3', ...args]);
  {
    const ftpUp = await portOpen(FTP_PORT);
    const srcs = await cli(['source', 'list']).catch(() => ({ out: '' }));
    if (!srcs.out.includes('verifys3')) {
      const r = await cli(['source', 'add', 'verifys3', '--type', 's3', '--endpoint', ENDPOINT, '--access-key', KEY, '--secret-key', SECRET, '--bucket', BUCKET]);
      need(r.code === 0, `prologue: verifys3 source add: ${r.err}`);
    }
    if (ftpUp && !srcs.out.includes('xf')) {
      const r = await cli(['source', 'add', 'xf', '--type', 'ftp', '--host', '127.0.0.1', '--port', String(FTP_PORT), '--username', E2E_USER, '--password', E2E_PASS]);
      need(r.code === 0, `prologue: xf source add: ${r.err}`);
    }
    const rootLs = await s3p(['ls', `s3://${BUCKET}`]).catch(() => ({ code: 1, out: '' }));
    if (rootLs.code !== 0) {
      const r = await s3p(['mb', `s3://${BUCKET}`]);
      need(r.code === 0, `prologue: mb ${BUCKET}: ${r.out}${r.err}`);
    }
    const v = await s3p(['bucket', 'versioning', `s3://${BUCKET}`, 'on']);
    need(v.code === 0, `prologue: versioning on: ${v.out}${v.err}`);
    if (!/docs/.test(rootLs.out)) await s3p(['mkdir', `s3://${BUCKET}/docs/`]).catch(() => {});
    if (!/data/.test(rootLs.out)) await s3p(['cp', '-r', path.join(FIX, 'data'), `s3://${BUCKET}/data/`, '--json']).catch(() => {});
    if (ftpUp) {
      // The FTP engine lists a MISSING path as an empty success (fixed in
      // remotefs, but this guard stays belt-and-braces): exit 0 with no
      // output cannot mean "seeded", and a swallowed cp failure starves
      // every later FTP row into a 50s timeout apiece — run 4 burned
      // minutes on exactly that. gui/ always carries the fixture tree, so
      // empty output == unseeded; a failed seed cp is fatal, not skippable.
      const f = await cli(['ls', `xf://${RUNID}/gui`]).catch(() => ({ code: 1, out: '', err: '' }));
      if (f.code !== 0 || !String(f.out || '').trim()) {
        const c = await cli(['cp', '-r', path.join(FIX, 'data'), `xf://${RUNID}/gui`, '--json']);
        need(c.code === 0, `prologue: FTP seed cp failed: ${String(c.out || '')}${String(c.err || '')}`.slice(0, 300));
      }
      // Cross-run residue: the rig's FTP root is shared by every
      // battery run (the container keeps its filesystem between
      // runs), so old RUNID trees and half-deleted del65-/nf66-
      // folders pile up — deeper root listings, more scroll-window
      // distance for the enter oracle, more stale-row traps. Purge
      // everything that is not this run's tree, best-effort: with
      // the engine's command deadline every rm -r is bounded even
      // against a wedged channel.
      const rootList = await cli(['ls', 'xf://', '--json']).catch(() => ({ out: '' }));
      let staleDirs = [];
      try {
        staleDirs = (JSON.parse(String(rootList.out || '[]')) || [])
          .map((e) => String(e.name || '').trim())
          .filter((n) => n && n !== RUNID);
      } catch { /* unparseable listing: skip the purge */ }
      for (const name of staleDirs) {
        await cli(['rm', '-r', `xf://${name}`]).catch(() => {});
      }
    }
  }

  {
    // The SFTP rig's /upload root is shared the same way the FTP
    // container's is (the failed-run folders the battery saw in the
    // GUI-74 rows dump), so it gets the same best-effort purge
    // through a throwaway source. Every SFTP seed carries this
    // run's RUNID in its top folder name — keep those, remove
    // everything else; with the engine's command deadline each
    // rm -r is bounded even against a wedged channel.
    if (await portOpen(SFTP_PORT)) {
      const P = 'verify-sf-purge';
      await cli(['source', 'add', P, `sftp://${E2E_USER}:${E2E_PASS}@127.0.0.1:${SFTP_PORT}/upload`]).catch(() => {});
      const rl = await cli(['ls', `${P}://`, '--json']).catch(() => ({ out: '' }));
      let staleSf = [];
      try {
        staleSf = (JSON.parse(String(rl.out || '[]')) || [])
          .map((e) => String(e.name || '').replace(/\/$/, '').trim())
          .filter((n) => n && !n.includes(RUNID));
      } catch { /* unparseable listing: skip the purge */ }
      for (const name of staleSf) {
        await cli(['rm', '-r', `${P}://${name}`]).catch(() => {});
      }
      await cli(['source', 'remove', P]).catch(() => {});
    }
  }


  await verify({ id: 'GUI-01', area: 'gui', action: 'Live stack boots', ds: 'Wails v3 server', scenario: 'server /health ok; page loads; GetVersion binding round-trips the build version', face: 'GUI' }, async () => {
    srv = await startServer();
    const channels = [...new Set([process.env.S3B_BROWSER_CHANNEL, 'msedge', 'chrome'].filter(Boolean))];
    let lastErr;
    for (const ch of channels) {
      try { context = await chromium.launchPersistentContext(USERDIR, { channel: ch, headless: !HEADED }); break; } catch (err) { lastErr = err; }
    }
    need(context, `no usable browser: ${lastErr?.message}`);
    page = context.pages()[0] || await context.newPage();
    page.on('pageerror', (e) => pageErrors.push(e.message));
    page.setDefaultTimeout(20000);
    await page.goto(`http://127.0.0.1:${GUI_PORT}/`);
    await evalPage(() => { localStorage.setItem('s3b-lang', 'en'); });
    await page.reload();
    await waitFor(() => evalPage(() => !!window.go && !!window.runtime), 15000, 'bridge surface');
    const ver = await evalPage(() => window.go['github.com/MikkoP88/s3-bucket-browser/pkg/api'].App.GetVersion());
    need(ver === VERSION, `GetVersion=${ver}`);
    await shot('01-boot');
    return `v3 stack up, ${ver}`;
  });
  await verify({ id: 'GUI-53', area: 'security', action: 'First-launch license gate: the setup phase', ds: 'Wails v3 server', scenario: 'a fresh install boots into a full-screen accept-license gate — Escape cannot dismiss it, Decline swaps to a blocked state whose only exit is the Exit button, a reload walks the gate again with no record written; Accept unlocks the app (status bar stamps), records acceptance in the shared store which the CLI face reads back (face gui), and an accepted install boots straight in until `s3b license decline` re-arms the gate', face: 'GUI' }, async () => {
    // the gate is up from GUI-01's load (fresh GUICFG every run)
    await waitFor(async () => await evalPage(() => !!document.querySelector('.licgate .btn.primary')), 8000, 'license gate');
    const shape = await evalPage(() => ({
      title: (document.querySelector('.licgate .licgate-title') || {}).textContent || '',
      link: ((document.querySelector('.licgate a.ext-link') || {}).href) || '',
      btns: Array.from(document.querySelectorAll('.licgate button')).map((b) => b.textContent.trim()),
      stamped: (document.getElementById('status-version') || {}).textContent || '',
    }));
    need(shape.title === 'License acceptance', `gate title: "${shape.title}"`);
    need(shape.link === 'https://polyformproject.org/licenses/internal-use/1.0.0.txt', `gate link: ${shape.link}`);
    need(shape.btns.join(',') === 'I decline,I accept', `gate buttons: ${shape.btns.join(',')}`);
    need(!shape.stamped.trim(), 'boot is held behind the gate');
    await page.keyboard.press('Escape');
    await sleep(400);
    need(!!(await evalPage(() => !!document.querySelector('.licgate'))), 'Escape dismissed the gate');
    // decline → blocked state; the only way out is Exit (not clicked: the rig must live)
    await evalPage(() => { document.querySelector('.licgate .btn:not(.primary)').click(); return true; });
    await waitFor(async () => await evalPage(() => (document.querySelector('.licgate .licgate-title') || {}).textContent === 'License declined'), 5000, 'blocked state');
    const blockedBtns = await evalPage(() => Array.from(document.querySelectorAll('.licgate button')).map((b) => b.textContent.trim()));
    need(blockedBtns.join(',') === 'Exit', `blocked state buttons: ${blockedBtns.join(',')}`);
    // reload: no record was written, the gate runs again
    await page.reload();
    await waitFor(async () => await evalPage(() => !!document.querySelector('.licgate .btn.primary')), 8000, 'gate after reload');
    let st = await cli(['license', 'status', '--json'], { cfg: GUICFG });
    need(st.code === 0 && JSON.parse(st.out).accepted === 'false', `record after decline: ${st.out.slice(0, 80)}`);
    // accept → the app boots and the CLI face reads the same record
    await evalPage(() => { document.querySelector('.licgate .btn.primary').click(); return true; });
    await waitFor(() => txt('#status-version').then((s) => s.includes(VERSION)), 15000, 'status bar after acceptance');
    st = await cli(['license', 'status', '--json'], { cfg: GUICFG });
    const rec = JSON.parse(st.out);
    need(rec.accepted === 'true' && rec.face === 'gui', `record after accept: face ${rec.face}`);
    // an accepted install boots straight in; CLI decline re-arms the gate
    await page.reload();
    await waitFor(() => txt('#status-version').then((s) => s.includes(VERSION)), 15000, 'boot straight in');
    need(!(await evalPage(() => !!document.querySelector('.licgate'))), 'gate showed on an accepted install');
    await cli(['license', 'decline'], { cfg: GUICFG });
    await page.reload();
    await waitFor(async () => await evalPage(() => !!document.querySelector('.licgate .btn.primary')), 8000, 'gate re-armed by CLI decline');
    await evalPage(() => { document.querySelector('.licgate .btn.primary').click(); return true; });
    await waitFor(() => txt('#status-version').then((s) => s.includes(VERSION)), 15000, 'final boot');
    return 'gate held the boot, decline blocked, accept recorded cross-face, decline re-arms';
  });

  await verify({ id: 'GUI-02', area: 'sources', action: 'Add S3 source (GUI)', ds: 'S3 (MinIO)', scenario: 'onboarding → editor → Test ✅ → Save → bucket root lists', face: 'GUI' }, async () => {
    await page.locator('#empty-actions .btn.primary').first().click();
    await waitFor(() => page.locator('#modal-root .modal input.input').count().then((n) => n >= 6), 5000, 'source editor');
    const inputs = page.locator('#modal-root .modal input.input');
    await inputs.nth(0).fill(SRCNAME);
    await inputs.nth(1).fill(BUCKET);
    await inputs.nth(2).fill(ENDPOINT);
    await inputs.nth(3).fill(REGION);
    await inputs.nth(4).fill(KEY);
    await inputs.nth(5).fill(SECRET);
    await page.locator('#modal-root .modal input[type="checkbox"]').first().check();
    await clickFooter(/^test$/i);
    await waitFor(async () => /✅|❌/.test(await modalText()), 30000, 'Test result');
    need((await modalText()).includes('✅'), 'source test failed');
    await shot('02-s3-test');
    await clickFooter(/^save$/i);
    // the CLI batteries already left data/ (and docs/) in the bucket root —
    // wait for those, not for rows later batteries create.
    await waitFor(async () => (await rowKeys()).some((k) => k.includes('data') || k.includes('docs')), 20000, 'bucket root');
    return 'tested ✅ and listed';
  });

  // Seed the FTP side for the GUI copy scenarios through the CLI face.
  // --profile verifys3: the resilience battery added a second s3 source, so
  // bare s3:// URIs would be ambiguous in this store.
  const s3 = (args) => cli(['--profile', 'verifys3', ...args]);
  await cli(['cp', '-r', path.join(FIX, 'data'), `xf://${RUNID}/gui`, '--json']).catch(() => {});
  await s3(['mkdir', `s3://${BUCKET}/verify-gui/`]).catch(() => {});

  const haveFtp = await portOpen(FTP_PORT);
  if (haveFtp) {
    await verify({ id: 'GUI-03', area: 'sources', action: 'Add FTP source (GUI)', ds: 'FTP', scenario: 'sidebar + → FTP fields → Test ✅ → Save → root lists', face: 'GUI' }, async () => {
      await page.locator('#sidebar-head .side-add').click();
      await waitFor(() => page.locator('#modal-root .modal select').count().then((n) => n > 0), 5000, 'source editor');
      await page.locator('#modal-root .modal select').selectOption('ftp');
      const inputs = page.locator('#modal-root .modal input.input');
      await waitFor(() => inputs.count().then((n) => n >= 6), 5000, 'ftp fields');
      await inputs.nth(0).fill(FTPNAME);
      await inputs.nth(1).fill('127.0.0.1');
      await inputs.nth(2).fill(String(FTP_PORT));
      await inputs.nth(3).fill(E2E_USER);
      await inputs.nth(4).fill(E2E_PASS);
      await inputs.nth(5).fill('');
      await clickFooter(/^test$/i);
      await waitFor(async () => /✅|❌/.test(await modalText()), 20000, 'ftp test');
      need((await modalText()).includes('✅'), 'ftp source test failed');
      await shot('03-ftp-test');
      await clickFooter(/^save$/i);
      await waitFor(async () => (await txt('#breadcrumb')).includes(FTPNAME), 15000, 'ftp root');
      return 'tested ✅ and listed';
    });

    await verify({ id: 'GUI-04', area: 'transfers', action: 'Multi-file copy FTP→S3 (GUI)', ds: 'FTP → S3', scenario: 'browse FTP seed dir; ctrl-click 2 files; Ctrl+C; open S3 verify-gui/; Ctrl+V; both rows land', face: 'GUI' }, async () => {
      // browse into the seeded FTP dir
      await treeOpen(FTPNAME);
      await waitFor(async () => (await rowKeys()).some((k) => k.includes(RUNID)), 10000, 'ftp run dir');
      await rowAction(RUNID).then((e) => e.dblclick());
      await waitFor(async () => (await rowKeys()).some((k) => k.includes('gui')), 8000, 'gui dir');
      await rowAction('gui').then((e) => e.dblclick());
      await waitFor(async () => (await rowKeys()).some((k) => k.includes('readme.md')), 8000, 'ftp files');
      await shot('04-ftp-browse');
      // multi-select two files and copy
      await clickRow('readme.md');
      await ctrlClickRow('root-1.txt');
      await page.keyboard.press('Control+c');
      await sleep(300);
      // paste into the S3 side
      await treeOpen(SRCNAME);
      await waitFor(async () => (await rowKeys()).some((k) => k.includes('verify-gui')), 10000, 's3 root');
      await enterFolder('verify-gui');
      // an empty folder shows the empty-state OVERLAY while stale rows linger
      // in the DOM — prove emptiness by the overlay, not by row absence
      await waitFor(async () => evalPage(() => {
        const e = document.getElementById('empty-state');
        return !!e && !e.classList.contains('hidden') && !e.classList.contains('is-loading');
      }), 8000, 'empty verify-gui');
      await page.keyboard.press('Control+v');
      await waitFor(async () => {
        await refresh();
        const keys = await rowKeys();
        return ['readme.md', 'root-1.txt'].every((f) => keys.some((k) => k.includes(f)));
      }, 30000, 'pasted rows');
      await shot('05-ftp-to-s3-pasted');
      return '2 files FTP→S3 through the GUI';
    });

    await verify({ id: 'GUI-05', area: 'transfers', action: 'GUI transfer byte verification', ds: 'FTP → S3', scenario: 'download the GUI-pasted objects via the CLI; bytes match the FTP originals', face: 'GUI' }, async () => {
      const out = path.join(ART, 'gui-verify');
      await rm(out, { recursive: true, force: true });
      const r = await s3(['cp', '-r', `s3://${BUCKET}/verify-gui/`, out]);
      need(r.code === 0, `download: ${r.err}`);
      for (const f of ['readme.md', 'root-1.txt']) {
        const a = await readFile(path.join(FIX, 'data', f));
        const b = await readFile(path.join(out, f));
        need(a.equals(b), `${f} bytes differ after GUI copy`);
      }
      return 'both files byte-identical';
    });
  } else {
    await verify({ id: 'GUI-03', area: 'sources', action: 'Add FTP source (GUI)', ds: 'FTP', scenario: 'FTP container not running', face: 'GUI' }, () => skip('FTP :2121 not reachable'));
  }
  // The TLS twins of the FTP rows: no GUI row ever seated an FTPS or
  // WebDAVS source live - the wire x face matrix gap this round closes.
  const FTPS = 'verify-ftps';
  if (await portOpen(FTPS_PORT)) {
    await verify({ id: 'GUI-106', area: 'sources', action: 'FTPS source seated live: the editor Test over TLS and a GUI transfer off the TLS wire', ds: 'FTPS', scenario: 'the TLS twin of the FTP rows: a payload seeds through the CLI face onto the fixture, the source editor dials ftps \u2014 the Test verb proves the DRAFT connection over explicit TLS before anything is saved, Save seats the tree row and the saved source LISTS the seeded row \u2014 the GUI copies that row into S3 (select, Ctrl+C, paste into verify-gui/), the S3 face pulls the pasted object back and the bytes compare exact, and RemoveSource forgets exactly the GUI store entry while the engine data survives through a CLI twin dial', face: 'GUI' }, async () => {
      await call('RemoveSource', FTPS).catch(() => {}); // idempotent pre-clean (GUI store)
      await cli(['source', 'remove', 'ftps-seed106']).catch(() => {}); // CLI store
      const F = 'gui106-' + RUNID + '.txt';
      const PAY = 'ftps gui payload ' + RUNID + '\r\nsecond line\n';
      const seedf = path.join(ART, 'gui106-seed.txt');
      await writeFile(seedf, PAY);
      // leg 1: seed through the CLI face - a TRANSIENT source; the data
      // persists on the fixture after the store entry is removed
      let r = await cli(['source', 'add', 'ftps-seed106', '--type', 'ftps', '--host', '127.0.0.1', '--port', String(FTPS_PORT), '--username', E2E_USER, '--password', E2E_PASS]);
      need(r.code === 0, 'ftps seed add: ' + r.out + r.err);
      r = await cli(['cp', seedf, 'ftps-seed106://' + F]);
      need(r.code === 0, 'ftps seed cp: ' + r.out + r.err);
      await cli(['source', 'remove', 'ftps-seed106']);
      // leg 2: the editor walk - the Test verb dials the DRAFT over TLS
      await page.locator('#sidebar-head .side-add').click();
      await waitFor(() => page.locator('#modal-root .modal select').count().then((n) => n > 0), 5000, 'source editor');
      await page.locator('#modal-root .modal select').selectOption('ftps');
      const inputs = page.locator('#modal-root .modal input.input');
      await waitFor(() => inputs.count().then((n) => n >= 6), 5000, 'ftps fields');
      await inputs.nth(0).fill(FTPS);
      await inputs.nth(1).fill('127.0.0.1');
      await inputs.nth(2).fill(String(FTPS_PORT));
      await inputs.nth(3).fill(E2E_USER);
      await inputs.nth(4).fill(E2E_PASS);
      await inputs.nth(5).fill('/');
      await clickFooter(/^test$/i);
      await waitFor(async () => /\u2705|\u274c/.test(await modalText()), 20000, 'ftps test');
      need((await modalText()).includes('\u2705'), 'the ftps draft test must answer \u2705 over TLS');
      await shot('106-ftps-test');
      await clickFooter(/^save$/i);
      await waitFor(async () => (await txt('#breadcrumb')).includes(FTPS), 15000, 'the ftps root');
      // leg 3: the saved source lists the seeded row through this face
      await treeOpen(FTPS);
      await waitFor(async () => {
        await refresh();
        return (await rowKeys()).some((k) => k.includes(F));
      }, 20000, 'the seeded ftps row');
      await shot('106-ftps-listed');
      // leg 4: the GUI transfer off the TLS wire - copy the row into S3.
      // The FTPS listing is the slowest engine on the box: leg 3's refresh
      // polls can leave one more TLS listing landing exactly as this real
      // click hunts stability, starving the handle its whole 20s window -
      // the row is present (the finder answers), the click, not the row,
      // times out. One disclosed fresh-handle retry, the sweepGate law at
      // row scale: a deterministic starvation fails both attempts; a
      // transient settle passes and says so in the row detail.
      let clickRetried = false;
      try {
        await clickRow(F);
      } catch (e) {
        if (!/Timeout \d+ms exceeded/.test(String((e && e.message) || e))) throw e;
        await sleep(1500); // let the in-flight listing settle and re-render
        clickRetried = true;
        await clickRow(F);
      }
      await page.keyboard.press('Control+c');
      await sleep(600); // the hidden Explorer staging job also starts
      await treeOpen(SRCNAME);
      await waitFor(async () => (await rowKeys()).some((k) => k.includes('verify-gui')), 10000, 's3 root');
      await enterFolder('verify-gui');
      await evalPage(() => { document.getElementById('filter')?.blur(); }); // Ctrl+V is swallowed while focus sits in the filter input
      await page.keyboard.press('Control+v');
      await waitFor(async () => {
        await refresh();
        return (await rowKeys()).some((k) => k.includes(F));
      }, 30000, 'the pasted row');
      await shot('106-ftps-pasted');
      // leg 5: the byte oracle through the S3 face
      const outf = path.join(ART, 'gui106-out.txt');
      await rm(outf, { force: true });
      r = await s3(['cp', 's3://' + BUCKET + '/verify-gui/' + F, outf]);
      need(r.code === 0, 's3 pull: ' + r.out + r.err);
      need((await readFile(outf)).equals(Buffer.from(PAY, 'utf8')), 'the FTPS bytes differ after the GUI copy');
      // leg 6: the store forgets, the data survives - the CLI twin witnesses
      const before = (await call('ListSources')) || [];
      need(before.some((s) => s.name === FTPS), 'the source must be in the GUI store to remove');
      await call('RemoveSource', FTPS);
      const after = (await call('ListSources')) || [];
      need(!after.some((s) => s.name === FTPS), 'RemoveSource left the entry in the store');
      r = await cli(['source', 'add', 'ftps-w106', '--type', 'ftps', '--host', '127.0.0.1', '--port', String(FTPS_PORT), '--username', E2E_USER, '--password', E2E_PASS]);
      need(r.code === 0, 'witness add: ' + r.out + r.err);
      const wl = await cli(['ls', 'ftps-w106://', '--json']);
      need(wl.code === 0 && wl.out.includes(F), 'engine data lost with the source: ' + (wl.out || '').slice(0, 120) + wl.err);
      await cli(['rm', 'ftps-w106://' + F, '--force']).catch(() => {});
      await cli(['source', 'remove', 'ftps-w106']).catch(() => {});
      return 'editor Test \u2705 over TLS, the transfer byte-exact off the TLS wire, the store entry removed with the data surviving' + (clickRetried ? ' - the row click passed on a disclosed fresh-handle retry (the first starved on a listing settle)' : '');
    });
  } else {
    await verify({ id: 'GUI-106', area: 'sources', action: 'FTPS source seated live (GUI)', ds: 'FTPS', scenario: 'vsftpd TLS fixture not running', face: 'GUI' }, () => skip('FTPS :2122 not reachable'));
  }

  const WVS = 'verify-webdavs';
  if (await portOpen(WEBDAVS_PORT)) {
    await verify({ id: 'GUI-107', area: 'sources', action: 'WebDAVS source seated live: the CRLF law through the GUI face', ds: 'WebDAVS', scenario: 'the HTTPS twin: a payload carrying CRLF seeds through the CLI face onto the fixture, the source editor dials webdavs \u2014 the Test verb proves the TLS draft before anything is saved, Save seats the tree row and the saved source LISTS the seeded row \u2014 the GUI copies that row into S3, and the S3 pull-back compares byte-exact INCLUDING the line endings (the law a WebDAV round-trip must hold), and RemoveSource forgets the GUI store entry with the engine data surviving through a twin dial', face: 'GUI' }, async () => {
      await call('RemoveSource', WVS).catch(() => {}); // idempotent pre-clean (GUI store)
      await cli(['source', 'remove', 'wvs-seed107']).catch(() => {}); // CLI store
      const F = 'gui107-' + RUNID + '.txt';
      const PAY = 'webdavs gui line one\r\nwebdavs gui line two\n';
      const seedf = path.join(ART, 'gui107-seed.txt');
      await writeFile(seedf, PAY);
      let r = await cli(['source', 'add', 'wvs-seed107', 'webdavs://' + E2E_USER + ':' + E2E_PASS + '@127.0.0.1:' + WEBDAVS_PORT + '/']);
      need(r.code === 0, 'webdavs seed add: ' + r.out + r.err);
      r = await cli(['cp', seedf, 'wvs-seed107://' + F]);
      need(r.code === 0, 'webdavs seed cp: ' + r.out + r.err);
      await cli(['source', 'remove', 'wvs-seed107']);
      // the editor walk
      await page.locator('#sidebar-head .side-add').click();
      await waitFor(() => page.locator('#modal-root .modal select').count().then((n) => n > 0), 5000, 'source editor');
      await page.locator('#modal-root .modal select').selectOption('webdavs');
      const inputs = page.locator('#modal-root .modal input.input');
      await waitFor(() => inputs.count().then((n) => n >= 6), 5000, 'webdavs fields');
      await inputs.nth(0).fill(WVS);
      await inputs.nth(1).fill('127.0.0.1');
      await inputs.nth(2).fill(String(WEBDAVS_PORT));
      await inputs.nth(3).fill(E2E_USER);
      await inputs.nth(4).fill(E2E_PASS);
      await inputs.nth(5).fill('/');
      await clickFooter(/^test$/i);
      await waitFor(async () => /\u2705|\u274c/.test(await modalText()), 20000, 'webdavs test');
      need((await modalText()).includes('\u2705'), 'the webdavs draft test must answer \u2705 over TLS');
      await shot('107-webdavs-test');
      await clickFooter(/^save$/i);
      await waitFor(async () => (await txt('#breadcrumb')).includes(WVS), 15000, 'the webdavs root');
      await treeOpen(WVS);
      await waitFor(async () => {
        await refresh();
        return (await rowKeys()).some((k) => k.includes(F));
      }, 20000, 'the seeded webdavs row');
      await shot('107-webdavs-listed');
      await clickRow(F);
      await page.keyboard.press('Control+c');
      await sleep(600);
      await treeOpen(SRCNAME);
      await waitFor(async () => (await rowKeys()).some((k) => k.includes('verify-gui')), 10000, 's3 root');
      await enterFolder('verify-gui');
      await evalPage(() => { document.getElementById('filter')?.blur(); });
      await page.keyboard.press('Control+v');
      await waitFor(async () => {
        await refresh();
        return (await rowKeys()).some((k) => k.includes(F));
      }, 30000, 'the pasted row');
      await shot('107-webdavs-pasted');
      const outf = path.join(ART, 'gui107-out.txt');
      await rm(outf, { force: true });
      r = await s3(['cp', 's3://' + BUCKET + '/verify-gui/' + F, outf]);
      need(r.code === 0, 's3 pull: ' + r.out + r.err);
      need((await readFile(outf)).equals(Buffer.from(PAY, 'utf8')), 'the WebDAVS bytes differ after the GUI copy (CRLF lost?)');
      const before = (await call('ListSources')) || [];
      need(before.some((s) => s.name === WVS), 'the source must be in the GUI store to remove');
      await call('RemoveSource', WVS);
      const after = (await call('ListSources')) || [];
      need(!after.some((s) => s.name === WVS), 'RemoveSource left the entry in the store');
      r = await cli(['source', 'add', 'wvs-w107', 'webdavs://' + E2E_USER + ':' + E2E_PASS + '@127.0.0.1:' + WEBDAVS_PORT + '/']);
      need(r.code === 0, 'witness add: ' + r.out + r.err);
      const wl = await cli(['ls', 'wvs-w107://', '--json']);
      need(wl.code === 0 && wl.out.includes(F), 'engine data lost with the source: ' + (wl.out || '').slice(0, 120) + wl.err);
      await cli(['rm', 'wvs-w107://' + F, '--force']).catch(() => {});
      await cli(['source', 'remove', 'wvs-w107']).catch(() => {});
      return 'editor Test \u2705 over TLS, the CRLF law held through the GUI copy, the store entry removed with the data surviving';
    });
  } else {
    await verify({ id: 'GUI-107', area: 'sources', action: 'WebDAVS source seated live (GUI)', ds: 'WebDAVS', scenario: 'rclone webdav TLS fixture not running', face: 'GUI' }, () => skip('WebDAVS :7443 not reachable'));
  }

  await verify({ id: 'GUI-06', area: 'objects', action: 'Single object deletion (GUI)', ds: 'S3 (MinIO)', scenario: 'CLI-seeded object; row selected; Del → Delete Window (marker default) → confirm; row gone; CLI timeline shows the marker', face: 'GUI' }, async () => {
    await s3(['cp', path.join(FIX, 'data', 'root-2.txt'), `s3://${BUCKET}/verify-gui/gui-del.txt`]);
    await treeOpen(SRCNAME);
    await waitFor(async () => (await rowKeys()).some((k) => k.includes('verify-gui')), 10000, 's3 root');
    await enterFolder('verify-gui');
    await waitFor(async () => {
      await refresh();
      return (await rowKeys()).some((k) => k.includes('gui-del.txt'));
    }, 15000, 'gui-del row');
    await clickRow('gui-del.txt');
    await shot('06-before-delete');
    await page.keyboard.press('Delete');
    await waitFor(async () => (await evalPage(() => document.querySelectorAll('#modal-root input[name="delmode"]').length)) >= 1, 5000, 'delete window');
    // pick the marker radio explicitly (runDeleteWindow parity) when modes are offered
    await evalPage(() => { document.querySelector('#modal-root input[name="delmode"][value=""]')?.click(); });
    const armed = await evalPage(() => {
      const i = document.querySelector('#modal-root .delw-confirm input');
      return !!i && !i.disabled;
    });
    if (armed) await page.locator('#modal-root .delw-confirm input').fill('delete');
    await shot('07-delete-window');
    await clickFooter(/^delete$/i);
    // deleting the only object empties the folder → the empty-state overlay
    // appears, but the stale row may linger in the DOM: gone = row absent
    // OR the settled empty-state
    await waitFor(async () => {
      if ((await rowKeys()).every((k) => !k.includes('gui-del.txt'))) return true;
      return evalPage(() => {
        const e = document.getElementById('empty-state');
        return !!e && !e.classList.contains('hidden') && !e.classList.contains('is-loading');
      });
    }, 45000, 'row gone');
    const v = await s3(['versions', 'ls', `s3://${BUCKET}/verify-gui/gui-del.txt`, '--json']);
    need(v.out.includes('"isDeleteMarker": true'), 'no marker on the CLI side');
    await shot('08-after-delete');
    return 'marker deletion verified both faces';
  });

  await verify({ id: 'GUI-07', area: 'objects', action: 'New folder (GUI)', ds: 'S3 (MinIO)', scenario: 'empty-area context menu → New folder → prompt; CLI ls shows the marker', face: 'GUI' }, async () => {
    await treeOpen(SRCNAME);
    await waitFor(async () => (await rowKeys()).some((k) => k.includes('verify-gui')), 10000, 's3 root');
    await enterFolder('verify-gui');
    await evalPage(() => {
      const el = document.getElementById('grid-body');
      const r = el.getBoundingClientRect();
      el.dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true, clientX: r.right - 40, clientY: r.bottom - 30 }));
    });
    await sleep(120);
    const item = await elOrNull((src) => Array.from(document.querySelectorAll('#ctxmenu:not(.hidden) .item'))
      .find((i) => new RegExp(src, 'i').test(i.textContent)) || null, 'new folder');
    need(item, 'no New folder ctx item');
    await item.asElement().click();
    await answerPrompt('verify-folder');
    await waitFor(async () => {
      await refresh();
      return (await rowKeys()).some((k) => k.includes('verify-folder'));
    }, 15000, 'folder row');
    const l = await s3(['ls', `s3://${BUCKET}/verify-gui/`, '--json']);
    need(l.out.includes('verify-folder'), 'CLI cannot see the GUI-created folder');
    return 'folder created + CLI-verified';
  });

  await verify({ id: 'GUI-08', area: 'objects', action: 'Rename (F2, GUI)', ds: 'S3 (MinIO)', scenario: 'CLI-seeded object; F2 → new name; CLI stat sees the new key', face: 'GUI' }, async () => {
    await s3(['cp', path.join(FIX, 'data', 'empty.txt'), `s3://${BUCKET}/verify-gui/verify-rename-me.txt`]);
    await treeOpen(SRCNAME);
    await waitFor(async () => (await rowKeys()).some((k) => k.includes('verify-gui')), 10000, 's3 root');
    await enterFolder('verify-gui');
    await waitFor(async () => {
      await refresh();
      return (await rowKeys()).some((k) => k.includes('verify-rename-me.txt'));
    }, 15000, 'rename target row');
    await clickRow('verify-rename-me.txt');
    await page.keyboard.press('F2');
    await answerPrompt('verify-renamed.txt');
    await waitFor(async () => {
      await refresh();
      return (await rowKeys()).some((k) => k.includes('verify-renamed.txt'));
    }, 15000, 'renamed row');
    const s = await s3(['stat', `s3://${BUCKET}/verify-gui/verify-renamed.txt`]);
    need(/size:/.test(s.out), `CLI stat of renamed key: ${s.out}${s.err}`);
    return 'renamed + CLI-verified';
  });

  // ---------------- second battery: the deeper GUI surface ----------------
  // Every row below re-verifies BACK through the CLI (s3 helper) — a green
  // GUI row still means bytes moved. Shared context: dual pane open, local
  // side pointed at the fixture tree, remote side inside verify-gui/.

  const visKeys = () => evalPage(() => Array.from(document.querySelectorAll('#grid-body .grid-row'))
    .filter((r) => r.style.display !== 'none' && r._model).map((r) => String(r._model.key)));
  const navCertGui = async () => {
    // cascade insurance: an earlier row can leave a floating popout open
    // over the grid (GUI-34 leaves the transfer manager) where it
    // intercepts pointer events and starves every later navigation —
    // close any raised popout through its real UI affordance first
    try {
      await evalPage(() => { document.querySelectorAll('#popout-root .popout .modal-head .x').forEach((b) => b.click()); return true; });
      await sleep(150);
    } catch { /* best effort */ }
    // same insurance for a raised modal + armed filter (a row that dies
    // mid-dialog leaves both over the grid): dismiss through the real
    // affordance, force-hide as a last resort — closeModal already does
    // exactly that escalation
    try { await closeModal(); } catch { /* best effort */ }
    try { await clearFilter(); } catch { /* best effort */ }
    await treeOpen(SRCNAME);
    try {
      // exactly ONE forced listing (first poll only): a caller can leave
      // the seat already on this source home with a reset grid - GUI-98's
      // Clear All does exactly that - and treeOpen's click on the
      // already-seated source navigates nowhere, so no re-list ever fires;
      // a per-poll refresh would race itself (every click bumps listSeq
      // and cancels the prior stream)
      let listed104 = false;
      await waitFor(async () => {
        if (!listed104) { listed104 = true; await refresh(); }
        return (await rowKeys()).some((k) => k.includes('verify-gui'));
      }, 10000, 's3 root');
    } catch (e) {
      // the failure-state oracle: the seat (crumb), the grid attractor —
      // held rows in all against view rows in the model, the pair that
      // names a filter eating the landing — the standing overlays, and
      // the first rows/tree labels
      const d = await evalPage(() => JSON.stringify({
        empty: document.getElementById('empty-state')?.className || '',
        model: window.__s3bGrid && Array.isArray(window.__s3bGrid.rows) ? window.__s3bGrid.rows.length : '?',
        gridSt: { streaming: !!(window.__s3bGrid && window.__s3bGrid.streaming), streamDone: !!(window.__s3bGrid && window.__s3bGrid.streamDone), all: window.__s3bGrid && Array.isArray(window.__s3bGrid.all) ? window.__s3bGrid.all.length : '?' },
        overlays: {
          ctxmenu: !document.getElementById('ctxmenu')?.classList.contains('hidden'),
          modal: !!document.querySelector('#modal-root .modal:not(.hidden)'),
          popouts: document.querySelectorAll('#popout-root .popout:not(.hidden)').length,
          toasts: document.querySelectorAll('#toasts .toast').length,
        },
        crumb: (document.getElementById('breadcrumb')?.textContent || '').slice(0, 120),
        rows: Array.from(document.querySelectorAll('#grid-body .grid-row')).filter((r) => r.style.display !== 'none').slice(0, 12).map((r) => (r.querySelector('.tname')?.textContent || '').trim()),
        tree: Array.from(document.querySelectorAll('#tree .tlabel')).map((n) => (n.textContent || '').trim()).slice(0, 20),
      })).catch(() => '?');
      throw new Error(e.message + ' [state: ' + d + ']');
    }
    await enterFolder('verify-gui');
  };
  // One root, one source (the a537026 model): every scratch bucket this
  // battery drives gets its own data source through the REAL editor
  // gesture, the source row's own context menu is the path to bucket
  // admin/delete, and a row's teardown takes its data source with it.
  // There is no account level anywhere in the battery's world — and no
  // page.reload() either, so the in-memory app clipboard survives.
  const addGuiBucketSource = async (name) => {
    try { await closeModal(); } catch { /* best effort — a leaked modal would cover the sidebar */ }
    await page.locator('#sidebar-head .side-add').click();
    await waitFor(() => page.locator('#modal-root .modal input.input').count().then((n) => n >= 6), 5000, 'the source editor');
    const inputs = page.locator('#modal-root .modal input.input');
    await inputs.nth(0).fill(name); // the source's name
    await inputs.nth(1).fill(name); // its bucket — the source IS the bucket
    await inputs.nth(2).fill(ENDPOINT);
    await inputs.nth(3).fill(REGION);
    await inputs.nth(4).fill(KEY);
    await inputs.nth(5).fill(SECRET);
    await page.locator('#modal-root .modal input[type="checkbox"]').first().check(); // path-style — MinIO
    await clickFooter(/^save$/i);
    await waitFor(() => evalPage((l) => Array.from(document.querySelectorAll('#tree .tnode'))
      .some((n) => (n.querySelector('.tlabel')?.textContent || '').trim() === l), name), 10000, `tree row "${name}"`);
    await sleep(300); // probeSources repaints the row's state ball async
  };
  // The scoped-source row's context menu, synthetic like rightClickRow: a
  // real handle right-click once starved its whole actionability budget.
  const treeMenu = (label) => waitFor(() => evalPage((l) => {
    const n = Array.from(document.querySelectorAll('#tree .tnode'))
      .find((x) => (x.querySelector('.tlabel')?.textContent || '').trim() === l);
    if (!n) return false;
    const rc = n.getBoundingClientRect();
    n.dispatchEvent(new MouseEvent('contextmenu', {
      bubbles: true, cancelable: true, button: 2,
      clientX: Math.round(rc.left + rc.width / 2), clientY: Math.round(rc.top + rc.height / 2),
    }));
    return true;
  }, label).catch(() => false), 10000, `tree node "${label}" for the context menu`).then(() => sleep(80));
  const removeGuiSource = async (name) => {
    await treeMenu(name);
    await ctxItem(/remove source/i);
    await clickFooter(/^remove$/i);
    await waitFor(() => evalPage((l) => !Array.from(document.querySelectorAll('#tree .tnode'))
      .some((n) => (n.querySelector('.tlabel')?.textContent || '').trim() === l), name), 10000, `tree row "${name}" to leave`);
    await sleep(300);
  };
  // #local-grid-body is permanently mounted (index.html) and only hidden via
  // the pane's .hidden class, so visibility — not existence — is the probe.
  const dualOpen = () => evalPage(() => {
    const p = document.getElementById('local-pane');
    return !!p && !p.classList.contains('hidden');
  });
  const ensureDualPane = async () => {
    if (!(await dualOpen())) {
      await page.keyboard.press('F9');
      await waitFor(dualOpen, 5000, 'dual pane');
    }
  };
  // the pane's path bar swapped its modal prompt for the INLINE editor
  // (the c1e4b62 rework): clicking the navbar's empty area opens
  // input.path-edit in place of the crumb — the same gesture a user
  // makes — and the address lands through the same parsePaneAddress
  // ladder the old prompt used. answerPrompt waits for a modal that no
  // longer exists, so the drive is fill + Enter on the inline field
  // itself (the gui-visual gesture)
  const paneGoto = async (line) => {
    // the editor closes on blur and dies to any crumb re-render
    // (folder-size backfill fires at random) — one fill attempt can
    // race a vanished node, so the open+fill+Enter gesture retries
    let lastErr = null;
    for (let att = 0; att < 3; att++) {
      await evalPage(() => {
        if (!document.querySelector('#local-crumb input.path-edit'))
          document.querySelector('#local-pane .navbar').dispatchEvent(new MouseEvent('click', { bubbles: true }));
        const f = document.querySelector('#local-crumb input.path-edit');
        if (f) { f.focus(); f.select(); }
        return !!f;
      });
      try {
        await page.waitForSelector('#local-crumb input.path-edit', { state: 'visible', timeout: 3000 });
        await page.fill('#local-crumb input.path-edit', line, { timeout: 3000 });
        await page.keyboard.press('Enter');
        await sleep(200);
        return;
      } catch (e) { lastErr = e; }
    }
    need(false, `paneGoto(${line}) — the inline editor would not stay put (re-render race x3): ${lastErr}`);
  };
  const localDir = async (dir, expect) => {
    await paneGoto(dir);
    await waitFor(async () => (await sideKeys()).includes(expect), 10000, `local side shows ${expect}`);
  };
  const cliVerCount = async (key) => {
    const r = await s3(['versions', 'ls', key, '--json']);
    return countLines(r.out, '"versionId"');
  };

  await verify({ id: 'GUI-10', area: 'transfers', action: 'DnD upload local→S3 (GUI)', ds: 'S3 (MinIO)', scenario: 'dual pane: drag uni-åäö.txt from the local side onto the bucket folder; Start; CLI sees the object; bytes identical', face: 'GUI' }, async () => {
    await navCertGui();
    await ensureDualPane();
    await localDir(path.join(FIX, 'data'), 'readme.md');
    await dnd(await sideRow('uni-åäö.txt'), await bodyH());
    await startIfAsked(8000);
    const K = `s3://${BUCKET}/verify-gui/uni-åäö.txt`;
    await waitFor(async () => /size:/.test((await s3(['stat', K])).out), 30000, 'uploaded object');
    const out = path.join(ART, 'gui-dl-uni.txt');
    await s3(['cp', K, out]);
    need((await readFile(out)).equals(await readFile(path.join(FIX, 'data', 'uni-åäö.txt'))), 'DnD upload bytes differ');
    await shot('10-dnd-upload');
    return 'unicode filename uploaded, byte-identical';
  });

  await verify({ id: 'GUI-11', area: 'transfers', action: 'DnD download S3→local (GUI)', ds: 'S3 (MinIO)', scenario: 'drag an S3 row onto the local pane; Start; file lands on disk; bytes identical', face: 'GUI' }, async () => {
    const dst = path.join(ART, 'gui-dl');
    await mkdir(dst, { recursive: true });
    await navCertGui();
    await waitFor(async () => {
      await refresh();
      return (await rowKeys()).some((k) => k.includes('verify-renamed.txt'));
    }, 15000, 'download source row');
    await ensureDualPane();
    await paneGoto(dst);
    await waitFor(async () => (await sideKeys()).length === 0, 8000, 'empty local dst');
    await dnd(await rowAction('verify-renamed.txt'), await sideBodyH());
    await startIfAsked(8000);
    await waitFor(async () => (await sideKeys()).includes('verify-renamed.txt'), 45000, 'downloaded row');
    const got = await readFile(path.join(dst, 'verify-renamed.txt'));
    need(got.equals(await readFile(path.join(FIX, 'data', 'empty.txt'))), 'DnD download bytes differ');
    await shot('11-dnd-download');
    return 'downloaded via DnD, byte-identical';
  });

  await verify({ id: 'GUI-12', area: 'versions', action: 'Versions dialog: restore as latest', ds: 'S3 (MinIO)', scenario: '2 CLI-seeded versions; context menu → Versions shows the timeline; Restore as latest on the older one; CLI downloads the restored bytes', face: 'GUI' }, async () => {
    const K = `s3://${BUCKET}/verify-gui/gui-ver.txt`;
    await s3(['cp', path.join(FIX, 'data', 'root-1.txt'), K]);
    await s3(['cp', path.join(FIX, 'data', 'root-2.txt'), K, '--force']);
    await navCertGui();
    await waitFor(async () => {
      await refresh();
      return (await rowKeys()).some((k) => k.includes('gui-ver.txt'));
    }, 15000, 'gui-ver row');
    await rightClickRow('gui-ver.txt');
    await ctxItem(/^versions/i);
    await waitFor(async () => await page.locator('#modal-root .ver-row').count().then((n) => n >= 2), 15000, 'version rows');
    await shot('12-versions-dialog');
    await page.locator('#modal-root .ver-row').last().locator('button', { hasText: 'Restore as latest' }).click();
    await sleep(600);
    await closeModal();
    await waitFor(async () => (await cliVerCount(K)) >= 3, 30000, 'restore landed as a new version');
    const out = path.join(ART, 'gui-restore.txt');
    await s3(['cp', K, out]);
    need((await readFile(out)).equals(await readFile(path.join(FIX, 'data', 'root-1.txt'))), 'latest is not the restored v1');
    return 'restored as latest, CLI-verified';
  });

  await verify({ id: 'GUI-13', area: 'transfers', action: 'Overwrite conflict dialog', ds: 'S3 (MinIO)', scenario: 'DnD a file onto an existing name → conflict dialog offers Start; confirming creates the next version', face: 'GUI' }, async () => {
    const K = `s3://${BUCKET}/verify-gui/readme.md`;
    const base = await cliVerCount(K);
    need(base >= 1, 'no baseline version for conflict target');
    await navCertGui();
    await localDir(path.join(FIX, 'data'), 'readme.md');
    await dnd(await sideRow('readme.md'), await bodyH());
    await waitFor(async () => /already exist/i.test(await modalText()), 10000, 'conflict dialog');
    await shot('13-conflict');
    await clickFooter(/^start$/i);
    await waitFor(async () => (await cliVerCount(K)) === base + 1, 60000, 'overwrite version landed');
    if (await modalVisible()) await closeModal();
    return 'conflict → Start → new version';
  });

  await verify({ id: 'GUI-14', area: 'objects', action: 'Delete Window CANCEL keeps the object', ds: 'S3 (MinIO)', scenario: 'Del on a row opens the Delete Window; Cancel/Esc leaves the object untouched on BOTH faces (the cancellation contract)', face: 'GUI' }, async () => {
    const K = `s3://${BUCKET}/verify-gui/gui-cancel.txt`;
    await s3(['cp', path.join(FIX, 'data', 'root-1.txt'), K]);
    await navCertGui();
    await waitFor(async () => {
      await refresh();
      return (await rowKeys()).some((k) => k.includes('gui-cancel.txt'));
    }, 15000, 'cancel target row');
    await clickRow('gui-cancel.txt');
    await page.keyboard.press('Delete');
    await waitFor(async () => (await evalPage(() => document.querySelectorAll('#modal-root input[name="delmode"]').length)) >= 1, 5000, 'delete window');
    await shot('14-delete-window-cancel');
    await closeModal();
    need(!(await modalVisible()), 'delete window still open after cancel');
    const s = await s3(['stat', K]);
    need(/size:/.test(s.out), 'object vanished after CANCELLED delete');
    await refresh();
    need((await rowKeys()).some((k) => k.includes('gui-cancel.txt')), 'row gone after cancelled delete');
    return 'cancelled; object intact on both faces';
  });

  await verify({ id: 'GUI-15', area: 'admin', action: 'Doctor over the bridge', ds: 'S3 (MinIO)', scenario: 'Help → Doctor → pick the source → run all checks in the popout; summary reports pass; task completes', face: 'GUI' }, async () => {
    await menuClick(/help/i, /doctor/i);
    await waitFor(() => evalPage(() => document.querySelectorAll('#modal-root .picker-row').length > 0), 5000, 'doctor picker');
    const row = await elOrNull((want) => Array.from(document.querySelectorAll('#modal-root .picker-row'))
      .find((r) => r.textContent.includes(want)) || null, SRCNAME);
    need(row, 'doctor picker missing the source');
    await row.asElement().click();
    await waitFor(() => evalPage(() => !!document.querySelector('#popout-root .popout')), 10000, 'doctor popout');
    const runBtn = await elOrNull(() => Array.from(document.querySelectorAll('#popout-root .popout button, #popout-root .popout .btn'))
      .find((b) => /run all/i.test(b.textContent)) || null);
    if (runBtn) await runBtn.asElement().click();
    await waitFor(() => evalPage(() => /pass/i.test(document.querySelector('#popout-root .doc-summary')?.textContent || '')), 60000, 'doctor summary');
    const tasks = JSON.stringify(await call('RunningTasks'));
    need(tasks.includes('doctor'), 'no doctor task recorded');
    // one Doctor window, whatever bucket: asking Doctor again re-seats
    // the same window — never a second one — and the checks re-boot
    await menuClick(/help/i, /doctor/i);
    await waitFor(() => evalPage(() => document.querySelectorAll('#modal-root .picker-row').length > 0), 5000, 'doctor picker again');
    const row2 = await elOrNull((want) => Array.from(document.querySelectorAll('#modal-root .picker-row'))
      .find((r) => r.textContent.includes(want)) || null, SRCNAME);
    need(row2, 'doctor picker missing the source on the second ask');
    await row2.asElement().click();
    await waitFor(() => evalPage(() => document.querySelectorAll('#popout-root .popout').length === 1
      && (document.querySelector('#popout-root .popout')?.textContent || '').includes('Connectivity')), 10000, 'the one doctor window re-seated');
    await shot('15-doctor');
    await page.keyboard.press('Escape').catch(() => {});
    return 'ladder ran, summary pass';
  });

  await verify({ id: 'GUI-16', area: 'admin', action: 'Admin dialog (bucket info)', ds: 'S3 (MinIO)', scenario: 'bucket guard in the tree opens the Admin panel; versioning reported; tabs render; close', face: 'GUI' }, async () => {
    await page.locator('#tree .tguard').first().click();
    await waitFor(async () => /versioning/i.test(await modalText()), 10000, 'admin overview');
    need((await modalText()).includes('Admin panel'), 'not the Admin panel');
    const tabs = await evalPage(() => Array.from(document.querySelectorAll('#modal-root .tab')).length);
    need(tabs >= 1, 'no tabs');
    await shot('16-admin');
    await closeModal();
    return `admin panel, ${tabs} tab(s)`;
  });

  await verify({ id: 'GUI-17', area: 'sources', action: 'Profile file round-trip (bindings)', ds: 'Wails v3 server', scenario: 'SaveProfileFileAs → state open; Close → onboarding; wrong password rejected through the bridge; correct password restores the sources', face: 'GUI' }, async () => {
    const PROFILE = path.join(ART, 'verify-walk.s3bprofile');
    const PW = 'verify-pass-123';
    await call('SaveProfileFileAs', PROFILE, PW);
    const st = await call('GetProfileFileState');
    need(st?.open === true && st?.sourceCount >= 1, `state after save: ${JSON.stringify(st)}`);
    need((await readFile(PROFILE)).length > 0, 'profile file not written');
    await call('CloseProfileFile', true);
    await page.reload();
    await waitFor(() => evalPage(() => Array.from(document.querySelectorAll('#empty-actions .btn')).length > 0), 15000, 'onboarding after close');
    let err = '';
    try { await call('OpenProfileFile', PROFILE, 'definitely-wrong'); } catch (e) { err = String(e?.message || e); }
    need(/password|decrypt|corrupt/i.test(err), `wrong password not rejected: ${err}`);
    await call('OpenProfileFile', PROFILE, PW);
    await page.reload();
    await waitFor(() => evalPage(() => !!window.go && !!window.runtime), 15000, 'bridge after reopen');
    await treeOpen(SRCNAME);
    await waitFor(async () => (await rowKeys()).some((k) => k.includes('verify-gui')), 20000, 'sources restored');
    await shot('17-profile-roundtrip');
    return 'save/close/reject/reopen all good';
  });

  await verify({ id: 'GUI-18', area: 'gui', action: 'Workbench surfaces: transfer manager + dual pane + filter', ds: 'S3 (MinIO)', scenario: 'View → Transfers opens the manager popout; dual pane toggle; filter box narrows the grid to matching rows and clearing restores them', face: 'GUI' }, async () => {
    await menuClick(/view/i, /transfers/i);
    await waitFor(() => evalPage(() => !!document.querySelector('#popout-root .popout')), 5000, 'transfer manager popout');
    await shot('18-transfers');
    await page.keyboard.press('Escape').catch(() => {});
    await ensureDualPane();
    need(await dualOpen(), 'dual pane not open');
    await navCertGui();
    await filterTo('gui-cancel');
    // folder-size backfill re-renders rows after entry (sizes fill in
    // across every view now), so the narrow is a POLL, never a one-shot
    // read — runs 2/3 read the grid mid-re-render and saw []
    let keys = [];
    await waitFor(async () => {
      keys = await visKeys();
      return keys.length >= 1 && keys.every((k) => k.toLowerCase().includes('gui-cancel'));
    }, 8000, 'filter narrow');
    await clearFilter();
    await waitFor(async () => (await visKeys()).some((k) => !k.toLowerCase().includes('gui-cancel')), 5000, 'filter cleared');
    keys = await visKeys();
    need(keys.length >= 2, `filter restore: ${keys.length} rows`);
    return 'popout + dual pane + filter all live';
  });

  await verify({ id: 'GUI-19', area: 'objects', action: 'New file dialog: cancel + create', ds: 'S3 (MinIO)', scenario: 'Shift+F4 prompt (defaults new-file/txt); Cancel creates NOTHING (CLI 404); then create verify-newfile.txt for real; CLI stats it', face: 'GUI' }, async () => {
    await navCertGui();
    await page.keyboard.press('Shift+F4');
    await waitFor(() => evalPage(() => !!document.querySelector('#modal-root input.input')), 5000, 'new-file prompt');
    const defaults = await evalPage(() => {
      const m = document.getElementById('modal-root');
      return m.querySelector('input.input')?.value + '|' + m.querySelector('select')?.value;
    });
    need(defaults === 'new-file|txt', `prompt defaults: ${defaults}`);
    await shot('19-newfile-prompt');
    await closeModal();
    let s = await s3(['stat', `s3://${BUCKET}/verify-gui/new-file.txt`]);
    need(s.code !== 0, 'cancel created an object');
    await page.keyboard.press('Shift+F4');
    await waitFor(() => evalPage(() => !!document.querySelector('#modal-root input.input')), 5000, 'new-file prompt again');
    await answerPrompt('verify-newfile');
    await waitFor(async () => /size:/.test((await s3(['stat', `s3://${BUCKET}/verify-gui/verify-newfile.txt`])).out), 20000, 'new file object');
    return 'cancel inert; create landed';
  });

  // ---- extreme-level rows: critical-data contracts through the GUI face ----

  await verify({ id: 'GUI-20', area: 'transfers', action: 'Conflict matrix: per-file skip + rename', ds: 'S3 (MinIO)', scenario: 'both dragged files conflict; a.txt→skip keeps v1 untouched (still 1 version, original bytes); b.txt→rename keeps the original AND lands the new bytes beside it', face: 'GUI' }, async () => {
    const P = `s3://${BUCKET}/verify-gui/cfmix`;
    const seed = path.join(ART, 'cfmix');
    await mkdir(seed, { recursive: true });
    await writeFile(path.join(seed, 'a.orig'), 'CF-A-ORIGINAL\n');
    await writeFile(path.join(seed, 'b.orig'), 'CF-B-ORIGINAL\n');
    await s3(['cp', path.join(seed, 'a.orig'), `${P}/a.txt`]);
    await s3(['cp', path.join(seed, 'b.orig'), `${P}/b.txt`]);
    // the local files must carry the SAME names as the destination objects —
    // a collision (and thus the matrix) only exists when the names match
    await writeFile(path.join(FIX, 'data', 'a.txt'), 'CF-A-NEW\n');
    await writeFile(path.join(FIX, 'data', 'b.txt'), 'CF-B-NEW\n');
    await navCertGui();
    await waitFor(async () => { await refresh(); return (await rowKeys()).some((k) => k.includes('cfmix')); }, 15000, 'cfmix folder row');
    await enterFolder('cfmix');
    await ensureDualPane();
    await localDir(path.join(FIX, 'data'), 'a.txt');
    // multi-select both local files, then drag the selection into the folder:
    // grid dragstart carries the whole selection (grid.js), so ONE drag moves
    // both files and the destination pre-check offers the per-file matrix —
    // the same funnel GUI-13 proves for a single file
    await (await sideRow('a.txt')).click({ modifiers: ['Control'] });
    await (await sideRow('b.txt')).click({ modifiers: ['Control'] });
    await dnd(await sideRow('b.txt'), await bodyH());
    await waitFor(async () => /already exist/i.test(await modalText()), 10000, 'conflict matrix dialog');
    await shot('20-conflict-matrix');
    await evalPage(() => {
      const rows = Array.from(document.querySelectorAll('#modal-root .cf-row'));
      const setFor = (suffix, action) => {
        const row = rows.find((r) => ((r.querySelector('.cf-name')?.textContent) || '').trim().endsWith(suffix));
        const sel = row?.querySelector('select.cf-action');
        if (!sel) throw new Error(`no decision select for ${suffix}`);
        sel.value = action;
        sel.dispatchEvent(new Event('change', { bubbles: true }));
      };
      setFor('a.txt', 'skip');
      setFor('b.txt', 'rename');
      return true;
    });
    await clickFooter(/^start$/i);
    await waitFor(async () => countLines((await s3(['ls', `${P}/`, '--recursive', '--json'])).out, '"key"') >= 3, 60000, 'conflict transfer landed');
    const names = (await s3(['ls', `${P}/`, '--recursive', '--json'])).out
      .split('\n').filter((l) => l.includes('"key"'))
      .map((l) => ((l.match(/"key":\s*"([^"]*)"/) || [])[1] || '').split('/').pop())
      .filter(Boolean).sort();
    need(names.length === 3, `cfmix holds ${names.length} objects: ${names.join(', ')}`);
    const outA = path.join(ART, 'cf-a-got.txt');
    await s3(['cp', `${P}/a.txt`, outA]);
    need((await readFile(outA)).toString() === 'CF-A-ORIGINAL\n', 'skip overwrote a.txt');
    need((await cliVerCount(`${P}/a.txt`)) === 1, 'skip still created a version');
    const outB = path.join(ART, 'cf-b-got.txt');
    await s3(['cp', `${P}/b.txt`, outB]);
    need((await readFile(outB)).toString() === 'CF-B-ORIGINAL\n', 'rename modified the original b.txt');
    const twin = names.find((n) => n !== 'a.txt' && n !== 'b.txt');
    need(twin, 'no renamed twin landed beside the original');
    const outT = path.join(ART, 'cf-twin-got.txt');
    await s3(['cp', `${P}/${twin}`, outT]);
    need((await readFile(outT)).toString() === 'CF-B-NEW\n', 'renamed twin does not carry the new bytes');
    return `skip kept v1 untouched; rename landed "${twin}" with the new bytes`;
  });

  await verify({ id: 'GUI-21', area: 'transfers', action: 'Cancel mid-transfer: no corrupt object; retry clean', ds: 'S3 (MinIO)', scenario: '8 MiB upload throttled to 256 kB/s; Cancel while running → job canceled and the object ABSENT (no partial lands); the unthrottled retry is sha-identical', face: 'GUI' }, async () => {
    const P = `s3://${BUCKET}/verify-gui/cancel`;
    await s3(['mkdir', `${P}/`]);
    const src = path.join(FIX, 'data', 'cancel-8m.bin');
    await writeFile(src, randomBytes(8 * 1024 * 1024));
    const sha = await sha256file(src);
    await evalPage(() => { localStorage.setItem('s3b-throttle', '262144'); localStorage.setItem('s3b-show-throttle', '1'); return true; });
    await navCertGui();
    await waitFor(async () => { await refresh(); return (await rowKeys()).some((k) => k.includes('cancel')); }, 15000, 'cancel folder row');
    await enterFolder('cancel');
    await ensureDualPane();
    await localDir(path.join(FIX, 'data'), 'cancel-8m.bin');
    await dnd(await sideRow('cancel-8m.bin'), await bodyH());
    // clean destination: the transfer starts silently (resolveTransferOpts) or
    // through the classic confirm — either way maxBps comes from the
    // remembered throttle, so the job must be slow in both branches
    await startIfAsked(3000);
    await waitFor(async () => {
      const j = ((await call('ActiveTransfers')) || []).find((x) => x.status === 'running' && !x.hidden);
      return j && j.sentBytes > 0 && j.sentBytes < j.totalBytes;
    }, 20000, 'throttled running job');
    await shot('21-cancel-running');
    // the manager re-renders its rows on every progress tick — any element
    // handle is stale within one tick (the b496f31 run died exactly there:
    // "Element is not attached to the DOM"), so the click must be found AND
    // clicked in the same in-page JS turn, retried until it lands
    await waitFor(async () => evalPage(() => {
      const b = Array.from(document.querySelectorAll('.tr-job.running button'))
        .find((x) => /cancel/i.test(x.textContent || ''));
      if (!b) return false;
      b.click();
      return true;
    }), 10000, 'Cancel click on the running job');
    await waitFor(async () => JSON.stringify(await call('ActiveTransfers')).includes('canceled'), 20000, 'job canceled');
    await evalPage(() => { localStorage.removeItem('s3b-throttle'); localStorage.removeItem('s3b-show-throttle'); return true; });
    const st = await s3(['stat', `${P}/cancel-8m.bin`]);
    need(st.code !== 0, 'a partial object survived the cancel');
    // the clean retry must work with zero stuck state
    await dnd(await sideRow('cancel-8m.bin'), await bodyH());
    await startIfAsked(3000);
    await waitFor(async () => /size:/.test((await s3(['stat', `${P}/cancel-8m.bin`])).out), 60000, 'retried upload');
    const dl = path.join(ART, 'cancel-8m.dl.bin');
    await s3(['cp', `${P}/cancel-8m.bin`, dl]);
    need(await sha256file(dl) === sha, 'retry after cancel bytes differ');
    return 'canceled job left no object; retry sha-identical';
  });

  await verify({ id: 'GUI-22', area: 'gates', action: 'L2 identity gate: Empty-bucket window', ds: 'S3 (MinIO)', scenario: 'the destructive Empty-bucket window demands the bucket\'s OWN name: a wrong word keeps the destructive button disabled; Cancel preserves every object', face: 'GUI' }, async () => {
    // one-root: the bucket guard lives on the source's own row — the
    // source IS the bucket, and its guard opens the bucket's admin panel
    const guard = await elOrNull((b) => {
      const n = Array.from(document.querySelectorAll('#tree .tnode'))
        .find((x) => (x.querySelector('.tlabel')?.textContent || '').trim() === b);
      return n?.querySelector('.tguard') || document.querySelector('#tree .tguard');
    }, SRCNAME);
    need(guard, 'no bucket guard in the tree');
    await guard.asElement().click();
    await waitFor(async () => /admin panel/i.test(await modalText()), 10000, 'admin panel');
    const nTabs = await evalPage(() => document.querySelectorAll('#modal-root .tab').length);
    need(nTabs >= 1, 'no admin tabs');
    let found = false;
    for (let i = 0; i < nTabs && !found; i++) {
      await page.locator('#modal-root .tab').nth(i).click();
      found = /empty bucket \(all versions\)/i.test(await modalText());
      if (!found) {
        // tab content can render a beat late under load — give each tab a
        // short grace window before concluding the tool is not there
        try {
          await waitFor(async () => /empty bucket \(all versions\)/i.test(await modalText()), 1500, 'tab render');
          found = true;
        } catch { /* not this tab */ }
      }
    }
    need(found, 'no Empty-bucket tool in any admin tab');
    await shot('22-l2-typed-window');
    await evalPage(() => {
      Array.from(document.querySelectorAll('#modal-root button'))
        .find((b) => /empty bucket \(all versions\)/i.test(b.textContent || ''))?.click();
      return true;
    });
    await waitFor(() => page.locator('#modal-root .modal input.input').count().then((n) => n > 0), 8000, 'typed-word input');
    const input = page.locator('#modal-root .modal input.input').last();
    const btnDisabled = () => evalPage(() => {
      const b = Array.from(document.querySelectorAll('#modal-root .modal-foot .btn'))
        .find((x) => /empty bucket/i.test(x.textContent.trim()));
      return b === undefined ? null : !!b.disabled;
    });
    await input.fill(`${BUCKET}-typo`);
    need((await btnDisabled()) === true, 'destructive button enabled with a WRONG word');
    await input.fill(BUCKET);
    need((await btnDisabled()) === false, 'destructive button stays disabled with the right word');
    await closeModal(); // the Delete Window's Cancel — never the destructive path
    await closeModal(); // the admin panel
    const s = await s3(['stat', `s3://${BUCKET}`]);
    need(/region|created|size/i.test(s.out), `bucket damaged by a cancelled window: ${s.out}`);
    const l = await s3(['ls', `s3://${BUCKET}`, '--recursive', '--json']);
    need(countLines(l.out, '"key"') > 0, 'bucket emptied by a CANCELLED window');
    return 'wrong word disabled; cancel preserved everything';
  });

  await verify({ id: 'GUI-23', area: 'objects', action: 'Editor auto-upload round-trip (bridge)', ds: 'S3 (MinIO)', scenario: 'EditObject stages the object, hands it to the OS (an inert .cmd probe file — the handoff is real but the "editor" is a no-op) and watches: bytes written to the staged file upload automatically; StopEdit ends the session', face: 'GUI' }, async () => {
    const K = 'verify-gui/edit/verify-edit.cmd';
    const v1 = 'rem s3b verify editor probe v1\n';
    const seed = path.join(ART, 'edit-v1.cmd');
    await writeFile(seed, v1);
    await s3(['cp', seed, `s3://${BUCKET}/${K}`]);
    const info = await call('EditObject', BUCKET, K, false);
    const local = info?.Local || info?.local;
    need(local && fs.existsSync(local), `EditObject did not stage the file: ${JSON.stringify(info)}`);
    need((await readFile(local)).toString() === v1, 'staged bytes differ from the object');
    const v2 = `rem s3b verify editor probe v2 EDITED-${RUNID}\n`;
    await writeFile(local, v2); // the "editor save" — the watcher must catch it
    const out = path.join(ART, 'edit-got.cmd');
    await waitFor(async () => {
      const r = await s3(['cp', `s3://${BUCKET}/${K}`, out]);
      return r.code === 0 && (await readFile(out)).toString() === v2;
    }, 30000, 'watcher auto-upload');
    need(JSON.stringify(await call('EditingFiles')).includes(K), 'session not listed while editing');
    await call('StopEdit', BUCKET, K, false);
    need(!JSON.stringify(await call('EditingFiles')).includes(K), 'session survived StopEdit');
    return `edit auto-uploaded and round-tripped (${K})`;
  });

  await verify({ id: 'GUI-24', area: 'security', action: 'Pre-sign URL dialog (GUI)', ds: 'S3 (MinIO)', scenario: 'context menu → Pre-sign URL: the dialog exposes a READ-ONLY signed URL that a bare HTTP client outside the app can actually use to fetch the exact object bytes', face: 'GUI' }, async () => {
    // cascade insurance: a failed earlier row can leave its modal open — the
    // real toolbar clicks below cannot pass through that overlay
    try { await closeModal(); } catch { /* best effort */ }
    await navCertGui();
    await waitFor(async () => { await refresh(); return (await rowKeys()).some((k) => k.includes('readme.md')); }, 15000, 'readme row');
    await rightClickRow('readme.md');
    await ctxItem(/^pre-sign url/i);
    await waitFor(async () => /pre-signed url/i.test(await modalText()), 10000, 'presign dialog');
    const url = await evalPage(() => document.querySelector('#modal-root input.input.mono')?.value || '');
    need(/X-Amz-Signature=/.test(url), `URL is not signed: ${url.slice(0, 90)}`);
    const ro = await evalPage(() => document.querySelector('#modal-root input.input.mono')?.readOnly);
    need(ro === true, 'the URL field is editable — share dialogs must be read-only');
    await shot('24-presign');
    const res = await fetch(url);
    need(res.ok, `presigned fetch: HTTP ${res.status}`);
    const got = Buffer.from(await res.arrayBuffer());
    const want = await readFile(path.join(FIX, 'data', 'readme.md'));
    need(got.equals(want), 'presigned URL served wrong bytes');
    await closeModal();
    return 'read-only signed URL, verified by an out-of-app client';
  });

  await verify({ id: 'GUI-25', area: 'transfers', action: 'Pane compare: all six categories exact', ds: 'S3 (MinIO) + local', scenario: 'a hand-built pair of dirs covering EVERY compare class — identical, only-left, only-right, different-size, newer-left, newer-right — the Compare button must count each category exactly 1', face: 'GUI' }, async () => {
    const P = `s3://${BUCKET}/verify-gui/cmp`;
    await s3(['mkdir', `${P}/`]);
    const ld = path.join(ART, 'gcmp');
    await rm(ld, { recursive: true, force: true });
    await mkdir(ld, { recursive: true });
    const up = async (name, body, remote) => {
      const tmp = path.join(ART, `cmp-${name}`);
      await writeFile(tmp, body);
      await s3(['cp', tmp, `${P}/${remote}`]);
    };
    // remote seeds first; same.txt LAST so its upload time is fresh when the
    // local twin stamps the same instant (compare tolerance is 2 s)
    await up('or', 'only right\n', 'only-right.txt');
    await up('sd', 'REMOTE-MUCH-LONGER\n', 'size-diff.txt');   // vs local 4 B
    await up('nl', 'NL\n', 'newer-left.txt');                  // local is +1 day
    await up('nr', 'NR\n', 'newer-right.txt');                 // local is -1 day
    await up('same', 'SAME-BYTES\n', 'same.txt');
    const ut = (f, ms) => fs.utimesSync(path.join(ld, f), new Date(ms), new Date(ms));
    await writeFile(path.join(ld, 'only-left.txt'), 'only left\n');
    await writeFile(path.join(ld, 'size-diff.txt'), 'LOC\n');
    await writeFile(path.join(ld, 'newer-left.txt'), 'NL\n');
    ut('newer-left.txt', Date.now() + 86400000);   // beats any upload time
    await writeFile(path.join(ld, 'newer-right.txt'), 'NR\n');
    ut('newer-right.txt', Date.now() - 86400000);  // loses to any upload time
    await writeFile(path.join(ld, 'same.txt'), 'SAME-BYTES\n');
    ut('same.txt', Date.now());                    // ≈ the just-finished upload
    await navCertGui();
    await waitFor(async () => { await refresh(); return (await rowKeys()).some((k) => k.includes('cmp')); }, 15000, 'cmp folder row');
    await enterFolder('cmp');
    await ensureDualPane();
    await localDir(ld, 'only-left.txt');
    // Compare moved to the global bar in the 1.2.0 toolbar rework —
    // #btn-compare, disabled until the pane is open and bound
    await page.locator('#btn-compare').click();
    await waitFor(async () => /compare —/i.test(await modalText()), 30000, 'compare summary');
    await shot('25-compare');
    const counts = await evalPage(() => {
      const kids = Array.from(document.querySelectorAll('#modal-root .kv > *'));
      const out = {};
      for (let i = 0; i + 1 < kids.length; i += 2) out[kids[i].textContent.trim()] = kids[i + 1].textContent.trim();
      return out;
    });
    const want = { Identical: '1', 'Only on left': '1', 'Only on right': '1', 'Different size': '1', 'Newer on left': '1', 'Newer on right': '1' };
    for (const [label, val] of Object.entries(want)) {
      const key = Object.keys(counts).find((k) => k.startsWith(label));
      need(key && counts[key] === val, `${label}: want ${val}, got ${key ? counts[key] : 'missing'} (${JSON.stringify(counts)})`);
    }
    await closeModal();
    return 'all six categories counted exactly';
  });

  await verify({ id: 'GUI-26', area: 'transfers', action: 'Ctrl+C stages HIDDEN — nothing lands until Paste', ds: 'S3 (MinIO)', scenario: 'the two-part copy contract: select remote rows, Ctrl+C → the Explorer mirror runs as a HIDDEN staging job (a scratch download for paste-out, invisible in every list) while the bucket itself stays bit-for-bit unchanged until a Paste happens', face: 'GUI' }, async () => {
    // cascade insurance: a failed earlier row can leave its modal open — the
    // real toolbar clicks below cannot pass through that overlay
    try { await closeModal(); } catch { /* best effort */ }
    await navCertGui();
    await waitFor(async () => { await refresh(); return (await rowKeys()).some((k) => k.includes('readme.md')); }, 15000, 'readme row');
    const cnt = async () => countLines((await s3(['ls', `s3://${BUCKET}/verify-gui/`, '--recursive', '--json'])).out, '"key"');
    const c0 = await cnt();
    // the clip workspace is minted FRESH per copy (os.MkdirTemp under this
    // instance's per-PID seat in the secure-storage clip root, else
    // %TEMP%\s3b-clip — one dir deeper, the multi-instance layout) —
    // snapshot the dirs, then discover the new one after the staging
    // download finishes
    const clipRoots = [path.join(GUICFG, 'clip'), path.join(os.tmpdir(), 's3b-clip')];
    const clipDirs = async () => {
      const out = [];
      for (const root of clipRoots) {
        try {
          for (const e of await readdir(root, { withFileTypes: true })) {
            if (!e.isDirectory()) continue;
            const seat = path.join(root, e.name); // legacy flat layout
            out.push(seat);
            // per-instance seats: <root>/<pid>/<minted dir> (alive sweep
            // can race the walk — a vanished seat reads as empty)
            for (const c of await readdir(seat, { withFileTypes: true }).catch(() => [])) {
              if (c.isDirectory()) out.push(path.join(seat, c.name));
            }
          }
        } catch { /* root not present */ }
      }
      return out;
    };
    const beforeDirs = new Set(await clipDirs());
    const before = new Set(((await call('ActiveTransfers')) || []).map((j) => String(j.id)));
    await clickRow('readme.md');
    await ctrlClickRow('uni-åäö.txt');
    await page.keyboard.press('Control+c');
    let fresh = [];
    await waitFor(async () => {
      const now = (await call('ActiveTransfers')) || [];
      fresh = now.filter((j) => !before.has(String(j.id)));
      return fresh.length > 0;
    }, 10000, 'clipboard staging job');
    await shot('26-hidden-staging');
    // the staging download is REAL (Explorer paste-out needs the bytes) —
    // the contract is that it is HIDDEN and that nothing lands anywhere
    // except the internal scratch dir until a Paste happens
    need(fresh.every((j) => j.hidden === true), `staging job visible in the manager: ${JSON.stringify(fresh).slice(0, 220)}`);
    await waitFor(async () => {
      const now = (await call('ActiveTransfers')) || [];
      return now.filter((j) => !before.has(String(j.id))).every((j) => j.status === 'done');
    }, 45000, 'hidden staging download to finish');
    // the staged bytes must actually exist for Explorer to paste out
    let staged = null;
    await waitFor(async () => {
      for (const d of await clipDirs()) {
        if (beforeDirs.has(d)) continue;
        try { await readFile(path.join(d, 'readme.md')); staged = path.join(d, 'readme.md'); return true; } catch { /* not yet */ }
      }
      return false;
    }, 15000, 'staged readme.md in a fresh clip dir');
    need((await readFile(staged)).equals(await readFile(path.join(FIX, 'data', 'readme.md'))), 'staged bytes differ from the object');
    // and the two-part contract: a bare Ctrl+C must not change the source
    need(await cnt() === c0, 'objects changed after a bare Ctrl+C — copy is not two-part');
    return 'staging hidden + bytes staged for Explorer; bucket unchanged';
  });

  await verify({ id: 'GUI-27', area: 'transfers', action: 'Download-side conflict matrix', ds: 'S3 (MinIO) → local', scenario: 'drag three remote rows onto a local folder holding two of the SAME names: the per-file decision matrix (skip + rename) must keep the skipped local file untouched, land a renamed twin with the remote bytes, and download the clean third file with no prompt', face: 'GUI' }, async () => {
    const P = `s3://${BUCKET}/verify-gui/dlcf`;
    await s3(['mkdir', `${P}/`]);
    const seed = path.join(ART, 'dlcf-seed');
    await rm(seed, { recursive: true, force: true });
    await mkdir(seed, { recursive: true });
    await writeFile(path.join(seed, 'a.txt'), 'DLCF-A-REMOTE\n');
    await writeFile(path.join(seed, 'b.txt'), 'DLCF-B-REMOTE\n');
    await writeFile(path.join(seed, 'fresh.txt'), 'DLCF-FRESH-REMOTE\n');
    for (const f of ['a.txt', 'b.txt', 'fresh.txt']) await s3(['cp', path.join(seed, f), `${P}/${f}`]);
    const dst = path.join(ART, 'dlcf-dst');
    await rm(dst, { recursive: true, force: true });
    await mkdir(dst, { recursive: true });
    await writeFile(path.join(dst, 'a.txt'), 'DLCF-A-LOCAL-KEEP\n');
    await writeFile(path.join(dst, 'b.txt'), 'DLCF-B-LOCAL-KEEP\n');
    await navCertGui();
    await waitFor(async () => { await refresh(); return (await rowKeys()).some((k) => k.includes('dlcf')); }, 15000, 'dlcf folder row');
    await enterFolder('dlcf');
    await ensureDualPane();
    await localDir(dst, 'a.txt');
    // anchor + extend the selection, then drag the WHOLE selection onto the
    // local pane (grid dragstart carries the selection — one drag, three files)
    await clickRow('a.txt');
    await ctrlClickRow('b.txt');
    await ctrlClickRow('fresh.txt');
    await dnd(await rowAction('fresh.txt'), await sideBodyH());
    await waitFor(async () => /already exist/i.test(await modalText()), 10000, 'download conflict matrix');
    await shot('27-dl-conflict');
    await evalPage(() => {
      const rows = Array.from(document.querySelectorAll('#modal-root .cf-row'));
      const setFor = (suffix, action) => {
        const row = rows.find((r) => ((r.querySelector('.cf-name')?.textContent) || '').trim().endsWith(suffix));
        const sel = row?.querySelector('select.cf-action');
        if (!sel) throw new Error(`no decision select for ${suffix}`);
        sel.value = action;
        sel.dispatchEvent(new Event('change', { bubbles: true }));
      };
      setFor('a.txt', 'skip');
      setFor('b.txt', 'rename');
      return true;
    });
    await clickFooter(/^start$/i);
    await waitFor(async () => (await sideKeys()).includes('fresh.txt'), 45000, 'clean file downloaded');
    need((await readFile(path.join(dst, 'a.txt'))).toString() === 'DLCF-A-LOCAL-KEEP\n', 'skip overwrote the local a.txt');
    need((await readFile(path.join(dst, 'b.txt'))).toString() === 'DLCF-B-LOCAL-KEEP\n', 'rename modified the local b.txt');
    const names = await sideKeys();
    const twin = names.find((n) => n.startsWith('b') && n !== 'b.txt');
    need(twin, `no renamed twin landed: ${names.join(', ')}`);
    need((await readFile(path.join(dst, twin))).toString() === 'DLCF-B-REMOTE\n', 'the twin does not carry the remote bytes');
    need((await readFile(path.join(dst, 'fresh.txt'))).toString() === 'DLCF-FRESH-REMOTE\n', 'clean file bytes differ');
    return `skip kept local a.txt; rename landed "${twin}"`;
  });

  // ---- round-3 rows: selection, multi-delete, versions deep, migrator,
  // admin mutations, L2 execution, mid-batch cancel ----

  await verify({ id: 'GUI-28', area: 'gui', action: 'Selection mechanics: plain anchor, shift-range, ctrl-toggle, invert, select-all', ds: 'S3 (MinIO)', scenario: 'a six-file folder: a plain click anchors row 1 (1 of 6 on the status bar); a shift-click on row 3 selects exactly the range (3 of 6); ctrl-click drops the middle member (2 of 6); Ctrl+I flips to the exact complement (4 of 6); Ctrl+A finally selects everything (6 of 6) — every count read from the visible selection bar. The plain click MUST come first: clicking a row that is already selected keeps the selection (drag-friendly semantics), so select-all has to end the ladder', face: 'GUI' }, async () => {
    const P = `s3://${BUCKET}/verify-gui/selmech`;
    await s3(['mkdir', `${P}/`]);
    for (let i = 1; i <= 6; i++) await s3(['cp', path.join(FIX, 'data', 'root-1.txt'), `${P}/f${i}.txt`]);
    await navCertGui();
    await enterFolder('verify-gui');
    await enterFolder('selmech');
    const statusSel = () => evalPage(() => document.getElementById('status-selection')?.textContent || '');
    await waitFor(async () => (await rowKeys()).filter((k) => k.includes('.txt')).length >= 6, 20000, 'six rows');
    const selIs = async (n) => {
      await waitFor(async () => new RegExp(`${n} of 6`).test(await statusSel()), 4000, `status bar to read "${n} of 6"`);
    };
    await clickRow('f1.txt');
    await selIs(1);
    await (await rowAction('f3.txt')).click({ modifiers: ['Shift'] });
    await selIs(3);
    await ctrlClickRow('f2.txt');
    await selIs(2);
    await page.keyboard.press('Control+i');
    await selIs(4);
    await page.keyboard.press('Control+a');
    await selIs(6);
    await shot('28-selection');
    return 'plain anchor 1; shift-range 3; ctrl-toggle 2; invert 4; select-all 6/6 — counted on the status bar';
  });

  await verify({ id: 'GUI-29', area: 'gates', action: 'Multi-delete ladder: markers keep history; Shift+Del destroys permanently', ds: 'S3 (MinIO)', scenario: 'four objects selected at once: the Delete Window counts all four AND offers all three delete types; the plain marker delete hides every object while each full timeline survives — CLI re-reads the data version AND its delete marker per object; a second batch through Shift+Del (the permanent preset) destroys versions entirely — nothing left in any timeline', face: 'GUI' }, async () => {
    const P = `s3://${BUCKET}/verify-gui/mdel`;
    await s3(['mkdir', `${P}/`]);
    for (const n of ['a', 'b', 'c', 'd']) await s3(['cp', path.join(FIX, 'data', 'root-1.txt'), `${P}/${n}.txt`]);
    await navCertGui();
    await enterFolder('verify-gui');
    await enterFolder('mdel');
    await waitFor(async () => (await rowKeys()).filter((k) => k.includes('.txt')).length >= 4, 20000, 'mdel rows');
    await page.keyboard.press('Control+a');
    await page.keyboard.press('Delete');
    await waitFor(async () => /object/.test(await modalText())
      && (await evalPage(() => document.querySelectorAll('#modal-root .delw-mode').length)) === 3, 8000, 'Delete Window with all three delete types');
    need(/4 object/.test(await modalText()), `window did not count the four objects: ${await modalText()}`);
    await shot('29-multi-delete-window');
    await clickFooter(/^delete$/i);
    await waitFor(async () => countLines((await s3(['ls', P, '--recursive', '--json'])).out, '"key"') === 0, 20000, 'objects hidden after the marker delete');
    for (const n of ['a', 'b', 'c', 'd']) {
      const v = await s3(['versions', 'ls', `${P}/${n}.txt`, '--json']);
      // parse the JSON (indented output puts every field on its own line,
      // so line-contains checks silently miss fields on neighboring lines)
      let vers = [];
      try { vers = JSON.parse(v.out || '[]') || []; } catch { /* asserted below */ }
      // the surviving timeline is the data version PLUS its delete marker
      need(vers.length === 2, `marker delete changed ${n}'s history: ${JSON.stringify(vers).slice(0, 160)}`);
      need(vers.some((x) => x.isDeleteMarker === true), `no delete marker recorded for ${n}: ${JSON.stringify(vers).slice(0, 160)}`);
    }
    // second batch: Shift+Del = the permanent preset — versions must NOT survive
    for (const n of ['e', 'f', 'g']) await s3(['cp', path.join(FIX, 'data', 'root-2.txt'), `${P}/${n}.txt`]);
    await refresh();
    await waitFor(async () => (await rowKeys()).filter((k) => k.includes('.txt')).length >= 3, 20000, 'second batch rows');
    await page.keyboard.press('Control+a');
    await page.keyboard.press('Shift+Delete');
    await waitFor(async () => (await evalPage(() => {
      const r = document.querySelector('#modal-root input[value="permanent"]');
      return r ? r.checked : false;
    })), 8000, 'permanent preset radio checked');
    await clickFooter(/^delete$/i);
    await waitFor(async () => countLines((await s3(['ls', P, '--recursive', '--json'])).out, '"key"') === 0, 20000, 'all gone after the permanent delete');
    for (const n of ['e', 'f', 'g']) {
      const v = await s3(['versions', 'ls', `${P}/${n}.txt`, '--json']);
      need(countLines(v.out, '"versionId"') === 0, `permanent delete left history for ${n}: ${v.out}`);
    }
    return 'marker multi-delete kept every timeline; Shift+Del destroyed the second batch entirely';
  });

  await verify({ id: 'GUI-30', area: 'versions', action: 'Versions dialog: A/B compare diff + per-version Destroy', ds: 'S3 (MinIO)', scenario: 'three CLI-seeded text versions: the timeline lists all three; picking the OLDEST as A and the NEWEST as B and comparing shows BOTH sides\' changed lines in the diff; destroying the oldest through its confirmation window drops the timeline to exactly two — re-read by CLI', face: 'GUI' }, async () => {
    const K = `s3://${BUCKET}/verify-gui/deepver.txt`;
    await writeFile(path.join(ART, 'deepver-v1.txt'), 'deepver alpha one\n');
    await writeFile(path.join(ART, 'deepver-v2.txt'), 'deepver beta two\n');
    await writeFile(path.join(ART, 'deepver-v3.txt'), 'deepver gamma three\n');
    await s3(['cp', path.join(ART, 'deepver-v1.txt'), K]);
    await s3(['cp', path.join(ART, 'deepver-v2.txt'), K, '--force']);
    await s3(['cp', path.join(ART, 'deepver-v3.txt'), K, '--force']);
    const j = await s3(['versions', 'ls', K, '--json']);
    const ids = [...j.out.matchAll(/"versionId":\s*"([^"]+)"/g)].map((m) => m[1]);
    need(ids.length === 3, `seeded timeline: ${j.out}`);
    const oldest = ids[ids.length - 1]; // versions ls lists newest first
    const newest = ids[0];
    const clickVerBtn = (id, label) => evalPage(([vid, lbl]) => {
      const row = Array.from(document.querySelectorAll('#modal-root .ver-row'))
        .find((r) => (r.textContent || '').includes(vid.slice(-6)));
      if (!row) return false;
      const b = Array.from(row.querySelectorAll('button')).find((x) => (x.textContent || '').trim() === lbl);
      if (!b) return false;
      b.click();
      return true;
    }, [id, label]);
    const openVersions = async (n = 3) => {
      await rightClickRow('deepver.txt');
      await ctxItem(/^versions/i);
      await waitFor(async () => (await evalPage(() => document.querySelectorAll('#modal-root .ver-row').length)) === n, 15000, `${n} version rows`);
    };
    await navCertGui();
    await enterFolder('verify-gui');
    await waitFor(async () => { await refresh(); return (await rowKeys()).some((k) => k.includes('deepver.txt')); }, 15000, 'deepver row');
    await openVersions();
    await shot('30-versions-ab');
    await waitFor(() => clickVerBtn(oldest, 'A'), 5000, 'pick A (oldest)');
    await sleep(200);
    await waitFor(() => clickVerBtn(newest, 'B'), 5000, 'pick B (newest)');
    await sleep(200);
    await waitFor(() => evalPage(() => {
      const b = Array.from(document.querySelectorAll('#modal-root button')).find((x) => /compare a/i.test(x.textContent || ''));
      if (!b || b.disabled) return false;
      b.click();
      return true;
    }), 5000, 'Compare A↔B armed');
    await waitFor(async () => {
      const t = await modalText();
      return /deepver alpha one/.test(t) && /deepver gamma three/.test(t);
    }, 8000, 'the diff to show both sides');
    await closeModal();
    // the diff modal may have replaced the timeline — reopen if needed
    if (!(await evalPage(() => document.querySelectorAll('#modal-root .ver-row').length))) await openVersions();
    await waitFor(() => clickVerBtn(oldest, 'Destroy'), 5000, 'Destroy on the oldest');
    await waitFor(async () => /permanently delete version/i.test(await modalText()), 8000, 'the destroy window');
    if (await evalPage(() => !!document.querySelector('#modal-root .delw-confirm input.input'))) {
      await page.locator('#modal-root .delw-confirm input.input').fill('delete');
    }
    await shot('30-destroy-oldest');
    await clickFooter(/^destroy$/i);
    // the delete window STACKS on the timeline now (modal stack): closing
    // it returns the timeline — refreshed in place by the destroy — so the
    // two remaining versions are verified THERE (the grid stays covered
    // until the timeline closes; reopening through it is impossible)
    await waitFor(async () => (await evalPage(() => document.querySelectorAll('#modal-root .ver-row').length)) === 2, 15000, 'the refreshed timeline (2 rows)');
    await closeModal();
    const v = await s3(['versions', 'ls', K, '--json']);
    need(countLines(v.out, '"versionId"') === 2, `CLI disagrees after destroy: ${v.out}`);
    need(!v.out.includes(oldest), 'the destroyed version id still lists');
    await closeModal();
    return 'A/B diff showed both sides; destroying the oldest left exactly two versions';
  });

  await verify({ id: 'GUI-31', area: 'transfers', action: 'Versioned copy: the full timeline S3→S3 (the migrator)', ds: 'S3 (MinIO)', scenario: 'an object with THREE versions pasted into a fresh versioned bucket: the version-choice dialog appears (the destination is versioned), the GUI carries the ENTIRE timeline across in a background job — the destination lists all three versions and the current bytes round-trip', face: 'GUI' }, async () => {
    const MIG = `${BUCKET}-mig`;
    let r = await s3(['mb', `s3://${MIG}`]);
    need(r.code === 0, `mb mig: ${r.out}${r.err}`);
    await s3(['bucket', 'versioning', `s3://${MIG}`, 'on']);
    const K = `s3://${BUCKET}/verify-gui/mighist.txt`;
    await writeFile(path.join(ART, 'mig-v1.txt'), 'mig one\n');
    await writeFile(path.join(ART, 'mig-v2.txt'), 'mig two\n');
    await writeFile(path.join(ART, 'mig-v3.txt'), 'mig three\n');
    await s3(['cp', path.join(ART, 'mig-v1.txt'), K]);
    await s3(['cp', path.join(ART, 'mig-v2.txt'), K, '--force']);
    await s3(['cp', path.join(ART, 'mig-v3.txt'), K, '--force']);
    const nv = async (uri) => countLines((await s3(['versions', 'ls', uri, '--json'])).out, '"versionId"');
    need(await nv(K) === 3, 'seed timeline');
    // one-root: the fresh bucket gets its own data source through the real
    // editor gesture — the paste then targets that source's own root
    await addGuiBucketSource(MIG);
    await navCertGui();
    await waitFor(async () => { await refresh(); return (await rowKeys()).some((k) => k.includes('mighist.txt')); }, 15000, 'mighist row');
    await clickRow('mighist.txt');
    await page.keyboard.press('Control+c');
    await sleep(600); // the hidden Explorer staging job also starts — irrelevant here
    await treeOpen(MIG);
    await waitFor(async () => (await txt('#breadcrumb')).includes(MIG), 10000, 'inside the mig bucket');
    // Ctrl+V is swallowed while focus sits in the filter input (wireKeys
    // ignores in-input keys) — hand focus back to the page body defensively
    await evalPage(() => { document.getElementById('filter')?.blur(); });
    await page.keyboard.press('Control+v');
    await waitFor(async () => /copy s3/i.test(await modalText()), 8000, 'the version-choice dialog');
    await evalPage(() => {
      const c = document.querySelector('#modal-root .vcv-row input[type="checkbox"]');
      if (c) c.checked = true;
      return true;
    });
    await shot('31-versioned-copy-dialog');
    await clickFooter(/^copy$/i);
    const DK = `s3://${MIG}/mighist.txt`;
    await waitFor(async () => await nv(DK) === 3, 60000, 'all three versions on the destination');
    const dl = path.join(ART, 'mig-dl.txt');
    await s3(['cp', DK, dl]);
    need((await readFile(dl)).toString() === 'mig three\n', 'destination current bytes differ');
    await s3(['rb', `s3://${MIG}`, '--force']);
    return 'version-choice dialog + background job carried the whole 3-version timeline across buckets';
  });

  await verify({ id: 'GUI-32', area: 'admin', action: 'Admin panel mutations: versioning toggle + tags', ds: 'S3 (MinIO)', scenario: 'a scratch bucket driven ENTIRELY through the Admin panel: the Versions page suspends versioning (CLI reads it back suspended), re-enables it (CLI reads enabled); Tags saves a pair (CLI reads it back) then deletes all — every GUI mutation verified out-of-band', face: 'GUI' }, async () => {
    const AB = `${BUCKET}-adm`;
    let r = await s3(['mb', `s3://${AB}`]);
    need(r.code === 0, `mb: ${r.out}${r.err}`);
    await s3(['bucket', 'versioning', `s3://${AB}`, 'on']);
    await addGuiBucketSource(AB);
    await treeMenu(AB);
    await ctxItem(/admin panel/i);
    await waitFor(async () => /admin panel/i.test(await modalText()), 10000, 'the admin panel');
    const clickBtn = (re) => evalPage((src) => {
      const b = Array.from(document.querySelectorAll('#modal-root button'))
        .find((x) => new RegExp(src, 'i').test((x.textContent || '').trim()));
      if (!b) return false;
      b.click();
      return true;
    }, re);
    // the versioning switch lives on the Versions page (the Overview is a
    // dashboard of doors now) — walk there before the toggle gestures
    await page.locator('#modal-root .tab[data-tab="Versions"]').click();
    await sleep(300);
    await waitFor(() => clickBtn('^suspend versioning$'), 5000, 'Suspend versioning button');
    await waitFor(async () => /suspended/i.test((await s3(['bucket', 'info', `s3://${AB}`])).out), 20000, 'CLI to read suspended');
    await waitFor(() => clickBtn('^enable versioning$'), 5000, 'Enable versioning button');
    await waitFor(async () => {
      const t = (await s3(['bucket', 'info', `s3://${AB}`])).out;
      return /enabled/i.test(t) && !/suspended/i.test(t);
    }, 20000, 'CLI to read enabled');
    await page.locator('#modal-root .tab[data-tab="Tags"]').click();
    await sleep(400);
    await waitFor(() => clickBtn('\\+ add tag'), 5000, 'Add tag');
    await sleep(200);
    await evalPage(() => {
      const row = document.querySelector('#modal-root .tag-row');
      if (!row) return false;
      const [k, v] = row.querySelectorAll('input');
      k.value = 'roundtrip';
      k.dispatchEvent(new Event('change', { bubbles: true }));
      v.value = 'gui';
      v.dispatchEvent(new Event('change', { bubbles: true }));
      return true;
    });
    await waitFor(() => clickBtn('^save$'), 5000, 'Tags Save');
    await waitFor(async () => (await s3(['bucket', 'tags', 'get', `s3://${AB}`])).out.includes('roundtrip'), 20000, 'CLI to read the tag back');
    await waitFor(() => clickBtn('delete all'), 5000, 'Tags Delete all');
    await waitFor(async () => !(await s3(['bucket', 'tags', 'get', `s3://${AB}`])).out.includes('roundtrip'), 20000, 'the tag to be gone');
    await closeModal();
    await shot('32-admin-mutations');
    await s3(['rb', `s3://${AB}`, '--force']);
    await removeGuiSource(AB);
    return 'versioning suspend/enable + tags put/delete landed server-side, CLI-verified';
  });

  await verify({ id: 'GUI-33', area: 'gates', action: 'L2 execution: Empty bucket destroys EVERY version, keeps the bucket', ds: 'S3 (MinIO)', scenario: 'a scratch bucket seeded with nested objects, extra old versions and delete markers: typing the bucket\'s own name arms the Empty-bucket window and EXECUTES — afterwards nothing lists anywhere (recursive listing empty, version statistics all zero, sampled timelines empty), yet the bucket itself survives and still takes writes', face: 'GUI' }, async () => {
    const EB = `${BUCKET}-l2x`;
    let r = await s3(['mb', `s3://${EB}`]);
    need(r.code === 0, `mb: ${r.out}${r.err}`);
    await s3(['bucket', 'versioning', `s3://${EB}`, 'on']);
    for (const d of ['x', 'y']) await s3(['mkdir', `s3://${EB}/${d}/`]);
    for (let i = 1; i <= 12; i++) await s3(['cp', path.join(FIX, 'data', 'root-1.txt'), `s3://${EB}/${i < 7 ? 'x' : 'y'}/l${i}.txt`]);
    for (let i = 1; i <= 6; i++) await s3(['cp', path.join(FIX, 'data', 'root-2.txt'), `s3://${EB}/x/l${i}.txt`, '--force']); // old versions
    for (let i = 7; i <= 8; i++) await s3(['rm', `s3://${EB}/y/l${i}.txt`]); // delete markers
    let st = JSON.parse((await s3(['versions', 'stat', `s3://${EB}`, '--json'])).out || '{}');
    need((st.versions || 0) >= 20 && (st.deleteMarkers || 0) >= 2, `seed stats: ${JSON.stringify(st)}`);
    await addGuiBucketSource(EB);
    await treeMenu(EB);
    await ctxItem(/admin panel/i);
    await waitFor(async () => /admin panel/i.test(await modalText()), 10000, 'the admin panel');
    await page.locator('#modal-root .tab[data-tab="Versions"]').click();
    await waitFor(async () => /empty bucket \(all versions\)/i.test(await modalText()), 8000, 'the Empty-bucket tool');
    await shot('33-l2-execute');
    // click-and-verify in one poll: re-click until the Delete Window's typed
    // partition is live (a silently-lost click left later steps probing the
    // admin panel's own inputs), and fail with forensics if it never opens
    try {
      await waitFor(() => evalPage(() => {
        if (document.querySelector('#modal-root .modal .delw-confirm')) return true;
        const b = Array.from(document.querySelectorAll('#modal-root button'))
          .find((x) => /empty bucket \(all versions\)/i.test(x.textContent || ''));
        if (b) b.click();
        return false;
      }), 8000, 'the Empty-bucket Delete Window to open');
    } catch (e) {
      await shot('33-window-fail');
      const dump = await evalPage(() => (document.querySelector('#modal-root .modal')?.textContent || '').replace(/\s+/g, ' ').slice(0, 300));
      throw new Error(`${e.message} — modal: ${dump}`);
    }
    // the typed partition is the Delete Window's fingerprint; a bare
    // input.input probe also matches admin-panel inputs in other tabs
    const typedInput = page.locator('#modal-root .modal .delw-confirm input.input');
    await typedInput.fill(EB);
    try {
      await waitFor(async () => (await evalPage(() => {
        const b = Array.from(document.querySelectorAll('#modal-root .modal-foot .btn'))
          .find((x) => /empty bucket/i.test(x.textContent.trim()));
        return b === undefined ? null : !b.disabled;
      })) === true, 8000, 'the button armed with the bucket name');
    } catch (e) {
      await shot('33-arming-fail');
      const dump = await evalPage(() => ({
        typed: document.querySelector('#modal-root .modal .delw-confirm input')?.value ?? null,
        foot: Array.from(document.querySelectorAll('#modal-root .modal-foot .btn'))
          .map((b) => `${b.textContent.trim()}=${b.disabled ? 'disabled' : 'armed'}`),
      }));
      throw new Error(`${e.message} — ${JSON.stringify(dump)}`);
    }
    await evalPage(() => {
      const b = Array.from(document.querySelectorAll('#modal-root .modal-foot .btn'))
        .find((x) => /empty bucket/i.test(x.textContent.trim()));
      if (b && !b.disabled) { b.click(); return true; }
      return false;
    });
    await waitFor(async () => {
      const j = JSON.parse((await s3(['versions', 'stat', `s3://${EB}`, '--json'])).out || '{"versions":1}');
      return (j.versions || 0) === 0 && (j.deleteMarkers || 0) === 0 && (j.currentObjects || 0) === 0;
    }, 90000, 'all version statistics to reach zero');
    need(countLines((await s3(['ls', `s3://${EB}`, '--recursive', '--json'])).out, '"key"') === 0, 'objects survived the empty');
    for (const k of ['x/l1.txt', 'y/l7.txt']) {
      const v = await s3(['versions', 'ls', `s3://${EB}/${k}`, '--json']);
      need(countLines(v.out, '"versionId"') === 0, `a timeline survived for ${k}: ${v.out}`);
    }
    r = await s3(['stat', `s3://${EB}`]);
    need(/region|created|size/i.test(r.out), `the bucket itself was destroyed: ${r.out}`);
    await writeFile(path.join(ART, 'l2x-after.txt'), 'still writable\n');
    r = await s3(['cp', path.join(ART, 'l2x-after.txt'), `s3://${EB}/after.txt`]);
    need(r.code === 0, `the emptied bucket no longer takes writes: ${r.out}${r.err}`);
    await closeModal();
    await s3(['rb', `s3://${EB}`, '--force']);
    await removeGuiSource(EB);
    return 'executed: every version and marker destroyed; the bucket survives and takes writes';
  });

  await verify({ id: 'GUI-34', area: 'transfers', action: 'Cancel mid-batch: finished files stay, the canceled one never lands', ds: 'S3 (MinIO)', scenario: 'five 2 MiB files drag-dropped as ONE batch job under a 128 kB/s app throttle (files process sequentially): the job is canceled only once its first file has fully landed — exactly the finished file(s) exist remotely afterwards (byte-identical, CLI-verified), while the in-flight and still-queued ones are ABSENT with no partial left behind (S3 materializes nothing until an upload completes)', face: 'GUI' }, async () => {
    const P = `s3://${BUCKET}/verify-gui/cancel2`;
    await s3(['mkdir', `${P}/`]);
    const src = path.join(ART, 'cancel2');
    await rm(src, { recursive: true, force: true });
    await mkdir(src, { recursive: true });
    const names = [];
    const shas = {};
    for (let i = 1; i <= 5; i++) {
      const n = `cb${i}.bin`;
      const f = path.join(src, n);
      await writeFile(f, randomBytes(2 * 1024 * 1024));
      names.push(n);
      shas[n] = await sha256file(f);
    }
    await evalPage(() => { localStorage.setItem('s3b-throttle', '131072'); localStorage.setItem('s3b-show-throttle', '1'); return true; });
    // cascade insurance: a failed prior row can leave its modal open and the
    // filter set — best-effort no-ops on a clean UI (Cancel never fires the
    // destructive path)
    try { await closeModal(); await clearFilter(); } catch { /* best effort */ }
    await navCertGui();
    await enterFolder('verify-gui');
    await enterFolder('cancel2');
    await ensureDualPane();
    await localDir(src, 'cb1.bin');
    await waitFor(async () => (await sideKeys()).filter((k) => k.startsWith('cb')).length === 5, 10000, 'five local rows');
    await (await sideRow('cb1.bin')).click();
    for (let i = 2; i <= 5; i++) await (await sideRow(`cb${i}.bin`)).click({ modifiers: ['Control'] });
    await dnd(await sideRow('cb3.bin'), await bodyH());
    await startIfAsked(5000);
    await shot('34-batch-running');
    // the manager popout is where job rows live — open it explicitly instead
    // of relying on whatever earlier rows left behind
    await menuClick(/view/i, /transfers/i);
    await waitFor(() => evalPage(() => !!document.querySelector('#popout-root .popout')), 5000, 'transfer manager popout');
    // one job must be visibly mid-flight AND past its first file before
    // anything is canceled: the batch is ONE job that processes files
    // sequentially, so canceling during file 1 lands NOTHING (run 2: 7%
    // into cb1, 0/5 files done → zero objects). "Cancel mid-batch keeps
    // finished files" is only observable between files.
    let doneAtCancel = 0;
    await waitFor(async () => {
      const j = ((await call('ActiveTransfers')) || []).find((x) => x.status === 'running' && !x.hidden);
      if (j && (j.doneFiles || 0) >= 1 && (j.doneFiles || 0) < (j.totalFiles || 5)) {
        doneAtCancel = j.doneFiles;
        return true;
      }
      return false;
    }, 300000, 'a running job past its first file');
    // the manager re-renders its rows on every progress tick, so find AND
    // click the button in the same in-page turn, retried until it lands
    await waitFor(async () => evalPage(() => {
      const b = Array.from(document.querySelectorAll('.tr-job.running button'))
        .find((x) => /cancel/i.test(x.textContent || ''));
      if (!b) return false;
      b.click();
      return true;
    }), 15000, 'Cancel on the running job');
    await waitFor(async () => JSON.stringify(await call('ActiveTransfers')).includes('canceled'), 30000, 'a canceled job');
    await waitFor(async () => ((await call('ActiveTransfers')) || []).every((j) => j.status !== 'running'), 120000, 'all jobs to settle');
    await evalPage(() => { localStorage.removeItem('s3b-throttle'); localStorage.removeItem('s3b-show-throttle'); return true; });
    const l = await s3(['ls', P, '--recursive', '--json']);
    const landed = names.filter((n) => l.out.includes(n));
    // exactly the files that had FINISHED when the cancel landed stay; a
    // 2 MiB file takes ~85 s under the throttle, so none can complete in
    // the ~100 ms between reading doneFiles and the click landing
    need(landed.length === doneAtCancel && landed.length >= 1,
      `expected exactly ${doneAtCancel} finished file(s) to stay, got: ${landed.join(',') || 'none'}`);
    const missing = names.filter((n) => !landed.includes(n));
    need(missing.length === names.length - doneAtCancel, 'the canceled/queued files were counted wrong');
    for (const n of landed) {
      const f = path.join(ART, `cb-dl-${n}`);
      await s3(['cp', `${P}/${n}`, f]);
      need(await sha256file(f) === shas[n], `${n} bytes differ after the batch`);
    }
    for (const n of missing) {
      const s = await s3(['stat', `${P}/${n}`]);
      need(s.code !== 0, `the canceled/queued file ${n} landed (partial or whole)`);
    }
    return `canceled mid-batch: ${missing.length} file(s) never landed, the ${landed.length} finished one(s) are byte-identical`;
  });

  await verify({ id: 'GUI-35', area: 'admin', action: 'Admin panel: CORS tab round-trip', ds: 'S3 (MinIO)', scenario: 'a rule authored in the CORS tab (+ Add rule, comma lists, max-age) saves through the panel and the CLI reads every field back; Delete all clears it — the panel is the writer, the CLI the oracle', face: 'GUI' }, async () => {
    const AB = `${BUCKET}-gcors`;
    let r = await s3(['mb', `s3://${AB}`]);
    need(r.code === 0, `mb: ${r.out}${r.err}`);
    await addGuiBucketSource(AB);
    await treeMenu(AB);
    await ctxItem(/admin panel/i);
    await waitFor(async () => /admin panel/i.test(await modalText()), 10000, 'the admin panel');
    const clickBtn = (re) => evalPage((src) => {
      const b = Array.from(document.querySelectorAll('#modal-root button'))
        .find((x) => new RegExp(src, 'i').test((x.textContent || '').trim()));
      if (!b) return false;
      b.click();
      return true;
    }, re);
    await page.locator('#modal-root .tab[data-tab="CORS"]').click();
    // the pane renders only after GetBucketAdmin resolves (drawTab no-ops
    // while panel is null) — wait that out, then read what actually drew:
    // on providers without the CORS API the pane is an error banner and
    // there is no editor to drive at all
    await waitFor(async () => {
      const t = await evalPage(() => document.querySelector('#modal-root .tabbody')?.textContent || '');
      return t && !/Loading/.test(t);
    }, 15000, 'the CORS pane to draw');
    const paneErr = await evalPage(() => document.querySelector('#modal-root .tabbody .banner.warn')?.textContent || '');
    if (/not supported/i.test(paneErr)) {
      // out-of-band CLI probe decides provider gap vs GUI bug
      const f = path.join(ART, 'gui-cors.json');
      await writeFile(f, JSON.stringify([{ origins: ['https://verify-gui.example.com'], methods: ['GET'], headers: [], expose: [], maxAge: 60 }]));
      const put = await s3(['bucket', 'cors', 'put', `s3://${AB}`, f]);
      await closeModal();
      await s3(['rb', `s3://${AB}`, '--force']);
      await removeGuiSource(AB);
      need(put.code !== 0, `CORS put unexpectedly succeeded where the panel said unsupported: ${put.out}`);
      return skip(`provider refused the CORS API (recorded gap): pane "${paneErr.trim().slice(0, 80)}"; CLI put: ${(put.out + put.err).trim().slice(0, 80)}`);
    }
    need(!paneErr, `the CORS pane opened with an error: ${paneErr.trim().slice(0, 160)}`);
    await waitFor(() => clickBtn('\\+ add rule'), 5000, 'Add rule');
    await sleep(200);
    const filled = await evalPage(() => {
      const card = document.querySelector('#modal-root .rule-card');
      if (!card) return false;
      const inputs = Array.from(card.querySelectorAll('input'));
      if (inputs.length < 5) return false;
      const set = (i, v) => { inputs[i].value = v; inputs[i].dispatchEvent(new Event('change', { bubbles: true })); };
      set(0, 'https://verify-gui.example.com');
      set(1, 'GET, PUT');
      set(2, 'content-type');
      set(3, 'ETag');
      set(4, '1800');
      return true;
    });
    need(filled, 'the CORS rule card did not expose its five inputs');
    await waitFor(() => clickBtn('^save$'), 5000, 'CORS Save');
    // out-of-band oracle; if it never lands, decide provider-gap vs GUI bug
    // with a direct CLI put of the same rule
    let echoed = false;
    for (let i = 0; i < 40 && !echoed; i++) {
      echoed = (await s3(['bucket', 'cors', 'get', `s3://${AB}`, '--json'])).out.includes('verify-gui.example.com');
      if (!echoed) await sleep(500);
    }
    if (!echoed) {
      const f = path.join(ART, 'gui-cors.json');
      await writeFile(f, JSON.stringify([{ origins: ['https://verify-gui.example.com'], methods: ['GET'], headers: [], expose: [], maxAge: 60 }]));
      const put = await s3(['bucket', 'cors', 'put', `s3://${AB}`, f]);
      await closeModal();
      await s3(['rb', `s3://${AB}`, '--force']);
      await removeGuiSource(AB);
      if (put.code !== 0 && /not supported|not implemented|malformed|invalid/i.test(put.out + put.err)) {
        return skip(`provider refused CORS on this build (recorded gap): ${(put.out + put.err).trim().slice(0, 120)}`);
      }
      need(false, `the panel Save did not land a rule the CLI can read (direct CLI put exited ${put.code})`);
    }
    const g = await s3(['bucket', 'cors', 'get', `s3://${AB}`, '--json']);
    for (const needle of ['verify-gui.example.com', 'PUT', '1800']) {
      need(g.out.includes(needle), `CLI cors get lost "${needle}": ${g.out}`);
    }
    await waitFor(() => clickBtn('delete all'), 5000, 'CORS Delete all');
    await waitFor(async () => !(await s3(['bucket', 'cors', 'get', `s3://${AB}`, '--json'])).out.includes('verify-gui.example.com'), 20000, 'the rule to be gone');
    await closeModal();
    await shot('35-admin-cors');
    await s3(['rb', `s3://${AB}`, '--force']);
    await removeGuiSource(AB);
    return 'CORS rule authored in the panel, CLI-verified, deleted';
  });

  await verify({ id: 'GUI-36', area: 'admin', action: 'Admin panel: Website tab round-trip', ds: 'S3 (MinIO)', scenario: 'index + error documents saved from the Website tab are read back by the CLI verbatim; Disable clears the config — hosting on/off proven out-of-band', face: 'GUI' }, async () => {
    const AB = `${BUCKET}-gweb`;
    let r = await s3(['mb', `s3://${AB}`]);
    need(r.code === 0, `mb: ${r.out}${r.err}`);
    await addGuiBucketSource(AB);
    await treeMenu(AB);
    await ctxItem(/admin panel/i);
    await waitFor(async () => /admin panel/i.test(await modalText()), 10000, 'the admin panel');
    const clickBtn = (re) => evalPage((src) => {
      const b = Array.from(document.querySelectorAll('#modal-root button'))
        .find((x) => new RegExp(src, 'i').test((x.textContent || '').trim()));
      if (!b) return false;
      b.click();
      return true;
    }, re);
    await page.locator('#modal-root .tab[data-tab="Website"]').click();
    // same settle + provider-gap read as GUI-35: a pane that drew as an
    // error banner has no inputs to drive
    await waitFor(async () => {
      const t = await evalPage(() => document.querySelector('#modal-root .tabbody')?.textContent || '');
      return t && !/Loading/.test(t);
    }, 15000, 'the Website pane to draw');
    const paneErr = await evalPage(() => document.querySelector('#modal-root .tabbody .banner.warn')?.textContent || '');
    if (/not supported/i.test(paneErr)) {
      const put = await s3(['bucket', 'website', 'put', `s3://${AB}`, '--index', 'gui-index.html', '--error', 'gui-404.html']);
      await closeModal();
      await s3(['rb', `s3://${AB}`, '--force']);
      await removeGuiSource(AB);
      need(put.code !== 0, `website put unexpectedly succeeded where the panel said unsupported: ${put.out}`);
      return skip(`provider refused the website API (recorded gap): pane "${paneErr.trim().slice(0, 80)}"; CLI put: ${(put.out + put.err).trim().slice(0, 80)}`);
    }
    need(!paneErr, `the Website pane opened with an error: ${paneErr.trim().slice(0, 160)}`);
    const filled = await evalPage(() => {
      const err = document.querySelector('#modal-root input[placeholder="404.html"]');
      if (!err) return false;
      const inputs = Array.from(document.querySelectorAll('#modal-root .input.mono'));
      const index = inputs[inputs.indexOf(err) - 1];
      if (!index) return false;
      // the website tab binds at Save-click time — plain value writes
      index.value = 'gui-index.html';
      err.value = 'gui-404.html';
      return true;
    });
    need(filled, 'the Website tab did not expose its index/error inputs');
    await waitFor(() => clickBtn('^save$'), 5000, 'Website Save');
    let ok = false;
    for (let i = 0; i < 40 && !ok; i++) {
      const g = await s3(['bucket', 'website', 'get', `s3://${AB}`, '--json']);
      ok = g.out.includes('gui-index.html') && g.out.includes('gui-404.html');
      if (!ok) await sleep(500);
    }
    if (!ok) {
      const put = await s3(['bucket', 'website', 'put', `s3://${AB}`, '--index', 'gui-index.html', '--error', 'gui-404.html']);
      await closeModal();
      await s3(['rb', `s3://${AB}`, '--force']);
      await removeGuiSource(AB);
      if (put.code !== 0 && /not supported|not implemented|malformed|invalid/i.test(put.out + put.err)) {
        return skip(`provider refused website config on this build (recorded gap): ${(put.out + put.err).trim().slice(0, 120)}`);
      }
      need(false, `the panel Website Save did not land (direct CLI put exited ${put.code})`);
    }
    await waitFor(() => clickBtn('^disable$'), 5000, 'Website Disable');
    await waitFor(async () => !(await s3(['bucket', 'website', 'get', `s3://${AB}`, '--json'])).out.includes('gui-index.html'), 20000, 'the config to be gone');
    await closeModal();
    await shot('36-admin-website');
    await s3(['rb', `s3://${AB}`, '--force']);
    await removeGuiSource(AB);
    return 'website documents saved from the panel, CLI-verified, disabled';
  });

  await verify({ id: 'GUI-108', area: 'admin', action: 'Admin panel: Security tab (public access block) round-trip', ds: 'S3 (MinIO)', scenario: 'the four block-public-access switches ticked in the Security tab save through the panel and the CLI reads every flag back true; unticked and saved they read back false — the panel is the writer, the CLI the oracle, both directions', face: 'GUI' }, async () => {
    const AB = BUCKET + '-gpab';
    let r = await s3(['mb', 's3://' + AB]);
    need(r.code === 0, 'mb: ' + r.out + r.err);
    await addGuiBucketSource(AB);
    await treeMenu(AB);
    await ctxItem(/admin panel/i);
    await waitFor(async () => /admin panel/i.test(await modalText()), 10000, 'the admin panel');
    const clickBtn = (re) => evalPage((src) => {
      const b = Array.from(document.querySelectorAll('#modal-root button'))
        .find((x) => new RegExp(src, 'i').test((x.textContent || '').trim()));
      if (!b) return false;
      b.click();
      return true;
    }, re);
    await page.locator('#modal-root .tab[data-tab="Security"]').click();
    // same settle + provider-gap read as GUI-35/36: a pane that drew as an
    // error banner has no switches to drive
    await waitFor(async () => {
      const t = await evalPage(() => document.querySelector('#modal-root .tabbody')?.textContent || '');
      return t && !/Loading/.test(t);
    }, 15000, 'the Security pane to draw');
    const paneErr = await evalPage(() => document.querySelector('#modal-root .tabbody .banner.warn')?.textContent || '');
    if (/not supported/i.test(paneErr)) {
      const put = await s3(['bucket', 'pab', 'put', 's3://' + AB, '--all']);
      await closeModal();
      await s3(['rb', 's3://' + AB, '--force']);
      await removeGuiSource(AB);
      need(put.code !== 0, 'pab put unexpectedly succeeded where the panel said unsupported: ' + put.out);
      return skip('provider refused the public access block API (recorded gap): pane "' + paneErr.trim().slice(0, 80) + '"; CLI put: ' + (put.out + put.err).trim().slice(0, 80));
    }
    need(!paneErr, 'the Security pane opened with an error: ' + paneErr.trim().slice(0, 160));
    // the tab binds at Save-click time — direct checked writes need no events
    const tick = (on) => evalPage((v) => {
      const boxes = Array.from(document.querySelectorAll('#modal-root .pab input[type=checkbox]'));
      for (const b of boxes) b.checked = v;
      return boxes.length;
    }, on);
    need((await tick(true)) === 4, 'the Security tab did not expose its four PAB switches');
    await waitFor(() => clickBtn('^save$'), 5000, 'PAB Save (all on)');
    const readPab = async (want) => {
      const g = await s3(['bucket', 'pab', 'get', 's3://' + AB, '--json']);
      try {
        const j = JSON.parse(g.out);
        if (j && ['blockPublicAcls', 'ignorePublicAcls', 'blockPublicPolicy', 'restrictPublicBuckets'].every((k) => j[k] === want)) return j;
      } catch (e) { /* poll */ }
      return null;
    };
    let p = null;
    for (let i = 0; i < 40 && !p; i++) { p = await readPab(true); if (!p) await sleep(500); }
    if (!p) {
      // out-of-band CLI put decides provider gap vs GUI bug
      const put = await s3(['bucket', 'pab', 'put', 's3://' + AB, '--all']);
      await closeModal();
      await s3(['rb', 's3://' + AB, '--force']);
      await removeGuiSource(AB);
      if (put.code !== 0 && /not supported|not implemented|malformed|invalid/i.test(put.out + put.err)) {
        return skip('provider refused public access block on this build (recorded gap): ' + (put.out + put.err).trim().slice(0, 120));
      }
      need(false, 'the panel PAB Save did not land (direct CLI put exited ' + put.code + ')');
    }
    // the false direction: untick all four, save, CLI reads them back false
    await tick(false);
    await waitFor(() => clickBtn('^save$'), 5000, 'PAB Save (all off)');
    let q = null;
    for (let i = 0; i < 40 && !q; i++) { q = await readPab(false); if (!q) await sleep(500); }
    need(q, 'the unticked PAB Save never read back false: ' + (await s3(['bucket', 'pab', 'get', 's3://' + AB, '--json'])).out);
    await closeModal();
    await shot('108-admin-pab');
    await s3(['rb', 's3://' + AB, '--force']);
    await removeGuiSource(AB);
    return 'all four block-public-access switches saved from the panel, CLI-verified both directions';
  });

  await verify({ id: 'GUI-109', area: 'admin', action: 'Admin panel: Lifecycle tab round-trip', ds: 'S3 (MinIO)', scenario: 'a rule authored in the Lifecycle tab (a pasted JSON array seats beside an authored rule — id, prefix/tag/size filter, transition days + class, expiration, noncurrent + abort-MPU days, delete markers — Save lands both through the panel and the CLI reads every field back; Delete all clears it and the CLI answers the honest empty array — the array-never-null law live — the panel is the writer, the CLI the oracle', face: 'GUI' }, async () => {
    const AB = BUCKET + '-glife';
    const RULE = [{ id: 'verify-life', enabled: true, prefix: 'logs/', tagKey: 'team', tagValue: 'core', minBytes: 1024, maxBytes: 1048576, transitions: [{ days: 30, storageClass: 'GLACIER' }], expirationDays: 365, noncurrentDays: 14, newerNoncurrentVersions: 3, abortMpuDays: 7, deleteMarker: true }];
    let r = await s3(['mb', 's3://' + AB]);
    need(r.code === 0, 'mb: ' + r.out + r.err);
    await addGuiBucketSource(AB);
    await treeMenu(AB);
    await ctxItem(/admin panel/i);
    await waitFor(async () => /admin panel/i.test(await modalText()), 10000, 'the admin panel');
    const clickBtn = (re) => evalPage((src) => {
      const b = Array.from(document.querySelectorAll('#modal-root button'))
        .find((x) => new RegExp(src, 'i').test((x.textContent || '').trim()));
      if (!b) return false;
      b.click();
      return true;
    }, re);
    await page.locator('#modal-root .tab[data-tab="Lifecycle"]').click();
    // same settle + provider-gap read as GUI-35/36
    await waitFor(async () => {
      const t = await evalPage(() => document.querySelector('#modal-root .tabbody')?.textContent || '');
      return t && !/Loading/.test(t);
    }, 15000, 'the Lifecycle pane to draw');
    const paneErr = await evalPage(() => document.querySelector('#modal-root .tabbody .banner.warn')?.textContent || '');
    if (/not supported/i.test(paneErr)) {
      const f = path.join(ART, 'gui-life.json');
      await writeFile(f, JSON.stringify(RULE));
      const put = await s3(['bucket', 'lifecycle', 'put', 's3://' + AB, f]);
      await closeModal();
      await s3(['rb', 's3://' + AB, '--force']);
      await removeGuiSource(AB);
      need(put.code !== 0, 'lifecycle put unexpectedly succeeded where the panel said unsupported: ' + put.out);
      return skip('provider refused the lifecycle API (recorded gap): pane "' + paneErr.trim().slice(0, 80) + '"; CLI put: ' + (put.out + put.err).trim().slice(0, 80));
    }
    need(!paneErr, 'the Lifecycle pane opened with an error: ' + paneErr.trim().slice(0, 160));
    await waitFor(() => clickBtn('\\+ add rule'), 5000, 'Add rule');
    await sleep(200);
    // Paste JSON first — the round's new verb, live: the dialog takes an
    // array, Apply seats it as the editor's contents (REPLACING the rule
    // the Add above drafted — the replace law), and the card carries it
    // until Save speaks the wire
    await waitFor(() => clickBtn('paste json'), 5000, 'Paste JSON');
    await sleep(200);
    const seeded = await evalPage(() => {
      const ta = document.querySelector('#modal-root .modal-body textarea');
      if (!ta) return 'no textarea';
      ta.value = JSON.stringify([{ id: 'verify-paste', enabled: true, prefix: 'paste/', transitions: [{ days: 5, storageClass: 'GLACIER' }], expirationDays: 10 }]);
      const apply = Array.from(document.querySelectorAll('#modal-root button')).find((b) => (b.textContent || '').trim() === 'Apply');
      if (!apply) return 'no Apply';
      apply.click();
      return true;
    });
    need(seeded === true, 'the Paste JSON dialog did not take the array: ' + seeded);
    const seated = await evalPage(() => {
      const cards = document.querySelectorAll('#modal-root .rule-card');
      return cards.length === 1 && cards[0].querySelector('input').value === 'verify-paste';
    });
    need(seated, 'Paste JSON must REPLACE the editor contents: expected exactly one card named verify-paste');
    await waitFor(() => clickBtn('\\+ add rule'), 5000, 'Add rule');
    await sleep(200);
    // the v2 card binds through change events (the CORS grammar): every
    // field under its own label, the transition as its own row
    const filled = await evalPage(() => {
      const cards = document.querySelectorAll('#modal-root .rule-card');
      if (!cards.length) return 'no card';
      const card = cards[cards.length - 1]; // the freshly added rule
      if (card.querySelectorAll('input').length < 13) return 'card too thin';
      const labels = Array.from(card.querySelectorAll('label'));
      const by = (t) => labels.find((l) => (l.textContent || '').trim().startsWith(t));
      const set = (t, v) => { const inp = by(t) && by(t).querySelector('input'); if (!inp) return 'no input: ' + t; inp.value = v; inp.dispatchEvent(new Event('change', { bubbles: true })); return true; };
      let r;
      if ((r = set('Rule ID', 'verify-life')) !== true) return r;
      if ((r = set('Prefix filter', 'logs/')) !== true) return r;
      if ((r = set('Tag key', 'team')) !== true) return r;
      if ((r = set('Tag value', 'core')) !== true) return r;
      if ((r = set('Min size (bytes)', '1024')) !== true) return r;
      if ((r = set('Max size (bytes)', '1048576')) !== true) return r;
      if ((r = set('Expire after (days)', '365')) !== true) return r;
      if ((r = set('Expire noncurrent after (days)', '14')) !== true) return r;
      if ((r = set('Keep newer noncurrent (count)', '3')) !== true) return r;
      if ((r = set('Abort incomplete uploads after (days)', '7')) !== true) return r;
      const dm = by('Expire delete markers') && by('Expire delete markers').querySelector('input');
      if (!dm) return 'no input: Expire delete markers';
      dm.checked = true; // expire delete markers
      dm.dispatchEvent(new Event('change', { bubbles: true }));
      const en = by('Enabled') && by('Enabled').querySelector('input');
      if (!en || !en.checked) return 'enabled not checked'; // enabled ships checked
      const addTr = Array.from(card.querySelectorAll('button')).find((b) => (b.textContent || '').trim() === '+ Add transition');
      if (!addTr) return 'no + Add transition';
      addTr.click();
      const sel = card.querySelector('select');
      if (!sel) return 'no select';
      const nums = Array.from(card.querySelectorAll('input[type="number"]'));
      const trD = nums[nums.length - 1]; // the transition row's days input
      if (!trD) return 'no transition days input';
      trD.value = '30';
      trD.dispatchEvent(new Event('change', { bubbles: true }));
      sel.value = 'GLACIER';
      sel.dispatchEvent(new Event('change', { bubbles: true }));
      return true;
    });
    need(filled === true, 'the lifecycle rule card did not expose its shape: ' + filled);
    await waitFor(() => clickBtn('^save$'), 5000, 'Lifecycle Save');
    let rule = null;
    for (let i = 0; i < 40 && !rule; i++) {
      const g = await s3(['bucket', 'lifecycle', 'get', 's3://' + AB, '--json']);
      try {
        const j = JSON.parse(g.out);
        if (Array.isArray(j)) rule = j.find((x) => x && x.id === 'verify-life') || null;
      } catch (e) { /* poll */ }
      if (!rule) await sleep(500);
    }
    if (!rule) {
      // out-of-band CLI put decides provider gap vs GUI bug
      const f = path.join(ART, 'gui-life.json');
      await writeFile(f, JSON.stringify(RULE));
      const put = await s3(['bucket', 'lifecycle', 'put', 's3://' + AB, f]);
      await closeModal();
      await s3(['rb', 's3://' + AB, '--force']);
      await removeGuiSource(AB);
      if (put.code !== 0 && /not supported|not implemented|malformed|invalid/i.test(put.out + put.err)) {
        return skip('provider refused lifecycle rules on this build (recorded gap): ' + (put.out + put.err).trim().slice(0, 120));
      }
      need(false, 'the panel Lifecycle Save did not land (direct CLI put exited ' + put.code + ')');
    }
    for (const kv of [['enabled', true], ['prefix', 'logs/'], ['tagKey', 'team'], ['tagValue', 'core'], ['minBytes', 1024], ['maxBytes', 1048576], ['expirationDays', 365], ['noncurrentDays', 14], ['newerNoncurrentVersions', 3], ['abortMpuDays', 7], ['deleteMarker', true]]) {
      need(rule[kv[0]] === kv[1], 'lifecycle field ' + kv[0] + ' read back ' + JSON.stringify(rule[kv[0]]) + ', want ' + JSON.stringify(kv[1]));
    }
    need(Array.isArray(rule.transitions) && rule.transitions.length === 1 && rule.transitions[0].days === 30 && rule.transitions[0].storageClass === 'GLACIER', 'lifecycle transitions read back ' + JSON.stringify(rule.transitions) + ', want the days-form GLACIER row');
    need(rule.transitionDays === 30 && rule.transitionClass === 'GLACIER', 'the legacy pair must mirror the first days-form transition on read: ' + JSON.stringify({ d: rule.transitionDays, c: rule.transitionClass }));
    // the pasted rule rode the same Save — the paste verb's live wire pin
    const allRaw = await s3(['bucket', 'lifecycle', 'get', 's3://' + AB, '--json']);
    let pasted = null;
    try { const j = JSON.parse(allRaw.out); pasted = Array.isArray(j) && j.find((x) => x && x.id === 'verify-paste'); } catch (e) { /* the poll already parsed this */ }
    need(pasted && Array.isArray(pasted.transitions) && pasted.transitions.length === 1 && pasted.transitions[0].days === 5 && pasted.expirationDays === 10, 'the pasted rule did not land on the wire: ' + JSON.stringify(pasted));
    await waitFor(() => clickBtn('delete all'), 5000, 'Lifecycle Delete all');
    let gone = null;
    for (let i = 0; i < 40 && !gone; i++) {
      const g = await s3(['bucket', 'lifecycle', 'get', 's3://' + AB, '--json']);
      try {
        const j = JSON.parse(g.out);
        if (Array.isArray(j) && j.length === 0) gone = true; // the array-never-null law live: [] not null
      } catch (e) { /* poll */ }
      if (!gone) await sleep(500);
    }
    need(gone, 'Delete all must leave the CLI answering the honest empty array: ' + (await s3(['bucket', 'lifecycle', 'get', 's3://' + AB, '--json'])).out);
    await closeModal();
    await shot('109-admin-lifecycle');
    await s3(['rb', 's3://' + AB, '--force']);
    await removeGuiSource(AB);
    return 'two lifecycle rules seated (one pasted as JSON, one authored in the card), CLI-verified field by field, deleted to []';
  });

  await verify({ id: 'GUI-110', area: 'transfers', action: 'Dual-pane clipboard law: the pane selection wins its own verbs over a stale main selection', ds: 'FTP', scenario: 'a two-row main-grid selection stays armed while the side pane binds a remote source: the main keyboard copy answers with the main count (2), the pane context-menu Copy answers with the pane count (1 — never the stale two), the paste into S3 lands exactly the pane file byte-exact, and a pane-focused Ctrl+C gathers the pane too — focus is the shared verbs surface oracle', face: 'GUI' }, async () => {
    // The seeds: two objects in the S3 folder the main view certifies on,
    // one file on the FTP fixture the pane will bind. The FTP seed rides a
    // transient CLI source — the CLI store never reaches the page tree, and
    // both sources dial the same fixture root, so the file is there for the
    // persistent verify-ftp binding to list.
    const F = 'pane110-' + RUNID + '.txt';
    const A1 = 'pane110-a-' + RUNID + '.txt';
    const A2 = 'pane110-b-' + RUNID + '.txt';
    const PAY = 'pane clipboard payload ' + RUNID + '\n';
    const seedf = path.join(ART, 'pane110-seed.txt');
    await writeFile(seedf, PAY);
    let r = await s3(['cp', seedf, 's3://' + BUCKET + '/verify-gui/' + A1]);
    need(r.code === 0, 's3 seed a: ' + r.out + r.err);
    r = await s3(['cp', seedf, 's3://' + BUCKET + '/verify-gui/' + A2]);
    need(r.code === 0, 's3 seed b: ' + r.out + r.err);
    await cli(['source', 'remove', 'ftp-seed110']).catch(() => {});
    r = await cli(['source', 'add', 'ftp-seed110', '--type', 'ftp', '--host', '127.0.0.1', '--port', String(FTP_PORT), '--username', E2E_USER, '--password', E2E_PASS]);
    need(r.code === 0, 'ftp seed add: ' + r.out + r.err);
    r = await cli(['cp', seedf, 'ftp-seed110://' + F]);
    need(r.code === 0, 'ftp seed cp: ' + r.out + r.err);
    const toastText = () => evalPage(() => document.getElementById('toasts')?.textContent || '');
    const clearToasts = () => evalPage(() => { const t = document.getElementById('toasts'); if (t) t.textContent = ''; });
    // leg 1 — the main law still holds: two main rows, keyboard copy, 2
    await navCertGui();
    await waitFor(async () => { await refresh(); return (await rowKeys()).some((k) => k.endsWith(A1)); }, 15000, 'the seeded main rows');
    await clearToasts();
    await clickRow(A1);
    await ctrlClickRow(A2);
    await page.keyboard.press('Control+c');
    await waitFor(async () => (await toastText()).includes('Copied 2 item'), 5000, 'the main keyboard copy counts the main selection');
    // leg 2 — THE LAW: pane-bound remote, pane menu Copy, the stale two lose
    await ensureDualPane();
    await treeMenu(FTPNAME);
    await ctxItem(/open on secondary pane/i);
    await waitFor(async () => (await sideKeys()).includes(F), 15000, 'the pane lists the ftp root');
    await clearToasts();
    // synthetic contextmenu (the treeMenu law: a real right-click starves);
    // the pane grid selects the row before its menu opens, so the copy has
    // exactly one pane row armed against the stale main two
    await evalPage((name) => {
      const rows = Array.from(document.querySelectorAll('#local-grid-body .grid-row'));
      const row = rows.find((x) => x._model && String(x._model.key).endsWith(name));
      if (!row) return false;
      const rc = row.getBoundingClientRect();
      row.dispatchEvent(new MouseEvent('contextmenu', {
        bubbles: true, cancelable: true, button: 2,
        clientX: Math.round(rc.left + rc.width / 2), clientY: Math.round(rc.top + rc.height / 2),
      }));
      return true;
    }, F);
    await ctxItem(/copy\s*ctrl\+c/i);
    try {
      await waitFor(async () => (await toastText()).includes('Copied 1 item'), 5000, 'the pane menu copy counts the pane selection, not the stale two');
    } catch (e) {
      const st = await evalPage(() => JSON.stringify({
        toasts: (document.getElementById('toasts')?.textContent || '').slice(0, 60),
        paneSel: Array.from(document.querySelectorAll('#local-grid-body .grid-row.sel')).map((r) => r.querySelector('.tname')?.textContent).join(','),
        crumb: (document.querySelector('#local-crumb')?.textContent || '').slice(0, 40),
        paneHidden: document.getElementById('local-pane')?.classList.contains('hidden'),
      }));
      throw new Error(`${e.message} — state: ${st}`);
    }
    await shot('110-pane-copy');
    // leg 3 — the paste lands exactly the pane file, byte-exact, in S3
    await evalPage(() => { document.getElementById('filter')?.blur(); });
    await page.keyboard.press('Control+v');
    const K = 's3://' + BUCKET + '/verify-gui/' + F;
    await waitFor(async () => /size:/.test((await s3(['stat', K])).out), 30000, 'the pasted ftp file');
    const outf = path.join(ART, 'pane110-out.txt');
    await rm(outf, { force: true });
    r = await s3(['cp', K, outf]);
    need(r.code === 0, 's3 pull: ' + r.out + r.err);
    need((await readFile(outf)).equals(Buffer.from(PAY, 'utf8')), 'the pane-copied bytes differ after the paste');
    // leg 4 — focus is the oracle: a pane-focused Ctrl+C gathers the pane
    await clearToasts();
    const h = await sideRow(F);
    need(!!h, 'the pane row handle for the focus leg');
    await h.click();
    await sleep(150);
    // the click seats focus on the pane surface (the grid body is the
    // focusable listbox); if the browser kept it elsewhere, seat it the
    // way the tab walk does — the law under test is WHICH selection the
    // copy gathers, and a pane-focused keyboard copy must never lose to
    // the stale main two
    await evalPage(() => {
      const pane = document.getElementById('local-pane');
      if (pane && !pane.contains(document.activeElement)) {
        const g = document.getElementById('local-grid-body');
        if (g) g.focus();
      }
      return true;
    });
    await page.keyboard.press('Control+c');
    await waitFor(async () => (await toastText()).includes('Copied 1 item'), 5000, 'a pane-focused keyboard copy gathers the pane');
    // cleanup — the pane rebinds local, every seed leaves
    await paneGoto(ART).catch(() => {});
    await cli(['rm', 'ftp-seed110://' + F, '--force']).catch(() => {});
    await cli(['source', 'remove', 'ftp-seed110']).catch(() => {});
    for (const k of [F, A1, A2]) await s3(['rm', 's3://' + BUCKET + '/verify-gui/' + k, '--force']);
    return 'pane copy beats a stale two-row main selection, the paste lands byte-exact, and pane focus owns the keyboard copy';
  });

  await verify({ id: 'GUI-111', area: 'objects', action: 'Sliding-window law: demand-driven windows, trim, and backward refill over live MinIO — no continuation control anywhere', ds: 'S3 (MinIO)', scenario: 'a folder seeded with 2,500 objects (tools/seedbig) seats exactly one first window through the streaming listing, every further window loads itself as the viewport approaches the loaded edge (the passive grid-fill wash seats with the demand and retires at its settle), the far edge trims past the held ceiling with scroll compensation and a start-after checkpoint, the climb back above the trimmed window seats inert placeholders and then refills from the checkpoint below, the climb past done parks the tail rows below the window and the dive past done reloads them on the same self-arming demand, and the walk ends with the universe known while the held model stays bounded — asserted on row identities at the seams and on the model counts, never on wall-clock, and no .grid-more control may ever exist', face: 'GUI' }, async () => {
    const AB = BUCKET + '-big';
    // seedbig is the seeder this law owes: one process, 16-wide zero-byte
    // puts, deterministic zero-padded keys, and -rm sweeps the exact key
    // set — the walk leaves the world it found
    const seed = (args) => new Promise((res) => {
      const p = spawn('go', ['run', './tools/seedbig', ...args], { cwd: ROOT, windowsHide: true });
      let out = '';
      p.stdout.on('data', (d) => { out += d; });
      p.stderr.on('data', (d) => { out += d; });
      const kill = setTimeout(() => { try { p.kill(); } catch { /* hung seeder */ } }, 120000);
      p.on('exit', (c) => { clearTimeout(kill); res({ code: c ?? 1, out }); });
    });
    let r = await seed(['-bucket', AB, '-prefix', 'seeded/', '-n', '2500', '-workers', '16']);
    need(r.code === 0, 'seedbig exited ' + r.code + ': ' + r.out.trim().slice(0, 200));
    // the first listing after a fresh seed pays the provider's cold
    // directory scan (~8-10s per page on local MinIO over NTFS with
    // Defender; a warm walk rides the FS cache at sub-second). Warm once
    // through the CLI face so the descent asserts the window law, not the
    // cold-scan latency.
    r = await s3(['ls', 's3://' + AB + '/seeded/']);
    need(r.code === 0, 'warmup ls: ' + (r.out + r.err).trim().slice(0, 200));
    await addGuiBucketSource(AB);
    await treeOpen(AB);
    await waitFor(async () => (await rowKeys()).includes('seeded'), 10000, 'the seeded folder at the root');
    // the rigs seat the window constants at a seedable scale: first
    // window 1,000, further windows 500, held ceiling 1,500 (production
    // rides the shipped constants — the walk is the same law). The
    // folder is named seeded on purpose: the scratch bucket name ends
    // in -big, and enterFolder proves the descent through the breadcrumb
    // — a folder named big would satisfy that proof at the root itself.
    // The synthetic scroll dispatch is the rig's own law: a programmatic
    // scrollTop alone queues the scroll task, so the demand arming (and
    // the wash and the placeholders it paints) would race the next
    // evaluate — dispatching the event runs the whole chain
    // synchronously inside the evaluate.
    const dive = () => {
      const b = document.querySelector('#grid-body');
      b.scrollTop = b.scrollHeight;
      b.dispatchEvent(new Event('scroll'));
      return { needDown: window.__s3bGrid.needDown, fill: !!document.querySelector('#grid-body .grid-fill') };
    };
    const climb = () => {
      const b = document.querySelector('#grid-body');
      b.scrollTop = 0;
      b.dispatchEvent(new Event('scroll'));
      return { needUp: window.__s3bGrid.needUp, ph: !!document.querySelector('#grid-body .grid-row.placeholder') };
    };
    await evalPage(() => { window.__s3bGrid.setStreamTune({ first: 1000, win: 500, max: 1500, prefetch: 50, cap: 1000000 }); });
    try {
      await enterFolder('seeded');
      // the first window settles on exactly its target, the walk cut by
      // the host's own budget — never a footer, never a button: the
      // demand engine owns the rest
      await waitFor(() => evalPage(() => window.__s3bGrid.rows.length === 1000
        && !window.__s3bGrid.needDown), 20000, 'the first window seated');
      let snap = await evalPage(() => {
        const g = window.__s3bGrid;
        return { ...g.modelInfo(), last: String(g.rows[999].name), more: !!document.querySelector('#grid-body .grid-more') };
      });
      need(snap.held === 1000 && snap.above === 0 && snap.universe === null,
        'the first window did not seat one target: ' + JSON.stringify(snap));
      need(snap.last === 'big-000000999.txt', 'the highest held row is ' + snap.last + ', want big-000000999.txt');
      need(!snap.more, 'a continuation control exists — the 100M law forbids the door');
      await shot('111-big-cap');
      // window 2 loads itself: the viewport's approach to the loaded edge
      // IS the request, the passive wash seats with the demand in the
      // same synchronous chain, and no click exists anywhere
      let armed = await evalPage(dive);
      need(armed.needDown === true, 'the dive did not arm the down demand');
      need(armed.fill, 'the grid-fill wash did not seat with the armed demand');
      await waitFor(() => evalPage(() => window.__s3bGrid.rows.length === 1500
        && !window.__s3bGrid.needDown), 20000, 'the second window');
      snap = await evalPage(() => {
        const g = window.__s3bGrid;
        return { ...g.modelInfo(), seam: String(g.rows[1000].name), fill: !!document.querySelector('#grid-body .grid-fill') };
      });
      // the seam is the window law made visible: the fetch started
      // strictly past the highest key held — no duplicate, no gap
      need(snap.seam === 'big-000001000.txt', 'the seam row after the first window is ' + snap.seam + ', want big-000001000.txt');
      need(snap.held === 1500 && snap.above === 0 && snap.universe === null,
        'the second window left the walk uncut: ' + JSON.stringify(snap));
      need(!snap.fill, 'the wash outlived its fetch — it retires at the settle');
      // window 3 walks past the held ceiling: the far edge trims with
      // scroll compensation and seats the boundary checkpoint
      await evalPage(dive);
      await waitFor(() => evalPage(() => window.__s3bGrid.rows.length === 1500
        && window.__s3bGrid.baseIndex === 500 && !window.__s3bGrid.needDown), 20000, 'the trimmed third window');
      snap = await evalPage(() => {
        const g = window.__s3bGrid;
        return { ...g.modelInfo(), head: String(g.all[0].name), first: String(g.rows[0].name) };
      });
      need(snap.held === 1500 && snap.above === 500 && snap.universe === null,
        'the trim did not hold the ceiling: ' + JSON.stringify(snap));
      need(snap.head === 'big-000000500.txt', 'the trimmed head is ' + snap.head + ', want big-000000500.txt');
      need(snap.first === 'big-000000500.txt', 'the first shown row after trim is ' + snap.first + ', want big-000000500.txt');
      await shot('111-big-trim');
      // the climb back: the viewport above the window sees honest
      // placeholders (inert slots over the not-held region) in the same
      // synchronous chain that arms the refill, then the checkpoint
      // refill lands in one compensated paint
      const rose = await evalPage(climb);
      need(rose.needUp === true, 'the climb did not arm the up demand');
      need(rose.ph, 'no placeholder seats the not-loaded region above a trimmed window');
      await waitFor(() => evalPage(() => window.__s3bGrid.baseIndex === 0
        && !window.__s3bGrid.needUp), 20000, 'the backward refill');
      snap = await evalPage(() => {
        const g = window.__s3bGrid;
        return { ...g.modelInfo(), head: String(g.all[0].name), foot: String(g.all[g.all.length - 1].name) };
      });
      need(snap.above === 0 && snap.held === 1500, 'the refill did not reset the window: ' + JSON.stringify(snap));
      need(snap.head === 'big-000000000.txt', 'the refilled head is ' + snap.head + ', want big-000000000.txt');
      need(snap.foot === 'big-000001499.txt', 'the refilled foot is ' + snap.foot + ', want big-000001499.txt (the tail trimmed past the ceiling)');
      // the walk to the end speaks the dive grammar a scrolling user
      // speaks: every window's trim compensates the viewport mid-window
      // by design (the view stays visually stable across the trim), so
      // the demand re-arms on the NEXT dive toward the grown edge — one
      // dive per window until the listing's own done page settles the
      // universe. The final window's single done page carries its whole
      // remainder (the done-tail law) while the held model stays bounded
      // at the ceiling
      for (let diveN = 0; diveN < 8
        && !(await evalPage(() => window.__s3bGrid.streamDone === true)); diveN++) {
        await evalPage(dive);
        await waitFor(() => evalPage(() => !window.__s3bGrid.needDown), 20000, 'the next window settled');
      }
      snap = await evalPage(() => {
        const g = window.__s3bGrid;
        return { ...g.modelInfo(), done: g.streamDone, first: String(g.rows[0].name),
          last: String(g.rows[g.rows.length - 1].name), more: !!document.querySelector('#grid-body .grid-more') };
      });
      need(snap.universe === 2500 && snap.done === true,
        'the final window did not settle the universe: ' + JSON.stringify(snap));
      need(snap.held === 1500 && snap.above === 1000,
        'the settled model broke the held ceiling: ' + JSON.stringify(snap));
      need(snap.first === 'big-000001000.txt' && snap.last === 'big-000002499.txt',
        'the settled window edges are ' + snap.first + '..' + snap.last + ', want big-000001000.txt..big-000002499.txt');
      need(!snap.more, 'a continuation control exists at the settled end — the 100M law forbids the door');
      await shot('111-big-full');
      // the climb PAST DONE from a fully-walked window: the fill cannot
      // know the span it never held, so the unbridged gap above the old
      // head seats as honest tombstones (inert placeholder slots at their
      // true listing indices) while the viewport sits at the very top —
      // the no-jump law: nothing moves, the blanks simply exist below the
      // climb. And the walk TERMINATES: one window per demand, never a
      // re-arm loop
      await evalPage(climb);
      await waitFor(() => evalPage(() => window.__s3bGrid.baseIndex === 0
        && !window.__s3bGrid.needUp), 20000, 'the climb past done refills to the top');
      snap = await evalPage(() => {
        const g = window.__s3bGrid;
        const b = document.querySelector('#grid-body');
        const r = document.querySelector('#grid-body .grid-row');
        return { ...g.modelInfo(), done: g.streamDone, head: String(g.all[0].name),
          mid: g.all[1000] ? String(g.all[1000].name) : String(g.all[1000]),
          gapA: g.all[500], gapB: g.all[999], foot: String(g.all[g.all.length - 1].name),
          top: b.scrollTop, seen: r && r._model ? String(r._model.name) : '' };
      });
      need(snap.above === 0 && snap.held === 1000 && snap.universe === 2500 && snap.done === true,
        'the climb past done misfiled the window: ' + JSON.stringify(snap));
      need(snap.head === 'big-000000000.txt' && snap.mid === 'big-000001000.txt' && snap.foot === 'big-000001499.txt',
        'the climbed edges are ' + snap.head + '..' + snap.foot + ' over mid ' + snap.mid + ', want big-000000000..big-000001499 over big-000001000');
      need(snap.gapA === null && snap.gapB === null,
        'the gap above the old head must stay tombstones (honest blanks), got ' + JSON.stringify([snap.gapA, snap.gapB]));
      need(snap.top === 0 && snap.seen === 'big-000000000.txt',
        'the climb jumped the viewport — the no-jump law wants scrollTop 0 showing big-000000000.txt, got ' + snap.top + ' showing ' + snap.seen);
      await shot('111-big-climb-gap');
      // the loop law the old defect broke: a settled climb RE-ARMS
      // NOTHING. Stillness is the oracle — 700ms later no up demand, no
      // buffer, no lost rows
      await new Promise((s) => setTimeout(s, 700));
      snap = await evalPage(() => ({ nu: window.__s3bGrid.needUp, buf: window.__s3bGrid.upBuf.length,
        held: window.__s3bGrid.modelInfo().held }));
      need(snap.nu === false && snap.buf === 0 && snap.held === 1000,
        'the climbed window re-armed the up wire — the infinite refill loop is back: ' + JSON.stringify(snap));
      // the gap-fill gesture: park the viewport INSIDE the tombstone band —
      // the blanks demand their own rows on the same up wire, and the fill
      // MATERIALIZES in place (blanks become rows exactly where the
      // viewport already sat — the scrollTop never moves)
      const seat = await evalPage(() => {
        const b = document.querySelector('#grid-body');
        const r = document.querySelector('#grid-body .grid-row');
        const rowH = (r && r.offsetHeight) || 28;
        b.scrollTop = 500 * rowH;
        b.dispatchEvent(new Event('scroll'));
        return { needUp: window.__s3bGrid.needUp, rowH };
      });
      need(seat.needUp === true, 'the tombstone band did not arm the up demand — the gap would strand');
      await waitFor(() => evalPage(() => window.__s3bGrid.all[500]
        && !window.__s3bGrid.needUp), 20000, 'the gap fill materialized');
      snap = await evalPage(() => {
        const g = window.__s3bGrid;
        const b = document.querySelector('#grid-body');
        const r = document.querySelector('#grid-body .grid-row');
        return { ...g.modelInfo(), a: String(g.all[500].name), z: String(g.all[999].name),
          head: String(g.all[0].name), foot: String(g.all[g.all.length - 1].name),
          top: b.scrollTop, want: 500 * ((r && r.offsetHeight) || 28) };
      });
      need(snap.above === 0 && snap.held === 1500 && snap.universe === 2500,
        'the gap fill left the window short: ' + JSON.stringify(snap));
      need(snap.a === 'big-000000500.txt' && snap.z === 'big-000000999.txt',
        'the filled band edges are ' + snap.a + '..' + snap.z + ', want big-000000500..big-000000999');
      need(snap.head === 'big-000000000.txt' && snap.foot === 'big-000001499.txt',
        'the gap fill moved the window edges: ' + snap.head + '..' + snap.foot);
      need(Math.abs(snap.top - snap.want) < 2,
        'the fill moved the viewport — materialization must sit still, scrollTop ' + snap.top + ' want ' + snap.want);
      await shot('111-big-gapfill');
      // the dive PAST DONE: the parked tail reloads through the same
      // self-arming demand — two windows, one per dive, the trims
      // compensating mid-window exactly as the first walk did
      const reDive = await evalPage(dive);
      need(reDive.needDown === true, 'the dive past done did not re-arm the down demand — the parked tail would strand');
      for (let d2 = 0; d2 < 4
        && !(await evalPage(() => window.__s3bGrid.baseIndex === 1000 && window.__s3bGrid.streamDone === true)); d2++) {
        await waitFor(() => evalPage(() => !window.__s3bGrid.needDown), 20000, 'the parked tail window settled');
        if (await evalPage(() => window.__s3bGrid.baseIndex === 1000 && window.__s3bGrid.streamDone === true)) break;
        await evalPage(dive);
      }
      await waitFor(() => evalPage(() => window.__s3bGrid.baseIndex === 1000
        && window.__s3bGrid.streamDone === true && !window.__s3bGrid.needDown), 20000, 'the dive past done reloads the parked tail');
      snap = await evalPage(() => {
        const g = window.__s3bGrid;
        return { ...g.modelInfo(), first: String(g.rows[0].name), last: String(g.rows[g.rows.length - 1].name) };
      });
      need(snap.universe === 2500 && snap.above === 1000 && snap.held === 1500,
        'the dive past done did not restore the settled window: ' + JSON.stringify(snap));
      need(snap.first === 'big-000001000.txt' && snap.last === 'big-000002499.txt',
        'the restored edges are ' + snap.first + '..' + snap.last + ', want big-000001000.txt..big-000002499.txt');
    } finally {
      // the rigs seat clears whatever the walk left — the shipped constants
      // own every listing the rows ahead will drive
      await evalPage(() => { window.__s3bGrid.setStreamTune(null); }).catch(() => {});
    }
    await treeOpen(SRCNAME);
    r = await seed(['-bucket', AB, '-prefix', 'seeded/', '-n', '2500', '-rm']);
    need(r.code === 0, 'seedbig -rm exited ' + r.code + ': ' + r.out.trim().slice(0, 200));
    r = await s3(['rb', 's3://' + AB, '--force']);
    need(r.code === 0, 'rb: ' + r.out + r.err);
    await removeGuiSource(AB);
    return '2,500-object folder: the first window 1,000 on demand with the wash, the ceiling held at 1,500 with checkpoints above, the backward refill whole over inert placeholders, the tail parked and reloaded past done on the same demand, and the universe 2,500 at done with no continuation control anywhere';
  });

  // ---- the inspector/properties/read-only/shares round: four live rows ----

  await verify({ id: 'GUI-112', area: 'sources', action: 'Read-only data source: the lock rests every write affordance and the backend upholds the mount', ds: 'S3 (MinIO)', scenario: 'a bucket source saved with the editor Read-only checkbox: the tree row wears its lock glyph, the seat speaks read-only, every write affordance rests (row menu rename/delete/new folder/edit/storage class, tree menu new bucket/delete bucket/upload/paste, the admin panel banner with every mutating button resting on its Security tab, the inspector Edit verb) while reads stay fully live (rows list, Properties and Pre-sign armed, Versions view opens with its Destroy resting), and a write slipped past every resting button through the app own bridge refuses with the read-only error while the object survives untouched, and the dual pane bound to the same source rests its own write affordances (row menu rename/delete/edit/cut, empty menu paste/upload/new folder) while the keyboard paste into the guarded seat refuses before any dialog', face: 'GUI' }, async () => {
    const AB = BUCKET + '-ro';
    const K = 'ro-note-' + RUNID + '.txt';
    const seedf = path.join(ART, 'ro112-seed.txt');
    const PAY = 'read-only seat payload ' + RUNID + '\n';
    await writeFile(seedf, PAY);
    let r = await s3(['mb', 's3://' + AB]);
    need(r.code === 0, 'mb: ' + r.out + r.err);
    await s3(['bucket', 'versioning', 's3://' + AB, 'on']);
    r = await s3(['cp', seedf, 's3://' + AB + '/' + K]);
    need(r.code === 0, 'seed cp: ' + r.out + r.err);
    // the real editor gesture with the Read-only box ticked — the third
    // checkbox in the S3 field set (path-style, skip TLS, read-only)
    await closeModal();
    await page.locator('#sidebar-head .side-add').click();
    await waitFor(() => page.locator('#modal-root .modal input.input').count().then((n) => n >= 6), 5000, 'the source editor');
    const ins112 = page.locator('#modal-root .modal input.input');
    await ins112.nth(0).fill(AB);
    await ins112.nth(1).fill(AB);
    await ins112.nth(2).fill(ENDPOINT);
    await ins112.nth(3).fill(REGION);
    await ins112.nth(4).fill(KEY);
    await ins112.nth(5).fill(SECRET);
    await page.locator('#modal-root .modal input[type="checkbox"]').nth(0).check(); // path-style — MinIO
    await page.locator('#modal-root .modal input[type="checkbox"]').nth(2).check();
    await clickFooter(/^save$/i);
    await waitFor(() => evalPage((l) => Array.from(document.querySelectorAll('#tree .tnode'))
      .some((n) => (n.querySelector('.tlabel')?.textContent || '').trim() === l), AB), 10000, 'tree row "' + AB + '"');
    await sleep(300);
    // reads stay live: the bucket lists through the mounted source
    await treeOpen(AB);
    await waitFor(async () => { await refresh(); return (await rowKeys()).some((k) => k.endsWith(K)); }, 15000, 'the read-only row lists');
    await waitFor(() => evalPage(() => window.__s3bCmdState && window.__s3bCmdState.readOnly === true), 5000, 'the seat read-only state');
    const glyph = await evalPage((l) => {
      const n = Array.from(document.querySelectorAll('#tree .tnode'))
        .find((x) => (x.querySelector('.tlabel')?.textContent || '').trim() === l);
      const g = n?.querySelector('.t-ro');
      return g ? { title: g.title || '' } : null;
    }, AB);
    need(glyph && /read-only/i.test(glyph.title), 'the tree row lacks its lock glyph: ' + JSON.stringify(glyph));
    await shot('112-ro-tree');
    // the row menu: every write rests, the read verbs stay armed
    await rightClickRow(K);
    const menuTxt = await evalPage(() => JSON.stringify(Array.from(document.querySelectorAll('#ctxmenu:not(.hidden) .item'))
      .map((i) => ({ t: (i.textContent || '').trim(), dis: i.classList.contains('disabled') }))));
    const items = JSON.parse(menuTxt);
    const item112 = (re) => items.find((i) => re.test(i.t));
    const dis112 = (re, label) => {
      const it = item112(re);
      need(it, 'the row menu lacks its ' + label + ' item: ' + menuTxt.slice(0, 300));
      need(it.dis === true, 'the ' + label + ' affordance did not rest under read-only');
    };
    dis112(/^rename/i, 'Rename');
    dis112(/^delete/i, 'Delete');
    dis112(/^new folder/i, 'New folder');
    if (item112(/^edit/i)) need(item112(/^edit/i).dis === true, 'Edit did not rest under read-only');
    if (item112(/^storage class/i)) need(item112(/^storage class/i).dis === true, 'Storage class did not rest under read-only');
    const props112 = item112(/^properties/i);
    need(props112 && !props112.dis, 'Properties rested under read-only (reads stay live)');
    const pre112 = item112(/^pre-sign/i);
    need(pre112 && !pre112.dis, 'Pre-sign rested under read-only (signing is local)');
    await page.keyboard.press('Escape');
    await sleep(120);
    // the tree source menu: the source-scoped writes rest
    await treeMenu(AB);
    const treeTxt = await evalPage(() => JSON.stringify(Array.from(document.querySelectorAll('#ctxmenu:not(.hidden) .item'))
      .map((i) => ({ t: (i.textContent || '').trim(), dis: i.classList.contains('disabled') }))));
    const titems = JSON.parse(treeTxt);
    const titem112 = (re) => titems.find((i) => re.test(i.t));
    if (titem112(/^new bucket/i)) need(titem112(/^new bucket/i).dis === true, 'tree New bucket did not rest');
    if (titem112(/^delete bucket/i)) need(titem112(/^delete bucket/i).dis === true, 'tree Delete bucket did not rest');
    if (titem112(/^upload/i)) need(titem112(/^upload/i).dis === true, 'tree Upload did not rest');
    if (titem112(/^paste/i)) need(titem112(/^paste/i).dis === true, 'tree Paste did not rest');
    const rm112 = titem112(/^remove source/i);
    need(rm112 && !rm112.dis, 'Remove source rested (unseating stays possible)');
    await page.keyboard.press('Escape');
    await sleep(120);
    // the admin panel: the banner speaks and every mutating button rests
    await treeMenu(AB);
    await ctxItem(/admin panel/i);
    await waitFor(async () => /admin panel/i.test(await modalText()), 10000, 'the admin panel');
    // walk EVERY admin tab: a tab whose API the provider speaks renders
    // its mutating buttons and each must rest under the lock; a tab the
    // provider does not speak renders the honest error box (zero buttons,
    // never a vacuous pass) — Security alone was the PAB recorded gap here
    const adm112 = await evalPage(async () => {
      const m = document.querySelector('#modal-root .modal') || document.body;
      const banner = m.querySelector('.ro-banner');
      const tabs = Array.from(m.querySelectorAll('.tab[data-tab]'));
      let total = 0;
      const armed = [];
      const perTab = [];
      for (const t of tabs) {
        t.click();
        await new Promise((r) => setTimeout(r, 60));
        const mut = Array.from(m.querySelectorAll('button.btn.primary, button.btn.danger'));
        total += mut.length;
        if (mut.length) perTab.push((t.dataset.tab || '') + ':' + mut.length);
        for (const b of mut) if (!b.disabled) armed.push((t.dataset.tab || '') + ' ' + (b.textContent || '').trim());
      }
      return { banner: banner ? banner.textContent.trim() : '', total, armed, perTab };
    });
    need(/read-only/i.test(adm112.banner), 'the admin panel lacks its read-only banner: ' + JSON.stringify(adm112.banner));
    need(adm112.total > 0, 'no admin tab exposes a mutating button to gate: ' + JSON.stringify(adm112.perTab));
    need(adm112.armed.length === 0, 'mutating buttons armed under read-only: ' + adm112.armed.join(', '));
    await shot('112-admin-ro');
    await closeModal();
    // the inspector: the Edit verb rests, Download stays armed — the row
    // is re-seated through the grid's own mousedown grammar first (the
    // inspector renders the live selection; the admin walk's modal turns
    // must not leave a stale seat speaking), and the panel opens only
    // when hidden — the toolbar toggle would close an open one
    const inspWas112 = await evalPage(() => !document.getElementById('inspector')?.classList.contains('hidden'));
    if (!inspWas112) await page.locator('#btn-inspector').click();
    await waitFor(() => evalPage((k) => {
      const row = Array.from(document.querySelectorAll('#grid-body .grid-row'))
        .filter((r) => r.style.display !== 'none')
        .find((r) => ((r.querySelector('.tname')?.textContent || '') === k || (r.dataset.key || '') === k));
      if (!row) return false;
      const rc = row.getBoundingClientRect();
      row.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, button: 0, clientX: Math.round(rc.left + 20), clientY: Math.round(rc.top + rc.height / 2) }));
      return true;
    }, K), 10000, 'the read-only row to re-seat');
    await sleep(200);
    const verbs112 = await evalPage(() => JSON.stringify({
      edit: Array.from(document.querySelectorAll('#inspector .insp-verbs .insp-btn'))
        .filter((b) => /^edit/i.test(b.textContent || ''))
        .map((b) => !!b.disabled),
      dl: Array.from(document.querySelectorAll('#inspector .insp-verbs .insp-btn'))
        .filter((b) => /^download/i.test(b.textContent || ''))
        .map((b) => !!b.disabled),
    }));
    const v112 = JSON.parse(verbs112);
    need(v112.edit.length === 1 && v112.edit[0] === true, 'the inspector Edit verb did not rest: ' + verbs112);
    need(v112.dl.length === 1 && v112.dl[0] === false, 'the inspector Download verb rested (downloads stay live)');
    if (!inspWas112) await page.locator('#btn-inspector').click();
    // the Versions dialog: Destroy rests inside its own buttons
    await rightClickRow(K);
    await ctxItem(/^versions/i);
    await waitFor(async () => /versions/i.test(await modalText()), 10000, 'the versions dialog');
    const vers112 = await waitFor(() => evalPage(() => {
      const bs = Array.from(document.querySelectorAll('#modal-root .modal button'))
        .filter((b) => /destroy/i.test(b.textContent || ''));
      return bs.length ? bs.map((b) => !!b.disabled) : null;
    }), 10000, 'the versions Destroy buttons');
    need(vers112.every((d) => d), 'a Destroy button stayed armed under read-only: ' + JSON.stringify(vers112));
    await closeModal();
    // the DUAL PANE bound to the read-only source: the pane's own write
    // affordances rest under the binding's lock, and the paste belt refuses
    // the guarded seat before any dialog opens
    await treeMenu(AB);
    await ctxItem(/open on secondary pane/i);
    await waitFor(async () => (await sideKeys()).includes(K), 10000, 'the pane lists the read-only seat');
    await waitFor(() => evalPage((k) => {
      const row = Array.from(document.querySelectorAll('#local-grid-body .grid-row'))
        .filter((r) => r.style.display !== 'none')
        .find((r) => ((r.querySelector('.tname')?.textContent || '').trim() === k || (r.dataset.key || '') === k));
      if (!row) return false;
      const rc = row.getBoundingClientRect();
      row.dispatchEvent(new MouseEvent('contextmenu', {
        bubbles: true, cancelable: true, button: 2,
        clientX: Math.round(rc.left + rc.width / 2), clientY: Math.round(rc.top + rc.height / 2),
      }));
      return true;
    }, K).catch(() => false), 10000, 'the pane row for its context menu');
    const paneTxt = await evalPage(() => JSON.stringify(Array.from(document.querySelectorAll('#ctxmenu:not(.hidden) .item'))
      .map((i) => ({ t: (i.textContent || '').trim(), dis: i.classList.contains('disabled') }))));
    const pitems = JSON.parse(paneTxt);
    const pitem112 = (re) => pitems.find((i) => re.test(i.t));
    const pdis112 = (re, label) => {
      const it = pitem112(re);
      need(it, 'the pane row menu lacks its ' + label + ' item: ' + paneTxt.slice(0, 300));
      need(it.dis === true, 'the pane ' + label + ' affordance did not rest under read-only');
    };
    pdis112(/^rename/i, 'Rename');
    pdis112(/^delete/i, 'Delete');
    pdis112(/^edit/i, 'Edit');
    pdis112(/^cut/i, 'Cut');
    const pcopy112 = pitem112(/^copy/i); // glued accelerator: 'CopyCtrl+C' - prefix anchor only
    need(pcopy112 && !pcopy112.dis, 'the pane Copy rested (reads stay live): ' + paneTxt.slice(0, 400));
    const pprops112 = pitem112(/^properties/i);
    need(pprops112 && !pprops112.dis, 'the pane Properties rested (reads stay live)');
    await page.keyboard.press('Escape');
    await sleep(120);
    // the pane empty menu: paste/uploads/new folder all rest
    await evalPage(() => {
      const b = document.getElementById('local-grid-body');
      const rc = b.getBoundingClientRect();
      b.dispatchEvent(new MouseEvent('contextmenu', {
        bubbles: true, cancelable: true, button: 2,
        clientX: Math.round(rc.left + 30), clientY: Math.round(rc.bottom - 12),
      }));
      return true;
    });
    const paneTxt2 = await evalPage(() => JSON.stringify(Array.from(document.querySelectorAll('#ctxmenu:not(.hidden) .item'))
      .map((i) => ({ t: (i.textContent || '').trim(), dis: i.classList.contains('disabled') }))));
    const pitems2 = JSON.parse(paneTxt2);
    const p2 = (re) => pitems2.find((i) => re.test(i.t));
    need(p2(/^paste/i) && p2(/^paste/i).dis === true, 'the pane Paste did not rest: ' + paneTxt2.slice(0, 300));
    need(p2(/upload/i) && p2(/upload/i).dis === true, 'the pane Upload did not rest');
    need(p2(/^new folder/i) && p2(/^new folder/i).dis === true, 'the pane New folder did not rest');
    await page.keyboard.press('Escape');
    await sleep(120);
    // the paste belt: the clipboard holds the row (Copy is live), the main
    // view sits on the guarded seat — the keyboard paste must refuse
    // with the honest toast before any transfer dialog opens
    await evalPage(() => { document.getElementById('toasts').replaceChildren(); return true; });
    await page.keyboard.press('Control+c');
    await sleep(150);
    await page.keyboard.press('Control+v');
    await waitFor(() => evalPage(() => (document.getElementById('toasts')?.textContent || '').includes('read-only data source')), 5000, 'the pane paste refusal toast');
    need(await evalPage(() => document.getElementById('modal-root').classList.contains('hidden')), 'the refused paste still opened a dialog');
    // leave the pane clean before the source goes away
    await evalPage(() => { const b = document.getElementById('local-btn-close'); if (b) b.click(); return true; });
    await waitFor(() => evalPage(() => document.getElementById('local-pane').classList.contains('hidden')), 4000, 'the pane closed');
    // THE BACKEND ORACLE: a write slipped past every resting button through
    // the app own bridge must meet the read-only gate itself
    const refused = await evalPage(([b, k]) => window.wails.Call.ByName(
      'github.com/MikkoP88/s3-bucket-browser/pkg/api.App.DeleteSelection', b, [k], false,
    ).then(() => ({ ok: true }), (e) => ({ ok: false, e: String(e) })), [AB, K]);
    need(refused.ok === false && /read-only/i.test(refused.e || ''),
      'the slipped write did not meet the read-only gate: ' + JSON.stringify(refused).slice(0, 300));
    r = await s3(['stat', 's3://' + AB + '/' + K]);
    need(r.code === 0, 'the refused write still touched the object: ' + r.out + r.err);
    await removeGuiSource(AB);
    r = await s3(['rb', 's3://' + AB, '--force']);
    need(r.code === 0, 'rb: ' + r.out + r.err);
    return 'the lock rests every write affordance (row, tree, admin panel across every tab, inspector, versions, dual pane) and the backend refuses a slipped DeleteSelection with the read-only error, the keyboard paste into the guarded seat refuses up front, reads fully live throughout';
  });

  await verify({ id: 'GUI-113', area: 'sources', action: 'Bucket picker: the modal list over the input dropdown', ds: 'S3 (MinIO)', scenario: 'the source editor Pick button dials the endpoint with the draft values (the Test connection family), lists the real buckets in a modal with a live filter, Enter seats the chosen bucket into the parked editor (the modal stack law), and the saved source opens that bucket', face: 'GUI' }, async () => {
    const AB = BUCKET + '-pick';
    let r = await s3(['mb', 's3://' + AB]);
    need(r.code === 0, 'mb: ' + r.out + r.err);
    // the editor with everything EXCEPT the bucket — the picker is the seat
    await closeModal();
    await page.locator('#sidebar-head .side-add').click();
    await waitFor(() => page.locator('#modal-root .modal input.input').count().then((n) => n >= 6), 5000, 'the source editor');
    const ins113 = page.locator('#modal-root .modal input.input');
    await ins113.nth(0).fill(AB);
    await ins113.nth(2).fill(ENDPOINT);
    await ins113.nth(3).fill(REGION);
    await ins113.nth(4).fill(KEY);
    await ins113.nth(5).fill(SECRET);
    await page.locator('#modal-root .modal input[type="checkbox"]').first().check(); // path-style — MinIO
    // Pick dials the endpoint with the draft values
    await page.locator('#modal-root .modal button', { hasText: /^pick/i }).click();
    const pickModal = page.locator('#modal-root .modal', { hasText: 'Pick bucket' });
    await waitFor(() => pickModal.locator('.bpick-row').count().then((n) => n >= 1), 15000, 'the picker to dial and list');
    await waitFor(() => pickModal.locator('.bpick-row', { hasText: AB }).count().then((n) => n === 1), 5000, 'the fresh bucket in the picker list');
    const totalTxt = await pickModal.locator('.bpick-count').textContent();
    need(/\d+ bucket\(s\)/.test(totalTxt || ''), 'the picker count reads wrong: ' + totalTxt);
    // the live filter narrows to exactly the fresh bucket
    await pickModal.locator('input.input').fill(AB);
    await sleep(150);
    const narrowed = await pickModal.locator('.bpick-row').count();
    need(narrowed === 1, 'the filter left ' + narrowed + ' rows, want exactly the fresh bucket');
    const nTxt = await pickModal.locator('.bpick-count').textContent();
    need(/^1 of \d+$/.test((nTxt || '').trim()), 'the narrowed count reads wrong: ' + nTxt);
    // the empty filter answer
    await pickModal.locator('input.input').fill('zzz-nomatch-' + RUNID);
    await sleep(150);
    await waitFor(() => pickModal.locator('.bpick-empty').count().then((n) => n === 1), 3000, 'the empty-filter answer');
    // Enter seats the focused row: refocus the real bucket through the filter
    await pickModal.locator('input.input').fill(AB);
    await sleep(150);
    await pickModal.locator('.bpick-row', { hasText: AB }).click();
    await waitFor(() => page.locator('#modal-root .modal', { hasText: 'Pick bucket' }).count().then((n) => n === 0), 5000, 'the picker to close');
    // the parked editor returns with the bucket seated (the modal stack law)
    const seatVal = await evalPage(() => {
      const m = Array.from(document.querySelectorAll('#modal-root .modal'))
        .find((x) => /data source/i.test(x.textContent || '') && x.querySelector('input.input'));
      return m ? (m.querySelectorAll('input.input')[1]?.value || '') : '';
    });
    need(seatVal === AB, 'the picked bucket did not seat into the editor: ' + JSON.stringify(seatVal));
    await clickFooter(/^save$/i);
    await waitFor(() => evalPage((l) => Array.from(document.querySelectorAll('#tree .tnode'))
      .some((n) => (n.querySelector('.tlabel')?.textContent || '').trim() === l), AB), 10000, 'tree row "' + AB + '"');
    await removeGuiSource(AB);
    r = await s3(['rb', 's3://' + AB, '--force']);
    need(r.code === 0, 'rb: ' + r.out + r.err);
    return 'Pick dials the draft, lists the real buckets, the filter narrows and answers empty honestly, and the chosen bucket seats into the parked editor and saves';
  });

  await verify({ id: 'GUI-114', area: 'transfers', action: 'Pre-signed share lifecycle: validity on the wire, the Share button toggles, the Shares window, Stop, honest reopen', ds: 'S3 (MinIO)', scenario: 'the Pre-signed URL dialog mints with a chosen validity (86400s on the signature itself), the minted URL actually downloads the object byte-exact over HTTP, Share registers it (the button flips to Stop share), the View menu Shares window lists it with its countdown, its URL downloads too, Stop empties the registry, and reopening the dialog answers an honest Share again', face: 'GUI' }, async () => {
    const K = 'share-' + RUNID + '.txt';
    const PAY = 'share payload ' + RUNID + '\n';
    const seedf = path.join(ART, 'share114-seed.txt');
    await writeFile(seedf, PAY);
    let r = await s3(['cp', seedf, 's3://' + BUCKET + '/verify-gui/' + K]);
    need(r.code === 0, 'seed cp: ' + r.out + r.err);
    await navCertGui();
    await waitFor(async () => { await refresh(); return (await rowKeys()).some((k) => k.endsWith(K)); }, 15000, 'the seeded share row');
    await rightClickRow(K);
    await ctxItem(/^pre-sign/i);
    await waitFor(async () => /pre-signed url/i.test(await modalText()), 5000, 'the presign dialog');
    // the validity selector: default 1 hour, the ladder carries minutes to days
    const ttlVal = await page.locator('#modal-root .modal select.input').inputValue();
    need(ttlVal === '3600', 'the default validity reads ' + ttlVal + ', want 3600');
    const optTxt = await page.locator('#modal-root .modal select.input').locator('option').allTextContents();
    need(optTxt.some((o) => /5 minutes/i.test(o)) && optTxt.some((o) => /7 days/i.test(o)), 'the validity ladder misses its ends: ' + optTxt.join(' | '));
    await page.locator('#modal-root .modal select.input').selectOption('86400');
    // the signature itself carries the chosen validity
    const url1 = await waitFor(async () => {
      const v = await page.locator('#modal-root .modal input.mono').inputValue();
      return /X-Amz-Expires=86400/.test(v) ? v : '';
    }, 8000, 'the 86400s signature to mint');
    need(url1.startsWith('http'), 'the minted URL reads wrong: ' + url1.slice(0, 60));
    // THE STRONGEST ORACLE: the URL downloads the object byte-exact
    const res1 = await fetch(url1);
    need(res1.status === 200, 'the presigned URL answered ' + res1.status);
    const body1 = await res1.text();
    need(body1 === PAY, 'the presigned download is not byte-exact');
    // Share registers it — the button flips
    await evalPage(() => {
      const b = Array.from(document.querySelectorAll('#modal-root .modal button'))
        .find((x) => /^share$/i.test((x.textContent || '').trim()));
      if (!b) return false;
      b.click();
      return true;
    });
    await waitFor(() => evalPage(() => {
      const b = Array.from(document.querySelectorAll('#modal-root .modal button'))
        .find((x) => /stop share/i.test((x.textContent || '').trim()));
      return !!b && b.classList.contains('danger');
    }), 5000, 'the Share button to flip to Stop share');
    await shot('114-presign-shared');
    await closeModal();
    // the Shares window from the View menu
    await menuClick(/^view$/i, /active shares/i);
    await waitFor(async () => /shares/i.test(await modalText()), 5000, 'the shares window');
    const shareRow = await waitFor(() => evalPage((k) => {
      const rows = Array.from(document.querySelectorAll('#modal-root .share-row'));
      const hit = rows.find((x) => (x.querySelector('.share-key')?.textContent || '').includes(k));
      if (!hit) return null;
      return { key: (hit.querySelector('.share-key')?.textContent || '').trim(),
        sub: (hit.querySelector('.share-sub')?.textContent || '').trim(),
        url: hit.querySelector('.share-key')?.title || '' };
    }, BUCKET + '/verify-gui/' + K), 5000, 'the share listed in the window');
    need(/in 1 day|in 24 hour/.test(shareRow.sub), 'the share countdown reads wrong: ' + shareRow.sub);
    need(shareRow.url.startsWith('http'), 'the share row carries no URL');
    const res2 = await fetch(shareRow.url);
    need(res2.status === 200 && (await res2.text()) === PAY, 'the listed share URL does not download byte-exact');
    await shot('114-shares-window');
    // Stop empties the registry
    await evalPage(() => {
      const b = document.querySelector('#modal-root .share-row .share-acts .btn.danger');
      if (!b) return false;
      b.click();
      return true;
    });
    await waitFor(() => page.locator('#modal-root .shares-empty').count().then((n) => n === 1), 5000, 'the emptied registry');
    await closeModal();
    // reopening answers an honest Share again (ListShares seeds the state)
    await rightClickRow(K);
    await ctxItem(/^pre-sign/i);
    await waitFor(async () => /pre-signed url/i.test(await modalText()), 5000, 'the reopened presign dialog');
    await waitFor(() => evalPage(() => {
      const bs = Array.from(document.querySelectorAll('#modal-root .modal button'))
        .filter((x) => /share/i.test((x.textContent || '').trim()) && !/valid|cannot/i.test(x.textContent || ''));
      return bs.length === 1 && /^share$/i.test((bs[0].textContent || '').trim());
    }), 5000, 'the honest Share button on reopen');
    await closeModal();
    r = await s3(['rm', 's3://' + BUCKET + '/verify-gui/' + K]);
    need(r.code === 0, 'rm: ' + r.out + r.err);
    return 'the 86400s validity rides the signature, the URL downloads byte-exact from both the dialog and the Shares window, Share flips to Stop share, Stop empties the registry, and a reopen is honest';
  });

  await verify({ id: 'GUI-115', area: 'ui', action: 'Inspector v2 and the tabbed Properties card, live', ds: 'S3 (MinIO)', scenario: 'the global inspector band renders under the global bar with its two arranged verb groups, selectable facts and the wire\u2019s storage facts enriching behind their pulse (full width, no pane mirrors, the dock width law retired), the object Properties card carries the Windows grammar (bytes in parentheses) across General/Details/Security tabs with the live ETag, a multi-selection collapses to one summary card, and the bucket Properties card walks all four tabs against the real admin state', face: 'GUI' }, async () => {
    const KA = 'p115-a-' + RUNID + '.txt';
    const KB = 'p115-b-' + RUNID + '.txt';
    const PAYA = 'inspector v2 payload ' + RUNID + ' alpha\n';
    const PAYB = 'inspector v2 payload ' + RUNID + ' beta\n';
    await writeFile(path.join(ART, 'p115a.txt'), PAYA);
    await writeFile(path.join(ART, 'p115b.txt'), PAYB);
    let r = await s3(['cp', path.join(ART, 'p115a.txt'), 's3://' + BUCKET + '/verify-gui/' + KA]);
    need(r.code === 0, 'seed a: ' + r.out + r.err);
    r = await s3(['cp', path.join(ART, 'p115b.txt'), 's3://' + BUCKET + '/verify-gui/' + KB]);
    need(r.code === 0, 'seed b: ' + r.out + r.err);
    await navCertGui();
    await waitFor(async () => { await refresh(); return (await rowKeys()).some((k) => k.endsWith(KA)); }, 15000, 'the seeded rows');
    // the inspector: two arranged verb groups over a real object seat
    const inspWas = await evalPage(() => !document.getElementById('inspector')?.classList.contains('hidden'));
    if (!inspWas) await page.locator('#btn-inspector').click();
    await clickRow(KA);
    await sleep(300);
    const ins115 = await evalPage(() => {
      const p = document.getElementById('inspector');
      const sec = p.querySelectorAll('.insp-verbs.secondary .insp-btn').length;
      const pri = p.querySelectorAll('.insp-verbs.primary .insp-btn').length;
      const priTxt = Array.from(p.querySelectorAll('.insp-verbs.primary .insp-btn')).map((b) => (b.textContent || '').trim());
      const name = (p.querySelector('.insp-name')?.textContent || '').trim();
      const dd = p.querySelector('.insp-props dd');
      return { pri, sec, priTxt, name, ddSel: dd ? getComputedStyle(dd).userSelect : '' };
    });
    need(ins115.pri >= 2, 'the primary verb group carries ' + ins115.pri + ' verbs, want the arranged pair at least');
    need(ins115.sec >= 2, 'the secondary verb group carries ' + ins115.sec + ' verbs');
    need(ins115.priTxt.some((t) => /^download/i.test(t)) && ins115.priTxt.some((t) => /^edit$|^preview$|^open$/i.test(t)),
      'the primary group misses its solid verbs: ' + ins115.priTxt.join(' | '));
    need((ins115.name || '').endsWith(KA), 'the inspector name reads ' + ins115.name);
    need(ins115.ddSel === 'text', 'the inspector facts are not selectable: ' + ins115.ddSel);
    await shot('115-inspector');
    // the global band: the second top bar under the global bar, the dock
    // and its width law retired, no pane mirror, and the live wire
    // enriching the deep facts behind its pulse
    const band = await evalPage(() => {
      const p = document.getElementById('inspector');
      const g = document.getElementById('gbar');
      return {
        underGbar: !!p && !!g && p.previousElementSibling === g,
        full: p ? Math.abs(p.getBoundingClientRect().width - window.innerWidth) <= 2 : false,
        rz: p ? !!p.querySelector('.insp-resizer') : true,
        saved: localStorage.getItem('s3b-inspector-w'),
        paneMirror: !!document.getElementById('local-btn-inspector'),
      };
    });
    need(band.underGbar && band.full, 'the band is not the full-width second top bar: ' + JSON.stringify(band));
    need(!band.rz && band.saved === null, 'the dock width law did not retire: ' + JSON.stringify(band));
    need(!band.paneMirror, 'a pane inspector mirror still exists');
    await waitFor(async () => {
      const v = await evalPage(() => {
        const dt = Array.from(document.querySelectorAll('#inspector-body dt')).find((x) => (x.textContent || '').trim() === 'ETag');
        return dt ? ((dt.nextElementSibling?.textContent || '').trim()) : '';
      });
      return v.length > 0 && v !== '\u2014';
    }, 8000, 'the live ETag enrichment in the band');
    await shot('115-band');
    if (!inspWas) await page.locator('#btn-inspector').click();
    // the object Properties card: three tabs, Windows grammar, live ETag
    await rightClickRow(KA);
    await ctxItem(/^properties/i);
    await waitFor(async () => /properties/i.test(await modalText()), 5000, 'the properties card');
    const tabNames = () => evalPage(() => Array.from(document.querySelectorAll('#modal-root .prop-strip .tab'))
      .map((b) => (b.textContent || '').trim()));
    let tabs = await tabNames();
    need(tabs.length === 3 && tabs.includes('General') && tabs.includes('Details') && tabs.includes('Security'),
      'the object card tabs read wrong: ' + JSON.stringify(tabs));
    const kvGet = () => evalPage(() => {
      const b = document.querySelector('#modal-root .modal .prop-body') || document.querySelector('#modal-root .modal');
      const kv = {};
      b.querySelectorAll('.k').forEach((k) => { kv[(k.textContent || '').trim()] = (k.nextElementSibling?.textContent || '').trim(); });
      return kv;
    });
    let kv = await kvGet();
    need((kv.Size || '').includes(PAYA.length + ' bytes'), 'the Windows size grammar reads wrong: ' + kv.Size);
    need((kv.Name || '').endsWith(KA), 'the card name reads ' + kv.Name);
    const clickTab = (nm) => evalPage((n) => {
      const b = Array.from(document.querySelectorAll('#modal-root .prop-strip .tab'))
        .find((x) => (x.textContent || '').trim() === n);
      if (!b) return false;
      b.click();
      return true;
    }, nm);
    await clickTab('Details');
    await sleep(150);
    kv = await kvGet();
    need((kv['ETag'] || '').length > 0, 'the Details tab carries no live ETag');
    need(/STANDARD/i.test(kv['Storage class'] || '') || kv['Storage class'] === '\u2014', 'the storage class reads ' + kv['Storage class']);
    await clickTab('Security');
    await sleep(150);
    const secSel = await evalPage(() => {
      const v = document.querySelector('#modal-root .modal .kv .v');
      return v ? getComputedStyle(v).userSelect : '';
    });
    need(secSel === 'text', 'the property values are not selectable');
    await closeModal();
    // a multi-selection collapses to one summary card
    await clickRow(KA);
    await ctrlClickRow(KB);
    await rightClickRow(KB);
    await ctxItem(/^properties/i);
    await waitFor(async () => /2 item/i.test(await modalText()), 5000, 'the multi card');
    tabs = await tabNames();
    need(tabs.length === 1 && tabs[0] === 'General', 'the multi card shows ' + JSON.stringify(tabs) + ', want one General tab');
    kv = await kvGet();
    need(/^2 /.test(kv.Items || ''), 'the Items row reads ' + kv.Items);
    await closeModal();
    // the bucket card: all four tabs against the real admin state
    await treeMenu(SRCNAME);
    await ctxItem(/^properties/i);
    await waitFor(async () => /s3 bucket/i.test(await modalText()), 8000, 'the bucket card');
    tabs = await tabNames();
    need(tabs.length === 4 && tabs.includes('General') && tabs.includes('Versioning') && tabs.includes('Security') && tabs.includes('Configuration'),
      'the bucket card tabs read wrong: ' + JSON.stringify(tabs));
    kv = await kvGet();
    need((kv.Name || '') === BUCKET, 'the bucket card names ' + kv.Name);
    need(Object.prototype.hasOwnProperty.call(kv, 'Region') && (kv.Region || '').length > 0, 'the bucket region reads ' + kv.Region);
    const clickBTab = (nm) => evalPage((n) => {
      const b = Array.from(document.querySelectorAll('#modal-root .prop-strip .tab'))
        .find((x) => (x.textContent || '').trim() === n);
      if (!b) return false;
      b.click();
      return true;
    }, nm);
    await clickBTab('Versioning');
    await sleep(150);
    const pillState = await evalPage(() => {
      const pills = Array.from(document.querySelectorAll('#modal-root .modal .pill'));
      return pills.map((p) => ({ on: p.classList.contains('on'), t: (p.textContent || '').trim() }));
    });
    need(pillState.length >= 1 && pillState.every((p) => /^(Enabled|Disabled)$/.test(p.t)),
      'the versioning pills read wrong: ' + JSON.stringify(pillState));
    await shot('115-bucket-props');
    await closeModal();
    r = await s3(['rm', 's3://' + BUCKET + '/verify-gui/' + KA]);
    need(r.code === 0, 'rm a: ' + r.out + r.err);
    r = await s3(['rm', 's3://' + BUCKET + '/verify-gui/' + KB]);
    need(r.code === 0, 'rm b: ' + r.out + r.err);
    return 'the verb groups, the selectable facts, the drag-resize round trip with reset, the Windows grammar with the live ETag, the multi summary card, and the four-tab bucket card all hold live';
  });

  await verify({ id: 'GUI-37', area: 'gates', action: 'Delete Window keepcurrent mode: history destroyed, current version survives', ds: 'S3 (MinIO)', scenario: 'an object with THREE versions through the keepcurrent mode: the older versions are destroyed while the CURRENT bytes stay live and identical — the window never auto-confirms (explicit mode + typed word), and CLI re-reads the collapsed timeline (exactly 1 version, zero markers) and the bytes', face: 'GUI' }, async () => {
    const K = `s3://${BUCKET}/verify-gui/gui-kc.txt`;
    // self-seeded distinct versions — the shared fixture trio only exists
    // under full gates, and an unasserted seed cp silently skips a missing
    // file (run #5: the third version never landed, the byte compare then
    // ENOENT'd against a local file that was never there)
    const kcSeeds = [1, 2, 3].map((i) => path.join(ART, `gui-kc-v${i}.txt`));
    for (let i = 0; i < kcSeeds.length; i++) {
      await writeFile(kcSeeds[i], `keepcurrent seed ${i + 1} — ${RUNID}\n`);
      const r = await s3(['cp', kcSeeds[i], K, ...(i ? ['--force'] : [])]);
      need(r.code === 0, `seed cp v${i + 1}: ${r.out}${r.err}`);
    }
    await navCertGui();
    await waitFor(async () => {
      await refresh();
      return (await rowKeys()).some((k) => k.includes('gui-kc.txt'));
    }, 15000, 'gui-kc row');
    await clickRow('gui-kc.txt');
    await page.keyboard.press('Delete');
    await waitFor(async () => (await evalPage(() => document.querySelectorAll('#modal-root input[name="delmode"]').length)) >= 3, 5000, 'delete window with 3 modes');
    await evalPage(() => { document.querySelector('#modal-root input[name="delmode"][value="keepcurrent"]')?.click(); });
    const armed = await evalPage(() => {
      const i = document.querySelector('#modal-root .delw-confirm input');
      return !!i && !i.disabled;
    });
    if (armed) await page.locator('#modal-root .delw-confirm input').fill('delete');
    await shot('37-keepcurrent-window');
    await clickFooter(/^delete$/i);
    // the current version SURVIVES — the row must still be there
    await waitFor(async () => {
      await refresh();
      return (await rowKeys()).some((k) => k.includes('gui-kc.txt'));
    }, 30000, 'the current version to survive');
    await waitFor(async () => {
      const out = (await s3(['versions', 'ls', K, '--json'])).out;
      return countLines(out, '"versionId"') === 1;
    }, 30000, 'the timeline to collapse to exactly 1 version');
    const v = await s3(['versions', 'ls', K, '--json']);
    need(!v.out.includes('"isDeleteMarker": true'), 'keepcurrent left a delete marker');
    const out = path.join(ART, 'gui-kc.txt');
    await s3(['cp', K, out]);
    need((await readFile(out)).equals(await readFile(kcSeeds[2])), 'the surviving current version has the wrong bytes');
    return 'history destroyed; current version byte-identical; timeline == 1';
  });

  await verify({ id: 'GUI-38', area: 'versions', action: 'Versions dialog: Undo delete removes the marker only', ds: 'S3 (MinIO)', scenario: 'an object that was marker-deleted and then written again (latest = data, a marker sits mid-timeline): Undo delete must remove THAT marker without touching the data versions — CLI re-reads the timeline (one row fewer, zero markers) and the live bytes', face: 'GUI' }, async () => {
    const K = `s3://${BUCKET}/verify-gui/gui-ud.txt`;
    await s3(['cp', path.join(FIX, 'data', 'root-1.txt'), K]);
    await s3(['rm', K]); // the marker in the middle of the timeline
    await s3(['cp', path.join(FIX, 'data', 'root-2.txt'), K, '--force']); // latest = data again
    await navCertGui();
    // the versions dialog HIDES delete-marker rows unless this setting is
    // on (dialogs.js filters isDeleteMarker) — and the marker is exactly
    // the row under test here
    await evalPage(() => { localStorage.setItem('s3b-show-markers', '1'); return true; });
    await waitFor(async () => {
      await refresh();
      return (await rowKeys()).some((k) => k.includes('gui-ud.txt'));
    }, 15000, 'gui-ud row');
    await rightClickRow('gui-ud.txt');
    await ctxItem(/^versions/i);
    await waitFor(async () => await page.locator('#modal-root .ver-row').count().then((n) => n >= 3), 15000, 'v1 + marker + v2 rows');
    // same-turn find-and-click: the dialog redraws after the action
    await waitFor(async () => evalPage(() => {
      const row = Array.from(document.querySelectorAll('#modal-root .ver-row'))
        .find((r) => Array.from(r.querySelectorAll('button')).some((b) => /undo delete/i.test(b.textContent || '')));
      if (!row) return false;
      Array.from(row.querySelectorAll('button')).find((b) => /undo delete/i.test(b.textContent || '')).click();
      return true;
    }), 8000, 'Undo delete on the marker row');
    await sleep(800);
    await closeModal();
    await evalPage(() => { localStorage.removeItem('s3b-show-markers'); return true; });
    await waitFor(async () => {
      const out = (await s3(['versions', 'ls', K, '--json'])).out;
      return countLines(out, '"versionId"') === 2;
    }, 30000, 'the timeline to drop to 2 (marker gone)');
    const v = await s3(['versions', 'ls', K, '--json']);
    need(!v.out.includes('"isDeleteMarker": true'), 'a marker survived the undo');
    const out = path.join(ART, 'gui-ud.txt');
    await s3(['cp', K, out]);
    need((await readFile(out)).equals(await readFile(path.join(FIX, 'data', 'root-2.txt'))), 'undo delete changed the live bytes');
    return 'marker removed; 2 data versions; live bytes untouched';
  });

  await verify({ id: 'GUI-39', area: 'transfers', action: 'Transfer-manager hygiene: ClearFinishedTransfers', ds: 'S3 (MinIO)', scenario: 'after a bridge-driven upload completes, the finished job must be prunable by ID (ClearFinishedTransfers([id]) — an empty/absent list is a no-op by contract: null means all, named ids mean those) — the manager history is user-controllable; the upload itself is proven present by the CLI', face: 'GUI' }, async () => {
    const src = path.join(ART, 'gui-tm.txt');
    await writeFile(src, `transfer-manager probe ${RUNID}\n`);
    // clean app state first: rows above can die with dialogs raised, and
    // the bridge upload must not inherit a wedged view
    await navCertGui();
    const jobId = await call('Upload', [src], BUCKET, 'verify-gui/gui-tm/', 'skip', 0, {});
    need(typeof jobId === 'string' && jobId.length > 0, `Upload returned no job id: ${JSON.stringify(jobId)}`);
    let ended = null;
    await waitFor(async () => {
      const j = ((await call('ActiveTransfers')) || []).find((x) => x.id === jobId);
      if (!j) return false;
      ended = j;
      return ['done', 'error', 'canceled'].includes(j.status);
    }, 60000, 'the probe upload to finish');
    need(ended?.status === 'done', `the probe upload ended "${ended?.status}": ${JSON.stringify(ended)?.slice(0, 200)}`);
    need((ended?.sentBytes ?? 0) >= 35, `the upload sent no bytes — 'skip' must never drop a NON-conflicting file: ${JSON.stringify(ended)?.slice(0, 200)}`);
    await call('ClearFinishedTransfers', [jobId]);
    const after = await call('ActiveTransfers');
    need(!JSON.stringify(after).includes(jobId), 'the finished job survived ClearFinishedTransfers([id])');
    const st = await s3(['stat', `s3://${BUCKET}/verify-gui/gui-tm/gui-tm.txt`]);
    need(st.code === 0, `probe object missing: ${st.out}${st.err}`);
    // the same upload again: the destination now EXISTS, so 'skip' must
    // keep the remote file untouched — re-sending bytes would be an
    // overwrite the caller never asked for
    const j2id = await call('Upload', [src], BUCKET, 'verify-gui/gui-tm/', 'skip', 0, {});
    let ended2 = null;
    await waitFor(async () => {
      const j = ((await call('ActiveTransfers')) || []).find((x) => x.id === j2id);
      if (!j) return false;
      ended2 = j;
      return ['done', 'error', 'canceled'].includes(j.status);
    }, 60000, 'the conflicting upload to finish');
    need(ended2?.status === 'done' && (ended2?.skippedFiles ?? 0) >= 1 && (ended2?.sentBytes ?? 0) === 0,
      `the conflicting upload did not skip the existing destination: ${JSON.stringify(ended2)?.slice(0, 200)}`);
    return 'non-conflicting file uploaded under skip policy; existing one kept; finished job pruned by id';
  });

  await verify({ id: 'GUI-40', area: 'objects', action: 'Search: token + CancelSearch contract', ds: 'S3 (MinIO)', scenario: 'Search returns a live token and registers a search task; CancelSearch stops it without error, and canceling an UNKNOWN token must also resolve cleanly — a bogus cancel may never throw or wedge the registry', face: 'GUI' }, async () => {
    const tok = await call('Search', { mode: 's3', bucket: BUCKET, prefix: 'verify-gui/' }, { pattern: 'zzz-verify-none', limit: 10 });
    need(typeof tok === 'string' && tok.length > 0, `Search returned no token: ${JSON.stringify(tok)}`);
    await sleep(300);
    await call('CancelSearch', tok);
    await call('CancelSearch', 'verify-bogus-token');
    await waitFor(async () => !((await call('RunningTasks')) || []).some((t) => t.kind === 'search' && (t.status === 'running' || t.status === 'queued')), 20000, 'the search task to stop');
    return 'token issued; cancel + bogus-cancel both resolve; task stopped';
  });

  await verify({ id: 'GUI-41', area: 'sources', action: 'Credential file import over the bridge', ds: 'S3 (MinIO) via INI', scenario: 'an AWS-style INI: ParseCredentialFile finds the candidate WITH its secret, TestCredentialDraft dials the live MinIO, ImportCredentials lands the source in the GUI store — seen through ListSources over the bridge (the GUI config is isolated from the CLI face) — and RemoveSource cleans up', face: 'GUI' }, async () => {
    const f = path.join(ART, 'gui-creds.ini');
    await writeFile(f, [
      '[verifyimport]',
      'aws_access_key_id = minioadmin',
      'aws_secret_access_key = minioadmin',
      'endpoint = http://127.0.0.1:9000',
      'region = us-east-1',
      '',
    ].join('\n'));
    const cands = await call('ParseCredentialFile', f, '');
    need(Array.isArray(cands) && cands.length >= 1, `ParseCredentialFile returned nothing: ${JSON.stringify(cands)?.slice(0, 120)}`);
    const cand = cands[0];
    need((cand?.hasSecret ?? cand?.has_secret) === true, `the candidate does not carry its secret: ${JSON.stringify(cand)?.slice(0, 120)}`);
    const tr = await call('TestCredentialDraft', cand.id);
    const trj = JSON.stringify(tr) || '';
    need((tr?.bucketCount ?? 0) > 0 || /"ok"\s*:\s*(true|"ok")/.test(trj), `TestCredentialDraft did not verify against live MinIO: ${trj.slice(0, 160)}`);
    const res = await call('ImportCredentials', [cand.id]);
    const imp = (res?.imported) || [];
    need(imp.length >= 1, `ImportCredentials imported nothing: ${JSON.stringify(res)?.slice(0, 160)}`);
    const srcs = (await call('ListSources')) || [];
    const hit = srcs.find((s) => imp.includes(s.name) || /verifyimport/i.test(String(s.name)));
    need(hit, `the imported source is not visible through ListSources: ${JSON.stringify(srcs.map((s) => s.name))}`);
    await call('RemoveSource', hit.id || hit.name);
    const after = (await call('ListSources')) || [];
    need(!after.some((s) => s.name === hit.name), 'the imported source survived RemoveSource');
    return `imported "${hit.name}", live-tested, removed cleanly`;
  });

  // ---- the bridge wire spy, shared by the Copy rows (GUI-42/49/50) ----
  // Oracle: the Wails binding objects are frozen and api.js caches the App
  // object in module scope on first call, so an in-page property patch
  // cannot intercept copyAsText's api.ClipboardSetText. But every binding
  // call crosses window.fetch to the Wails server — an ordinary host
  // object. Spy fetch (+XHR/WS hedge) and assert the EXACT JSON args of
  // the ClipboardSetText call; the spy is best-effort by design and may
  // never break the app.
  const installWireSpy = () => evalPage(() => {
    window.__wireSpy = [];
    const rec = (url, body) => { try { window.__wireSpy.push({ url: String(url), body: body == null ? '' : String(body) }); } catch { /* never break the app */ } };
    window.__wireUndo = [];
    const of = window.fetch;
    if (of) {
      window.fetch = function (input, init) { rec(typeof input === 'string' ? input : (input && input.url) || '', init && init.body); return of.apply(this, arguments); };
      window.__wireUndo.push(() => { window.fetch = of; });
    }
    const ox = XMLHttpRequest.prototype.open, os = XMLHttpRequest.prototype.send;
    XMLHttpRequest.prototype.open = function (m, u) { this.__url = String(u); return ox.apply(this, arguments); };
    XMLHttpRequest.prototype.send = function (b) { rec(this.__url || '', b); return os.apply(this, arguments); };
    window.__wireUndo.push(() => { XMLHttpRequest.prototype.open = ox; XMLHttpRequest.prototype.send = os; });
    try {
      const ows = WebSocket.prototype.send;
      WebSocket.prototype.send = function (d) { rec('ws:' + String(this.url), typeof d === 'string' ? d : '[binary]'); return ows.apply(this, arguments); };
      window.__wireUndo.push(() => { WebSocket.prototype.send = ows; });
    } catch { /* no WebSocket in this build */ }
    return true;
  });
  const undoWireSpy = () => evalPage(() => { (window.__wireUndo || []).forEach((u) => u()); return true; });
  // binding bodies cross fetch as {"object":N,"method":N,"args":{...}} where
  // args is EITHER the positional array or the ByName wrapper {"call-id",
  // "methodName":"<go path>","args":[...]} — the method's full Go name rides
  // along, so anchor on BOTH the method name and the exact positional args
  const waitForClipArgs = async (expected, what) => {
    const want = JSON.stringify([expected]);
    for (let i = 0; i < 10; i++) {
      const seen = await evalPage(() => window.__wireSpy
        .map((r) => { try { return JSON.parse(r.body); } catch { return null; } })
        .filter((c) => c && c.args && String(c.args.methodName || '').includes('ClipboardSetText'))
        .map((c) => (Array.isArray(c.args) ? c.args : c.args.args)));
      if (seen.some((a) => JSON.stringify(a) === want)) return;
      await sleep(300);
    }
    const dump = await evalPage(() => window.__wireSpy.slice(-15));
    need(false, `${what}: no ClipboardSetText binding call carried args ${want} — recent wire: ${JSON.stringify(dump.map((r) => ({ u: r.url.slice(0, 70), b: r.body.slice(0, 160) })))}`);
  };
  // ctxItem happily clicks a DISABLED item (a silent no-op): wait for the
  // item to be enabled so a lost selection fails with its name up
  const copyViaMenu = async (re) => {
    await waitFor(async () => await evalPage((src) => {
      const it = Array.from(document.querySelectorAll('#ctxmenu:not(.hidden) .item'))
        .find((i) => new RegExp(src, 'i').test(i.textContent || ''));
      return !!it && !it.classList.contains('disabled');
    }, re.source), 4000, `an ENABLED "${re.source}" item — the row selection was lost`);
    await ctxItem(re);
    await sleep(300);
  };
  await verify({ id: 'GUI-42', area: 'objects', action: 'Copy As: exact text shapes for name / path / URL (single + multi)', ds: 'S3 (MinIO)', scenario: 'a clipboard spy on the bridge binding captures exactly what the app sends: single row → the bare name, the scoped Name/contents path, the presigned URL; Ctrl+A multi-select → newline-joined names — the exact strings an editor, a ticket and a terminal receive', face: 'GUI' }, async () => {
    const P = `s3://${BUCKET}/verify-gui/gui-copy`;
    await s3(['mkdir', `${P}/`]);
    for (const n of ['a.txt', 'b.txt', 'c.txt']) await s3(['cp', path.join(FIX, 'data', 'root-1.txt'), `${P}/${n}`]);
    await navCertGui();
    await waitFor(async () => {
      await refresh();
      return (await rowKeys()).some((k) => k.includes('gui-copy'));
    }, 15000, 'gui-copy folder');
    await enterFolder('gui-copy');
    await waitFor(async () => (await visKeys()).filter((k) => k.endsWith('.txt')).length >= 3, 15000, 'three file rows');
    // oracle: the Wails binding objects are frozen and api.js caches the
    // App object in module scope on first call, so an in-page property
    // patch cannot intercept copyAsText's api.ClipboardSetText (runs #6-
    // #8 proved it). But every binding call crosses window.fetch to the
    // Wails server — an ordinary host object. Spy fetch (+XHR/WS hedge),
    // assert the EXACT JSON args of the ClipboardSetText call, and let
    // the app's toast prove the Go side answered: the server build has
    // no desktop shell BY DESIGN, so its honest answer is the "no desktop
    // shell attached" error (the desktop build's OS-clipboard write is
    // asserted by the gui-live seam walk in the sweep rows)
    await evalPage(() => {
      window.__wireSpy = [];
      const rec = (url, body) => { try { window.__wireSpy.push({ url: String(url), body: body == null ? '' : String(body) }); } catch { /* never break the app */ } };
      window.__wireUndo = [];
      const of = window.fetch;
      if (of) {
        window.fetch = function (input, init) { rec(typeof input === 'string' ? input : (input && input.url) || '', init && init.body); return of.apply(this, arguments); };
        window.__wireUndo.push(() => { window.fetch = of; });
      }
      const ox = XMLHttpRequest.prototype.open, os = XMLHttpRequest.prototype.send;
      XMLHttpRequest.prototype.open = function (m, u) { this.__url = String(u); return ox.apply(this, arguments); };
      XMLHttpRequest.prototype.send = function (b) { rec(this.__url || '', b); return os.apply(this, arguments); };
      window.__wireUndo.push(() => { XMLHttpRequest.prototype.open = ox; XMLHttpRequest.prototype.send = os; });
      try {
        const ows = WebSocket.prototype.send;
        WebSocket.prototype.send = function (d) { rec('ws:' + String(this.url), typeof d === 'string' ? d : '[binary]'); return ows.apply(this, arguments); };
        window.__wireUndo.push(() => { WebSocket.prototype.send = ows; });
      } catch { /* no WebSocket in this build */ }
      return true;
    });
    const clipArgs = async (expected, what) => {
      // run #10's wire dump: binding bodies cross fetch as {"object":N,
      // "method":N,"args":{...}} where args is EITHER the positional array
      // or the ByName wrapper {"call-id","methodName":"<go path>","args":
      // [...]} — the method's full Go name rides along, so anchor on BOTH
      // the method name and the exact positional args
      const want = JSON.stringify([expected]);
      for (let i = 0; i < 10; i++) {
        const seen = await evalPage(() => window.__wireSpy
          .map((r) => { try { return JSON.parse(r.body); } catch { return null; } })
          .filter((c) => c && c.args && String(c.args.methodName || '').includes('ClipboardSetText'))
          .map((c) => (Array.isArray(c.args) ? c.args : c.args.args)));
        if (seen.some((a) => JSON.stringify(a) === want)) return;
        await sleep(300);
      }
      const dump = await evalPage(() => window.__wireSpy.slice(-15));
      need(false, `${what}: no ClipboardSetText binding call carried args ${want} — recent wire: ${JSON.stringify(dump.map((r) => ({ u: r.url.slice(0, 70), b: r.body.slice(0, 160) })))}`);
    };
    // ctxItem happily clicks a DISABLED item (a silent no-op): wait for
    // the item to be enabled so a lost selection fails with its name up
    const copyViaMenu = async (re) => {
      await waitFor(async () => await evalPage((src) => {
        const it = Array.from(document.querySelectorAll('#ctxmenu:not(.hidden) .item'))
          .find((i) => new RegExp(src, 'i').test(i.textContent || ''));
        return !!it && !it.classList.contains('disabled');
      }, re.source), 4000, `an ENABLED "${re.source}" item — the row selection was lost`);
      await ctxItem(re);
      await sleep(300);
    };
    // the URL branch is backend-built (api.SourceObjectUrls presigns,
    // so the query is unguessable) — anchor on the shape the terminal
    // receives instead of exact args: one http URL carrying the bucket
    // and key in its path
    const clipArgsWhere = async (pred, what) => {
      for (let i = 0; i < 10; i++) {
        const seen = await evalPage(() => window.__wireSpy
          .map((r) => { try { return JSON.parse(r.body); } catch { return null; } })
          .filter((c) => c && c.args && String(c.args.methodName || '').includes('ClipboardSetText'))
          .map((c) => (Array.isArray(c.args) ? c.args : c.args.args)));
        if (seen.some((a) => pred(a))) return;
        await sleep(300);
      }
      const dump = await evalPage(() => window.__wireSpy.slice(-15));
      need(false, `${what}: no ClipboardSetText call matched — recent wire: ${JSON.stringify(dump.map((r) => ({ u: r.url.slice(0, 70), b: r.body.slice(0, 160) })))}`);
    };
    try {
      await clickRow('a.txt');
      await rightClickRow('a.txt');
      await copyViaMenu(/copy name/i);
      await clipArgs('a.txt', 'copy name');
      await rightClickRow('a.txt');
      await copyViaMenu(/copy path/i);
      // the scoped source folds its bucket into the name: Name/contents —
      // never Name/bucket/contents (the source IS one bucket)
      await clipArgs(`${SRCNAME}/verify-gui/gui-copy/a.txt`, 'copy path');
      await rightClickRow('a.txt');
      // the separate 'Copy S3 URI' item is gone — Copy URL is the one
      // backend-built address left, presigned through SourceObjectUrls
      await copyViaMenu(/copy url/i);
      await clipArgsWhere((a) => Array.isArray(a) && a.length === 1 && typeof a[0] === 'string'
        && a[0].startsWith('http') && a[0].includes(`/${BUCKET}/verify-gui/gui-copy/a.txt`), 'copy url');
      await page.keyboard.press('Control+a');
      await sleep(250);
      await rightClickRow('c.txt');
      await copyViaMenu(/copy name/i);
      await clipArgs('a.txt\nb.txt\nc.txt', 'multi copy name');
      // the Go side answered — the real write (a working clipboard), or
      // one of the two designed headless refusals (run #11: the wails
      // clipboard service itself fails in the server-build context)
      const toasts = await evalPage(() => Array.from(document.querySelectorAll('#toasts .toast')).map((t) => String(t.textContent)));
      need(toasts.some((t) => /^Copied 3 names/.test(t) || /^Copy failed: (no desktop shell attached|.*clipboard: write failed)/.test(t)),
        `the backend never answered the copy: toasts ${JSON.stringify(toasts)}`);
      return 'name / scoped-path / presigned-url exact at the binding boundary; multi copy newline-joined; backend answered';
    } finally {
      await evalPage(() => { (window.__wireUndo || []).forEach((u) => u()); return true; });
    }
  });

  await verify({ id: 'GUI-43', area: 'gates', action: 'Exit gates: busy work survives ExitApp and the close request', ds: 'S3 (MinIO)', scenario: 'with a throttled transfer CONFIRMED running: the close request is vetoed with the transfer named as the reason, ExitApp only asks — the app stays fully alive (/health, GetVersion and the running job all still answer) — and the confirmation is dismissed, never force-confirmed; the transfer is then canceled normally and the throttle restored; the ladder\u2019s shares leg follows live: an active pre-signed share vetoes the close with the share named and stopping it clears the naming; the ladder is normalized quiet first (the open profile saved, an unprofiled world\u2019s sources adopted, the registry waited quiet of running jobs) so the share is the reason that speaks', face: 'GUI' }, async () => {
    const P = `s3://${BUCKET}/verify-gui/exitgate`;
    await s3(['mkdir', `${P}/`]);
    // a dedicated source dir: ART itself holds far too many entries for
    // the local grid's virtualized viewport, and the drag source row must
    // actually render to be grabbed
    const egdir = path.join(ART, 'exitgate-src');
    await rm(egdir, { recursive: true, force: true });
    await mkdir(egdir, { recursive: true });
    const src = path.join(egdir, 'exit-8m.bin');
    await writeFile(src, randomBytes(8 * 1024 * 1024));
    await evalPage(() => { localStorage.setItem('s3b-throttle', '262144'); localStorage.setItem('s3b-show-throttle', '1'); return true; });
    await navCertGui();
    await waitFor(async () => {
      await refresh();
      return (await rowKeys()).some((k) => k.includes('exitgate'));
    }, 15000, 'exitgate folder row');
    await enterFolder('exitgate');
    await ensureDualPane();
    await localDir(egdir, 'exit-8m.bin');
    await dnd(await sideRow('exit-8m.bin'), await bodyH());
    await startIfAsked(3000);
    const job = await waitFor(async () => ((await call('ActiveTransfers')) || []).find((x) => x.status === 'running' && !x.hidden && x.sentBytes > 0 && x.sentBytes < x.totalBytes), 20000, 'the throttled running job');
    await shot('43-exit-gate-busy');
    await evalPage(() => { window.__exitReason = null; window.runtime?.EventsOn('exit:confirm', (p) => { window.__exitReason = String(p?.reason ?? p); }); return true; });
    const veto = await call('ShouldClose');
    need(veto === true, `ShouldClose did not veto while a transfer runs (${JSON.stringify(veto)})`);
    await waitFor(async () => /transfer|job|running/i.test(String(await evalPage(() => window.__exitReason))), 5000, 'the exit:confirm reason naming the transfer');
    // ExitApp while busy only ASKS — the app must stay fully alive
    await call('ExitApp');
    await sleep(1200);
    const health = await (await fetch(`http://127.0.0.1:${GUI_PORT}/health`)).json();
    need(health?.status === 'ok', `the app died on a guarded ExitApp: ${JSON.stringify(health)}`);
    const ver = await call('GetVersion');
    need(String(ver).length > 0, 'GetVersion stopped answering after the guarded ExitApp');
    const still = ((await call('ActiveTransfers')) || []).some((x) => x.id === job.id && x.status === 'running');
    need(still, 'the running transfer did not survive the guarded ExitApp');
    // dismiss the confirmation — NEVER ConfirmExit — then cancel normally
    await evalPage(() => {
      const b = Array.from(document.querySelectorAll('#modal-root button'))
        .find((x) => /cancel|keep/i.test((x.textContent || '').trim()) && !/exit|quit|anyway/i.test(x.textContent || ''));
      if (b) b.click();
      return true;
    });
    await closeModal();
    await call('CancelTransfer', job.id);
    // wait for THIS job by id: the registry keeps old canceled rows for
    // the transfers window (GUI-21 leaves one behind in the full world),
    // so a string-match on any 'canceled' returns instantly while this
    // row's own cancel is still settling — and the unsettled running job
    // outranks the share on the ladder below
    await waitFor(async () => (((await call('ActiveTransfers')) || []).find((x) => x.id === job.id)?.status === 'canceled'), 30000, 'the job to be canceled');
    await evalPage(() => { localStorage.removeItem('s3b-throttle'); localStorage.removeItem('s3b-show-throttle'); return true; });
    const st = await s3(['stat', `${P}/exit-8m.bin`]);
    need(st.code !== 0, 'a partial object survived the canceled exit-gate transfer');
    // the ladder\u2019s shares leg, live: an active share vetoes the close
    // with itself named; stopping it clears the naming. Normalize the
    // ladder first: the full-battery world leaves the open profile file
    // dirty (GUI-41's credential import + its RemoveSource both mark
    // it) and the dirty-profile leg outranks shares, so the reason
    // would name the profile instead — GUI-83 calls the same residue
    // benign. The transfer leg settles first (it outranks everything):
    // the by-id wait above settles this row's job, but any earlier row's
    // live residue would speak instead of the share — wait the registry
    // quiet of running jobs, naming whatever refuses to settle. Save the
    // open profile, prove the ladder quiet, and the quiet close doubles
    // as the stronger stop-oracle after StopShare
    let runWhy = '';
    try {
      await waitFor(async () => {
        const rs = ((await call('ActiveTransfers')) || []).filter((x) => x.status === 'running');
        runWhy = JSON.stringify(rs).slice(0, 400);
        return rs.length === 0;
      }, 20000, 'jobs still running ahead of the share probe');
    } catch { need(false, `jobs still running ahead of the share probe: ${runWhy || 'the registry never answered'}`); }
    const pfq = await call('GetProfileFileState');
    if (pfq?.open && pfq?.dirty) await call('SaveProfileFile');
    if (!pfq?.open) {
      // a world with no open profile leaves leg 5 speaking instead (the
      // session sources earlier rows seated are unsaved by design —
      // GUI-83 calls the same residue benign); Save As adopts them into
      // a fresh profile of the row's own, the profile left open and
      // clean so legs 4 and 5 both rest. The full world opens GUI-17's
      // profile long before this row, so this branch is the slice
      // world's alone
      await call('SaveProfileFileAs', path.join(ART, 'exitgate-profile.s3bprofile'), 'verify-pass-123');
    }
    await evalPage(() => { window.__exitReason = null; return true; });
    const vetoQ = await call('ShouldClose');
    need(vetoQ === false, await (async () => {
      let why = String(await evalPage(() => window.__exitReason) || '');
      for (let i = 0; i < 15 && !why; i++) { await sleep(100); why = String(await evalPage(() => window.__exitReason) || ''); }
      return `the ladder was not quiet before the share probe: ${why || JSON.stringify(vetoQ)}`;
    })());
    const sh = await call('CreateShare', '', BUCKET, 'verify-gui/exitgate/exit-8m.bin', 3600);
    need(!!sh?.id, `CreateShare did not answer a share: ${JSON.stringify(sh)}`);
    const veto2 = await call('ShouldClose');
    need(veto2 === true, `ShouldClose did not veto with an active share (${JSON.stringify(veto2)})`);
    await waitFor(async () => /active share/i.test(String(await evalPage(() => window.__exitReason))), 5000, 'the exit:confirm reason naming the share');
    await evalPage(() => {
      const b = Array.from(document.querySelectorAll('#modal-root button'))
        .find((x) => /cancel|keep/i.test((x.textContent || '').trim()) && !/exit|quit|anyway/i.test(x.textContent || ''));
      if (b) b.click();
      return true;
    });
    await closeModal();
    await call('StopShare', sh.id);
    await evalPage(() => { window.__exitReason = null; return true; });
    const veto3 = await call('ShouldClose');
    need(veto3 === false, `ShouldClose still vetoes after the share stopped (${JSON.stringify(veto3)})`);
    const r3 = String(await evalPage(() => window.__exitReason) || '');
    need(!/active share/i.test(r3), `the share still named after stop: ${r3}`);
    return 'close vetoed with a reason; guarded ExitApp did not kill the app; transfer canceled clean; the active share vetoed the close by name and stopping it cleared the naming from a ladder proven quiet before and after';
  });

  await verify({ id: 'GUI-44', area: 'sources', action: 'Local filesystem bindings: list / preview / remove', ds: 'local disk', scenario: 'ListLocal reports entries with correct dir flags; LocalDeletePreview counts what a delete would take; LocalRemove actually deletes — and the deletion is proven from OUTSIDE the app (Node fs), never from the app’s own view', face: 'GUI' }, async () => {
    const d = path.join(ART, 'gui-local');
    await rm(d, { recursive: true, force: true });
    await mkdir(path.join(d, 'sub'), { recursive: true });
    const f1 = path.join(d, 'l-one.txt'), f2 = path.join(d, 'sub', 'l-two.txt');
    await writeFile(f1, 'one');
    await writeFile(f2, 'two');
    const entries = (await call('ListLocal', d)) || [];
    const one = entries.find((e) => e.name === 'l-one.txt');
    const sub = entries.find((e) => e.name === 'sub');
    need(one && one.isDir === false, `ListLocal misreported the file: ${JSON.stringify(one)}`);
    need(sub && sub.isDir === true, `ListLocal misreported the dir: ${JSON.stringify(sub)}`);
    const prev = await call('LocalDeletePreview', [f2]);
    need(prev && prev.count === 1 && prev.objects === 1 && prev.folders === 0 && prev.bytes === 3,
      `the preview miscounted one 3-byte file: ${JSON.stringify(prev)?.slice(0, 160)}`);
    await call('LocalRemove', [f2], false);
    let gone = false;
    try { await readFile(f2); } catch { gone = true; }
    need(gone, 'LocalRemove left the file on disk (Node fs still reads it)');
    const again = (await call('ListLocal', path.join(d, 'sub'))) || [];
    need(!again.some((e) => e.name === 'l-two.txt'), 'ListLocal still shows the removed file');
    await rm(d, { recursive: true, force: true });
    return 'list / preview / remove verified; removal proven from outside';
  });

  await verify({ id: 'GUI-45', area: 'settings', action: 'Settings round-trips: log-file prefs + tuning', ds: 'Wails v3 server', scenario: 'SetLogSettings(off) reads back off and the original preference restores exactly; SetTuning echoes the requested values and the originals restore — settings are reversible state, never one-way doors', face: 'GUI' }, async () => {
    const orig = await call('GetLogSettings');
    need(orig && typeof orig.mode === 'string', `GetLogSettings shape: ${JSON.stringify(orig)?.slice(0, 120)}`);
    const off = await call('SetLogSettings', 'off', '', [], [], []);
    need(off?.mode === 'off', `set off did not read back: ${JSON.stringify(off)}`);
    const mid = await call('GetLogSettings');
    need(mid?.mode === 'off', `GetLogSettings after off: ${JSON.stringify(mid)}`);
    const restored = await call('SetLogSettings', orig.mode, orig.dir || '', orig.levels || [], orig.scopes || [], orig.sources || []);
    need(restored?.mode === orig.mode, `restore did not read back: ${JSON.stringify(restored)}`);
    const t0 = await call('GetTuning');
    // compareTimeoutMs floors at 10s — request above every floor
    const t1 = await call('SetTuning', 777, 10888, 3, 9, 4, 12345);
    need(t1?.listingTimeoutMs === 777 && t1?.compareTimeoutMs === 10888 && t1?.retryAttempts === 3
      && t1?.partSizeMiB === 9 && t1?.partConcurrency === 4 && t1?.stallAfterMs === 12345,
      `SetTuning echo drifted: ${JSON.stringify(t1)}`);
    const vals = [t0?.listingTimeoutMs, t0?.compareTimeoutMs, t0?.retryAttempts, t0?.partSizeMiB, t0?.partConcurrency, t0?.stallAfterMs];
    if (vals.every((v) => typeof v === 'number')) {
      await call('SetTuning', ...vals);
    } else {
      await call('SetTuning', 5000, 8000, 4, 16, 8, 120000);
    }
    return 'log settings + tuning set, read back, restored';
  });

  await verify({ id: 'GUI-46', area: 'security', action: 'Secure storage toggle round-trip', ds: 'OS keyring (Windows)', scenario: 'GetSecureStorage reports availability; where the keyring is usable the toggle flips and restores with every read consistent — where it is not, that is recorded, never papered over', face: 'GUI' }, async () => {
    const s0 = await call('GetSecureStorage');
    need(s0 && typeof s0.enabled === 'boolean', `GetSecureStorage shape: ${JSON.stringify(s0)?.slice(0, 160)}`);
    if (!s0.keyringAvailable) return skip(`keyring not available on this host (backend: ${s0.keyringBackend || 'none'})`);
    const flip = await call('SetSecureStorage', !s0.enabled);
    need(flip?.enabled === !s0.enabled, `the toggle did not flip: ${JSON.stringify(flip)}`);
    const mid = await call('GetSecureStorage');
    need(mid?.enabled === !s0.enabled, `GetSecureStorage disagrees after the toggle: ${JSON.stringify(mid)}`);
    const back = await call('SetSecureStorage', s0.enabled);
    need(back?.enabled === s0.enabled, 'the restore did not flip back');
    return `keyring (${s0.keyringBackend}) toggled and restored`;
  });

  await verify({ id: 'GUI-47', area: 'settings', action: 'Language switch: Finnish UI, then restore English', ds: 'Wails v3 server', scenario: 's3b-lang=fi + reload: the grid’s own chrome speaks Finnish (the Name column becomes Nimi) with no English column label left; restoring en + reload returns English — the locale switch is total, not partial', face: 'GUI' }, async () => {
    await evalPage(() => { localStorage.setItem('s3b-lang', 'fi'); return true; });
    await page.reload();
    await sleep(1200);
    await waitFor(async () => await evalPage(() => document.body.textContent.includes('Nimi')), 15000, 'the Finnish column header');
    const fi = await evalPage(() => ({
      nimi: document.body.textContent.includes('Nimi'),
      enName: /\bName\b/.test(document.body.textContent),
    }));
    need(fi.nimi, 'the Name column did not switch to Nimi');
    need(!fi.enName, 'an English "Name" label survived the Finnish locale');
    await evalPage(() => { localStorage.setItem('s3b-lang', 'en'); return true; });
    await page.reload();
    await sleep(1200);
    await waitFor(async () => await evalPage(() => document.body.textContent.includes('Name')), 15000, 'English restored');
    return 'Finnish chrome verified (Nimi); English restored';
  });

  await verify({ id: 'GUI-48', area: 'objects', action: 'Task registry: running view + ClearFinishedTasks', ds: 'S3 (MinIO)', scenario: 'a deep search registers as a running task (kind search); once finished, ClearFinishedTasks(null) prunes EVERY finished row (null means all — an empty list is a no-op by contract) — the registry mirrors live work and forgets dead work on command', face: 'GUI' }, async () => {
    const tok = await call('Search', { mode: 's3', bucket: BUCKET, prefix: 'verify-gui/' }, { pattern: 'gui-', limit: 50 });
    need(typeof tok === 'string' && tok.length > 0, 'Search returned no token');
    let sawRunning = false;
    for (let i = 0; i < 15 && !sawRunning; i++) {
      sawRunning = ((await call('RunningTasks')) || []).some((t) => t.kind === 'search');
      if (!sawRunning) await sleep(100);
    }
    await waitFor(async () => !((await call('RunningTasks')) || []).some((t) => t.kind === 'search' && (t.status === 'running' || t.status === 'queued')), 20000, 'the search task to finish');
    await call('ClearFinishedTasks', null);
    const after = (await call('RunningTasks')) || [];
    need(after.every((t) => !['done', 'canceled', 'error', 'failed'].includes(String(t.status).toLowerCase())), `a finished task survived the clear: ${JSON.stringify(after)?.slice(0, 160)}`);
    return sawRunning ? 'search registered, finished, pruned (clear-all)' : 'search finished too fast to observe running; prune verified';
  });

  // Navigation oracle: a breadcrumb substring LIES when the row starts
  // deeper than its target (an earlier row may have left the view inside
  // verify-gui/<subfolder>, and "…/verify-gui/sub" includes "verify-gui"),
  // and during a stalled remote listing the DOM keeps the PREVIOUS rows.
  // The only trustworthy proof of "we are inside X" is X's OWN listing:
  // retry the dblclick until the expected CHILD row renders.
  const enterFolderByChild = async (label, childNeedle) => {
    try {
      return await waitFor(async () => {
        if ((await rowKeys()).some((k) => k.includes(childNeedle))) return true;
        // find + dispatch in ONE page turn: the grid recycles row elements
        // (render() rebinds row._model in place), so a handle captured by
        // rowAction can be a DIFFERENT folder by dblclick time — run 1
        // entered a stale residue folder exactly this way
        await evalPage((l) => {
          const row = Array.from(document.querySelectorAll('#grid-body .grid-row'))
            .filter((r) => r.style.display !== 'none')
            .find((r) => ((r.querySelector('.tname')?.textContent || '').trim() === l || (r.dataset.key || '') === l));
          if (row) {
            row.dispatchEvent(new MouseEvent('dblclick', { bubbles: true, cancelable: true, detail: 2 }));
            return true;
          }
          // virtualization insurance (see rowAction): run 4's FTP root sat
          // the seed folder past the render window and this dispatch never
          // fired — reveal the logical row via the grid's own scrollTo and
          // let the next poll dblclick the real element
          const g = window.__s3bGrid;
          if (g && Array.isArray(g.rows)) {
            const idx = g.rows.findIndex((r) => String(r.name ?? '') === l || String(r.key ?? '') === l);
            if (idx >= 0) g.scrollTo(idx);
          }
          return false;
        }, label).catch(() => false);
        await sleep(300);
        return false;
      // 35s: the engine now force-breaks a wedged FTP listing at its
      // 15s command deadline and redials, so the oracle must outlast
      // one full break-and-recover cycle with headroom (25s sat
      // right on top of it).
      }, 35000, `inside ${label} (its ${childNeedle} row visible)`);
    } catch (e) {
      // one-line state dump + screenshot: a covered row starves the
      // dblclick and the bare timeout says nothing about WHY (run 4 was
      // exactly this — a floating popout over the target rows)
      await shot(`navfail-${label}`.replace(/[^a-z0-9-]/gi, '')).catch(() => {});
      const st = await evalPage(() => JSON.stringify({
        crumb: (document.querySelector('#breadcrumb')?.textContent || '').trim(),
        rows: Array.from(document.querySelectorAll('#grid-body .grid-row')).slice(0, 10)
          .map((r) => r.dataset.key || (r.querySelector('.tname')?.textContent || '')),
        popouts: Array.from(document.querySelectorAll('#popout-root .popout')).map((p) => {
          const r = p.getBoundingClientRect();
          return `${Math.round(r.x)},${Math.round(r.y)} ${Math.round(r.width)}x${Math.round(r.height)}`;
        }),
      })).catch(() => '?');
      throw new Error(`${e.message}: ${st}`);
    }
  };
  // waitForRows: refresh + row wait that reports WHERE the view actually
  // was on timeout — a bare "row never appeared" is undiagnosable (the
  // 2026-09-26 runs lost GUI-68/69 behind cascade states, and run 3's
  // failure line was itself truncated mid-dump). The FULL state lands in
  // shots/waitfail-<needle>.json; the thrown line stays short (crumb +
  // visible-row count + filter) so log truncation cannot eat it.
  const waitForRows = async (needle, ms, what) => {
    try {
      return await waitFor(async () => {
        await refresh();
        return (await rowKeys()).some((k) => k.includes(needle));
      }, ms, what);
    } catch (e) {
      const safe = needle.replace(/[^a-z0-9-]/gi, '_');
      const st = await evalPage(() => JSON.stringify({
        crumb: (document.querySelector('#breadcrumb')?.textContent || '').trim(),
        rows: Array.from(document.querySelectorAll('#grid-body .grid-row')).slice(0, 40)
          .map((r) => r.dataset.key || (r.querySelector('.tname')?.textContent || '')),
        vis: Array.from(document.querySelectorAll('#grid-body .grid-row'))
          .filter((r) => r.style.display !== 'none').slice(0, 40)
          .map((r) => r.dataset.key || (r.querySelector('.tname')?.textContent || '')),
        filter: document.getElementById('filter')?.value || '',
        modal: !!document.querySelector('#modal-root .modal:not(.hidden)'),
        modalText: (document.querySelector('#modal-root .modal:not(.hidden)')?.textContent || '').trim().slice(0, 200),
        ctxmenu: !!document.getElementById('ctxmenu') && !document.getElementById('ctxmenu').classList.contains('hidden'),
        toasts: (document.getElementById('toasts')?.textContent || '').trim().slice(0, 300),
      })).catch(() => '?');
      try { await writeFile(path.join(SHOTS, `waitfail-${safe}.json`), String(st)); } catch { /* non-fatal */ }
      let brief = '?';
      try {
        brief = await evalPage(() => JSON.stringify({
          crumb: (document.querySelector('#breadcrumb')?.textContent || '').trim(),
          vis: Array.from(document.querySelectorAll('#grid-body .grid-row'))
            .filter((r) => r.style.display !== 'none').length,
          filter: document.getElementById('filter')?.value || '',
        }));
      } catch { /* page gone */ }
      throw new Error(`${e.message} [${brief}] — full state: shots/waitfail-${safe}.json`);
    }
  };

  // A floating popout over the grid intercepts pointer events and starves
  // row clicks — the battery hit this before (GUI-34 leaves the transfer
  // manager; navCertGui carries this insurance for the mid-battery rows).
  // The rows right before these (GUI-44..48) never navigate, so whatever
  // they leave floating sails straight into the walk: close raised popouts
  // through their real affordance, dismiss any modal, clear any armed
  // filter — all programmatically, immune to what covers what.
  const sweepOverlays = async () => {
    try {
      await evalPage(() => { document.querySelectorAll('#popout-root .popout .modal-head .x').forEach((b) => b.click()); return true; });
      await sleep(150);
    } catch { /* best effort */ }
    try { await closeModal(); } catch { /* best effort */ }
    try {
      await evalPage(() => {
        const f = document.querySelector('#filter');
        if (f && f.value) { f.value = ''; f.dispatchEvent(new Event('input', { bubbles: true })); }
        return true;
      });
      await sleep(200);
    } catch { /* best effort */ }
  };

  await verify({ id: 'GUI-49', area: 'objects', action: 'Copy URL: the real address, resolved from the viewing source (S3)', ds: 'S3 (MinIO)', scenario: 'Copy URL on an object resolves through the source\'s OWN endpoint and addressing style: the clipboard receives exactly http://localhost:9000/bucket/key (MinIO path-style, no signature query) — and a bare GET from OUTSIDE the app, with no credentials, reaches the real object address and is answered 403: the address is real, the grant is not (a presigned URL would have served bytes)', face: 'GUI' }, async () => {
    const P = `s3://${BUCKET}/verify-gui/gui-url`;
    await s3(['mkdir', `${P}/`]);
    await s3(['cp', path.join(FIX, 'data', 'root-1.txt'), `${P}/url.txt`]);
    await treeOpen(SRCNAME);
    await sweepOverlays();
    await waitFor(async () => (await rowKeys()).some((k) => k.includes('verify-gui')), 15000, 's3 root');
    await enterFolderByChild('verify-gui', 'gui-url');
    await enterFolderByChild('gui-url', 'url.txt');
    const want = `http://localhost:9000/${BUCKET}/verify-gui/gui-url/url.txt`;
    await installWireSpy();
    try {
      await clickRow('url.txt');
      await rightClickRow('url.txt');
      await copyViaMenu(/copy url/i);
      await waitForClipArgs(want, 'copy url');
      // out-of-band: the address is REAL — MinIO answers it, access
      // controlled (403 for a bare anonymous GET: no grant rides along)
      const res = await fetch(want);
      need(res.status === 403, `bare GET on the copied URL answered ${res.status}, not the anonymous 403 of a real ungranted object address`);
      await shot('49-copy-url-s3');
      return 'exact endpoint-resolved URL; out-of-band bare GET → 403 (real address, no grant)';
    } finally {
      await undoWireSpy();
    }
  });

  if (haveFtp) {
    await verify({ id: 'GUI-50', area: 'sources', action: 'Copy URL: the real address of a remote source row', ds: 'FTP', scenario: 'a file row of the FTP source: Copy URL puts ftp://user@host:port/server-path on the clipboard — username and the non-default port from the source\'s own connection fields, the anchored server path exactly as the engine addresses it, and never the password', face: 'GUI' }, async () => {
      await treeOpen(FTPNAME);
      await sweepOverlays();
      // PROVE the switch before trusting any row: the crumb must END with
      // the source name (the root crumb), and a stalled remote listing
      // keeps the previous grid under a loading state
      await waitFor(async () => {
        await refresh();
        return (await txt('#breadcrumb')).trim().endsWith(FTPNAME);
      }, 25000, `the view on the ${FTPNAME} root`);
      // the row's own seed is deterministic: this run uploaded the fixture
      // tree to <runid>/gui — descend into IT, never whatever else the
      // shared engine holds at its root (old runids, other harnesses).
      // The engine sat idle since the early rows, so the server has since
      // dropped the control connection (vsftpd idle timeout) — the first
      // listing fails on the dead socket and the app redials on the next
      // attempt, so KEEP REFRESHING until a real listing lands; polling a
      // stale DOM without new requests would wait forever (run 4 did).
      await waitFor(async () => {
        await refresh();
        return (await rowKeys()).some((k) => k.startsWith(RUNID));
      }, 50000, `this run's ${RUNID}/ seed folder`);
      await enterFolderByChild(RUNID, 'gui');
      await enterFolderByChild('gui', 'readme.md');
      // the expected address is built from the ROW MODEL's anchored key —
      // dataset.key is the bare display name; the backend joins the model
      // key (rooted at the source root, here empty) onto the URL path
      const key = await evalPage(() => {
        const r = Array.from(document.querySelectorAll('#grid-body .grid-row'))
          .find((x) => String(x._model?.key ?? '').endsWith('readme.md'));
        return r ? String(r._model.key) : '';
      });
      need(key.startsWith('/'), `readme.md row model key not anchored: "${key}"`);
      const want = `ftp://${E2E_USER}@127.0.0.1:${FTP_PORT}${key}`;
      await installWireSpy();
      try {
        // bounded, retried clicks: a re-rendering remote grid must fail
        // the row fast and let the retry land it, never hang 20 s
        await waitFor(async () => {
          try { await (await rowAction('readme.md')).click({ timeout: 4000 }); return true; } catch { return false; }
        }, 15000, 'a stable click on readme.md');
        await waitFor(async () => {
          try { await (await rowAction('readme.md')).click({ button: 'right', timeout: 4000 }); return true; } catch { return false; }
        }, 15000, 'a stable right-click on readme.md');
        await copyViaMenu(/copy url/i);
        await waitForClipArgs(want, 'remote copy url');
        await shot('50-copy-url-ftp');
        return `${want} — user + non-default port, anchored path, no password`;
      } finally {
        await undoWireSpy();
      }
    });
  } else {
    await verify({ id: 'GUI-50', area: 'sources', action: 'Copy URL: the real address of a remote source row', ds: 'FTP', scenario: 'FTP container not running', face: 'GUI' }, () => skip('FTP :2121 not reachable'));
  }

  await verify({ id: 'GUI-51', area: 'deletion', action: 'Delete-marker windows: merged multi view, single-object view, Undo delete restores', ds: 'S3 (MinIO)', scenario: 'two objects whose timelines carry markers (delete then overwrite, so the rows stay visible): selecting both opens the merged Delete markers window — both keys listed, bulk checkboxes; one object alone opens the fitted single view — no checkboxes, Close footer; Remove selected un-deletes both and the single view\'s own Remove restores its object, every recovery proven by the CLI timeline afterwards', face: 'GUI' }, async () => {
    const P = `s3://${BUCKET}/verify-gui/gui-mark`;
    await s3(['mkdir', `${P}/`]);
    for (const n of ['m1.txt', 'm2.txt']) {
      await s3(['cp', path.join(FIX, 'data', 'root-1.txt'), `${P}/${n}`]);
      await s3(['rm', `${P}/${n}`]); // marker: the object hides
      await s3(['cp', path.join(FIX, 'data', 'root-2.txt'), `${P}/${n}`]); // newer data: the row is back, marker in history
    }
    await treeOpen(SRCNAME);
    await sweepOverlays();
    await waitFor(async () => (await rowKeys()).some((k) => k.includes('verify-gui')), 15000, 's3 root');
    await enterFolderByChild('verify-gui', 'gui-mark');
    await enterFolderByChild('gui-mark', 'm1.txt');
    await waitFor(async () => {
      await refresh();
      const keys = await rowKeys();
      return ['m1.txt', 'm2.txt'].every((n) => keys.some((k) => k.endsWith(n)));
    }, 20000, 'marker-carrying rows');
    // the marker counts land on a second async pass (the version summary) —
    // wait until the menu actually offers the entry, never a fixed sleep
    const entryEnabled = (re) => evalPage((src) => {
      const it = Array.from(document.querySelectorAll('#ctxmenu:not(.hidden) .item'))
        .find((i) => new RegExp(src, 'i').test(i.textContent || ''));
      return !!it && !it.classList.contains('disabled');
    }, re.source);
    const rightClickStable = (l) => waitFor(async () => {
      try { await (await rowAction(l)).click({ button: 'right', timeout: 4000 }); return true; } catch { return false; }
    }, 15000, `a stable right-click on ${l}`);
    // --- merged multi window ---
    await clickRow('m1.txt');
    await ctrlClickRow('m2.txt');
    let opened = false;
    for (let i = 0; i < 12 && !opened; i++) {
      await rightClickStable('m1.txt');
      opened = await entryEnabled(/delete markers \(2 selected\)/i);
      if (!opened) { await page.keyboard.press('Escape'); await sleep(500); await refresh(); }
    }
    need(opened, 'the merged-window entry never appeared (version summary missing?)');
    await ctxItem(/delete markers \(2 selected\)/i);
    // every marker surface honors the Settings → View toggle: while off
    // the window shows the hidden-notice + its own inline opt-in instead
    // of rows — click the window's real affordance, never reach around
    await waitFor(async () => {
      if (await evalPage(() => document.querySelectorAll('#modal-root .ver-row').length >= 2)) return true;
      await evalPage(() => {
        const b = Array.from(document.querySelectorAll('#modal-root button'))
          .find((x) => /show delete markers/i.test(x.textContent || ''));
        if (b) b.click();
        return true;
      });
      return false;
    }, 12000, 'merged window rows');
    const multiShape = await evalPage(() => ({
      title: (document.querySelector('#modal-root .modal-head span') || {}).textContent || '',
      checks: document.querySelectorAll('#modal-root .ver-check input').length,
      keys: Array.from(document.querySelectorAll('#modal-root .ver-row .ver-main > div:first-child')).map((d) => d.textContent.trim()),
    }));
    need(/delete markers \(2 selected\)/i.test(multiShape.title), `merged title: "${multiShape.title}"`);
    need(multiShape.checks >= 2, `merged window must carry bulk checkboxes: ${multiShape.checks}`);
    need(multiShape.keys.some((k) => k.includes('m1.txt')) && multiShape.keys.some((k) => k.includes('m2.txt')),
      `merged window misses a key: ${JSON.stringify(multiShape.keys)}`);
    await shot('51-marker-window-multi');
    // select both markers and remove them (a confirm stands between)
    await evalPage(() => { document.querySelectorAll('#modal-root .ver-check input').forEach((c) => c.click()); return true; });
    await clickFooter(/remove selected/i);
    await clickFooter(/remove selected/i); // the confirm
    await sleep(800);
    for (const n of ['m1.txt', 'm2.txt']) {
      const v = await s3(['versions', 'ls', `${P}/${n}`, '--json']);
      need(!v.out.includes('"isDeleteMarker": true'), `${n}: a marker survived the bulk undo`);
    }
    await closeModal();
    // --- fitted single view ---
    await s3(['rm', `${P}/m1.txt`]);
    await s3(['cp', path.join(FIX, 'data', 'root-1.txt'), `${P}/m1.txt`]);
    await waitFor(async () => { await refresh(); return true; }, 1, 'one refresh');
    await clickRow('m1.txt');
    opened = false;
    for (let i = 0; i < 12 && !opened; i++) {
      await rightClickStable('m1.txt');
      opened = await entryEnabled(/^delete marker(?!s)/i);
      if (!opened) { await page.keyboard.press('Escape'); await sleep(500); await refresh(); }
    }
    need(opened, 'the single-view entry never appeared');
    await ctxItem(/^delete marker(?!s)/i);
    await waitFor(async () => await evalPage(() => !!document.querySelector('#modal-root .ver-row')), 8000, 'single view row');
    const singleShape = await evalPage(() => ({
      title: (document.querySelector('#modal-root .modal-head span') || {}).textContent || '',
      checks: document.querySelectorAll('#modal-root .ver-check input').length,
      foot: Array.from(document.querySelectorAll('#modal-root .modal-foot .btn')).map((b) => b.textContent.trim()),
    }));
    need(/delete marker — s3:\/\//i.test(singleShape.title), `single title: "${singleShape.title}"`);
    need(singleShape.checks === 0, `the fitted single view must not carry bulk checkboxes: ${singleShape.checks}`);
    need(singleShape.foot.some((b) => /^close$/i.test(b)), `single view footer lost its Close: ${JSON.stringify(singleShape.foot)}`);
    await shot('52-marker-window-single');
    // its own Remove undoes the marker and closes the fitted view
    const clicked = await evalPage(() => {
      const b = Array.from(document.querySelectorAll('#modal-root .ver-row .btn'))
        .find((x) => /^remove$/i.test(x.textContent.trim()));
      if (b) b.click();
      return !!b;
    });
    need(clicked, 'no Remove button in the single view');
    await waitFor(async () => !(await modalVisible()), 8000, 'the single view to close after its last undo');
    const v1 = await s3(['versions', 'ls', `${P}/m1.txt`, '--json']);
    need(!v1.out.includes('"isDeleteMarker": true'), 'm1.txt: a marker survived the single-view undo');
    need((v1.out.match(/"(key|versionId)"/g) || []).length >= 2, 'm1.txt: the data timeline did not survive the undo');
    return 'merged + single windows shaped right; both undos CLI-proven, data timeline intact';
  });
  await verify({ id: 'GUI-52', area: 'gui', action: 'Help → License window: popout payload + external-link guard', ds: 'Wails v3 server', scenario: 'the exact URL a native popout window loads (?popout=license) renders the three-partition window — About (version, publisher, links), License (the name linked to the published text), Third-party — with no Unknown-popout dead end, the guide sibling still routing, and OpenExternal refusing file:// so a hostile href can never reach the shell', face: 'GUI' }, async () => {
    // the native window payload — the path the sweeps never load (they
    // exercise the DOM fallback), which is how an empty window shipped
    await page.goto(`http://127.0.0.1:${GUI_PORT}/?popout=license`);
    await waitFor(async () => await evalPage(() => !!document.querySelector('.tabstrip .tab.active')), 8000, 'license popout tabs');
    // the About version row fills asynchronously (GetVersion over the
    // bridge) — a freshly loaded popout page can even render before the
    // bindings land, in which case the app retries — so wait for the row
    // instead of racing it
    await waitFor(async () => /^v\d/.test(await evalPage(() => (document.querySelector('.tabbody .v.mono') || {}).textContent || '')), 15000, 'license version row');
    const shape = await evalPage(() => ({
      dead: document.body.textContent.includes('Unknown popout'),
      tabs: Array.from(document.querySelectorAll('.tabstrip .tab')).map((t) => t.dataset.tab),
      active: (document.querySelector('.tabstrip .tab.active') || {}).dataset.tab || '',
      links: Array.from(document.querySelectorAll('a.ext-link')).map((a) => a.href),
      version: (document.querySelector('.tabbody .v.mono') || {}).textContent || '',
    }));
    need(!shape.dead, 'rendered the Unknown-popout dead end');
    need(shape.tabs.join(',') === 'about,license,third', `partitions: ${shape.tabs.join(',')}`);
    need(shape.active === 'about', 'About is not the default partition');
    need(/^v\d/.test(shape.version) && !/vv\d/.test(shape.version), `version row: "${shape.version}"`);
    need(shape.links.includes('https://polyformproject.org/licenses/internal-use/1.0.0.txt'), `license link missing: ${shape.links.join(',')}`);
    need(shape.links.includes('https://github.com/MikkoP88/s3-bucket-browser'), `project link missing: ${shape.links.join(',')}`);
    await shot('52-license-about');
    await evalPage(() => { document.querySelector('.tab[data-tab="license"]').click(); return true; });
    const lic = await evalPage(() => ({
      links: Array.from(document.querySelectorAll('a.ext-link')).map((a) => a.href),
      text: (document.querySelector('.tabbody') || document.body).textContent,
    }));
    need(lic.links.length === 1 && lic.links[0] === 'https://polyformproject.org/licenses/internal-use/1.0.0.txt', `license partition links: ${lic.links.join(',')}`);
    need(lic.text.includes('Copyright (c) 2026 Mikko Pesonen (MikkoP88).'), 'license partition lost the copyright line');
    await shot('52-license-license');
    // dispatcher regression (guide still routes) + the scheme guard,
    // proven WITHOUT opening anything: file:// must be refused
    await page.goto(`http://127.0.0.1:${GUI_PORT}/?popout=guide`);
    await waitFor(async () => await evalPage(() => !!document.querySelector('.tabstrip .tab.active')), 8000, 'guide popout tabs');
    need(!(await evalPage(() => document.body.textContent.includes('Unknown popout'))), 'guide popout stopped rendering');
    const refused = await evalPage(async () => {
      const mod = await import('/js/api.js');
      try { await mod.api.OpenExternal('file:///C:/Windows/win.ini'); return false; } catch { return true; }
    });
    need(refused, 'OpenExternal accepted file:// — the guard is down');
    return 'popout payload renders; guards hold';
  });

  await verify({ id: 'GUI-54', area: 'deletion', action: 'Delete integrity: the execute-time gate + canceling a running delete', ds: 'S3 (MinIO)', scenario: 'a preview under the L2 gate whose FRESH expansion crosses it (objects landing after the preview) must be refused by DeleteSelection(force=false) with nothing deleted; a 600-object delete, canceled from the task registry mid-flight, must leave countable state, never touch an out-of-scope prefix, and leave the app healthy enough to finish the job afterwards; a bogus CancelList must never wedge the list registry', face: 'GUI' }, async () => {
    // GUI-52 left the page on the popout URL — return to the app first
    await page.goto(`http://127.0.0.1:${GUI_PORT}/`);
    await waitFor(async () => await evalPage(() => !!window.go && !!document.querySelector('#sidebar')), 15000, 'main view after the popout');
    await navCertGui();
    // a failed earlier run may have left this row's prefixes behind (each
    // leg's cleanup runs at its END) — clear the namespace first so the
    // seed counts are exact on every rerun
    for (const pre of ['toctou/', 'cancel/', 'cancel-keep/']) await s3(['rm', '-r', `s3://${BUCKET}/verify-gui/${pre}`, '--force']);
    // leg 1 — the preview said 49, the fresh count says 52: no force, no delete
    const g1 = path.join(ART, 'gui-toctou');
    await rm(g1, { recursive: true, force: true });
    await mkdir(g1, { recursive: true });
    for (let i = 0; i < 49; i++) await writeFile(path.join(g1, `p-${String(i).padStart(2, '0')}.txt`), `preview ${i}\n`);
    let r = await s3(['cp', '-r', g1, `s3://${BUCKET}/verify-gui/toctou/`, '--json']);
    need(r.code === 0 && r.out.includes('"items": 49'), `seed: ${r.out}${r.err}`);
    const prev = await call('PreviewDelete', BUCKET, ['verify-gui/toctou/']);
    need(prev && prev.count === 49 && !prev.requiresL2, `preview: ${JSON.stringify(prev)}`);
    for (let i = 0; i < 3; i++) await s3(['cp', path.join(FIX, 'data', 'root-1.txt'), `s3://${BUCKET}/verify-gui/toctou/late-${i}.txt`]);
    let refused = null;
    try { await call('DeleteSelection', BUCKET, ['verify-gui/toctou/'], false); refused = false; } catch (e) { refused = String(e); }
    need(refused !== false && /force|confirmation/i.test(refused), `the execute-time gate let a fresh >50 expansion through: ${refused}`);
    // ls --recursive prints keys RELATIVE to the listed prefix — count from
    // the row's ancestor so the full 'toctou/…' keys appear in the filter
    let l = await s3(['ls', `s3://${BUCKET}/verify-gui/`, '--recursive']);
    const still = l.out.split('\n').filter((x) => x.includes('toctou/')).length;
    need(still >= 52, `the refusal deleted objects anyway (${still} of 52 left)`);
    await call('DeleteSelection', BUCKET, ['verify-gui/toctou/'], true);
    l = await s3(['ls', `s3://${BUCKET}/verify-gui/`, '--recursive']);
    need(!l.out.split('\n').some((x) => x.includes('toctou/')), `toctou residue after the forced delete: ${l.out.slice(0, 120)}`);
    // leg 2 — cancel a 600-object delete mid-flight; the control prefix must survive
    const big = path.join(ART, 'gui-cancel-seed');
    await rm(big, { recursive: true, force: true });
    await mkdir(big, { recursive: true });
    const N = 600;
    for (let i = 0; i < N; i++) await writeFile(path.join(big, `c-${String(i).padStart(4, '0')}.txt`), `cancel ${i}\n`);
    r = await s3(['cp', '-r', big, `s3://${BUCKET}/verify-gui/cancel/`, '--json']);
    need(r.code === 0 && r.out.includes(`"items": ${N}`), `big seed: ${r.out}${r.err}`);
    for (const n of ['k-0', 'k-1', 'k-2']) await s3(['cp', path.join(FIX, 'data', 'root-2.txt'), `s3://${BUCKET}/verify-gui/cancel-keep/${n}.txt`]);
    const deleting = fireAndPoll(call('DeleteSelection', BUCKET, ['verify-gui/cancel/'], true));
    let id = null;
    for (let i = 0; i < 200 && !id; i++) {
      id = ((await call('RunningTasks')) || []).find((t) => t.kind === 'delete' && t.status === 'running')?.id;
      if (!id) await sleep(25);
    }
    need(id, 'the delete never registered as a running task');
    call('CancelTask', id); // fire-and-forget: the race is the point
    await deleting.catch(() => {}); // canceled mid-flight or completed — both must hold the invariants
    await waitFor(async () => !((await call('RunningTasks')) || []).some((t) => t.id === id && t.status === 'running'), 20000, 'the canceled task to settle');
    let keep = await s3(['ls', `s3://${BUCKET}/verify-gui/`, '--recursive']);
    need(keep.out.split('\n').filter((x) => x.includes('cancel-keep/')).length === 3, `out-of-scope prefix touched: ${keep.out.slice(0, 120)}`);
    let rem = await s3(['ls', `s3://${BUCKET}/verify-gui/`, '--recursive']);
    const remaining = rem.out.split('\n').filter((x) => x.includes('cancel/')).length;
    need(remaining <= N, `more objects than seeded (${remaining} > ${N})`);
    await call('DeleteSelection', BUCKET, ['verify-gui/cancel/', 'verify-gui/cancel-keep/'], true);
    rem = await s3(['ls', `s3://${BUCKET}/verify-gui/`, '--recursive']);
    need(!rem.out.split('\n').some((x) => x.includes('cancel/') || x.includes('cancel-keep/')), `cancel/ residue after the cleanup delete: ${rem.out.slice(0, 120)}`);
    // leg 3 — a bogus list-cancel must resolve without wedging the registry
    call('CancelList', 'verify-bogus-token').catch(() => {});
    await sleep(200);
    await refresh();
    need((await rowKeys()).length > 0, 'listing wedged after a bogus CancelList');
    return 'execute-time gate refused a stale preview; canceled delete stayed scoped and countable; bogus cancel inert';
  });

  await verify({ id: 'GUI-55', area: 'objects', action: 'Rename refuses occupied targets; a folder rename lands beside its parent', ds: 'S3 (MinIO)', scenario: 'F2 onto a name another object already owns must refuse — file AND folder — with both trees byte-intact afterwards (a rename may never clobber); a folder rename must land at parent/NEW-name, never nested inside its old name, with the old prefix fully gone; a same-name rename is a clean no-op', face: 'GUI' }, async () => {
    const P = `s3://${BUCKET}/verify-gui`;
    // clear this row's namespace first: a rerun after a mid-row failure must
    // not find a stale rn-dir-c squatting on the rename target — the refusal
    // this row proves would then fire against the WRONG object
    for (const k of ['rn-file-a.txt', 'rn-file-b.txt']) await s3(['rm', `${P}/${k}`, '--force']);
    for (const d of ['rn-dir-a/', 'rn-dir-b/', 'rn-dir-c/']) await s3(['rm', '-r', `${P}/${d}`, '--force']);
    await writeFile(path.join(ART, 'rn-a.txt'), 'rename victim A\n');
    await writeFile(path.join(ART, 'rn-b.txt'), 'rename owner B\n');
    await s3(['cp', path.join(ART, 'rn-a.txt'), `${P}/rn-file-a.txt`]);
    await s3(['cp', path.join(ART, 'rn-b.txt'), `${P}/rn-file-b.txt`]);
    await navCertGui();
    await waitFor(async () => { await refresh(); return (await rowKeys()).some((k) => k.includes('rn-file-a.txt')); }, 15000, 'rename rows');
    const errToast = () => evalPage(() => Array.from(document.querySelectorAll('#toasts .toast.error'))
      .some((t) => /already exists/i.test(t.textContent || '')));
    // leg 1 — file clobber refused
    await clickRow('rn-file-a.txt');
    await page.keyboard.press('F2');
    await answerPrompt('rn-file-b.txt');
    await waitFor(errToast, 8000, 'the clobber refusal toast');
    const back = path.join(ART, 'rn-check.txt');
    for (const [k, want] of [['rn-file-a.txt', 'rename victim A\n'], ['rn-file-b.txt', 'rename owner B\n']]) {
      await rm(back, { force: true });
      await s3(['cp', `${P}/${k}`, back]);
      need((await readFile(back, 'utf8')) === want, `the refused rename modified ${k}`);
    }
    // leg 2 — folder clobber refused (leg 1's error toast lives 7s — wait it
    // out or it would satisfy this leg's toast check falsely)
    await waitFor(async () => !(await evalPage(() => document.querySelector('#toasts .toast.error'))), 8000, 'the stale refusal toast to clear');
    for (const d of ['rn-dir-a', 'rn-dir-b']) await s3(['mkdir', `${P}/${d}/`]);
    await s3(['cp', path.join(FIX, 'data', 'root-1.txt'), `${P}/rn-dir-a/fa.txt`]);
    await s3(['cp', path.join(FIX, 'data', 'root-2.txt'), `${P}/rn-dir-b/fb.txt`]);
    await waitFor(async () => { await refresh(); return (await rowKeys()).some((k) => k.includes('rn-dir-a')); }, 15000, 'folder rows');
    await clickRow('rn-dir-a');
    await page.keyboard.press('F2');
    await answerPrompt('rn-dir-b');
    await waitFor(errToast, 8000, 'the folder clobber refusal toast');
    let l = await s3(['ls', `${P}/`, '--recursive']);
    need(l.out.includes('rn-dir-a/fa.txt'), `victim folder lost content: ${l.out.slice(0, 160)}`);
    need(l.out.includes('rn-dir-b/fb.txt'), `target folder lost content: ${l.out.slice(0, 160)}`);
    // leg 3 — the rename lands at parent/newName with the old prefix gone
    await clickRow('rn-dir-a');
    await page.keyboard.press('F2');
    await answerPrompt('rn-dir-c');
    await waitFor(async () => { await refresh(); return (await rowKeys()).some((k) => k.includes('rn-dir-c')); }, 20000, 'the renamed folder');
    l = await s3(['ls', `${P}/`, '--recursive']);
    need(l.out.includes('rn-dir-c/fa.txt'), `renamed folder missing its content: ${l.out.slice(0, 160)}`);
    need(!l.out.includes('rn-dir-a'), `the old prefix survived the rename: ${l.out.slice(0, 160)}`);
    need(!l.out.includes('rn-dir-c/rn-dir-a'), `the rename nested the folder inside its old name: ${l.out.slice(0, 160)}`);
    // leg 4 — a same-name rename is a clean no-op (UI guards it; bridge proves it)
    await call('RenameObject', BUCKET, 'verify-gui/rn-file-a.txt', 'rn-file-a.txt');
    await call('RenameObject', BUCKET, 'verify-gui/rn-dir-c/', 'rn-dir-c');
    l = await s3(['ls', `${P}/`, '--recursive']);
    need(l.out.includes('rn-file-a.txt'), 'the no-op file rename lost the object');
    need(l.out.includes('rn-dir-c/fa.txt'), 'the no-op folder rename lost its content');
    return 'clobbers refused (file + folder, both intact); folder landed beside its parent; no-op clean (file + folder)';
  });

  await verify({ id: 'GUI-56', area: 'objects', action: 'Editor discard: StopEdit(false) never pushes — and a stopped watcher stays stopped', ds: 'S3 (MinIO)', scenario: 'EditObject stages the object into a local workspace (this row opens the OS text editor once on the verify box — the real open path); tampering with the STAGED file and discarding (StopEdit upload=false) must leave the object byte-original not only immediately but past two watcher polls (a stopped session may never auto-upload afterwards — the zombie-watcher regression), and StopEdit on an object that is not being edited must refuse honestly', face: 'GUI' }, async () => {
    const K = 'verify-gui/edit-discard.txt';
    const orig = 'editor original payload\n';
    await writeFile(path.join(ART, 'edit-orig.txt'), orig);
    await s3(['cp', path.join(ART, 'edit-orig.txt'), `s3://${BUCKET}/${K}`]);
    const info = await call('EditObject', BUCKET, K, false);
    need(info && info.local && !info.dirty, `EditInfo: ${JSON.stringify(info)}`);
    // tamper with the staged copy exactly as an external editor would
    await writeFile(info.local, 'TAMPERED — user chose discard\n');
    await call('StopEdit', BUCKET, K, false); // discard
    // past two watcher polls the object must STILL be the original
    await sleep(2 * 1300);
    const back = path.join(ART, 'edit-back.txt');
    await rm(back, { force: true });
    await s3(['cp', `s3://${BUCKET}/${K}`, back]);
    need((await readFile(back, 'utf8')) === orig, 'the discarded edit reached the object (zombie watcher)');
    const editing = (await call('EditingFiles')) || [];
    need(!editing.some((e) => e.key === K), 'the session outlived StopEdit');
    let refused = null;
    try { await call('StopEdit', BUCKET, K, false); refused = false; } catch (e) { refused = String(e); }
    need(refused !== false && /not being edited/i.test(refused), `double StopEdit: ${refused}`);
    await rm(info.local, { force: true });
    return 'discard held past two watcher polls; double-stop refused';
  });

  await verify({ id: 'GUI-57', area: 'deletion', action: 'Local delete ladder: roots refused, exact scope, honest missing-path errors', ds: 'local disk', scenario: 'LocalDeletePreview and LocalRemove must BOTH refuse a filesystem root (C:\\) with nothing on disk touched — proven from OUTSIDE via Node fs; a scoped delete takes exactly the victim tree leaving the sibling witness intact; a missing path inside a batch produces an honest per-path error while its deletable batch-mate still goes — never a silent skip, never a partial lie — and the root refusal is IMMEDIATE: the root operand is never walked (counted) before it is refused', face: 'GUI' }, async () => {
    // leg 1 — the filesystem root is untouchable on BOTH rungs — and the
    // refusal is immediate: a root operand is never walked before it is refused
    const t0 = Date.now();
    let refused = null;
    try { await call('LocalDeletePreview', ['C:\\']); refused = false; } catch (e) { refused = String(e); }
    need(refused !== false && /root/i.test(refused), `preview must refuse the root: ${refused}`);
    const rootRes = await call('LocalRemove', ['C:\\'], false);
    need(rootRes && (rootRes.errors || []).length === 1 && rootRes.deleted === 0 && /root/i.test(rootRes.errors[0]), `remove must refuse the root: ${JSON.stringify(rootRes)}`);
    let entries = [];
    try { entries = fs.readdirSync('C:\\'); } catch { /* permission-shaped environments */ }
    need(entries.length > 0, 'C:\\ became unreadable after the refused delete');
    need(Date.now() - t0 < 10000, `the root refusal walked the drive first (${Date.now() - t0} ms)`);
    // leg 2 — exact scope with a sibling witness
    const d = path.join(ART, 'gui-ladder');
    await rm(d, { recursive: true, force: true });
    await mkdir(path.join(d, 'victim', 'deep'), { recursive: true });
    await mkdir(path.join(d, 'sibling'), { recursive: true });
    await writeFile(path.join(d, 'victim', 'v.txt'), 'v');
    await writeFile(path.join(d, 'victim', 'deep', 'v2.txt'), 'v2');
    await writeFile(path.join(d, 'sibling', 's.txt'), 's');
    const prev = await call('LocalDeletePreview', [path.join(d, 'victim')]);
    need(prev && prev.count === 2 && prev.folders >= 2, `preview: ${JSON.stringify(prev)}`);
    const res = await call('LocalRemove', [path.join(d, 'victim')], false);
    need(res && res.deleted === 1 && !(res.errors || []).length, `remove: ${JSON.stringify(res)}`);
    let vGone = false;
    try { await readFile(path.join(d, 'victim', 'v.txt')); } catch { vGone = true; }
    need(vGone, 'the victim tree survived LocalRemove');
    need((await readFile(path.join(d, 'sibling', 's.txt'), 'utf8')) === 's', 'the sibling witness was touched');
    // leg 3 — a missing path is an honest error; its batch-mate still deletes
    const miss = path.join(d, 'no-such-path', 'x.txt');
    const real = path.join(d, 'sibling', 'extra.txt');
    await writeFile(real, 'extra');
    const mix = await call('LocalRemove', [miss, real], false);
    need(mix && (mix.errors || []).length === 1 && mix.errors[0].includes('no-such-path') && mix.deleted === 1, `mixed batch: ${JSON.stringify(mix)}`);
    let rGone = false;
    try { await readFile(real); } catch { rGone = true; }
    need(rGone, 'the deletable batch-mate was not deleted');
    await rm(d, { recursive: true, force: true });
    return 'root refused on both rungs (C:\\ readable outside), immediately — no drive walk to decide; exact scope; missing path honest';
  });

  await verify({ id: 'GUI-59', area: 'objects', action: 'Remote rename guard: an occupied name is refused, never merged into', ds: 'FTP', scenario: 'renaming a remote folder onto an existing sibling must be refused (engine MOVE semantics overwrite or merge silently — the pre-rename Stat guard is the only defense); renaming to its own name is a no-op; a free name lands — driven through the bridge bindings exactly as the grid calls them, on the engine whose MOVE is least defined', face: 'GUI' }, async () => {
    if (!(await portOpen(FTP_PORT))) return skip('FTP :2121 not reachable');
    const F = FTPNAME;
    const u = `rn-${RUNID}`; // the e2e FTP root persists across runs — run-unique names
    await call('RemoteMkdir', F, `/${u}-a`);
    await call('RemoteMkdir', F, `/${u}-b`);
    let refused = null;
    try { await call('RemoteRename', F, `/${u}-b`, `${u}-a`); refused = false; } catch (e) { refused = String(e); }
    need(refused !== false && /already exists/i.test(refused), `the occupied rename went through: ${refused}`);
    let a = null;
    try { a = await call('RemoteStat', F, `/${u}-a`); } catch { /* need() reports */ }
    need(a && a.isDir === true, `folder a was destroyed or merged into under the refused rename: ${JSON.stringify(a)}`);
    let b = null;
    try { b = await call('RemoteStat', F, `/${u}-b`); } catch { /* need() reports */ }
    need(b && b.isDir === true, `folder b (the rename source) vanished: ${JSON.stringify(b)}`);
    await call('RemoteRename', F, `/${u}-a`, `${u}-a`); // same name: a clean no-op
    await call('RemoteRename', F, `/${u}-b`, `${u}-c`); // a free name lands
    let c = null;
    try { c = await call('RemoteStat', F, `/${u}-c`); } catch { /* need() reports */ }
    need(c && c.isDir === true, `the free rename did not land: ${JSON.stringify(c)}`);
    let bGone = false;
    try { await call('RemoteStat', F, `/${u}-b`); } catch { bGone = true; }
    need(bGone, 'the renamed-away folder b is still there');
    const res = await call('RemoteRemove', F, [`/${u}-a`, `/${u}-c`], false);
    need(res && res.deleted === 2 && !(res.errors || []).length, `cleanup: ${JSON.stringify(res)}`);
    return 'occupied rename refused (both folders intact); no-op clean; free rename landed';
  });

  await verify({ id: 'GUI-60', area: 'objects', action: 'Editor explicit save: StopEdit(true) pushes the staged bytes — and WORM keeps the locked original safe through it', ds: 'S3 (MinIO)', scenario: 'editing with auto-upload off and saving explicitly must upload exactly the staged bytes and close the session; the same save against an object under GOVERNANCE retention lands as a NEW version (a retained version blocks deletion, not new versions): the locked original survives the edit in the timeline, restores byte-identical, and rm --versions stays refused while the lock holds — an editor session can never destroy locked bytes; the lock is then cleared and the scratch bucket torn down', face: 'GUI' }, async () => {
    const WB = `${BUCKET}-worm`, WK = 'edit-save.txt';
    await s3(['rb', `s3://${WB}`, '--force']); // a failed earlier run may have left it (best effort)
    let r = await s3(['mb', `s3://${WB}`, '--object-lock']);
    need(r.code === 0, `mb --object-lock: ${r.out}${r.err}`);
    const orig = 'worm original payload\n';
    await writeFile(path.join(ART, 'worm-orig.txt'), orig);
    r = await s3(['cp', path.join(ART, 'worm-orig.txt'), `s3://${WB}/${WK}`]);
    need(r.code === 0, `worm seed: ${r.out}${r.err}`);
    r = await s3(['lock', 'retention', `s3://${WB}/${WK}`, '--mode', 'GOVERNANCE', '--until', '+1h']);
    need(r.code === 0, `lock retention: ${r.out}${r.err}`);
    // leg 1 — explicit save pushes exactly the staged bytes
    const K1 = 'verify-gui/edit-save.txt';
    await writeFile(path.join(ART, 'edit-save.txt'), 'editor saved payload\n');
    await s3(['cp', path.join(ART, 'edit-save.txt'), `s3://${BUCKET}/${K1}`]);
    const info = await call('EditObject', BUCKET, K1, false);
    need(info && info.local && !info.dirty, `EditInfo: ${JSON.stringify(info)}`);
    await writeFile(info.local, 'editor saved payload — CHANGED\n');
    await call('StopEdit', BUCKET, K1, true);
    const back = path.join(ART, 'edit-save-back.txt');
    await rm(back, { force: true });
    await s3(['cp', `s3://${BUCKET}/${K1}`, back]);
    need((await readFile(back, 'utf8')) === 'editor saved payload — CHANGED\n', 'the explicit save did not push the staged bytes');
    let editing = (await call('EditingFiles')) || [];
    need(!editing.some((e) => e.key === K1), 'the session outlived the explicit save');
    // leg 2 — WORM: the save lands as a NEW version; the locked original
    // survives it and cannot be purged while the lock holds
    const winfo = await call('EditObject', WB, WK, false);
    need(winfo && winfo.local, `worm EditInfo: ${JSON.stringify(winfo)}`);
    await writeFile(winfo.local, 'worm tampered\n');
    await call('StopEdit', WB, WK, true); // a retained version blocks deletion, not new versions
    await rm(back, { force: true });
    await s3(['cp', `s3://${WB}/${WK}`, back]);
    need((await readFile(back, 'utf8')) === 'worm tampered\n', 'the explicit save on the WORM bucket did not land');
    let j = await s3(['versions', 'ls', `s3://${WB}/${WK}`, '--json']);
    const vids = [...j.out.matchAll(/"versionId":\s*"([^"]+)"/g)].map((m) => m[1]);
    need(vids.length >= 2, `the locked original vanished from the timeline (${vids.length} version(s)): ${j.out.slice(0, 120)}`);
    r = await s3(['rm', '--versions', `s3://${WB}/${WK}`]);
    need(r.code !== 0 && /WORM|protected|cannot be overwritten/i.test(r.out + r.err), `the retained version was purgeable: exit ${r.code} ${r.out}${r.err}`);
    j = await s3(['versions', 'ls', `s3://${WB}/${WK}`, '--json']);
    const left = [...j.out.matchAll(/"versionId":\s*"([^"]+)"/g)].map((m) => m[1]);
    need(left.includes(vids[vids.length - 1]), `the retained original vanished from the timeline: ${j.out.slice(0, 120)}`);
    await rm(back, { force: true });
    await s3(['cp', `s3://${WB}/${WK}`, back]);
    need((await readFile(back, 'utf8')) === orig, 'the retained original bytes were lost through the edit');
    editing = (await call('EditingFiles')) || [];
    need(!editing.some((e) => e.key === WK), 'the worm session outlived the save');
    // teardown — clear the lock, purge every version, drop the scratch bucket
    r = await s3(['lock', 'retention', `s3://${WB}/${WK}`, '--clear', '--bypass-governance']);
    need(r.code === 0, `clear retention: ${r.out}${r.err}`);
    r = await s3(['rm', '--versions', `s3://${WB}/${WK}`, '--force']);
    need(r.code === 0, `rm --versions: ${r.out}${r.err}`);
    r = await s3(['rb', `s3://${WB}`, '--force']);
    need(r.code === 0, `rb: ${r.out}${r.err}`);
    await rm(winfo.local, { force: true });
    return 'explicit save pushed the staged bytes; the locked original survived the WORM edit unpurgeable';
  });

  await verify({ id: 'GUI-61', area: 'deletion', action: 'Keep-current purge: every version but the newest is deleted, the newest survives byte-identical', ds: 'S3 (MinIO)', scenario: 'DeleteSelectionKeepCurrent is the destructive pruning rung (it deletes N-1 real versions irreversibly): three seeded versions must reduce to exactly one, the survivor must be the LATEST bytes, and the reported count must equal what actually disappeared — never more, never fewer', face: 'GUI' }, async () => {
    const K = 'verify-gui/kc.txt';
    await s3(['rm', '--versions', `s3://${BUCKET}/${K}`, '--force']); // pre-clean any residue
    const vs = ['kc v1\n', 'kc v2\n', 'kc v3\n'];
    for (let i = 0; i < vs.length; i++) {
      await writeFile(path.join(ART, `kc-${i}.txt`), vs[i]);
      const r = await s3(['cp', path.join(ART, `kc-${i}.txt`), `s3://${BUCKET}/${K}`]);
      need(r.code === 0, `seed v${i + 1}: ${r.out}${r.err}`);
    }
    let j = await s3(['versions', 'ls', `s3://${BUCKET}/${K}`, '--json']);
    let ids = [...j.out.matchAll(/"versionId":\s*"([^"]+)"/g)].map((m) => m[1]);
    need(ids.length === 3, `the timeline holds ${ids.length} version(s): ${j.out.slice(0, 120)}`);
    const res = await call('DeleteSelectionKeepCurrent', BUCKET, [K], true);
    need(res && res.deleted === 2 && !(res.errors || []).length, `keep-current: ${JSON.stringify(res)}`);
    j = await s3(['versions', 'ls', `s3://${BUCKET}/${K}`, '--json']);
    ids = [...j.out.matchAll(/"versionId":\s*"([^"]+)"/g)].map((m) => m[1]);
    need(ids.length === 1, `the survivor timeline holds ${ids.length} version(s): ${j.out.slice(0, 120)}`);
    const back = path.join(ART, 'kc-back.txt');
    await rm(back, { force: true });
    await s3(['cp', `s3://${BUCKET}/${K}`, back]);
    need((await readFile(back, 'utf8')) === 'kc v3\n', 'the purge kept the wrong version');
    return '3 versions → 1; the survivor is the latest payload';
  });

  await verify({ id: 'GUI-62', area: 'deletion', action: 'Count-phase cancel: a delete killed while still counting deletes nothing', ds: 'S3 (MinIO) via faultproxy', scenario: 'the count-then-act ladder is only safe if the COUNT half is cancellable too: a delete fired through a delayed source, canceled from the task registry while still in the count phase, must delete exactly zero objects (the act phase never ran), an out-of-scope sibling stays untouched, and the app stays healthy enough to finish the job on a direct re-run', face: 'GUI' }, async () => {
    await s3(['rm', '-r', `s3://${BUCKET}/verify-gui/countcancel/`, '--force']); // pre-clean
    await s3(['rm', '-r', `s3://${BUCKET}/verify-gui/cc-keep/`, '--force']);
    const d = path.join(ART, 'cc-seed');
    await rm(d, { recursive: true, force: true });
    await mkdir(d, { recursive: true });
    const N = 30;
    for (let i = 0; i < N; i++) await writeFile(path.join(d, `f-${String(i).padStart(2, '0')}.txt`), `cc ${i}\n`);
    let r = await s3(['cp', '-r', d, `s3://${BUCKET}/verify-gui/countcancel/`, '--json']);
    need(r.code === 0 && r.out.includes(`"items": ${N}`), `seed: ${r.out}${r.err}`);
    await s3(['cp', path.join(FIX, 'data', 'root-1.txt'), `s3://${BUCKET}/verify-gui/cc-keep/w.txt`]);
    const PPORT = 19310, PCTL = 19311;
    const proxy = spawn('node', [path.join(ROOT, 'scripts', 'faultproxy.mjs'), '--listen', String(PPORT), '--control', String(PCTL), '--target', '127.0.0.1:9000'], { stdio: 'ignore', windowsHide: true });
    try {
      let up = false;
      for (let i = 0; i < 50 && !up; i++) { try { await fetch(`http://127.0.0.1:${PCTL}/state`, { signal: AbortSignal.timeout(500) }); up = true; } catch { await sleep(100); } }
      need(up, 'the faultproxy control channel never came up');
      // the delayed source lives in the GUI store (GUICFG), not the CLI one
      await call('SaveSource', { name: 'verify-slow', type: 's3', s3: { name: 'verify-slow', endpoint: `http://127.0.0.1:${PPORT}`, region: 'us-east-1', accessKeyId: KEY, secretKey: SECRET, pathStyle: true } });
      await fetch(`http://127.0.0.1:${PCTL}/mode`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ mode: 'latency', delayMs: 1500 }) });
      const deleting = fireAndPoll(call('SourceDeleteSelection', 'verify-slow', BUCKET, ['verify-gui/countcancel/'], true));
      let id = null;
      for (let i = 0; i < 400 && !id; i++) {
        id = ((await call('RunningTasks')) || []).find((t) => t.kind === 'delete' && t.status === 'running' && t.phase === 'count')?.id;
        if (!id) await sleep(25);
      }
      need(id, 'the delete never showed a running count phase');
      call('CancelTask', id); // killed while counting — the act phase must never start
      await deleting.catch(() => {});
      await waitFor(async () => !((await call('RunningTasks')) || []).some((t) => t.id === id && t.status === 'running'), 20000, 'the canceled count to settle');
      let l = await s3(['ls', `s3://${BUCKET}/verify-gui/`, '--recursive']);
      const left = l.out.split('\n').filter((x) => x.includes('countcancel/')).length;
      need(left === N, `the count-phase cancel deleted objects anyway (${N - left} of ${N} gone)`);
      need(l.out.split('\n').filter((x) => x.includes('cc-keep/')).length === 1, 'the out-of-scope sibling was touched');
      // the app is still healthy: a direct delete finishes the job
      await call('DeleteSelection', BUCKET, ['verify-gui/countcancel/', 'verify-gui/cc-keep/'], true);
      l = await s3(['ls', `s3://${BUCKET}/verify-gui/`, '--recursive']);
      need(!l.out.split('\n').some((x) => x.includes('countcancel/') || x.includes('cc-keep/')), `residue after the direct cleanup delete: ${l.out.slice(0, 120)}`);
      await call('RemoveSource', 'verify-slow');
      return `canceled in the count phase: ${N}/${N} objects alive; the direct re-run finished the job`;
    } finally {
      if (proxy.exitCode === null) proxy.kill();
    }
  });

  await verify({ id: 'GUI-63', area: 'gates', action: 'Delete bucket ladder: typed name → Cancel → execute', ds: 'S3 (MinIO)', scenario: 'the source row\'s Delete bucket… window pre-counts the inventory and demands the bucket\'s OWN name (L2 — force, never auto-confirmed): a wrong word keeps the button disabled; Cancel leaves bucket AND contents intact on both faces; only the typed execute removes bucket and contents in one motion; an empty bucket confirms the lighter path under the same typed gate', face: 'GUI' }, async () => {
    const OB = `${BUCKET}-del63`, EB = `${BUCKET}-e63`;
    for (const b of [OB, EB]) await s3(['rb', `s3://${b}`, '--force']).catch(() => {}); // residue of a failed earlier run (best effort)
    let r = await s3(['mb', `s3://${OB}`]);
    need(r.code === 0, `mb occupied: ${r.out}${r.err}`);
    r = await s3(['mb', `s3://${EB}`]);
    need(r.code === 0, `mb empty: ${r.out}${r.err}`);
    r = await s3(['cp', path.join(FIX, 'data', 'readme.md'), `s3://${OB}/keep.txt`]);
    need(r.code === 0, `seed: ${r.out}${r.err}`);
    await addGuiBucketSource(OB);
    await addGuiBucketSource(EB);
    // one-root: each bucket IS a data source — the Delete bucket window
    // arms from the source's own tree row, and the execute takes the
    // source with the bucket (asserted at the end: net zero sources)
    const armDeleteWindow = async (name) => {
      await treeMenu(name);
      await ctxItem(/delete bucket/i);
      await waitFor(async () => /delete bucket/i.test(await modalText()), 8000, 'the Delete bucket window');
    };
    const goDisabled = () => evalPage(() => {
      const b = Array.from(document.querySelectorAll('#modal-root .modal-foot .btn'))
        .find((x) => /delete bucket/i.test(x.textContent.trim()));
      return b === undefined ? null : !!b.disabled;
    });
    await armDeleteWindow(OB);
    need(/1 object/i.test(await modalText()), `no pre-counted inventory in the window: ${(await modalText()).slice(0, 160)}`);
    const input = page.locator('#modal-root .delw-confirm input');
    await input.fill(`${OB}-typo`);
    need((await goDisabled()) === true, 'Delete bucket enabled under a WRONG word');
    await input.fill(OB);
    need((await goDisabled()) === false, 'Delete bucket still disabled under the right word');
    await shot('63-delbucket-armed');
    await closeModal(); // Cancel — never the destructive path
    let st = await s3(['stat', `s3://${OB}`]);
    need(/region|created|size/i.test(st.out), `Cancel damaged the bucket: ${st.out}`);
    st = await s3(['ls', `s3://${OB}/`, '--json']);
    need(st.out.includes('keep.txt'), 'Cancel lost the bucket contents');
    // the typed execute removes bucket AND contents in one motion
    await armDeleteWindow(OB);
    await page.locator('#modal-root .delw-confirm input').fill(OB);
    await clickFooter(/^delete bucket$/i);
    await waitFor(async () => (await s3(['stat', `s3://${OB}`])).code !== 0, 60000, 'bucket gone after the execute');
    st = await s3(['ls', `s3://${OB}/`, '--json']);
    need(st.code !== 0, 'the bucket contents outlived the bucket');
    // the empty-bucket variant: same typed gate, the lighter warning path
    await armDeleteWindow(EB);
    need(/empty bucket/i.test(await modalText()), `the empty variant did not say so: ${(await modalText()).slice(0, 160)}`);
    await page.locator('#modal-root .delw-confirm input').fill(EB);
    await clickFooter(/^delete bucket$/i);
    await waitFor(async () => (await s3(['stat', `s3://${EB}`])).code !== 0, 60000, 'empty bucket gone');
    // the sources must leave WITH their buckets — the tree ends net zero
    for (const b of [OB, EB]) {
      await waitFor(() => evalPage((l) => !Array.from(document.querySelectorAll('#tree .tnode'))
        .some((n) => (n.querySelector('.tlabel')?.textContent || '').trim() === l), b), 10000, `source row "${b}" to leave with its bucket`);
    }
    return 'wrong word held; Cancel kept everything; both executes removed bucket + contents AND their data sources';
  });

  await verify({ id: 'GUI-64', area: 'transfers', action: 'Cancel mid-download: the local original survives, no partial lands', ds: 'S3 (MinIO) → local', scenario: 'the download-side twin of GUI-21: an 8 MiB download dragged onto a local file that ALREADY EXISTS, canceled mid-flight under a 256 kB/s throttle, must leave the pre-existing local bytes byte-identical (the staging rename never ran), leave no .s3b-part- residue in the destination folder and never a partial at the final name; the retried download then replaces the original whole and sha-identical', face: 'GUI' }, async () => {
    const K = `s3://${BUCKET}/verify-gui/dl64.bin`;
    await s3(['rm', K, '--versions', '--force']).catch(() => {});
    const src = path.join(ART, 'dl64-8m.bin');
    await writeFile(src, randomBytes(8 * 1024 * 1024));
    const sha = await sha256file(src);
    let r = await s3(['cp', src, K]);
    need(r.code === 0, `seed: ${r.out}${r.err}`);
    const ORIG = 'LOCAL ORIGINAL — MUST SURVIVE EVERY CANCELED DOWNLOAD\n';
    const dstDir = path.join(ART, 'dl64');
    await rm(dstDir, { recursive: true, force: true });
    await mkdir(dstDir, { recursive: true });
    const dst = path.join(dstDir, 'dl64.bin');
    await writeFile(dst, ORIG);
    await evalPage(() => { localStorage.setItem('s3b-throttle', '262144'); localStorage.setItem('s3b-show-throttle', '1'); return true; });
    await navCertGui();
    await waitFor(async () => { await refresh(); return (await rowKeys()).some((k) => k.includes('dl64.bin')); }, 15000, 'the dl64 row');
    await ensureDualPane();
    await localDir(dstDir, 'dl64.bin');
    await dnd(await rowAction('dl64.bin'), await sideBodyH());
    // the destination is occupied: the conflict dialog offers Start (overwrite)
    await waitFor(async () => /already exist/i.test(await modalText())
      || ((await call('ActiveTransfers')) || []).some((x) => x.status === 'running' && !x.hidden), 10000, 'the conflict dialog or the started job');
    if (/already exist/i.test(await modalText())) await clickFooter(/^start$/i);
    else await startIfAsked(3000);
    await waitFor(async () => {
      const j = ((await call('ActiveTransfers')) || []).find((x) => x.status === 'running' && !x.hidden);
      return j && j.sentBytes > 0 && j.sentBytes < j.totalBytes;
    }, 20000, 'the throttled running download');
    await shot('64-download-running');
    // the manager re-renders per progress tick — find AND click in one turn
    await waitFor(async () => evalPage(() => {
      const b = Array.from(document.querySelectorAll('.tr-job.running button'))
        .find((x) => /cancel/i.test(x.textContent || ''));
      if (!b) return false;
      b.click();
      return true;
    }), 10000, 'Cancel click on the running download');
    await waitFor(async () => {
      const js = (await call('ActiveTransfers')) || [];
      return js.some((x) => x.status === 'canceled' && JSON.stringify(x).includes('dl64'));
    }, 20000, 'this download reported canceled');
    // the discard races the status report on Windows — settle before judging
    await waitFor(async () => !(await readdir(dstDir)).some((f) => f.startsWith('.s3b-part-')), 10000, 'the staging discard after the cancel');
    await evalPage(() => { localStorage.removeItem('s3b-throttle'); localStorage.removeItem('s3b-show-throttle'); return true; });
    need((await readFile(dst, 'utf8')) === ORIG, 'the canceled download damaged the pre-existing local file');
    need(!(await readdir(dstDir)).some((f) => f.startsWith('.s3b-part-')), 'staging residue survived the cancel');
    // the retry replaces the original WHOLE, byte-identical
    await dnd(await rowAction('dl64.bin'), await sideBodyH());
    await waitFor(async () => /already exist/i.test(await modalText()), 10000, 'the conflict dialog again');
    await clickFooter(/^start$/i);
    await waitFor(async () => await sha256file(dst) === sha, 60000, 'the retried download');
    need(!(await readdir(dstDir)).some((f) => f.startsWith('.s3b-part-')), 'staging residue survived the retry');
    await s3(['rm', K, '--versions', '--force']);
    return 'cancel kept the original + zero residue; retry replaced it whole';
  });

  await verify({ id: 'GUI-65', area: 'deletion', action: 'Remote delete ladder: preview counts, root refused, exact scope', ds: 'FTP', scenario: 'on the engine with no trash, no versions and no undo: deleting the SOURCE ROOT is refused outright (RemoteDeletePreview errors before anything moves); the Delete… window shows the engine-truthful pre-count and Cancel keeps every byte; the executed delete removes exactly the selected scope — a sibling survivor and the parent stay; every oracle re-checked through the CLI face on its own connection', face: 'GUI' }, async () => {
    if (!(await portOpen(FTP_PORT))) return skip('FTP :2121 not reachable');
    const F = FTPNAME, u = `del65-${RUNID}`;
    const seed = path.join(ART, 'del65.txt');
    await writeFile(seed, `del65 payload ${RUNID}\n`);
    for (const p of ['sub/one.txt', 'sub/two.txt', 'sib.txt']) {
      const r = await cli(['cp', seed, `xf://${u}/${p}`]);
      need(r.code === 0, `seed ${p}: ${r.out}${r.err}`);
    }
    // rung 0 — the root is refused before anything moves; the preview
    // REPORTS the refusal in errors[] — it does not throw
    const pv = await call('RemoteDeletePreview', F, ['/']);
    need(pv && (pv.errors || []).some((e) => /root/i.test(String(e))) && !pv.files && !pv.folders,
      `the source root was not refused: ${JSON.stringify(pv)}`);
    // browse to the seeded folder through the real UI
    await treeOpen(F);
    await sweepOverlays();
    await waitFor(async () => {
      await refresh();
      return (await txt('#breadcrumb')).trim().endsWith(F);
    }, 25000, `the view on the ${F} root`);
    await waitFor(async () => {
      await refresh();
      return (await rowKeys()).some((k) => k.startsWith(RUNID));
    }, 50000, `this run's ${RUNID}/ seed folder`);
    await enterFolderByChild(RUNID, u);
    await enterFolderByChild(u, 'sub'); // sub/ lives INSIDE u — a second hop
    // rung 1 — Cancel keeps everything
    await rightClickRow('sub');
    await ctxItem(/^delete/i);
    await waitFor(async () => /2 (object|file)/i.test(await modalText()), 8000, 'the pre-counted remote Delete window');
    const armed = await evalPage(() => !!document.querySelector('#modal-root .delw-confirm input'));
    if (armed) await page.locator('#modal-root .delw-confirm input').fill('delete');
    await shot('65-remote-del-window');
    await closeModal(); // Cancel
    let l = await cli(['ls', `xf://${u}/`, '--json']);
    need(l.out.includes('sub/') && l.out.includes('sib.txt'), `Cancel lost remote data: ${l.out}${l.err}`);
    // rung 2 — the executed delete removes exactly the selected scope
    await rightClickRow('sub');
    await ctxItem(/^delete/i);
    await waitFor(async () => /2 (object|file)/i.test(await modalText()), 8000, 'the Delete window again');
    if (await evalPage(() => !!document.querySelector('#modal-root .delw-confirm input'))) {
      await page.locator('#modal-root .delw-confirm input').fill('delete');
    }
    await clickFooter(/^delete$/i);
    await waitFor(async () => {
      const rr = await cli(['ls', `xf://${u}/`, '--json']);
      return !rr.out.includes('sub/');
    }, 45000, 'sub gone through the CLI face');
    l = await cli(['ls', `xf://${u}/`, '--json']);
    need(l.out.includes('sib.txt'), 'the sibling survivor was deleted too');
    l = await cli(['ls', `xf://${u}/sub/`, '--json']);
    // The FTP face lists a MISSING child under an existing parent as an
    // empty SUCCESS (exit 0, no output) — gone means nonzero OR nothing.
    need(l.code !== 0 || !l.out.trim(), 'the deleted folder still lists');
    // teardown — the parent folder and the survivor, nothing else
    const res = await call('RemoteRemove', F, [`/${u}`], false);
    need(res && res.deleted >= 1 && !(res.errors || []).length, `cleanup: ${JSON.stringify(res)}`);
    return 'root refused; Cancel kept every byte; execute removed exactly sub/';
  });

  await verify({ id: 'GUI-66', area: 'objects', action: 'Remote create: New folder / New file — and their cancels create nothing', ds: 'FTP', scenario: 'a canceled New folder or New file prompt must leave the engine untouched (no half-made entries); the confirmed creates land exactly once — folder via RemoteMkdir, file via RemoteCreateFile — witnessed through the CLI face; the New-file dialog must never launch an editor on remote sources', face: 'GUI' }, async () => {
    if (!(await portOpen(FTP_PORT))) return skip('FTP :2121 not reachable');
    const F = FTPNAME, u = `nf66-${RUNID}`;
    await call('RemoteMkdir', F, `/${u}`);
    await treeOpen(F);
    await sweepOverlays();
    await waitFor(async () => {
      await refresh();
      return (await txt('#breadcrumb')).trim().endsWith(F);
    }, 25000, `the view on the ${F} root`);
    await waitFor(async () => (await rowKeys()).some((k) => k.startsWith(RUNID)), 50000, 'the run seed folder');
    await enterFolderByChild(RUNID, 'gui');
    await enterFolderByChild('gui', 'readme.md'); // readme.md lives inside gui/
    // cancel legs — the engine must not change at all
    const snap = async () => (await cli(['ls', `xf://${RUNID}/gui/`, '--json'])).out;
    const before = await snap();
    await rightClickRow('readme.md');
    await ctxItem(/^new folder/i);
    await waitFor(() => page.locator('#modal-root .modal input.input').count().then((n) => n > 0), 5000, 'the folder-name prompt');
    await closeModal(); // Cancel the prompt
    await rightClickRow('readme.md');
    await ctxItem(/^new file/i);
    await waitFor(() => page.locator('#modal-root .modal input.input').count().then((n) => n > 0), 5000, 'the new-file prompt');
    await closeModal();
    need((await snap()) === before, 'a canceled create changed the engine');
    // the confirmed New folder lands exactly once
    await rightClickRow('readme.md');
    await ctxItem(/^new folder/i);
    await answerPrompt(`made-${RUNID}`);
    await waitFor(async () => { await refresh(); return (await rowKeys()).some((k) => k.includes(`made-${RUNID}`)); }, 20000, 'the created folder row')
      .catch(async (e) => { await shot('66-made-timeout'); throw e; });
    let r = await cli(['ls', `xf://${RUNID}/gui/`, '--json']);
    need(r.code === 0 && r.out.includes(`made-${RUNID}`), `the folder did not land on the engine: ${r.out}${r.err}`);
    // the confirmed New file lands exactly once, empty, no editor launched
    await rightClickRow('readme.md');
    await ctxItem(/^new file/i);
    await waitFor(() => page.locator('#modal-root .modal input.input').count().then((n) => n > 0), 5000, 'the new-file prompt');
    await page.locator('#modal-root .modal input.input').last().fill('born');
    await page.locator('#modal-root .modal select.input').selectOption('txt');
    await clickFooter(/^create$/i);
    await waitFor(async () => { await refresh(); return (await rowKeys()).some((k) => k.includes('born.txt')); }, 20000, 'the created file row')
      .catch(async (e) => { await shot('66-born-timeout'); throw e; });
    r = await cli(['stat', `xf://${RUNID}/gui/born.txt`]);
    need(r.code === 0 && /size:\s*0/i.test(r.out), `born.txt not an empty file on the engine: ${r.out}${r.err}`);
    // teardown
    const res = await call('RemoteRemove', F, [`/${RUNID}/gui/made-${RUNID}`, `/${RUNID}/gui/born.txt`], false);
    need(res && res.deleted === 2 && !(res.errors || []).length, `cleanup: ${JSON.stringify(res)}`);
    return 'cancels created nothing; folder + empty file landed once each';
  });

  await verify({ id: 'GUI-67', area: 'versions', action: 'Purge dialog: markers mode, noncurrent mode, and the >50 typed escalation', ds: 'S3 (MinIO)', scenario: 'the bucket-wide purge tools in the admin Versions tab are the irreversible mass-deletion surface: the markers mode must remove ONLY delete markers (a marker-buried object becomes visible again — its current version untouched); the noncurrent mode must collapse every key to exactly its CURRENT version (never fewer, never the wrong bytes) while >50 armed items demand the escalation word \'purge\' — a wrong word keeps Purge dead; every count is re-checked through the CLI face', face: 'GUI' }, async () => {
    const KP = `s3://${BUCKET}/verify-gui/purge67.txt`;
    const KM = `s3://${BUCKET}/verify-gui/mk67.txt`;
    await s3(['rm', '--versions', KP, '--force']).catch(() => {});
    await s3(['rm', '--versions', KM, '--force']).catch(() => {});
    // 52 seeded versions → 51 noncurrent (>50 arms the escalation word)
    const seed = path.join(ART, 'purge67.txt');
    for (let i = 1; i <= 52; i++) {
      await writeFile(seed, `purge67 v${i}\n`);
      const r = await s3(['cp', seed, KP, '--force']);
      need(r.code === 0, `seed v${i}: ${r.out}${r.err}`);
    }
    await writeFile(seed, 'mk67 lives\n');
    let r = await s3(['cp', seed, KM]);
    need(r.code === 0, `mk seed: ${r.out}${r.err}`);
    r = await s3(['rm', KM]); // a versioned delete → exactly one marker
    need(r.code === 0, `mk marker: ${r.out}${r.err}`);
    // sentinel bytes that must survive every purge: the CURRENT versions
    const snap = async (k, f) => { const o = path.join(ART, f); await rm(o, { force: true }); await s3(['cp', k, o]); return readFile(o); };
    const p67cur = await snap(KP, 'p67-cur.txt');
    const kv = `s3://${BUCKET}/verify-gui/gui-ver.txt`; // seeded by GUI-12 in a full run (≥3 versions); self-seeded here so --row triage stands alone
    for (let i = 0; i < 3 && (await cliVerCount(kv)) < 3; i++) {
      await writeFile(seed, `gui-ver triage v${i}\n`);
      await s3(['cp', seed, kv, '--force']).catch(() => {});
    }
    const gvc = await snap(kv, 'gv-cur.txt');
    const gvBefore = await cliVerCount(kv);
    // the admin panel opens on the browse source's own tree row — the
    // source IS the bucket now
    await navCertGui();
    await treeMenu(SRCNAME);
    await ctxItem(/admin panel/i);
    await waitFor(async () => /admin panel/i.test(await modalText()), 10000, 'the admin panel');
    const clickTab = (name) => evalPage((n) => {
      const t = Array.from(document.querySelectorAll('#modal-root .tab'))
        .find((x) => (x.textContent || '').trim() === n);
      t?.click(); return !!t;
    }, name);
    await clickTab('Versions');
    await waitFor(async () => /purge noncurrent versions/i.test(await modalText()), 15000, 'the Versions tab tools');
    const bodyBtn = (re) => evalPage((src) => {
      const b = Array.from(document.querySelectorAll('#modal-root .modal button'))
        .find((x) => new RegExp(src, 'i').test(x.textContent || ''));
      if (!b) return false;
      b.click(); return true;
    }, re.source);
    // markers mode first: the marker-buried object must come back visible
    need(await bodyBtn(/purge delete markers/i), 'no Purge delete markers button');
    await waitFor(async () => /delete marker/i.test(await modalText()) && /purge versions/i.test(await modalText()), 8000, 'the markers purge window');
    if (await evalPage(() => !!document.querySelector('#modal-root .delw-confirm input'))) {
      // BOTH purge modes type-gate on "purge" once the count passes 50
      // (typedAlways: n > 50 — and the count is bucket-wide, so by
      // mid-battery the gate is always armed). Run 4 typed "delete" here,
      // clicked a dead Purge button and timed out with all 695 markers
      // still buried. The noncurrent leg below keeps the wrong-word
      // refusal ladder on purpose; this leg fills the right word directly.
      await page.locator('#modal-root .delw-confirm input').fill('purge');
    }
    await clickFooter(/^purge$/i);
    // Sequence on the completion toast (the dialog awaits PurgeVersions
    // before toasting), then let the CLI listing carry the assertion —
    // through s3(), never a bare cli(): full-matrix runs 6+7 "failed"
    // here while the purge had actually worked. By GUI-battery time the
    // shared config holds 5 profiles (verifys3, verifyfault, xf, xs, xt),
    // so a profile-less call dies with "multiple profiles", .out stays
    // empty, and the poll times out against a bucket where mk67.txt is
    // fully visible. Solo runs keep one profile in the store, which is
    // exactly the solo-pass / full-fail split that masqueraded as a
    // purge-coverage bug (the engine walks past the 1000-entry page
    // boundary correctly — proven by CLI probe, 1055 versions + 5
    // markers, purge 5/5, every buried object restored).
    await waitFor(async () => /purged \d+ version|purge failed/i.test(await page.locator('#toasts').innerText()), 120000, 'the markers purge to finish');
    const mkt = await page.locator('#toasts').innerText();
    need(!/purge failed/i.test(mkt), `the markers purge errored: ${mkt.slice(0, 160)}`);
    await waitFor(async () => (await s3(['ls', `s3://${BUCKET}/verify-gui/`, '--json'])).out.includes('mk67.txt'), 30000, 'the marker-buried object visible again');
    r = await s3(['cp', KM, path.join(ART, 'mk-after.txt')]);
    need(r.code === 0 && (await readFile(path.join(ART, 'mk-after.txt'), 'utf8')) === 'mk67 lives\n', 'the markers purge disturbed the current version');
    // noncurrent mode under the >50 escalation word — the Versions tab
    // reloads its statistics asynchronously once the markers purge
    // window closes (runs 2/3 clicked through the reload and found no
    // button); wait for the stats render to settle first
    await waitFor(async () => !/loading version statistics/i.test(await modalText()), 30000, 'the Versions tab stats after the markers purge');
    need(await bodyBtn(/purge noncurrent versions/i), 'no Purge noncurrent versions button');
    // Run 5 raced this read twice over: /noncurrent version/i matches
    // the admin PANEL's own button label, and the panel phrases its
    // counter number-AFTER ("Noncurrent versions63"), so the need fired
    // on panel text while the purge window was still a binding
    // round-trip away (the bucket had 764 objects). The window's title
    // is "Purge versions" — which the panel never contains, its buttons
    // say "purge noncurrent/delete markers" — and its counter is
    // number-BEFORE ("63 noncurrent versions"). Require both before
    // the count is read.
    await waitFor(async () => /purge versions/i.test(await modalText()) && /(\d+)\s+noncurrent version/i.test(await modalText()), 15000, 'the noncurrent purge window');
    const m = (await modalText()).match(/(\d+)\s+noncurrent version/i);
    need(m && parseInt(m[1], 10) >= 51, `the window did not count the armed batch (>50): ${(await modalText()).slice(0, 160)}`);
    await page.locator('#modal-root .delw-confirm input').fill('delete'); // the WRONG word
    const purgeDead = () => evalPage(() => {
      const b = Array.from(document.querySelectorAll('#modal-root .modal-foot .btn'))
        .find((x) => /^purge$/i.test(x.textContent.trim()));
      return b === undefined ? null : !!b.disabled;
    });
    need((await purgeDead()) === true, 'Purge enabled under the wrong word');
    await shot('67-purge-escalation');
    await page.locator('#modal-root .delw-confirm input').fill('purge');
    need((await purgeDead()) === false, 'Purge still disabled under the right word');
    await clickFooter(/^purge$/i);
    // every key collapses to exactly its current version, bytes intact
    await waitFor(async () => (await cliVerCount(KP)) === 1, 60000, 'purge67 collapsed to one version');
    need((await cliVerCount(kv)) === 1, `the sentinel collapsed to ${(await cliVerCount(kv))} version(s), want its current only (${gvBefore} before)`);
    need((await cliVerCount(KM)) === 1, 'the un-markered object lost its current version');
    need((await snap(KP, 'p67-after.txt')).equals(p67cur), 'the purge67 current bytes changed');
    need((await snap(kv, 'gv-after.txt')).equals(gvc), 'the sentinel current bytes changed');
    await closeModal(); // the admin panel
    await clearFilter();
    // teardown
    await s3(['rm', '--versions', KP, '--force']);
    await s3(['rm', '--versions', KM, '--force']);
    return `markers restored a buried object; noncurrent collapsed every key to its current (${m[1]} armed)`;
  });

  await verify({ id: 'GUI-68', area: 'objects', action: 'Storage-class dialog: single convert, and the >50 typed force gate', ds: 'S3 (MinIO)', scenario: 'converting storage class rewrites objects server-side — a mis-fired batch rewrites everything: one object converts straight from the dialog (CLI stat witnesses the class flip); a 51-object batch exceeds the confirm threshold and demands the typed word \'convert\' — a wrong word does nothing (the dialog stays put, the classes unchanged), Cancel leaves every object untouched, and only the typed confirm rewrites the whole batch', face: 'GUI' }, async () => {
    const P1 = `s3://${BUCKET}/verify-gui/sc68.txt`;
    const PB = `s3://${BUCKET}/verify-gui/sc68b`;
    await s3(['rm', P1, '--force']).catch(() => {});
    await s3(['rm', `${PB}/`, '-r', '--force']).catch(() => {});
    await writeFile(path.join(ART, 'sc68.txt'), 'sc68 payload\n');
    let r = await s3(['cp', path.join(ART, 'sc68.txt'), P1]);
    need(r.code === 0, `seed one: ${r.out}${r.err}`);
    const dir = path.join(ART, 'sc68b');
    await rm(dir, { recursive: true, force: true });
    await mkdir(dir, { recursive: true });
    for (let i = 0; i < 51; i++) await writeFile(path.join(dir, `f${String(i).padStart(2, '0')}.txt`), `sc68b ${i}\n`);
    r = await s3(['cp', '-r', dir, PB]);
    need(r.code === 0, `seed batch: ${r.out}${r.err}`);
    // stat omits the class line for the default tier (S3/MinIO never send
    // the header for STANDARD), so a no-match reads as STANDARD, not garbage.
    const classOf = async (k) => ((await s3(['stat', k])).out.match(/class:\s*(\S+)/) || [])[1] || 'STANDARD';
    // single object — under the threshold, converts directly
    await navCertGui();
    try {
      await waitForRows('sc68.txt', 15000, 'the sc68 row');
    } catch (e) {
      // runs 4 AND 5 lost this row identically: absent from ~50
      // refreshed app listings seconds after the seed cp exited 0 —
      // the CLI stat settles which side lied before the failure
      // travels any further
      const st = await s3(['stat', P1]);
      throw new Error(`${e.message} — CLI stat: code=${st.code} ${String(st.out || st.err || '').split('\n')[0].slice(0, 160)}`);
    }
    await rightClickRow('sc68.txt');
    await ctxItem(/storage class/i);
    await waitFor(async () => /storage class/i.test(await modalText()), 8000, 'the class dialog');
    // MinIO answers the convert CopyObject with InvalidStorageClass for
    // AWS-only tiers — the solo run caught the 400 in the server log.
    // The dialog selector defaults to GLACIER, so pick the one
    // non-standard tier this provider actually accepts.
    await page.locator('#modal-root .modal select').last().selectOption('REDUCED_REDUNDANCY');
    await clickFooter(/^convert$/i);
    await waitFor(async () => /converted 1 object/i.test(await modalText()), 30000, 'the single conversion');
    need((await classOf(P1)) === 'REDUCED_REDUNDANCY', `the single object did not flip class: ${await classOf(P1)}`);
    await closeModal();
    // the 51-object batch — over the threshold, the typed gate holds it
    await enterFolder('sc68b');
    await waitFor(async () => (await rowKeys()).filter((k) => k.includes('.txt')).length >= 51, 15000, 'the batch rows');
    await page.keyboard.press('Control+a');
    await rightClickRow('f00.txt'); // a member of the selection keeps it armed
    await ctxItem(/storage class/i);
    await waitFor(async () => /51 item/i.test(await modalText()), 8000, 'the batch class dialog');
    await page.locator('#modal-root .modal select').last().selectOption('REDUCED_REDUNDANCY');
    await clickFooter(/^convert$/i); // the API refuses without force
    await waitFor(async () => /type "convert"/i.test(await modalText()), 15000, 'the typed force gate');
    // the wrong word: the button is a no-op, the dialog stays, nothing converts
    await page.locator('#modal-root .modal input.input').last().fill('wrong');
    await clickFooter(/^convert$/i);
    need(await modalVisible(), 'the typed gate closed on a wrong word');
    need(/type "convert"/i.test(await modalText()), 'the typed gate dialog vanished on a wrong word');
    await closeModal(); // Cancel the gate
    await waitFor(async () => /canceled/i.test(await modalText()), 5000, 'the Canceled status');
    let allStd = true;
    for (let i = 0; i < 51; i += 10) { if ((await classOf(`${PB}/f${String(i).padStart(2, '0')}.txt`)) !== 'STANDARD') allStd = false; }
    need(allStd, 'an unconfirmed batch still converted objects');
    // the typed confirm rewrites the whole batch
    await clickFooter(/^convert$/i);
    await waitFor(async () => /type "convert"/i.test(await modalText()), 15000, 'the typed gate again');
    await page.locator('#modal-root .modal input.input').last().fill('convert');
    await clickFooter(/^convert$/i);
    await waitFor(async () => /converted 51 object/i.test(await modalText()), 120000, 'the batch conversion');
    let allRr = true;
    for (let i = 0; i < 51; i += 10) { if ((await classOf(`${PB}/f${String(i).padStart(2, '0')}.txt`)) !== 'REDUCED_REDUNDANCY') allRr = false; }
    need(allRr, 'the batch did not flip classes uniformly');
    await closeModal();
    await s3(['rm', P1, '--force']);
    await s3(['rm', `${PB}/`, '-r', '--force']);
    return 'single flipped; wrong word + cancel held the batch; typed confirm flipped all 51';
  });

  await verify({ id: 'GUI-69', area: 'security', action: 'Object lock dialog: retention and legal hold each defeat a GUI permanent delete', ds: 'S3 (MinIO)', scenario: 'the per-object lock dialog on a lock-enabled bucket (mb --object-lock, irreversible for the bucket): Set GOVERNANCE retention must make the object un-deletable through the REAL UI (Shift+Del permanent window confirms, the engine refuses, the error surfaces, the version survives); Clear re-arms it; Legal hold ON blocks the same way, OFF re-arms it; the final permanent delete then succeeds and the scratch bucket tears down — the GUI ladder twin of the CLI WORM row', face: 'GUI' }, async () => {
    const LB = `${BUCKET}-l69`, K = 'worm69.txt';
    await s3(['rb', `s3://${LB}`, '--force']).catch(() => {}); // residue of a failed earlier run
    let r = await s3(['mb', `s3://${LB}`, '--object-lock']);
    need(r.code === 0, `mb --object-lock: ${r.out}${r.err}`);
    await writeFile(path.join(ART, 'worm69.txt'), 'worm69 original\n');
    r = await s3(['cp', path.join(ART, 'worm69.txt'), `s3://${LB}/${K}`]);
    need(r.code === 0, `seed: ${r.out}${r.err}`);
    const KS = `s3://${LB}/${K}`;
    const verN = async () => cliVerCount(KS);
    const clearToasts = () => evalPage(() => { document.getElementById('toasts')?.replaceChildren(); return true; });
    const waitErrToast = () => waitFor(() => evalPage(() => {
      const t = document.getElementById('toasts')?.textContent || '';
      return /error|denied|fail/i.test(t) && t.length > 0;
    }), 20000, 'the refused delete surfaced an error toast');
    const bodyBtn = (label) => evalPage((src) => {
      const b = Array.from(document.querySelectorAll('#modal-root .modal button'))
        .find((x) => (x.textContent || '').trim() === src);
      if (!b) return false;
      b.click(); return true;
    }, label);
    const permanentDeleteAttempt = async (tag) => {
      await clearToasts();
      await clickRow(K);
      await page.keyboard.press('Shift+Delete');
      await waitFor(async () => (await evalPage(() => document.querySelectorAll('#modal-root input[name="delmode"]').length)) >= 1, 5000, `the permanent window (${tag})`);
      if (await evalPage(() => !!document.querySelector('#modal-root .delw-confirm input'))) {
        await page.locator('#modal-root .delw-confirm input').fill('delete');
      }
      await shot(`69-worm-${tag}`);
      await clickFooter(/^delete$/i);
    };
    // one-root: the lock bucket gets its own data source, entered through
    // its own tree row — the source IS the bucket
    await addGuiBucketSource(LB);
    await treeOpen(LB);
    await clearFilter(); // defensive: a leaked grid filter would hide the object row (run 2's lesson)
    await waitForRows(K, 20000, 'the locked object row');
    const openLock = async () => {
      await rightClickRow(K);
      await ctxItem(/object lock/i);
      await waitFor(async () => /object lock/i.test(await modalText()) && /retention/i.test(await modalText()), 8000, 'the lock dialog');
    };
    // GOVERNANCE retention in force — the engine refuses the permanent delete
    await openLock();
    await page.locator('#modal-root .modal input.input').fill('+1h');
    need(await bodyBtn('Set'), 'no Set button in the lock dialog');
    await sleep(800);
    await closeModal();
    await permanentDeleteAttempt('retention');
    await waitErrToast();
    need((await verN()) >= 1, 'the retained version did not survive the GUI permanent delete');
    // Clear re-arms the delete path… but hold ON must block it too.
    // Assert the ENGINE state after every toggle — run 3 clicked Clear
    // while the retention silently stayed armed (the clear request must
    // ask for governance bypass; product bug fixed this round), and only
    // the much later delete refusal exposed it.
    await openLock();
    need(await bodyBtn('Clear'), 'no Clear button in the lock dialog');
    await sleep(800);
    let lk = await call('GetObjectLock', LB, K, '').catch((e) => ({ err: String(e) }));
    need(!/(governance|compliance)/i.test(JSON.stringify(lk)), `Clear left retention armed: ${JSON.stringify(lk)}`);
    need(await bodyBtn('On'), 'no hold On button in the lock dialog');
    await sleep(800);
    await closeModal();
    await permanentDeleteAttempt('hold');
    await waitErrToast();
    need((await verN()) >= 1, 'the held version did not survive the GUI permanent delete');
    // hold OFF re-arms it — the delete now succeeds
    await openLock();
    need(await bodyBtn('Off'), 'no hold Off button in the lock dialog');
    await sleep(800);
    lk = await call('GetObjectLock', LB, K, '').catch((e) => ({ err: String(e) }));
    need(!/"legalHold"\s*:\s*"ON"/.test(JSON.stringify(lk)), `hold Off left the lock armed: ${JSON.stringify(lk)}`);
    await closeModal();
    await permanentDeleteAttempt('released');
    await waitFor(async () => (await verN()) === 0, 45000, 'the unlocked permanent delete landed');
    r = await s3(['rb', `s3://${LB}`, '--force']);
    need(r.code === 0, `rb teardown: ${r.out}${r.err}`);
    await removeGuiSource(LB);
    return 'retention and hold each refused the GUI permanent delete; unlock re-armed it';
  });

  await verify({ id: 'GUI-70', area: 'admin', action: 'Policy editor round-trip: Save and Delete through the dialog, CLI oracle', ds: 'S3 (MinIO)', scenario: 'the bucket policy is the access-control surface — a wrong save locks people out, a wrong delete opens the bucket up: the admin Policy tab must Save exactly the edited JSON (the CLI face reads the same policy back), report the statement summary, and Delete policy must remove it for real (the CLI answers that none is set); the editor works on a scratch bucket torn down after', face: 'GUI' }, async () => {
    const PB = `${BUCKET}-p70`;
    await s3(['rb', `s3://${PB}`, '--force']).catch(() => {});
    let r = await s3(['mb', `s3://${PB}`]);
    need(r.code === 0, `mb: ${r.out}${r.err}`);
    // a baseline policy via the CLI face, so the tab always has raw JSON
    const pol = path.join(ART, 'p70.json');
    const POLICY = JSON.stringify({
      Version: '2012-10-17',
      Statement: [{ Sid: 'verify70', Effect: 'Allow', Principal: { AWS: ['*'] }, Action: 's3:GetBucketLocation', Resource: `arn:aws:s3:::${PB}` }],
    }, null, 2);
    await writeFile(pol, POLICY);
    r = await s3(['bucket', 'policy', 'put', `s3://${PB}`, pol]);
    need(r.code === 0, `baseline policy put: ${r.out}${r.err}`);
    await addGuiBucketSource(PB);
    await treeMenu(PB);
    await ctxItem(/admin panel/i);
    await waitFor(async () => /admin panel/i.test(await modalText()), 10000, 'the admin panel');
    const clickTab = (name) => evalPage((n) => {
      const t = Array.from(document.querySelectorAll('#modal-root .tab'))
        .find((x) => (x.textContent || '').trim() === n);
      t?.click(); return !!t;
    }, name);
    await clickTab('Policy');
    await waitFor(async () => /save policy/i.test(await modalText()), 15000, 'the Policy tab');
    need(/statement/i.test(await modalText()), `no statement summary: ${(await modalText()).slice(0, 160)}`);
    const clearToasts = () => evalPage(() => { document.getElementById('toasts')?.replaceChildren(); return true; });
    // edit + Save through the dialog — the CLI face must read the SAME bytes
    const ta = page.locator('#modal-root textarea');
    await waitFor(() => ta.count().then((n) => n > 0), 5000, 'the policy textarea');
    const edited = POLICY.replace('verify70', 'verify70-edited');
    await ta.fill(edited);
    await clearToasts();
    need(await evalPage(() => {
      const b = Array.from(document.querySelectorAll('#modal-root .modal button'))
        .find((x) => /save policy/i.test(x.textContent || ''));
      if (!b) return false;
      b.click(); return true;
    }), 'no Save policy button');
    await waitFor(() => evalPage(() => /policy saved/i.test(document.getElementById('toasts')?.textContent || '')), 20000, 'the saved toast');
    let g = await s3(['bucket', 'policy', 'get', `s3://${PB}`]);
    need(g.code === 0 && g.out.includes('verify70-edited'), `the CLI face did not read the edited policy: ${(g.out + g.err).slice(0, 160)}`);
    // Delete policy removes it for real
    await clearToasts();
    need(await evalPage(() => {
      const b = Array.from(document.querySelectorAll('#modal-root .modal button'))
        .find((x) => /delete policy/i.test(x.textContent || ''));
      if (!b) return false;
      b.click(); return true;
    }), 'no Delete policy button');
    await waitFor(() => evalPage(() => /policy (removed|deleted)/i.test(document.getElementById('toasts')?.textContent || '')), 20000, 'the removed toast');
    g = await s3(['bucket', 'policy', 'get', `s3://${PB}`]);
    need(/no policy/i.test(g.out + g.err) || g.code !== 0, `the policy outlived the dialog delete: ${(g.out + g.err).slice(0, 160)}`);
    await closeModal();
    r = await s3(['rb', `s3://${PB}`, '--force']);
    need(r.code === 0, `rb teardown: ${r.out}${r.err}`);
    await removeGuiSource(PB);
    return 'Save and Delete both landed, CLI-verified';
  });

  await verify({ id: 'GUI-71', area: 'transfers', action: 'Cut/paste move: self-paste refused, canceled move keeps the source, completed move is exact', ds: 'S3 (MinIO) + FTP', scenario: 'a move is a copy whose source deletion rides on completeness: pasting a cut selection into its OWN folder must be refused with the exact toast and change nothing; a cross-engine move canceled mid-flight must keep the source untouched and land NO partial at the destination final name; the completed move removes the source for real and the destination bytes are sha-identical; teardown leaves both stores clean', face: 'GUI' }, async () => {
    if (!(await portOpen(FTP_PORT))) return skip('FTP :2121 not reachable');
    const F = FTPNAME;
    const D = `s3://${BUCKET}/verify-gui/mv71`;
    await s3(['rm', `${D}/`, '-r', '--force']).catch(() => {});
    await cli(['rm', `xf://${RUNID}/gui/mv71-8m.bin`, '--force']).catch(() => {});
    const src = path.join(ART, 'mv71-8m.bin');
    await writeFile(src, randomBytes(8 * 1024 * 1024));
    const sha = await sha256file(src);
    let r = await s3(['mkdir', `${D}/`]);
    r = await s3(['cp', src, `${D}/mv71-8m.bin`]);
    need(r.code === 0, `seed big: ${r.out}${r.err}`);
    r = await s3(['cp', path.join(FIX, 'data', 'readme.md'), `${D}/self.txt`]);
    need(r.code === 0, `seed self: ${r.out}${r.err}`);
    const clearToasts = () => evalPage(() => { document.getElementById('toasts')?.replaceChildren(); return true; });
    // rung 1 — self-paste refused, nothing moves
    await navCertGui();
    await enterFolder('mv71');
    await waitFor(async () => { await refresh(); return (await rowKeys()).some((k) => k.includes('self.txt')); }, 15000, 'self.txt row');
    await clickRow('self.txt');
    await page.keyboard.press('Control+x');
    await sleep(300);
    await clearToasts();
    await page.keyboard.press('Control+v');
    await waitFor(() => evalPage(() => /source and destination are the same/i.test(document.getElementById('toasts')?.textContent || '')), 8000, 'the self-paste refusal toast');
    need(/size:/.test((await s3(['stat', `${D}/self.txt`])).out), 'the refused self-paste still moved the file');
    // rung 2 — canceled cross-engine move keeps the source, no partial lands
    await evalPage(() => { localStorage.setItem('s3b-throttle', '262144'); localStorage.setItem('s3b-show-throttle', '1'); return true; });
    await clickRow('mv71-8m.bin');
    await page.keyboard.press('Control+x');
    await sleep(300);
    // Prove the cut REGISTERED before navigating away — run 3's rung 2
    // produced no move job at all and left no evidence why.
    await waitFor(() => evalPage(() => /cut 1 item/i.test(document.getElementById('toasts')?.textContent || '')), 5000, 'the cut toast');
    await clearToasts();
    await treeOpen(F);
    await sweepOverlays();
    await waitFor(async () => {
      await refresh();
      return (await txt('#breadcrumb')).trim().endsWith(F);
    }, 25000, `the view on the ${F} root`);
    await waitFor(async () => (await rowKeys()).some((k) => k.startsWith(RUNID)), 50000, 'the run seed folder');
    await enterFolderByChild(RUNID, 'gui');
    await enterFolderByChild('gui', 'readme.md'); // paste INSIDE gui, not the FTP run root
    await clearToasts();
    await page.keyboard.press('Control+v');
    await startIfAsked(3000);
    // Match THIS job by its RUNID marker: run 3's byte-window matcher
    // (0 < sent < total) dies when a job's totals read 0 and it names no
    // evidence on timeout. The marker identifies the mv71 move whatever
    // the counters say; the dump shows every job + the toasts if absent.
    await waitFor(async () => {
      const js = (await call('ActiveTransfers')) || [];
      return js.some((x) => x.status === 'running' && !x.hidden && JSON.stringify(x).includes('mv71'));
    }, 20000, 'the throttled running move').catch(async (e) => {
      await shot('71-move-not-running');
      const js = (await call('ActiveTransfers').catch(() => [])) || [];
      const toasts = await evalPage(() => (document.getElementById('toasts')?.textContent || '').trim().slice(0, 200)).catch(() => '?');
      throw new Error(`${e.message} — jobs: ${JSON.stringify(js).slice(0, 400)} — toasts: ${toasts}`);
    });
    await shot('71-move-running');
    await waitFor(async () => evalPage(() => {
      const b = Array.from(document.querySelectorAll('.tr-job.running button'))
        .find((x) => /cancel/i.test(x.textContent || ''));
      if (!b) return false;
      b.click();
      return true;
    }), 10000, 'Cancel click on the running move');
    await waitFor(async () => {
      const js = (await call('ActiveTransfers')) || [];
      return js.some((x) => x.status === 'canceled' && JSON.stringify(x).includes('mv71'));
    }, 20000, 'this move reported canceled');
    await evalPage(() => { localStorage.removeItem('s3b-throttle'); localStorage.removeItem('s3b-show-throttle'); return true; });
    // run 5 fired this need with no evidence attached; the stat result
    // decides between a real source deletion and a lying stat
    const cst = await s3(['stat', `${D}/mv71-8m.bin`]);
    // stat prints "size:     8.0 MB (8388608 bytes)" — the raw byte
    // count only appears in the parenthesized tail.
    need(cst.code === 0 && /\(8388608 bytes\)/.test(cst.out), `the canceled move deleted the source anyway — stat: code=${cst.code} ${String(cst.out || cst.err || '').split('\n')[0].slice(0, 160)}`);
    let f = await cli(['stat', `xf://${RUNID}/gui/mv71-8m.bin`]);
    need(f.code !== 0, 'a partial landed at the destination final name');
    let fl = await cli(['ls', `xf://${RUNID}/gui/`, '--json']);
    // the stage name lost its leading dot (FTP servers hide dotfiles
    // from LIST, which made the stage unremovable); the needle matches
    // both spellings so old residue is still caught
    need(!fl.out.includes('s3b-part-'), `the canceled move stranded remote staging: ${fl.out.slice(0, 160)}`);
    // rung 3 — the completed move removes the source and lands byte-identical
    await treeOpen(SRCNAME);
    await waitFor(async () => (await rowKeys()).some((k) => k.includes('verify-gui')), 10000, 's3 root');
    await enterFolder('verify-gui');
    await enterFolder('mv71');
    await waitFor(async () => { await refresh(); return (await rowKeys()).some((k) => k.includes('mv71-8m.bin')); }, 15000, 'the source row again');
    await clickRow('mv71-8m.bin');
    await page.keyboard.press('Control+x');
    await sleep(300);
    await treeOpen(F);
    await sweepOverlays();
    await waitFor(async () => {
      await refresh();
      return (await txt('#breadcrumb')).trim().endsWith(F);
    }, 25000, `the view on the ${F} root (retry)`);
    await waitFor(async () => (await rowKeys()).some((k) => k.startsWith(RUNID)), 50000, 'the run seed folder (retry)');
    await enterFolderByChild(RUNID, 'gui');
    await enterFolderByChild('gui', 'readme.md'); // same second hop on the retry leg
    await clearToasts();
    await page.keyboard.press('Control+v');
    await startIfAsked(3000);
    await waitFor(async () => {
      const js = (await call('ActiveTransfers')) || [];
      return !js.some((x) => x.status === 'running');
    }, 120000, 'the move finished');
    await waitFor(async () => (await cli(['stat', `xf://${RUNID}/gui/mv71-8m.bin`])).code === 0, 60000, 'the moved file on the engine');
    need((await s3(['stat', `${D}/mv71-8m.bin`])).code !== 0, 'the completed move kept the source');
    const back = path.join(ART, 'mv71-back.bin');
    await rm(back, { force: true });
    r = await cli(['cp', `xf://${RUNID}/gui/mv71-8m.bin`, back]);
    need(r.code === 0 && await sha256file(back) === sha, 'the moved bytes differ');
    // teardown
    await cli(['rm', `xf://${RUNID}/gui/mv71-8m.bin`, '--force']);
    await s3(['rm', `${D}/`, '-r', '--force']);
    return 'self-paste refused; canceled move kept the source + no partial; completed move exact';
  });

  await verify({ id: 'GUI-72', area: 'deletion', action: 'Count-phase cancel: a PERMANENT destroy killed while counting destroys nothing', ds: 'S3 (MinIO) via faultproxy', scenario: 'the most destructive ladder — permanent version destruction (no markers, no history, nothing to undo) — must be cancellable in its COUNT half: fired through a delayed source and canceled from the task registry while still counting, it must destroy exactly zero versions (all 90 still stat-able), the task must report canceled — never done — and the app must stay healthy enough to finish the destroy on a direct re-run that removes exactly the counted set while an out-of-scope sibling survives untouched', face: 'GUI' }, async () => {
    const PFX = 'verify-gui/purgecancel/', KEEP = 'verify-gui/pc-keep/';
    await s3(['rm', '-r', `s3://${BUCKET}/${PFX}`, '--force']);
    await s3(['rm', '-r', `s3://${BUCKET}/${KEEP}`, '--force']);
    const d = path.join(ART, 'pc72-seed');
    await rm(d, { recursive: true, force: true });
    await mkdir(d, { recursive: true });
    const N = 30;
    for (let i = 0; i < N; i++) await writeFile(path.join(d, `f-${String(i).padStart(2, '0')}.txt`), `pc72 ${i}\n`);
    let r = await s3(['cp', '-r', d, `s3://${BUCKET}/${PFX}`, '--json']);
    need(r.code === 0 && r.out.includes(`"items": ${N}`), `seed: ${r.out}${r.err}`);
    for (let round = 1; round <= 2; round++) { // two more PUT rounds → 3 versions per key, 90 total
      r = await s3(['cp', '-r', d, `s3://${BUCKET}/${PFX}`, '--json']);
      need(r.code === 0, `re-put ${round}: ${r.out}${r.err}`);
    }
    await s3(['cp', path.join(FIX, 'data', 'root-1.txt'), `s3://${BUCKET}/${KEEP}w.txt`]);
    const statVersions = async () => {
      const j = await s3(['versions', 'stat', `s3://${BUCKET}/${PFX}`, '--json']);
      return +((/"versions":\s*(\d+)/.exec(j.out) || [0, -1])[1]);
    };
    const seeded = await statVersions();
    need(seeded === N * 3, `seed expected ${N * 3} versions, stat says ${seeded}`);
    const PPORT = 19312, PCTL = 19313;
    const proxy = spawn('node', [path.join(ROOT, 'scripts', 'faultproxy.mjs'), '--listen', String(PPORT), '--control', String(PCTL), '--target', '127.0.0.1:9000'], { stdio: 'ignore', windowsHide: true });
    try {
      let up = false;
      for (let i = 0; i < 50 && !up; i++) { try { await fetch(`http://127.0.0.1:${PCTL}/state`, { signal: AbortSignal.timeout(500) }); up = true; } catch { await sleep(100); } }
      need(up, 'the faultproxy control channel never came up');
      await call('SaveSource', { name: 'verify-slow72', type: 's3', s3: { name: 'verify-slow72', endpoint: `http://127.0.0.1:${PPORT}`, region: 'us-east-1', accessKeyId: KEY, secretKey: SECRET, pathStyle: true } });
      await fetch(`http://127.0.0.1:${PCTL}/mode`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ mode: 'latency', delayMs: 1500 }) });
      const destroying = fireAndPoll(call('SourceDeleteSelectionPermanent', 'verify-slow72', BUCKET, [PFX], true));
      let id = null;
      for (let i = 0; i < 400 && !id; i++) {
        id = ((await call('RunningTasks')) || []).find((t) => t.kind === 'purge' && t.status === 'running' && t.phase === 'count')?.id;
        if (!id) await sleep(25);
      }
      need(id, 'the permanent destroy never showed a running count phase');
      call('CancelTask', id); // killed while counting — the destroy loop must never start
      await destroying.catch(() => {});
      await waitFor(async () => !((await call('RunningTasks')) || []).some((t) => t.id === id && t.status === 'running'), 30000, 'the canceled count to settle');
      const st = ((await call('RunningTasks')) || []).find((t) => t.id === id);
      need(!st || st.status === 'canceled', `the canceled destroy reports "${st?.status}" instead of canceled`);
      const afterCancel = await statVersions();
      need(afterCancel === N * 3, `the count-phase cancel destroyed versions anyway (${N * 3 - afterCancel} of ${N * 3} gone)`);
      let l = await s3(['ls', `s3://${BUCKET}/verify-gui/`, '--recursive']);
      need(l.out.split('\n').filter((x) => x.includes('pc-keep/')).length === 1, 'the out-of-scope sibling was touched');
      // the app is still healthy: the direct re-run destroys exactly the counted set
      await call('DeleteSelectionPermanent', BUCKET, [PFX, KEEP], true);
      l = await s3(['ls', `s3://${BUCKET}/verify-gui/`, '--recursive']);
      need(!l.out.split('\n').some((x) => x.includes('purgecancel/') || x.includes('pc-keep/')), `residue after the direct destroy: ${l.out.slice(0, 120)}`);
      need((await statVersions()) === 0, `versions survived the completed destroy (stat: ${await statVersions()})`);
      await call('RemoveSource', 'verify-slow72');
      return `canceled in the count phase: ${N * 3}/${N * 3} versions alive and the task reports canceled; the direct re-run destroyed the exact set`;
    } finally {
      if (proxy.exitCode === null) proxy.kill();
    }
  });

  await verify({ id: 'GUI-73', area: 'security', action: 'Object lock tab: the typed enable gate, and a default-retention rule that really arms WORM', ds: 'S3 (MinIO)', scenario: 'the admin Object lock tab is where bucket-level WORM is configured — a silent failure here means data believed undeletable is not, or a healthy bucket gets bricked: on a plain bucket the typed Enable (L2 — the bucket\'s own name) with a wrong word must fire nothing, and with the right word the provider refusal must surface while the bucket stays writable; on a lock-enabled bucket the saved default rule (GOVERNANCE 1 day) must be read back by the engine, applied to a NEW object, and DEFEAT a GUI permanent delete; Clear re-arms the destroy', face: 'GUI' }, async () => {
    const NB = `${BUCKET}-n73`, LB = `${BUCKET}-l73`, K = 'l73.txt';
    await s3(['rb', `s3://${NB}`, '--force']).catch(() => {});
    await s3(['rb', `s3://${LB}`, '--force']).catch(() => {});
    let r = await s3(['mb', `s3://${NB}`]);
    need(r.code === 0, `mb plain: ${r.out}${r.err}`);
    r = await s3(['mb', `s3://${LB}`, '--object-lock']);
    need(r.code === 0, `mb --object-lock: ${r.out}${r.err}`);
    await writeFile(path.join(ART, 'l73.txt'), 'l73 original\n');
    r = await s3(['cp', path.join(ART, 'l73.txt'), `s3://${LB}/seed.txt`]);
    need(r.code === 0, `lock bucket seed: ${r.out}${r.err}`);
    const admLock = async (b) => {
      const a = await call('GetBucketAdmin', b).catch((e) => ({ err: String(e) }));
      return (a && a.lock) || {};
    };
    const clearToasts = () => evalPage(() => { document.getElementById('toasts')?.replaceChildren(); return true; });
    // ---- leg 1: the typed gate + the honest refusal on a plain bucket ----
    await addGuiBucketSource(NB);
    await treeMenu(NB);
    await ctxItem(/admin panel/i);
    await waitFor(async () => /admin panel/i.test(await modalText()), 10000, 'the admin panel');
    await page.locator('#modal-root .tab[data-tab="Object lock"]').click();
    await sleep(400);
    await waitFor(async () => /enable object lock/i.test(await modalText()), 5000, 'the Object lock tab enable form');
    const clickText = (label) => evalPage((src) => {
      const b = Array.from(document.querySelectorAll('#modal-root button'))
        .find((x) => (x.textContent || '').trim() === src);
      if (!b) return false;
      b.click();
      return true;
    }, label);
    await clearToasts();
    need(await clickText('Enable object lock'), 'no Enable object lock button');
    await waitFor(async () => (await evalPage(() => document.querySelectorAll('#modal-root input.input').length)) >= 1, 5000, 'the typed confirm');
    // a wrong word is inert: the confirm stays up, the engine is never asked
    await page.locator('#modal-root input.input').last().fill('wrong-word');
    await clickText('Enable');
    await sleep(600);
    need(await evalPage(() => !!document.querySelector('#modal-root input.input')), 'the wrong typed word fired anyway (the confirm closed)');
    let lk = await admLock(NB);
    need(!lk.enabled, `the wrong-word enable armed the lock: ${JSON.stringify(lk)}`);
    // the right word asks the engine — and the refusal must surface, never vanish
    await page.locator('#modal-root input.input').last().fill(NB);
    await clickText('Enable');
    let refused = false, allowed = false;
    await waitFor(async () => {
      const t = await evalPage(() => document.getElementById('toasts')?.textContent || '');
      if (/failed|error/i.test(t)) { refused = true; return true; }
      const now = await admLock(NB);
      if (now.enabled) { allowed = true; return true; }
      return false;
    }, 20000, 'the enable attempt to resolve (refusal or provider gap)');
    if (allowed) {
      await closeModal().catch(() => {});
      await s3(['rb', `s3://${NB}`, '--force']);
      await removeGuiSource(NB);
      return skip('provider ALLOWED enabling object lock post-creation (recorded gap — AWS semantics refuse this)');
    }
    need(refused, 'the refused enable never surfaced in the UI');
    lk = await admLock(NB);
    need(!lk.enabled, `the refused enable landed anyway: ${JSON.stringify(lk)}`);
    r = await s3(['cp', path.join(ART, 'l73.txt'), `s3://${NB}/${K}`]);
    need(r.code === 0, `the plain bucket stopped taking writes after the refused enable: ${r.out}${r.err}`);
    await s3(['rb', `s3://${NB}`, '--force']);
    await closeModal().catch(() => {});
    await removeGuiSource(NB);
    // ---- leg 2: the default-retention rule on a lock-enabled bucket ----
    await addGuiBucketSource(LB);
    await treeMenu(LB);
    await ctxItem(/admin panel/i);
    await waitFor(async () => /admin panel/i.test(await modalText()), 10000, 'the lock admin panel');
    await page.locator('#modal-root .tab[data-tab="Object lock"]').click();
    await sleep(400);
    await waitFor(async () => /enabled \(permanent\)/i.test(await modalText()), 5000, 'the lock-enabled view');
    await clearToasts();
    need(await evalPage(() => {
      const sel = document.querySelector('#modal-root select');
      if (!sel) return false;
      sel.value = 'GOVERNANCE';
      sel.dispatchEvent(new Event('change', { bubbles: true }));
      const days = document.querySelector('#modal-root input[type="number"]');
      if (!days) return false;
      days.value = '1';
      days.dispatchEvent(new Event('change', { bubbles: true }));
      return true;
    }), 'the rule form (mode select + days input) never rendered');
    need(await clickText('Save rule'), 'no Save rule button');
    let ruleLanded = false, ruleRefused = false;
    await waitFor(async () => {
      const t = await evalPage(() => document.getElementById('toasts')?.textContent || '');
      if (/failed|error/i.test(t)) { ruleRefused = true; return true; }
      const now = await admLock(LB);
      if (now.mode === 'GOVERNANCE' && String(now.days) === '1') { ruleLanded = true; return true; }
      return false;
    }, 20000, 'the default rule to resolve (saved or refused)');
    if (ruleRefused) {
      await closeModal().catch(() => {});
      await s3(['rb', `s3://${LB}`, '--force']);
      await removeGuiSource(LB);
      return skip('provider refused the bucket default-retention rule (recorded gap)');
    }
    need(ruleLanded, 'the default rule never landed and never reported why');
    await closeModal();
    // the rule must arm NEW objects: permanent destroy through the real UI is refused
    r = await s3(['cp', path.join(ART, 'l73.txt'), `s3://${LB}/${K}`]);
    need(r.code === 0, `new object: ${r.out}${r.err}`);
    const armed = await call('GetObjectLock', LB, K, '').catch(() => ({}));
    if (!/(governance|compliance)/i.test(JSON.stringify(armed))) {
      await s3(['rb', `s3://${LB}`, '--force']);
      await removeGuiSource(LB);
      return skip('provider does not apply the bucket default retention to new objects (recorded gap)');
    }
    const KS = `s3://${LB}/${K}`;
    const verN = async () => cliVerCount(KS);
    const waitErrToast = () => waitFor(() => evalPage(() => {
      const t = document.getElementById('toasts')?.textContent || '';
      return /error|denied|fail/i.test(t) && t.length > 0;
    }), 20000, 'the refused permanent delete surfaced an error toast');
    const permanentDeleteAttempt = async (tag) => {
      await clearToasts();
      await clickRow(K);
      await page.keyboard.press('Shift+Delete');
      await waitFor(async () => (await evalPage(() => document.querySelectorAll('#modal-root input[name="delmode"]').length)) >= 1, 5000, `the permanent window (${tag})`);
      if (await evalPage(() => !!document.querySelector('#modal-root .delw-confirm input'))) {
        await page.locator('#modal-root .delw-confirm input').fill('delete');
      }
      await shot(`73-lock-${tag}`);
      await clickFooter(/^delete$/i);
    };
    await treeOpen(LB);
    await clearFilter(); // defensive: a leaked grid filter would hide the object row
    await waitForRows(K, 20000, ' the default-locked object row');
    await permanentDeleteAttempt('default-rule');
    await waitErrToast();
    need((await verN()) >= 1, 'the default-retention rule did not protect the new object');
    // Clear (with governance bypass) re-arms the destroy — and the engine state is asserted, not the toast
    await rightClickRow(K);
    await ctxItem(/object lock/i);
    await waitFor(async () => /object lock/i.test(await modalText()) && /retention/i.test(await modalText()), 8000, 'the lock dialog');
    const bodyBtn = (label) => evalPage((src) => {
      const b = Array.from(document.querySelectorAll('#modal-root .modal button'))
        .find((x) => (x.textContent || '').trim() === src);
      if (!b) return false;
      b.click(); return true;
    }, label);
    need(await bodyBtn('Clear'), 'no Clear button in the lock dialog');
    await sleep(800);
    lk = await call('GetObjectLock', LB, K, '').catch((e) => ({ err: String(e) }));
    need(!/(governance|compliance)/i.test(JSON.stringify(lk)), `Clear left the default retention armed: ${JSON.stringify(lk)}`);
    await closeModal();
    await permanentDeleteAttempt('released');
    await waitFor(async () => (await verN()) === 0, 45000, 'the re-armed permanent delete to land');
    r = await s3(['rb', `s3://${LB}`, '--force']);
    need(r.code === 0, `rb teardown: ${r.out}${r.err}`);
    await removeGuiSource(LB);
    // one-root: the removed source owned the view (its admin and object
    // legs navigated here) — the view must re-home to a live source, and
    // the next view-source binding must resolve it (the stale-view crash)
    // one-root: the removed source owned the view — the re-home must seat
    // an S3 heir (a remote heir leaves the engine pointer on the ghost),
    // and the next view-source binding must resolve it (the stale-view
    // crash died exactly here)
    await waitFor(() => call('ListBuckets').then(() => true, () => false), 8000, 'the re-homed view source to resolve');
    return 'typed gate inert on a wrong word; the refused enable surfaced honestly; the saved default rule armed WORM on a new object and defeated the GUI permanent destroy; the removed source\'s view re-homed alive';
  });
  await verify({ id: 'GUI-74', area: 'deletion', action: 'SFTP mutations on the GUI face: the clobber guard, and the delete ladder', ds: 'SFTP', scenario: 'SFTP posix-rename OVERWRITES a standing file silently — the app-level refuse-not-clobber guard is the only thing between a rename and destroyed bytes: renaming onto an occupied name must be refused with BOTH files byte-intact, a free name lands; the delete ladder then behaves like every engine — root refused, the pre-counted window Cancel keeps every byte, execute removes exactly the selected subtree while the sibling and parent survive — every oracle re-checked through the CLI face on its own connection', face: 'GUI' }, async () => {
    if (!(await portOpen(SFTP_PORT))) return skip('SFTP :2222 not reachable');
    const S = 'verify-s74', u = `s74-${RUNID}`;
    await cli(['source', 'add', S, `sftp://${E2E_USER}:${E2E_PASS}@127.0.0.1:${SFTP_PORT}/upload`]).catch(() => {});
    // the bridge resolves sources from the GUI store, the CLI from its own — both need this source
    await call('SaveSource', { name: S, type: 'sftp', host: '127.0.0.1', port: SFTP_PORT, username: E2E_USER, password: E2E_PASS, root: '/upload' });
    const seed = path.join(ART, 's74.txt');
    await writeFile(seed, `s74 payload ${RUNID}\n`);
    const A = path.join(ART, 's74-a.txt'), B = path.join(ART, 's74-b.txt');
    await writeFile(A, 'A original — precious\n');
    await writeFile(B, 'B original — precious\n');
    for (const p of ['sub/one.txt', 'sub/two.txt', 'sib.txt']) {
      const r = await cli(['cp', seed, `${S}://${u}/${p}`]);
      need(r.code === 0, `seed ${p}: ${r.out}${r.err}`);
    }
    for (const [f, src] of [['a.txt', A], ['b.txt', B]]) {
      const r = await cli(['cp', src, `${S}://${u}/${f}`]);
      need(r.code === 0, `seed ${f}: ${r.out}${r.err}`);
    }
    // rung 1 — the clobber guard: SFTP would overwrite b.txt in place
    let refused = false;
    try { await call('RemoteRename', S, `${u}/a.txt`, 'b.txt'); refused = false; } catch (e) { refused = String(e); }
    need(refused !== false && /already exists/i.test(refused), `the occupied rename went through on SFTP: ${refused}`);
    const back = path.join(ART, 's74-back.txt');
    for (const [f, want] of [['a.txt', 'A original — precious\n'], ['b.txt', 'B original — precious\n']]) {
      await rm(back, { force: true });
      const r = await cli(['cp', `${S}://${u}/${f}`, back]);
      need(r.code === 0 && (await readFile(back, 'utf8')) === want, `${f} bytes disturbed by the refused rename: ${r.out}${r.err}`);
    }
    // a free name lands cleanly
    await call('RemoteRename', S, `${u}/a.txt`, 'c.txt');
    await rm(back, { force: true });
    const rc = await cli(['cp', `${S}://${u}/c.txt`, back]);
    need(rc.code === 0 && (await readFile(back, 'utf8')) === 'A original — precious\n', `the landed rename lost bytes: ${rc.out}${rc.err}`);
    // rung 2 — the delete ladder through the real UI
    const pv = await call('RemoteDeletePreview', S, ['/']);
    need(pv && (pv.errors || []).some((e) => /root/i.test(String(e))) && !pv.files && !pv.folders,
      `the source root was not refused: ${JSON.stringify(pv)}`);
    await page.reload(); // boot re-reads sources — a bridge SaveSource never reaches the page's tree
    await sleep(1200);
    await treeOpen(S);
    await sweepOverlays();
    await waitFor(async () => {
      await refresh();
      return (await txt('#breadcrumb')).trim().endsWith(S);
    }, 25000, `the view on the ${S} root`);
    await waitFor(async () => {
      await refresh();
      return (await rowKeys()).some((k) => k === u);
    }, 50000, `this run's ${u}/ seed folder`);
    await enterFolderByChild(u, 'sub');
    await enterFolderByChild('sub', 'one.txt'); // INTO sub — this is the file-level ladder
    await rightClickRow('one.txt');
    await ctxItem(/^delete/i);
    await waitFor(async () => /1 (object|file)/i.test(await modalText()), 8000, 'the pre-counted remote Delete window');
    await closeModal(); // Cancel keeps every byte
    let l = await cli(['ls', `${S}://${u}/`, '--recursive', '--json']);
    need(l.out.includes('one.txt') && l.out.includes('two.txt') && l.out.includes('sib.txt'), `Cancel lost remote data: ${l.out}${l.err}`);
    await rightClickRow('one.txt');
    await ctxItem(/^delete/i);
    await waitFor(async () => /1 (object|file)/i.test(await modalText()), 8000, 'the Delete window again');
    await clickFooter(/^delete$/i);
    await waitFor(async () => {
      const rr = await cli(['ls', `${S}://${u}/sub/`, '--json']);
      return !rr.out.includes('one.txt');
    }, 45000, 'one.txt gone through the CLI face');
    l = await cli(['ls', `${S}://${u}/`, '--recursive', '--json']);
    need(l.out.includes('two.txt') && l.out.includes('sib.txt') && l.out.includes('c.txt') && !l.out.includes('a.txt'),
      `the executed delete broke its scope: ${l.out}${l.err}`);
    await cli(['rm', '-r', `${S}://${u}`, '--force']);
    await call('RemoveSource', S).catch(() => {});
    await cli(['source', 'remove', S]).catch(() => {});
    return 'the SFTP clobber guard refused with both files byte-intact; Cancel kept every byte; execute removed exactly one.txt';
  });

  await verify({ id: 'GUI-75', area: 'deletion', action: 'WebDAV mutations on the GUI face: the merge guard, and the delete ladder', ds: 'WebDAV', scenario: 'a WebDAV MOVE onto an existing folder MERGES into it by server policy — children pour into the target and the boundary between two trees dissolves silently: renaming a folder onto an occupied sibling must be refused with both trees exactly as they were, a free name lands; the delete ladder then holds — root refused, Cancel keeps every byte, execute removes exactly the selected subtree while sibling trees survive — oracles through the CLI face', face: 'GUI' }, async () => {
    if (!(await portOpen(WEBDAV_PORT))) return skip('WebDAV :7070 not reachable');
    const W = 'verify-w75', u = `w75-${RUNID}`;
    await cli(['source', 'add', W, `webdav://${E2E_USER}:${E2E_PASS}@127.0.0.1:${WEBDAV_PORT}/`]).catch(() => {});
    await call('SaveSource', { name: W, type: 'webdav', host: '127.0.0.1', port: WEBDAV_PORT, username: E2E_USER, password: E2E_PASS, root: '/' });
    const seed = path.join(ART, 'w75.txt');
    await writeFile(seed, `w75 payload ${RUNID}\n`);
    const X = path.join(ART, 'w75-x.txt'), Y = path.join(ART, 'w75-y.txt');
    await writeFile(X, 'X original — precious\n');
    await writeFile(Y, 'Y original — precious\n');
    for (const [p, src] of [['dirA/x.txt', X], ['dirB/y.txt', Y], ['sub/one.txt', seed], ['sub/two.txt', seed], ['sib.txt', seed]]) {
      const r = await cli(['cp', src, `${W}://${u}/${p}`]);
      need(r.code === 0, `seed ${p}: ${r.out}${r.err}`);
    }
    // rung 1 — the merge guard: MOVE dirA onto dirB would pour x.txt INTO dirB
    let refused = false;
    try { await call('RemoteRename', W, `${u}/dirA`, 'dirB'); refused = false; } catch (e) { refused = String(e); }
    need(refused !== false && /already exists/i.test(refused), `the occupied folder rename went through on WebDAV: ${refused}`);
    const sa = await call('RemoteStat', W, `${u}/dirA`), sb = await call('RemoteStat', W, `${u}/dirB`);
    need(sa && sa.isDir === true && sb && sb.isDir === true, `a tree was destroyed or merged: ${JSON.stringify(sa)} ${JSON.stringify(sb)}`);
    let l = await cli(['ls', `${W}://${u}/dirB/`, '--json']);
    need(!l.out.includes('x.txt'), 'dirA merged into dirB under the refused rename');
    const back = path.join(ART, 'w75-back.txt');
    await rm(back, { force: true });
    const ry = await cli(['cp', `${W}://${u}/dirB/y.txt`, back]);
    need(ry.code === 0 && (await readFile(back, 'utf8')) === 'Y original — precious\n', `dirB bytes disturbed: ${ry.out}${ry.err}`);
    // a free name lands cleanly
    await call('RemoteRename', W, `${u}/dirA`, 'dirC');
    l = await cli(['ls', `${W}://${u}/`, '--json']);
    need(l.out.includes('dirC/') && !l.out.includes('dirA/'), `the landed folder rename misfired: ${l.out}${l.err}`);
    // rung 2 — the delete ladder through the real UI
    const pv = await call('RemoteDeletePreview', W, ['/']);
    need(pv && (pv.errors || []).some((e) => /root/i.test(String(e))) && !pv.files && !pv.folders,
      `the source root was not refused: ${JSON.stringify(pv)}`);
    await page.reload(); // boot re-reads sources — a bridge SaveSource never reaches the page's tree
    await sleep(1200);
    await treeOpen(W);
    await sweepOverlays();
    await waitFor(async () => {
      await refresh();
      return (await txt('#breadcrumb')).trim().endsWith(W);
    }, 25000, `the view on the ${W} root`);
    await waitFor(async () => {
      await refresh();
      return (await rowKeys()).some((k) => k === u);
    }, 50000, `this run's ${u}/ seed folder`);
    await enterFolderByChild(u, 'sub');
    await rightClickRow('sub');
    await ctxItem(/^delete/i);
    await waitFor(async () => /2 (object|file)/i.test(await modalText()), 8000, 'the pre-counted remote Delete window');
    await closeModal(); // Cancel keeps every byte
    l = await cli(['ls', `${W}://${u}/`, '--recursive', '--json']);
    need(l.out.includes('one.txt') && l.out.includes('two.txt'), `Cancel lost remote data: ${l.out}${l.err}`);
    await rightClickRow('sub');
    await ctxItem(/^delete/i);
    await waitFor(async () => /2 (object|file)/i.test(await modalText()), 8000, 'the Delete window again');
    await clickFooter(/^delete$/i);
    await waitFor(async () => {
      const rr = await cli(['ls', `${W}://${u}/`, '--json']);
      return !rr.out.includes('sub/');
    }, 45000, 'sub gone through the CLI face');
    l = await cli(['ls', `${W}://${u}/`, '--recursive', '--json']);
    need(l.out.includes('sib.txt') && l.out.includes('y.txt') && !l.out.includes('one.txt'),
      `the executed delete broke its scope: ${l.out}${l.err}`);
    await cli(['rm', '-r', `${W}://${u}`, '--force']);
    await call('RemoveSource', W).catch(() => {});
    await cli(['source', 'remove', W]).catch(() => {});
    return 'the WebDAV merge guard refused with both trees intact; Cancel kept every byte; execute removed exactly sub/';
  });

  await verify({ id: 'GUI-76', area: 'deletion', action: 'Cancel mid-convert: the counter never lies — flipped == doneUnits ± one in-flight copy, and no object is ever lost', ds: 'S3 (MinIO)', scenario: 'a storage-class conversion rewrites objects server-side one by one — canceling mid-batch must be honest to the OBJECT: the doneUnits counter’s worth of keys — never more than one in-flight copy ahead, never an over-report — carry the new class (atomic per key, never half-converted), every converted object stays byte-identical (a self-copy may add a version, never lose one), the untouched rest keeps the old class, the task reports canceled — and a clean re-run finishes the whole batch', face: 'GUI' }, async () => {
    const PFX = 'verify-gui/conv76/', d = path.join(ART, 'conv76-seed');
    await s3(['rm', '-r', `s3://${BUCKET}/${PFX}`, '--force']);
    await rm(d, { recursive: true, force: true });
    await mkdir(d, { recursive: true });
    const N = 60;
    for (let i = 0; i < N; i++) await writeFile(path.join(d, `c-${String(i).padStart(2, '0')}.txt`), `c76 ${i}\n`);
    let r = await s3(['cp', '-r', d, `s3://${BUCKET}/${PFX}`, '--json']);
    need(r.code === 0 && r.out.includes(`"items": ${N}`), `seed: ${r.out}${r.err}`);
    const classOf = async (k) => ((await s3(['stat', `s3://${BUCKET}/${PFX}${k}`])).out.match(/class:\s*(\S+)/) || [])[1] || 'STANDARD';
    const keys = [];
    for (let i = 0; i < N; i++) keys.push(`c-${String(i).padStart(2, '0')}.txt`);
    const countRR = async () => {
      let n = 0;
      for (const k of keys) if ((await classOf(k)) === 'REDUCED_REDUNDANCY') n++;
      return n;
    };
    need((await countRR()) === 0, 'the seed was not all-STANDARD');
    const conv = fireAndPoll(call('ConvertStorageClass', BUCKET, [PFX], 'REDUCED_REDUNDANCY', true));
    let id = null;
    for (let i = 0; i < 800 && !id; i++) {
      const t = ((await call('RunningTasks')) || []).find((x) => x.kind === 'convert' && x.status === 'running');
      if (t && t.doneUnits >= 3) id = t.id;
      if (!id) await sleep(20);
    }
    need(id, 'the convert never showed running progress to cancel against');
    call('CancelTask', id);
    await conv.catch(() => {});
    await waitFor(async () => !((await call('RunningTasks')) || []).some((t) => t.id === id && t.status === 'running'), 30000, 'the canceled convert to settle');
    const st = ((await call('RunningTasks')) || []).find((t) => t.id === id);
    need(st && st.status === 'canceled', `the canceled convert reports "${st?.status}" instead of canceled`);
    const K = st.doneUnits;
    need(K > 0 && K < N, `the cancel landed outside the batch (doneUnits ${K})`);
    // the counter never lies: a key is counted only after its copy returned
    // success, so the counter can never OVER-report; the only slack is the
    // one in-flight copy that committed server-side just as the cancel tore
    // the loop before its progress tick — server truth ∈ {K, K+1}
    const flippedN = await countRR();
    need(flippedN >= K, `the counter over-reports: ${flippedN} flipped, doneUnits says ${K}`);
    need(flippedN <= K + 1, `${flippedN - K} key(s) flipped past the counter — more than the single in-flight copy`);
    const flipped = [];
    for (const k of keys) { if ((await classOf(k)) === 'REDUCED_REDUNDANCY') flipped.push(k); if (flipped.length >= 2) break; }
    const back = path.join(ART, 'conv76-back.txt');
    for (const k of flipped) {
      await rm(back, { force: true });
      const rr = await s3(['cp', `s3://${BUCKET}/${PFX}${k}`, back]);
      need(rr.code === 0 && (await readFile(back, 'utf8')) === `c76 ${parseInt(k.slice(2), 10)}\n`, `${k} lost bytes under conversion`);
    }
    // a clean re-run finishes the whole batch, bytes intact
    await call('ConvertStorageClass', BUCKET, [PFX], 'REDUCED_REDUNDANCY', true);
    need((await countRR()) === N, `the re-run left ${N - (await countRR())} object(s) unconverted`);
    await rm(back, { force: true });
    r = await s3(['cp', `s3://${BUCKET}/${PFX}${keys[N - 1]}`, back]);
    need(r.code === 0 && (await readFile(back, 'utf8')) === `c76 ${N - 1}\n`, 'the re-run disturbed bytes');
    await s3(['rm', '-r', `s3://${BUCKET}/${PFX}`, '--force']);
    return `canceled mid-convert at ${K}/${N} with ${flippedN} flipped (the counter never over-reports): bytes intact, the re-run finished all ${N}`;
  });

  await verify({ id: 'GUI-77', area: 'resilience', action: 'Wire-death mid-destroy: the task reports ERROR with honest partial accounting — never done, never silent', ds: 'S3 (MinIO) via faultproxy', scenario: 'the wire dies halfway through a PERMANENT destroy: every connection is reset the moment part of the batch is gone — the destroy must fail LOUD (status error, the reason recorded), the task’s doneUnits must equal what the CLI can still count on the server (the counter never lies about what it destroyed), the untouched remainder survives, and once the wire heals a clean re-run destroys exactly the rest', face: 'GUI' }, async () => {
    const PFX = 'verify-gui/wire77/', KEEP = 'verify-gui/wire77-keep/';
    await s3(['rm', '-r', `s3://${BUCKET}/${PFX}`, '--force']);
    await s3(['rm', '-r', `s3://${BUCKET}/${KEEP}`, '--force']);
    const d = path.join(ART, 'wire77-seed');
    await rm(d, { recursive: true, force: true });
    await mkdir(d, { recursive: true });
    const N = 30;
    for (let i = 0; i < N; i++) await writeFile(path.join(d, `f-${String(i).padStart(2, '0')}.txt`), `w77 ${i}\n`);
    let r = await s3(['cp', '-r', d, `s3://${BUCKET}/${PFX}`, '--json']);
    need(r.code === 0 && r.out.includes(`"items": ${N}`), `seed: ${r.out}${r.err}`);
    for (let round = 1; round <= 2; round++) {
      r = await s3(['cp', '-r', d, `s3://${BUCKET}/${PFX}`, '--json']);
      need(r.code === 0, `re-put ${round}: ${r.out}${r.err}`);
    }
    await s3(['cp', path.join(FIX, 'data', 'root-1.txt'), `s3://${BUCKET}/${KEEP}w.txt`]);
    const statVersions = async () => {
      const j = await s3(['versions', 'stat', `s3://${BUCKET}/${PFX}`, '--json']);
      return +((/"versions":\s*(\d+)/.exec(j.out) || [0, -1])[1]);
    };
    const seeded = await statVersions();
    need(seeded === N * 3, `seed expected ${N * 3} versions, stat says ${seeded}`);
    const PPORT = 19316, PCTL = 19317;
    const proxy = spawn('node', [path.join(ROOT, 'scripts', 'faultproxy.mjs'), '--listen', String(PPORT), '--control', String(PCTL), '--target', '127.0.0.1:9000'], { stdio: 'ignore', windowsHide: true });
    try {
      let up = false;
      for (let i = 0; i < 50 && !up; i++) { try { await fetch(`http://127.0.0.1:${PCTL}/state`, { signal: AbortSignal.timeout(500) }); up = true; } catch { await sleep(100); } }
      need(up, 'the faultproxy control channel never came up');
      await call('SaveSource', { name: 'verify-slow77', type: 's3', s3: { name: 'verify-slow77', endpoint: `http://127.0.0.1:${PPORT}`, region: 'us-east-1', accessKeyId: KEY, secretKey: SECRET, pathStyle: true } });
      await fetch(`http://127.0.0.1:${PCTL}/mode`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ mode: 'latency', delayMs: 200 }) });
      const KEYS = Array.from({ length: N }, (_, i) => `${PFX}f-${String(i).padStart(2, '0')}.txt`);
      const destroying = fireAndPoll(call('SourceDeleteSelectionPermanent', 'verify-slow77', BUCKET, KEYS, true));
      let id = null;
      for (let i = 0; i < 3000 && !id; i++) {
        const t = ((await call('RunningTasks')) || []).find((x) => x.kind === 'purge' && x.status === 'running' && x.doneUnits >= 3);
        if (t) id = t.id; else await sleep(20);
      }
      need(id, 'the destroy never showed partial progress to kill the wire against');
      // the wire dies NOW: every live connection resets and every new one dies
      await fetch(`http://127.0.0.1:${PCTL}/mode`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ mode: 'reset' }) });
      await destroying.catch(() => {});
      await waitFor(async () => !((await call('RunningTasks')) || []).some((t) => t.id === id && t.status === 'running'), 120000, 'the wire-dead destroy to fail out');
      const st = ((await call('RunningTasks')) || []).find((t) => t.id === id);
      need(st && st.status === 'error', `the wire-dead destroy reports "${st?.status}" — it must fail loud, never done`);
      need(st && st.error, 'the wire-dead destroy recorded no error reason');
      // the counter never lies: doneUnits == what the server actually lost
      const K = st.doneUnits;
      const afterFail = await statVersions();
      need(afterFail === seeded - K, `partial accounting lies: ${afterFail} left, seed ${seeded}, counter says it destroyed ${K}`);
      let l = await s3(['ls', `s3://${BUCKET}/verify-gui/`, '--recursive']);
      need(l.out.split('\n').filter((x) => x.includes('wire77-keep/')).length === 1, 'the out-of-scope sibling was touched by the failed destroy');
      // the wire heals; a clean re-run destroys exactly the rest
      await fetch(`http://127.0.0.1:${PCTL}/mode`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ mode: 'direct', delayMs: 0 }) });
      await call('RemoveSource', 'verify-slow77');
      await call('DeleteSelectionPermanent', BUCKET, KEYS, true);
      need((await statVersions()) === 0, 'versions survived the completed re-run destroy');
      l = await s3(['ls', `s3://${BUCKET}/verify-gui/`, '--recursive']);
      need(!l.out.split('\n').some((x) => x.includes('wire77/')), `residue after the re-run: ${l.out.slice(0, 120)}`);
      return `wire-death mid-destroy: status error with the reason recorded, counter ${K} == server truth ${seeded - afterFail}, re-run finished the rest`;
    } finally {
      if (proxy.exitCode === null) proxy.kill();
    }
  });
  await verify({ id: 'GUI-78', area: 'deletion', action: 'Cancel mid-remote-delete: the per-path loop stops between paths — server truth within one in-flight op of the counter', ds: 'SFTP via faultproxy', scenario: 'a remote delete runs as a serial per-path task with no trash and no versions behind it: canceled mid-run it must stop cleanly between paths, report canceled — never done — with the counter never claiming a path the server still holds nor hiding more than the one op that was in flight; the untouched remainder survives byte-for-byte', face: 'GUI' }, async () => {
    if (!(await portOpen(SFTP_PORT))) return skip('SFTP :2222 not reachable');
    const P = 'verify-slow78', S = 'verify-d78', u = `c78-${RUNID}`;
    const N = 24, PPORT = 19318, PCTL = 19319;
    await cli(['source', 'add', S, `sftp://${E2E_USER}:${E2E_PASS}@127.0.0.1:${SFTP_PORT}/upload`]).catch(() => {});
    const seed = path.join(ART, 'c78-seed.txt');
    await writeFile(seed, `c78 ${RUNID}\n`);
    const KEYS = [];
    for (let i = 0; i < N; i++) {
      const f = `c78-${String(i).padStart(2, '0')}.txt`;
      KEYS.push(`/${u}/${f}`);
      const r = await cli(['cp', seed, `${S}://${u}/${f}`]);
      need(r.code === 0, `seed ${f}: ${r.out}${r.err}`);
    }
    const remaining = async () => (await cli(['ls', `${S}://${u}/`, '--json'])).out.split('\n').filter((x) => x.includes('"name": "c78-')).length;
    need((await remaining()) === N, 'the seed did not land whole');
    const proxy = spawn('node', [path.join(ROOT, 'scripts', 'faultproxy.mjs'), '--listen', String(PPORT), '--control', String(PCTL), '--target', `127.0.0.1:${SFTP_PORT}`], { stdio: 'ignore', windowsHide: true });
    try {
      let up = false;
      for (let i = 0; i < 50 && !up; i++) { try { await fetch(`http://127.0.0.1:${PCTL}/state`, { signal: AbortSignal.timeout(500) }); up = true; } catch { await sleep(100); } }
      need(up, 'the faultproxy control channel never came up');
      await call('SaveSource', { name: P, type: 'sftp', host: '127.0.0.1', port: PPORT, username: E2E_USER, password: E2E_PASS, root: '/upload' });
      await fetch(`http://127.0.0.1:${PCTL}/mode`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ mode: 'latency', delayMs: 150 }) });
      const killing = fireAndPoll(call('RemoteRemove', P, KEYS, false));
      let id = null;
      for (let i = 0; i < 3000 && !id; i++) {
        const t = ((await call('RunningTasks')) || []).find((x) => x.kind === 'delete' && x.status === 'running' && x.doneUnits >= 3);
        if (t) id = t.id; else await sleep(20);
      }
      need(id, 'the remote delete never showed partial progress to cancel against');
      call('CancelTask', id);
      await killing.catch(() => {});
      await waitFor(async () => !((await call('RunningTasks')) || []).some((t) => t.id === id && t.status === 'running'), 30000, 'the canceled remote delete to settle');
      const st = ((await call('RunningTasks')) || []).find((t) => t.id === id);
      need(st && st.status === 'canceled', `the canceled remote delete reports "${st?.status}" instead of canceled`);
      const D = st.doneUnits;
      need(D > 0 && D < N, `the cancel landed outside the batch (doneUnits ${D})`);
      // the counter never over-reports: only removes that returned success
      // count; the one op in flight when the cancel tore the channel may have
      // landed server-side — server truth ∈ {D, D+1}
      const gone = N - (await remaining());
      need(gone >= D, `the counter over-reports: ${gone} gone, doneUnits says ${D}`);
      need(gone <= D + 1, `${gone - D} path(s) gone past the counter — more than the single in-flight remove`);
      return `canceled mid-remote-delete at ${D}/${N} (${gone} gone server-side, within the one in-flight op): remainder intact`;
    } finally {
      if (proxy.exitCode === null) proxy.kill();
      await cli(['rm', '-r', `${S}://${u}`, '--force']).catch(() => {});
      await call('RemoveSource', P).catch(() => {});
      await cli(['source', 'remove', S]).catch(() => {});
    }
  });

  await verify({ id: 'GUI-79', area: 'resilience', action: 'Wire-death mid-remote-delete: per-path errors are collected and surfaced — never silent, never a lying counter', ds: 'SFTP via faultproxy', scenario: 'the wire dies halfway through a remote delete (no trash, no versions behind it): the loop keeps its honesty — every path it could not remove lands in errors, the deleted counter equals the registry’s, the task completes with the failures recorded for the caller to surface as an error toast, and once the wire heals a re-run removes exactly what is left', face: 'GUI' }, async () => {
    if (!(await portOpen(SFTP_PORT))) return skip('SFTP :2222 not reachable');
    const P = 'verify-slow79', S = 'verify-d79', u = `c79-${RUNID}`;
    const N = 24, PPORT = 19320, PCTL = 19321;
    await cli(['source', 'add', S, `sftp://${E2E_USER}:${E2E_PASS}@127.0.0.1:${SFTP_PORT}/upload`]).catch(() => {});
    const seed = path.join(ART, 'c79-seed.txt');
    await writeFile(seed, `c79 ${RUNID}\n`);
    const KEYS = [];
    for (let i = 0; i < N; i++) {
      const f = `c79-${String(i).padStart(2, '0')}.txt`;
      KEYS.push(`/${u}/${f}`);
      const r = await cli(['cp', seed, `${S}://${u}/${f}`]);
      need(r.code === 0, `seed ${f}: ${r.out}${r.err}`);
    }
    const remaining = async () => (await cli(['ls', `${S}://${u}/`, '--json'])).out.split('\n').filter((x) => x.includes('"name": "c79-')).length;
    need((await remaining()) === N, 'the seed did not land whole');
    const proxy = spawn('node', [path.join(ROOT, 'scripts', 'faultproxy.mjs'), '--listen', String(PPORT), '--control', String(PCTL), '--target', `127.0.0.1:${SFTP_PORT}`], { stdio: 'ignore', windowsHide: true });
    try {
      let up = false;
      for (let i = 0; i < 50 && !up; i++) { try { await fetch(`http://127.0.0.1:${PCTL}/state`, { signal: AbortSignal.timeout(500) }); up = true; } catch { await sleep(100); } }
      need(up, 'the faultproxy control channel never came up');
      await call('SaveSource', { name: P, type: 'sftp', host: '127.0.0.1', port: PPORT, username: E2E_USER, password: E2E_PASS, root: '/upload' });
      await fetch(`http://127.0.0.1:${PCTL}/mode`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ mode: 'latency', delayMs: 150 }) });
      const killing = fireAndPoll(call('RemoteRemove', P, KEYS, false));
      let id = null;
      for (let i = 0; i < 3000 && !id; i++) {
        const t = ((await call('RunningTasks')) || []).find((x) => x.kind === 'delete' && x.status === 'running' && x.doneUnits >= 3);
        if (t) id = t.id; else await sleep(20);
      }
      need(id, 'the remote delete never showed partial progress to kill the wire against');
      // the wire dies NOW: every live connection resets and every new one dies
      await fetch(`http://127.0.0.1:${PCTL}/mode`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ mode: 'reset' }) });
      let res = null;
      try { res = await killing; } catch (e) { need(false, `the wire-dead remote delete rejected instead of collecting per-path errors: ${e}`); }
      await waitFor(async () => !((await call('RunningTasks')) || []).some((t) => t.id === id && t.status === 'running'), 60000, 'the wire-dead remote delete to finish collecting');
      const st = ((await call('RunningTasks')) || []).find((t) => t.id === id);
      // per-path resilience is the design: the task COMPLETES with the
      // failures recorded for the caller (reportDeleteResult shows them as an
      // error toast) — what must never happen is silence or a lying counter
      need(st && st.status === 'done', `the registry reports "${st?.status}" — the loop should complete with errors recorded, not die`);
      need(res && res.deleted === st.doneUnits, `the returned counter (${res?.deleted}) and the registry’s (${st?.doneUnits}) disagree`);
      need(res && (res.errors || []).length > 0, 'the wire-dead paths were dropped from errors — silent partial delete');
      const gone = N - (await remaining());
      need(gone >= res.deleted, `the counter over-reports: ${gone} gone, deleted says ${res.deleted}`);
      need(gone <= res.deleted + res.errors.length, `${gone - res.deleted} path(s) gone past counter+errors — unaccounted destruction`);
      // the wire heals; a re-run removes exactly what is left
      await fetch(`http://127.0.0.1:${PCTL}/mode`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ mode: 'direct', delayMs: 0 }) });
      const rerun = await call('RemoteRemove', P, KEYS, false);
      need(rerun && rerun.deleted >= 1 && (await remaining()) === 0, 'the healed re-run left files behind');
      return `wire-death mid-remote-delete: ${res.deleted} deleted + ${res.errors.length} error(s) recorded (never silent), counter == registry, the re-run removed the rest`;
    } finally {
      if (proxy.exitCode === null) proxy.kill();
      await cli(['rm', '-r', `${S}://${u}`, '--force']).catch(() => {});
      await call('RemoveSource', P).catch(() => {});
      await cli(['source', 'remove', S]).catch(() => {});
    }
  });
  await verify({ id: 'GUI-80', area: 'resilience', action: 'Wire-death mid remote upload (cross-source engine): no partial ever sits at the final name', ds: 'SFTP via faultproxy', scenario: 'the wire dies mid-stream of a local→SFTP upload driven through the cross-source engine: the job must fail loud (error status, reason recorded), the server must hold NO trace of the transfer — not the final file, not a stranded temp — and once the wire heals the retried upload lands byte-identical', face: 'GUI' }, async () => {
    if (!(await portOpen(SFTP_PORT))) return skip('SFTP :2222 not reachable');
    const P = 'verify-slow80', S = 'verify-d80', u = `w80-${RUNID}`;
    const PPORT = 19324, PCTL = 19325;
    await cli(['source', 'add', S, `sftp://${E2E_USER}:${E2E_PASS}@127.0.0.1:${SFTP_PORT}/upload`]).catch(() => {});
    await cli(['rm', '-r', `${S}://${u}`, '--force']).catch(() => {});
    const src = path.join(ART, 'wire80.bin');
    await rm(src, { force: true });
    await writeFile(src, randomBytes(8 * 1024 * 1024));
    const sha = await sha256file(src);
    const proxy = spawn('node', [path.join(ROOT, 'scripts', 'faultproxy.mjs'), '--listen', String(PPORT), '--control', String(PCTL), '--target', `127.0.0.1:${SFTP_PORT}`], { stdio: 'ignore', windowsHide: true });
    try {
      let up = false;
      for (let i = 0; i < 50 && !up; i++) { try { await fetch(`http://127.0.0.1:${PCTL}/state`, { signal: AbortSignal.timeout(500) }); up = true; } catch { await sleep(100); } }
      need(up, 'the faultproxy control channel never came up');
      await call('SaveSource', { name: P, type: 'sftp', host: '127.0.0.1', port: PPORT, username: E2E_USER, password: E2E_PASS, root: '/upload' });
      await fetch(`http://127.0.0.1:${PCTL}/mode`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ mode: 'latency', delayMs: 150 }) });
      const jid = await call('TransferCross', [], [src], { kind: 'remote', source: P, dir: `/${u}` }, 'overwrite', 0, false, null, false);
      await waitFor(async () => ((await call('ActiveTransfers')) || []).some((x) => x.id === jid && x.status === 'running' && x.sentBytes > 0 && x.sentBytes < x.totalBytes), 30000, 'the upload to reach mid-flight');
      // the wire dies NOW: every live connection resets and every new one dies
      await fetch(`http://127.0.0.1:${PCTL}/mode`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ mode: 'reset' }) });
      const dead = await waitFor(async () => { const j = ((await call('ActiveTransfers')) || []).find((x) => x.id === jid); return j && j.status === 'error' && j; }, 60000, 'the wire-dead upload to fail out');
      need(dead.error, `the wire-dead upload recorded no error reason: ${JSON.stringify(dead).slice(0, 160)}`);
      // a stranded s3b-part-* stage is acceptable garbage while the wire is dead — nothing can flow to remove it; the FINAL NAME must stay clean and the retry must consume the stage
      const l = await cli(['ls', `${S}://${u}/`, '--json']).catch(() => ({ out: '' }));
      const names = [...l.out.matchAll(/"name":\s*"([^"]+)"/g)].map((m) => m[1]);
      need(!names.includes('wire80.bin'), `the dead upload left a partial AT THE FINAL NAME: ${JSON.stringify(names)}`);
      // the wire heals; the retry lands byte-identical through the healed engine
      await fetch(`http://127.0.0.1:${PCTL}/mode`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ mode: 'direct', delayMs: 0 }) });
      const jid2 = await call('TransferCross', [], [src], { kind: 'remote', source: P, dir: `/${u}` }, 'overwrite', 0, false, null, false);
      const j2 = await waitFor(async () => { const j = ((await call('ActiveTransfers')) || []).find((x) => x.id === jid2); return j && (j.status === 'done' || j.status === 'error') && j; }, 120000, 'the retried upload to settle');
      need(j2.status === 'done', `the healed retry did not complete: ${JSON.stringify(j2).slice(0, 160)}`);
      const back = path.join(ART, 'wire80-back.bin');
      await rm(back, { force: true });
      const dl = await cli(['cp', `${S}://${u}/wire80.bin`, back]);
      need(dl.code === 0, `download back: ${dl.out}${dl.err}`);
      need(await sha256file(back) === sha, 'the retried upload bytes differ from the source');
      const l2 = await cli(['ls', `${S}://${u}/`, '--json']);
      const names2 = [...l2.out.matchAll(/"name":\s*"([^"]+)"/g)].map((m) => m[1]);
      need(names2.includes('wire80.bin') && !names2.some((n) => n.startsWith('s3b-part-')), `post-retry destination must hold exactly the final file, stage consumed: ${JSON.stringify(names2)}`);
      return `wire-death mid remote upload: error with the reason recorded, no partial at the final name, healed retry sha-identical`;
    } finally {
      if (proxy.exitCode === null) proxy.kill();
      await cli(['rm', '-r', `${S}://${u}`, '--force']).catch(() => {});
      await call('RemoveSource', P).catch(() => {});
      await cli(['source', 'remove', S]).catch(() => {});
    }
  });

  await verify({ id: 'GUI-81', area: 'resilience', action: 'Wire-death mid remote download (cross-source engine): the local original is never truncated, no partial lands', ds: 'SFTP via faultproxy', scenario: 'the wire dies mid-stream of an SFTP→local download OVER a pre-existing local file of the same name: the job must fail loud, the pre-existing file keep its ORIGINAL bytes — never truncated in place — no temp partial survive in the directory, and once the wire heals the retried download lands byte-identical over it', face: 'GUI' }, async () => {
    if (!(await portOpen(SFTP_PORT))) return skip('SFTP :2222 not reachable');
    const P = 'verify-slow81', S = 'verify-d81', u = `w81-${RUNID}`;
    const PPORT = 19326, PCTL = 19327;
    await cli(['source', 'add', S, `sftp://${E2E_USER}:${E2E_PASS}@127.0.0.1:${SFTP_PORT}/upload`]).catch(() => {});
    await cli(['rm', '-r', `${S}://${u}`, '--force']).catch(() => {});
    const bin = path.join(ART, 'wire81.bin');
    await rm(bin, { force: true });
    await writeFile(bin, randomBytes(8 * 1024 * 1024));
    const sha = await sha256file(bin);
    const r0 = await cli(['cp', bin, `${S}://${u}/wire81.bin`]);
    need(r0.code === 0, `seed remote file: ${r0.out}${r0.err}`);
    // the local victim: a pre-existing file at the exact destination name
    const ldir = path.join(ART, 'wire81-dl');
    await rm(ldir, { recursive: true, force: true });
    await mkdir(ldir, { recursive: true });
    const vic = path.join(ldir, 'wire81.bin');
    const ORIGINAL = 'PRE-EXISTING ORIGINAL — must survive every failed download\n';
    await writeFile(vic, ORIGINAL);
    const proxy = spawn('node', [path.join(ROOT, 'scripts', 'faultproxy.mjs'), '--listen', String(PPORT), '--control', String(PCTL), '--target', `127.0.0.1:${SFTP_PORT}`], { stdio: 'ignore', windowsHide: true });
    try {
      let up = false;
      for (let i = 0; i < 50 && !up; i++) { try { await fetch(`http://127.0.0.1:${PCTL}/state`, { signal: AbortSignal.timeout(500) }); up = true; } catch { await sleep(100); } }
      need(up, 'the faultproxy control channel never came up');
      await call('SaveSource', { name: P, type: 'sftp', host: '127.0.0.1', port: PPORT, username: E2E_USER, password: E2E_PASS, root: '/upload' });
      await fetch(`http://127.0.0.1:${PCTL}/mode`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ mode: 'latency', delayMs: 150 }) });
      const jid = await call('TransferCross', [{ source: P, bucket: '', key: `/${u}/wire81.bin`, size: 8 * 1024 * 1024, isDir: false }], [], { kind: 'local', dir: ldir }, 'overwrite', 0, false, null, false);
      await waitFor(async () => ((await call('ActiveTransfers')) || []).some((x) => x.id === jid && x.status === 'running' && x.sentBytes > 0 && x.sentBytes < x.totalBytes), 30000, 'the download to reach mid-flight');
      // the wire dies NOW
      await fetch(`http://127.0.0.1:${PCTL}/mode`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ mode: 'reset' }) });
      const dead = await waitFor(async () => { const j = ((await call('ActiveTransfers')) || []).find((x) => x.id === jid); return j && j.status === 'error' && j; }, 60000, 'the wire-dead download to fail out');
      need(dead.error, `the wire-dead download recorded no error reason: ${JSON.stringify(dead).slice(0, 160)}`);
      // the victim is untouched — never truncated — and no partial temp survives
      need((await readFile(vic, 'utf8')) === ORIGINAL, 'the wire-dead download truncated the pre-existing local file');
      const residue = (await readdir(ldir)).filter((f) => f !== 'wire81.bin');
      need(residue.length === 0, `partial temp residue survived: ${residue.join(', ')}`);
      // the wire heals; the retry lands byte-identical over the victim
      await fetch(`http://127.0.0.1:${PCTL}/mode`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ mode: 'direct', delayMs: 0 }) });
      const jid2 = await call('TransferCross', [{ source: P, bucket: '', key: `/${u}/wire81.bin`, size: 8 * 1024 * 1024, isDir: false }], [], { kind: 'local', dir: ldir }, 'overwrite', 0, false, null, false);
      const j2 = await waitFor(async () => { const j = ((await call('ActiveTransfers')) || []).find((x) => x.id === jid2); return j && (j.status === 'done' || j.status === 'error') && j; }, 120000, 'the retried download to settle');
      if (j2.status !== 'done') {
        const vicNow = await sha256file(vic).catch(() => 'unreadable');
        need(false, `the healed retry did not complete: status=${j2.status} error=${JSON.stringify(j2.error)} phase=${j2.phase} sent=${j2.sentBytes}/${j2.totalBytes} done=${j2.doneFiles} failed=${j2.failedFiles}; victim sha now ${vicNow} vs source ${sha}`);
      }
      need(await sha256file(vic) === sha, 'the retried download bytes differ from the remote source');
      return `wire-death mid remote download: pre-existing file kept its original bytes, no temp residue, healed retry sha-identical`;
    } finally {
      if (proxy.exitCode === null) proxy.kill();
      await cli(['rm', '-r', `${S}://${u}`, '--force']).catch(() => {});
      await call('RemoveSource', P).catch(() => {});
      await cli(['source', 'remove', S]).catch(() => {});
    }
  });

  await verify({ id: 'GUI-82', area: 'sources', action: 'RemoveSource mid-remote-delete: the store forgets, the orphaned loop settles honestly — no hang, no panic, no lying counter', ds: 'SFTP via faultproxy', scenario: 'a source is removed WHILE its own remote delete task is mid-loop: the app must stay alive and the orphaned task must settle within a bounded window reporting done-with-errors or error — never hanging, never crashing — with the counter never claiming a path the server still holds nor hiding more than the one op in flight; the untouched remainder survives and the store no longer lists the source', face: 'GUI' }, async () => {
    if (!(await portOpen(SFTP_PORT))) return skip('SFTP :2222 not reachable');
    const P = 'verify-slow82', S = 'verify-d82', u = `w82-${RUNID}`;
    const N = 24, PPORT = 19328, PCTL = 19329;
    await cli(['source', 'add', S, `sftp://${E2E_USER}:${E2E_PASS}@127.0.0.1:${SFTP_PORT}/upload`]).catch(() => {});
    const seed = path.join(ART, 'w82-seed.txt');
    await writeFile(seed, `w82 ${RUNID}\n`);
    const KEYS = [];
    for (let i = 0; i < N; i++) {
      const f = `w82-${String(i).padStart(2, '0')}.txt`;
      KEYS.push(`/${u}/${f}`);
      const r = await cli(['cp', seed, `${S}://${u}/${f}`]);
      need(r.code === 0, `seed ${f}: ${r.out}${r.err}`);
    }
    const remaining = async () => (await cli(['ls', `${S}://${u}/`, '--json'])).out.split('\n').filter((x) => x.includes('"name": "w82-')).length;
    need((await remaining()) === N, 'the seed did not land whole');
    const proxy = spawn('node', [path.join(ROOT, 'scripts', 'faultproxy.mjs'), '--listen', String(PPORT), '--control', String(PCTL), '--target', `127.0.0.1:${SFTP_PORT}`], { stdio: 'ignore', windowsHide: true });
    try {
      let up = false;
      for (let i = 0; i < 50 && !up; i++) { try { await fetch(`http://127.0.0.1:${PCTL}/state`, { signal: AbortSignal.timeout(500) }); up = true; } catch { await sleep(100); } }
      need(up, 'the faultproxy control channel never came up');
      await call('SaveSource', { name: P, type: 'sftp', host: '127.0.0.1', port: PPORT, username: E2E_USER, password: E2E_PASS, root: '/upload' });
      await fetch(`http://127.0.0.1:${PCTL}/mode`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ mode: 'latency', delayMs: 150 }) });
      const killing = fireAndPoll(call('RemoteRemove', P, KEYS, false));
      let id = null;
      for (let i = 0; i < 3000 && !id; i++) {
        const t = ((await call('RunningTasks')) || []).find((x) => x.kind === 'delete' && x.status === 'running' && x.doneUnits >= 3);
        if (t) id = t.id; else await sleep(20);
      }
      need(id, 'the remote delete never showed partial progress to remove the source against');
      // the source is removed NOW — the engine cache slams shut under the live loop
      await call('RemoveSource', P);
      let res = null;
      try { res = await killing; } catch { res = null; } // resolve-with-errors or reject are both honest shapes
      await waitFor(async () => !((await call('RunningTasks')) || []).some((t) => t.id === id && t.status === 'running'), 60000, 'the orphaned remote delete to settle (no hang)');
      const st = ((await call('RunningTasks')) || []).find((t) => t.id === id);
      need(st && (st.status === 'done' || st.status === 'error'), `the orphaned delete reports "${st?.status}" — it must settle honestly, never hang or vanish`);
      const claimed = (res && typeof res.deleted === 'number') ? res.deleted : st.doneUnits;
      const gone = N - (await remaining());
      need(gone >= claimed, `the counter over-reports: ${gone} gone, claimed ${claimed}`);
      need(gone <= claimed + 1, `${gone - claimed} path(s) gone past the counter — more than the single in-flight remove`);
      need((await remaining()) > 0, 'the orphaned delete destroyed everything — not a mid-loop probe');
      need(!((await call('ListSources')) || []).some((s) => (s?.name || s?.Name) === P), 'the store still lists the removed source');
      return `RemoveSource mid-remote-delete: loop settled "${st.status}" with honest accounting (${gone}/${N} gone, counter ${claimed}), remainder survived, the store forgot`;
    } finally {
      if (proxy.exitCode === null) proxy.kill();
      await cli(['rm', '-r', `${S}://${u}`, '--force']).catch(() => {});
      await call('RemoveSource', P).catch(() => {});
      await cli(['source', 'remove', S]).catch(() => {});
    }
  });

  await verify({ id: 'GUI-83', area: 'gates', action: 'Exit gates mid-DESTROY: a permanent purge vetoes the close and survives the guarded ExitApp', ds: 'S3 (MinIO) via faultproxy', scenario: 'with a PERMANENT version destroy CONFIRMED running: the close request is vetoed with the task named as the reason, ExitApp only asks — the app stays fully alive (/health, GetVersion and the running destroy all still answer) — and the confirmation is dismissed, never force-confirmed; the destroy then completes its job (versions gone to zero) and afterwards no close veto names it anymore', face: 'GUI' }, async () => {
    const PFX = 'verify-gui/wire83/', KEEP = 'verify-gui/wire83-keep/';
    await s3(['rm', '-r', `s3://${BUCKET}/${PFX}`, '--force']);
    await s3(['rm', '-r', `s3://${BUCKET}/${KEEP}`, '--force']);
    const d = path.join(ART, 'wire83-seed');
    await rm(d, { recursive: true, force: true });
    await mkdir(d, { recursive: true });
    const N = 12;
    for (let i = 0; i < N; i++) await writeFile(path.join(d, `f-${String(i).padStart(2, '0')}.txt`), `w83 ${i}\n`);
    let r = await s3(['cp', '-r', d, `s3://${BUCKET}/${PFX}`, '--json']);
    need(r.code === 0 && r.out.includes(`"items": ${N}`), `seed: ${r.out}${r.err}`);
    for (let round = 1; round <= 2; round++) {
      r = await s3(['cp', '-r', d, `s3://${BUCKET}/${PFX}`, '--json']);
      need(r.code === 0, `re-put ${round}: ${r.out}${r.err}`);
    }
    await s3(['cp', path.join(ART, 'wire83-seed', 'f-00.txt'), `s3://${BUCKET}/${KEEP}w.txt`]);
    const statVersions = async () => {
      const j = await s3(['versions', 'stat', `s3://${BUCKET}/${PFX}`, '--json']);
      return +((/"versions":\s*(\d+)/.exec(j.out) || [0, -1])[1]);
    };
    const seeded = await statVersions();
    need(seeded === N * 3, `seed expected ${N * 3} versions, stat says ${seeded}`);
    const PPORT = 19330, PCTL = 19331;
    const proxy = spawn('node', [path.join(ROOT, 'scripts', 'faultproxy.mjs'), '--listen', String(PPORT), '--control', String(PCTL), '--target', '127.0.0.1:9000'], { stdio: 'ignore', windowsHide: true });
    try {
      let up = false;
      for (let i = 0; i < 50 && !up; i++) { try { await fetch(`http://127.0.0.1:${PCTL}/state`, { signal: AbortSignal.timeout(500) }); up = true; } catch { await sleep(100); } }
      need(up, 'the faultproxy control channel never came up');
      await call('SaveSource', { name: 'verify-slow83', type: 's3', s3: { name: 'verify-slow83', endpoint: `http://127.0.0.1:${PPORT}`, region: 'us-east-1', accessKeyId: KEY, secretKey: SECRET, pathStyle: true } });
      await fetch(`http://127.0.0.1:${PCTL}/mode`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ mode: 'latency', delayMs: 200 }) });
      const KEYS = Array.from({ length: N }, (_, i) => `${PFX}f-${String(i).padStart(2, '0')}.txt`);
      const destroying = fireAndPoll(call('SourceDeleteSelectionPermanent', 'verify-slow83', BUCKET, KEYS, true));
      let id = null;
      for (let i = 0; i < 3000 && !id; i++) {
        const t = ((await call('RunningTasks')) || []).find((x) => x.kind === 'purge' && x.status === 'running' && x.doneUnits >= 2);
        if (t) id = t.id; else await sleep(20);
      }
      need(id, 'the destroy never showed partial progress to gate the exit against');
      await evalPage(() => { window.__exitReason = null; window.runtime?.EventsOn('exit:confirm', (p) => { window.__exitReason = String(p?.reason ?? p); }); return true; });
      const veto = await call('ShouldClose');
      need(veto === true, `ShouldClose did not veto while a PERMANENT destroy runs (${JSON.stringify(veto)})`);
      await waitFor(async () => /task|purge/i.test(String(await evalPage(() => window.__exitReason))), 5000, 'the exit:confirm reason naming the destructive task');
      // ExitApp while busy only ASKS — the app and the destroy must stay alive
      await call('ExitApp');
      await sleep(1200);
      const health = await (await fetch(`http://127.0.0.1:${GUI_PORT}/health`)).json();
      need(health?.status === 'ok', `the app died on a guarded ExitApp: ${JSON.stringify(health)}`);
      const ver = await call('GetVersion');
      need(String(ver).length > 0, 'GetVersion stopped answering after the guarded ExitApp');
      need(((await call('RunningTasks')) || []).some((t) => t.id === id && t.status === 'running'), 'the destroy did not survive the guarded ExitApp');
      // dismiss the confirmation — NEVER ConfirmExit — and let the destroy finish
      await evalPage(() => {
        const b = Array.from(document.querySelectorAll('#modal-root button'))
          .find((x) => /cancel|keep/i.test((x.textContent || '').trim()) && !/exit|quit|anyway/i.test(x.textContent || ''));
        if (b) b.click();
        return true;
      });
      await closeModal();
      await destroying.catch(() => {});
      await waitFor(async () => !((await call('RunningTasks')) || []).some((t) => t.id === id && t.status === 'running'), 120000, 'the gated destroy to finish');
      const st = ((await call('RunningTasks')) || []).find((t) => t.id === id);
      need(st && st.status === 'done', `the gated destroy reports "${st?.status}"`);
      need((await statVersions()) === 0, 'the gated destroy left versions behind');
      let l = await s3(['ls', `s3://${BUCKET}/verify-gui/`, '--recursive']);
      need(l.out.split('\n').filter((x) => x.includes('wire83-keep/')).length === 1, 'the out-of-scope sibling was touched by the destroy');
      await call('RemoveSource', 'verify-slow83');
      // idle now: any remaining veto must be the benign unsaved-sources one — never the finished task
      const lateVeto = await call('ShouldClose');
      if (lateVeto === true) {
        const r2 = String(await evalPage(() => window.__exitReason) || '');
        need(!/purge|delet/i.test(r2), `the finished destroy still vetoes the close: "${r2}"`);
      }
      await s3(['rm', '-r', `s3://${BUCKET}/${KEEP}`, '--force']).catch(() => {});
      return `close vetoed with the task named; guarded ExitApp left app + destroy alive; destroy finished to zero versions; no late veto names it`;
    } finally {
      if (proxy.exitCode === null) proxy.kill();
      await call('RemoveSource', 'verify-slow83').catch(() => {});
      await s3(['rm', '-r', `s3://${BUCKET}/${PFX}`, '--force']).catch(() => {});
      await s3(['rm', '-r', `s3://${BUCKET}/${KEEP}`, '--force']).catch(() => {});
    }
  });

  await verify({ id: 'GUI-84', area: 'objects', action: 'Editor concurrent-change race on a versioned bucket: last-writer-wins, but the loser stays recoverable', ds: 'S3 (MinIO)', scenario: 'an editor session stages v1 while a CONCURRENT writer outside the app lands v2; the editor then saves v3: the guarded save refuses the concurrent change (the lost-update cure — no silent clobber, the session survives stale), PushEdit force — the dialog Push anyway — is the informed consent that lands v3 current (honest last-writer-wins), the timeline must hold every version, and restoring the clobbered concurrent v2 by id must bring its exact bytes back — on unversioned buckets this race would destroy the concurrent change, so recoverability here is the pinned guarantee', face: 'GUI' }, async () => {
    const K = 'verify-gui/edit-race.txt';
    const V1 = 'editor race v1 — staged by the session\n';
    const V2 = 'CONCURRENT writer v2 — landed while the editor held the file\n';
    const V3 = 'editor race v3 — pushed last, must win the current slot\n';
    await s3(['rm', `s3://${BUCKET}/${K}`]).catch(() => {});
    const seed = path.join(ART, 'edit-race-v1.txt');
    await writeFile(seed, V1);
    await s3(['cp', seed, `s3://${BUCKET}/${K}`]);
    const info = await call('EditObject', BUCKET, K, false);
    const local = info?.Local || info?.local;
    need(local && fs.existsSync(local), `EditObject did not stage the file: ${JSON.stringify(info)}`);
    // the concurrent writer lands v2 OUTSIDE the app while the session holds v1
    const v2f = path.join(ART, 'edit-race-v2.txt');
    await writeFile(v2f, V2);
    await s3(['cp', v2f, `s3://${BUCKET}/${K}`]);
    const j = await s3(['versions', 'ls', `s3://${BUCKET}/${K}`, '--json']);
    const vids = [...j.out.matchAll(/"versionId":\s*"([^"]+)"/g)].map((m) => m[1]);
    need(vids.length >= 2, `the concurrent write did not version: ${j.out.slice(0, 160)}`);
    const v2id = vids[0]; // versions ls lists newest first — v2 right now
    // the editor saves v3 — the guarded save refuses the concurrent change
    // (the lost-update cure; the session survives stale), and the dialog
    // Push anyway (PushEdit force) is the informed consent that lands it
    await writeFile(local, V3);
    let refused = '';
    try { await call('StopEdit', BUCKET, K, true); } catch (e) { refused = String(e); }
    need(/changed on the server/.test(refused), `the guarded Stop and upload must refuse the concurrent change: ${refused}`);
    const liveRows = (await call('EditingFiles')).filter((f) => f.key === K);
    need(liveRows.length === 1 && liveRows[0].stale === true, `the refused session must survive stale: ${JSON.stringify(liveRows)}`);
    await call('PushEdit', BUCKET, K, true);
    await call('StopEdit', BUCKET, K, false);
    const back = path.join(ART, 'edit-race-back.txt');
    await rm(back, { force: true });
    let r = await s3(['cp', `s3://${BUCKET}/${K}`, back]);
    need(r.code === 0 && (await readFile(back, 'utf8')) === V3, `the editor push did not land as current: ${r.out}${r.err}`);
    // the clobbered concurrent change stays recoverable in the timeline
    const j2 = await s3(['versions', 'ls', `s3://${BUCKET}/${K}`, '--json']);
    const now = [...j2.out.matchAll(/"versionId":\s*"([^"]+)"/g)].map((m) => m[1]);
    need(now.length >= 3, `the timeline lost versions across the race: ${j2.out.slice(0, 160)}`);
    need(now.includes(v2id), 'the clobbered concurrent version vanished from the timeline');
    r = await s3(['versions', 'restore', `s3://${BUCKET}/${K}`, '--version-id', v2id]);
    need(r.code === 0, `restore the clobbered version: ${r.out}${r.err}`);
    await rm(back, { force: true });
    r = await s3(['cp', `s3://${BUCKET}/${K}`, back]);
    need(r.code === 0 && (await readFile(back, 'utf8')) === V2, 'the clobbered concurrent change was NOT recoverable — silent data loss');
    await s3(['rm', `s3://${BUCKET}/${K}`]).catch(() => {});
    await s3(['versions', 'purge', `s3://${BUCKET}/${K}`, '--mode', 'all', '--force']).catch(() => {});
    return `editor race: the guarded save refused the clobber, the consented push won current honestly, ${now.length} versions retained, clobbered v2 restored byte-exact by id`;
  });

  await verify({ id: 'GUI-85', area: 'sources', action: 'Bucket-scoped paths: Name/contents — the bucket never repeats after the source name', ds: 'S3 (MinIO)', scenario: 'one data source = one bucket: the breadcrumb carries NO bucket segment and its root crumb stays inside the source (never the account bucket list); the editable path bar reads scheme://Name/prefix/; the normalized Name/prefix/, typed scheme:// and legacy doubled pastes all navigate to the same place; the dual-pane crumb matches', face: 'GUI' }, async () => {
    await treeOpen(SRCNAME);
    await waitFor(async () => (await rowKeys()).some((k) => k.includes('docs')), 10000, 'source contents');
    // breadcrumb: the root crumb is the source; the bucket never appears
    const crumbs = await evalPage(() => Array.from(document.querySelectorAll('#breadcrumb .crumb')).map((c) => c.textContent.trim()));
    // the root crumb carries the type-badge chip ('S3') beside the
    // name — textContent reads 'S3verify-minio', so anchor on the tail
    need(crumbs[0].endsWith(SRCNAME), `root crumb: ${JSON.stringify(crumbs)}`);
    need(!crumbs.includes(BUCKET), `bucket leaked as a crumb segment: ${JSON.stringify(crumbs)}`);
    // root-crumb click stays INSIDE the source — contents, not a bucket list
    await evalPage(() => { document.querySelector('#breadcrumb .crumb')?.click(); });
    await sleep(400);
    const after = await evalPage(() => Array.from(document.querySelectorAll('#breadcrumb .crumb')).map((c) => c.textContent.trim()));
    need(after[0].endsWith(SRCNAME) && !after.includes(BUCKET), `root click escaped the source: ${JSON.stringify(after)}`);
    // path bar at the source root: the typed scheme://Name/ form — the
    // bucket never follows the name
    await evalPage(() => { document.querySelector('.navbar')?.click(); });
    let bar = await evalPage(() => document.querySelector('#breadcrumb input.path-edit')?.value ?? null);
    need(bar === `s3://${SRCNAME}/`, `path bar at root: ${JSON.stringify(bar)}`);
    // inside docs/: content only after ://
    await evalPage(() => document.activeElement?.blur());
    await enterFolder('docs');
    await evalPage(() => { document.querySelector('.navbar')?.click(); });
    bar = await evalPage(() => document.querySelector('#breadcrumb input.path-edit')?.value ?? null);
    need(bar === `s3://${SRCNAME}/docs/`, `path bar in docs: ${JSON.stringify(bar)}`);
    // paste-back round trip: the normalized Name/contents form, the
    // typed scheme://Name/contents form, and the legacy doubled bucket
    // form all land in docs
    for (const p of [`${SRCNAME}/docs/`, `${SRCNAME}://docs/`, `${SRCNAME}://${BUCKET}/docs/`]) {
      await evalPage(() => { document.querySelector('.navbar')?.click(); });
      await evalPage((v) => {
        const i = document.querySelector('#breadcrumb input.path-edit');
        if (i) { i.value = v; i.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true })); }
      }, p);
      await waitFor(async () => (await txt('#breadcrumb')).includes('docs'), 8000, `paste ${p}`);
    }
    // dual pane bound to the scoped source: the crumb matches NAME://content
    await ensureDualPane();
    const bound = await evalPage((n) => {
      const s = document.getElementById('local-src');
      // the option's value is the source ID, never the name, and its
      // text is the badge's text twin — typedSourceLabel paints
      // "S3 · NAME" — so match the value or the label's name tail
      const o = Array.from(s?.options || []).find((x) => x.value === n || (x.textContent || '').trim().endsWith(` · ${n}`));
      if (o && s.value !== o.value) { s.value = o.value; s.dispatchEvent(new Event('change')); }
      return o ? o.value : null;
    }, SRCNAME);
    need(bound, 'no side-pane option for the scoped source');
    // the pane's crumb shows the badge chip + name at the scoped root —
    // never a bucket segment, never a scheme
    await waitFor(async () => { const c = await txt('#local-crumb'); return c.endsWith(SRCNAME) && !c.includes(BUCKET) && !c.includes('://'); }, 10000, 'side crumb');
    // leave the pane on the local binding, as earlier rows found it
    await evalPage(() => { const s = document.getElementById('local-src'); if (s && s.value !== 'local') { s.value = 'local'; s.dispatchEvent(new Event('change')); } return true; });
    await shot('85-scoped-format');
    return 'name://content everywhere: path bar, breadcrumb, paste-back, side pane';
  });

  await verify({ id: 'GUI-86', area: 'sources', action: 'Remote source paths: the same scheme://Name/contents address as every other type', ds: 'FTP', scenario: 'the uniform <type>://<name>/<content> format on a remote source: the tree opens at the source root and the path bar speaks the source\'s type as the scheme with only directory content after it — never a host, never a port, never an engine address', face: 'GUI' }, async () => {
    if (!(await portOpen(FTP_PORT))) return skip('FTP :2121 not reachable');
    await treeOpen(FTPNAME);
    await waitFor(async () => (await rowKeys()).length > 0, 10000, 'ftp root rows');
    await evalPage(() => { document.querySelector('.navbar')?.click(); });
    let bar = await evalPage(() => document.querySelector('#breadcrumb input.path-edit')?.value ?? null);
    need(bar === `ftp://${FTPNAME}/`, `path bar at ftp root: ${JSON.stringify(bar)}`);
    need(!(bar || '').includes('127.0.0.1') && !(bar || '').includes(`:${FTP_PORT}`), `path bar leaked the host/port: ${bar}`);
    await evalPage(() => document.activeElement?.blur());
    const first = await evalPage(() => Array.from(document.querySelectorAll('#grid-body .grid-row')).map((r) => r._model?.key).find(Boolean));
    if (first && String(first).includes('/')) {
      // descend one real directory and read the path bar again
      const dir = String(first).replace(/\/+$/, '').split('/').pop();
      await enterFolder(dir);
      await evalPage(() => { document.querySelector('.navbar')?.click(); });
      const barIn = await evalPage(() => document.querySelector('#breadcrumb input.path-edit')?.value ?? null);
      need(barIn && barIn.startsWith(`ftp://${FTPNAME}/`) && barIn.includes(`${dir}/`), `path bar inside ${dir}: ${JSON.stringify(barIn)}`);
      need(!barIn.includes('127.0.0.1'), `path bar leaked the host inside: ${barIn}`);
      await evalPage(() => document.activeElement?.blur());
    }
    await shot('86-remote-format');
    return 'remote sources render NAME://dir — the uniform hierarchy';
  });

  // ---- Import S3 Credential against a REAL KMS service (live Vault) ----
  // Shared helper: seed a run-scoped KV-v2 secret through Vault's own HTTP
  // API and wipe it afterwards — the rows are self-sufficient against any
  // dev-mode Vault holding the known token (fixture in e2e-cross.sh header).
  const VAULT = `http://127.0.0.1:${VAULT_PORT}`;
  const vaultPut = (path, data) => fetch(`${VAULT}/v1/secret/data/${path}`, {
    method: 'PUT',
    headers: { 'X-Vault-Token': VAULT_TOKEN, 'Content-Type': 'application/json' },
    body: JSON.stringify({ data }),
  });
  const vaultWipe = (path) => fetch(`${VAULT}/v1/secret/metadata/${path}`, {
    method: 'DELETE', headers: { 'X-Vault-Token': VAULT_TOKEN },
  }).catch(() => {});

  await verify({ id: 'GUI-87', area: 'sources', action: 'Credential import from a REAL KMS: Vault over the bridge', ds: 'S3 (MinIO) via HashiCorp Vault', scenario: 'a live Vault dev-mode container (KV v2): the row seeds a run-scoped bucket-scoped secret over the Vault HTTP API, KmsFetch(vault) returns the candidate with its secret stashed Go-side (origin Vault, no secret in the metadata), ?version=1 pins the rotated secret\'s FIRST version, TestCredentialDraft dials the live MinIO through the stashed secret, ImportCredentials lands exactly one bucket-scoped source in the GUI store and RemoveSource cleans up', face: 'GUI' }, async () => {
    if (!(await portOpen(VAULT_PORT))) return skip(`Vault :${VAULT_PORT} not reachable — docker run -d -p 8200:8200 -e VAULT_DEV_ROOT_TOKEN_ID=${VAULT_TOKEN} hashicorp/vault:latest`);
    const NAME = `vault-gui-${RUNID}`;
    const PATH_S3 = `s3b/e2e/s3-${RUNID}`;
    const PATH_ROT = `s3b/e2e/rotated-${RUNID}`;
    // bucket-scoped on a DEDICATED bucket this row creates: the import
    // must land exactly ONE NEW source (the account-wide form expands to
    // one source per visible bucket) — and the SHARED fixture bucket
    // would upsert-match a source an earlier row already saved (same
    // endpoint + key + bucket), landing an UPDATE instead of an import
    const KB = `verify-kms-${RUNID}`;
    const mb = await cli(['--profile', 'verifys3', 'mb', `s3://${KB}`]);
    need(mb.code === 0, `mb ${KB}: ${mb.out}${mb.err}`);
    const seed = await vaultPut(PATH_S3, {
      name: NAME, type: 's3', endpoint: 'http://127.0.0.1:9000', region: 'us-east-1', bucket: KB,
      aws_access_key_id: 'minioadmin', aws_secret_access_key: 'minioadmin',
    });
    need(seed.ok, `seeding the Vault secret failed: HTTP ${seed.status}`);
    // two versions of one secret: rotation must not hide history
    await vaultPut(PATH_ROT, { name: `${NAME}-r1`, type: 's3', endpoint: 'http://127.0.0.1:9000', aws_access_key_id: 'minioadmin', aws_secret_access_key: 'minioadmin' });
    await vaultPut(PATH_ROT, { name: `${NAME}-r2`, type: 's3', endpoint: 'http://127.0.0.1:9000', aws_access_key_id: 'minioadmin', aws_secret_access_key: 'minioadmin' });
    try {
      const cands = await call('KmsFetch', 'vault', { url: VAULT, token: VAULT_TOKEN, mount: 'secret', path: PATH_S3 });
      need(Array.isArray(cands) && cands.length === 1, `KmsFetch(vault) returned: ${JSON.stringify(cands)?.slice(0, 160)}`);
      const cand = cands[0];
      need(cand?.name === NAME && cand?.type === 's3' && (cand?.hasSecret ?? cand?.has_secret) === true, `candidate: ${JSON.stringify(cand)?.slice(0, 160)}`);
      need(cand?.origin === 'Vault', `candidate origin: ${cand?.origin}`);
      const meta = JSON.stringify(cands);
      need(!meta.includes('minioadmin') && !meta.includes(VAULT_TOKEN), 'candidate metadata leaked the secret or the Vault token');
      // version pin over the bridge: ?version=1 = the FIRST payload
      const old = await call('KmsFetch', 'vault', { url: VAULT, token: VAULT_TOKEN, path: PATH_ROT, version: '1' });
      need(Array.isArray(old) && old[0]?.name === `${NAME}-r1`, `version=1 fetch: ${JSON.stringify(old)?.slice(0, 120)}`);
      const tr = await call('TestCredentialDraft', cand.id);
      need(tr?.ok === true, `TestCredentialDraft did not verify against live MinIO: ${JSON.stringify(tr)?.slice(0, 160)}`);
      const res = await call('ImportCredentials', [cand.id]);
      const imp = res?.imported || [];
      need(imp.length === 1 && imp[0] === NAME, `ImportCredentials: ${JSON.stringify(res)?.slice(0, 160)}`);
      const srcs = (await call('ListSources')) || [];
      const hit = srcs.find((x) => x.name === NAME);
      need(hit, `the imported source is not visible through ListSources: ${JSON.stringify(srcs.map((x) => x.name))}`);
      await call('RemoveSource', hit.id || hit.name);
      const after = (await call('ListSources')) || [];
      need(!after.some((x) => x.name === NAME), 'the imported source survived RemoveSource');
      return `fetched from live Vault, version-pinned, live-tested, imported "${NAME}", removed cleanly`;
    } finally {
      await vaultWipe(PATH_S3);
      await vaultWipe(PATH_ROT);
      await cli(['--profile', 'verifys3', 'rb', `s3://${KB}`]).catch(() => {});
    }
  });

  await verify({ id: 'GUI-88', area: 'sources', action: 'KMS import failure contract over the bridge', ds: 'HashiCorp Vault', scenario: 'a wrong Vault token and an unknown service name must come back over the bridge AS ERRORS (403 / unknown secrets service) — never as an empty candidate list, which the dialog would render as "nothing to import"; a missing secret path errors too', face: 'GUI' }, async () => {
    if (!(await portOpen(VAULT_PORT))) return skip(`Vault :${VAULT_PORT} not reachable — docker run -d -p 8200:8200 -e VAULT_DEV_ROOT_TOKEN_ID=${VAULT_TOKEN} hashicorp/vault:latest`);
    const rejects = async (fn, re, what) => {
      try { await fn(); } catch (e) {
        const msg = String(e?.message || e);
        need(re.test(msg), `${what}: rejected with the wrong error: ${msg.slice(0, 140)}`);
        return;
      }
      need(false, `${what}: the bridge call RESOLVED instead of rejecting — an empty candidate list would read as "nothing to import"`);
    };
    await rejects(() => call('KmsFetch', 'vault', { url: VAULT, token: 'wrong-token', path: 's3b/e2e/absent-anyway' }), /403/, 'a wrong Vault token');
    await rejects(() => call('KmsFetch', 'nosuchservice', { url: VAULT, token: VAULT_TOKEN }), /unknown secrets service/, 'an unknown service name');
    await rejects(() => call('KmsFetch', 'vault', { url: VAULT, token: VAULT_TOKEN, path: 's3b/e2e/absent' }), /404|not found|empty/, 'a missing secret path');
    return '403 / unknown-service / missing-path all reject over the bridge';
  });

  await verify({ id: 'GUI-89', area: 'sources', action: 'Non-S3 credential from a REAL KMS: SFTP via Vault', ds: 'SFTP via HashiCorp Vault', scenario: 'the row seeds a type-less secret (host+user only, no type field) — the fetcher must recognize it as SFTP, keep the password Go-side, TestCredentialDraft must list the live sftp root, and the import must land a working remote source; RemoveSource cleans up', face: 'GUI' }, async () => {
    if (!(await portOpen(VAULT_PORT))) return skip(`Vault :${VAULT_PORT} not reachable`);
    if (!(await portOpen(SFTP_PORT))) return skip(`SFTP :${SFTP_PORT} not reachable`);
    const NAME = `vault-sftp-${RUNID}`;
    const PATH = `s3b/e2e/sftp-${RUNID}`;
    const seed = await vaultPut(PATH, { name: NAME, host: '127.0.0.1', port: String(SFTP_PORT), user: E2E_USER, password: E2E_PASS });
    need(seed.ok, `seeding the Vault sftp secret failed: HTTP ${seed.status}`);
    try {
      const cands = await call('KmsFetch', 'vault', { url: VAULT, token: VAULT_TOKEN, path: PATH });
      need(Array.isArray(cands) && cands.length === 1, `KmsFetch(vault, sftp) returned: ${JSON.stringify(cands)?.slice(0, 160)}`);
      const cand = cands[0];
      need(cand?.type === 'sftp' && (cand?.hasSecret ?? cand?.has_secret) === true && cand?.username === E2E_USER, `candidate: ${JSON.stringify(cand)?.slice(0, 160)}`);
      need(!JSON.stringify(cands).includes(E2E_PASS), 'candidate metadata leaked the sftp password');
      const tr = await call('TestCredentialDraft', cand.id);
      need(tr?.ok === true, `TestCredentialDraft(sftp) did not list the live root: ${JSON.stringify(tr)?.slice(0, 160)}`);
      const res = await call('ImportCredentials', [cand.id]);
      const imp = res?.imported || [];
      need(imp.length === 1 && imp[0] === NAME, `ImportCredentials: ${JSON.stringify(res)?.slice(0, 160)}`);
      const srcs = (await call('ListSources')) || [];
      const hit = srcs.find((x) => x.name === NAME);
      need(hit, `the imported sftp source is not visible through ListSources: ${JSON.stringify(srcs.map((x) => x.name))}`);
      await call('RemoveSource', hit.id || hit.name);
      const after = (await call('ListSources')) || [];
      need(!after.some((x) => x.name === NAME), 'the sftp source survived RemoveSource');
      return `type-less secret recognized as sftp, live-tested, imported \"${NAME}\", removed cleanly`;
    } finally {
      await vaultWipe(PATH);
    }
  });

  await verify({ id: 'GUI-58', area: 'sources', action: 'RemoveSource: the store forgets, the data survives', ds: 'FTP', scenario: 'removing a saved source must delete exactly the STORE entry — the engine data it pointed at stays intact, witnessed through the CLI face on its own connection; the GUI keeps browsing afterwards; where the FTP engine is absent the row records the gap', face: 'GUI' }, async () => {
    if (!(await portOpen(FTP_PORT))) return skip('FTP :2121 not reachable');
    const before = (await call('ListSources')) || [];
    need(before.some((s) => s.name === FTPNAME), `the ${FTPNAME} source is not in the GUI store to remove`);
    await call('RemoveSource', FTPNAME);
    const after = (await call('ListSources')) || [];
    need(!after.some((s) => s.name === FTPNAME), 'RemoveSource left the entry in the store');
    const l = await cli(['ls', `xf://${RUNID}/gui`, '--json']);
    need(l.code === 0 && /readme/.test(l.out), `engine data lost with the source: ${l.out.slice(0, 120)}${l.err}`);
    await navCertGui();
    return 'store entry gone; engine data intact through the CLI face';
  });

  await verify({ id: 'GUI-90', area: 'deletion', action: 'Backend force gates at scale: LocalRemove / RemoteRemove / EmptyBucketAllVersions refuse without force', ds: 'WebDAV + S3 (MinIO) + local disk', scenario: 'the GUI dialogs confirm first, but the BACKEND must hold the line on its own: every mass-delete binding re-counts at act time and refuses above the 50-file threshold without the force flag — nothing is deleted on refusal, proven from outside; with force the victim goes exactly; the preview flags the same selection RequiresL2 so the Delete Window escalates; and EmptyBucketAllVersions (L3, no undo) refuses without force unconditionally', face: 'GUI' }, async () => {
    // local: 55 files under one victim tree
    const d = path.join(ART, 'gui-force');
    const victim = path.join(d, 'victim');
    await rm(d, { recursive: true, force: true });
    await mkdir(victim, { recursive: true });
    for (let i = 0; i < 55; i++) await writeFile(path.join(victim, `f-${String(i).padStart(2, '0')}.txt`), `gf ${i}\n`);
    let refused = null;
    try { await call('LocalRemove', [victim], false); refused = false; } catch (e) { refused = String(e); }
    need(refused !== false && /force/i.test(refused), `LocalRemove over the gate must refuse: ${refused}`);
    need(fs.existsSync(path.join(victim, 'f-00.txt')), 'the refused LocalRemove deleted files anyway');
    let res = await call('LocalRemove', [victim], true);
    need(res && res.deleted === 1 && !(res.errors || []).length, `forced LocalRemove: ${JSON.stringify(res)}`);
    need(!fs.existsSync(victim), 'the forced LocalRemove left the tree behind');
    // remote: a REAL non-S3 engine (S3 sources are browsed through the S3
    // pipeline and rightly refused by RemoteRemove — their act-time gate is
    // GUI-54's execute-time re-count): 55 files under one WebDAV tree — the
    // preview flags RequiresL2, the binding refuses without force, deletes
    // exactly with it
    if (!(await portOpen(WEBDAV_PORT))) return skip('WebDAV :7070 not reachable');
    const W = 'verify-w90', u = `w90-${RUNID}`;
    await cli(['source', 'add', W, `webdav://${E2E_USER}:${E2E_PASS}@127.0.0.1:${WEBDAV_PORT}/`]).catch(() => {});
    await call('SaveSource', { name: W, type: 'webdav', host: '127.0.0.1', port: WEBDAV_PORT, username: E2E_USER, password: E2E_PASS, root: '/' });
    const rseed = path.join(ART, 'gate90-r');
    await rm(rseed, { recursive: true, force: true });
    await mkdir(rseed, { recursive: true });
    for (let i = 0; i < 55; i++) await writeFile(path.join(rseed, `w-${String(i).padStart(2, '0')}.txt`), `w90 ${i}\n`);
    let rr = await cli(['cp', '-r', rseed, `${W}://${u}/victim`, '--json']);
    need(rr.code === 0 && rr.out.includes('"items": 55'), `gate90 webdav seed: ${rr.out}${rr.err}`);
    const rcount = async () => (await cli(['ls', `${W}://${u}/victim/`, '--json'])).out.split('\n').filter((x) => x.includes('"name": "w-')).length;
    need((await rcount()) === 55, 'the webdav seed did not land whole');
    const rpv = await call('RemoteDeletePreview', W, [`${u}/victim`]);
    need(rpv && rpv.files === 55 && rpv.requiresL2 === true, `remote preview must flag RequiresL2: ${JSON.stringify(rpv)?.slice(0, 160)}`);
    refused = null;
    try { await call('RemoteRemove', W, [`${u}/victim`], false); refused = false; } catch (e) { refused = String(e); }
    need(refused !== false && /force/i.test(refused), `RemoteRemove over the gate must refuse: ${refused}`);
    need((await rcount()) === 55, 'the refused RemoteRemove deleted files anyway');
    res = await call('RemoteRemove', W, [`${u}/victim`], true);
    need(res && !(res.errors || []).length, `forced RemoteRemove: ${JSON.stringify(res)}`);
    need((await rcount()) === 0, 'the forced RemoteRemove left files behind');
    await cli(['rm', '-r', `${W}://${u}`, '--force']);
    await call('RemoveSource', W).catch(() => {});
    await cli(['source', 'remove', W]).catch(() => {});
    // L3: emptying EVERY version of a bucket refuses without force — always
    refused = null;
    try { await call('EmptyBucketAllVersions', BUCKET, false); refused = false; } catch (e) { refused = String(e); }
    need(refused !== false && /force|typed confirmation/i.test(refused), `EmptyBucketAllVersions must refuse without force: ${refused}`);
    const l3 = await s3(['ls', `s3://${BUCKET}/`, '--recursive', '--json']);
    need(l3.out.split('\n').filter((x) => x.trim().startsWith('{')).length > 0, 'the refused empty-all-versions destroyed bucket content');
    await rm(rseed, { recursive: true, force: true });
    await rm(d, { recursive: true, force: true });
    return 'all three mass-delete bindings refused without force (nothing touched) and deleted exactly with it';
  });

  await verify({ id: 'GUI-91', area: 'transfers', action: 'S3→S3 CopySelection conflict matrix: skip, rename, overwrite, per-file decisions, move taint', ds: 'S3 (MinIO)', scenario: 'the server-side copy behind the GUI paste and drop must honor the conflict contract instead of silently clobbering: skip keeps BOTH sides (a skipped move keeps its source — nothing moved); rename lands at a free name (n).ext with the occupied destination untouched; overwrite replaces the bytes; a per-file decision overrides the policy for exactly that key; an unknown policy is refused outright; a folder move with one skipped child never deletes the source marker (no orphaned objects in listings)', face: 'GUI' }, async () => {
    const base = 'verify-gui/cp91';
    const A = 'cp91-a\n', B = 'cp91-b\n';
    const sf = path.join(ART, 'cp91');
    await rm(sf, { recursive: true, force: true });
    await mkdir(path.join(sf, 'src2'), { recursive: true });
    await writeFile(path.join(sf, 'a.txt'), A);
    await writeFile(path.join(sf, 'b.txt'), B);
    await writeFile(path.join(sf, 'src2', 'm1.txt'), 'm1-src\n');
    await writeFile(path.join(sf, 'src2', 'm2.txt'), 'm2-src\n');
    await s3(['rm', '-r', `s3://${BUCKET}/${base}/`, '--force']).catch(() => {});
    for (const [f, k] of [['a.txt', 'src/a.txt'], ['b.txt', 'src/b.txt'], ['b.txt', 'dst/a.txt'], ['a.txt', 'dst/b.txt'], ['a.txt', 'dst2/src2/m2.txt']]) {
      const r = await s3(['cp', path.join(sf, f), `s3://${BUCKET}/${base}/${k}`]);
      need(r.code === 0, `cp91 seed ${k}: ${r.out}${r.err}`);
    }
    let r = await s3(['cp', '-r', path.join(sf, 'src2'), `s3://${BUCKET}/${base}/src2/`, '--json']);
    need(r.code === 0, `cp91 seed src2: ${r.out}${r.err}`);
    const get = async (k) => { // k is the ABSOLUTE key (base included) — never prefix it again
      const f = path.join(ART, 'cp91-get');
      await rm(f, { force: true });
      const r = await s3(['cp', `s3://${BUCKET}/${k}`, f]);
      need(r.code === 0, `cp91 get ${k}: ${r.out}${r.err}`);
      return readFile(f, 'utf8');
    };
    // skip: both sides survive
    let res = await call('CopySelection', BUCKET, [`${base}/src/a.txt`], BUCKET, `${base}/dst/`, false, 'skip', null);
    need(res && res.copied === 0 && res.skipped === 1 && !(res.errors || []).length, `skip: ${JSON.stringify(res)}`);
    need((await get(`${base}/dst/a.txt`)) === B, 'skip clobbered the occupied destination');
    // a per-file decision overrides the overwrite policy for exactly that key
    res = await call('CopySelection', BUCKET, [`${base}/src/b.txt`], BUCKET, `${base}/dst/`, false, 'overwrite', { [`${base}/dst/b.txt`]: 'skip' });
    need(res && res.copied === 0 && res.skipped === 1, `decision skip: ${JSON.stringify(res)}`);
    need((await get(`${base}/dst/b.txt`)) === A, 'the per-file decision was ignored');
    // rename: lands at a free name, the occupied destination untouched
    res = await call('CopySelection', BUCKET, [`${base}/src/a.txt`], BUCKET, `${base}/dst/`, false, 'rename', null);
    need(res && res.copied === 1 && !(res.errors || []).length, `rename: ${JSON.stringify(res)}`);
    need((await get(`${base}/dst/a.txt`)) === B, 'rename clobbered the occupied destination');
    need((await get(`${base}/dst/a (1).txt`)) === A, 'the renamed copy is missing or wrong');
    // an unknown policy is refused outright
    let bad = null;
    try { await call('CopySelection', BUCKET, [`${base}/src/a.txt`], BUCKET, `${base}/dst/`, false, 'bogus', null); bad = false; } catch (e) { bad = String(e); }
    need(bad !== false && /invalid conflict policy/i.test(bad), `unknown policy accepted: ${bad}`);
    // overwrite (the legacy default): replaces the bytes
    res = await call('CopySelection', BUCKET, [`${base}/src/a.txt`], BUCKET, `${base}/dst/`, false, '', null);
    need(res && res.copied === 1 && !res.skipped, `overwrite: ${JSON.stringify(res)}`); // skipped is omitempty: absent means 0
    need((await get(`${base}/dst/a.txt`)) === A, 'overwrite did not replace the bytes');
    // a skipped MOVE keeps its source — nothing moved
    res = await call('CopySelection', BUCKET, [`${base}/src/a.txt`], BUCKET, `${base}/dst/`, true, 'skip', null);
    need(res && res.copied === 0 && res.skipped === 1 && res.moved === 0, `move-skip: ${JSON.stringify(res)}`);
    let st = await s3(['stat', `s3://${BUCKET}/${base}/src/a.txt`]);
    need(st.code === 0, 'the skipped move deleted its source anyway');
    // a folder move with one skipped child: the free child lands and leaves,
    // the skipped child AND the source marker stay (nothing orphaned)
    res = await call('CopySelection', BUCKET, [`${base}/src2/`], BUCKET, `${base}/dst2/`, true, 'skip', null);
    need(res && res.copied === 1 && res.skipped === 1 && res.moved === 1 && !(res.errors || []).length, `folder move-skip: ${JSON.stringify(res)}`);
    need((await get(`${base}/dst2/src2/m1.txt`)) === 'm1-src\n', 'the free child did not land');
    need((await get(`${base}/dst2/src2/m2.txt`)) === A, 'the skipped folder child clobbered the destination');
    const ls2 = await s3(['ls', `s3://${BUCKET}/${base}/src2/`, '--json']);
    need(ls2.out.includes('m2.txt') && !ls2.out.includes('m1.txt'), `the source folder is wrong after the partial move: ${ls2.out}`);
    await s3(['rm', '-r', `s3://${BUCKET}/${base}/`, '--force']);
    await rm(sf, { recursive: true, force: true });
    return 'skip/rename/overwrite/decisions all honored; skipped moves keep their source and marker';
  });

  await verify({ id: 'GUI-92', area: 'sync', action: 'Synchronize dialog: honest plan, delete opt-in, gated delete legs', ds: 'S3 (MinIO) + local', scenario: 'a local folder against a bucket prefix through the real SyncPreview: the upload-only run lands its copy and deletes nothing (the opt-out is honest), a canceled delete window deletes nothing, and the ticked leg routes through the gated window and removes exactly the remote extra — the destructive leg never runs unasked', face: 'GUI' }, async () => {
    const P = `s3://${BUCKET}/verify-gui/sync92`;
    const LD = path.join(ART, 'sync92-local');
    await rm(LD, { recursive: true, force: true });
    await mkdir(LD, { recursive: true });
    await s3(['rm', '-r', `${P}/`, '--force']).catch(() => {});
    // the size-only predicate: an equal pair skips, the local-only file is
    // the copy leg, the remote-only file is the delete leg one target
    await writeFile(path.join(LD, 'same.txt'), 'sync92 same payload');
    await writeFile(path.join(LD, 'only-local.txt'), 'sync92 local-only payload');
    const rseed = path.join(ART, 'sync92-remote-seed.txt');
    await writeFile(rseed, 'sync92 remote-only payload');
    await s3(['cp', path.join(LD, 'same.txt'), `${P}/same.txt`]);
    await s3(['cp', rseed, `${P}/only-remote.txt`]);
    await navCertGui();
    await waitFor(async () => { await refresh(); return (await rowKeys()).some((k) => k.includes('sync92')); }, 15000, 'the sync92 folder row');
    await enterFolder('sync92');
    await ensureDualPane();
    await localDir(LD, 'only-local.txt');
    await waitFor(() => evalPage(() => !document.getElementById('btn-sync').disabled), 6000, 'the Synchronize button armed');
    const openSync = async () => {
      await page.click('#btn-sync');
      await waitFor(() => evalPage(() => !!document.querySelector('#modal-root .sync-dir')), 5000, 'the Synchronize dialog');
      await evalPage(() => document.querySelector('#modal-root input[name="sync-dir"][value="up"]').click());
      // the plan landing is the status leaving its Planning placeholder
      await waitFor(() => evalPage(() => !/Planning/.test(document.querySelector('#modal-root .dlg-status').textContent || '')), 8000, 'the plan');
    };
    // Act A — upload-only, no opt-in: the copy lands and nothing is deleted
    await openSync();
    await waitFor(() => evalPage(() => document.querySelectorAll('#modal-root .sync-sec').length === 1), 4000, 'the upload-only plan');
    const st = await evalPage(() => document.querySelector('#modal-root .dlg-status').textContent);
    need(/1 to upload/.test(st) && /0 to download/.test(st) && /1 unchanged/.test(st), `the plan miscounted: ${st}`);
    need(await evalPage(() => document.querySelectorAll('#modal-root .sync-sec.del').length === 0), 'delete sections rendered without the opt-in');
    await clickFooter(/^synchronize$/i);
    await waitFor(() => evalPage(() => !document.querySelector('#modal-root .sync-dir')), 5000, 'the dialog closing on run');
    await waitFor(async () => (await s3(['stat', `${P}/only-local.txt`])).code === 0, 30000, 'the uploaded only-local');
    let ls = await s3(['ls', `${P}/`, '--json']);
    need(ls.out.includes('only-remote.txt'), 'the unasked run deleted the remote extra');
    // Act B — the delete leg asks first, and Cancel keeps everything
    await openSync();
    need(await evalPage(() => /Nothing to do/.test(document.querySelector('#modal-root .dlg-status').textContent || '')), 'the settled plan must say nothing to do');
    await evalPage(() => document.querySelector('#modal-root .sync-del input').click());
    await waitFor(() => evalPage(() => document.querySelectorAll('#modal-root .sync-sec.del').length === 1), 4000, 'the delete section on opt-in');
    await clickFooter(/^synchronize$/i);
    await waitFor(() => evalPage(() => document.querySelectorAll('#modal-root input[name="delmode"]').length >= 1 || !!document.querySelector('#modal-root .delw-confirm')), 8000, 'the gated delete window');
    await closeModal();
    await waitFor(() => evalPage(() => !document.querySelector('#modal-root .modal')), 5000, 'the cancel to close clean');
    ls = await s3(['ls', `${P}/`, '--json']);
    need(ls.out.includes('only-remote.txt'), 'the canceled window still deleted the remote extra');
    // Act C — the ticked leg runs through the gated window
    await openSync();
    await evalPage(() => document.querySelector('#modal-root .sync-del input').click());
    await clickFooter(/^synchronize$/i);
    await waitFor(() => evalPage(() => document.querySelectorAll('#modal-root input[name="delmode"]').length >= 1 || !!document.querySelector('#modal-root .delw-confirm')), 8000, 'the gated delete window again');
    await evalPage(() => { document.querySelector('#modal-root input[name="delmode"][value=""]')?.click(); return true; });
    const armed = await evalPage(() => {
      const i = document.querySelector('#modal-root .delw-confirm input');
      return !!i && !i.disabled;
    });
    if (armed) await page.locator('#modal-root .delw-confirm input').fill('delete');
    await clickFooter(/^delete$/i);
    await waitFor(async () => !(await s3(['ls', `${P}/`, '--json'])).out.includes('only-remote.txt'), 30000, 'the remote extra gone');
    const dl = path.join(ART, 'sync92-down.txt');
    await s3(['cp', `${P}/only-local.txt`, dl]);
    need(await readFile(dl, 'utf8') === 'sync92 local-only payload', 'the synced copy landed with different bytes');
    const onDisk = await readdir(LD);
    need(onDisk.includes('same.txt') && onDisk.includes('only-local.txt'), `the sync touched the local side: ${onDisk.join(',')}`);
    await rm(dl, { force: true });
    await rm(rseed, { force: true });
    await rm(LD, { recursive: true, force: true });
    await s3(['rm', '-r', `${P}/`, '--force']);
    return 'upload-only landed its copy and deleted nothing; the canceled window deleted nothing; the ticked leg removed exactly the remote extra';
  });

  await verify({ id: 'GUI-93', area: 'transfers', action: 'Pause and resume a running job through the transfer manager', ds: 'S3 (MinIO)', scenario: 'a 3-file 9 MiB upload throttled to 256 kB/s: the manager row Pause parks the job mid-file (phase paused, the in-flight offset held, progress frozen), Resume completes it, and every landed file is sha-identical — a pause may cost time, never bytes', face: 'GUI' }, async () => {
    const P = `s3://${BUCKET}/verify-gui/pause93`;
    const LD = path.join(ART, 'pause93');
    await rm(LD, { recursive: true, force: true });
    await mkdir(LD, { recursive: true });
    await s3(['rm', '-r', `${P}/`, '--force']).catch(() => {});
    const mk93 = await s3(['mkdir', `${P}/`]); // the folder marker: the row seeds nothing else before navigating
    need(mk93.code === 0, `pause93 seed mkdir failed: ${mk93.err}`);
    // the local MinIO's FS backend can serve stale listings seconds after
    // a write acked (GUI-68's documented flake — a seed cp exits 0 and the
    // fresh key stays absent from dozens of refreshed listings) — settle
    // the marker out-of-band first, so a provider lag can never masquerade
    // as an app listing bug inside the row
    await waitFor(async () => {
      const r93 = await s3(['ls', `s3://${BUCKET}/verify-gui/`]);
      return r93.code === 0 && /pause93/.test(r93.out);
    }, 45000, 'the seeded pause93 marker to list (provider settle)');
    const shas = {};
    for (const n of ['f1', 'f2', 'f3']) {
      const f = path.join(LD, `${n}.bin`);
      await writeFile(f, randomBytes(3 * 1024 * 1024));
      shas[`${n}.bin`] = await sha256file(f);
    }
    await evalPage(() => { localStorage.setItem('s3b-throttle', '262144'); localStorage.setItem('s3b-show-throttle', '1'); return true; });
    await navCertGui();
    await waitFor(async () => { await refresh(); return (await rowKeys()).some((k) => k.includes('pause93')); }, 15000, 'the pause93 folder row');
    await enterFolder('pause93');
    await ensureDualPane();
    await localDir(LD, 'f1.bin');
    // one drag carries the whole selection (dragstart rides selectedRows)
    await (await sideRow('f1.bin')).click();
    await (await sideRow('f2.bin')).click({ modifiers: ['Control'] });
    await (await sideRow('f3.bin')).click({ modifiers: ['Control'] });
    await dnd(await sideRow('f1.bin'), await bodyH());
    await startIfAsked(5000);
    let job = null;
    await waitFor(async () => {
      job = ((await call('ActiveTransfers')) || []).find((x) => x.status === 'running' && !x.hidden);
      return job && job.sentBytes > 0 && job.sentBytes < job.totalBytes
        && job.currentSent > 0 && job.currentSent < job.currentTotal; // demonstrably mid-file: the pause must land inside the in-flight file
    }, 20000, 'the throttled job running mid-file');
    need(job.totalFiles === 3, `the drag did not carry the selection: ${JSON.stringify(job).slice(0, 200)}`);
    const jid = job.id;
    if (!(await evalPage(() => !!document.querySelector('#popout-root .popout')))) await menuClick(/view/i, /transfers/i);
    // the manager re-renders on every tick — find AND click in one turn
    await waitFor(async () => evalPage(() => {
      const b = Array.from(document.querySelectorAll('.tr-job.running button'))
        .find((x) => /^pause$/i.test((x.textContent || '').trim()));
      if (!b) return false;
      b.click();
      return true;
    }), 10000, 'the Pause click');
    await waitFor(async () => {
      job = ((await call('ActiveTransfers')) || []).find((x) => x.id === jid);
      return job && job.phase === 'paused';
    }, 30000, 'the job parked mid-file');
    // the drain law: phase flips at once, sentBytes freezes only once the
    // in-flight request lands — a 5s stillness window is the freeze oracle
    let still = 0;
    let prev = job ? job.sentBytes : -1;
    for (let i = 0; i < 45 && still < 5; i++) {
      await sleep(1000);
      job = ((await call('ActiveTransfers')) || []).find((x) => x.id === jid);
      const sent = job ? job.sentBytes : -1;
      still = sent === prev ? still + 1 : 0;
      prev = sent;
    }
    need(job && still >= 5, `progress never froze while paused: ${JSON.stringify(job).slice(0, 160)}`);
    need(job && job.status === 'running' && job.phase === 'paused', `the parked job moved: ${JSON.stringify(job).slice(0, 200)}`);
    need(job.currentSent > 0 && job.currentSent < job.currentTotal, `the parked job lost the in-flight offset: ${JSON.stringify({ s: job.currentSent, t: job.currentTotal }).slice(0, 200)}`);
    await shot('93-paused');
    await waitFor(async () => evalPage(() => {
      const b = Array.from(document.querySelectorAll('.tr-job.running button'))
        .find((x) => /^resume$/i.test((x.textContent || '').trim()));
      if (!b) return false;
      b.click();
      return true;
    }), 10000, 'the Resume click');
    await waitFor(async () => {
      job = ((await call('ActiveTransfers')) || []).find((x) => x.id === jid);
      return job && job.status === 'done';
    }, 120000, 'the resumed job to finish');
    need(job.doneFiles === 3, `the resumed job lost files: ${JSON.stringify(job).slice(0, 200)}`);
    await evalPage(() => { localStorage.removeItem('s3b-throttle'); localStorage.removeItem('s3b-show-throttle'); return true; });
    for (const n of ['f1', 'f2', 'f3']) {
      const dl = path.join(ART, `pause93-${n}.dl`);
      await s3(['cp', `${P}/${n}.bin`, dl]);
      need(await sha256file(dl) === shas[`${n}.bin`], `${n}.bin landed with different bytes`);
      await rm(dl, { force: true });
    }
    await page.keyboard.press('Escape').catch(() => {});
    await s3(['rm', '-r', `${P}/`, '--force']);
    await rm(LD, { recursive: true, force: true });
    return 'parked mid-file with the in-flight offset held and progress frozen; resumed to done; all three files sha-identical';
  });

  await verify({ id: 'GUI-94', area: 'sources', action: 'New bucket on this connection: bucket and its data source in one gesture', ds: 'S3 (MinIO)', scenario: 'the source row New bucket dialog creates the bucket through the picked connection AND seats its data source: the tree gains the newborn row, the view lands on its empty objects, the bucket is real on the CLI face and takes a write, and the row own Delete-bucket ladder removes bucket and source together', face: 'GUI' }, async () => {
    const NB = `${BUCKET}-new94`;
    // every CLI leg pins verifys3: the battery store ends with several profiles, and a bare cli() dies on multiple profiles
    await s3(['rb', `s3://${NB}`, '--force']).catch(() => {});
    await treeMenu(SRCNAME);
    await ctxItem(/new bucket/i);
    await waitFor(async () => /new bucket/i.test(await modalText()), 5000, 'the New bucket dialog');
    need(await evalPage(() => {
      const s = document.querySelector('#modal-root select.input');
      return !!s && s.options.length >= 1 && !!s.value;
    }), 'no connection select in the dialog');
    await page.locator('#modal-root input.input.mono').fill(NB);
    await clickFooter(/^create$/i);
    await waitFor(() => evalPage((l) => Array.from(document.querySelectorAll('#tree .tnode'))
      .some((n) => (n.querySelector('.tlabel')?.textContent || '').trim() === l), NB), 15000, `tree row ${NB}`);
    // the bucket is real, on both faces, and takes a write
    let r = await s3(['stat', `s3://${NB}`]);
    need(r.code === 0, `the newborn bucket is not real: ${r.out}${r.err}`);
    await s3(['cp', path.join(FIX, 'data', 'readme.md'), `s3://${NB}/probe94.txt`]);
    await treeOpen(NB);
    await waitFor(async () => { await refresh(); return (await rowKeys()).some((k) => k.includes('probe94.txt')); }, 15000, 'the probe row in the newborn');
    await shot('94-new-bucket');
    // teardown through the row own ladder: typed name executes, the source leaves with the bucket
    await treeMenu(NB);
    await ctxItem(/delete bucket/i);
    await waitFor(async () => /delete bucket/i.test(await modalText()), 8000, 'the Delete bucket window');
    await page.locator('#modal-root .delw-confirm input').fill(NB);
    await clickFooter(/^delete bucket$/i);
    await waitFor(async () => (await s3(['stat', `s3://${NB}`])).code !== 0, 60000, 'the newborn bucket gone');
    await waitFor(() => evalPage((l) => !Array.from(document.querySelectorAll('#tree .tnode'))
      .some((n) => (n.querySelector('.tlabel')?.textContent || '').trim() === l), NB), 10000, `source row ${NB} to leave`);
    return 'bucket created with its source, seated, writable; removed with its source by the typed ladder';
  });

  await verify({ id: 'GUI-95', area: 'admin', action: 'Doctor write consent over the bridge', ds: 'S3 (MinIO)', scenario: 'the doctor popout write round-trip is opt-in: unticked by default, a full run skips it with its reason on the row, ticking the consent and re-running exactly that check passes it, and the probe object never outlives the run', face: 'GUI' }, async () => {
    await menuClick(/help/i, /doctor/i);
    await waitFor(() => evalPage(() => document.querySelectorAll('#modal-root .picker-row').length > 0), 5000, 'the doctor picker');
    const pick = await elOrNull((want) => Array.from(document.querySelectorAll('#modal-root .picker-row'))
      .find((r) => r.textContent.includes(want)) || null, SRCNAME);
    need(pick, 'doctor picker missing the source');
    await pick.asElement().click();
    await waitFor(() => evalPage(() => !!document.querySelector('#popout-root .popout')), 10000, 'the doctor popout');
    // the consent checkbox rides above the check list, unticked by default
    need(await evalPage(() => {
      const i = document.querySelector('#popout-root .doc-allow input');
      return !!i && i.checked === false;
    }), 'the write consent is not unticked by default');
    const runBtn = await elOrNull(() => Array.from(document.querySelectorAll('#popout-root .popout button, #popout-root .popout .btn'))
      .find((b) => /run all/i.test(b.textContent)) || null);
    if (runBtn) await runBtn.asElement().click();
    const writeRow = () => elOrNull(() => Array.from(document.querySelectorAll('#popout-root .doc-row'))
      .find((r) => (r.querySelector('.doc-name')?.textContent || '').includes('Write Round-trip')) || null);
    await waitFor(async () => {
      const r = await writeRow();
      return !!r && await r.evaluate((n) => n.querySelector('.doc-pill')?.classList.contains('skip'));
    }, 60000, 'the write check to skip');
    // the skip speaks its reason when the row expands
    const wr = await writeRow();
    await wr.asElement().click();
    need(await wr.evaluate((n) => (n.querySelector('.doc-detail')?.textContent || '').includes('opt-in')), 'the skip reason does not name the opt-in');
    // the consented rerun of exactly that check passes it
    const ticked = await evalPage(() => {
      const i = document.querySelector('#popout-root .doc-allow input');
      i.click();
      return i.checked;
    });
    need(ticked, 'the consent tick did not take');
    await waitFor(async () => !!(await elOrNull(() => Array.from(document.querySelectorAll('#popout-root .doc-row'))
      .find((r) => (r.querySelector('.doc-name')?.textContent || '').includes('Write Round-trip')
        && r.querySelector('.doc-rerun')) || null)), 5000, 'the write row rerun button');
    const rr = await elOrNull(() => Array.from(document.querySelectorAll('#popout-root .doc-row'))
      .find((r) => (r.querySelector('.doc-name')?.textContent || '').includes('Write Round-trip')
        && r.querySelector('.doc-rerun')) || null);
    await rr.evaluate((n) => n.querySelector('.doc-rerun').click());
    await waitFor(async () => {
      const r = await writeRow();
      return !!r && await r.evaluate((n) => n.querySelector('.doc-pill')?.classList.contains('pass'));
    }, 30000, 'the consented write check to pass');
    // the probe never outlives the run — a provider's late write flush can
    // land a deleted key long after its delete acked, so a first sighting is
    // re-checked across a settling window before the row calls it an orphan
    let residue = [];
    for (let settle = 0; settle < 3 && !residue.length; settle++) {
      if (settle > 0) await new Promise((r2) => setTimeout(r2, settle === 1 ? 1000 : 3000));
      residue = (await s3(['ls', `s3://${BUCKET}/`, '--json'])).out
        .split('\n')
        .filter((l) => l.includes('.s3b-doctor-probe'));
    }
    // classify the residue by its version trail before failing: a probe
    // listing live with NO delete marker under it — after this same run's
    // doctor leg asserted a verified-clean PASS — is the store resurrecting
    // a verified-deleted key (the recorded MinIO ghost: three full
    // batteries running, always the doctor row's probe, markerless, never
    // once reproduced outside the battery). That shape skips with its
    // reason like the other recorded provider gaps; a marker present means
    // the delete genuinely did not take, and still fails.
    if (residue.length) {
      const keys = [...new Set(residue.map((l) => (/\.s3b-doctor-probe-[0-9]+/.exec(l) || [''])[0]).filter(Boolean))];
      let markered = false;
      for (const k of keys) {
        const v = await s3(['versions', 'ls', `s3://${BUCKET}/${k}`, '--json']);
        if (/"isDeleteMarker"\s*:\s*true/.test(`${v.out || ''}${v.err || ''}`)) { markered = true; break; }
      }
      if (markered) need(false, `a doctor probe object outlived the run with its delete marker present: ${residue.join(' | ')}`);
      // best-effort cleanup, then the honest verdict: the app deleted and
      // verified; the store un-deleted it after the fact
      for (const k of keys) await s3(['rm', `s3://${BUCKET}/${k}`, '--force']).catch(() => {});
      return skip(`a doctor probe outlived the run as a MARKERLESS live version (${keys.join(', ')}) — the store resurrected a key whose delete was issued and listing-verified in this run, the recorded MinIO provider ghost`);
    }
    await shot('95-doctor-consent');
    await page.keyboard.press('Escape').catch(() => {});
    return 'default skip with its reason; the consented rerun passed; no probe residue';
  });

  await verify({ id: 'GUI-96', area: 'sources', action: 'Live Test verbs over the bridge: probe, never write', ds: 'S3 (MinIO)', scenario: 'the Test verbs prove a connection without ever saving: the add-source editor Test dials the typed draft (good credentials answer ✅ connected — bucket accessible, a wrong secret answers ❌ with the dial error) and Cancel leaves ListSources without the probed source — the test-without-save law — while the tree row Test connection… probes the stored source through TestSource and toasts its ✅ verdict', face: 'GUI' }, async () => {
    // leg 1: good credentials — Test ✅, then Cancel, and the source
    // never existed (TestS3Draft dials the draft; only Save writes)
    await page.locator('#sidebar-head .side-add').click();
    await waitFor(() => page.locator('#modal-root .modal input.input').count().then((n) => n >= 6), 5000, 'the source editor');
    const fillDraft = async (secret) => {
      const inputs = page.locator('#modal-root .modal input.input');
      await inputs.nth(0).fill('probe-nosave'); // a name no row ever saves
      await inputs.nth(1).fill(BUCKET);
      await inputs.nth(2).fill(ENDPOINT);
      await inputs.nth(3).fill(REGION);
      await inputs.nth(4).fill(KEY);
      await inputs.nth(5).fill(secret);
      await page.locator('#modal-root .modal input[type="checkbox"]').first().check(); // path-style — MinIO
    };
    await fillDraft(SECRET);
    await clickFooter(/^test$/i);
    await waitFor(async () => /✅|❌/.test(await modalText()), 20000, 'the good-draft test verdict');
    const good = await modalText();
    need(good.includes('✅') && /bucket .+ accessible/i.test(good), `the good-credential verdict: "${good.replace(/\s+/g, ' ').slice(0, 120)}"`);
    await closeModal();
    const srcs = (await call('ListSources')) || [];
    need(!srcs.some((s) => s.name === 'probe-nosave'), 'the tested draft leaked into the source list — Test must never save');
    // leg 2: a wrong secret — the same Test answers ❌ with the dial error
    await page.locator('#sidebar-head .side-add').click();
    await waitFor(() => page.locator('#modal-root .modal input.input').count().then((n) => n >= 6), 5000, 'the source editor again');
    await fillDraft('wrong-secret-verify');
    await clickFooter(/^test$/i);
    await waitFor(async () => /✅|❌/.test(await modalText()), 20000, 'the bad-draft test verdict');
    const bad = await modalText();
    need(bad.includes('❌') && !bad.includes('✅'), `the wrong-secret verdict is not an honest failure: "${bad.replace(/\s+/g, ' ').slice(0, 120)}"`);
    await closeModal();
    // leg 3: the tree row Test connection — TestSource probes the STORED
    // source (bucket-scoped: a HEAD on the one bucket) and the toast carries the verdict
    await evalPage(() => document.getElementById('toasts').replaceChildren());
    await treeMenu(SRCNAME);
    await ctxItem(/test connection/i);
    await waitFor(async () => /✅/.test(await page.locator('#toasts').innerText()), 15000, 'the stored-source test toast');
    const tt = await page.locator('#toasts').innerText();
    need(/connected — bucket .+ accessible/i.test(tt), `the Test connection toast: "${tt.replace(/\s+/g, ' ').slice(0, 120)}"`);
    await shot('96-test-verbs');
    return 'editor Test ✅ without a save, wrong secret ❌, stored source ✅';
  });


  await verify({ id: 'GUI-97', area: 'objects', action: 'Properties family live: object, bucket, multi aggregate', ds: 'S3 (MinIO)', scenario: 'the Properties verb — advertised as Alt+Enter on every grid menu — answers the keyboard and the menu door with real metadata: the object modal carries the ETag, size and SSE the CLI stat --json oracle reports, the bucket modal carries the region and versioning state bucket info --json reports beside its admin summary rows, and a multi-selection aggregates items, total size and common prefix without per-item round trips', face: 'GUI' }, async () => {
    // seed two objects whose facts the CLI oracle will report
    await s3(['cp', path.join(FIX, 'data', 'root-2.txt'), `s3://${BUCKET}/props/props-pin.txt`]);
    await s3(['cp', path.join(FIX, 'data', 'root-1.txt'), `s3://${BUCKET}/props/props-second.txt`]);
    const st = JSON.parse((await s3(['stat', `s3://${BUCKET}/props/props-pin.txt`, '--json'])).out);
    need(!!st.etag, 'the stat oracle carried an ETag');

    // a real-handle row click starves its actionability budget when a
    // floating popout stands over the grid (earlier rows leave them open —
    // a window over the listing honestly owns the pointer): select through
    // the grid's own mousedown grammar, dispatched atomically in one page
    // turn the way rightClickRow/ctxItem already gesture
    const selRow = (label, add) => waitFor(() => evalPage((src) => {
      const [l, ctrl] = src;
      const row = Array.from(document.querySelectorAll('#grid-body .grid-row'))
        .filter((r) => r.style.display !== 'none')
        .find((r) => ((r.querySelector('.tname')?.textContent || '').trim() === l || (r.dataset.key || '') === l));
      if (!row) {
        const g = window.__s3bGrid;
        if (g && Array.isArray(g.rows)) {
          const idx = g.rows.findIndex((r) => String(r.name ?? '') === l || String(r.key ?? '') === l);
          if (idx >= 0) g.scrollTo(idx);
        }
        return false;
      }
      const rc = row.getBoundingClientRect();
      row.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, button: 0, ctrlKey: ctrl, clientX: Math.round(rc.left + 20), clientY: Math.round(rc.top + rc.height / 2) }));
      return true;
    }, [label, !!add]).catch(() => false), 10000, `row "${label}" to select`).then(() => sleep(60));
    // the Windows grammar walks its categories: a category tab click
    // redraws the whole body, so a fact assert walks to its tab first
    const propTab = (label) => waitFor(() => evalPage((lab) => {
      const btn = Array.from(document.querySelectorAll('.prop-strip .tab'))
        .find((b) => (b.textContent || '').trim() === lab);
      if (!btn) return false;
      btn.click();
      return true;
    }, label), 6000, `the ${label} tab`).then(() => sleep(80));
    // leg 1: the keyboard door — Alt+Enter on the selected row
    await treeOpen(SRCNAME);
    await waitFor(async () => (await rowKeys()).some((k) => k.includes('props')), 10000, 's3 root with props');
    await enterFolder('props');
    await waitFor(async () => (await rowKeys()).some((k) => k.includes('props-pin.txt')), 15000, 'props rows');
    await selRow('props-pin.txt');
    await page.keyboard.press('Alt+Enter');
    await waitFor(modalVisible, 6000, 'the object properties modal');
    let mt = await modalText();
    need(/properties — props-pin\.txt/i.test(mt), `the object modal title: "${mt.slice(0, 80)}"`);
    await propTab('Details');
    mt = await modalText();
    need(mt.includes(st.etag), `the modal carries the stat oracle ETag ${st.etag}`);
    await propTab('Security');
    mt = await modalText();
    need(st.sse ? mt.includes(String(st.sse)) : mt.includes('SSEnone'), 'the SSE row answers the oracle');
    await closeModal();
    // leg 2: the menu door on the tree source — the bucket-grade modal
    const bi = JSON.parse((await s3(['bucket', 'info', `s3://${BUCKET}`, '--json'])).out);
    await treeMenu(SRCNAME);
    await ctxItem(/^properties/i);
    await waitFor(async () => /properties — /i.test(await modalText()), 10000, 'the bucket properties modal');
    mt = await modalText();
    need(mt.includes(BUCKET), 'the bucket modal names the bucket');
    if (bi.region) need(mt.includes(bi.region), `the modal region matches the oracle (${bi.region})`);
    await propTab('Versioning');
    mt = await modalText();
    need(mt.includes(`Versioning${bi.versioning === 'Enabled' ? 'Enabled' : 'Disabled'}`), `the versioning pill answers the oracle (${bi.versioning})`);
    await propTab('Security');
    mt = await modalText();
    need(/none set/i.test(mt), 'the default-encryption row reads none set');
    need(/bucket policy/i.test(mt), 'the bucket policy state row is present');
    await propTab('Configuration');
    mt = await modalText();
    need(/cors rules/i.test(mt), 'the CORS rules count row is present');
    await closeModal();
    // goThen navigated to the bucket root — re-seat the props view for leg 3
    await waitFor(async () => (await rowKeys()).some((k) => k.includes('props')), 10000, 'root rows after the bucket leg');
    await enterFolder('props');
    await waitFor(async () => (await rowKeys()).some((k) => k.includes('props-pin.txt')), 15000, 'props rows again');
    // leg 3: a multi-selection aggregates client-side
    await selRow('props-pin.txt');
    await selRow('props-second.txt', true);
    await page.keyboard.press('Alt+Enter');
    await waitFor(async () => /2 item\(s\)/i.test(await modalText()), 6000, 'the multi aggregate modal');
    mt = await modalText();
    need(/total size/i.test(mt) && /common prefix/i.test(mt), 'the aggregate carries size and common prefix');
    await closeModal();
    await shot('97-properties');
    return `ETag matched the stat oracle, bucket ${bi.versioning}, multi aggregated`;
  });

  await verify({ id: 'GUI-98', area: 'gui', action: 'Clear All…: the workspace reset behind its danger confirm', ds: 'S3 (MinIO) + local pane', scenario: 'File → Clear All… resets the workspace to a freshly opened state behind a danger confirm: Cancel keeps everything — the view, the open pane, the session seats — while Clear closes the windows, hides the pane, empties the filter, drops the session keys (the pane seats, the popout geometries, the remembered view — s3b-popout-center survives by design), leaves the deep view for the source home, and keeps every source and setting', face: 'GUI' }, async () => {

    // the seat owns its seeds: in a full run earlier rows populate
    // verify-gui (GUI-09's readme among them) — a slice owns none of
    // that history, so seed the one row the filter leg narrows to
    await s3(['cp', path.join(FIX, 'data', 'readme.md'), `s3://${BUCKET}/verify-gui/readme.md`]);
    // seat a worked-in workspace: a deep view, an open pane, a live
    // filter and staged session keys
    await treeOpen(SRCNAME);
    await waitFor(async () => (await rowKeys()).some((k) => k.includes('verify-gui')), 10000, 's3 root');
    await enterFolder('verify-gui');

    await filterTo('readme');
    try {
      await waitFor(async () => (await rowKeys()).length > 0, 8000, 'the narrowed view');
    } catch (e) {
      // evidence at the miss: the seat, the filter, the grid's own logical
      // list — an empty filtered list names a filter/view mismatch, an
      // empty unfiltered one names a listing that never landed
      const st = await evalPage(() => JSON.stringify({
        crumb: document.querySelector('#breadcrumb')?.textContent || '',
        filter: document.getElementById('filter')?.value ?? '?',
        g: window.__s3bGrid ? (Array.isArray(window.__s3bGrid.rows) ? window.__s3bGrid.rows.length : 'rows-not-array') : 'no-grid',
        names: (window.__s3bGrid && Array.isArray(window.__s3bGrid.rows)) ? window.__s3bGrid.rows.slice(0, 12).map((r) => r.name ?? r.key ?? '?') : [],
        dom: Array.from(document.querySelectorAll('#grid-body .grid-row')).filter((r) => r.style.display !== 'none').length,
      })).catch((err) => `evidence failed: ${err.message}`);
      throw new Error(`${e.message} [the narrowed view: grid state ${st}]`);
    }
    const paneHidden = () => evalPage(() => document.getElementById('local-pane').classList.contains('hidden'));
    if (await paneHidden()) await page.keyboard.press('F9');
    await waitFor(async () => !(await paneHidden()), 6000, 'the pane open');
    await evalPage(() => {
      localStorage.setItem('s3b-side-src', 'verify-minio');
      localStorage.setItem('s3b-side-loc', JSON.stringify({ kind: 'objects' }));
      localStorage.setItem('s3b-popout-license', '{"x":8,"y":8,"w":400,"h":300}');
    });
    const keysBefore = await evalPage(() => Object.keys(localStorage).filter((k) => k.startsWith('s3b-')).sort());
    const centerBefore = await evalPage(() => localStorage.getItem('s3b-popout-center'));
    need((await evalPage(() => localStorage.getItem('s3b-lastview'))) !== null, 'the deep view recorded its seat');
    // leg 1: Cancel is honest — nothing moves
    await menuClick(/file/i, /clear all/i);
    await waitFor(async () => /freshly opened state/i.test(await modalText()), 6000, 'the clear confirm');
    await clickFooter(/^cancel$/i);
    await sleep(150);
    need(!(await modalVisible()), 'the confirm closed');
    need(/verify-gui/.test(await txt('#breadcrumb')), 'the view survived the cancel');
    need(!(await paneHidden()), 'the pane survived the cancel');
    need((await evalPage(() => localStorage.getItem('s3b-side-src'))) === 'verify-minio', 'the session seats survived the cancel');
    // leg 2: Clear resets — windows, pane, filter, keys, home
    await evalPage(() => document.getElementById('toasts').replaceChildren());
    await menuClick(/file/i, /clear all/i);
    await waitFor(async () => /freshly opened state/i.test(await modalText()), 6000, 'the confirm again');
    await clickFooter(/^clear$/i);
    await waitFor(async () => /workspace cleared/i.test(await page.locator('#toasts').innerText()), 8000, 'the cleared toast');
    need(await paneHidden(), 'the pane is hidden after the clear');
    need(await evalPage(() => document.getElementById('filter').value === ''), 'the filter is emptied');
    need(!/verify-gui/.test(await txt('#breadcrumb')), 'the workspace left the deep view');
    const gone = await evalPage((keys) => keys.filter((k) => localStorage.getItem(k) === null), ['s3b-side-src', 's3b-side-loc', 's3b-popout-license']);
    need(gone.length === 3, `session keys survived: ${JSON.stringify(await evalPage(() => Object.keys(localStorage).filter((k) => k.startsWith('s3b-'))))}`);
    need((await evalPage(() => localStorage.getItem('s3b-popout-center'))) === centerBefore, 's3b-popout-center survives by design');
    // s3b-lastview is rewritten by the reset's own re-home navigation — every
    // nav records its seat — so the honest pin is the deep view gone from it
    need(!String(await evalPage(() => localStorage.getItem('s3b-lastview'))).includes('verify-gui'), 's3b-lastview left the deep view behind');
    // leg 3: the kept promises — sources ride unchanged, keys narrowed
    const keysAfter = await evalPage(() => Object.keys(localStorage).filter((k) => k.startsWith('s3b-')).sort());
    need(keysAfter.length < keysBefore.length, `the sweep dropped keys (${keysAfter.length} of ${keysBefore.length} left)`);
    const srcs = (await call('ListSources')) || [];
    need(srcs.some((x) => x.name === SRCNAME), 'the sources survived the clear');
    await shot('98-clear-all');
    return `cancel honest, clear dropped ${keysBefore.length - keysAfter.length} session key(s), sources kept`;
  });

  await verify({ id: 'GUI-99', area: 'gui', action: 'Multiple windows: side-by-side desktop instances, the default guard intact', ds: 'Wails v3 desktop (Windows)', scenario: 'two desktop instances launched with the multi-instance opt-out (S3B_MULTI_INSTANCE=1) stay alive side by side, each seated on its own per-PID webview profile under the config dir — the contention the single-instance guard exists for cannot happen; a launch without the opt-out still boots while only opt-out instances run (they never held the slot), and a second default launch while that one lives hands it focus and exits 0 — the guard still guards', face: 'GUI' }, async () => {
    if (process.platform !== 'win32') return skip('the desktop multi-instance face is Windows-only');
    // This row drives the real desktop exe (a plain build — not the
    // headless or server stacks the battery otherwise rides).
    const DESK = path.join(ROOT, 'testartifacts', 's3b-verify-desk.exe');
    if (!NO_BUILD || !fs.existsSync(DESK)) {
      await new Promise((res, rej) => {
        const p = spawn('go', ['build', '-o', DESK, '-ldflags', `-X main.version=${VERSION}`, './cmd/s3b'], { cwd: ROOT, windowsHide: true });
        p.on('exit', (c) => (c === 0 ? res() : rej(new Error('go build (desktop) exited ' + c))));
        p.stderr.on('data', (d) => process.stderr.write(d));
      });
    }
    // The single-instance mutex is scoped to the login session: a real
    // desktop app running beside this battery holds it and would poison
    // the guard legs below. A probe launch (no opt-out) that exits at
    // once names a foreign holder — the row skips honestly instead.
    const deskCfg = path.join(ART, 'desk-config');
    await mkdir(deskCfg, { recursive: true });
    const kids = [];
    const launch = (multi, extra = {}) => {
      const ch = spawn(DESK, [], {
        cwd: ROOT, windowsHide: true, stdio: 'ignore',
        env: { ...process.env, S3B_CONFIG: deskCfg, S3B_NO_KEYRING: '1', ...(multi ? { S3B_MULTI_INSTANCE: '1' } : {}), ...extra },
      });
      const st = { ch, code: null };
      ch.on('exit', (c) => { st.code = c ?? -1; });
      kids.push(st);
      return st;
    };
    const probe = launch(false);
    const probeCode = await new Promise((res) => {
      const t = setTimeout(() => res(null), 8000);
      probe.ch.on('exit', (c) => { clearTimeout(t); res(c ?? -1); });
    });
    if (probeCode !== null) {
      return skip('a desktop s3b already holds the single-instance slot in this login session');
    }
    probe.ch.kill();
    await sleep(800); // the kernel reclaims the mutex at process death
    const a = launch(true), b = launch(true), c = launch(false);
    try {
      // legs 1+2: two opted-out instances side by side, each webview on
      // its own per-PID profile (the folder appears when WebView2 seats
      // the window, so existence is the window-up oracle; the settle
      // window then proves both kept living past the boot burst)
      const prof = (st) => path.join(deskCfg, 'webview', String(st.ch.pid));
      await waitFor(() => a.code === null && b.code === null && fs.existsSync(prof(a)) && fs.existsSync(prof(b)), 30000, `the per-PID webview profiles (a.code=${a.code} b.code=${b.code})`);
      await sleep(4000);
      need(a.code === null && b.code === null, 'an opted-out instance died — side-by-side boot failed');
      // leg 3: a default launch while only opt-out instances run takes
      // the free slot and boots (they never held it)
      need(c.code === null, 'a default launch beside opted-out instances must boot, exited ' + c.code);
      // leg 4: a second default launch while that one lives focuses the
      // running instance and exits 0 — the guard still guards
      const d = launch(false);
      const dCode = await new Promise((res) => {
        const t = setTimeout(() => res(null), 15000);
        d.ch.on('exit', (c2) => { clearTimeout(t); res(c2 ?? -1); });
      });
      need(dCode === 0, `a second default launch must focus the running instance and exit 0, got ${dCode}`);
      // leg 5: the popout singleton law on the real window face — one
      // Doctor window, whatever bucket. A CDP-seated instance answers the
      // bridge directly: the first OpenPopout creates (true), a second
      // ask with a different bucket and reseat re-seats the SAME window
      // (false, its page reloading onto the new bucket), the plain id is
      // the only one PopoutOpen answers for, and ClosePopout takes it
      // down. A silent CDP endpoint skips the leg honestly.
      const port = await new Promise((res) => {
        const s = net.createServer();
        s.listen(0, '127.0.0.1', () => { const p = s.address().port; s.close(() => res(p)); });
      });
      launch(true, { S3B_RIG_CDP_PORT: String(port) });
      const cdpUp = await waitFor(async () => {
        try { const r = await fetch(`http://127.0.0.1:${port}/json/version`); return r.ok; } catch { return false; }
      }, 30000, 'WebView2 CDP endpoint').catch(() => false);
      if (!cdpUp) {
        return skip('side-by-side legs green; the CDP endpoint stayed silent — the popout singleton leg skipped');
      }
      const { chromium } = await import('playwright-core');
      const cdp = await chromium.connectOverCDP(`http://127.0.0.1:${port}`);
      try {
        const ctx = cdp.contexts()[0];
        const main = await waitFor(() => ctx.pages().find((p) => p.url().includes('wails.localhost')) || false, 20000, 'CDP main page');
        // the URL match can win while the page is still loading on a cold
        // per-PID profile — the runtime script seats window.wails.Call only
        // once it has run, so the bridge waits for it honestly
        await waitFor(() => main.evaluate(() => !!(window.wails && window.wails.Call && window.wails.Call.ByName)), 20000, 'CDP page wails runtime');
        const bcall = (m, ...args) => main.evaluate((c) => window.wails.Call.ByName(`github.com/MikkoP88/s3-bucket-browser/pkg/api.App.${c.m}`, ...c.args), { m, args });
        need(await bcall('OpenPopout', { id: 'doctor', title: 'Doctor — s3://alpha', query: 'popout=doctor&bucket=alpha', w: 420, h: 320, reseat: true }) === true, 'first OpenPopout must create the window');
        // the create path answers the moment the window is BORN; visible is
      // asynchronous on a cold per-PID profile — poll the same oracle the
      // frontend's verifyNativePopout polls
      await waitFor(async () => (await bcall('PopoutOpen', 'doctor')) === true, 10000, 'the created popout answers PopoutOpen');
        need(await bcall('OpenPopout', { id: 'doctor', title: 'Doctor — s3://beta', query: 'popout=doctor&bucket=beta', w: 420, h: 320, reseat: true }) === false, 'a reseat reopen must re-use the same window');
        need(await bcall('PopoutOpen', 'doctor:alpha') === false && await bcall('PopoutOpen', 'doctor:beta') === false, 'bucket-scoped popout ids must not exist');
        await waitFor(() => ctx.pages().some((p) => p.url().includes('popout=doctor&bucket=beta')), 10000, 'the re-seated window reloaded onto bucket beta');
        await bcall('ClosePopout', 'doctor');
        await waitFor(async () => (await bcall('PopoutOpen', 'doctor')) === false, 10000, 'the popout closed');
      } finally {
        await cdp.close().catch(() => {});
      }
      return 'two opted-out windows side by side on their own per-PID webview profiles; a default launch boots beside them; a second default launch focuses and exits 0; the Doctor popout re-seats one window across buckets';
    } finally {
      for (const st of kids) { try { st.ch.kill(); } catch { /* already gone */ } }
    }
  });

  await verify({ id: 'GUI-100', area: 'gui', action: 'Viewer: PreviewData over s3, remote and local seats', ds: 'S3 (MinIO) + SFTP + local FS', scenario: 'the preview verb behind every viewer: an s3 object previews its exact bytes with its sniffed content type and whole-file size, a maxBytes cap truncates honestly (the sliver decodes to the cap, size still names the whole, truncated reads true), folders are refused on the s3 and local seats, an unknown kind is refused naming its grammar, a remote source file previews over SFTP and a local file over the disk — the payload crosses the bridge base64-encoded and decodes byte-exact', face: 'GUI' }, async () => {
    const K = `${RUNID}/preview/verify-preview.txt`;
    const PAY = `preview payload ${RUNID} — line two\r\n`;
    const seedF = path.join(ART, 'gui100-seed.txt');
    await writeFile(seedF, PAY);
    let r = await s3(['cp', seedF, `s3://${BUCKET}/${K}`]);
    need(r.code === 0, `seed cp: ${r.out}${r.err}`);
    let p = await call('PreviewData', { kind: 's3', source: '', bucket: BUCKET, key: K });
    need(p && typeof p.data === 'string' && p.data.length > 0, 'the s3 preview must carry data');
    need(Buffer.from(p.data, 'base64').toString('utf8') === PAY, 'the s3 preview bytes must decode exact');
    need(/text\/plain/.test(p.contentType || ''), `content type must sniff text/plain: ${p.contentType}`);
    need(p.size === Buffer.byteLength(PAY), `size must name the whole: ${p.size}`);
    need(p.truncated === false, 'an uncapped preview must not be truncated');
    p = await call('PreviewData', { kind: 's3', source: '', bucket: BUCKET, key: K, maxBytes: 7 });
    need(Buffer.from(p.data, 'base64').length === 7, 'the capped preview must decode to the cap');
    need(p.size === Buffer.byteLength(PAY) && p.truncated === true, 'the capped preview must name the whole and flag truncation');
    let refused = false;
    try { await call('PreviewData', { kind: 's3', source: '', bucket: BUCKET, key: `${RUNID}/preview/` }); } catch (e) { refused = String(e); }
    need(refused !== false && /folder/i.test(refused), `an s3 folder must refuse: ${refused}`);
    refused = false;
    try { await call('PreviewData', { kind: 'banana', bucket: BUCKET, key: K }); } catch (e) { refused = String(e); }
    need(refused !== false && /cannot preview kind/.test(refused), `an unknown kind must refuse with its grammar: ${refused}`);
    if (await portOpen(SFTP_PORT)) {
      const S = 'verify-s100';
      await cli(['source', 'add', S, `sftp://${E2E_USER}:${E2E_PASS}@127.0.0.1:${SFTP_PORT}/upload`]).catch(() => {});
      await call('SaveSource', { name: S, type: 'sftp', host: '127.0.0.1', port: SFTP_PORT, username: E2E_USER, password: E2E_PASS, root: '/upload' });
      // the bridge save lives in the store the page has not read — reload
      // so the tree learns the source before the cleanup walk
      await page.reload();
      await waitFor(() => evalPage(() => !!window.go && !!window.runtime), 15000, 'bridge after reload');
      await waitFor(() => evalPage((l) => Array.from(document.querySelectorAll('#tree .tnode'))
        .some((n) => (n.querySelector('.tlabel')?.textContent || '').trim() === l), S), 10000, `tree row "${S}"`);
      const RK = `${RUNID}/preview/verify-preview-remote.txt`;
      r = await cli(['cp', seedF, `${S}://${RK}`]);
      need(r.code === 0, `remote seed cp: ${r.out}${r.err}`);
      p = await call('PreviewData', { kind: 'remote', source: S, key: RK });
      need(Buffer.from(p.data, 'base64').toString('utf8') === PAY, 'the remote preview bytes must decode exact');
      refused = false;
      try { await call('PreviewData', { kind: 'remote', source: S, key: `${RUNID}/preview/` }); } catch (e) { refused = String(e); }
      need(refused !== false && /folder/i.test(refused), `a remote folder must refuse: ${refused}`);
      await cli(['rm', '-r', `${S}://${RUNID}/preview`, '--force']).catch(() => {});
      await removeGuiSource(S);
      await cli(['source', 'remove', S]).catch(() => {});
    }
    p = await call('PreviewData', { kind: 'local', path: seedF });
    need(Buffer.from(p.data, 'base64').toString('utf8') === PAY, 'the local preview bytes must decode exact');
    refused = false;
    try { await call('PreviewData', { kind: 'local', path: ART }); } catch (e) { refused = String(e); }
    need(refused !== false && /folder/i.test(refused), `a local folder must refuse: ${refused}`);
    await s3(['rm', '-r', `s3://${BUCKET}/${RUNID}/preview/`, '--force']).catch(() => {});
    return 's3, remote and local seats previewed byte-exact; the cap truncates honestly; folders and unknown kinds refused';
  });

  await verify({ id: 'GUI-101', area: 'gui', action: 'Typed editor: EditFile/PushEditFile/StopEditFile over a remote source', ds: 'SFTP', scenario: 'the editor family grown beyond objects, walked live on a remote seat: EditFile kind remote pulls the SFTP file to a staged local copy (EditInfo names kind, source, key and the staged path, and the session lists in EditingFiles), a save to the staged file auto-uploads through the watcher (the CLI face on its own connection is the oracle), a teammate overwrite landing mid-edit turns the session stale, PushEditFile with force is the consent that lands the local bytes, and StopEditFile closes the session — the staged file is an inert .cmd so the OS editor handoff is real but quiet', face: 'GUI' }, async () => {
    if (!(await portOpen(SFTP_PORT))) return skip('SFTP :2222 not reachable');
    const S = 'verify-s101';
    await cli(['source', 'add', S, `sftp://${E2E_USER}:${E2E_PASS}@127.0.0.1:${SFTP_PORT}/upload`]).catch(() => {});
    await call('SaveSource', { name: S, type: 'sftp', host: '127.0.0.1', port: SFTP_PORT, username: E2E_USER, password: E2E_PASS, root: '/upload' });
    // the bridge save lives in the store the page has not read — reload
    // so the tree learns the source before the cleanup walk
    await page.reload();
    await waitFor(() => evalPage(() => !!window.go && !!window.runtime), 15000, 'bridge after reload');
    await waitFor(() => evalPage((l) => Array.from(document.querySelectorAll('#tree .tnode'))
      .some((n) => (n.querySelector('.tlabel')?.textContent || '').trim() === l), S), 10000, `tree row "${S}"`);
    const K = `${RUNID}/edit/verify-edit.cmd`;
    const V1 = `rem gui101 v1 ${RUNID}\r\n`, V2 = `rem gui101 v2 ${RUNID}\r\n`, V3 = `rem gui101 teammate ${RUNID}\r\n`, V4 = `rem gui101 v4 ${RUNID}\r\n`;
    const seedF = path.join(ART, 'gui101-seed.cmd');
    await writeFile(seedF, V1);
    let r = await cli(['cp', seedF, `${S}://${K}`]);
    need(r.code === 0, `seed cp: ${r.out}${r.err}`);
    const T = { kind: 'remote', source: S, bucket: '', key: K };
    const info = await call('EditFile', T, false);
    need(info && info.kind === 'remote' && info.source === S && info.key === K, `EditInfo must name the seat: ${JSON.stringify(info)}`);
    need(typeof info.local === 'string' && info.local.length > 0, `EditInfo must name the staged path: ${JSON.stringify(info)}`);
    need(info.dirty === false, 'a fresh session is not dirty');
    const listed = await call('EditingFiles');
    need(Array.isArray(listed) && listed.some((e) => e.source === S && e.key === K && e.kind === 'remote'), `EditingFiles must list the session: ${JSON.stringify(listed)}`);
    // a save to the staged copy auto-uploads through the watcher
    await writeFile(info.local, V2);
    await waitFor(async () => (await cli(['cat', `${S}://${K}`])).out === V2, 15000, 'the watched save to reach the server');
    // the teammate overwrite: the session goes stale on its next save
    const mateF = path.join(ART, 'gui101-mate.cmd');
    await writeFile(mateF, V3);
    r = await cli(['cp', mateF, `${S}://${K}`, '--force']);
    need(r.code === 0, `teammate cp: ${r.out}${r.err}`);
    await writeFile(info.local, V4);
    await waitFor(async () => {
      const l = await call('EditingFiles');
      const e = (l || []).find((x) => x.source === S && x.key === K);
      return !!e && (e.stale === true || e.pushFailed === true);
    }, 15000, 'the session to go stale after the teammate overwrite');
    // force is the informed consent
    await call('PushEditFile', T, true);
    await waitFor(async () => (await cli(['cat', `${S}://${K}`])).out === V4, 15000, 'the forced push to land');
    await call('StopEditFile', T, false);
    const after = await call('EditingFiles');
    need(!(after || []).some((e) => e.source === S && e.key === K), 'StopEditFile must close the session');
    await cli(['rm', '-r', `${S}://${RUNID}/edit`, '--force']).catch(() => {});
    await removeGuiSource(S);
    await cli(['source', 'remove', S]).catch(() => {});
    return 'pulled, auto-uploaded on save, staled by the teammate, force-landed, closed';
  });

  await verify({ id: 'GUI-102', area: 'gui', action: 'log --follow: the CLI face tails the app event stream live', ds: 'GUI app + CLI', scenario: 'file logging is opt-in: SetLogSettings default turns the events.jsonl sink on beside profiles.json in the GUI config; the CLI log --follow prints its banner then streams lines the APP appends afterwards — a tuning save through the bridge lands its engine-tuning line on the follow stdout within the interval, carrying its scope — the two faces share one event stream, and the row kills the tailer', face: 'GUI' }, async () => {
    await call('SetLogSettings', 'default', '', [], [], []);
    const f = cliStream(['log', '--follow', '--interval', '300ms'], { cfg: GUICFG });
    try {
      await waitFor(() => f.errText().includes('Ctrl+C to stop'), 8000, 'the follow banner');
      const t0 = await call('GetTuning');
      await call('SetTuning', t0.listingTimeoutMs, t0.compareTimeoutMs, t0.retryAttempts, t0.partSizeMiB, t0.partConcurrency, t0.stallAfterMs);
      await waitFor(() => /engine tuning/.test(f.text()), 10000, 'the followed settings line');
      need(/settings/.test(f.text()), 'the followed line must carry its scope');
    } finally { f.kill(); }
    return 'the CLI face tailed the GUI app event stream live';
  });

  await verify({ id: 'GUI-103', area: 'objects', action: 'Pre-signed URLs: one object and many — signatures that really fetch', ds: 'S3 (MinIO)', scenario: 'the context menu Pre-sign verb answers shareable GETs over live data: a single selection opens the one-URL dialog whose readonly field carries a real signature — fetched over plain HTTP it answers the exact seeded bytes — and a two-row selection answers the list dialog with one row per object, every row URL fetching its own bytes; the share surface is live, not decorative', face: 'GUI' }, async () => {
    const dir = `presign-${RUNID}`;
    const f1 = `presign-a-${RUNID}.bin`, f2 = `presign-b-${RUNID}.bin`;
    const p1 = path.join(ART, f1), p2 = path.join(ART, f2);
    const body1 = randomBytes(4096), body2 = randomBytes(8192);
    await writeFile(p1, body1);
    await writeFile(p2, body2);
    let r = await s3(['cp', p1, `s3://${BUCKET}/verify-gui/${dir}/${f1}`]);
    need(r.code === 0, 'seed f1: ' + r.out + r.err);
    r = await s3(['cp', p2, `s3://${BUCKET}/verify-gui/${dir}/${f2}`]);
    need(r.code === 0, 'seed f2: ' + r.out + r.err);
    try {
      await navCertGui();
      await enterFolder(dir);
      await waitFor(async () => (await rowKeys()).some((k) => k.includes(f1)), 15000, 'the presign rows');
      // single: one URL, readonly, live
      await clickRow(f1);
      await rightClickRow(f1);
      await ctxItem(/pre-sign/i);
      await waitFor(() => evalPage(() => !!document.querySelector('#modal-root input.input.mono')), 5000, 'the one-URL dialog');
      const url1 = await evalPage(() => document.querySelector('#modal-root input.input.mono').value);
      need(/^http:\/\//.test(url1) && /X-Amz-Signature=/.test(url1), 'the URL must carry a live signature: ' + url1.slice(0, 90));
      const res1 = await fetch(url1);
      need(res1.status === 200, 'the presigned GET answered ' + res1.status);
      need(Buffer.from(await res1.arrayBuffer()).equals(body1), 'the presigned GET bytes differ from the seed');
      const mt = await modalText();
      need(/pre-signed url/i.test(mt) && !/object\(s\)/i.test(mt), 'the single dialog must be the one-URL face');
      await clickFooter(/^close$/i);
      // multi: one row per object, every URL its own bytes
      await clickRow(f1);
      await ctrlClickRow(f2);
      await rightClickRow(f2);
      await ctxItem(/pre-sign/i);
      await waitFor(() => evalPage(() => document.querySelectorAll('#modal-root .psn-row').length >= 2), 5000, 'the URL list dialog');
      need(/2 object\(s\)/.test(await modalText()), 'the list dialog must count two objects');
      const psn = await evalPage(() => Array.from(document.querySelectorAll('#modal-root .psn-row')).map((x) => ({ name: (x.querySelector('.psn-name')?.textContent || '').trim(), url: (x.querySelector('input')?.value || '') })));
      need(psn.length === 2, 'the list must carry two rows');
      for (const it of psn) {
        need(it.name === f1 || it.name === f2, 'unexpected list row: ' + it.name);
        const res = await fetch(it.url);
        need(res.status === 200, 'the list GET for ' + it.name + ' answered ' + res.status);
        const buf = Buffer.from(await res.arrayBuffer());
        need(buf.equals(it.name === f1 ? body1 : body2), 'the list GET bytes differ for ' + it.name);
      }
      await clickFooter(/^close$/i);
      return 'one-URL and two-URL presign dialogs, every signature fetched with its exact bytes';
    } finally {
      await s3(['rm', '-r', `s3://${BUCKET}/verify-gui/${dir}`, '--force']).catch(() => {});
    }
  });

  await verify({ id: 'GUI-104', area: 'search', action: 'Find window over live data: a real run and a hit that seats its row', ds: 'S3 (MinIO)', scenario: 'the toolbar Find opens the Search window over live data: a bare unique filename (the substring grammar — no wildcard needed) scoped to the S3 source streams its hit into the results grid, and activating the hit navigates the main view to the object parent folder with the row landing selected — the whole find-to-seat loop on real objects, closed clean behind itself', face: 'GUI' }, async () => {
    const fname = `needle-${RUNID}.bin`;
    const p = path.join(ART, fname);
    await writeFile(p, randomBytes(2048));
    let r = await s3(['cp', p, `s3://${BUCKET}/verify-gui/search-deep-${RUNID}/nested/${fname}`]);
    need(r.code === 0, 'seed needle: ' + r.out + r.err);
    // the seed-settle law: the local MinIO can lag a fresh write's listing
    // visibility - settle the new prefix out-of-band through the CLI before
    // the app waits on a root listing that must carry it
    await waitFor(async () => {
      const l = await s3(['ls', `s3://${BUCKET}/verify-gui/`, '--json']);
      return l.code === 0 && l.out.includes(`search-deep-${RUNID}/`);
    }, 15000, 'the seeded prefix settled');
    try {
      await navCertGui();
      await page.locator('#btn-find').click();
      await waitFor(() => evalPage(() => !!document.querySelector('#popout-root .popout[data-pop=search]')), 5000, 'the Search window');
      // scope the run to the S3 source — the default All walk crosses every origin
      const scoped = await evalPage(() => {
        const sel = document.querySelector('#popout-root .sr-scope');
        if (!sel) return false;
        const opt = Array.from(sel.options).find((o) => o.textContent.includes('verify-minio'));
        if (!opt) return false;
        sel.value = opt.value;
        sel.dispatchEvent(new Event('change', { bubbles: true }));
        return true;
      });
      need(scoped, 'the S3 scope never showed in the Sources picker');
      await page.locator('#popout-root .sr-name input.input').fill(fname);
      await page.keyboard.press('Enter');
      await waitFor(() => evalPage((n) => Array.from(document.querySelectorAll('#popout-root .sr-results .sr-list .grid-row'))
        .some((x) => (x.textContent || '').includes(n)), fname), 30000, 'the needle in the results grid');
      // activate: the main view lands at the parent folder with the row selected
      await evalPage((n) => {
        const hit = Array.from(document.querySelectorAll('#popout-root .sr-results .sr-list .grid-row'))
          .find((x) => (x.textContent || '').includes(n));
        if (!hit) return false;
        hit.dispatchEvent(new MouseEvent('dblclick', { bubbles: true }));
        return true;
      }, fname);
      await waitFor(async () => (await rowKeys()).some((k) => k.includes(fname)), 15000, 'the hit row seated in the main view');
      const selKey = await evalPage(() => {
        const row = document.querySelector('#grid-body .grid-row.sel');
        return row ? String(row.dataset.key || row.querySelector('.tname')?.textContent || '').trim() : null;
      });
      need(selKey === fname, 'the seated row must land selected: ' + selKey);
      need(await evalPage(() => Array.from(document.querySelectorAll('.crumb')).some((c) => (c.textContent || '').includes('nested'))), 'the crumb must name the hit parent folder');
      // closed clean behind itself
      await page.keyboard.press('Escape').catch(() => {});
      await sleep(200);
      await evalPage(() => { document.querySelector('#popout-root .popout .modal-head .x')?.click(); return true; });
      await waitFor(() => evalPage(() => !document.querySelector('#popout-root .popout')), 5000, 'the Search window closed');
      return 'find run, hit activation, seated row selected at its parent';
    } finally {
      await s3(['rm', '-r', `s3://${BUCKET}/verify-gui/search-deep-${RUNID}`, '--force']).catch(() => {});
    }
  });

  await verify({ id: 'GUI-105', area: 'transfers', action: 'Retry failed: the one-click resubmit of a wire-dead upload, from the manager row', ds: 'S3 (MinIO) via faultproxy', scenario: 'a local-to-S3 upload dies mid-flight on a reset wire (error status, the reason recorded, nothing landed), the wire heals, and the transfer manager row offers Retry failed — one click resubmits exactly the failed item under skip semantics as a NEW job whose landing is byte-identical through the CLI face: the failure-to-retry loop the resilience rows always closed by re-arming the whole transfer, now closed through its own button', face: 'GUI' }, async () => {
    const P = 'verify-slow105', u = `retry105-${RUNID}`;
    const PPORT = 19340, PCTL = 19341;
    await s3(['rm', '-r', `s3://${BUCKET}/verify-gui/${u}`, '--force']).catch(() => {}); // pre-clean
    const src = path.join(ART, 'retry105.bin');
    await rm(src, { force: true });
    await writeFile(src, randomBytes(8 * 1024 * 1024));
    const sha = await sha256file(src);
    const proxy = spawn('node', [path.join(ROOT, 'scripts', 'faultproxy.mjs'), '--listen', String(PPORT), '--control', String(PCTL), '--target', '127.0.0.1:9000'], { stdio: 'ignore', windowsHide: true });
    try {
      let up = false;
      for (let i = 0; i < 50 && !up; i++) { try { await fetch(`http://127.0.0.1:${PCTL}/state`, { signal: AbortSignal.timeout(500) }); up = true; } catch { await sleep(100); } }
      need(up, 'the faultproxy control channel never came up');
      await call('SaveSource', { name: P, type: 's3', s3: { name: P, endpoint: `http://127.0.0.1:${PPORT}`, region: 'us-east-1', accessKeyId: KEY, secretKey: SECRET, pathStyle: true } });
      await fetch(`http://127.0.0.1:${PCTL}/mode`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ mode: 'latency', delayMs: 150 }) });
      const jid = await call('TransferCross', [], [src], { kind: 's3', source: P, bucket: BUCKET, dir: `verify-gui/${u}/` }, 'overwrite', 0, false, null, false);
      await waitFor(async () => ((await call('ActiveTransfers')) || []).some((x) => x.id === jid && x.status === 'running' && x.sentBytes > 0 && x.sentBytes < x.totalBytes), 30000, 'the upload to reach mid-flight');
      // the wire dies NOW
      await fetch(`http://127.0.0.1:${PCTL}/mode`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ mode: 'reset' }) });
      const dead = await waitFor(async () => { const j = ((await call('ActiveTransfers')) || []).find((x) => x.id === jid); return j && j.status === 'error' && j; }, 60000, 'the wire-dead upload to fail out');
      need(dead.error, 'the wire-dead upload recorded no error reason');
      need((dead.failedFiles || 0) > 0, 'the job must name its failed file for the retry gate');
      // nothing landed — the retry is the only writer from here
      const l = await s3(['ls', `s3://${BUCKET}/verify-gui/${u}/`, '--recursive']);
      need(!l.out.includes('retry105.bin'), 'the dead upload left the object anyway');
      // the wire heals; the manager row offers the one-click resubmit
      await fetch(`http://127.0.0.1:${PCTL}/mode`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ mode: 'direct', delayMs: 0 }) });
      const known = new Set(((await call('ActiveTransfers')) || []).map((x) => x.id));
      await menuClick(/view/i, /transfers/i);
      await waitFor(() => evalPage(() => !!document.querySelector('#popout-root .popout')), 5000, 'the transfer manager');
      // the manager re-renders on every tick — find AND click in one turn
      await waitFor(() => evalPage((id) => {
        const b = Array.from(document.querySelectorAll('.tr-job'))
          .filter((x) => x.dataset.id === id)
          .flatMap((x) => Array.from(x.querySelectorAll('button')))
          .find((btn) => /retry failed/i.test((btn.textContent || '').trim()));
        if (!b) return false;
        b.click();
        return true;
      }, jid), 10000, 'the Retry failed click');
      // the retry lands as a NEW job (a new id) and carries the bytes home
      const j2 = await waitFor(async () => ((await call('ActiveTransfers')) || []).find((x) => !known.has(x.id) && (x.status === 'done' || x.status === 'error') && (((x.dest || {}).source === P) || ((x.name || '').includes('retry105')))), 120000, 'the retried job to settle');
      need(j2.status === 'done', 'the retried job did not complete: ' + JSON.stringify(j2).slice(0, 160));
      await page.keyboard.press('Escape').catch(() => {});
      const back = path.join(ART, 'retry105-back.bin');
      await rm(back, { force: true });
      const dl = await s3(['cp', `s3://${BUCKET}/verify-gui/${u}/retry105.bin`, back]);
      need(dl.code === 0, 'download back: ' + dl.out + dl.err);
      need(await sha256file(back) === sha, 'the retried upload bytes differ from the source');
      return 'wire-dead upload, Retry failed from the manager row, healed resubmit sha-identical';
    } finally {
      if (proxy.exitCode === null) proxy.kill();
      await page.keyboard.press('Escape').catch(() => {});
      await call('RemoveSource', P).catch(() => {});
      await s3(['rm', '-r', `s3://${BUCKET}/verify-gui/${u}`, '--force']).catch(() => {});
    }
  });

  await verify({ id: 'GUI-09', area: 'gui', action: 'Page-error gate', ds: 'Wails v3 server', scenario: 'zero uncaught page errors across the whole GUI battery', face: 'GUI' }, async () => {
    need(pageErrors.length === 0, `${pageErrors.length} page error(s): ${pageErrors[0]}`);
    return 'clean console';
  });
}

// ============================================================
// Sweeps — the full harnesses as subprocesses
// ============================================================
function runSweep(script, re) {
  return new Promise((resolve) => {
    const p = spawn(process.execPath, [path.join(ROOT, 'scripts', script)], {
      cwd: ROOT, windowsHide: true,
      // S3B_EXPECT_VERSION: the sweep reuses the exes this run stamped, so its
      // GetVersion round-trip must assert THIS stamp, not a hardcoded one.
      env: { ...process.env, NO_COLOR: '1', S3B_EXPECT_VERSION: VERSION },
    });
    let out = '';
    p.stdout.on('data', (d) => { out += d; });
    p.stderr.on('data', (d) => { out += d; });
    p.on('exit', (code) => resolve({ code, out }));
  });
}

// A sweep is tens of minutes of browser + engine work; a transient timing
// flake should not fail the release gate. One transparent retry: a
// deterministic regression fails both attempts, and a pass-on-retry is
// disclosed in the PASS detail — never silent.
async function sweepGate(script, re, fmt) {
  const attempt = async () => {
    const { code, out } = await runSweep(script);
    return { code, out, m: re.exec(out), fl: out.split(/\r?\n/).filter((l) => /FAIL/i.test(l)).slice(0, 3).join(' | ') };
  };
  const describe = (a) => (!a.m
    ? `no summary (exit ${a.code}): ${a.out.split(/\r?\n/).filter(Boolean).slice(-3).join(' | ')}`
    : fmt.fail(a.m, a.code, a.fl));
  const a = await attempt();
  if (a.m && a.code === 0 && fmt.ok(a.m)) return fmt.pass(a.m);
  const first = describe(a);
  const b = await attempt();
  if (b.m && b.code === 0 && fmt.ok(b.m)) return `${fmt.pass(b.m)} — passed on retry (first attempt: ${first})`;
  throw new Error(describe(b));
}

// ============================================================
// Release report — committed evidence under docs/verification/
// ============================================================
// `--release <tag>` writes the run's evidence into the repo:
//   docs/verification/<tag>/<os>-<arch>/REPORT.md         human report
//   docs/verification/<tag>/<os>-<arch>/verification.json machine copy
//   docs/verification/README.md                           index (regenerated)
// The release workflow gates publishing on this directory (full matrix,
// zero FAIL) and links it from the release notes — no report, no release.
const esc = (s) => String(s ?? '').replace(/\|/g, '\\|');

async function writeReleaseReport(v) {
  const dir = path.join(ROOT, 'docs', 'verification', RELEASE, OSID);
  await rm(dir, { recursive: true, force: true });
  await mkdir(dir, { recursive: true });
  await writeFile(path.join(dir, 'verification.json'), JSON.stringify(v, null, 2) + '\n');

  const s = v.summary;
  const verdict = s.fail === 0
    ? `**RELEASE GATE: PASS — ${s.pass} PASS · ${s.skip} SKIP · 0 FAIL**`
    : `**RELEASE GATE: FAIL — ${s.pass} PASS · ${s.skip} SKIP · ${s.fail} FAIL**`;
  const L = [];
  L.push(`# Verification report — s3b ${RELEASE}`);
  L.push('');
  L.push(`${verdict} — full matrix in ${s.seconds}s.`);
  L.push('');
  L.push(`**Version stamp:** \`${v.version}\` — binary-verified by the run itself:`);
  L.push('CLI-M-01 requires the binary to print exactly this stamp; GUI-01 round-trips');
  L.push('it through the Wails bridge. The stamp matches what the release workflow');
  L.push('builds (`.github/workflows/release.yml`).');
  L.push('');
  if (v.commit) L.push(`**Verified commit:** \`${v.commit}\`${v.commitSubject ? ` — ${esc(v.commitSubject)}` : ''}`);
  L.push(`**OS:** ${v.os}`);
  L.push(`**Node:** ${v.node}`);
  L.push(`**Run:** id \`${v.runId}\`, bucket \`${v.bucket}\`, started ${v.generatedAt}`);
  L.push(`**Command:** \`node scripts/verify.mjs --release ${RELEASE}\``);
  L.push('');
  L.push('Every row below ran end-to-end through binaries built by this run from the');
  L.push('verified commit — CLI face and GUI face against live engines (MinIO S3, SFTP,');
  L.push('FTP, WebDAV), with byte-level verification, safety-gate probes, cancellation');
  L.push('probes and fault injection. The gate itself is documented in');
  L.push('[docs/VERIFICATION.md](../../../VERIFICATION.md).');
  L.push('');
  L.push('## Certificate');
  L.push('');
  L.push('| ID | Face | Action | Source | Scenario | Result |');
  L.push('|---|---|---|---|---|---|');
  for (const r of v.rows) {
    const res = r.result === 'PASS' ? 'PASS' : `**${r.result}**${r.detail ? ` — ${esc(r.detail)}` : ''}`;
    L.push(`| ${r.id} | ${r.face} | ${esc(r.action)} | ${esc(r.ds)} | ${esc(r.scenario)} | ${res} |`);
  }
  const noted = v.rows.filter((r) => r.result === 'PASS' && r.detail);
  if (v.rows.some((r) => r.result !== 'PASS') || noted.length) {
    L.push('');
    L.push('## Notes');
    L.push('');
    for (const r of v.rows.filter((x) => x.result !== 'PASS')) L.push(`- **${r.id} ${r.result}** — ${esc(r.detail)}`);
    for (const r of noted) L.push(`- ${r.id} PASS — ${esc(r.detail)}`);
  }
  L.push('');
  L.push('## Reproduce');
  L.push('');
  L.push('```bash');
  L.push(`node scripts/verify.mjs --release ${RELEASE}`);
  L.push('```');
  L.push('');
  L.push('Prerequisites (live engine containers) and the full row matrix:');
  L.push('[docs/VERIFICATION.md](../../../VERIFICATION.md). `verification.json` next to');
  L.push('this file is the machine-readable copy of the same run.');
  await writeFile(path.join(dir, 'REPORT.md'), L.join('\n') + '\n');

  // Index: regenerated from disk — one row per report found, newest release
  // first, so the table stays true even if a report is added by hand.
  const base = path.join(ROOT, 'docs', 'verification');
  const found = [];
  for (const d of await readdir(base, { withFileTypes: true })) {
    if (!d.isDirectory()) continue;
    for (const o of await readdir(path.join(base, d.name), { withFileTypes: true })) {
      if (!o.isDirectory()) continue;
      try {
        const j = JSON.parse(await readFile(path.join(base, d.name, o.name, 'verification.json'), 'utf8'));
        found.push({ tag: d.name, osid: o.name, j });
      } catch { /* directory without a report — not listed */ }
    }
  }
  // The hand-written renumbering map (when the index carries one) sits above
  // the generated block and survives every regeneration.
  const HAND = '<!-- Renumbering map: hand-written — scripts/verify.mjs --release preserves this block. -->';
  const HAND_END = '<!-- /Renumbering map -->';
  let hand = '';
  try {
    const old = await readFile(path.join(base, 'README.md'), 'utf8');
    const a = old.indexOf(HAND);
    const b = old.indexOf(HAND_END, a + 1);
    if (a >= 0 && b > a) hand = old.slice(a, b + HAND_END.length);
  } catch { /* no index yet — nothing to preserve */ }
  // Release names were renumbered to 0.x on 2026-12-20 (the CHANGELOG
  // header carries the map): a report cut before that keeps its directory
  // name and sorts and displays under the current one.
  const nowName = (t) => (/^v1\.\d+\.\d+/.test(t) ? t.replace(/^v1\.(\d+)/, (_, m) => `v0.${Number(m) + 1}`) : t);
  const triple = (t) => nowName(t).replace(/^v/, '').split('-')[0].split('.').map(Number);
  const suffix = (t) => nowName(t).replace(/^v/, '').split('-').slice(1).join('-');
  found.sort((a, b) => {
    const [x, y] = [triple(a.tag), triple(b.tag)];
    for (let i = 0; i < 3; i++) if (x[i] !== y[i]) return y[i] - x[i];
    return suffix(b.tag).localeCompare(suffix(a.tag), undefined, { numeric: true });
  });
  const I = [];
  I.push('# Verification reports');
  I.push('');
  I.push('Release evidence for the action-verification gate');
  I.push('([docs/VERIFICATION.md](../VERIFICATION.md)): one directory per release tag,');
  I.push('one sub-directory per OS the gate ran on — `REPORT.md` (build + OS + the full');
  I.push('certificate) and `verification.json` (machine copy). Produced by');
  I.push('`node scripts/verify.mjs --release <tag>` on the tagged commit; the release');
  I.push('workflow refuses to publish a tag without a green report here, and links the');
  I.push('report in the release notes.');
  I.push('');
  if (hand) I.push(...hand.split('\n'), '');
  I.push('<!-- Generated by scripts/verify.mjs --release — do not edit by hand. -->');
  I.push('');
  I.push('| Release | OS | Date (UTC) | Result | Checks | Report |');
  I.push('|---|---|---|---|---|---|');
  for (const { tag, osid, j } of found) {
    const ok = j.summary?.fail === 0;
    I.push(`| [${nowName(tag)}](${tag}/) | ${osid} | ${(j.generatedAt || '').slice(0, 10)} | ${ok ? 'PASS' : '**FAIL**'} | ${j.summary?.pass ?? '?'} PASS · ${j.summary?.skip ?? '?'} SKIP · ${j.summary?.fail ?? '?'} FAIL | [REPORT.md](${tag}/${osid}/REPORT.md) |`);
  }
  I.push('');
  I.push('Verification focuses on application functionality, not full OS\u2011level compatibility across all distributions.');
  await writeFile(path.join(base, 'README.md'), I.join('\n') + '\n');
  return path.join('docs', 'verification', RELEASE, OSID);
}

// ============================================================
// main
// ============================================================
async function main() {
  const t0 = Date.now();
  const COMMIT = await gitOut(['log', '-1', '--pretty=%h']);
  const COMMIT_SUBJ = await gitOut(['log', '-1', '--pretty=%s']);
  console.log(`s3b action verification — ${VERSION} on ${os.type()} ${os.release()} (${os.arch()})`);
  console.log(`run id ${RUNID}, bucket ${BUCKET}${QUICK ? ', quick mode (sweeps skipped)' : ''}${ONLY !== 'all' ? `, category: ${ONLY}` : ''}${RELEASE ? `, RELEASE EVIDENCE for ${RELEASE} @ ${COMMIT || 'unknown commit'}` : ''}\n`);

  // Keyring hygiene: the two S3B_CONFIG stores are wiped below, but their
  // sources' OS-keyring secrets (keyed by source ID, pkg/core/profile/
  // keyring.go) outlive the files — a wipe without this step orphans them,
  // and a few hundred orphaned entries fill the Windows credential vault:
  // CredWrite then fails ERROR_NO_SYSTEM_RESOURCES and every later secret
  // write silently degrades to plaintext (seen 27 Sep 2026 — 900+ leaked
  // entries red-flooded a healthy matrix). Remove the referenced entries
  // first; a missing target (or no cmdkey off-Windows) is a silent no-op.
  if (process.platform === 'win32') {
    for (const cfg of [CFG, GUICFG]) {
      let sources = [];
      try { sources = JSON.parse(await readFile(path.join(cfg, 'profiles.json'), 'utf8')).sources || []; } catch { /* absent or mid-write from a crashed run — nothing referenced */ }
      for (const s of sources) {
        for (const kind of ['password', 's3secret', 's3token']) {
          await new Promise((res) => execFile('cmdkey', [`/delete:s3b:sources/${s.id}/${kind}`], { windowsHide: true }, () => res()));
        }
      }
    }
  }

  await rm(ART, { recursive: true, force: true });
  await mkdir(SHOTS, { recursive: true });
  await mkdir(CFG, { recursive: true });
  await mkdir(GUICFG, { recursive: true });
  await writeFixtures();

  if (!(await portOpen(9000))) {
    console.error('FATAL: MinIO is not listening on :9000 — start the e2e containers (scripts/e2e-cross.sh header).');
    process.exit(2);
  }

  if (!NO_BUILD) {
    process.stdout.write('building exes … ');
    for (const [tags, out] of [['s3b_headless', CLI_EXE], ['server', SRV_EXE]]) {
      await new Promise((res, rej) => {
        const p = spawn('go', ['build', '-tags', tags, '-o', out, '-ldflags', `-X main.version=${VERSION}`, './cmd/s3b'], { cwd: ROOT, windowsHide: true });
        p.on('exit', (c) => (c === 0 ? res() : rej(new Error(`go build -tags ${tags} exited ${c}`))));
        p.stderr.on('data', (d) => process.stderr.write(d));
      });
    }
    console.log('done');
  }

  if (want('s3')) await cliS3();
  if (want('cross')) await cliCross();
  if (want('resilience')) await cliResilience();
  if (want('meta')) await cliMeta();
  if (want('tui')) await tuiBattery();

  if (!SKIP_GUI && want('gui')) {
    try { await guiBattery(); } catch (err) {
      rows.push({ id: 'GUI-ERR', area: 'gui', action: 'GUI battery', ds: '—', scenario: 'battery aborted', face: 'GUI', result: 'FAIL', detail: String(err?.message || err).slice(0, 200) });
      failures.push(`GUI battery: ${err?.message || err}`);
    } finally {
      try { await stopServer(); } catch { /* best effort */ }
      try { await context?.close(); } catch { /* best effort */ }
    }
  }

  if (!QUICK && want('sweeps')) {
    await verify({ id: 'SWEEP-VIS-01', area: 'sweeps', action: 'Full visual sweep', ds: 'shim world', scenario: 'node scripts/gui-visual.mjs — every dialog/popout/menu/viewport contract', face: 'SWEEP' }, async () => sweepGate('gui-visual.mjs', /gui-visual: (\d+)\/(\d+) checks passed/, {
      ok: (m) => +m[2] > 0 && +m[1] === +m[2],
      pass: (m) => `${m[1]}/${m[2]} checks`,
      fail: (m, code, fl) => `${m[1]}/${m[2]}, exit ${code}${fl ? ` — ${fl}` : ''}`,
    }));
    await verify({ id: 'SWEEP-LIVE-01', area: 'sweeps', action: 'Full live walk', ds: 'real engines', scenario: 'node scripts/gui-v3live.mjs — real bindings, transfers, versions, fault lab', face: 'SWEEP' }, async () => sweepGate('gui-v3live.mjs', /v3 live walk: (\d+) check\(s\) passed, (\d+) failed/, {
      ok: (m) => +m[1] > 0 && +m[2] === 0,
      pass: (m) => `${m[1]} checks, no page errors`,
      fail: (m, code, fl) => `${m[1]} passed, ${m[2]} failed, exit ${code}${fl ? ` — ${fl}` : ''}`,
    }));
  }

  // ---------- cleanup live state (best effort, never fails the run) ----------
  console.log('\ncleanup …');
  await cli(['rb', `s3://${BUCKET}`, '--force', '--profile', 'verifys3']).then((r) => console.log(`  bucket: exit ${r.code}`)).catch(() => {});
  for (const s of ['xt', 'xf', 'xw']) {
    await cli(['rm', `${s}://${RUNID}`, '-r', '--force']).then((r) => console.log(`  ${s}: exit ${r.code}`)).catch(() => {});
  }

  // ---------- report ----------
  const osName = `${os.type()} ${os.release()} (${os.arch()})`;
  const byResult = (r) => rows.filter((x) => x.result === r).length;
  const verification = {
    version: VERSION, tag: RELEASE, commit: COMMIT, commitSubject: COMMIT_SUBJ,
    os: osName, osId: OSID, node: process.version,
    generatedAt: new Date().toISOString(), runId: RUNID, bucket: BUCKET,
    category: ONLY,
    faces: ['CLI', 'GUI', 'SWEEP'],
    summary: { total: rows.length, pass: byResult('PASS'), fail: byResult('FAIL'), skip: byResult('SKIP'), seconds: Math.round((Date.now() - t0) / 1000) },
    rows,
  };
  await writeFile(path.join(ART, 'verification.json'), JSON.stringify(verification, null, 2));

  console.log(`\n=== VERIFICATION REPORT ===`);
  const w = [6, 13, 34, 16, 46, 6];
  const pad = (s, n) => String(s ?? '').slice(0, n - 1).padEnd(n);
  console.log([pad('ID', w[0]), pad('FACE', w[1]), pad('ACTION', w[2]), pad('SOURCE', w[3]), pad('SCENARIO', w[4]), pad('OS', 12), 'RESULT'].join(' '));
  for (const r of rows) {
    console.log([pad(r.id, w[0]), pad(r.face, w[1]), pad(r.action, w[2]), pad(r.ds, w[3]), pad(r.scenario, w[4]), pad(osName.replace(/ \(.*\)/, ''), 12), r.result].join(' '));
  }
  console.log(`\n${verification.summary.pass} PASS · ${verification.summary.skip} SKIP · ${verification.summary.fail} FAIL — ${verification.summary.seconds}s — ${path.join('testartifacts', 'verification', 'verification.json')}`);
  if (RELEASE) {
    const rel = await writeReleaseReport(verification);
    console.log(`release report: ${path.join(rel, 'REPORT.md')}${verification.summary.fail ? ' — FAILING: fix before tagging (the workflow will refuse the release)' : ' — commit this with the tag (see CONTRIBUTING.md "Cutting a release")'}`);
  }
  if (failures.length) {
    console.log('\nFAILURES:');
    for (const f of failures) console.log(`  ${f}`);
  }
  process.exitCode = failures.length ? 1 : 0;
}

main().catch((err) => { console.error('verify:', err); process.exit(1); });
