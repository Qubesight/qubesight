// Wizard texts: TR/EN keys are equal, every key used in app.js is defined, placeholders are the same in both languages.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import { DICT } from '../web/i18n.js';

const WEB = path.join(path.dirname(fileURLToPath(import.meta.url)), '..', 'web');
const app = fs.readFileSync(path.join(WEB, 'app.js'), 'utf8');

describe('i18n', () => {
  it('TR ve EN aynı anahtarlara sahip', () => {
    const tr = Object.keys(DICT.tr).sort();
    const en = Object.keys(DICT.en).sort();
    assert.deepEqual(tr.filter((k) => !(k in DICT.en)), [], 'EN\'de eksik');
    assert.deepEqual(en.filter((k) => !(k in DICT.tr)), [], 'TR\'de eksik');
  });

  it('yer tutucular iki dilde aynı', () => {
    const names = (s) => [...s.matchAll(/\{(\w+)\}/g)].map((m) => m[1]).sort().join(',');
    for (const key of Object.keys(DICT.tr)) assert.equal(names(DICT.tr[key]), names(DICT.en[key]), `${key}: yer tutucular farklı`);
  });

  it('hiçbir metin sızmış programlama sözcüğü gibi okunmaz (EN "undefined" = TR "tanımsız" çevirisi, 2.0.140)', () => {
    for (const lang of ['tr', 'en']) {
      for (const [key, text] of Object.entries(DICT[lang])) {
        assert.doesNotMatch(text, /\b(undefined|null|NaN)\b|\[object/, `${lang}:${key}: "${text}"`);
      }
    }
  });

  it('app.js içindeki her sabit anahtar tanımlı', () => {
    const used = new Set([...app.matchAll(/\bt\('([a-z0-9_.]+)'/g)].map((m) => m[1]));
    assert.ok(used.size > 100, `beklenenden az anahtar bulundu (${used.size})`);
    const missing = [...used].filter((k) => !(k in DICT.tr));
    assert.deepEqual(missing, []);
  });

  it('dinamik anahtar aileleri tanımlı', () => {
    const families = {
      'step.': ['mode', 'check', 'admin', 'backup', 'network', 'components', 'storage', 'capacity', 'review', 'install', 'done'],
      'mode.': ['new', 'new.hint', 'recover', 'recover.hint'],
      'recover.source.': ['minio', 'minio.hint', 'sftp', 'sftp.hint'],
      // restore from backup: field labels (via field()) and validation texts (recoverIssues)
      'recover.': ['endpoint', 'bucket', 'accessKey', 'secretKey', 'sftpHost', 'sftpPort', 'sftpUser', 'sftpPassword', 'sftpPath', 'sftpHostKey', 'passphrase', 'hotDays'],
      'recover.err.': ['endpoint', 'endpoint_underscore', 'bucket', 'access_key', 'secret_key', 'sftp_host', 'sftp_port', 'sftp_user', 'sftp_path', 'host_key', 'sftp_password', 'passphrase_required', 'passphrase_format', 'hot_days'],
      'review.what.recover.': ['1', '2', '3', '4', '5', '6'],
      'done.next.recover.': ['1', '2', '3'],
      // place in the cluster on restore (the "Test the backup" response) and the summary/last page texts of rejoining
      'recover.place.': ['standalone', 'first', 'rejoin'],
      'recover.check.': ['ok', 'passphrase', 'unreachable', 'host_key', 'no_backup', 'no_image', 'check_failed', 'backup_invalid', 'schema_newer'],
      'review.what.rejoin.': ['1', '2', '3', '4', '5'],
      'done.next.rejoin.': ['1', '2', '3'],
      'storage.mode.': ['local', 'external', 'off', 'local.hint', 'external.hint', 'off.hint'],
      'storage.err.': ['hot_days', 'cold_years', 'bucket', 'endpoint', 'endpoint_underscore', 'access_key', 'secret_required', 'secret_key'],
      'stage.': ['checks', 'config', 'sizing', 'ports', 'build', 'restore_keys', 'restore_plan', 'cluster_rejoin', 'start', 'health', 'restore_data', 'backup_key', 'backup_dest', 'vault', 'vip', 'verify', 'gateway'],
      'hint.': ['port_in_use', 'disk_full', 'docker_permission', 'pull_denied', 'dns', 'network', 'out_of_memory', 'container_name', 'unhealthy', 'build_failed', 'generic',
        'restore_open', 'restore_passphrase', 'restore_unreachable', 'restore_host_key', 'restore_no_backup', 'restore_failed', 'restore_schema_newer'],
      'check.docker.fail.': ['missing', 'permission', 'unreachable', 'timeout'],
      'check.docker.fix.': ['missing', 'permission', 'unreachable', 'timeout'],
      'network.port.': ['ui', 'api', 'syslog', 'kafka', 'snmp', 'clickhouseHttp', 'clickhouseNative'],
      'capacity.verdict.': ['ok', 'tight', 'low'],
      'capacity.path.': ['syslog', 'kafka'],
      'capacity.sql.': ['simple', 'heavy'],
      'review.admin.': ['generate', 'custom', 'existing'],
      'fatal.': ['no_session', 'token_used', 'token_expired', 'token_invalid', 'too_many_attempts', 'session_expired', 'client_mismatch', 'unreachable'],
      'done.next.': ['1', '2', '3', '4'],
      'review.what.': ['1', '2', '3', '4', '5'],
    };
    for (const [prefix, names] of Object.entries(families)) for (const n of names) assert.ok(`${prefix}${n}` in DICT.tr, `${prefix}${n} yok`);
    // there is a text for every check id/status the server can produce
    for (const k of ['bash.ok', 'bash.fail', 'files.ok', 'files.fail', 'compose.ok', 'compose.fail', 'memory.ok', 'memory.warn', 'cpu.ok', 'disk.ok', 'disk.warn', 'disk.fail', 'python.ok', 'python.warn', 'existing.info', 'previous_env.info', 'leftover_data.warn', 'leftover_volumes.warn', 'ports.ok', 'ports.warn', 'docker.ok']) {
      assert.ok(`check.${k}` in DICT.tr, `check.${k} yok`);
    }
  });
});
