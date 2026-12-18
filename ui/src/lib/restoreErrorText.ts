// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Guardium archive restore error texts: the server produces file and progress errors (last_error) in Turkish and stores them in ClickHouse;
// old records are Turkish too. When the UI is English, known phrases are translated to English; unknown parts (gpg/MySQL
// output, file names) stay as they are. Logic (e.g. secret error detection) always looks at the raw text; this is display only.
// Pure module (no '@/' imports).

type Rule = [RegExp, string];

// Order matters: long/specific phrases come before general ones.
const RULES: Rule[] = [
  [/(\d+) shared secret denendi \(boş secret dahil\), (.+?) üzerinde hiçbiri doğrulanamadı — /g, '$1 shared secrets tried (including the empty secret); none could be verified on $2 — '],
  [/tanımlı (\d+) shared secret'ın hiçbiriyle açılamadı \(boş secret dahil, yanlış secret\?\)/g, 'could not be opened with any of the $1 configured shared secrets (including the empty secret; wrong secret?)'],
  [/tanımlı (\d+) shared secret'ın hiçbiriyle açılamadı \(boş secret dahil, son hata: /g, 'could not be opened with any of the $1 configured shared secrets (including the empty secret; last error: '],
  [/shared secret hatalı/g, 'wrong shared secret'],
  [/boş secret/g, 'empty secret'],
  [/dosya açılamadı \(/g, 'could not open file ('],
  [/dosya okunamadı \(/g, 'could not read file ('],
  [/gpg bulunamadı \(control-plane imajına gnupg kurulu olmalı\)/g, 'gpg not found (gnupg must be installed in the control-plane image)'],
  [/gpg bulunamadı/g, 'gpg not found'],
  [/gpg başlatılamadı/g, 'could not start gpg'],
  [/gpg decrypt hatası \(shared secret yanlış olabilir\)/g, 'gpg decrypt error (the shared secret may be wrong)'],
  [/doğrulama bağlantısı kurulamadı/g, 'could not open the verification connection'],
  [/arşiv gzip açılamadı \(yanlış shared secret\?\)/g, 'could not open the archive gzip (wrong shared secret?)'],
  [/arşiv gzip açılamadı/g, 'could not open the archive gzip'],
  [/arşiv dosyası açılamadı/g, 'could not open the archive file'],
  [/arşiv okuma akışı kapandı/g, 'archive read stream closed'],
  [/tar okuma hatası/g, 'tar read error'],
  [/scratch disk kotası aşıldı/g, 'scratch disk quota exceeded'],
  [/disk kotası aşıldı/g, 'disk quota exceeded'],
  [/arşivde beklenen GDM tablespace veya veri dosyaları bulunamadı/g, 'the expected GDM tablespace or data files were not found in the archive'],
  [/restore MySQL sunucusuna bağlanılamadı \(servis ayakta mı\?\)/g, 'could not connect to the restore MySQL server (is the service running?)'],
  [/MySQL şema hazırlanamadı/g, 'MySQL schema could not be prepared'],
  [/MyISAM bölüm tablosu oluşturulamadı/g, 'MyISAM partition table could not be created'],
  [/MyISAM bölüm verisi kopyalanamadı/g, 'MyISAM partition data could not be copied'],
  [/MyISAM bölüm satırları birleştirilemedi/g, 'MyISAM partition rows could not be merged'],
  [/MyISAM bölüm tablosu temizlenemedi/g, 'MyISAM partition table could not be cleaned up'],
  [/MyISAM tablosu oluşturulamadı/g, 'MyISAM table could not be created'],
  [/staging tablosu oluşturulamadı/g, 'staging table could not be created'],
  [/cfg olmadan IMPORT hatası/g, 'IMPORT error without cfg'],
  [/\(ilk hata: /g, '(first error: '],
  [/import doğrulaması başarısız/g, 'import verification failed'],
  [/cfg kaldırılamadı/g, 'cfg could not be removed'],
  [/\.cfg eksik \(arşiv bozuk\?\)/g, '.cfg missing (corrupt archive?)'],
  [/geçersiz bölüm üyesi adı/g, 'invalid partition member name'],
  [/DDL çalıştırılamadı/g, 'DDL could not be run'],
  [/satırlar (\S+) tablosuna aktarılamadı/g, 'rows could not be copied into table $1'],
  [/(\S+) kolonu kaynak DDL'de bulunamadı/g, 'column $1 not found in the source DDL'],
  [/kaynak DDL okunamadı/g, 'source DDL could not be read'],
  [/kolonları okunamadı/g, 'columns could not be read'],
  [/tmp_db_schema\.sql okunamadı/g, 'could not read tmp_db_schema.sql'],
  [/(\S+) için DDL bulunamadı/g, 'no DDL found for $1'],
  [/arşivde DDL yok/g, 'no DDL in the archive'],
  [/yetim oturum satırı okunamadı/g, 'orphan session row could not be read'],
  [/yetim oturum okuması tamamlanamadı/g, 'orphan session read could not be completed'],
  [/satır sayısı uyuşmuyor: beklenen (\d+), okunan (\d+)/g, 'row count mismatch: expected $1, read $2'],
  [/satır sayısı okunamadı/g, 'row count could not be read'],
  [/satırları okunamadı/g, 'rows could not be read'],
  [/satırı okunamadı/g, 'row could not be read'],
  [/okuma tamamlanamadı/g, 'read could not be completed'],
  [/zenginleştirilmiş satırlar yazılamadı/g, 'enriched rows could not be written'],
  [/Guardium arşiv tabloları ayna olarak saklanamadı/g, 'the Guardium archive tables could not be stored as a mirror'],
  [/Guardium nesne eşlemesi/g, 'Guardium object mapping'],
  [/Guardium fiil eşlemesi/g, 'Guardium verb mapping'],
  [/birleştirme hatası/g, 'merge error'],
  [/batch hazırlanamadı/g, 'batch could not be prepared'],
  [/kayıt eklenemedi/g, 'record could not be added'],
  [/tarama sonuçları yazılamadı/g, 'scan results could not be written'],
  [/bekleyen arşiv listesi okunamadı/g, 'pending archive list could not be read'],
  [/İşlem durduruldu; cleanup hatası: /g, 'Operation stopped; cleanup error: '],
  [/İşlem durduruldu/g, 'Operation stopped'],
  [/İşlem durduruluyor/g, 'Stopping the operation'],
  [/Servis kesintisi veya kapatma/g, 'Service interruption or shutdown'],
  [/eksik dosya veya restore hatası/g, 'missing file or restore error'],
  [/durable job tamamlanamadı/g, 'durable job could not be completed'],
  [/uzlaştırma checkpoint kaydedilemedi/g, 'reconciliation checkpoint could not be saved'],
  [/ortam bulunamadı/g, 'environment not found'],
  // General suffixes (those whose subject is a table/file name: "<name> could not be created" etc.)
  [/ yazma hatası/g, ' write error'],
  [/ oluşturulamadı/g, ' could not be created'],
  [/ kopyalanamadı/g, ' could not be copied'],
  [/ FLUSH hatası/g, ' FLUSH error'],
  [/DISCARD hatası/g, 'DISCARD error'],
  [/IMPORT hatası/g, 'IMPORT error'],
];

/** Restore error text: if locale is 'en' known Turkish phrases are translated to English, otherwise the text is returned unchanged. */
export function restoreErrorText(msg: string | null | undefined, locale: string): string {
  const raw = msg || '';
  if (locale !== 'en' || !raw) return raw;
  let out = raw;
  for (const [re, rep] of RULES) out = out.replace(re, rep);
  return out;
}
