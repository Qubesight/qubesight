// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// guardTls - Guardium certificate trust card (GuardiumTLSCard.tsx). Stored in PostgreSQL; restored with the backup.

const guardTls = {
  guardTls: {
    title: 'Guardium certificate verification',
    current: {
      verify: 'Full verification: the Guardium certificate must be signed by a CA the system trusts and contain the address.',
      ca: 'Verified against trusted certificates: the appliance certificate must be in the list below or lead to a CA in it (the address is not compared).',
      insecure: 'Accept Guardium certificates: the appliance\'s self-signed certificate is accepted without verification (default). Someone in between could see the CM credentials; verify with trusted certificates for stricter checks.',
    },
    fromInstall: '(Carried over from the old installation\'s .env setting.)',
    mode: {
      verify: 'Full verification',
      ca: 'Verify with trusted certificates',
      insecure: 'Accept Guardium certificates',
    },
    modeDesc: {
      verify: 'no connection if the certificate does not contain the address (IP)',
      ca: 'a CA or the appliance certificate; recommended, because Guardium certificates carry no IP',
      insecure: 'default; Guardium uses self-signed certificates without IP addresses',
    },
    caLabel: 'Trusted certificates (PEM: a CA or appliance certificates)',
    fetchPeers: 'Fetch the Guardium appliances\' certificates',
    role: {
      central_manager: 'Central Manager',
      managed_unit: 'managed unit',
    },
    peerError: 'Cannot connect: {reason}',
    trusted: 'Trusted',
    peerAccepted: 'The current setting accepts this certificate.',
    peerRefused: 'The current setting refuses this certificate: {reason}',
    issuer: 'Issuer',
    selfSigned: 'Self-signed',
    isCA: 'CA certificate',
    leaf: 'Appliance certificate',
    useCert: 'Trust this',
    compareHint: 'Before trusting, compare the SHA-256 fingerprint with the certificate on Guardium.',
    compareInfo: 'If an appliance does not send its CA, trust the appliance certificate itself (pinning): add one per appliance and add it again when the certificate is renewed.',
    insecureWarn: 'With verification off, someone on the network can pose as Guardium and capture the CM credentials and REST token.',
    untrustedTitle: '{n} Guardium appliance certificates are not trusted',
    untrustedHint: "S-TAP status of these appliances cannot be read. Use \"Fetch the Guardium appliances' certificates\" below, compare the SHA-256 fingerprint with Guardium, choose \"Trust this\" and save.",
    saved: 'Certificate verification saved (applies in the workers within 30 s).',
  },
};

export default guardTls;
