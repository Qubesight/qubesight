// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

"use client";

import React, { useState, useMemo, useEffect, useRef, useCallback } from 'react';
import Mark from '@/components/ui/Mark';
import { fetchWithRetry } from '@/lib/api';
import { apiErrorText } from '@/lib/apiError';
import { useI18n } from '@/i18n';
import { timeRangeLabel } from '@/components/shell/TimeRangePicker';
import { normalizeReportPreset } from '@/lib/reportPreset';
import {
  Save,
  Code,
  Network,
  ShieldAlert,
  X,
  Search,
  Sparkles,
  Play,
  Users,
  ArrowLeft,
  AlertCircle,
  Database,
  Pencil,
  ChevronLeft,
  ChevronRight,
  GripVertical,
  Square,
} from 'lucide-react';
import { CubeLoader } from '@/components/ui/CubeLoader';
import InfoHint from '@/components/ui/InfoHint';

interface ReportCol {
  key: string;
  label: string;
  desc: string;
}

interface ColCategory {
  id: string;
  name: string;
  icon: React.ComponentType<{ className?: string }>;
  columns: ReportCol[];
}

export const REPORT_CATEGORIES: ColCategory[] = [
  {
    id: "sql",
    name: "SQL & Aktivite (13 Kolon)",
    icon: Code,
    columns: [
      { key: "sql_timestamp", label: "SQL Timestamp", desc: "DateTime64(3) hassas zaman damgası" },
      { key: "sql_query", label: "Full SQL Sorgusu", desc: "Çalıştırılan tam ve eksiksiz SQL metni" },
      { key: "verb", label: "SQL Verb (Komut)", desc: "Sorgu komut tipi (SELECT, INSERT, UPDATE, DELETE vb.)" },
      { key: "objects", label: "Object (Tablo Adı)", desc: "Erişilen hedef tablo veya nesne" },
      { key: "object_type", label: "Object Type (Nesne Tipi)", desc: "Tablo, View, Sequence, Prosedür vb." },
      { key: "succeeded", label: "Başarılı mı?", desc: "Sorgu çalışma sonucu (1: Başarılı, 0: Hata)" },
      { key: "error", label: "Hata Mesajı", desc: "Veritabanı hata kodu veya mesajı" },
      { key: "response_time", label: "Yanıt Süresi (ms)", desc: "Sorgu yürütme süresi milisaniye" },
      { key: "records_affected", label: "Etkilenen Satır", desc: "Sorgudan etkilenen satır adedi" },
      { key: "response_length", label: "Yanıt Uzunluğu (Bayt)", desc: "Dönen yanıt verisinin bayt boyutu" },
      { key: "returned_data_count", label: "Dönen Veri Adedi", desc: "Sorgudan dönen kayıt sayısı" },
      { key: "bind_var_val", label: "Bind Değişkenleri", desc: "Hazırlanmış sorgulardaki parametre değerleri" },
      { key: "construct_id", label: "Construct ID", desc: "SQL yapısal desen kimliği" },
    ],
  },
  {
    id: "session",
    name: "Oturum & Kimlik (16 Kolon)",
    icon: Users,
    columns: [
      { key: "session_id", label: "Session ID", desc: "Oturum numarası (Join bağlayıcı anahtar)" },
      { key: "session_start", label: "Oturum Başlangıcı", desc: "Veritabanı oturumunun açıldığı zaman" },
      { key: "session_end", label: "Oturum Bitişi", desc: "Veritabanı oturumunun kapandığı zaman" },
      { key: "session_ignored", label: "Oturum Yok Sayıldı", desc: "İzleme dışı bırakılan oturum bayrağı" },
      { key: "db_user", label: "DB Kullanıcısı (DB User)", desc: "Oturumu açan veritabanı kullanıcısı" },
      { key: "current_db_user", label: "Aktif DB Kullanıcısı", desc: "Sorgunun çalıştığı anlık yetkili kullanıcı" },
      { key: "os_user", label: "OS Kullanıcısı", desc: "İstemci işletim sistemi kullanıcısı" },
      { key: "app_user_name", label: "Uygulama Kullanıcısı", desc: "Uygulama katmanındaki son kullanıcı adı" },
      { key: "end_user", label: "Son Kullanıcı (End User)", desc: "Kurumsal kimlik / LDAP son kullanıcı" },
      { key: "cics_user", label: "CICS Kullanıcısı", desc: "Mainframe CICS işlem kullanıcısı" },
      { key: "db_name", label: "Veritabanı Adı", desc: "Bağlanılan veritabanı / katalog adı" },
      { key: "service_name", label: "Servis Adı (SID)", desc: "Veritabanı servis adı veya Oracle SID" },
      { key: "source_program", label: "İstemci Uygulama", desc: "Bağlantıyı kuran istemci programı (DBeaver, JDBC vb.)" },
      { key: "process_id", label: "Process ID (PID)", desc: "İstemci tarafı işletim sistemi süreç kimliği" },
      { key: "uid_chain", label: "UID Chain", desc: "Kullanıcı kimlik zinciri izleme bilgisi" },
      { key: "compressed_uid_chain", label: "Sıkıştırılmış UID Chain", desc: "Kompakt kimlik zinciri verisi" },
    ],
  },
  {
    id: "network",
    name: "Ağ & Sunucu (13 Kolon)",
    icon: Network,
    columns: [
      { key: "client_ip", label: "İstemci IP (Client IP)", desc: "Veritabanına bağlanan istemci IP adresi" },
      { key: "analyzed_client_ip", label: "Analiz Edilen İstemci IP", desc: "Proxy/NAT arkasından analiz edilen IP" },
      { key: "client_port", label: "İstemci Port", desc: "İstemci tarafı TCP bağlantı portu" },
      { key: "client_hostname", label: "İstemci Hostname", desc: "İstemci bilgisayarın ağ adı" },
      { key: "client_mac", label: "İstemci MAC Adresi", desc: "İstemci ağ arayüzü fiziksel adresi" },
      { key: "server_ip", label: "Sunucu IP (Server IP)", desc: "Hedef veritabanı sunucusunun IP adresi" },
      { key: "sender_ip", label: "Toplayıcı IP", desc: "Ajan veya toplayıcı cihaz IP adresi" },
      { key: "server_port", label: "Sunucu Port", desc: "Veritabanı dinleme portu (1521, 5432 vb.)" },
      { key: "server_hostname", label: "Sunucu Hostname", desc: "Hedef sunucu ana makine adı" },
      { key: "server_type", label: "Veritabanı Tipi", desc: "Veritabanı motoru (ORACLE, POSTGRESQL, MSSQL vb.)" },
      { key: "network_protocol", label: "Ağ Protokolü", desc: "Ağ taşıma protokolü (TCP, UDP vb.)" },
      { key: "db_protocol", label: "Veritabanı Protokolü", desc: "Veritabanı iletişim protokolü (TNS, TDS vb.)" },
      { key: "db_protocol_version", label: "Veritabanı Protokol Sürümü", desc: "Protokol versiyon bilgisi" },
    ],
  },
  {
    id: "security",
    name: "Güvenlik & Tehdit (8 Kolon)",
    icon: ShieldAlert,
    columns: [
      { key: "rule_description", label: "Güvenlik Kuralı", desc: "Tetiklenen Guardium/QubeSight güvenlik kuralı" },
      { key: "rule_id", label: "Kural Kimliği (Rule ID)", desc: "Tetiklenen kuralın benzersiz ID'si" },
      { key: "violation_id", label: "İhlal Kimliği (Violation ID)", desc: "Güvenlik ihlali referans numarası" },
      { key: "severity", label: "Önem Derecesi", desc: "Önem seviyesi (CRITICAL, HIGH, INFO)" },
      { key: "category", label: "Güvenlik Kategorisi", desc: "Denetim ve güvenlik kategorisi" },
      { key: "classification", label: "Sınıflandırma", desc: "Veri sınıflandırma etiketi (GDPR, PCI-DSS)" },
      { key: "affected_tables", label: "[QS] Etkilenen Tablolar", desc: "Sorgunun dokunduğu tüm tablolar" },
      { key: "affected_columns", label: "[QS] Etkilenen Kolonlar", desc: "Sorgunun eriştiği tüm kolonlar" },
    ],
  },
  {
    id: "system",
    name: "Sistem & Ekstra (21 Kolon)",
    icon: Database,
    columns: [
      { key: "source", label: "[QS] Kaynak (Source)", desc: "Verinin geldiği kanal (live, restore, backfill)" },
      { key: "received_at", label: "[QS] Alınma Zamanı (Received At)", desc: "Kaydın teslim alındığı zaman damgası" },
      { key: "request_type", label: "İstek Tipi", desc: "Guardium istek tipi" },
      { key: "event_count", label: "Olay Sayısı (Event Count)", desc: "Satırın temsil ettiği yürütme sayısı (Full SQL olmayan yürütmeler toplu gelir)" },
      { key: "policy_name", label: "Politika Adı", desc: "İhlal kaydındaki Guardium politikası" },
      { key: "verdict", label: "Karar (Verdict)", desc: "Politika kararı" },
      { key: "access_id", label: "Access ID", desc: "Guardium erişim boyutu kimliği (istemci/sunucu/kullanıcı içerik özeti)" },
      { key: "collector_id", label: "Collector ID", desc: "Kaydı üreten Guardium collector kimliği" },
      { key: "original_timezone", label: "Orijinal Saat Dilimi", desc: "Kaydın Guardium'daki özgün saat dilimi" },
      { key: "command_class", label: "Komut Sınıfı", desc: "SQL fiilinin sınıfı: SELECT, DML, DDL, DCL, TCL, EXEC, SESSION (oturum), PROC (akış), ADMIN (yönetim)" },
      { key: "guardium_gid", label: "Guardium GID (Kaynak Ünite)", desc: "Kaydı üreten Guardium cihazının global kimliği (arşivdeki G_ID)" },
      { key: "authorization_code", label: "Yetkilendirme Kodu", desc: "Veritabanı yetki kodu" },
      { key: "client_acctng", label: "Client Accounting", desc: "Kurumsal muhasebe / faturalama kodu" },
      { key: "client_applname", label: "Client Application Name", desc: "İstemci uygulama adı" },
      { key: "client_wrkstn", label: "Client Workstation", desc: "İstemci iş istasyonu adı" },
      { key: "ims_part_area", label: "IMS Partition Area", desc: "IMS bölüm alanı" },
      { key: "unit_of_work", label: "Unit of Work (UOW)", desc: "Veritabanı işlem/transaksiyon birimi" },
      { key: "subject_tag", label: "Subject Tag", desc: "Olay konu etiketi" },
      { key: "app_event_type", label: "Uygulama Olay Tipi", desc: "Uygulama düzeyinde olay tipi" },
      { key: "event_date", label: "Olay Tarihi", desc: "Guardium orijinal olay tarihi" },
      { key: "event_value_num", label: "Olay Sayısal Değeri", desc: "Özel sayısal metrik değeri" },
      { key: "event_value_str", label: "Olay Metin Değeri", desc: "Özel metin değeri" },
    ],
  },
];

const PRESET_ALL = REPORT_CATEGORIES.flatMap(c => c.columns.map(col => col.key));
const PRESET_FULL_SQL = ["session_id", "sql_timestamp", "sql_query", "verb", "objects", "db_user", "client_ip", "server_ip", "succeeded"];
const PRESET_SESSIONS = ["session_id", "sql_timestamp", "session_start", "session_end", "client_ip", "client_hostname", "server_ip", "db_user", "db_name", "source_program", "succeeded"];
const PRESET_SECURITY = ["sql_timestamp", "db_user", "client_ip", "server_ip", "rule_description", "severity", "sql_query", "verb", "objects"];
const PRESET_UNIFIED = [
  "session_id", "sql_timestamp", "sql_query", "verb", "objects", "succeeded",
  "client_ip", "client_hostname", "server_ip", "db_user", "os_user",
  "db_name", "service_name", "source_program", "session_start", "session_end"
];

export const CANONICAL_CLICKHOUSE_COLUMNS = new Set<string>([
  "session_id", "time", "sql_timestamp", "time_mills", "sql_query", "sql_no_value",
  "verb", "objects", "object_type", "succeeded", "error", "response_time",
  "records_affected", "response_length", "returned_data_count", "bind_var_val",
  "sql_hash", "construct_id", "session_start", "session_start_mills", "session_end",
  "session_ignored", "db_user", "current_db_user", "os_user", "app_user_name",
  "end_user", "cics_user", "db_name", "service_name", "source_program", "program",
  "process_id", "uid_chain", "compressed_uid_chain", "client_ip", "analyzed_client_ip",
  "client_port", "client_hostname", "client_mac", "server_ip", "sender_ip",
  "server_port", "server_hostname", "server_type", "network_protocol", "db_protocol",
  "db_protocol_version", "rule_description", "rule_id", "violation_id", "risk_score",
  "severity", "category", "classification", "query_category", "affected_tables",
  "affected_columns", "log_id", "signature_hash", "source", "received_at",
  "log_source", "request_type", "authorization_code", "client_acctng",
  "client_applname", "client_wrkstn", "ims_part_area", "unit_of_work",
  "subject_tag", "app_event_type", "event_date", "event_value_num",
  "event_value_str", "event_count", "policy_name", "verdict", "access_id", "collector_id", "original_timezone", "guardium_gid", "command_class", "vendor", "product", "version", "raw_payload", "additional_info"
]);

// The catalog constants (Turkish fallback) are needed for alias/key resolution;
// the displayed labels come from the reportsUi.inline.col.* dictionary in both
// languages. The table header, column menu and filter labels use this hook.
// label/desc get a new identity only when the language changes: safe as a memo/useCallback dependency.
export function useColumnLabel() {
  const { t } = useI18n();
  const label = useCallback((key: string): string => {
    const clean = toCleanColumnKey(key);
    const fallback = KEY_TO_LABEL_MAP[clean] || KEY_TO_LABEL_MAP[key] || key;
    const path = `reportsUi.inline.col.${clean}.label`;
    const translated = t(path);
    return translated === path ? fallback : translated;
  }, [t]);
  const desc = useCallback((key: string): string => {
    const clean = toCleanColumnKey(key);
    const cat = REPORT_CATEGORIES.flatMap(c => c.columns).find(c => c.key === clean);
    const path = `reportsUi.inline.col.${clean}.desc`;
    const translated = t(path);
    return translated === path ? (cat ? cat.desc : key) : translated;
  }, [t]);
  return useMemo(() => ({ label, desc }), [label, desc]);
}

export const KEY_TO_LABEL_MAP: Record<string, string> = {
  session_id: 'Session ID',
  time: 'Timestamp',
  sql_timestamp: 'SQL Timestamp',
  time_mills: '[QS] Time Mills',
  sql_query: 'Full Sql',
  sql_no_value: '[QS] Maskelenmiş SQL',
  verb: 'SQL Verb',
  objects: 'Object Name',
  object_type: 'Object Type',
  succeeded: 'Succeeded',
  error: 'Hata Mesajı',
  response_time: 'Yanıt Süresi (ms)',
  records_affected: 'Etkilenen Satır',
  response_length: 'Yanıt Uzunluğu (Bayt)',
  returned_data_count: 'Dönen Veri Adedi',
  bind_var_val: 'Bind Variables Values',
  sql_hash: '[QS] SQL Hash',
  construct_id: 'Construct ID',
  session_start: 'Session Start',
  session_start_mills: '[QS] Session Start (ms)',
  session_end: 'Session End',
  session_ignored: 'Session Ignored',
  db_user: 'DB User Name',
  current_db_user: 'Aktif DB Kullanıcısı',
  os_user: 'OS User',
  app_user_name: 'Uygulama Kullanıcısı',
  end_user: 'Son Kullanıcı (End User)',
  cics_user: 'CICS Kullanıcısı',
  db_name: 'Database Name',
  service_name: 'Service Name',
  source_program: 'Source Program',
  program: 'Program Adı',
  process_id: 'Process ID (PID)',
  uid_chain: 'Uid Chain',
  compressed_uid_chain: 'Compressed UID Chain',
  client_ip: 'Client IP',
  analyzed_client_ip: 'Analiz Edilen İstemci IP',
  client_port: 'Client Port',
  client_hostname: 'Client Host Name',
  client_mac: 'İstemci MAC Adresi',
  server_ip: 'Server IP',
  sender_ip: 'Toplayıcı IP',
  server_port: 'Server Port',
  server_hostname: 'Server Host Name',
  server_type: 'Server Type',
  network_protocol: 'Network Protocol',
  db_protocol: 'DB Protocol',
  db_protocol_version: 'DB Protocol Version',
  rule_description: 'Access Rule Description',
  rule_id: 'Rule ID',
  violation_id: 'Violation ID',
  risk_score: '[QS] Risk Skoru',
  severity: 'Severity',
  category: 'Category',
  classification: 'Classification',
  query_category: '[QS] Sorgu Kategorisi',
  affected_tables: '[QS] Etkilenen Tablolar',
  affected_columns: '[QS] Etkilenen Kolonlar',
  log_id: '[QS] Log ID',
  signature_hash: '[QS] Signature Hash',
  source: '[QS] Source (Archive)',
  received_at: '[QS] Received At',
  log_source: '[QS] Log Source',
  request_type: 'Request Type',
  authorization_code: 'Yetkilendirme Kodu',
  client_acctng: 'Client Accounting',
  client_applname: 'Client Application Name',
  client_wrkstn: 'Client Workstation',
  ims_part_area: 'IMS Partition Area',
  unit_of_work: 'Unit of Work',
  subject_tag: 'Subject Tag',
  app_event_type: 'Uygulama Olay Tipi',
  event_date: 'Olay Tarihi',
  event_value_num: 'Olay Sayısal Değeri',
  event_count: 'Event Count',
  policy_name: 'Policy Name',
  verdict: 'Verdict',
  access_id: 'Access ID',
  collector_id: 'Collector ID',
  original_timezone: 'Original Time Zone',
  guardium_gid: 'Guardium GID (Source Unit)',
  command_class: 'Command Class',
  event_value_str: 'Olay Metin Değeri',
  vendor: '[QS] Vendor',
  product: '[QS] Product',
  version: '[QS] Version',
  raw_payload: '[QS] Raw Payload',
  additional_info: '[QS] Additional Info',
};

export const LABEL_TO_KEY_MAP: Record<string, string> = {
  // Aliases for 'time'
  'guardium_raw_time': 'time',
  'guardium raw time': 'time',
  'raw_time': 'time',
  'timestamp (zaman)': 'time',
  'timestamp': 'time',
  'zaman': 'time',
  // Aliases for 'response_time'
  'response_time_ms_': 'response_time',
  'response_time_ms': 'response_time',
  'response time (ms)': 'response_time',
  'yanıt süresi (ms)': 'response_time',
  'yanıt süresi': 'response_time',
  // Aliases for 'bind_var_val'
  'bind_variables': 'bind_var_val',
  'bind_variable': 'bind_var_val',
  'bind variables': 'bind_var_val',
  'bind değişkenleri': 'bind_var_val',
  // Aliases for 'session_start_mills'
  'session_start_ms_': 'session_start_mills',
  'session_start_ms': 'session_start_mills',
  'session start (ms)': 'session_start_mills',
  'oturum başlangıcı (ms)': 'session_start_mills',
  // Aliases for 'sql_query'
  'full_sql': 'sql_query',
  'full_sql_query': 'sql_query',
  'full sql': 'sql_query',
  'full sql sorgusu': 'sql_query',
  // Aliases for 'verb'
  'sql_verb': 'verb',
  'sql verb': 'verb',
  'sql verb (komut)': 'verb',
  // Aliases for 'objects'
  'object_name': 'objects',
  'object name': 'objects',
  'object (tablo adı)': 'objects',
  // Aliases for 'object_type'
  'object type': 'object_type',
  'object type (nesne tipi)': 'object_type',
  // Aliases for 'succeeded'
  'login_succeeded': 'succeeded',
  'login succeeded': 'succeeded',
  'başarılı mı?': 'succeeded',
  // Aliases for 'db_user'
  'db_user_name': 'db_user',
  'db user name': 'db_user',
  'db kullanıcısı (db user)': 'db_user',
  // Aliases for 'client_hostname'
  'client_host_name': 'client_hostname',
  'client host name': 'client_hostname',
  'istemci hostname': 'client_hostname',
  // Aliases for 'server_hostname'
  'server_host_name': 'server_hostname',
  'server host name': 'server_hostname',
  'sunucu hostname': 'server_hostname',
  // Aliases for 'rule_description'
  'access_rule_description': 'rule_description',
  'access rule description': 'rule_description',
  'güvenlik kuralı': 'rule_description',
  // Server result headers of the affected-objects columns (qubesightColumnLabels)
  '[qs] affected tables': 'affected_tables',
  '[qs] affected columns': 'affected_columns',
  // Aliases for 'source'
  'source (archive)': 'source',
  'source_archive': 'source',
  'kaynak (source)': 'source',
  // Common Guardium labels
  'client ip': 'client_ip',
  'istemci ip (client ip)': 'client_ip',
  'server ip': 'server_ip',
  'sunucu ip (server ip)': 'server_ip',
  'database name': 'db_name',
  'veritabanı adı': 'db_name',
  'session id': 'session_id',
  'session start': 'session_start',
  'session end': 'session_end',
  'session ignored': 'session_ignored',
  'os user': 'os_user',
  'service name': 'service_name',
  'source program': 'source_program',
  'uid chain': 'uid_chain',
  'compressed uid chain': 'compressed_uid_chain',
};

Object.entries(KEY_TO_LABEL_MAP).forEach(([k, lbl]) => {
  LABEL_TO_KEY_MAP[lbl] = k;
  LABEL_TO_KEY_MAP[lbl.toLowerCase()] = k;
});

REPORT_CATEGORIES.forEach(cat => {
  cat.columns.forEach(col => {
    LABEL_TO_KEY_MAP[col.label] = col.key;
    LABEL_TO_KEY_MAP[col.label.toLowerCase()] = col.key;
    LABEL_TO_KEY_MAP[col.key] = col.key;
    if (!KEY_TO_LABEL_MAP[col.key]) {
      KEY_TO_LABEL_MAP[col.key] = col.label;
    }
  });
});

export function toCleanColumnKey(col: string): string {
  if (!col) return "";
  const trimmed = col.trim();
  const lower = trimmed.toLowerCase();

  if (LABEL_TO_KEY_MAP[trimmed]) return LABEL_TO_KEY_MAP[trimmed];
  if (LABEL_TO_KEY_MAP[lower]) return LABEL_TO_KEY_MAP[lower];
  if (CANONICAL_CLICKHOUSE_COLUMNS.has(trimmed)) return trimmed;
  if (CANONICAL_CLICKHOUSE_COLUMNS.has(lower)) return lower;

  const cleaned = lower.replace(/[\s\-_()]+/g, '_').replace(/^_+|_+$/g, '');
  if (LABEL_TO_KEY_MAP[cleaned]) return LABEL_TO_KEY_MAP[cleaned];
  if (CANONICAL_CLICKHOUSE_COLUMNS.has(cleaned)) return cleaned;

  return cleaned;
}

export interface InlineCreateReportProps {
  onCancel: () => void;
  onSuccess: (savedReport: {
    name: string;
    description: string;
    columns: string[];
    timeRange: string;
    isEditing?: boolean;
    originalReportName?: string;
  }) => Promise<void> | void;
  initialReportName?: string;
  initialReportDesc?: string;
  initialColumns?: string[];
  initialTimeRange?: string;
  isEditing?: boolean;
  originalReportName?: string;
  /** The report is used by report alerts / deliveries (linked by name): the name stays as it is. */
  nameLocked?: boolean;
}

type SavedReport = { id?: string; name: string; [k: string]: unknown };

export function InlineCreateReport({
  onCancel,
  onSuccess,
  initialReportName = "",
  initialReportDesc = "",
  initialColumns,
  initialTimeRange = "24h",
  isEditing = false,
  originalReportName = "",
  nameLocked = false,
}: InlineCreateReportProps) {
  const { t } = useI18n();

  // REPORT_CATEGORIES constants are used as keys in alias resolution,
  // so their text is left as is; at display time it is resolved from the
  // dictionary and falls back to the constant's text when missing.
  const dictOr = (path: string, fallback: string): string => {
    const translated = t(path);
    return translated === path ? fallback : translated;
  };
  const catName = (id: string, fallback: string): string =>
    dictOr(`reportsUi.inline.category.${id}`, fallback);
  const colLabel = (col: { key: string; label: string }): string =>
    dictOr(`reportsUi.inline.col.${col.key}.label`, col.label);
  const colDesc = (col: { key: string; desc: string }): string =>
    dictOr(`reportsUi.inline.col.${col.key}.desc`, col.desc);

  // Form State
  const [reportName, setReportName] = useState(initialReportName);
  const [reportDesc, setReportDesc] = useState(initialReportDesc);
  const [selectedColumns, setSelectedColumns] = useState<string[]>(() => {
    if (initialColumns && initialColumns.length > 0) {
      return Array.from(new Set(initialColumns.map(toCleanColumnKey).filter(c => c && c.length > 0)));
    }
    return PRESET_FULL_SQL;
  });

  // Keep selectedColumns synchronized if initialColumns changes
  useEffect(() => {
    if (initialColumns && initialColumns.length > 0) {
      const clean = Array.from(new Set(initialColumns.map(toCleanColumnKey).filter(c => c && c.length > 0)));
      setSelectedColumns(clean);
    }
  }, [initialColumns]);

  const [timeRange, setTimeRange] = useState<string>(normalizeReportPreset(initialTimeRange) ?? "24h");
  const [limit] = useState(1000);
  const [sortColumn] = useState("sql_timestamp");
  const [sortOrder] = useState<"ASC" | "DESC">("DESC");

  // Search & Preview State
  const [columnSearch, setColumnSearch] = useState("");
  const [isSaving, setIsSaving] = useState(false);
  const [previewLoading, setPreviewLoading] = useState(false);
  const previewAbortRef = useRef<AbortController | null>(null);
  // When the component closes, the pending test query is cancelled; the backend
  // stops the ClickHouse query when the client disconnects.
  useEffect(() => () => { previewAbortRef.current?.abort(); }, []);
  const [previewData, setPreviewData] = useState<Record<string, unknown>[] | null>(null);
  const [errorMessage, setErrorMessage] = useState<string | null>(null);
  const [draggedIdx, setDraggedIdx] = useState<number | null>(null);

  const moveColumn = (fromIdx: number, toIdx: number) => {
    if (fromIdx < 0 || fromIdx >= selectedColumns.length) return;
    if (toIdx < 0 || toIdx >= selectedColumns.length) return;
    if (fromIdx === toIdx) return;
    setSelectedColumns(prev => {
      const next = [...prev];
      const [item] = next.splice(fromIdx, 1);
      next.splice(toIdx, 0, item);
      return next;
    });
  };

  const toggleColumn = (colKey: string) => {
    const cleanKey = toCleanColumnKey(colKey);
    setSelectedColumns(prev => 
      prev.includes(cleanKey) ? prev.filter(c => c !== cleanKey) : [...prev, cleanKey]
    );
  };

  const selectAll = () => {
    const all = REPORT_CATEGORIES.flatMap(c => c.columns.map(col => toCleanColumnKey(col.key)));
    setSelectedColumns(Array.from(new Set(all)));
  };

  const clearAll = () => {
    setSelectedColumns([]);
  };

  const handleTestRun = async () => {
    if (selectedColumns.length === 0) return;
    // Cancel the previous test query; on Stop or when the page/modal is left the
    // connection closes and the backend stops the ClickHouse query itself.
    previewAbortRef.current?.abort();
    const controller = new AbortController();
    previewAbortRef.current = controller;
    setPreviewLoading(true);
    setPreviewData(null);
    setErrorMessage(null);
    try {
      const cleanCols = selectedColumns.map(toCleanColumnKey).filter(c => c && c.length > 0);
      const res = await fetchWithRetry<any>('/api/v1/system/reports/execute', {
        method: 'POST',
        signal: controller.signal,
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          is_aggregated: false,
          columns: cleanCols,
          sort: { column: sortColumn, order: sortOrder },
          time_range: timeRange,
          limit: 10,
        }),
      });
      if (res.ok) {
        const respData = res.data || {};
        setPreviewData(respData.data || (Array.isArray(respData) ? respData : []));
      } else {
        setErrorMessage(t('reportsUi.inline.previewFailed', { error: apiErrorText(res.error) || `HTTP ${res.status}` }));
      }
    } catch (e: unknown) {
      if (controller.signal.aborted || (e instanceof Error && e.name === 'AbortError')) {
        setErrorMessage(null);
      } else {
        setErrorMessage(t('reportsUi.inline.previewError', { error: e instanceof Error ? e.message : String(e) }));
      }
    } finally {
      setPreviewLoading(false);
    }
  };

  const handleSaveTemplate = async () => {
    setErrorMessage(null);
    const trimmedName = reportName.trim();
    if (!trimmedName) {
      setErrorMessage(t('reportsUi.inline.errNameRequired'));
      return;
    }
    if (selectedColumns.length === 0) {
      setErrorMessage(t('reportsUi.inline.errColumnsRequired'));
      return;
    }

    const cleanColumns = selectedColumns.map(toCleanColumnKey).filter(c => c && c.length > 0);

    setIsSaving(true);
    try {
      const getRes = await fetchWithRetry<SavedReport[]>('/api/v1/system/reports', {
        useCache: false,
        bypassCache: true,
      });
      // Saving replaces the full list: if the current list could not be read, do not save (otherwise other reports would be deleted).
      if (!getRes.ok || !Array.isArray(getRes.data)) {
        setErrorMessage(t('reportsUi.inline.saveFailed', { error: apiErrorText(getRes.error) || `HTTP ${getRes.status}` }));
        return;
      }
      const currentReports: SavedReport[] = getRes.data;

      const existingItem = isEditing && originalReportName
        ? currentReports.find(r => r.name.toLowerCase().trim() === originalReportName.toLowerCase().trim())
        : null;

      const reportPayload = {
        id: existingItem?.id || "rep_" + Date.now(),
        name: trimmedName,
        description: reportDesc.trim(),
        is_aggregated: false,
        columns: cleanColumns,
        group_by: [],
        aggregations: [],
        sort: { column: sortColumn, order: sortOrder },
        time_range: timeRange,
        limit: limit,
      };

      let updatedReports: SavedReport[];
      if (isEditing && originalReportName) {
        const origLower = originalReportName.toLowerCase().trim();
        const exists = currentReports.some(r => r.name.toLowerCase().trim() === origLower);
        if (exists) {
          updatedReports = currentReports.map(r => 
            r.name.toLowerCase().trim() === origLower ? reportPayload : r
          );
        } else {
          updatedReports = [...currentReports, reportPayload];
        }
      } else {
        const nameLower = trimmedName.toLowerCase().trim();
        const filtered = currentReports.filter(r => r.name.toLowerCase().trim() !== nameLower);
        updatedReports = [...filtered, reportPayload];
      }

      const saveRes = await fetchWithRetry('/api/v1/system/reports', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(updatedReports),
      });

      if (saveRes.ok) {
        await onSuccess({
          name: reportPayload.name,
          description: reportPayload.description,
          columns: reportPayload.columns,
          timeRange: reportPayload.time_range,
          isEditing,
          originalReportName,
        });
      } else {
        const errText = apiErrorText(saveRes.error) || `HTTP ${saveRes.status}`;
        setErrorMessage(t('reportsUi.inline.saveFailed', { error: errText }));
      }
    } catch (err: unknown) {
      setErrorMessage(t('reportsUi.inline.saveError', { error: err instanceof Error ? err.message : String(err) }));
    } finally {
      setIsSaving(false);
    }
  };

  const filteredCategories = useMemo(() => {
    if (!columnSearch.trim()) return REPORT_CATEGORIES;
    const q = columnSearch.toLowerCase();
    return REPORT_CATEGORIES.map(cat => ({
      ...cat,
      columns: cat.columns.filter(col =>
        col.key.toLowerCase().includes(q) ||
        col.label.toLowerCase().includes(q) ||
        col.desc.toLowerCase().includes(q)
      )
    })).filter(cat => cat.columns.length > 0);
  }, [columnSearch]);

  return (
    <div className="flex-1 flex flex-col overflow-hidden bg-background">
      {/* 1. Top Control Bar */}
      <div className="h-12 px-4 bg-surface border-b border-border flex items-center justify-between shrink-0 z-10">
        <div className="flex items-center gap-2.5">
          <button
            onClick={onCancel}
            className="inline-flex items-center gap-1.5 text-sm text-muted hover:text-foreground transition-colors px-2 h-8 rounded-md hover:bg-surface-2 cursor-pointer"
            title={t('reportsUi.inline.backToReportsTitle')}
          >
            <ArrowLeft className="w-3.5 h-3.5" />
            <span>{t('reportsUi.inline.backToReports')}</span>
          </button>
          <div className="h-4 w-px bg-border/70" />
          <div className="flex items-center gap-1.5">
            {isEditing ? (
              <>
                <Pencil className="w-4 h-4 text-muted shrink-0" />
                <span className="font-medium text-sm text-foreground">
                  {t('reportsUi.inline.editTemplateTitle', { name: originalReportName || reportName })}
                </span>
              </>
            ) : (
              <>
                <Sparkles className="w-4 h-4 text-muted shrink-0" />
                <span className="font-medium text-sm text-foreground">
                  {reportName.toLowerCase().includes('copy') || reportName.includes('Kopya') ? t('reportsUi.inline.duplicateTemplateTitle') : t('reportsUi.inline.newTemplateTitle')}
                </span>
              </>
            )}
          </div>
        </div>

        <div className="flex items-center gap-2">
          <button
            type="button"
            onClick={onCancel}
            className="h-8 px-3 text-sm text-foreground rounded-md border border-border-strong hover:bg-surface-2 transition-colors cursor-pointer"
          >
            {t('reportsUi.inline.cancel')}
          </button>
          <button
            type="button"
            onClick={handleSaveTemplate}
            disabled={isSaving}
            className="h-8 px-3 bg-primary hover:bg-primary-hover text-primary-foreground font-medium text-sm rounded-md flex items-center gap-1.5 transition-colors cursor-pointer disabled:opacity-50"
          >
            {isSaving ? <CubeLoader className="w-3.5 h-3.5 animate-spin" /> : <Save className="w-3.5 h-3.5" />}
            <span>{isSaving ? t('reportsUi.inline.saving') : (isEditing ? t('reportsUi.inline.saveChanges') : t('reportsUi.inline.saveTemplate'))}</span>
          </button>
        </div>
      </div>

      {/* Error Alert */}
      {errorMessage && (
        <div className="px-4 py-2 border-b border-border text-danger text-sm flex items-center justify-between shrink-0">
          <div className="flex items-center gap-2">
            <AlertCircle className="w-4 h-4 text-danger shrink-0" />
            <span>{errorMessage}</span>
          </div>
          <button onClick={() => setErrorMessage(null)} className="text-muted hover:text-foreground cursor-pointer">
            <X className="w-3.5 h-3.5" />
          </button>
        </div>
      )}

      {/* 2. Scrollable Workspace */}
      <div className="flex-1 overflow-y-auto custom-scrollbar">
        {/* Card 1: Configuration Form */}
        <div className="px-4 py-3 bg-surface border-b border-border space-y-3">
          <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-3">
            <div className="lg:col-span-2">
              <label className="text-xs font-medium text-muted block mb-1">
                {t('reportsUi.inline.templateName')} <span className="text-danger">*</span>
                {nameLocked && <InfoHint text={t('reportsPage.usage.nameLockedHint')} testId="report-name-locked-info" className="ml-1 align-middle" />}
              </label>
              <input
                type="text"
                value={reportName}
                readOnly={nameLocked}
                title={nameLocked ? t('reportsPage.usage.nameLocked') : undefined}
                data-testid="report-editor-name"
                onChange={e => setReportName(e.target.value)}
                placeholder={t('reportsUi.inline.templateNamePlaceholder')}
                className="w-full bg-background border border-border rounded-md px-3 h-8 text-sm text-foreground focus:outline-none focus:border-primary placeholder:text-muted"
                autoFocus={!nameLocked}
              />
            </div>

            <div>
              <label className="text-xs font-medium text-muted block mb-1">{t('reportsUi.inline.description')}</label>
              <input
                type="text"
                value={reportDesc}
                onChange={e => setReportDesc(e.target.value)}
                placeholder={t('reportsUi.inline.descriptionPlaceholder')}
                className="w-full bg-background border border-border rounded-md px-3 h-8 text-sm text-foreground focus:outline-none focus:border-primary placeholder:text-muted"
              />
            </div>

            <div>
              <label className="text-xs font-medium text-muted block mb-1">{t('reportsUi.inline.defaultTimeRange')}</label>
              <select
                value={timeRange}
                onChange={e => setTimeRange(e.target.value)}
                className="w-full bg-background border border-border rounded-md px-2.5 h-8 text-sm text-foreground focus:outline-none focus:border-primary cursor-pointer"
              >
                {/* Words of the shared time picker (same names as the Reports command bar). */}
                {/* The widest preset range is the last year; older data is reached through "Custom" in the report. */}
                {(['1h', '24h', '7d', '30d', '1y'] as const).map((k) => (
                  <option key={k} value={k}>{timeRangeLabel(t, k)}</option>
                ))}
              </select>
            </div>
          </div>
        </div>

        {/* Card 2: Column Selection & Order */}
        <div className="px-4 py-3 bg-surface border-b border-border space-y-3">
          {/* Top Bar of Column Selector */}
          <div className="flex flex-wrap items-center justify-between gap-2 pb-2.5 border-b border-border">
            <div className="flex items-center gap-2">
              <span className="text-xs font-medium text-foreground">{t('reportsUi.inline.columnPool')}</span>
              <span className="text-xs text-muted font-mono tabular-nums">
                {t('reportsUi.inline.selectedCount', { count: selectedColumns.length })}
              </span>
            </div>

            {/* Presets */}
            <div className="flex flex-wrap items-center gap-1.5">
              <button
                type="button"
                onClick={() => setSelectedColumns(PRESET_FULL_SQL)}
                className="px-2 h-7 rounded-md text-xs font-medium hover:bg-surface-2 hover:text-foreground border border-border-strong text-muted transition-colors cursor-pointer"
              >
                {t('reportsUi.inline.presetFullSql')}
              </button>
              <button
                type="button"
                onClick={() => setSelectedColumns(PRESET_SESSIONS)}
                className="px-2 h-7 rounded-md text-xs font-medium hover:bg-surface-2 hover:text-foreground border border-border-strong text-muted transition-colors cursor-pointer"
              >
                {t('reportsUi.inline.presetSessions')}
              </button>
              <button
                type="button"
                onClick={() => setSelectedColumns(PRESET_SECURITY)}
                className="px-2 h-7 rounded-md text-xs font-medium hover:bg-surface-2 hover:text-foreground border border-border-strong text-muted transition-colors cursor-pointer"
              >
                {t('reportsUi.inline.presetSecurity')}
              </button>
              <button
                type="button"
                onClick={() => setSelectedColumns(PRESET_UNIFIED)}
                className="px-2 h-7 rounded-md text-xs font-medium hover:bg-surface-2 text-foreground border border-border-strong transition-colors cursor-pointer"
              >
                {t('reportsUi.inline.presetUnified')} ({PRESET_UNIFIED.length})
              </button>
              <button
                type="button"
                onClick={() => setSelectedColumns(PRESET_ALL)}
                className="px-2 h-7 rounded-md text-xs font-medium hover:bg-surface-2 text-foreground border border-border-strong transition-colors cursor-pointer"
              >
                {t('reportsUi.inline.presetAll')} ({PRESET_ALL.length})
              </button>
              <div className="h-3 w-px bg-border/80 mx-1" />
              <button
                type="button"
                onClick={selectAll}
                className="px-2 py-1 rounded-md text-xs text-muted hover:text-foreground cursor-pointer"
              >
                {t('reportsUi.inline.selectAll')}
              </button>
              <button
                type="button"
                onClick={clearAll}
                className="px-2 py-1 rounded-md text-xs text-danger hover:underline cursor-pointer"
              >
                {t('reportsUi.inline.clearAll')}
              </button>
            </div>
          </div>

          {/* Grid: Columns Categories & Selected Order */}
          <div className="grid grid-cols-1 lg:grid-cols-12 gap-3">
            {/* Left 8 Cols: Column Categories */}
            <div className="lg:col-span-8 space-y-3">
              <div className="relative">
                <Search className="w-3.5 h-3.5 absolute left-2.5 top-2 text-muted" />
                <input
                  type="text"
                  placeholder={t('reportsUi.inline.searchColumns')}
                  value={columnSearch}
                  onChange={e => setColumnSearch(e.target.value)}
                  className="w-full bg-background text-sm pl-8 pr-3 h-8 rounded-md border border-border focus:outline-none focus:border-primary text-foreground placeholder:text-muted"
                />
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
                {filteredCategories.map(cat => {
                  const Icon = cat.icon;
                  const selectedInCat = cat.columns.filter(c => selectedColumns.includes(c.key)).length;
                  return (
                    <div key={cat.id} className="space-y-1.5">
                      <div className="flex items-center justify-between pb-1 border-b border-border text-sm">
                        <div className="flex items-center gap-1.5 font-medium text-foreground">
                          <Icon className="w-3.5 h-3.5 text-muted" />
                          <span>{catName(cat.id, cat.name)}</span>
                        </div>
                        <span className="text-xs text-muted font-mono">
                          {selectedInCat} / {cat.columns.length}
                        </span>
                      </div>

                      <div className="space-y-1 max-h-48 overflow-y-auto custom-scrollbar pr-0.5">
                        {cat.columns.map(col => {
                          const isChecked = selectedColumns.includes(col.key);
                          return (
                            <button
                              key={col.key}
                              type="button"
                              onClick={() => toggleColumn(col.key)}
                              className={`w-full text-left px-2 py-1 rounded-md text-sm flex items-center justify-between gap-1.5 transition-colors cursor-pointer ${
                                isChecked
                                  ? 'bg-surface-2 text-primary font-medium border border-border-strong'
                                  : 'hover:bg-surface-2 border border-transparent text-foreground'
                              }`}
                              title={colDesc(col)}
                            >
                              <div className="flex items-center gap-1.5 truncate">
                                <span className={`w-3 h-3 rounded flex items-center justify-center border text-xs shrink-0 font-medium font-mono ${
                                  isChecked ? 'border-primary bg-primary text-primary-foreground' : 'border-border'
                                }`}>
                                  {isChecked ? <Mark kind="ok" /> : ''}
                                </span>
                                <span className="font-mono text-xs">{col.key}</span>
                              </div>
                              <span className="text-xs text-muted truncate">{colLabel(col)}</span>
                            </button>
                          );
                        })}
                      </div>
                    </div>
                  );
                })}
              </div>
            </div>

            {/* Right 4 Cols: Selected Column Tags & Quick Preview */}
            <div className="lg:col-span-4 lg:border-l lg:border-border lg:pl-4 flex flex-col justify-between space-y-2">
              <div>
                <div className="flex items-center justify-between pb-1.5 border-b border-border text-sm font-medium text-foreground">
                  <div className="flex items-center gap-1.5">
                    <span>{t('reportsUi.inline.selectedOrder')}</span>
                    <span className="text-xs text-muted font-normal hidden sm:inline">{t('reportsUi.inline.reorderHint')}</span>
                  </div>
                  <span className="font-mono text-foreground text-xs tabular-nums">{selectedColumns.length}</span>
                </div>

                {selectedColumns.length > 0 ? (
                  <div className="flex flex-wrap gap-1.5 mt-2 max-h-56 overflow-y-auto custom-scrollbar pr-0.5">
                    {selectedColumns.map((col, idx) => (
                      <span
                        key={col}
                        draggable
                        onDragStart={() => setDraggedIdx(idx)}
                        onDragOver={(e) => e.preventDefault()}
                        onDrop={(e) => {
                          e.preventDefault();
                          if (draggedIdx !== null && draggedIdx !== idx) {
                            moveColumn(draggedIdx, idx);
                          }
                          setDraggedIdx(null);
                        }}
                        onDragEnd={() => setDraggedIdx(null)}
                        className={`inline-flex items-center gap-1 px-1.5 py-0.5 rounded-md text-xs font-mono border transition-colors select-none ${
                          draggedIdx === idx ? 'opacity-40 border-primary' : 'border-border text-foreground hover:border-border-strong'
                        }`}
                        title={t('reportsUi.inline.tagOrderTitle', { order: idx + 1 })}
                      >
                        <GripVertical className="w-2.5 h-2.5 text-tertiary cursor-grab active:cursor-grabbing shrink-0" />
                        <span className="text-muted font-medium shrink-0">{idx + 1}.</span>
                        <span className="truncate max-w-[110px]" title={KEY_TO_LABEL_MAP[col] || col}>{col}</span>
                        <div className="flex items-center gap-0.5 ml-0.5 shrink-0">
                          {idx > 0 && (
                            <button
                              type="button"
                              onClick={() => moveColumn(idx, idx - 1)}
                              className="p-0.5 rounded hover:bg-surface-2 text-muted hover:text-foreground cursor-pointer"
                              title={t('reportsUi.inline.moveLeft')}
                            >
                              <ChevronLeft className="w-3 h-3" />
                            </button>
                          )}
                          {idx < selectedColumns.length - 1 && (
                            <button
                              type="button"
                              onClick={() => moveColumn(idx, idx + 1)}
                              className="p-0.5 rounded hover:bg-surface-2 text-muted hover:text-foreground cursor-pointer"
                              title={t('reportsUi.inline.moveRight')}
                            >
                              <ChevronRight className="w-3 h-3" />
                            </button>
                          )}
                          <button
                            type="button"
                            onClick={() => toggleColumn(col)}
                            className="p-0.5 rounded hover:bg-danger/10 text-muted hover:text-danger cursor-pointer"
                            title={t('reportsUi.inline.remove')}
                            aria-label={t('reportsUi.inline.remove')}
                          >
                            <X className="w-3 h-3" />
                          </button>
                        </div>
                      </span>
                    ))}
                  </div>
                ) : (
                  <p className="text-xs text-muted italic text-center py-8">
                    {t('reportsUi.inline.noColumnsSelected')}
                  </p>
                )}
              </div>

              {/* Preview Button */}
              <div className="pt-2 border-t border-border space-y-2">
                <div className="flex gap-2">
                  <button
                    type="button"
                    onClick={handleTestRun}
                    disabled={previewLoading || selectedColumns.length === 0}
                    className="flex-1 h-8 border border-border-strong hover:bg-surface-2 rounded-md text-sm font-medium flex items-center justify-center gap-1.5 transition-colors cursor-pointer disabled:opacity-50"
                  >
                    {previewLoading ? <CubeLoader className="w-3.5 h-3.5 animate-spin" /> : <Play className="w-3.5 h-3.5 text-muted" />}
                    <span>{t('reportsUi.inline.testQuery')}</span>
                  </button>
                  {previewLoading && (
                    <button
                      type="button"
                      onClick={() => previewAbortRef.current?.abort()}
                      className="px-3 h-8 bg-danger hover:brightness-110 text-danger-foreground rounded-md text-sm font-medium flex items-center gap-1.5 transition cursor-pointer"
                      title={t('reportsUi.inline.stopTestTitle')}
                    >
                      <Square className="w-3 h-3 fill-current" />
                      <span>{t('reportsUi.inline.stop')}</span>
                    </button>
                  )}
                </div>
              </div>
            </div>
          </div>
        </div>

        {/* Optional Preview Table */}
        {previewData && (
          <div className="px-4 py-3 bg-surface border-b border-border space-y-2">
            <div className="flex items-center justify-between pb-1 border-b border-border text-sm font-medium">
              <span>{t('reportsUi.inline.previewTitle', { count: previewData.length })}</span>
              <button onClick={() => setPreviewData(null)} className="text-muted hover:text-foreground cursor-pointer">
                <X className="w-3.5 h-3.5" />
              </button>
            </div>
            {previewData.length > 0 ? (
              <div className="overflow-x-auto max-h-48 custom-scrollbar">
                <table className="w-full text-left text-xs font-mono divide-y divide-border">
                  <thead className="bg-surface-2 text-muted">
                    <tr>
                      {selectedColumns.map(col => (
                        <th key={col} className="px-2.5 py-1.5 whitespace-nowrap">{col}</th>
                      ))}
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-border">
                    {previewData.map((row, rIdx) => (
                      <tr key={rIdx} className="hover:bg-surface-2/60">
                        {selectedColumns.map(col => (
                          <td key={col} className="px-2.5 py-1 whitespace-nowrap max-w-xs truncate">
                            {String(row[col] ?? '')}
                          </td>
                        ))}
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            ) : (
              <p className="text-xs text-muted text-center py-4">{t('reportsUi.inline.noResults')}</p>
            )}
          </div>
        )}
      </div>
    </div>
  );
}
