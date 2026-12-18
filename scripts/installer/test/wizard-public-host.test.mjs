// Wizard: the public address on a cloud/NAT server (2.0.138 EC2 P4) and the ./install.sh --web options passing to the wizard (P3).
import assert from 'node:assert/strict';
import { afterEach, describe, it } from 'node:test';
import { detectCloudPublicAddresses, isPublicIPv4 } from '../lib/cloudaddr.mjs';
import { parseArgs } from '../lib/config.mjs';
import { banner } from '../server.mjs';
import { httpRequest, makeSandbox, runInstall, startWizard } from './helpers.mjs';

const live = [];
afterEach(() => { while (live.length) live.pop()(); });

/** Sahte meta veri servisi: yanıtlar URL'ye göre; başka her istek hata (bulut dışı gibi). */
const fakeMetadata = (table) => async (url, opts = {}) => {
  const key = `${opts.method || 'GET'} ${url}`;
  for (const [k, v] of Object.entries(table)) {
    if (key.startsWith(k)) {
      if (typeof v === 'function') return v(opts);
      return v;
    }
  }
  throw new Error('connect ETIMEDOUT');
};

describe('bulut genel adresi (meta veri servisi)', () => {
  it('AWS IMDSv2: önce belirteç (PUT), sonra public-ipv4 belirteçle', async () => {
    const got = await detectCloudPublicAddresses({ env: {}, get: fakeMetadata({
      'PUT http://169.254.169.254/latest/api/token': { status: 200, body: 'tok123' },
      'GET http://169.254.169.254/latest/meta-data/public-ipv4': (o) => (o.headers['X-aws-ec2-metadata-token'] === 'tok123' ? { status: 200, body: '203.0.113.54\n' } : { status: 401, body: '' }),
    }) });
    assert.deepEqual(got, [{ provider: 'aws', address: '203.0.113.54' }]);
  });

  it('Azure ve Google Cloud; IP olmayan ya da yerel yanıt kabul edilmez; bulut dışında boş; QS_INSTALLER_CLOUD_PROBE=0 denemez', async () => {
    const az = await detectCloudPublicAddresses({ env: {}, get: fakeMetadata({ 'GET http://169.254.169.254/metadata/instance/network': { status: 200, body: '20.1.2.3' } }) });
    assert.deepEqual(az, [{ provider: 'azure', address: '20.1.2.3' }]);
    const gcp = await detectCloudPublicAddresses({ env: {}, get: fakeMetadata({ 'GET http://169.254.169.254/computeMetadata': { status: 200, body: '34.5.6.7' } }) });
    assert.deepEqual(gcp, [{ provider: 'gcp', address: '34.5.6.7' }]);
    const junk = await detectCloudPublicAddresses({ env: {}, get: fakeMetadata({ 'GET http://169.254.169.254/metadata/instance/network': { status: 200, body: 'evil.example' } }) });
    assert.deepEqual(junk, []);
    assert.deepEqual(await detectCloudPublicAddresses({ env: {}, get: fakeMetadata({}) }), []);
    let asked = false;
    assert.deepEqual(await detectCloudPublicAddresses({ env: { QS_INSTALLER_CLOUD_PROBE: '0' }, get: async () => { asked = true; return { status: 200, body: '1.2.3.4' }; } }), []);
    assert.equal(asked, false);
    assert.equal(isPublicIPv4('127.0.0.1'), false);
    assert.equal(isPublicIPv4('169.254.1.1'), false);
    assert.equal(isPublicIPv4('999.1.1.1'), false);
  });
});

describe('--public-host', () => {
  it('seçenek ayrıştırılır; geçersiz değer reddedilir', () => {
    assert.deepEqual(parseArgs(['--public-host', '203.0.113.10', '--public-host', 'QS.Example.com'], {}).publicHosts, ['203.0.113.10', 'qs.example.com']);
    assert.throws(() => parseArgs(['--public-host', 'a b'], {}), /--public-host/);
    assert.throws(() => parseArgs(['--public-host'], {}), /değer/);
  });

  it('verilen genel adrese gelen istek kabul edilir; bilinmeyen ad ve başka IP 421 alır (DNS yeniden bağlama koruması kalır)', async () => {
    const sandbox = await makeSandbox();
    const wizard = await startWizard(sandbox, ['--public-host', '203.0.113.10']);
    live.push(() => wizard.stop(), () => sandbox.cleanup());
    const req = (host) => httpRequest(`${wizard.base}/healthz`, { headers: { host }, ca: wizard.certPem || undefined, fingerprint: wizard.fingerprint });
    assert.equal((await req(`203.0.113.10:${wizard.port}`)).status, 200);
    assert.equal((await req(`evil.example:${wizard.port}`)).status, 421);
    assert.equal((await req(`198.51.100.7:${wizard.port}`)).status, 421);
    // The certificate also covers the public address (the browser checks the name match; the fingerprint warning still appears because it is self-signed).
    const { X509Certificate } = await import('node:crypto');
    assert.match(new X509Certificate(wizard.certPem).subjectAltName, /IP Address:203\.0\.113\.10/);
  });

  it('banner: genel adres önce yazılır; bulunamadıysa --public-host ve 421 açıklanır; SSH tüneli seçeneği her zaman yazılır', () => {
    const base = { remote: true, fellBack: false, port: 3000, tls: { fingerprint: 'AA:BB', persisted: true }, scheme: 'https', token: 'tok' };
    const noPub = banner('en', { ...base, urls: [{ label: 'eth0', url: 'https://172.31.42.21:3000/#t=tok' }], publicCount: 0 });
    assert.match(noPub, /--public-host ADDRESS/);
    assert.match(noPub, /421 Misdirected Request/);
    assert.match(noPub, /ssh -L 3000:localhost:3000 <user>@<server>, then on your own computer https:\/\/localhost:3000\/#t=tok/);
    const pub = banner('tr', { ...base, urls: [{ label: 'public (aws)', url: 'https://203.0.113.54:3000/#t=tok' }, { label: 'eth0', url: 'https://172.31.42.21:3000/#t=tok' }], publicCount: 1 });
    assert.ok(pub.indexOf('203.0.113.54') < pub.indexOf('172.31.42.21'), 'genel adres önce');
    assert.doesNotMatch(pub, /--public-host/);
    assert.match(pub, /SSH tüneliyle: ssh -L 3000:localhost:3000/);
    const local = banner('en', { ...base, remote: false, ssh: true, urls: [{ label: '', url: 'https://localhost:3000/#t=tok' }] });
    assert.match(local, /connected over SSH: on your own computer run ssh -L 3000:localhost:3000/);
  });
});

describe('./install.sh --web seçenekleri sihirbaza geçirir (P3)', () => {
  it('--web --help sihirbazın yardımını yazar; bilinmeyen seçeneği install.sh değil sihirbaz söyler', async () => {
    const sandbox = await makeSandbox();
    live.push(() => sandbox.cleanup());
    // install.sh starts the wizard from scripts/installer in its own directory: not there in the sandbox, it binds to the one in the repo.
    const fs = await import('node:fs');
    const path = await import('node:path');
    const { REPO } = await import('./helpers.mjs');
    fs.mkdirSync(path.join(sandbox.dir, 'scripts'), { recursive: true });
    fs.symlinkSync(path.join(REPO, 'scripts', 'installer'), path.join(sandbox.dir, 'scripts', 'installer'));
    const help = await runInstall(sandbox, ['--web', '--help', '--lang', 'en']);
    assert.equal(help.code, 0, help.stderr);
    assert.match(help.stdout, /--local-only/);
    assert.match(help.stdout, /--public-host/);
    const bad = await runInstall(sandbox, ['--web', '--local-only', '--nope', '--lang', 'en']);
    assert.equal(bad.code, 2);
    assert.match(bad.stderr, /Unknown option: --nope/);
    assert.doesNotMatch(bad.stderr, /option: [^\n]*--local-only/, '--local-only sihirbazın seçeneğidir, reddedilmemeli');
  });
});
