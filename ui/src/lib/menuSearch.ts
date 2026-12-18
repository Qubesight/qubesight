// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Menu search: the sidebar search box searches group, page AND tab names (Turkish and English) and synonyms.
// The index is built from lib/nav.ts (NAV + HUB_TABS) and uses the same visibility rules as the sidebar: pages/tabs the user cannot
// open never appear in results. A pure module (no React); tested directly by ui/scripts/menu-search.test.cjs.

import { translateIn, type Locale } from '@/i18n';
import { HUB_TABS, visibleNav, visibleTabs, type AccessContext, type HubTab, type NavLeaf } from './nav';

/**
 * Synonyms: the key is a menu leaf id ('data') or leaf:tab ('system:cluster'). The word a user thinks of
 * (technical term, product name, old menu name) may differ from the on-screen label; both languages are listed.
 */
const MENU_SYNONYMS: Readonly<Record<string, readonly string[]>> = {
  'system:cluster': ['cluster', 'küme', 'node', 'düğüm', 'keeper', 'patroni', 'etcd', 'vip', 'sanal ip', 'virtual ip', 'ha', 'failover', 'redpanda', 'kafka'],
  'system:status': ['durum', 'status', 'bileşen', 'component', 'platform', 'sağlık', 'health', 'operasyon', 'operations'],
  'system:map': ['topoloji', 'topology', 'harita', 'map', 'şema'],
  'system:logs': ['log', 'günlük', 'logs', 'docker', 'container', 'konteyner'],
  'system:patch': ['patch', 'update', 'upgrade', 'güncelleme', 'yama', 'sürüm', 'version'],
  'system:capacity': ['benchmark', 'kapasite', 'capacity', 'tps', 'performans', 'sizing'],
  data: ['backup', 'yedek', 'yedekleme', 'restore', 'geri yükleme', 'dr', 'felaket', 'disaster'],
  'data:backup': ['backup', 'yedek', 'restore', 'geri yükleme'],
  'data:config': ['passphrase', 'parola', 'sftp', 'minio', 'yedek ayarı', 'rpo', 'rto'],
  'data:dr': ['dr', 'disaster', 'felaket', 'tatbikat', 'drill', 'topoloji', 'topology', 'bölge'],
  'data:retention': ['retention', 'saklama', 'lifecycle', 'yaşam döngüsü', 'disk', 'arşiv', 'soğuk', 'cold'],
  'settings:notify': ['mail', 'smtp', 'e-posta', 'eposta', 'email', 'bildirim', 'notification', 'kanal', 'channel', 'webhook', 'syslog', 'slack', 'teams', 'pagerduty'],
  'assurance-alerts:notify': ['kuyruk', 'queue', 'outbox', 'gönderim', 'teslim', 'delivery'],
  'assurance-alerts:report-alerts': ['alarmla', 'rapor alarmı', 'report alert', 'sessizlik', 'silence', 'boş rapor', 'empty report', 'koşul', 'condition'],
  'settings:assistant': ['asistan', 'assistant', 'model', 'gguf', 'model yükle', 'upload model', 'load model', 'yerel model', 'local model', 'yapay zeka', 'ai', 'soru'],
  'pipeline:noise': ['gürültü', 'noise', 'ignore', 'özetle', 'summarize', 'patlama', 'burst', 'aşırı aktivite', 'excessive', 'yoksay'],
  'pipeline:threat-rules': ['tehdit', 'threat', 'tehdit kuralı', 'threat rule', 'risk spotter', 'threat analytics'],
  'dashboards:security': ['tehdit', 'threat', 'sinyal', 'signal', 'yeni davranış', 'anomali', 'anomaly'],
  'dashboards:mindmap': ['mindmap', 'zihin haritası', 'kullanıcı incelemesi', 'user investigation', 'veritabanı incelemesi', 'oturum', 'session'],
  'assurance-identity:directory': ['ldap', 'ad', 'active directory', 'sso', 'oidc', 'saml', 'dizin', 'directory'],
  'assurance-identity:mfa': ['mfa', 'totp', '2fa', 'iki adımlı', 'two factor'],
  'assurance-identity:users': ['kullanıcı', 'user', 'hesap', 'account', 'oturum', 'session'],
  'settings:tls': ['certificate', 'sertifika', 'https', 'tls', 'ssl'],
  'settings:license': ['license', 'lisans', 'modül', 'module'],
  'guardium:live': ['snmp', 'canlı', 'live'],
  'streams:guardium': ['snmp', 'entegrasyon', 'integration', 'central manager', 'cm', 'guardium'],
  'streams:filebeat': ['filebeat', 'beats'],
  'streams:eventhub': ['event hub', 'eventhub', 'azure', 'kafka'],
  'streams:kinesis': ['kinesis', 'aws', 'cloudwatch'],
  'streams:access': ['allowlist', 'izin', 'izin listesi', 'syslog', 'snmp', 'ip', 'erişim'],
  decisions: ['briefing', 'brifing', 'günün özeti', 'özet', 'summary', 'daily', 'günlük', 'sabah', 'morning', 'checklist', 'bekleyen', 'waiting', 'öneri', 'proposal', 'onay', 'approve', 'reddet', 'reject', 'karar', 'decision'],
  'assurance-changes': ['değişiklik', 'change', 'onaysız', 'unapproved', 'servicenow', 'jira', 'ticket', 'cab', 'reconciliation', 'uyum'],
  'sources-health': ['kaynak', 'source', 'sessiz', 'silent', 'sağlık', 'health'],
};

/** Comparison form that folds Turkish diacritics and ignores case (the Turkish word for cluster matches its ASCII spelling in any case). */
export function normalize(s: string): string {
  return s
    .toLocaleLowerCase('tr')
    .replace(/[çğıöşüâîû]/g, (c) => ({ ç: 'c', ğ: 'g', ı: 'i', ö: 'o', ş: 's', ü: 'u', â: 'a', î: 'i', û: 'u' })[c] || c)
    .normalize('NFD')
    .replace(/[̀-ͯ]/g, '');
}

const words = (s: string) => normalize(s).split(/[^a-z0-9]+/).filter(Boolean);

interface MenuEntry {
  /** Target URL (with ?tab= for a tab). */
  href: string;
  leafId: string;
  tabId?: string;
  groupKey: string;
  pageKey: string;
  tabKey?: string;
  /** Fields searched: the tab's own name and synonyms, the page's, the group's. */
  fields: { tab: string[]; page: string[]; group: string[] };
  /** Menu order (kept on equal score). */
  order: number;
}

function labels(key: string): string[] {
  return (['tr', 'en'] as Locale[]).flatMap((l) => words(translateIn(l, key)));
}

function synonyms(id: string): string[] {
  return (MENU_SYNONYMS[id] || []).flatMap(words);
}

/** Search index of pages and tabs that can be opened in this context (same visibility rules as the sidebar). */
export function buildMenuIndex(ctx: AccessContext): MenuEntry[] {
  const out: MenuEntry[] = [];
  for (const group of visibleNav(ctx)) {
    const groupWords = labels(group.labelKey);
    for (const leaf of group.items as NavLeaf[]) {
      const page = [...labels(leaf.labelKey), ...synonyms(leaf.id)];
      out.push({ href: leaf.href, leafId: leaf.id, groupKey: group.labelKey, pageKey: leaf.labelKey, fields: { tab: [], page, group: groupWords }, order: out.length });
      if (!leaf.hub) continue;
      for (const tab of visibleTabs(HUB_TABS[leaf.hub] as readonly HubTab[], ctx)) {
        out.push({
          href: `${leaf.href}?tab=${tab.id}`,
          leafId: leaf.id,
          tabId: tab.id,
          groupKey: group.labelKey,
          pageKey: leaf.labelKey,
          tabKey: tab.labelKey,
          fields: { tab: [...labels(tab.labelKey), ...synonyms(`${leaf.id}:${tab.id}`)], page, group: groupWords },
          order: out.length,
        });
      }
    }
  }
  return out;
}

/** Score of a word: an exact match is worth more than a prefix match. */
function fieldScore(list: string[], token: string): number {
  let best = 0;
  for (const w of list) {
    if (w === token) return 2;
    if (w.startsWith(token)) best = 1;
  }
  return best;
}

/**
 * Searches the index for the query: every word of the query must occur in a field (at a word start). A tab result is listed if at least one word occurs in the tab's own
 * name or synonyms (tabs that match only the page name are represented by the page itself).
 */
export function searchMenu(index: MenuEntry[], query: string, limit = 12): MenuEntry[] {
  const tokens = words(query);
  if (tokens.length === 0) return [];
  const scored: { e: MenuEntry; score: number }[] = [];
  for (const e of index) {
    let score = 0;
    let own = 0; // number of words occurring in the record's own field (tab or page)
    let ok = true;
    for (const tok of tokens) {
      const tab = fieldScore(e.fields.tab, tok);
      const page = fieldScore(e.fields.page, tok);
      const group = fieldScore(e.fields.group, tok);
      if (!tab && !page && !group) {
        ok = false;
        break;
      }
      if (e.tabId ? tab > 0 : page > 0) own += 1;
      score += Math.max(tab ? 4 + tab : 0, page ? 2 + page : 0, group);
    }
    // A page matching only the group name is also listed (e.g. "platform"); a tab, however, must match in its own field.
    if (!ok || (e.tabId && own === 0)) continue;
    // The record where more of the query occurs in its own name comes first (when a page's full name is typed, the page comes before its tabs).
    score += 2 * own;
    scored.push({ e, score });
  }
  return scored
    .sort((a, b) => b.score - a.score || a.e.order - b.e.order)
    .slice(0, limit)
    .map((x) => x.e);
}
