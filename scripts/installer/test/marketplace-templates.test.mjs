// AWS CloudFormation templates: the rules the AWS Marketplace scan and review taught us (2.0.98-2.0.107 rejected
// requests) and the 2.0.111 HA Kafka NLB fix are checked from the text. No YAML parser is needed: the templates are hand-written plain YAML.
// - A Secrets Manager SecretString cannot be plain text or a Ref to a parameter with a default -> GenerateSecretString (2.0.98 scan error).
// - The marketplace template has no AMI mapping, the AMI is an ImageId parameter (AWS::EC2::Image::Id) ("AMI parameter name").
// - No "trial" wording (2.0.106 Public review: production readiness / trial overstatement); no AWS License Manager in BYOL.
// - CIDR parameters have no default (0.0.0.0/0 is not recommended).
// - HA: the client address is not preserved in the Kafka target groups (preserve_client_ip.enabled=false): a client that is an NLB target (e.g. Filebeat running on a member)
// could not reach its own broker through the NLB (NAT loopback) and stopped for ~16 min in the 2.0.110 node-loss test.
import { describe as describeAll, it } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { MISSING } from './helpers.mjs';
const SKIP = MISSING('deploy/aws/cloudformation/qubesight-ha-3az.yaml');
const describe = (name, fn) => describeAll(name, { skip: SKIP }, fn);

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../../..');
const cfn = (f) => fs.readFileSync(path.join(root, 'deploy/aws/cloudformation', f), 'utf8');
const BYOL = ['qubesight-single-node-byol.yaml', 'qubesight-ha-3az-byol.yaml'];
const HA = ['qubesight-ha-3az.yaml', 'qubesight-ha-3az-byol.yaml'];

// The text of a top-level section (Parameters:, Resources: ...).
function section(src, name) {
  const m = src.match(new RegExp(`^${name}:\\n([\\s\\S]*?)(?=^\\S|$(?![\\s\\S]))`, 'm'));
  return m ? m[1] : '';
}
// Logical ids indented two spaces in the section -> their bodies.
function entries(sec) {
  const out = {};
  const re = /^ {2}([A-Za-z0-9]+):\n?([\s\S]*?)(?=^ {2}[A-Za-z0-9]+:|(?![\s\S]))/gm;
  let m;
  while ((m = re.exec(sec))) out[m[1]] = m[2];
  return out;
}

describe('AWS Marketplace BYOL şablonları', () => {
  for (const f of BYOL) {
    describe(f, () => {
      const src = cfn(f);
      const params = entries(section(src, 'Parameters'));
      const res = entries(section(src, 'Resources'));
      it('AMI ImageId parametresinden; eşleme ya da sabit AMI kimliği yok', () => {
        assert.match(params.ImageId || '', /Type: AWS::EC2::Image::Id/);
        assert.ok(!/^Mappings:/m.test(src), '/^Mappings:/m şablonda olmamalı');
        assert.ok(!/ami-[0-9a-f]{8,}/.test(src), '/ami-[0-9a-f]{8,}/ şablonda olmamalı');
        assert.ok(!/FindInMap/.test(src), '/FindInMap/ şablonda olmamalı');
      });
      it('"trial" / "evaluation" ifadesi ve AWS License Manager yok', () => {
        assert.ok(!/trial/i.test(src), '/trial/i şablonda olmamalı');
        assert.ok(!/evaluation/i.test(src), '/evaluation/i şablonda olmamalı (2.0.117-r2: AWS\'de süreli deneme yok)');
        assert.ok(!/license-manager:/.test(src), '/license-manager:/ şablonda olmamalı');
        assert.ok(!/REPLACE_WITH/.test(src), '/REPLACE_WITH/ şablonda olmamalı');
        assert.match(src, /QS_PRODUCT_SKU=\n/);
      });
      it('ilk kimlik bilgisi sırrı GenerateSecretString ile; SecretString yok', () => {
        assert.match(res.AdminSecret || '', /GenerateSecretString:/);
        // The only exception: the HA template's LicenseSecret is a Ref to the NoEcho LicenseKey parameter without a default (the scan rule only concerns plain text and
        // VARSAYILANLI parametreye Ref'i yasaklar).
        const plain = (src.match(/^\s+SecretString:\s.*$/gm) || []).filter((l) => !/SecretString: !Ref LicenseKey$/.test(l));
        assert.deepEqual(plain, [], 'düz SecretString olmamalı');
      });
      it('LicenseKey yalnız HA BYOL şablonunda: zorunlu, NoEcho, varsayılansız; tek sunucuda yok (Community lisanssız)', () => {
        if (f === 'qubesight-ha-3az-byol.yaml') {
          const lk = params.LicenseKey || '';
          assert.match(lk, /NoEcho: true/);
          assert.match(lk, /MinLength: [1-9]/);
          assert.doesNotMatch(lk, /Default:/);
          assert.match(res.LicenseSecret || '', /SecretString: !Ref LicenseKey/);
          assert.match(src, /QS_LICENSE_SECRET_ARN=\$\{LicenseSecret\}/);
          assert.match(src, /FK Labs Enterprise subscription can add Enterprise capabilities by entering\s+their licence\s+key in Settings > License/);
          assert.match(src, /LicenseKey parameter/);
        } else {
          assert.equal(params.LicenseKey, undefined);
          assert.match(src, /delivered as a complete, production-ready product/);
          assert.match(src, /FK Labs Enterprise subscription can add Enterprise capabilities by entering their licence key in Settings > License/);
        }
      });
      it('listing wording (AWS Marketplace review, 1 Dec 2026): none of the banned phrases in the template description', () => {
        const desc = (src.match(/^Description: >-\n((?:  .*\n)+)/m) || [])[1] || '';
        assert.ok(desc.length > 50, 'description present');
        assert.doesNotMatch(desc, /no time\s+limit|free for production|needs an Enterprise licen[cs]e|unlock|trial|evaluation/i);
      });
      it('CIDR ve gizli parametrelerin varsayılanı yok', () => {
        for (const [k, body] of Object.entries(params)) {
          if (/Cidr$/.test(k)) assert.doesNotMatch(body, /Default:/, `${k} varsayılan içermemeli`);
          if (/NoEcho: true/.test(body)) assert.doesNotMatch(body, /Default:/, `${k} (NoEcho) varsayılan içermemeli`);
        }
        assert.ok(!/0\.0\.0\.0\/0'?\s*(,|\}|$)/m.test(src), '/0\.0\.0\.0\/0?\s*(,|\}|$)/m şablonda olmamalı');
      });
    });
  }
});

describe('HA şablonları: Kafka NLB hedef grupları (2.0.111)', () => {
  for (const f of HA) {
    it(`${f}: üç Kafka hedef grubunda istemci adresi korunmaz, sağlık denetimi 10 sn`, () => {
      const res = entries(section(cfn(f), 'Resources'));
      for (const tg of ['TgKafka0', 'TgKafka1', 'TgKafka2']) {
        const b = res[tg] || '';
        assert.match(b, /Port: 9093/, tg);
        assert.match(b, /Key: preserve_client_ip\.enabled, Value: 'false'/, `${tg}: preserve_client_ip.enabled=false`);
        assert.match(b, /HealthCheckIntervalSeconds: 10/, tg);
        assert.match(b, /UnhealthyThresholdCount: 2/, tg);
      }
      // Syslog / SNMP rely on the client address (ingest allow list, source name): it is preserved there (default, no attribute written).
      for (const tg of ['TgSyslog', 'TgSyslogTls', 'TgSnmp']) assert.doesNotMatch(res[tg] || '', /preserve_client_ip/, tg);
    });
  }

  it('BYOL HA şablonu HA şablonuyla aynı kaynakları ve parametreleri taşır (ImageId dışında)', () => {
    const a = cfn('qubesight-ha-3az.yaml');
    const b = cfn('qubesight-ha-3az-byol.yaml');
    assert.deepEqual(Object.keys(entries(section(b, 'Resources'))).filter((k) => k !== 'LicenseSecret').sort(), Object.keys(entries(section(a, 'Resources'))).sort());
    const pa = Object.keys(entries(section(a, 'Parameters'))).sort();
    const pb = Object.keys(entries(section(b, 'Parameters'))).filter((k) => k !== 'ImageId' && k !== 'LicenseKey').sort();
    assert.deepEqual(pb, pa);
    // Resource bodies are the same except for the known differences (AMI, License Manager, version line, internal tags).
    const norm = (s) => s
      .replace(/ImageId: !FindInMap \[RegionMap, !Ref 'AWS::Region', AMI\]/g, 'ImageId: !Ref ImageId')
      .replace(/ *- Sid: MarketplaceEntitlement\n[\s\S]*?Resource: '\*'\n/, '')
      .replace(/ {2}# Enterprise licence \(BYOL\)[\s\S]*?\n\n(?= {2}# Cluster bootstrap)/, '')
      .replace(/ *- Sid: EnterpriseLicence\n[\s\S]*?Resource: !Ref LicenseSecret\n/, '')
      .replace(/ *QS_LICENSE_SECRET_ARN=.*\n/, '')
      .replace(/QS_EDITION=\w+/g, 'QS_EDITION=x')
      .replace(/QS_PRODUCT_SKU=.*\n *QS_ENTITLEMENT=.*\n/, '')
      .replace(/Fn::Base64: !Sub\n {10}- \|/g, 'Fn::Base64: !Sub |')
      .replace(/ {10}- Sku: [\s\S]*?Entitlement: !FindInMap \[Product, Enterprise, Entitlement\]\n/, '')
      .replace(/, Component: marketplace\}/g, '}')
      .replace(/\n *- \{Key: Component, Value: marketplace\}/g, '');
    const ra = entries(section(norm(a), 'Resources'));
    const rb = entries(section(norm(b), 'Resources'));
    for (const k of Object.keys(ra)) assert.equal(rb[k], ra[k], `${k} HA şablonundan farklı: qubesight-ha-3az-byol.yaml'ı yeniden üretin`);
  });
});
