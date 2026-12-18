// The cloud server's public IPv4 address: it is not visible on the server's network interface (NAT), so the wizard wrote the link with the private address only
// and a request arriving at the public address got 421 in the Host check (2.0.138 EC2 install test P4). The address is read from the cloud's own instance metadata
// service (169.254.169.254; reachable only from inside the server): AWS (IMDSv2), Azure, Google Cloud. All are tried in parallel with a short timeout;
// outside a cloud none answers and the list comes back empty. Only an IPv4 literal is accepted: no name (DNS) is added to the Host check,
// the DNS rebinding protection stays as is (an attacker's name is not an IP literal).

import http from 'node:http';

const IPV4 = /^(25[0-5]|2[0-4]\d|1?\d?\d)(\.(25[0-5]|2[0-4]\d|1?\d?\d)){3}$/;
export const PROBE_TIMEOUT_MS = 800;

/** Varsayılan istek: { status, body } ya da hata (zaman aşımı dahil). */
function request(url, { method = 'GET', headers = {}, timeout = PROBE_TIMEOUT_MS } = {}) {
  return new Promise((resolve, reject) => {
    const req = http.request(url, { method, headers, timeout }, (res) => {
      let body = '';
      res.setEncoding('utf8');
      res.on('data', (c) => { if (body.length < 4096) body += c; });
      res.on('end', () => resolve({ status: res.statusCode, body }));
    });
    req.on('timeout', () => req.destroy(new Error('timeout')));
    req.on('error', reject);
    req.end();
  });
}

export function isPublicIPv4(a) {
  const s = String(a || '').trim();
  if (!IPV4.test(s)) return false;
  return !/^(0\.|127\.|169\.254\.)/.test(s);
}

const ok = (r) => (r && r.status === 200 ? String(r.body || '').trim() : '');

const probes = {
  async aws(get) {
    const tok = ok(await get('http://169.254.169.254/latest/api/token', { method: 'PUT', headers: { 'X-aws-ec2-metadata-token-ttl-seconds': '60' } }));
    if (!tok) return '';
    return ok(await get('http://169.254.169.254/latest/meta-data/public-ipv4', { headers: { 'X-aws-ec2-metadata-token': tok } }));
  },
  async azure(get) {
    return ok(await get('http://169.254.169.254/metadata/instance/network/interface/0/ipv4/ipAddress/0/publicIpAddress?api-version=2021-02-01&format=text', { headers: { Metadata: 'true' } }));
  },
  async gcp(get) {
    return ok(await get('http://169.254.169.254/computeMetadata/v1/instance/network-interfaces/0/access-configs/0/external-ip', { headers: { 'Metadata-Flavor': 'Google' } }));
  },
};

/**
 * Bulut genel IPv4 adresleri ([{ provider, address }]); bulut dışında []. env.QS_INSTALLER_CLOUD_PROBE=0 denemeyi kapatır.
 * get: testler için istek işlevi (url, { method, headers }) → { status, body }.
 */
export async function detectCloudPublicAddresses({ get = request, env = process.env } = {}) {
  if (env.QS_INSTALLER_CLOUD_PROBE === '0') return [];
  const out = [];
  await Promise.all(Object.entries(probes).map(async ([provider, probe]) => {
    try {
      const a = await probe(get);
      if (isPublicIPv4(a) && !out.some((x) => x.address === a)) out.push({ provider, address: a });
    } catch {
      /* bu bulut değil */
    }
  }));
  return out;
}
