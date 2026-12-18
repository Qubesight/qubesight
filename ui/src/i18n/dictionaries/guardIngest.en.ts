// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// guardIngest - English fragment: auxiliary SNMP/SMTP texts of the Guardium -> Live Stream tab (src/components/guardium/LiveIngestView.tsx).
// The core ingest.* section keeps living in i18n/dictionaries/core.en.ts.
export default {
  guardIngest: {
    // SNMP test send
    testSendFail: 'SNMP test could not be sent',
    testSent: 'Sample LEEF SNMP trap sent.',
    testError: 'SNMP test error',

    // SNMP configuration apply
    settingsNotLoaded: 'SNMP settings not loaded',
    applyRequestFail: 'SNMP apply request failed',
    applyIncomplete: 'SNMP apply could not be completed',
    applySuccess: 'Guardium alerter SNMP + policy actions configured.',
    applyError: 'SNMP apply error',

    // Informational texts
    trapReceiver: 'Trap receiver, {v}',
    snmpGetNote:
      'SNMP GET users and passwords for devices are managed per device within Health Check. This screen only shows the live Guardium trap stream.',

    // Incoming raw packets (diagnostics section)
    packetsTitle: 'Incoming packets (diagnostics)',
    packetsDesc: 'Latest raw packets on UDP 162 with hex dump',

    // Receiver address (the host IP Guardium sends traps to)
    saveAddress: 'Save',
    useAddress: 'Use this address: {v}',
    receiverHint:
      'The IP of the host machine QubeSight runs on, as reachable from Guardium; not a container internal address (e.g. 10.89.0.x, 172.17.x.x).',
    addressUnsaved: 'There are unsaved changes: Save first, then apply to Guardium.',
    addressSaved: 'Receiver IP saved. Press "Apply to Guardium (SNMP)" to push it to Guardium.',
    addressSaveFail: 'Could not save the receiver IP',
    warn: {
      container_address:
        'This address ({v}) is inside QubeSight\'s container network; Guardium on the LAN cannot send traps to it. Enter the host machine\'s IP as reachable from Guardium (e.g. {host}).',
      loopback: '{v} is a loopback address; no Guardium unit can reach it. Enter the host machine\'s IP as reachable from Guardium (e.g. {host}).',
      unspecified: '{v} is not a valid target. Enter the host machine\'s IP as reachable from Guardium (e.g. {host}).',
    },
    forceApply: 'Apply anyway',

    // Guardium -> QubeSight reachability
    fromGuardium: 'Guardium → QubeSight (last packet)',
    lastFromGuardium: '{src}, {at}, {n} packets since the last restart',
    noPacketFromGuardium: 'No packet from Guardium since the last restart ({at})',
    noPacketFromGuardiumNoStart: 'No packet from Guardium since the listener last started',
    countersSince: 'Counters since {at}; reset on restart.',
    countersSinceUnknown: 'Counters reset on restart.',
    checklistTitle: 'If nothing arrives from Guardium:',
    check: {
      step1: 'Receiver IP is the host address Guardium can reach',
      info1: 'Not a container-internal address (e.g. 10.89.0.x, 172.17.x.x).',
      step2: '"Apply to Guardium (SNMP)" was pressed',
      info2: 'The alerter SNMP target of the Guardium CM and collectors must be this IP.',
      step3: 'UDP 162 is open from Guardium to this host',
      info3: 'Check the host firewall and the network path from Guardium to the host.',
      step4: 'A LOG FULL DETAILS rule matched real activity',
      info4: 'The alerter only sends a trap when a rule matches.',
    },
    tpl: {
      step1: 'Open the LEEF template in Guardium (Message Templates)',
      info1: 'Guardium: Setup → Tools and Views → Global Profile → Message Templates, then the LEEF template.',
      step2: 'Paste one of the texts below as is',
      step3: 'Press "Apply to Guardium (SNMP)" on the receiver tab',
      info3: 'It adds the SNMP action to the rules with this template name (LEEF); the trap content comes from this template.',
    },
    testNote:
      'The test trap only exercises the path inside QubeSight; it does not prove Guardium can reach QubeSight. The "Guardium → QubeSight" box shows that.',
    // Guardium LEEF message template
    tplTitle: "Guardium LEEF message template",
    tplRuleOneLine: "The text is a single line; do not add line breaks. The copy button copies one line (it is wrapped on screen only for reading).",
    tplRuleSqlLast: "sql=%%SQLString must stay the last field: everything after it counts as SQL. You may remove fields; do not reorder them.",
    tplStandard: "Recommended: no delay (real time)",
    tplDelayed: "With delayed variables (full)",
    tplStandardNote: "Carries every alert variable Guardium documents except the delayed ones. Traps arrive at event time; the next day's archive fills those fields anyway.",
    tplDelayWarning: "Note: if the template contains even one of these variables, Guardium sends every trap about 6–7 minutes late; the event time is still correct, but live screens and alarms lag by that much:",
    tplCopy: "Copy",
    tplCopied: "Copied",
    reachOk: '{n} packets',
    reachNone: 'No packets yet',
    sinceShort: 'since {at}',
    countersLabel: 'Counters since',
    countersUnknownShort: 'Last restart',
  },
};
