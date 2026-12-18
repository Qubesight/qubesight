#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Unit test of components/pipeline/parseWizardLib.ts: the New rule wizard recognizes the sample line's format (syslog header + JSON / key=value / CEF /
// delimited body) and produces a scoped PARSER_RULE pattern and field mapping. The produced pattern is applied to the sample with a JS RegExp (Go/Rust named group syntax (?P<..> is converted to (?<..>)):
// it must match a line that carries the mapping and the scope, and must not match a Guardium JSON line that does not carry the scope.
// Usage: node scripts/parse-wizard-lib.test.cjs
const ts = require('typescript');
const fs = require('fs');
const path = require('path');
const Module = require('module');
const assert = require('assert');

const file = path.resolve(__dirname, '..', 'src', 'components', 'pipeline', 'parseWizardLib.ts');
const out = ts.transpileModule(fs.readFileSync(file, 'utf8'), {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText;
const m = new Module(file);
m.filename = file;
m._compile(out, file);
const L = m.exports;

let pass = 0;
let fail = 0;
function test(name, fn) {
  try {
    fn();
    pass++;
    console.log(`ok   ${name}`);
  } catch (e) {
    fail++;
    console.log(`FAIL ${name}\n     ${e.message}`);
  }
}
const js = (re) => new RegExp(re.replace(/\(\?P</g, '(?<'));
const guardiumJson = '<14>Nov 9 12:00:00 gdm01 guardium: {"time":"2026-11-09 12:00:00","db_user":"u","sql_query":"SELECT 1"}';

test('RFC 3164 + anahtar=değer: ayraç, kapsam, eşleme', () => {
  const s = '<134>Nov  9 18:02:14 app01 myapp[42]: user=alice ip=192.0.2.11 query="SELECT * FROM t" custom=7';
  const d = L.detect(s);
  assert.strictEqual(d.spec.header, 'rfc3164');
  assert.strictEqual(d.spec.body, 'kv');
  assert.strictEqual(d.spec.kvField, 'space');
  assert.strictEqual(d.spec.kvValue, 'eq');
  assert.strictEqual(d.spec.anchor, 'myapp');
  const r = L.buildRule(d.spec, { user: 'db_user', ip: 'client_ip', syslog_host: 'server_hostname' });
  assert.ok(!r.error, r.error);
  const g = js(r.regex).exec(s).groups;
  assert.strictEqual(g.server_hostname, 'app01');
  assert.strictEqual(g.kv_payload, 'user=alice ip=192.0.2.11 query="SELECT * FROM t" custom=7');
  const fm = JSON.parse(r.fieldMappings);
  assert.deepStrictEqual(fm, { user: 'db_user', ip: 'client_ip', __kv_field: 'space', __kv_value: 'eq' });
  assert.ok(!js(r.regex).test(guardiumJson), 'kapsam dışı satır eşleşmemeli');
});

test('Pipe ayraçlı anahtar=değer, başlıksız: ilk anahtar kapsam olur', () => {
  const s = 'evt=login|usr=bob|src=192.0.2.5|db=crm';
  const d = L.detect(s);
  assert.strictEqual(d.spec.body, 'kv');
  assert.strictEqual(d.spec.kvField, 'pipe');
  assert.strictEqual(d.spec.anchor, 'evt=');
  const r = L.buildRule(d.spec, {});
  assert.ok(js(r.regex).test(s));
  assert.ok(!js(r.regex).test(guardiumJson));
  assert.strictEqual(JSON.parse(r.fieldMappings).__kv_field, 'pipe');
});

test('RFC 5424 + JSON gövde', () => {
  const s = '<134>1 2026-11-09T18:02:14Z h1 dbproxy - - - {"login":"carol","stmt":"DELETE FROM x","client":"192.0.2.22"}';
  const d = L.detect(s);
  assert.strictEqual(d.spec.header, 'rfc5424');
  assert.strictEqual(d.spec.body, 'json');
  assert.strictEqual(d.spec.anchor, 'dbproxy');
  const r = L.buildRule(d.spec, { login: 'db_user', stmt: 'sql', syslog_time: 'time' });
  const g = js(r.regex).exec(s).groups;
  assert.strictEqual(g.time, '2026-11-09T18:02:14Z');
  assert.strictEqual(g.json_payload, '{"login":"carol","stmt":"DELETE FROM x","client":"192.0.2.22"}');
  assert.deepStrictEqual(JSON.parse(r.fieldMappings), { login: 'db_user', stmt: 'sql' });
});

test('CEF: üretici|ürün kapsamı, uzantı kv_payload', () => {
  const s = 'CEF:0|Acme|DBFW|1.0|100|Query|5|suser=dave src=192.0.2.33 msg=hello';
  const d = L.detect(s);
  assert.strictEqual(d.spec.body, 'cef');
  assert.strictEqual(d.spec.anchor, 'Acme|DBFW');
  const r = L.buildRule(d.spec, { suser: 'db_user', cef_severity: 'severity' });
  const g = js(r.regex).exec(s).groups;
  assert.strictEqual(g.severity, '5');
  assert.strictEqual(g.kv_payload, 'suser=dave src=192.0.2.33 msg=hello');
  assert.ok(!js(r.regex).test('CEF:0|Other|X|1|1|n|1|a=b'));
});

test('Ayraçlı (CSV): sıralı gruplar, eşleme grubun adını değiştirir, kapsam ilk sütun', () => {
  const s = 'AUDIT;2026-11-09 18:02:14;eve;192.0.2.44;SELECT 1';
  const d = L.detect(s);
  assert.strictEqual(d.spec.body, 'delimited');
  assert.strictEqual(d.spec.delim, 'semicolon');
  assert.strictEqual(d.spec.columns, 5);
  assert.strictEqual(d.spec.anchor, 'AUDIT');
  const r = L.buildRule(d.spec, { field_2: 'time', field_3: 'db_user', field_4: 'client_ip', field_5: 'sql' });
  const g = js(r.regex).exec(s).groups;
  assert.strictEqual(g.time, '2026-11-09 18:02:14');
  assert.strictEqual(g.db_user, 'eve');
  assert.strictEqual(g.sql, 'SELECT 1');
  assert.ok(!js(r.regex).test('OTHER;a;b;c;d'));
});

test('LEEF yerleşik ayrıştırıcıya bırakılır; kapsamsız kural üretilmez', () => {
  assert.strictEqual(L.detect('LEEF:1.0|IBM|Guardium|11|x|dbUser=a').spec.body, 'leef');
  assert.strictEqual(L.buildRule({ ...L.detect('a=1 b=2').spec, body: 'leef' }, {}).error, 'leef_builtin');
  assert.strictEqual(L.buildRule({ ...L.detect('a=1 b=2').spec, anchor: '' }, {}).error, 'anchor_required');
});

test('Hedef önerileri ve aynı hedefin tek alana verilmesi', () => {
  assert.strictEqual(L.suggestTarget('User_Name'), 'db_user');
  assert.strictEqual(L.suggestTarget('src'), 'client_ip');
  assert.strictEqual(L.suggestTarget('@timestamp'), 'time');
  assert.strictEqual(L.suggestTarget('foo'), '');
  const mp = L.suggestMapping([{ key: 'user' }, { key: 'login' }, { key: 'dbuser', autoColumn: 'db_user' }, { key: 'query' }]);
  assert.deepStrictEqual(mp, { query: 'sql' }); // db_user is already read automatically
});

test('Sıradan sözcük kapsam önerilmez; serbest metin satırı "Fareyle seç" ile açılır (2.0.105)', () => {
  const d = L.detect('<134>1 - qs104probe test - - - QS104INST seq=3775');
  assert.strictEqual(d.spec.body, 'select');
  const d2 = L.detect('<134>1 - host test - - - alpha=1 beta=2');
  assert.strictEqual(d2.spec.body, 'kv');
  assert.notStrictEqual(d2.spec.anchor.trim(), 'test', 'uygulama adı "test" kapsam olmamalı');
  assert.strictEqual(d2.spec.anchor, 'alpha=');
  assert.strictEqual(L.buildRule({ ...d.spec }, {}).error, 'select_required');
});

test('Seçimler ↔ parçalar: birleşim satırın kendisi, çakışan seçim atlanır', () => {
  const line = '<134>1 - app - - - user=bob src=192.0.2.7';
  const spans = [{ start: line.indexOf('192.0.2.7'), end: line.length, name: 'client_ip' }, { start: line.indexOf('bob'), end: line.indexOf('bob') + 3, name: 'db_user' }, { start: 2, end: 30, name: 'x' }];
  const pieces = L.spansToPieces(line, spans);
  assert.strictEqual(pieces.map((p) => p.text).join(''), line);
  assert.deepStrictEqual(pieces.filter((p) => p.name).map((p) => p.name), ['x', 'client_ip'], 'x (2..30) db_user ile çakışır, db_user atlanır');
  const back = L.piecesToSpans(L.spansToPieces(line, spans.slice(0, 2)));
  assert.deepStrictEqual(back.map((s) => s.name), ['db_user', 'client_ip']);
  assert.strictEqual(line.slice(back[0].start, back[0].end), 'bob');
});

test('Anahtar seçilince değer yakalanır (seq → 5), değer seçimi aynen kalır', () => {
  const line = '<134>1 - qs102probe test - - - QS102INST seq=5';
  const k = line.indexOf('seq');
  assert.deepStrictEqual(L.keyValueRange(line, k, k + 3), { start: line.length - 1, end: line.length });
  assert.strictEqual(L.keyValueRange(line, line.length - 1, line.length), null, 'değerin kendisi anahtar değil');
  const j = '{"user":"alice","n":42} x';
  const u = j.indexOf('user');
  assert.deepStrictEqual(j.slice(...Object.values(L.keyValueRange(j, u, u + 4))), 'alice');
  const n = j.indexOf('"n"') + 1;
  assert.strictEqual(j.slice(...Object.values(L.keyValueRange(j, n, n + 1))), '42');
  const kv = 'DBUser=qsqw_3|ServerType=ORACLE';
  assert.strictEqual(kv.slice(...Object.values(L.keyValueRange(kv, 0, 6))), 'qsqw_3');
  const s2 = "sql='select 1' x=2";
  assert.strictEqual(s2.slice(...Object.values(L.keyValueRange(s2, 0, 3))), 'select 1');
  assert.strictEqual(L.keyValueRange('see http://x', 4, 8), null, 'http:// anahtar değil');
  assert.strictEqual(L.keyValueRange('abcseq=5', 3, 6), null, 'sözcüğün ortası');
});

test('Seçilen bölge anahtar/değer çiftlerine bölünür: "=", ":" ve "," ayraçları, tahmin', () => {
  const pairs = (line, kv, pair) => L.splitKV(line, 0, line.length, kv, pair).map((p) => [p.key, line.slice(p.valueStart, p.valueEnd), p.quote || '']);
  // "=" + space; QS102INST, which has no delimiter, stays fixed
  const a = 'QS102INST seq=5 user=ali ip=192.0.2.1';
  assert.deepStrictEqual(pairs(a, '=', ' '), [['seq', '5', ''], ['user', 'ali', ''], ['ip', '192.0.2.1', '']]);
  assert.deepStrictEqual(L.detectKVSeps(a, 0, a.length), { kv: '=', pair: ' ', n: 3 });
  // ":" + ","
  const b = 'a:1,b:2,host:db01';
  assert.deepStrictEqual(pairs(b, ':', ','), [['a', '1', ''], ['b', '2', ''], ['host', 'db01', '']]);
  assert.deepStrictEqual(L.detectKVSeps(b, 0, b.length), { kv: ':', pair: ',', n: 3 });
  // "," key-value separator + space pair separator
  const c = 'seq,5 user,ali';
  assert.deepStrictEqual(pairs(c, ',', ' '), [['seq', '5', ''], ['user', 'ali', '']]);
  assert.deepStrictEqual(L.detectKVSeps(c, 0, c.length), { kv: ',', pair: ' ', n: 2 });
  // Quoted value (delimiter inside) and JSON-style "key": value
  const d = 'q="select a, b" n=2';
  assert.deepStrictEqual(pairs(d, '=', ' '), [['q', 'select a, b', '"'], ['n', '2', '']]);
  const e = '"user":"alice","n":5';
  assert.deepStrictEqual(pairs(e, ':', ','), [['user', 'alice', '"'], ['n', '5', '']]);
  // Single pair
  const f = '<134>1 - qs102probe test - - - QS102INST seq=5';
  const k = f.indexOf('seq=5');
  const one = L.splitKV(f, k, f.length, '=', ' ');
  assert.strictEqual(one.length, 1);
  assert.strictEqual(f.slice(one[0].valueStart, one[0].valueEnd), '5');
  assert.strictEqual(L.keyToName('user.name'), 'user_name');
  assert.strictEqual(L.keyToName('2fa'), 'f_2fa');
});

test('Özel çift ayracı ("||") ve syslog başlık alanları', () => {
  const a = 'a=1 || b=2 || c=x y';
  const p = L.splitKV(a, 0, a.length, '=', '||').map((x) => [x.key, a.slice(x.valueStart, x.valueEnd)]);
  assert.deepStrictEqual(p, [['a', '1'], ['b', '2'], ['c', 'x y']]);
  const h = '<134>1 - qs104probe test - - - QS104INST seq=3774';
  const end = h.indexOf(' seq=');
  const f = L.syslogHeaderFields(h, 0, end).map((x) => [x.name, h.slice(x.start, x.end)]);
  assert.deepStrictEqual(f, [['syslog_pri', '134'], ['syslog_host', 'qs104probe'], ['syslog_app', 'test']]);
  const b = '<14>Nov 18 05:30:09 db01 mysqld: x=1';
  assert.deepStrictEqual(L.syslogHeaderFields(b, 0, b.indexOf('mysqld:') + 7).map((x) => [x.name, b.slice(x.start, x.end)]), [['syslog_pri', '14'], ['syslog_host', 'db01'], ['syslog_app', 'mysqld']]);
});

test('Gövdedeki kapsam uygulama adı yerine konmaz: desen örnekle eşleşir (2.0.105)', () => {
  const s = '<134>1 - qsrq105 test - - - QSRQ105 seq=5 user=u2';
  const d = L.detect(s);
  assert.strictEqual(d.spec.body, 'kv');
  assert.strictEqual(d.spec.anchor, 'QSRQ105');
  const r = L.buildRule(d.spec, { user: 'db_user' });
  const g = js(r.regex).exec(s);
  assert.ok(g, 'desen örnek satırla eşleşmeli: ' + r.regex);
  assert.strictEqual(g.groups.syslog_app, 'test');
  assert.ok(g.groups.kv_payload.includes('QSRQ105'));
  assert.strictEqual(js(r.regex).exec('<134>1 - qsrq105 test - - - OTHER seq=5 user=u2'), null, 'kapsamsız satır eşleşmemeli');
  // If the scope is the application name it is still put in the header.
  const r2 = L.buildRule({ ...d.spec, anchor: 'test' }, {});
  assert.ok(/\(\?P<syslog_app>test\)/.test(r2.regex), r2.regex);
  // RFC 3164: the scope in the body is also searched in the body.
  const s3 = '<14>Nov 9 12:00:00 db01 myapp: AUDIT user=a op=b';
  const d3 = L.detect(s3);
  const r3 = L.buildRule({ ...d3.spec, anchor: 'AUDIT' }, {});
  assert.ok(js(r3.regex).exec(s3), r3.regex);
});

test('Değeri "-" olan alan eşleme önerisi almaz (syslog boş zamanı olay zamanı olmaz, 2.0.105)', () => {
  const m = L.suggestMapping([{ key: 'syslog_time', value: '-' }, { key: 'syslog_host', value: 'h1' }, { key: 'user', value: 'u2' }]);
  assert.strictEqual(m.syslog_time, undefined);
  assert.strictEqual(m.user, 'db_user');
  assert.strictEqual(L.suggestMapping([{ key: 'syslog_time', value: '2026-11-19T15:08:20Z' }]).syslog_time, 'time');
});

test('Suggested rule name: scope + format name in the UI language, no "(key=value)" (rc1 #36)', () => {
  const d = L.detect('<134>1 - qsrq105 test - - - QSRQ105 seq=5 user=u2');
  assert.strictEqual(d.spec.body, 'kv');
  // The wizard passes t(`pipeWiz.body.${body}`); the dictionaries hold these labels.
  const dict = (lang) => fs.readFileSync(path.join(__dirname, '..', 'src', 'i18n', 'dictionaries', `pipeWiz.${lang}.ts`), 'utf8');
  assert.ok(/\bkv: 'Anahtar=değer'/.test(dict('tr')), 'TR label of the kv format');
  assert.ok(/\bkv: 'Key=value'/.test(dict('en')), 'EN label of the kv format');
  assert.strictEqual(L.suggestName(d.spec, 'Anahtar=değer'), 'QSRQ105 Anahtar=değer');
  assert.strictEqual(L.suggestName(d.spec, 'Key=value'), 'QSRQ105 Key=value');
  assert.ok(!/key=value|\(/.test(L.suggestName(d.spec, 'Anahtar=değer')));
  assert.strictEqual(L.suggestName({ ...d.spec, body: 'json' }), 'QSRQ105 json');
});

console.log(`\n${pass} geçti, ${fail} başarısız`);
process.exit(fail ? 1 : 0);
