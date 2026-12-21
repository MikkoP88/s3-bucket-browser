#!/usr/bin/env node
// Deep validation of frontend/js/i18n.js (runs from scripts/js-check.sh):
//   1. every language dictionary exposes exactly the same key set as en
//   2. every value is a non-empty string
//   3. {placeholder} tokens match the en string's token set exactly
//   4. language codes are 2-letter lowercase and covered by LANG_NAMES
//      (both directions — no stale names either)
//   5. reports strings identical to their en source as INFO (may be
//      legitimate, e.g. de "Name"), never as a failure
//   6. no dead keys: every en key must be referenced somewhere outside
//      i18n.js (a literal occurrence in any frontend file, or a dynamic
//      template prefix like `doctor.${...}` covering the family)
//   7. the terminal face's dictionaries under internal/tui/i18n:
//      shared.json is a fresh export of exactly the desktop keys a Go
//      string literal in the face names (the desktop's own translations,
//      never a copy that drifted), and strings/*.json — the face's own
//      keys — carry every language, matching placeholders, no dead key,
//      no key the desktop already has.
//
//   node scripts/i18n-check.mjs            check everything
//   node scripts/i18n-check.mjs --export   regenerate shared.json, then check
import { readFileSync, readdirSync, writeFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';
import vm from 'node:vm';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const src = readFileSync(join(root, 'frontend/js/i18n.js'), 'utf8')
  .replace(/^export\s+/gm, '');

// Strip ESM exports and evaluate in a sandbox; const/let stay scoped to the
// script, so append a capture line that runs in the same scope.
const sandbox = {};
vm.runInNewContext(`${src}\n;globalThis.__x = { dict, LANG_NAMES };`, sandbox, { filename: 'i18n.js' });
const { dict, LANG_NAMES } = sandbox.__x;

let fail = 0;
const err = (m) => { console.error(`FAIL ${m}`); fail = 1; };

const langs = Object.keys(dict);
if (!langs.includes('en')) err('en dictionary missing');
console.log(`i18n: ${langs.length} languages (${langs.join(', ')}), ${Object.keys(dict.en).length} keys`);

const tokens = (s) => [...String(s).matchAll(/\{(\w+)\}/g)].map((m) => m[1]).sort().join(',');

for (const lang of langs) {
  if (!/^[a-z]{2}$/.test(lang)) err(`bad language code: ${lang}`);
  if (!LANG_NAMES || typeof LANG_NAMES[lang] !== 'string' || !LANG_NAMES[lang].trim()) {
    err(`LANG_NAMES missing native name for '${lang}'`);
  }
  if (!(lang in dict)) continue;
  const entries = Object.entries(dict[lang]);
  for (const [k, v] of entries) {
    if (typeof v !== 'string' || v.trim() === '') err(`${lang}.${k}: empty or non-string value`);
    else if (tokens(dict.en[k]) !== tokens(v)) {
      err(`${lang}.${k}: placeholder mismatch (en={${tokens(dict.en[k])}} ${lang}={${tokens(v)}})`);
    }
  }
  const missing = Object.keys(dict.en).filter((k) => !(k in dict[lang]));
  const extra = Object.keys(dict[lang]).filter((k) => !(k in dict.en));
  if (missing.length) err(`${lang}: missing keys (${missing.length}): ${missing.join(', ')}`);
  if (extra.length) err(`${lang}: unknown keys (${extra.length}): ${extra.join(', ')}`);
}

if (LANG_NAMES) {
  const stale = Object.keys(LANG_NAMES).filter((c) => !(c in dict));
  if (stale.length) err(`LANG_NAMES has names for non-existent languages: ${stale.join(', ')}`);
}

// 6. dead keys — an en key is live when its literal appears in any other
// frontend file, or when a template-literal prefix (`foo.${`) could build
// it at runtime.
const jsDir = join(root, 'frontend/js');
const scanFiles = [join(root, 'frontend/index.html'), ...readdirSync(jsDir)
  .filter((f) => f.endsWith('.js') && f !== 'i18n.js')
  .map((f) => join(jsDir, f))];
let corpus = '';
for (const f of scanFiles) {
  try { corpus += readFileSync(f, 'utf8'); } catch { /* index.html may not exist */ }
}
const dynPrefixes = [...corpus.matchAll(/`([a-z][\w]*)\.\$\{/g)].map((m) => m[1]);
const dead = Object.keys(dict.en).filter((k) => !corpus.includes(k) && !dynPrefixes.some((p) => k.startsWith(`${p}.`)));
if (dead.length) err(`dead keys — referenced nowhere (${dead.length}): ${dead.join(', ')}`);

// 7. the terminal face's dictionaries. The face's Go source is read the
// way Go reads it (comments dropped, strings kept): every T("…") / N("…")
// key is a literal (a Go test pins it) — a key that is a desktop key is
// SHARED (exported with every language), a key under tui. must be one
// of the face's own keys or a plural stem. The registries (the key map's
// sections, actions, notes and key names, the command bar's What lines,
// the status hints' words, the source types and colors) name their keys
// as string columns resolved at render time, so every "tui.…." literal in
// the face's non-test Go files is a use too.
const exportOnly = process.argv.includes('--export');
const tuiDir = join(root, 'internal/tui');
const stringsDir = join(tuiDir, 'i18n', 'strings');
const sharedPath = join(tuiDir, 'i18n', 'shared.json');

// goCode drops Go comments (a string literal may hold "//" — the
// tokenizer tells them apart) so a key named only in a comment is dead.
function goCode(src) {
  let out = '';
  let i = 0;
  const n = src.length;
  while (i < n) {
    const c = src[i];
    if (c === '/' && src[i + 1] === '/') { while (i < n && src[i] !== '\n') i++; continue; }
    if (c === '/' && src[i + 1] === '*') { i += 2; while (i < n && !(src[i] === '*' && src[i + 1] === '/')) i++; i += 2; continue; }
    if (c === '"' || c === '`' || c === "'") {
      const q = c;
      let j = i + 1;
      while (j < n && src[j] !== q && (q === '`' || src[j] !== '\n')) { if (q !== '`' && src[j] === '\\') j++; j++; }
      out += src.slice(i, j + 1); i = j + 1; continue;
    }
    out += c; i++;
  }
  return out;
}

const goFiles = readdirSync(tuiDir).filter((f) => f.endsWith('.go') && !f.endsWith('_test.go'));
const callKeys = new Set(); // the first literal of every T(...) / N(...) call, plus every "tui.…" registry column
for (const f of goFiles) {
  const code = goCode(readFileSync(join(tuiDir, f), 'utf8'));
  for (const m of code.matchAll(/\b(?:i18n\.)?[TN]\(\s*"((?:[^"\\\n]|\\.)*)"/g)) callKeys.add(m[1]);
  for (const m of code.matchAll(/"(tui\.[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*)"/g)) callKeys.add(m[1]);
}

// shared.json: every desktop key a T("…") call names, every language,
// in the dictionary's own order — a deterministic file.
const sharedKeys = [...callKeys].filter((k) => k in dict.en).sort();
const sharedExport = {
  langs: langs.map((code) => ({ code, name: LANG_NAMES?.[code] ?? '' })),
  keys: Object.fromEntries(sharedKeys.map((k) => [k, Object.fromEntries(langs.map((l) => [l, dict[l][k]]))])),
};
const sharedText = `${JSON.stringify(sharedExport, null, 2)}\n`;
if (exportOnly) {
  writeFileSync(sharedPath, sharedText);
  console.log(`i18n: exported ${sharedKeys.length} shared keys to internal/tui/i18n/shared.json`);
} else {
  let committed = null;
  try { committed = JSON.parse(readFileSync(sharedPath, 'utf8')); } catch { committed = null; }
  if (!committed || typeof committed !== 'object') err('internal/tui/i18n/shared.json missing or unreadable — run: node scripts/i18n-check.mjs --export');
  else if (JSON.stringify(committed) !== JSON.stringify(sharedExport)) {
    const committedKeys = committed.keys ?? {};
    const stale = sharedKeys.filter((k) => !(k in committedKeys));
    const gone = Object.keys(committedKeys).filter((k) => !sharedKeys.includes(k));
    err(`internal/tui/i18n/shared.json is stale — run: node scripts/i18n-check.mjs --export (missing: ${stale.join(', ') || '—'}; no longer used: ${gone.join(', ') || '—'})`);
  } else {
    console.log(`i18n: terminal face shares ${sharedKeys.length} desktop keys`);
  }
}

// strings/*.json: the face's own keys. A plural is a stem with a .one and
// an .other form in every language; the languages that count a "few"
// (Polish and Russian) carry a .few form too, the others read .other there
// (N's own rule) and may omit the key.
const plural = (k) => /\.(one|few|other)$/.test(k);
const stemOf = (k) => k.replace(/\.(one|few|other)$/, '');
const FEW_LANGS = ['pl', 'ru'];
const own = new Map(); // key → file
const ownText = new Map(); // key → {lang: text}
let ownFiles = [];
try { ownFiles = readdirSync(stringsDir).filter((f) => f.endsWith('.json')); } catch { /* reported below */ }
if (!ownFiles.length) err(`internal/tui/i18n/strings/*.json: no dictionary files`);
for (const f of ownFiles.sort()) {
  let obj;
  try { obj = JSON.parse(readFileSync(join(stringsDir, f), 'utf8')); } catch (e) { err(`strings/${f}: ${e.message}`); continue; }
  for (const [k, perLang] of Object.entries(obj)) {
    const where = `strings/${f}:${k}`;
    if (!/^tui\.[a-z][A-Za-z0-9-]*(\.[A-Za-z0-9-]+)*$/.test(k) || k.includes('..') || k.includes('.-') || k.includes('-.')) { err(`${where}: key must be tui.<area>.<name> ([a-z0-9-] segments, a hyphen never at a segment's edge)`); continue; }
    if (k in dict.en) { err(`${where}: the desktop already has this key — share it (T('${k}')), do not copy it`); continue; }
    if (own.has(k)) { err(`${where}: duplicate of strings/${own.get(k)}`); continue; }
    own.set(k, f);
    if (perLang === null || typeof perLang !== 'object' || Array.isArray(perLang)) { err(`${where}: must be {lang: text}`); continue; }
    ownText.set(k, perLang);
    for (const l of Object.keys(perLang)) if (!langs.includes(l)) err(`${where}: unknown language '${l}'`);
    const few = k.endsWith('.few');
    for (const l of langs) {
      const v = perLang[l];
      if (v === undefined && few && !FEW_LANGS.includes(l)) continue; // reads the stem's .other
      if (typeof v !== 'string' || v.trim() === '') { err(`${where}: missing or empty in ${l}`); continue; }
      if (!few && tokens(v) !== (tokens(perLang.en) ?? '')) err(`${where}: placeholder mismatch (${l}={${tokens(v)}} en={${tokens(perLang.en) ?? ''}})`);
    }
    if (!callKeys.has(stemOf(k))) err(`${where}: dead key — no T('${stemOf(k)}') / N('${stemOf(k)}') in internal/tui`);
  }
}
for (const [k, perLang] of ownText) {
  const stem = stemOf(k);
  if (plural(k) && !ownText.has(`${stem}.other`)) { err(`strings/${own.get(k)}:${k}: a plural form needs the stem's .other form`); continue; }
  if (k.endsWith('.few')) {
    // its placeholders are checked against the same language's .other form
    for (const [l, v] of Object.entries(perLang)) {
      if (tokens(v) !== tokens(ownText.get(`${stem}.other`)[l] ?? '')) err(`strings/${own.get(k)}:${k}: placeholder mismatch (${l}={${tokens(v)}} ${l}.other={${tokens(ownText.get(`${stem}.other`)[l] ?? '')}})`);
    }
  }
  if (k.endsWith('.one')) {
    for (const l of FEW_LANGS) {
      if (!ownText.has(`${stem}.few`) || !(l in ownText.get(`${stem}.few`))) err(`strings/${own.get(k)}:${k}: ${l} counts a "few" — the stem needs its .few form in ${l}`);
    }
  }
}
for (const lit of callKeys) {
  if (lit.startsWith('tui.') && !own.has(lit) && !own.has(`${lit}.one`)) {
    err(`internal/tui: T('${lit}') names no key in internal/tui/i18n/strings`);
  }
}
if (own.size) console.log(`i18n: terminal face owns ${own.size} keys in ${ownFiles.length} files (${[...new Set(own.values())].join(', ')})`);

const untranslated = [];
for (const lang of langs.filter((l) => l !== 'en')) {
  for (const [k, v] of Object.entries(dict[lang])) {
    if (v === dict.en[k]) untranslated.push(`${lang}.${k}`);
  }
}
if (untranslated.length) {
  console.log(`INFO identical to en (${untranslated.length}): ${untranslated.join(', ')}`);
}

if (fail) {
  console.error('i18n-check: FAILED');
  process.exit(1);
}
console.log('i18n-check: OK');
