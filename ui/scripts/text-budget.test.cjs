#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Text budget contract (static, needs no backend or browser): measures the description text that is ALWAYS VISIBLE in each page/tab component file
// and fails if it exceeds the budget. Budget: one subtitle (<= 90 characters) + at most 2 other lines / 220 characters.
// Current values are kept in ui/scripts/text-budget.allow.json (ratchet): a file's value can only go DOWN; the test fails if it exceeds its recorded value
// or if a new unrecorded file exceeds the budget.
//
// Usage:
//   node scripts/text-budget.test.cjs            verify (default; CI)
//   node scripts/text-budget.test.cjs --update   LOWER the records to today's measurement (only decreases; increases or new overruns are not written)
//   node scripts/text-budget.test.cjs --init     write the records from scratch from today's measurement (writes INCREASES too: only for initial setup; later runs use --update)
//   node scripts/text-budget.test.cjs --baseline write the total with the old rules (Field hint visible, subtitle not truncated): the "before" number
//   node scripts/text-budget.test.cjs --list     per-file measurement table
//
// Measurement definition ("visible description"): inside JSX, at least 45 characters, a t('key') resolving to the EN dictionary / plain text / template-less string;
//  - counted: JSX child text and `subtitle`, `description`, `note`, and Field `hint` attributes that stay visible via `hintVisible`;
//  - not counted: inside InfoHint/InfoBox/Disclosure/HowItWorks/Stepper/CopyField/ConfirmModal, td/th/button/heading/code/pre/label/option/input,
//    role="alert"|"status", data-keep-visible, elements carrying the color classes text-danger/-warning/-success/border-danger/-warning/bg-danger/-warning
//    or a Notice whose tone is warn/danger/ok,
//    (warnings/errors/irreversible results always stay visible) and Field `hint` (now an InfoHint);
//  - subtitle attributes count at most 90 characters (components truncate a long subtitle automatically, the full text goes to the InfoHint).
// Also: dictionary length limits for new key suffixes (.sub/.info/.note/.ph/.stepN); counts of 80+ character title={t()} and 40+ character
// placeholder are ratcheted per file.
const ts = require('typescript');
const fs = require('fs');
const os = require('os');
const path = require('path');

const ROOT = path.resolve(__dirname, '..');
const SRC = path.join(ROOT, 'src');
const ALLOW = path.join(__dirname, 'text-budget.allow.json');
const argv = new Set(process.argv.slice(2));
const MODE_BASELINE = argv.has('--baseline');

const DEFAULTS = { chars: 310, lines: 3 }; // 90 subtitle + 220 other; 1 subtitle + 2 lines
const MIN_LEN = 45;
const SUBTITLE_CAP = 90;
const SUBTITLE_ATTRS = new Set(['subtitle', 'description']);
const EXEMPT_TAGS = new Set(['InfoHint', 'InfoBox', 'Disclosure', 'HowItWorks', 'Stepper', 'CopyField', 'ConfirmModal', 'td', 'th', 'Td', 'Th', 'button', 'Button', 'Btn', 'h1', 'h2', 'h3', 'h4', 'h5', 'h6', 'code', 'pre', 'label', 'option', 'input', 'textarea', 'select', 'CardHeader']);
const TONE_RX = /\b(?:text|border|bg)-(?:danger|warning|success)\b/;
// Limits for new dictionary key suffixes [EN, TR].
const KEY_CAPS = { sub: [90, 105], info: [240, 280], note: [90, 105], ph: [40, 46] };

// ---- dictionaries ----
function loadDicts() {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-budget-'));
  (function tr(dir) {
    for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
      const p = path.join(dir, e.name);
      if (e.isDirectory()) tr(p);
      else if (/\.tsx?$/.test(e.name) && !/index\.tsx$/.test(e.name)) {
        const out = path.join(tmp, path.relative(path.join(SRC, 'i18n'), p).replace(/\.tsx?$/, '.js'));
        fs.mkdirSync(path.dirname(out), { recursive: true });
        fs.writeFileSync(out, ts.transpileModule(fs.readFileSync(p, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019, esModuleInterop: true } }).outputText);
      }
    }
  })(path.join(SRC, 'i18n'));
  const flat = (o, pre = '', out = {}) => {
    for (const [k, v] of Object.entries(o)) {
      const key = pre ? `${pre}.${k}` : k;
      if (v && typeof v === 'object') flat(v, key, out);
      else out[key] = String(v);
    }
    return out;
  };
  return { en: flat(require(path.join(tmp, 'en.js')).default), tr: flat(require(path.join(tmp, 'tr.js')).default) };
}

// ---- measurement ----
function strOf(node, en) {
  // t('key', ...) | 'text' | `text` | the longest branch in conditional/logical expressions
  if (!node) return '';
  if (ts.isParenthesizedExpression(node)) return strOf(node.expression, en);
  if (ts.isStringLiteralLike(node)) return node.text;
  if (ts.isCallExpression(node) && ts.isIdentifier(node.expression) && (node.expression.text === 't' || node.expression.text === 'translate') && node.arguments[0] && ts.isStringLiteralLike(node.arguments[0])) return en[node.arguments[0].text] || '';
  if (ts.isConditionalExpression(node)) {
    const a = strOf(node.whenTrue, en);
    const b = strOf(node.whenFalse, en);
    return a.length >= b.length ? a : b;
  }
  if (ts.isBinaryExpression(node) && (node.operatorToken.kind === ts.SyntaxKind.AmpersandAmpersandToken || node.operatorToken.kind === ts.SyntaxKind.BarBarToken || node.operatorToken.kind === ts.SyntaxKind.QuestionQuestionToken)) return strOf(node.right, en);
  return '';
}
const attrText = (a, en) => (a.initializer ? (ts.isJsxExpression(a.initializer) ? strOf(a.initializer.expression, en) : ts.isStringLiteral(a.initializer) ? a.initializer.text : '') : '');
const attrByName = (attrs, name) => attrs.properties.find((p) => ts.isJsxAttribute(p) && p.name.text === name);

function measureFile(file, en) {
  const sf = ts.createSourceFile(file, fs.readFileSync(file, 'utf8'), ts.ScriptTarget.ES2019, true, ts.ScriptKind.TSX);
  const r = { chars: 0, lines: 0, titles: 0, placeholders: 0 };
  const add = (s, cap) => {
    const t = s.replace(/\s+/g, ' ').trim();
    if (t.length < MIN_LEN) return;
    r.lines++;
    r.chars += cap && !MODE_BASELINE ? Math.min(t.length, cap) : t.length;
  };
  const visit = (node, exempt) => {
    if (ts.isJsxElement(node) || ts.isJsxSelfClosingElement(node)) {
      const open = ts.isJsxElement(node) ? node.openingElement : node;
      const tag = open.tagName.getText(sf);
      const attrs = open.attributes;
      let ex = exempt || EXEMPT_TAGS.has(tag);
      const role = attrByName(attrs, 'role');
      if (role && /alert|status/.test(attrText(role, en))) ex = true;
      if (attrByName(attrs, 'data-keep-visible')) ex = true;
      const cls = attrByName(attrs, 'className');
      if (cls && cls.initializer && TONE_RX.test(cls.initializer.getText(sf))) ex = true;
      // The shared Notice in a warn/danger/ok tone is the component form of those colour classes: same exemption.
      const tone = tag === 'Notice' ? attrByName(attrs, 'tone') : null;
      if (tone && tone.initializer && /\b(?:warn|warning|danger|ok|success)\b/.test(tone.initializer.getText(sf))) ex = true;
      for (const p of attrs.properties) {
        if (!ts.isJsxAttribute(p)) continue;
        const n = p.name.text;
        const s = attrText(p, en);
        if (n === 'title' && s.length >= 80) r.titles++;
        if (n === 'placeholder' && s.length >= 40) r.placeholders++;
        if (ex) continue;
        if (SUBTITLE_ATTRS.has(n)) add(s, SUBTITLE_CAP);
        else if (n === 'note') add(s);
        else if (n === 'hint' && tag === 'Field' && (MODE_BASELINE || attrByName(attrs, 'hintVisible'))) add(s);
      }
      if (ts.isJsxElement(node)) node.children.forEach((c) => visit(c, ex));
      return;
    }
    if (ts.isJsxFragment(node)) return node.children.forEach((c) => visit(c, exempt));
    if (ts.isJsxText(node)) {
      if (!exempt) add(node.text);
      return;
    }
    if (ts.isJsxExpression(node)) {
      if (!node.expression) return;
      // Child expression: direct text or conditional JSX
      const e = node.expression;
      if (!exempt) {
        const s = strOf(e, en);
        if (s) add(s);
      }
      const walkExpr = (x) => {
        if (ts.isJsxElement(x) || ts.isJsxSelfClosingElement(x) || ts.isJsxFragment(x)) visit(x, exempt);
        else if (ts.isParenthesizedExpression(x)) walkExpr(x.expression);
        else if (ts.isConditionalExpression(x)) (walkExpr(x.whenTrue), walkExpr(x.whenFalse));
        else if (ts.isBinaryExpression(x)) walkExpr(x.right);
        else if (ts.isCallExpression(x)) x.arguments.forEach((a) => (ts.isArrowFunction(a) || ts.isFunctionExpression(a) ? (a.body && (ts.isBlock(a.body) ? ts.forEachChild(a.body, walkExpr) : walkExpr(a.body))) : walkExpr(a)));
        else if (ts.isReturnStatement(x) && x.expression) walkExpr(x.expression);
        else if (ts.isBlock(x)) x.statements.forEach(walkExpr);
      };
      walkExpr(e);
      return;
    }
    ts.forEachChild(node, (c) => visit(c, exempt));
  };
  visit(sf, false);
  return r;
}

function listFiles() {
  const out = [];
  (function walk(d) {
    for (const e of fs.readdirSync(d, { withFileTypes: true })) {
      const p = path.join(d, e.name);
      if (e.isDirectory()) {
        if (e.name !== 'i18n') walk(p);
      } else if (/\.tsx$/.test(e.name)) out.push(p);
    }
  })(path.join(SRC, 'app'));
  (function walk(d) {
    for (const e of fs.readdirSync(d, { withFileTypes: true })) {
      const p = path.join(d, e.name);
      if (e.isDirectory()) walk(p);
      else if (/\.tsx$/.test(e.name)) out.push(p);
    }
  })(path.join(SRC, 'components'));
  return out.sort();
}

function keyViolations(dict, idx) {
  const bad = [];
  for (const [k, v] of Object.entries(dict)) {
    const last = k.split('.').pop();
    const m = /^(sub|info|note|ph)$/.exec(last) || (/^step\d+$/.test(last) ? ['', 'step'] : null);
    if (!m) continue;
    const cap = m[1] === 'step' ? [70, 80][idx] : KEY_CAPS[m[1]][idx];
    if (v.length > cap) bad.push(`${k} (${v.length} > ${cap})`);
  }
  return bad;
}

// ---- run ----
const dicts = loadDicts();
const files = listFiles();
const measured = {};
for (const f of files) measured[path.relative(SRC, f)] = measureFile(f, dicts.en);

const sum = (k) => Object.values(measured).reduce((a, m) => a + m[k], 0);
if (MODE_BASELINE) {
  console.log(`baseline (old rules): files=${files.length} chars=${sum('chars')} lines=${sum('lines')}`);
  process.exit(0);
}

let allow = { defaults: DEFAULTS, files: {}, keys: [] };
if (fs.existsSync(ALLOW)) allow = JSON.parse(fs.readFileSync(ALLOW, 'utf8'));
const limitOf = (rel) => allow.files[rel] || { ...DEFAULTS, titles: 0, placeholders: 0 };
const lim = (rel, k) => (allow.files[rel] && allow.files[rel][k] !== undefined ? allow.files[rel][k] : k === 'titles' || k === 'placeholders' ? 0 : DEFAULTS[k]);

if (argv.has('--list')) {
  for (const [rel, m] of Object.entries(measured).sort((a, b) => b[1].chars - a[1].chars)) if (m.chars || m.titles || m.placeholders) console.log(`${String(m.chars).padStart(5)} ${String(m.lines).padStart(3)} t${m.titles} p${m.placeholders}  ${rel}`);
}

const keyBad = [...keyViolations(dicts.en, 0).map((x) => `EN ${x}`), ...keyViolations(dicts.tr, 1).map((x) => `TR ${x}`)];
const newKeyBad = keyBad.filter((x) => !(allow.keys || []).includes(x.replace(/ \(\d+ > \d+\)$/, '')));

if (argv.has('--update') || argv.has('--init')) {
  const init = argv.has('--init');
  const next = { defaults: DEFAULTS, files: {}, keys: init ? keyBad.map((x) => x.replace(/ \(\d+ > \d+\)$/, '')).sort() : (allow.keys || []).filter((k) => keyBad.some((b) => b.startsWith(k))) };
  for (const [rel, m] of Object.entries(measured)) {
    const old = init ? undefined : allow.files[rel];
    const over = m.chars > DEFAULTS.chars || m.lines > DEFAULTS.lines || m.titles > 0 || m.placeholders > 0;
    if (!old && !(init && over)) continue;
    const cur = old || { chars: m.chars, lines: m.lines, titles: m.titles, placeholders: m.placeholders };
    const rec = {};
    for (const k of ['chars', 'lines', 'titles', 'placeholders']) rec[k] = old ? Math.min(old[k] ?? m[k], m[k]) : cur[k];
    // A file that drops to the default is removed from the list.
    if (rec.chars <= DEFAULTS.chars && rec.lines <= DEFAULTS.lines && rec.titles === 0 && rec.placeholders === 0) continue;
    next.files[rel] = rec;
  }
  fs.writeFileSync(ALLOW, JSON.stringify(next, null, 2) + '\n');
  console.log(`text-budget: ${init ? 'init' : 'update'} -> ${Object.keys(next.files).length} dosya kaydı, ${next.keys.length} anahtar kaydı yazıldı`);
  process.exit(0);
}

const fails = [];
const lowerable = [];
for (const [rel, m] of Object.entries(measured)) {
  for (const k of ['chars', 'lines', 'titles', 'placeholders']) {
    const l = lim(rel, k);
    if (m[k] > l) fails.push(`${rel}: ${k} ${m[k]} > ${allow.files[rel] ? 'kayıtlı' : 'bütçe'} ${l}`);
    else if (allow.files[rel] && m[k] < l) lowerable.push(`${rel}: ${k} ${m[k]} < kayıtlı ${l}`);
  }
}
for (const rel of Object.keys(allow.files)) if (!measured[rel]) fails.push(`${rel}: kayıtlı dosya yok (silindi/taşındı): allow-list kaydını silin ya da --update çalıştırın`);
newKeyBad.forEach((x) => fails.push(`sözlük sınırı: ${x}`));

console.log(`text-budget: ${files.length} dosya, toplam chars=${sum('chars')} lines=${sum('lines')}, kayıtlı dosya=${Object.keys(allow.files).length}`);
if (lowerable.length) console.log(`  not: ${lowerable.length} kayıt düşürülebilir (node scripts/text-budget.test.cjs --update): ${lowerable.slice(0, 5).join('; ')}${lowerable.length > 5 ? ' ...' : ''}`);
if (fails.length) {
  console.error('\nFAIL text-budget:\n' + fails.map((f) => '  ' + f).join('\n'));
  console.error('\nMetin bütçesini aştınız: açıklamayı InfoHint/InfoBox\'a taşıyın (docs/ux/EXPLANATION_COMPONENTS.md). Kayıtlı değer yalnız düşer.');
  process.exit(1);
}
console.log('OK');
