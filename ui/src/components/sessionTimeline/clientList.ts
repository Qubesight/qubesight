// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Client list in the session timeline header: IPs, then client host names that differ from the IPs, in parentheses.
// A host name that is empty or equal to an IP is not repeated (the server writes the IP as the host when it cannot resolve a name):
// "192.0.2.39" instead of "192.0.2.39, (192.0.2.39)".
export function clientList(clients: string[], hosts: string[]): string[] {
  const norm = (s: string) => s.trim().toLowerCase();
  const seen = new Set(clients.map(norm).filter(Boolean));
  const out = clients.filter((c) => c.trim() !== '');
  for (const h of hosts) {
    const k = norm(h);
    if (!k || seen.has(k)) continue;
    seen.add(k);
    out.push(`(${h.trim()})`);
  }
  return out;
}
