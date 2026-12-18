// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/**
 * Mappings for showing short texts stored in the installation language or arriving from the server in Turkish as English in the English UI.
 * If the server provides an *_en field it is used; these mappings are only a fallback when the field is absent or for known constant texts.
 */

/** Turkish names of the built-in groups (GET groups name) -> English (name_en). Same list as builtinGroups on the server. */
const BUILTIN_GROUPS: Record<string, string> = {
  'Hassas – Tüm hassas veriler (orta ve üstü)': 'Sensitive – All sensitive data (medium and above)',
  'Hassas – Yüksek ve kritik': 'Sensitive – High and critical',
  'Hassas – Kritik': 'Sensitive – Critical',
  'Sınıf – Kişisel veri (PII)': 'Class – Personal data (PII)',
  'Sınıf – Ödeme kartı (PCI)': 'Class – Payment card (PCI)',
  'Sınıf – Sağlık verisi (PHI)': 'Class – Health data (PHI)',
  'Sınıf – Finansal veri (FIN)': 'Class – Financial data (FIN)',
  'Sınıf – Kimlik bilgisi (CRED)': 'Class – Credentials (CRED)',
  'Düzenleme – KVKK': 'Regulation – KVKK',
  'Düzenleme – GDPR': 'Regulation – GDPR',
  'Düzenleme – PCI DSS': 'Regulation – PCI DSS',
  'Düzenleme – HIPAA': 'Regulation – HIPAA',
  'Düzenleme – BDDK': 'Regulation – BDDK',
  'Düzenleme – SOX': 'Regulation – SOX',
};
// An ASCII-folded form of the name belongs to the same group.
const fold = (s: string) => s.replace(/[–—]/g, '-').replace(/İ/g, 'I').replace(/ı/g, 'i').replace(/[Şş]/g, (c) => (c === 'Ş' ? 'S' : 's')).replace(/[Ğğ]/g, (c) => (c === 'Ğ' ? 'G' : 'g')).replace(/[Üü]/g, (c) => (c === 'Ü' ? 'U' : 'u')).replace(/[Öö]/g, (c) => (c === 'Ö' ? 'O' : 'o')).replace(/[Çç]/g, (c) => (c === 'Ç' ? 'C' : 'c')).replace(/\s+/g, ' ').trim().toLowerCase();
const BUILTIN_FOLDED: Record<string, string> = Object.fromEntries(Object.entries(BUILTIN_GROUPS).map(([k, v]) => [fold(k), v]));

/** A stored group name such as in group history: in the English UI a known built-in group name is shown in English; an unknown (user) name as is. */
export function groupNameForLocale(name: string, nameEn: string | undefined, locale: string): string {
  if (locale !== 'en') return name;
  if (nameEn) return nameEn;
  return BUILTIN_FOLDED[fold(name)] || name;
}

/** Turkish placeholders in masking command/warning texts (fallback when the server has no *_en field). */
const PLACEHOLDERS: [RegExp, string][] = [
  [/<maskeleme_kullanicisi>/g, '<masking_user>'],
  [/<maskeleme_kullanıcısı>/g, '<masking_user>'],
  [/<kullanici>/g, '<user>'],
  [/<kullanıcı>/g, '<user>'],
  [/<sema>/g, '<schema>'],
  [/<şema>/g, '<schema>'],
  [/<tablo>/g, '<table>'],
  [/<kolon>/g, '<column>'],
  [/<sütun>/g, '<column>'],
  [/<veritabani>/g, '<database>'],
  [/<veritabanı>/g, '<database>'],
];
export function maskingPlaceholdersEN(s: string): string {
  let out = s;
  for (const [re, to] of PLACEHOLDERS) out = out.replace(re, to);
  return out;
}

/** Known constant drift/masking sentences (fallback only; the real translation is the server's *_en fields). */
const KNOWN: [RegExp, (m: RegExpMatchArray) => string][] = [
  [/^(?:Drift )?katalogda maske yok(?: \((\w+)\))?\.?$/, (m) => `No mask in the catalog${m[1] ? ` (${m[1]})` : ''}`],
  [/^(?:Drift )?katalogdaki maske kuraldan farklı(?: \((\w+)\))?\.?$/, (m) => `The mask in the catalog differs from the rule${m[1] ? ` (${m[1]})` : ''}`],
];
function knownTextEN(s: string): string {
  const x = (s || '').trim();
  for (const [re, to] of KNOWN) {
    const m = x.match(re);
    if (m) return to(m);
  }
  return maskingPlaceholdersEN(s);
}

/** In the English UI the en field (if present), else the fallback mapping; in the Turkish UI the original text. */
export function pickText(locale: string, tr: string | undefined, en: string | undefined): string {
  if (locale !== 'en') return tr || '';
  if (en) return en;
  return knownTextEN(tr || '');
}
