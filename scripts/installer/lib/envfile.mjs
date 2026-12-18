// Reading .env (writing is install.sh's job: the rules for not touching existing secret values and data are there).

import fs from 'node:fs';

/** KEY=VALUE satırlarını okur (yorum ve boş satırlar atlanır; son değer kazanır — install.sh'ın env_get'iyle aynı). */
export function parseEnv(text) {
  const values = {};
  for (const raw of String(text).split(/\r?\n/)) {
    const line = raw.trim();
    if (!line || line.startsWith('#')) continue;
    const i = line.indexOf('=');
    if (i <= 0) continue;
    values[line.slice(0, i).trim()] = line.slice(i + 1).trim();
  }
  return values;
}

export function readEnvFile(file) {
  try {
    return { exists: true, values: parseEnv(fs.readFileSync(file, 'utf8')) };
  } catch {
    return { exists: false, values: {} };
  }
}

/** Sihirbaz formunun varsayılanları: var olan .env, yoksa .env.example. */
export function readDefaults(repo) {
  const current = readEnvFile(`${repo}/.env`);
  const template = readEnvFile(`${repo}/.env.example`);
  const v = (key, fallback = '') => {
    const cur = current.values[key];
    if (cur !== undefined && cur !== '') return cur;
    const tpl = template.values[key];
    return tpl !== undefined && tpl !== '' ? tpl : fallback;
  };
  const profiles = (current.exists && current.values.COMPOSE_PROFILES !== undefined ? current.values.COMPOSE_PROFILES : v('COMPOSE_PROFILES', 'restore,updater'))
    .split(',')
    .map((p) => p.trim())
    .filter(Boolean);
  return {
    envExists: current.exists,
    project: v('COMPOSE_PROJECT_NAME', 'qubesight'),
    adminUser: v('BOOTSTRAP_ADMIN_USER', 'admin'),
    publicHost: current.exists ? v('QUBESIGHT_PUBLIC_HOST', '') : '',
    // Empty on a new install: the wizard suggests the server's time zone (the template's Europe/Istanbul is not suggested).
    timezone: current.exists ? v('TZ', 'UTC') : '',
    bindPublic: v('BIND_PUBLIC', '0.0.0.0'),
    // Log entry virtual IP (install.sh --vip): "address/prefix"; empty if none.
    ingestVip: current.values.QUBESIGHT_INGEST_VIP ? `${current.values.QUBESIGHT_INGEST_VIP}${current.values.QUBESIGHT_INGEST_VIP_PREFIX ? `/${current.values.QUBESIGHT_INGEST_VIP_PREFIX}` : ''}` : '',
    ports: {
      ui: Number(v('UI_PORT', '3000')),
      api: Number(v('API_PORT', '8085')),
      syslog: Number(v('SYSLOG_PORT', '5140')),
      kafka: Number(v('KAFKA_PORT', '9092')),
      snmp: Number(v('SNMP_TRAP_PORT', '162')),
      clickhouseHttp: Number(v('CLICKHOUSE_HTTP_PORT', '8123')),
      clickhouseNative: Number(v('CLICKHOUSE_NATIVE_PORT', '9002')),
    },
    profiles: {
      restore: profiles.includes('restore'),
      updater: profiles.includes('updater'),
      minio: profiles.includes('minio'),
      // Embedded language model: on an existing install the choice in .env; on a new install null -> the pre-check decides by the server's memory/cores.
      assistant: current.exists ? profiles.includes('assistant') : null,
    },
    expected: {
      tps: current.values.EXPECTED_TPS ? Number(current.values.EXPECTED_TPS) : null,
      ingestPath: v('EXPECTED_INGEST_PATH', 'syslog'),
      sqlProfile: v('EXPECTED_SQL_PROFILE', 'simple'),
    },
    // Hot/cold data (install.sh --cold-mode ...). If mode is empty no choice was made: on a new install the default is local MinIO, off on an install that predates
    // the cold store (existing behaviour). The secret key is NEVER sent to the browser; in local mode the access key is MinIO's root
    // user, so it is not sent either.
    cold: (() => {
      const c = current.values;
      const mode = ['local', 'external', 'off'].includes(c.QUBESIGHT_COLD_MODE) ? c.QUBESIGHT_COLD_MODE : '';
      const num = (key, d) => (/^\d+$/.test(c[key] || '') ? Number(c[key]) : d);
      return {
        mode,
        defaultMode: mode || (current.exists ? 'off' : 'local'),
        hotDays: num('QUBESIGHT_HOT_DAYS', 365),
        hotMode: c.QUBESIGHT_HOT_MODE === 'days' ? 'days' : 'disk', // default disk fullness
        hotDiskPercent: num('QUBESIGHT_HOT_DISK_PERCENT', 85),
        backupLockDays: num('QUBESIGHT_BACKUP_LOCK_DAYS', 30),
        coldYears: num('QUBESIGHT_COLD_YEARS', 5),
        bucket: c.QUBESIGHT_COLD_S3_BUCKET || 'qubesight-worm',
        endpoint: mode === 'external' ? c.QUBESIGHT_COLD_S3_ENDPOINT || '' : '',
        secure: mode === 'external' && c.QUBESIGHT_COLD_S3_SECURE === 'true',
        accessKey: mode === 'external' ? c.QUBESIGHT_COLD_S3_ACCESS_KEY || '' : '',
        hasSecret: mode === 'external' && Boolean(c.QUBESIGHT_COLD_S3_SECRET_KEY),
      };
    })(),
    adminBootstrapped: Boolean(current.values.BOOTSTRAP_ADMIN_PASSWORD || current.values.BOOTSTRAP_ADMIN_PASSWORD_HASH_B64),
  };
}
