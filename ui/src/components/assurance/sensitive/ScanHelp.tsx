// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState } from 'react';
import { useI18n } from '@/i18n';
import { Btn, CodeBlock, Modal, Select } from '../shared';
import InfoHint from '@/components/ui/InfoHint';
import { useCopyText } from '@/lib/useCopyText';
import { Check, Copy } from 'lucide-react';
import { ENGINES, engineLabel } from './types';

// Sample scripts for a least-privilege (read-only) scan account. The password is a placeholder to be replaced per site.
const SNIPPETS_TR: Record<string, string> = {
  postgresql: `-- Her taranacak veritabanı için bağlantı; şema ve tablolar için salt okuma
CREATE ROLE qs_scan LOGIN PASSWORD '<güçlü-parola>';
ALTER ROLE qs_scan SET default_transaction_read_only = on;
GRANT CONNECT ON DATABASE <veritabani> TO qs_scan;
-- taranacak veritabanına bağlıyken:
GRANT USAGE ON SCHEMA <sema> TO qs_scan;
GRANT SELECT ON ALL TABLES IN SCHEMA <sema> TO qs_scan;`,
  mysql: `CREATE USER 'qs_scan'@'%' IDENTIFIED BY '<güçlü-parola>';
-- tüm şemalar ya da yalnızca taranacak şemalar için salt okuma
GRANT SELECT ON *.* TO 'qs_scan'@'%';
-- (isteğe bağlı) hesap yalnızca tarama sunucusundan bağlansın: 'qs_scan'@'<qubesight-ip>'`,
  sqlserver: `CREATE LOGIN qs_scan WITH PASSWORD = '<güçlü-parola>';
GRANT VIEW ANY DEFINITION TO qs_scan;           -- üst veri görünürlüğü
-- taranacak her veritabanında:
USE <veritabani>;
CREATE USER qs_scan FOR LOGIN qs_scan;
ALTER ROLE db_datareader ADD MEMBER qs_scan;     -- salt okuma`,
  oracle: `CREATE USER qs_scan IDENTIFIED BY "<güçlü-parola>";
GRANT CREATE SESSION TO qs_scan;
GRANT SELECT_CATALOG_ROLE TO qs_scan;            -- şema/sütun üst verisi
GRANT SELECT ANY TABLE TO qs_scan;               -- ya da yalnızca taranacak şema/tablolar için SELECT
-- Servis adı: lsnrctl status / v$services çıktısındaki servis (örn. ORCL, XEPDB1)`,
  mongodb: `// admin veritabanında (salt okuma)
db.getSiblingDB("admin").createUser({
  user: "qs_scan", pwd: "<güçlü-parola>",
  roles: [{ role: "readAnyDatabase", db: "admin" }, { role: "clusterMonitor", db: "admin" }]
})`,
  couchbase: `# Yönetim arayüzü → Security → Users: rol olarak
#   Query Select (tüm kovalar), Query System Catalog, Data Reader (tüm kovalar)
# Örnekleme N1QL ile yapılır (sorgu hizmeti, varsayılan port 8093); koleksiyonda bir birincil indeks gerekir:
CREATE PRIMARY INDEX IF NOT EXISTS ON \`<kova>\`.\`<kapsam>\`.\`<koleksiyon>\`;`,
};

const SNIPPETS_EN: Record<string, string> = {
  postgresql: `-- Connect to each database to be scanned; read-only access to schema and tables
CREATE ROLE qs_scan LOGIN PASSWORD '<strong-password>';
ALTER ROLE qs_scan SET default_transaction_read_only = on;
GRANT CONNECT ON DATABASE <database> TO qs_scan;
-- while connected to the database to be scanned:
GRANT USAGE ON SCHEMA <schema> TO qs_scan;
GRANT SELECT ON ALL TABLES IN SCHEMA <schema> TO qs_scan;`,
  mysql: `CREATE USER 'qs_scan'@'%' IDENTIFIED BY '<strong-password>';
-- read-only on all schemas, or only on the schemas to be scanned
GRANT SELECT ON *.* TO 'qs_scan'@'%';
-- (optional) restrict the account to the scanning host: 'qs_scan'@'<qubesight-ip>'`,
  sqlserver: `CREATE LOGIN qs_scan WITH PASSWORD = '<strong-password>';
GRANT VIEW ANY DEFINITION TO qs_scan;           -- metadata visibility
-- in every database to be scanned:
USE <database>;
CREATE USER qs_scan FOR LOGIN qs_scan;
ALTER ROLE db_datareader ADD MEMBER qs_scan;     -- read-only`,
  oracle: `CREATE USER qs_scan IDENTIFIED BY "<strong-password>";
GRANT CREATE SESSION TO qs_scan;
GRANT SELECT_CATALOG_ROLE TO qs_scan;            -- schema/column metadata
GRANT SELECT ANY TABLE TO qs_scan;               -- or SELECT only on the schemas/tables to be scanned
-- Service name: the service listed by lsnrctl status / v$services (e.g. ORCL, XEPDB1)`,
  mongodb: `// in the admin database (read-only)
db.getSiblingDB("admin").createUser({
  user: "qs_scan", pwd: "<strong-password>",
  roles: [{ role: "readAnyDatabase", db: "admin" }, { role: "clusterMonitor", db: "admin" }]
})`,
  couchbase: `# Admin UI → Security → Users: grant the roles
#   Query Select (all buckets), Query System Catalog, Data Reader (all buckets)
# Sampling uses N1QL (query service, default port 8093); the collection needs a primary index:
CREATE PRIMARY INDEX IF NOT EXISTS ON \`<bucket>\`.\`<scope>\`.\`<collection>\`;`,
};

/** Shows, engine by engine, how to create the scan account. */
export default function ScanHelp({ open, onClose }: { open: boolean; onClose: () => void }) {
  const { t, locale } = useI18n();
  const [engine, setEngine] = useState<string>('postgresql');
  const copy = useCopyText();
  const [done, setDone] = useState(false);
  const snippets = locale === 'en' ? SNIPPETS_EN : SNIPPETS_TR;
  return (
    <Modal open={open} onClose={onClose} wide title={t('assurance.sensitive.scan.helpTitle')} footer={<Btn onClick={onClose}>{t('assurance.common.close')}</Btn>}>
      <p className="text-xs text-muted leading-relaxed">
        {t('assurance.sensitive.scan.helpIntro')}
        <InfoHint
          text={
            <ul className="list-disc pl-4 space-y-1">
              <li>{t('assurance.sensitive.scan.helpPoint1')}</li>
              <li>{t('assurance.sensitive.scan.helpPoint2')}</li>
              <li>{t('assurance.sensitive.scan.helpPoint3')}</li>
              <li>{t('assurance.sensitive.scan.helpPoint4')}</li>
            </ul>
          }
          guide="integrations/scan-targets/"
          className="ml-1"
          testId="scan-help-points"
        />
      </p>
      <div className="max-w-xs">
        <Select value={engine} onChange={setEngine} options={ENGINES.map((e) => ({ value: e, label: engineLabel(e) }))} />
      </div>
      <CodeBlock>{snippets[engine]}</CodeBlock>
      <div className="flex justify-end">
        <Btn size="sm" testId="scan-help-copy" onClick={async () => { if (await copy(snippets[engine])) { setDone(true); window.setTimeout(() => setDone(false), 1800); } }}>
          {done ? <Check className="w-3.5 h-3.5 text-success" /> : <Copy className="w-3.5 h-3.5" />} {done ? t('info.copied') : t('info.copy')}
        </Btn>
      </div>
    </Modal>
  );
}
