// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Guardium Policy Rule Criteria Metadata & Operator definitions
// Mirrors the parameter catalogue of the Guardium rule editor

export type CriteriaCategory = 'Session' | 'SQL' | 'Others';

export type ParameterType =
  | 'String'
  | 'IP'
  | 'Number'
  | 'Boolean'
  | 'Select'
  | 'GROUP'
  | 'REGEX'
  | 'DATETIME_CODE';

export interface ParameterDef {
  paramKey: string;
  label: string;
  category: CriteriaCategory;
  type: ParameterType;
  groupTypeId?: number;
  groupTypeName?: string;
  operators: string[];
  selectOptions?: { value: string; label: string }[];
  unitOptions?: string[];
  placeholder?: string;
  description?: string;
}

export interface CriteriaRow {
  id: string;
  paramKey: string;
  operator: string;
  value: string;
  unit?: string;
}

// Full Guardium parameter catalog for Rule Type 0 (Access Rules)
export const PARAMETER_DEFINITIONS: ParameterDef[] = [
  // ==========================================
  // SESSION LEVEL CRITERIA (Session)
  // ==========================================
  {
    paramKey: 'source_program',
    label: 'Source application',
    category: 'Session',
    type: 'String',
    groupTypeId: 7,
    groupTypeName: 'SOURCE PROGRAM',
    operators: ['=', '!=', 'In Group', 'Not In Group'],
    placeholder: 'sqlplus.exe, JDBC Thin Client...',
  },
  {
    paramKey: 'client_ip',
    label: 'Client IP address',
    category: 'Session',
    type: 'IP',
    groupTypeId: 12,
    groupTypeName: 'Client IP',
    operators: ['=', '!=', 'In Group', 'Not In Group'],
    placeholder: '192.0.2.50, 198.51.100.0/24...',
  },
  {
    paramKey: 'db_user',
    label: 'Database user',
    category: 'Session',
    type: 'String',
    groupTypeId: 1,
    groupTypeName: 'USERS',
    operators: ['=', '!=', 'In Group', 'Not In Group'],
    placeholder: 'SYSTEM, SCOTT, root...',
  },
  {
    paramKey: 'os_user',
    label: 'Operating system user',
    category: 'Session',
    type: 'String',
    groupTypeId: 22,
    groupTypeName: 'OS User',
    operators: ['=', '!=', 'In Group', 'Not In Group'],
    placeholder: 'oracle, postgres, Administrator...',
  },
  {
    paramKey: 'db_type',
    label: 'Database type',
    category: 'Session',
    type: 'Select',
    operators: ['='],
    selectOptions: [
      { value: 'ORACLE', label: 'ORACLE' },
      { value: 'POSTGRESQL', label: 'POSTGRESQL' },
      { value: 'MYSQL', label: 'MYSQL' },
      { value: 'MS SQL SERVER', label: 'MS SQL SERVER' },
      { value: 'MONGODB', label: 'MONGODB' },
      { value: 'COUCHBASE', label: 'COUCHBASE' },
      { value: 'DB2', label: 'DB2' },
      { value: 'SYBASE', label: 'SYBASE' },
      { value: 'INFORMIX', label: 'INFORMIX' },
      { value: 'TERADATA', label: 'TERADATA' },
      { value: 'HIVE', label: 'HIVE' },
      { value: 'IMPALA', label: 'IMPALA' },
      { value: 'CASSANDRA', label: 'CASSANDRA' },
    ],
  },
  {
    paramKey: 'server_ip',
    label: 'Server IP address',
    category: 'Session',
    type: 'IP',
    groupTypeId: 19,
    groupTypeName: 'Server IP',
    operators: ['=', '!=', 'In Group', 'Not In Group'],
    placeholder: '192.0.2.100...',
  },
  {
    paramKey: 'client_host_name',
    label: 'Client host name',
    category: 'Session',
    type: 'String',
    groupTypeId: 26,
    groupTypeName: 'Client Hostname',
    operators: ['=', '!=', 'In Group', 'Not In Group'],
    placeholder: 'workstation01.domain.com...',
  },
  {
    paramKey: 'server_host_name',
    label: 'Server host name',
    category: 'Session',
    type: 'String',
    groupTypeId: 23,
    groupTypeName: 'Server Hostname',
    operators: ['=', '!=', 'In Group', 'Not In Group'],
    placeholder: 'dbprod01.domain.com...',
  },
  {
    paramKey: 'service_name',
    label: 'Service name',
    category: 'Session',
    type: 'String',
    groupTypeId: 27,
    groupTypeName: 'Service Name',
    operators: ['=', '!=', 'In Group', 'Not In Group'],
    placeholder: 'ORCL, mydb, postgres...',
  },
  {
    paramKey: 'db_name',
    label: 'Database name',
    category: 'Session',
    type: 'String',
    groupTypeId: 28,
    groupTypeName: 'Database Name',
    operators: ['=', '!=', 'In Group', 'Not In Group'],
    placeholder: 'master, inventory...',
  },
  {
    paramKey: 'app_user_name',
    label: 'Application user',
    category: 'Session',
    type: 'String',
    groupTypeId: 18,
    groupTypeName: 'APPLICATION USER',
    operators: ['=', '!=', 'In Group', 'Not In Group'],
    placeholder: 'web_portal_user...',
  },
  {
    paramKey: 'net_protocol',
    label: 'Network protocol',
    category: 'Session',
    type: 'String',
    groupTypeId: 10,
    groupTypeName: 'NET PROTOCOL',
    operators: ['=', 'In Group'],
    placeholder: 'TCP, IPC, Named Pipes...',
  },
  {
    paramKey: 'db_protocol',
    label: 'Database protocol',
    category: 'Session',
    type: 'String',
    groupTypeId: 9,
    groupTypeName: 'DB PROTOCOL',
    operators: ['=', '!=', 'In Group', 'Not In Group'],
    placeholder: 'Oracle Net, PostgreSQL FE/BE...',
  },
  {
    paramKey: 'client_mac',
    label: 'Client MAC address',
    category: 'Session',
    type: 'String',
    operators: ['=', '!='],
    placeholder: '00:1A:2B:3C:4D:5E...',
  },
  {
    paramKey: 'server_description',
    label: 'Server description',
    category: 'Session',
    type: 'String',
    groupTypeId: 24,
    groupTypeName: 'Server Description',
    operators: ['=', '!=', 'In Group', 'Not In Group'],
    placeholder: 'Production Core DB...',
  },
  {
    paramKey: 'client_program_user_server_instance_group_id',
    label: 'Client IP/Source app/DB user/Server IP/Service name (5-tuple)',
    category: 'Session',
    type: 'GROUP',
    groupTypeId: 60,
    groupTypeName: 'Client IP/Src App./DB User/Server IP/Svc. Name',
    operators: ['In Group', 'Not In Group'],
  },
  {
    paramKey: 'client_program_user_server_instance_os_db_group_id',
    label: 'Client IP/Source app/DB user/Server IP/Service name/OS user/DB name (7-tuple)',
    category: 'Session',
    type: 'GROUP',
    groupTypeId: 88,
    groupTypeName: 'Client IP/Src App./DB User/Server IP/Svc. Name/OS User/DB Name',
    operators: ['In Group', 'Not In Group'],
  },

  // ==========================================
  // SQL CRITERIA (SQL)
  // ==========================================
  {
    paramKey: 'command',
    label: 'Command',
    category: 'SQL',
    type: 'String',
    groupTypeId: 2,
    groupTypeName: 'COMMANDS',
    operators: ['=', '!=', 'In Group', 'Not In Group', 'Every Member In Group'],
    placeholder: 'SELECT, INSERT, UPDATE, DROP, ALTER...',
  },
  {
    paramKey: 'object_name',
    label: 'Object',
    category: 'SQL',
    type: 'String',
    groupTypeId: 3,
    groupTypeName: 'OBJECTS',
    operators: ['=', '!=', 'In Group', 'Not In Group', 'Every Member In Group'],
    placeholder: 'CUSTOMERS, SALARY, SYS.USER$...',
  },
  {
    paramKey: 'field_name',
    label: 'Field',
    category: 'SQL',
    type: 'String',
    groupTypeId: 6,
    groupTypeName: 'FIELDS',
    operators: ['=', '!=', 'In Group', 'Not In Group', 'Every Member In Group'],
    placeholder: 'PASSWORD, CREDIT_CARD, SSN...',
  },
  {
    paramKey: 'app_event_exists',
    label: 'Application event exists',
    category: 'SQL',
    type: 'Boolean',
    operators: [], // Boolean has no operator dropdown, just true/false
    placeholder: 'true / false',
  },
  {
    paramKey: 'app_event_num_value',
    label: 'Application event number',
    category: 'SQL',
    type: 'Number',
    operators: ['='],
    placeholder: '1001...',
  },
  {
    paramKey: 'app_event_str_value',
    label: 'Application event text',
    category: 'SQL',
    type: 'String',
    groupTypeId: 37,
    groupTypeName: 'Application Event Value String',
    operators: ['=', 'In Group'],
    placeholder: 'Event text value...',
  },
  {
    paramKey: 'app_event_date',
    label: 'Application event date',
    category: 'SQL',
    type: 'String',
    operators: ['='],
    placeholder: 'YYYY-MM-DD HH:MM:SS',
  },
  {
    paramKey: 'app_event_type',
    label: 'Event type',
    category: 'SQL',
    type: 'String',
    operators: ['='],
    placeholder: 'Event type string...',
  },
  {
    paramKey: 'app_event_user_name',
    label: 'Event user name',
    category: 'SQL',
    type: 'String',
    operators: ['='],
    placeholder: 'Event username...',
  },
  {
    paramKey: 'pattern',
    label: 'Pattern',
    category: 'SQL',
    type: 'REGEX',
    operators: ['='],
    placeholder: '.*credit_card.*, [0-9]{16}...',
  },
  {
    paramKey: 'data_pattern',
    label: 'Masking pattern',
    category: 'SQL',
    type: 'REGEX',
    groupTypeId: 73,
    groupTypeName: 'Text',
    operators: ['=', 'In Group'],
    placeholder: 'Regex for dynamic masking...',
  },
  {
    paramKey: 'xml_pattern',
    label: 'XML pattern',
    category: 'SQL',
    type: 'REGEX',
    operators: ['='],
    placeholder: '<xpath pattern>...',
  },
  {
    paramKey: 'dbname_object_group_id',
    label: 'Database name/Object',
    category: 'SQL',
    type: 'GROUP',
    groupTypeId: 93,
    groupTypeName: 'DB Name/Object',
    operators: ['In Group', 'Not In Group'],
  },
  {
    paramKey: 'object_command_group_id',
    label: 'Object / Command group',
    category: 'SQL',
    type: 'GROUP',
    groupTypeId: 33,
    groupTypeName: 'Object/Command',
    operators: ['In Group', 'Not In Group'],
  },
  {
    paramKey: 'object_field_group_id',
    label: 'Object / Field group',
    category: 'SQL',
    type: 'GROUP',
    groupTypeId: 34,
    groupTypeName: 'Object/Field',
    operators: ['In Group', 'Not In Group'],
  },
  {
    paramKey: 'service_object_group_id',
    label: 'Service / Object group',
    category: 'SQL',
    type: 'GROUP',
    groupTypeId: 94,
    groupTypeName: 'Service/Object',
    operators: ['In Group', 'Not In Group'],
  },
  {
    paramKey: 'error_code',
    label: 'Error code',
    category: 'SQL',
    type: 'String',
    groupTypeId: 30,
    groupTypeName: 'Error Codes',
    operators: ['=', '!=', 'In Group', 'Not In Group'],
    placeholder: 'ORA-01017, 1045...',
  },
  {
    paramKey: 'exception_type_id',
    label: 'Exception type',
    category: 'SQL',
    type: 'Select',
    operators: ['=', '!='],
    selectOptions: [
      { value: 'LOGIN_FAILED', label: 'LOGIN_FAILED' },
      { value: 'SQL_ERROR', label: 'SQL_ERROR' },
      { value: 'SECURITY_INCIDENT', label: 'SECURITY_INCIDENT' },
      { value: 'SESSION_ERROR', label: 'SESSION_ERROR' },
    ],
  },

  // ==========================================
  // OTHER CRITERIA (Others)
  // ==========================================
  {
    paramKey: 'records_affected_threshold',
    label: 'Records affected threshold',
    category: 'Others',
    type: 'Number',
    operators: ['='],
    unitOptions: ['/ session', '/ query', 'ROWCOUNT'],
    placeholder: '10',
    description: 'Number of affected records before rule triggers',
  },
  {
    paramKey: 'response_length_threshold',
    label: 'Response length threshold',
    category: 'Others',
    type: 'Number',
    operators: ['='],
    unitOptions: ['/ session', '/ query'],
    placeholder: '1024',
  },
  {
    paramKey: 'min_count',
    label: 'Minimum count',
    category: 'Others',
    type: 'Number',
    operators: ['='],
    placeholder: '5',
  },
  {
    paramKey: 'reset_interval',
    label: 'Reset interval',
    category: 'Others',
    type: 'Number',
    operators: ['='],
    unitOptions: ['minutes'],
    placeholder: '10',
  },
  {
    paramKey: 'quarantine_minutes',
    label: 'Quarantine for',
    category: 'Others',
    type: 'Number',
    operators: ['='],
    unitOptions: ['minutes'],
    placeholder: '30',
  },
  {
    paramKey: 'trigger_once_per_session',
    label: 'Trigger once per session',
    category: 'Others',
    type: 'Boolean',
    operators: [], // Boolean has no operator dropdown, just true/false
  },
  {
    paramKey: 'log_flag',
    label: 'Record values',
    category: 'Others',
    type: 'Select',
    operators: ['='],
    selectOptions: [
      { value: '0', label: 'Do not log SQL in policy violation' },
      { value: '1', label: 'Log full SQL in policy violation' },
      { value: '2', label: 'Log masked SQL in policy violation' },
    ],
  },
];

// Helper to get parameters by category
export function getParamsByCategory(category: CriteriaCategory): ParameterDef[] {
  return PARAMETER_DEFINITIONS.filter(p => p.category === category);
}

// Helper to find parameter definition by key
export function getParamDef(paramKey: string): ParameterDef | undefined {
  return PARAMETER_DEFINITIONS.find(p => p.paramKey === paramKey);
}

const ALIAS_MAP: Record<string, string> = {
  'data pattern': 'data_pattern',
  'masking pattern': 'data_pattern',
  'error code': 'error_code',
  'exception type': 'exception_type_id',
  'record values': 'log_flag',
  'source application': 'source_program',
  'source program': 'source_program',
  'database user': 'db_user',
  'database type': 'db_type',
  'database name': 'db_name',
  'database protocol': 'db_protocol',
  'operating system user': 'os_user',
  'client ip address': 'client_ip',
  'client ip': 'client_ip',
  'server ip address': 'server_ip',
  'server ip': 'server_ip',
  'client host name': 'client_host_name',
  'server host name': 'server_host_name',
  'service name': 'service_name',
  'application user': 'app_user_name',
  'network protocol': 'net_protocol',
  'client mac address': 'client_mac',
  'server description': 'server_description',
  'object': 'object_name',
  'field': 'field_name',
  'command': 'command',
  'records affected threshold': 'records_affected_threshold',
  'response length threshold': 'response_length_threshold',
  'application event exists': 'app_event_exists',
  'application event number': 'app_event_num_value',
  'application event text': 'app_event_str_value',
  'minimum count': 'min_count',
  'reset interval': 'reset_interval',
  'quarantine for': 'quarantine_minutes',
  'trigger once per session': 'trigger_once_per_session',
};

// Helper to match parameter definition by label or alternate name from Guardium
export function findParamDefByLabelOrKey(identifier: string): ParameterDef | undefined {
  const clean = identifier.trim().toLowerCase();
  const directKey = ALIAS_MAP[clean];
  if (directKey) {
    const found = PARAMETER_DEFINITIONS.find(p => p.paramKey === directKey);
    if (found) return found;
  }
  return PARAMETER_DEFINITIONS.find(
    p =>
      p.paramKey.toLowerCase() === clean ||
      p.label.toLowerCase() === clean ||
      clean === p.label.toLowerCase() ||
      clean === p.paramKey.toLowerCase() ||
      clean.replace(/[\s_]+/g, '') === p.paramKey.replace(/[\s_]+/g, '') ||
      clean.replace(/[\s_]+/g, '') === p.label.toLowerCase().replace(/[\s_]+/g, '')
  );
}
