// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Pure helpers for the new parse rule wizard (Pipeline -> Parsing): recognise the sample line's format, split it into header + body and turn
// it into the existing rule model (PARSER_RULE: regular expression + field mapping; system_policies). There is no separate engine: the
// generated rule runs in Vector's parse_raw step; field values and what goes into which column come from the server preview
// (POST /api/v1/system/policies/preview).
//
// Model:
//   - Header (syslog RFC 5424 / RFC 3164) fields are named capture groups; when a header group is mapped to a column the group's NAME becomes
//     the target key (parse_raw reads the group name as the canonical key).
//   - Body: JSON (json_payload group), key=value (kv_payload group + separators), CEF (header groups + kv_payload), delimited (ordered groups)
//     or raw (the user's regular expression). JSON / key=value keys reach their target through field_mappings.
//   - Scope (anchor): fixed text embedded in the pattern so the rule applies only to lines carrying it (syslog app name, CEF product or text
//     the user picked). An unscoped rule could also capture lines meant for the built-in JSON parser that runs after it.

export type BodyFormat = 'json' | 'kv' | 'cef' | 'leef' | 'delimited' | 'raw' | 'select';
export type HeaderFormat = 'none' | 'rfc5424' | 'rfc3164';
export type KVField = 'space' | 'pipe' | 'comma' | 'semicolon' | 'tab' | 'amp';
export type KVValue = 'eq' | 'colon';

const KV_FIELD_CHARS: Record<KVField, string> = { space: ' ', pipe: '|', comma: ',', semicolon: ';', tab: '\t', amp: '&' };
const KV_VALUE_CHARS: Record<KVValue, string> = { eq: '=', colon: ':' };

export interface WizardSpec {
  header: HeaderFormat;
  body: BodyFormat;
  kvField: KVField;
  kvValue: KVValue;
  /** Separator and column count of a delimited body. */
  delim: KVField;
  columns: number;
  /** Rule scope: fixed text the line must contain (cannot be empty). */
  anchor: string;
  /** The user's regular expression for the raw format. */
  customRegex: string;
  /** Syslog app name of the sample line (set by detect). The scope replaces the header's app name only when equal to it; otherwise it is searched in the body. */
  headerApp?: string;
}

export interface Detection {
  spec: WizardSpec;
  /** Body left after the header. */
  bodyText: string;
  /** Header names (syslog_app etc.) and values for display before the preview. */
  headerValues: Record<string, string>;
}

/** Target columns (same as the server's /system/parsers/builtin "targets"; each key maps to the canonical name parse_raw reads). */
export const TARGET_KEYS = [
  'time', 'db_user', 'os_user', 'app_user_name', 'client_ip', 'client_port', 'client_hostname', 'server_ip', 'server_port', 'server_hostname',
  'server_type', 'service_name', 'db_name', 'source_program', 'session_id', 'sql', 'verb', 'objects', 'severity', 'error',
] as const;
export type TargetKey = (typeof TARGET_KEYS)[number];

const RE5424 = /^<(\d{1,3})>1 (\S+) (\S+) (\S+) (\S+) (\S+) (-|(?:\[[^\]]*\])+) ?/;
const RE3164 = /^(?:<(\d{1,3})>)?([A-Z][a-z]{2} +\d{1,2} \d{2}:\d{2}:\d{2}) (\S+) ([^:\[\s]+)(?:\[(\d+)\])?: ?/;

export function escapeRegex(s: string): string {
  return s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

/** Number of key=value pairs in the body and the most likely field separator. */
function kvStats(body: string): { pairs: number; field: KVField; value: KVValue } {
  const eqKeys = body.match(/(?:^|[\s|;,&\t])"?[A-Za-z_@][\w.@-]*"?=/g) || [];
  const colonKeys = body.match(/(?:^|[|;,&\t])\s*"?[A-Za-z_][\w.-]*"?:(?!\/\/)/g) || [];
  const value: KVValue = eqKeys.length >= colonKeys.length ? 'eq' : 'colon';
  const keys = value === 'eq' ? eqKeys : colonKeys;
  const lead = (c: string) => keys.filter((k) => k.startsWith(c)).length;
  const cand: [KVField, number][] = [
    ['pipe', lead('|')], ['semicolon', lead(';')], ['comma', lead(',')], ['tab', lead('\t')], ['amp', lead('&')], ['space', lead(' ')],
  ];
  cand.sort((a, b) => b[1] - a[1]);
  let field: KVField = cand[0][1] > 0 ? cand[0][0] : 'space';
  if (value === 'colon' && field === 'space') field = 'comma'; // "a: b" cannot be split on space (parse_key_value would separate value and key)
  return { pairs: keys.length, field, value };
}

/** Separator and column count of a delimited (CSV-like) body; only without key=value and with at least 3 separators. */
function delimStats(body: string): { delim: KVField; columns: number } | null {
  const opts: KVField[] = ['tab', 'pipe', 'semicolon', 'comma'];
  let best: { delim: KVField; columns: number } | null = null;
  for (const d of opts) {
    const n = body.split(KV_FIELD_CHARS[d]).length;
    if (n >= 4 && (!best || n > best.columns)) best = { delim: d, columns: n };
  }
  return best;
}

/** Recognises the sample line's format (header + body) and picks the default scope. */
export function detect(sample: string): Detection {
  const line = (sample || '').split(/\r?\n/)[0] ?? '';
  let header: HeaderFormat = 'none';
  let bodyText = line;
  const headerValues: Record<string, string> = {};
  let anchor = '';
  let m = RE5424.exec(line);
  if (m) {
    header = 'rfc5424';
    bodyText = line.slice(m[0].length);
    Object.assign(headerValues, { syslog_time: m[2], syslog_host: m[3], syslog_app: m[4] });
    if (m[4] && m[4] !== '-') anchor = m[4];
  } else if ((m = RE3164.exec(line))) {
    header = 'rfc3164';
    bodyText = line.slice(m[0].length);
    Object.assign(headerValues, { syslog_ts: m[2], syslog_host: m[3], syslog_app: m[4] });
    anchor = m[4];
  }
  const spec: WizardSpec = { header, body: 'raw', kvField: 'space', kvValue: 'eq', delim: 'comma', columns: 0, anchor, customRegex: '', ...(header !== 'none' ? { headerApp: headerValues.syslog_app } : {}) };
  const b = bodyText.trim();
  if (b.startsWith('LEEF:')) {
    spec.body = 'leef';
  } else if (b.startsWith('CEF:')) {
    spec.body = 'cef';
    const parts = b.split('|');
    if (!anchor && parts.length >= 3) spec.anchor = `${parts[1]}|${parts[2]}`;
  } else if (b.startsWith('{') && isJSONObject(b)) {
    spec.body = 'json';
  } else {
    const kv = kvStats(b);
    const dl = delimStats(b);
    if (kv.pairs >= 2) {
      spec.body = 'kv';
      spec.kvField = kv.field;
      spec.kvValue = kv.value;
    } else if (dl) {
      spec.body = 'delimited';
      spec.delim = dl.delim;
      spec.columns = dl.columns;
    }
  }
  // Common words such as "test" or "log" are never suggested as scope: they would match far more lines than intended.
  if (spec.anchor && COMMON_WORDS.has(spec.anchor.trim().toLowerCase())) spec.anchor = '';
  if (!spec.anchor) {
    // Suggest the body's first key or first word as scope.
    const firstKey = /^"?([A-Za-z_@][\w.@-]*)"?[=:]/.exec(b);
    const jsonKey = /^\{\s*"([^"]+)"\s*:/.exec(b);
    spec.anchor = jsonKey ? `"${jsonKey[1]}"` : spec.body === 'delimited' ? b.split(KV_FIELD_CHARS[spec.delim])[0].slice(0, 40) : firstKey ? `${firstKey[1]}${spec.body === 'kv' ? KV_VALUE_CHARS[spec.kvValue] : ''}` : (b.split(/\s+/)[0] || '').slice(0, 40);
  }
  if (spec.anchor && COMMON_WORDS.has(spec.anchor.trim().toLowerCase())) spec.anchor = '';
  // Not key=value / JSON / CEF / delimited: selecting fields with the mouse is easier than writing a regular expression.
  if (spec.body === 'raw') spec.body = 'select';
  return { spec, bodyText, headerValues };
}

/** Common words never suggested as scope. */
const COMMON_WORDS = new Set(['test', 'log', 'logs', 'info', 'debug', 'warn', 'warning', 'error', 'app', 'user', 'data', 'msg', 'message', 'event', 'system', 'host', 'server', 'client', 'ok', '-']);

/** Mouse selection: fields as named ranges in the line's UTF-16 offsets. */
export interface NamedSpan {
  start: number; end: number; name: string; why?: string; confidence?: number;
  /** From a key=value split: the key, the pair separator that ends the value and the quote. */
  key?: string; stop?: string; quote?: string; sep?: string;
}
/** Piece list sent to the server (joined they form the line; a named piece is a field). */
export interface SpanPiece { text: string; name?: string; why?: { tr: string; en: string }; confidence?: number; stop?: string; quote?: string }

export function spansToPieces(line: string, spans: NamedSpan[]): SpanPiece[] {
  const out: SpanPiece[] = [];
  let pos = 0;
  for (const sp of [...spans].sort((a, b) => a.start - b.start)) {
    if (sp.start < pos || sp.end <= sp.start || sp.end > line.length) continue;
    if (sp.start > pos) out.push({ text: line.slice(pos, sp.start) });
    out.push({ text: line.slice(sp.start, sp.end), name: sp.name, ...(sp.stop ? { stop: sp.stop } : {}), ...(sp.quote ? { quote: sp.quote } : {}) });
    pos = sp.end;
  }
  if (pos < line.length) out.push({ text: line.slice(pos) });
  return out;
}

export function piecesToSpans(pieces: SpanPiece[]): NamedSpan[] {
  const out: NamedSpan[] = [];
  let pos = 0;
  for (const p of pieces) {
    if (p.name) out.push({ start: pos, end: pos + p.text.length, name: p.name, confidence: p.confidence });
    pos += p.text.length;
  }
  return out;
}

function isJSONObject(s: string): boolean {
  try {
    const v = JSON.parse(s);
    return !!v && typeof v === 'object' && !Array.isArray(v);
  } catch {
    return false;
  }
}

/** Default name of a header group; replaced by the target name once mapped. */
export const HEADER_GROUPS: Record<Exclude<HeaderFormat, 'none'>, string[]> = {
  rfc5424: ['syslog_time', 'syslog_host', 'syslog_app'],
  rfc3164: ['syslog_ts', 'syslog_host', 'syslog_app'],
};
const CEF_GROUPS = ['cef_version', 'cef_vendor', 'cef_product', 'cef_device_version', 'cef_signature', 'cef_name', 'cef_severity'];

/** Mapping: field name (header/CEF/ordered group or JSON/key=value key) -> target key ('' = unmapped). */
export type Mapping = Record<string, string>;

export interface BuiltRule {
  regex: string;
  fieldMappings: string;
  /** Fields produced as groups (mapping renames the group), not body keys. */
  groupFields: string[];
  error?: string;
}

const IDENT = /^[A-Za-z_][A-Za-z0-9_]*$/;

/** Turns the wizard model into a rule. For group fields the mapping is the group name; for body keys it is a field_mappings entry. */
export function buildRule(spec: WizardSpec, mapping: Mapping, delimitedNames?: string[]): BuiltRule {
  const anchor = spec.anchor.trim();
  const groupFields: string[] = [];
  const used = new Set<string>();
  const group = (field: string, inner: string): string => {
    groupFields.push(field);
    let name = mapping[field] && IDENT.test(mapping[field]) ? mapping[field] : field;
    if (used.has(name)) name = field; // the same target cannot go to two groups (one name): the second stays unmapped
    used.add(name);
    return `(?P<${name}>${inner})`;
  };
  if (spec.body === 'raw') {
    const regex = spec.customRegex.trim();
    if (!regex) return { regex: '', fieldMappings: '{}', groupFields, error: 'regex_required' };
    return { regex, fieldMappings: '{}', groupFields };
  }
  if (spec.body === 'leef') return { regex: '', fieldMappings: '{}', groupFields, error: 'leef_builtin' };
  // Mouse selection: the expression is built on the server from the selected pieces (POST /api/v1/system/unparsed/span-regex); the wizard uses it.
  if (spec.body === 'select') return { regex: '', fieldMappings: '{}', groupFields, error: 'select_required' };
  if (!anchor) return { regex: '', fieldMappings: '{}', groupFields, error: 'anchor_required' };
  let head = '^';
  let anchored = false;
  // The scope replaces the header's app name only if it is the sample's app name. A body word (e.g. INST01 in "<134>1 - h test - - - INST01 seq=1")
  // mistaken for the app name would make the pattern match no line; then the scope is searched in the body.
  const anchorIsApp = spec.headerApp === undefined || spec.headerApp === anchor;
  if (spec.header === 'rfc5424') {
    const [t, h, a] = HEADER_GROUPS.rfc5424;
    const appIsAnchor = !!anchor && anchorIsApp && !/\s/.test(anchor);
    head += `<\\d{1,3}>1 ${group(t, '\\S+')} ${group(h, '\\S+')} ${group(a, appIsAnchor ? escapeRegex(anchor) : '\\S+')} \\S+ \\S+ (?:-|(?:\\[[^\\]]*\\])+) ?`;
    anchored = appIsAnchor;
  } else if (spec.header === 'rfc3164') {
    const [t, h, a] = HEADER_GROUPS.rfc3164;
    const appIsAnchor = !!anchor && anchorIsApp && !/[\s:[]/.test(anchor);
    head += `(?:<\\d{1,3}>)?${group(t, '[A-Z][a-z]{2} +\\d{1,2} \\d{2}:\\d{2}:\\d{2}')} ${group(h, '\\S+')} ${group(a, appIsAnchor ? escapeRegex(anchor) : '[^:\\[\\s]+')}(?:\\[\\d+\\])?: ?`;
    anchored = appIsAnchor;
  }
  const lit = anchored ? '' : escapeRegex(anchor);
  const kvMappings = (): Mapping => {
    const out: Mapping = {};
    for (const [k, v] of Object.entries(mapping)) {
      if (!v || groupFields.includes(k) || !IDENT.test(k) || !IDENT.test(v)) continue;
      out[k] = v;
    }
    return out;
  };
  let regex = '';
  let fm: Mapping = {};
  switch (spec.body) {
    case 'json':
      // The scope text is searched inside the JSON: (?P<json_payload>\{.*ANCHOR.*\}).
      regex = `${head}.*?(?P<json_payload>\\{${lit ? `.*${lit}` : ''}.*\\})\\s*$`;
      fm = kvMappings();
      break;
    case 'kv':
      regex = `${head}(?P<kv_payload>${lit ? `.*${lit}` : ''}.*)$`;
      fm = { ...kvMappings(), __kv_field: spec.kvField, __kv_value: spec.kvValue };
      break;
    case 'cef': {
      const vp = anchor.split('|');
      const vendor = vp.length >= 2 ? escapeRegex(vp[0]) : '[^|]*';
      const product = vp.length >= 2 ? escapeRegex(vp.slice(1).join('|')) : '[^|]*';
      const g = CEF_GROUPS;
      const cefHead = `CEF:${group(g[0], '\\d+')}\\|${group(g[1], vendor)}\\|${group(g[2], product)}\\|${group(g[3], '[^|]*')}\\|${group(g[4], '[^|]*')}\\|${group(g[5], '[^|]*')}\\|${group(g[6], '[^|]*')}\\|`;
      regex = `${head}.*?${cefHead}(?P<kv_payload>.*)$`;
      if (vp.length < 2 && lit) regex = `${head}.*?${lit}.*?${cefHead}(?P<kv_payload>.*)$`;
      fm = { ...kvMappings(), __kv_field: 'space', __kv_value: 'eq' };
      break;
    }
    case 'delimited': {
      const d = KV_FIELD_CHARS[spec.delim];
      const ed = d === '\t' ? '\\t' : escapeRegex(d);
      const cls = d === '\t' ? '[^\\t]*' : `[^${escapeRegex(d)}]*`;
      const cols: string[] = [];
      const n = Math.max(1, spec.columns);
      for (let i = 0; i < n; i++) {
        const name = delimitedNames?.[i] || `field_${i + 1}`;
        cols.push(group(name, i === n - 1 ? '.*' : cls));
      }
      regex = `${head}${cols.join(ed)}$`;
      // In a delimited line the scope is the first column's fixed value (unless the header's app name became the scope).
      if (lit) {
        const first = delimitedNames?.[0] || 'field_1';
        const named = mapping[first] && IDENT.test(mapping[first]) ? mapping[first] : first;
        regex = regex.replace(`(?P<${named}>${cls})`, `(?P<${named}>${lit})`);
      }
      break;
    }
  }
  return { regex, fieldMappings: JSON.stringify(fm), groupFields };
}

/** Target suggestion for a key name (synonyms; ignores case, underscore, dash and dot). */
const SYNONYMS: Record<TargetKey, string[]> = {
  time: ['time', 'timestamp', 'ts', 'date', 'datetime', 'eventtime', '@timestamp', 'rt', 'devtime', 'logtime', 'syslogtime'],
  db_user: ['dbuser', 'user', 'username', 'usr', 'login', 'suser', 'duser', 'account', 'principal', 'dbusername', 'databaseuser'],
  os_user: ['osuser', 'ossuser', 'osusername'],
  app_user_name: ['appuser', 'appusername', 'applicationuser', 'enduser'],
  client_ip: ['clientip', 'src', 'srcip', 'sourceip', 'cip', 'client', 'clientaddr', 'remoteip', 'remoteaddr', 'ip', 'host_ip'],
  client_port: ['clientport', 'srcport', 'spt', 'sourceport', 'cport'],
  client_hostname: ['clienthost', 'clienthostname', 'shost', 'sourcehost', 'workstation'],
  server_ip: ['serverip', 'dst', 'dstip', 'destip', 'destinationip', 'dbip', 'serveraddr'],
  server_port: ['serverport', 'dstport', 'dpt', 'destport', 'destinationport', 'dbport', 'port'],
  server_hostname: ['serverhost', 'serverhostname', 'dhost', 'desthost', 'dbhost', 'syslog_host', 'sysloghost'],
  server_type: ['servertype', 'dbtype', 'databasetype', 'engine', 'dbms'],
  service_name: ['servicename', 'service', 'instance', 'sid'],
  db_name: ['dbname', 'db', 'database', 'schema', 'catalog'],
  source_program: ['sourceprogram', 'program', 'app', 'application', 'process', 'client_app', 'clientapp', 'appname', 'syslog_app', 'syslogapp'],
  session_id: ['sessionid', 'session', 'sess', 'connectionid', 'connid'],
  sql: ['sql', 'query', 'statement', 'stmt', 'sqltext', 'sqlquery', 'command', 'cmd', 'request'],
  verb: ['verb', 'action', 'operation', 'op', 'act'],
  objects: ['objects', 'object', 'table', 'tables', 'obj'],
  severity: ['severity', 'level', 'sev', 'priority', 'cef_severity', 'cefseverity'],
  error: ['error', 'err', 'errormessage', 'lasterror', 'reason'],
};

const norm = (k: string) => k.toLowerCase().replace(/[_\-.\s]/g, '');

export function suggestTarget(key: string): TargetKey | '' {
  const n = norm(key);
  for (const t of TARGET_KEYS) {
    if (SYNONYMS[t].some((s) => norm(s) === n)) return t;
  }
  return '';
}

/**
  * Suggested mapping: one suggestion per field; a target goes to the first field only. Keys the server already reads automatically are skipped.
  * A field whose sample value is "-" (empty value in syslog RFC 5424) is skipped: mapping "-" as the event time would quarantine the line.
 */
export function suggestMapping(fields: { key: string; autoColumn?: string; value?: string }[]): Mapping {
  const out: Mapping = {};
  const taken = new Set<string>();
  for (const f of fields) {
    if (f.autoColumn) {
      taken.add(f.autoColumn === 'sql_query' ? 'sql' : f.autoColumn === 'sql_timestamp' ? 'time' : f.autoColumn);
    }
  }
  for (const f of fields) {
    if (f.autoColumn || f.value?.trim() === '-') continue;
    const s = suggestTarget(f.key);
    if (s && !taken.has(s)) {
      out[f.key] = s;
      taken.add(s);
    }
  }
  return out;
}

/**
 * Rule name suggestion: scope + format name, e.g. "sshd Key=value". bodyLabel is the format's name in the UI language
 * (pipeWiz.body.<format>); without one the format code is used.
 */
export function suggestName(spec: WizardSpec, bodyLabel?: string): string {
  const base = spec.anchor.replace(/["{}=:|]/g, ' ').trim().split(/\s+/)[0] || 'log';
  return `${base} ${(bodyLabel || '').trim() || spec.body}`.slice(0, 120);
}

/**
  * If the selected text is the KEY of a key=value pair (or "key": value / key: value) returns the value's position: a user selecting "seq"
  * means its value (5), not the key text. Returns null when it is not a key.
  * Value: after the separator (= or :) skip spaces and an opening quote; quoted values end at the closing quote, others at space / | , ; & /
  * closing bracket.
 */
export function keyValueRange(line: string, start: number, end: number): { start: number; end: number } | null {
  if (end <= start) return null;
  const key = line.slice(start, end);
  if (!/^[A-Za-z_@][\w.@-]*$/.test(key)) return null;
  const before = start > 0 ? line[start - 1] : '';
  if (before && /[\w.@-]/.test(before)) return null; // middle of a word
  let i = end;
  if (line[i] === '"' && before === '"') i++; // "key": value
  while (i < line.length && line[i] === ' ') i++;
  if (line[i] !== '=' && line[i] !== ':') return null;
  if (line[i] === ':' && line[i + 1] === '/') return null; // http://
  i++;
  while (i < line.length && line[i] === ' ') i++;
  if (i >= line.length) return null;
  const q = line[i];
  if (q === '"' || q === "'") {
    let j = i + 1;
    while (j < line.length && line[j] !== q) j += line[j] === '\\' ? 2 : 1;
    return j > i + 1 && j <= line.length ? { start: i + 1, end: Math.min(j, line.length) } : null;
  }
  let j = i;
  while (j < line.length && !/[\s|,;&)}\]]/.test(line[j])) j++;
  return j > i ? { start: i, end: j } : null;
}

// ---- Splitting a mouse-selected region into key/value pairs ----
// The user selects a region ("seq=5" or "INST01 seq=5 user=app_user ip=192.0.2.10"); the key-value separator (= : , or other) and
// the pair separator (space , ; | tab) are chosen or guessed; every key stays fixed text, every value becomes a named field (default name = key).
// Words without a separator ("INST01") stay fixed.

export const KV_SEP_CHOICES = ['=', ':', ','] as const;
export const PAIR_SEP_CHOICES = [' ', ',', ';', '|', '\t'] as const;

export interface KVPair { key: string; keyStart: number; valueStart: number; valueEnd: number; quote?: string }

/** Splits the region into pairs (offsets are line offsets). Separators inside quotes do not split. */
export function splitKV(line: string, start: number, end: number, kvSep: string, pairSep: string): KVPair[] {
  if (!kvSep || !pairSep || kvSep === pairSep) return [];
  const out: KVPair[] = [];
  // Split at the pair separator (outside quotes).
  const toks: [number, number][] = [];
  let i = start;
  let tokStart = start;
  let q = '';
  while (i < end) {
    const c = line[i];
    if (q) {
      if (c === '\\') { i += 2; continue; }
      if (c === q) q = '';
    } else if (c === '"' || c === "'") {
      q = c;
    } else if (pairSep === ' ' ? /\s/.test(c) : line.startsWith(pairSep, i)) {
      if (i > tokStart) toks.push([tokStart, i]);
      tokStart = i + (pairSep === ' ' ? 1 : pairSep.length);
      i = tokStart;
      continue;
    }
    i++;
  }
  if (end > tokStart) toks.push([tokStart, end]);
  for (const [a, b] of toks) {
    let s = a;
    while (s < b && /\s/.test(line[s])) s++;
    const tok = line.slice(s, b);
    const k = tok.indexOf(kvSep);
    if (k <= 0) continue;
    let key = tok.slice(0, k).trim();
    let keyStart = s + tok.slice(0, k).indexOf(key);
    if (/^["'].*["']$/.test(key)) { key = key.slice(1, -1); keyStart += 1; }
    if (!/^[A-Za-z_@][\w.@-]*$/.test(key)) continue;
    let vs = s + k + kvSep.length;
    while (vs < b && line[vs] === ' ') vs++;
    let ve = b;
    while (ve > vs && /\s/.test(line[ve - 1])) ve--;
    let quote: string | undefined;
    if (ve - vs >= 2 && (line[vs] === '"' || line[vs] === "'") && line[ve - 1] === line[vs]) { quote = line[vs]; vs++; ve--; }
    if (ve <= vs && !quote) continue;
    out.push({ key, keyStart, valueStart: vs, valueEnd: ve, quote });
  }
  return out;
}

/** Most likely separator combination: the one giving the most key=value pairs (ties: = : , and space first). */
export function detectKVSeps(line: string, start: number, end: number): { kv: string; pair: string; n: number } {
  let best = { kv: '=', pair: ' ', n: 0 };
  for (const kv of KV_SEP_CHOICES) {
    for (const pair of PAIR_SEP_CHOICES) {
      if (pair === kv) continue;
      const n = splitKV(line, start, end, kv, pair).length;
      if (n > best.n) best = { kv, pair, n };
    }
  }
  return best;
}

/** Field name from a key: letters, digits, underscore; prefixed "f_" when it starts with a digit. */
export function keyToName(key: string): string {
  let n = key.replace(/[^A-Za-z0-9_]/g, '_').replace(/_+/g, '_').replace(/^_+|_+$/g, '');
  if (!n) n = 'field';
  if (/^[0-9]/.test(n)) n = `f_${n}`;
  return n;
}

/** Role of the selection: header (fixed anchor; changing parts generalised), key=value body or single field. */
export type RegionRole = 'header' | 'kv';
export interface MarkedRegion { start: number; end: number; role: RegionRole }

/** If the region is a syslog header (RFC 5424 / 3164), positions of the standard fields pri, host, app (host/app "-" means none). */
export function syslogHeaderFields(line: string, start: number, end: number): { name: string; start: number; end: number }[] {
  const seg = line.slice(start, end);
  const out: { name: string; start: number; end: number }[] = [];
  const m5 = /^<(\d{1,3})>1 (\S+) (\S+) (\S+)/.exec(seg);
  const m3 = m5 ? null : /^<(\d{1,3})>([A-Z][a-z]{2} +\d{1,2} \d{2}:\d{2}:\d{2}) (\S+) ([^:[\s]+)/.exec(seg);
  const m = m5 || m3;
  if (!m) return out;
  let pos = start + 1;
  out.push({ name: 'syslog_pri', start: pos, end: pos + m[1].length });
  pos = start + seg.indexOf(m[2], m[1].length + 2) + m[2].length + 1; // after the timestamp
  const host = m[3];
  const hostAt = line.indexOf(host, pos);
  if (host !== '-' && hostAt >= 0) out.push({ name: 'syslog_host', start: hostAt, end: hostAt + host.length });
  const app = m[4];
  const appAt = line.indexOf(app, (hostAt >= 0 ? hostAt + host.length : pos));
  if (app !== '-' && appAt >= 0 && appAt + app.length <= end) out.push({ name: 'syslog_app', start: appAt, end: appAt + app.length });
  return out;
}
