// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Helpers that make a Guardium policy rule readable: which part is the criteria, which action fires, and whether
// evaluation continues. Guardium's English field/operator/action names are shown in the UI language's
// words; an unknown name is printed exactly as Guardium has it (nothing is hidden).

type TFn = (key: string, params?: Record<string, string | number>) => string;

const norm = (s: string | undefined) => (s || '').trim().toLowerCase().replace(/[\s_-]+/g, ' ');

// Guardium field name -> dictionary key.
const FIELD_KEYS: Record<string, string> = {
  'source application': 'sourceApp',
  'source program': 'sourceApp',
  'database type': 'dbType',
  'database name': 'dbName',
  'database user': 'dbUser',
  'database protocol': 'dbProtocol',
  'object': 'object',
  'command': 'command',
  'field': 'field',
  'records affected threshold': 'recordsAffected',
  'response length threshold': 'responseLength',
  'pattern': 'pattern',
  'data pattern': 'dataPattern',
  'masking pattern': 'maskingPattern',
  'exception type': 'exceptionType',
  'error code': 'errorCode',
  'minimum count': 'minCount',
  'reset interval': 'resetInterval',
  'record values': 'recordValues',
  'client ip address': 'clientIp',
  'client ip': 'clientIp',
  'server ip address': 'serverIp',
  'server ip': 'serverIp',
  'client host name': 'clientHost',
  'server host name': 'serverHost',
  'operating system user': 'osUser',
  'os user': 'osUser',
  'service name': 'serviceName',
  'application user': 'appUser',
  'network protocol': 'netProtocol',
  'quarantine for': 'quarantine',
  'trigger once per session': 'oncePerSession',
};

const OP_KEYS: Record<string, string> = {
  'in group': 'inGroup',
  'not in group': 'notInGroup',
  'equals to': 'eq',
  'equals': 'eq',
  '=': 'eq',
  'not equals to': 'ne',
  'not equals': 'ne',
  '!=': 'ne',
  'like': 'like',
  'not like': 'notLike',
  '>': 'gt',
  '>=': 'gte',
  '<': 'lt',
  '<=': 'lte',
  'greater than': 'gt',
  'less than': 'lt',
  'regex': 'regex',
  'matches': 'regex',
};

const ACTION_KEYS: Record<string, string> = {
  'ignore s tap session': 'ignoreStapSession',
  'ignore session': 'ignoreSession',
  'ignore responses per session': 'ignoreResponses',
  'ignore sql per session': 'ignoreSql',
  's gate attach': 'sgateAttach',
  's gate detach': 'sgateDetach',
  's gate terminate': 'sgateTerminate',
  'alert per match': 'alertPerMatch',
  'alert only': 'alertOnly',
  'alert daily': 'alertDaily',
  'alert once per session': 'alertOncePerSession',
  'alert per time granularity': 'alertPerGranularity',
  'log full details': 'logFull',
  'log full details per session': 'logFullPerSession',
  'log masked details': 'logMasked',
  'log only': 'logOnly',
  'log extrusion counter': 'logExtrusionCounter',
  'redact': 'redact',
  'allow': 'allow',
  'quarantine': 'quarantine',
  'skip logging': 'skipLogging',
  'audit only': 'auditOnly',
};

const TYPE_KEYS: Record<string, string> = { access: 'typeAccess', exception: 'typeException', extrusion: 'typeExtrusion' };
const SEV_KEYS: Record<string, string> = { info: 'sevInfo', low: 'sevLow', med: 'sevMed', medium: 'sevMed', high: 'sevHigh', critical: 'sevCritical' };

// If a key is missing from the dictionary t() returns the key itself; then we fall back to the original Guardium text.
function lookup(t: TFn, prefix: string, map: Record<string, string>, raw: string | undefined): string {
  const key = map[norm(raw)];
  if (!key) return raw || '';
  const full = `policiesUi.${prefix}${key.charAt(0).toUpperCase()}${key.slice(1)}`;
  const out = t(full);
  return out === full ? raw || '' : out;
}

export const fieldLabel = (t: TFn, raw?: string) => lookup(t, 'rdField', FIELD_KEYS, raw);
export const opLabel = (t: TFn, raw?: string) => lookup(t, 'rdOp', OP_KEYS, raw);
export const actionLabel = (t: TFn, raw?: string) => lookup(t, 'rdAct', ACTION_KEYS, raw);
export const ruleTypeLabel = (t: TFn, raw?: string) => lookup(t, 'rd', TYPE_KEYS, raw);
export const severityLabel = (t: TFn, raw?: string) => lookup(t, 'rd', SEV_KEYS, raw);
export const isGroupOp = (raw?: string) => norm(raw).includes('group');

// Known operator/action names are compared against the dictionary in a unit test.
export const RULE_READABLE_KEYS = {
  field: Array.from(new Set(Object.values(FIELD_KEYS))),
  op: Array.from(new Set(Object.values(OP_KEYS))),
  action: Array.from(new Set(Object.values(ACTION_KEYS))),
  type: Object.values(TYPE_KEYS),
  severity: Array.from(new Set(Object.values(SEV_KEYS))),
};
