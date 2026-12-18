#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Unit test of lib/auditActions.ts: readable TR/EN names of the self-audit action codes (no raw code, underscore or id may remain).
// Usage: node scripts/audit-actions.test.cjs [--list]   (--list: prints the translation of all known codes)
const ts = require('typescript');
const fs = require('fs');
const path = require('path');
const Module = require('module');
const assert = require('assert');

const src = path.resolve(__dirname, '..', 'src');
function load(file, stubs = {}) {
  const out = ts.transpileModule(fs.readFileSync(file, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019, esModuleInterop: true } }).outputText;
  const m = new Module(file);
  m.filename = file;
  m.paths = Module._nodeModulePaths(path.dirname(file));
  const origRequire = m.require.bind(m);
  m.require = (id) => (id in stubs ? stubs[id] : origRequire(id));
  m._compile(out, file);
  return m.exports;
}
const dicts = {
  tr: load(path.join(src, 'i18n/dictionaries/auditActions.tr.ts')).default,
  en: load(path.join(src, 'i18n/dictionaries/auditActions.en.ts')).default,
};
let locale = 'tr';
function get(o, key) {
  return key.split('.').reduce((n, p) => (n && typeof n === 'object' ? n[p] : undefined), o);
}
const i18n = {
  getStaticLocale: () => locale,
  translate: (key, params) => {
    let s = get(dicts[locale], key);
    if (typeof s !== 'string') return key;
    for (const [k, v] of Object.entries(params || {})) s = s.replaceAll(`{${k}}`, String(v));
    return s;
  },
};
const { auditActionLabel, auditCategoryLabel, auditTargetLabel, auditTargetText } = load(path.join(src, 'lib/auditActions.ts'), { '@/i18n': i18n });

const cases = {
  tr: {
    login_success: 'Oturum açıldı',
    password_change_failed: 'Parola değiştirilemedi',
    put_assurance_identity_sso: 'SSO ayarları güncellendi',
    put_assurance_identity_sod_policy: 'Görev ayrılığı politikası güncellendi',
    get_system_time_zone: 'Görüntüleme saat dilimi görüntülendi',
    view_assurance_audit_events: 'Denetim kayıtları görüntülendi',
    post_filebeat_settings: 'Filebeat ayarları kaydedildi',
    post_kinesis_integrations: 'Kinesis entegrasyonu oluşturuldu',
    delete_eventhub_integrations: 'Event Hub entegrasyonu silindi',
    post_assurance_sensitive_rules_test: 'Sınıflandırma kuralı: sınandı',
    post_assurance_cluster_nodes_5_preflight: 'Küme düğümü: ön denetim yapıldı',
    post_guardium_ignore_proposals_ign_70707221df48c993d9e1_link: 'Gürültü önerisi: onay bağlantısı üretildi',
    post_guardium_ignore_rules_2_revert: 'Gürültü kuralı: geri alındı',
    post_guardium_ignore_dry_run: 'Gürültü azaltma: deneme çalıştırıldı',
    post_assurance_identity_ldap_test_login: 'LDAP ayarları: giriş sınaması yapıldı',
    restore_envs: 'Arşiv ortamları kaydedildi',
    mfa_enroll_failed: 'MFA kaydı başarısız',
    channel_tested_failed: 'Bildirim kanalı sınandı (başarısız)',
    assistant_chat_question: 'Asistana soru soruldu',
    assistant_session_delete: 'Asistan sohbeti silindi',
    assistant_org_instructions_update: 'Asistan kurum talimatları değiştirildi',
    '': '—',
  },
  en: {
    login_success: 'Signed in',
    put_assurance_identity_sso: 'SSO settings updated',
    post_assurance_cluster_nodes_5_join: 'Cluster node: cluster join started',
    get_analytics_dash: 'Analytics dashboard viewed',
  },
};
for (const [lc, m] of Object.entries(cases)) {
  locale = lc;
  for (const [code, want] of Object.entries(m)) assert.strictEqual(auditActionLabel(code), want, `${lc} ${code}`);
}
locale = 'tr';
assert.strictEqual(auditCategoryLabel('account'), 'Hesap');
assert.strictEqual(auditCategoryLabel('weird'), 'weird');

// None of the known codes may stay raw (no underscore, no hex id).
const lab = fs.readFileSync(path.join(__dirname, 'fixtures/audit-actions-observed.txt'), 'utf8').split('\n').map((s) => s.trim()).filter(Boolean);
for (const lc of ['tr', 'en']) {
  locale = lc;
  for (const code of lab) {
    const s = auditActionLabel(code);
    assert.ok(!/_/.test(s), `${lc} ${code} → ${s} alt çizgi içeriyor`);
    assert.ok(!/[0-9a-f]{8,}/.test(s), `${lc} ${code} → ${s} kimlik içeriyor`);
    if (process.argv.includes('--list')) console.log(`${lc}\t${code}\t${s}`);
  }
}

// The event category picks the meaning of a code written by more than one feature.
for (const [lc, want] of [['en', ['Classification rule saved', 'Alert rule saved', 'Classification rule deleted', 'Alert rule deleted']], ['tr', ['Sınıflandırma kuralı kaydedildi', 'Alarm kuralı kaydedildi', 'Sınıflandırma kuralı silindi', 'Alarm kuralı silindi']]]) {
  locale = lc;
  assert.deepStrictEqual([auditActionLabel('rule_saved', 'sensitive'), auditActionLabel('rule_saved', 'alert'), auditActionLabel('rule_deleted', 'sensitive'), auditActionLabel('rule_deleted')], want, `${lc} byCategory`);
  assert.ok(auditActionLabel('rule_toggled', 'sensitive') !== auditActionLabel('rule_toggled', 'alert'), `${lc} rule_toggled by category`);
}
// A refused or failed request never reads as done: the label names the attempt and says it was refused / failed.
for (const [lc, refused, failed] of [
  ['en', 'Person tickets: Delete (refused)', 'Notification channel: Update (failed)'],
  ['tr', 'Kişi talepleri: Silme (reddedildi)', 'Bildirim kanalı: Güncelleme (başarısız)'],
]) {
  locale = lc;
  const r = auditActionLabel('request_refused', 'config', { attempted_action: 'delete_person_tickets_tck_12' });
  const f = auditActionLabel('request_failed', 'notify', { attempted_action: 'put_assurance_notifications_channels_3' });
  assert.ok(!/deleted|silindi|updated|güncellendi/i.test(r + f), `${lc}: refused/failed labels must not read as done: ${r} / ${f}`);
  assert.ok(/\((refused|reddedildi)\)$/.test(r) && /\((failed|başarısız)\)$/.test(f), `${lc}: ${r} / ${f}`);
  assert.deepStrictEqual([r, f], [refused, failed], lc);
  assert.ok(auditActionLabel('request_refused') !== 'request_refused', `${lc}: request_refused without details has a label`);
}
// Every write route can leave a generic record (a refusal at least): its path must resolve to a named resource in TR and EN, so the
// label is never raw path words. Routes come from the server's route table (fixtures/role-mutations.json).
{
  const routes = JSON.parse(fs.readFileSync(path.join(__dirname, 'fixtures/role-mutations.json'), 'utf8')).routes;
  const unnamed = [];
  for (const lc of ['tr', 'en']) {
    const res = dicts[lc].auditActions.res;
    for (const r of routes) {
      if (!r.path.startsWith('/api/v1/')) continue;
      const toks = r.path.slice('/api/v1/'.length).replace(/\{[^}]+\}/g, '').split(/[/-]/).filter(Boolean);
      if (!toks.some((_, i) => res[toks.slice(0, toks.length - i).join('_')])) unnamed.push(`${lc} ${r.method} ${r.path}`);
    }
  }
  assert.deepStrictEqual(unnamed, [], `write routes without a resource name in auditActions.res:\n${unnamed.join('\n')}`);
  locale = 'en';
  assert.strictEqual(auditActionLabel('request_refused', '', { attempted_action: 'post_person_tickets_tck_1034_close' }), 'Person tickets (close): Action (refused)');
  // rc3 RB3: a refused POST to a collection names the attempted create; parse rules are named as such.
  assert.strictEqual(auditActionLabel('request_refused', '', { attempted_action: 'post_assurance_notifications_channels' }), 'Notification channel: Create (refused)');
  assert.strictEqual(auditActionLabel('request_refused', '', { attempted_action: 'post_system_policies' }), 'Parse rule: Create (refused)');
  assert.strictEqual(auditActionLabel('request_refused', '', { attempted_action: 'post_assurance_notifications_channels_3_test' }), 'Notification channel (test): Action (refused)');
  locale = 'tr';
  assert.strictEqual(auditActionLabel('request_refused', '', { attempted_action: 'post_assurance_notifications_channels' }), 'Bildirim kanalı: Oluşturma (reddedildi)');
  locale = 'en';
}
// Codes that were shown as English humanized text on the TR screen.
locale = 'tr';
for (const [code, want] of [['person_ticket_close', 'Kişi talebi kapatıldı'], ['person_ticket_note', 'Kişi talebine not eklendi'], ['report_delivery_sent', 'Rapor teslimi gönderildi']]) {
  assert.strictEqual(auditActionLabel(code), want, code);
}
// Target types: labelled, raw id kept.
locale = 'en';
assert.strictEqual(auditTargetText('person_ticket', 'TCK-1034'), 'Person ticket: TCK-1034');
assert.strictEqual(auditTargetText('directory_account', '37'), 'Account directory entry: 37');
assert.strictEqual(auditTargetText('', 'x'), 'x');
assert.strictEqual(auditTargetLabel('brand_new_kind'), 'Brand new kind');
locale = 'tr';
assert.strictEqual(auditTargetText('report_delivery', '10'), 'Rapor teslimi: 10');

// Against the Go sources: every literal action code and target type the server writes has a TR and EN name; a code written under
// more than one category has a byCategory entry for every category except the one its plain entry describes.
const { available, eeAvailable } = require('./lib/monorepo.cjs');
if (available) {
  const { goAudit } = require('./lib/go-audit.cjs');
  const g = goAudit();
  // The helpers are derived from Go signatures; these writers prove the derivation still reaches wrappers (PolicyManager.audit func
  // field, ingest policies), filebeat/cloudwatch managers and the cold-tier violation note.
  if (eeAvailable) for (const tt of ['ingest_policy', 'kafka_user', 'cloudwatch_logs_integration', 'cold_late_exception', 'person_ticket', 'unparsed_queue'])
    assert.ok(g.targetTypes.has(tt), `go-audit no longer finds target type ${tt}: the helper derivation broke`);
  // Codes written through a local closure (audit := func(...)) and through a variable (act := "..."; audit(r, act, ...)).
  if (eeAvailable) for (const code of ['automation_rule_created', 'automations_paused', 'agent_disabled', 'siem_forwarder_created'])
    assert.ok(g.actions.some((x) => x.action === code), `go-audit no longer finds action ${code}: closure/variable helpers are missed`);
  const missing = [];
  for (const lc of ['tr', 'en']) {
    const d = dicts[lc].auditActions;
    for (const { action, file } of g.actions) {
      const tokens = action.split('_');
      const generic = ['get', 'post', 'put', 'patch', 'delete', 'view'].includes(tokens[0]);
      if (!d.codes[action] && !(action.endsWith('_failed') && d.codes[action.slice(0, -7)]) && !generic) missing.push(`${lc} code ${action} (${file})`);
    }
    for (const tt of g.targetTypes) if (!d.targets[tt]) missing.push(`${lc} target ${tt}`);
  }
  const cats = new Map();
  for (const { action, category } of g.actions) if (category) cats.set(action, new Set([...(cats.get(action) || []), category]));
  for (const [action, set] of cats) {
    if (set.size < 2) continue;
    const scopedCats = [...set].filter((c) => dicts.en.auditActions.byCategory[c]?.[action]);
    if (scopedCats.length < set.size - 1) missing.push(`byCategory ${action}: written under ${[...set].join(', ')}`);
  }
  assert.deepStrictEqual(missing, [], `audit labels missing:\n${missing.join('\n')}`);
  console.log(`audit-actions: ${new Set(g.actions.map((a) => a.action)).size} Go action codes and ${g.targetTypes.size} target types labelled (TR/EN)`);
} else {
  console.log('SKIP audit-actions Go source check (standalone UI checkout)');
}
console.log(`audit-actions: ${Object.values(cases).reduce((n, m) => n + Object.keys(m).length, 0)} örnek + ${lab.length} lab kodu TR/EN tamam`);
