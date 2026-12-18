// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// English dictionary - must stay key-compatible with tr.ts (Dict type).
// The core section is in i18n/dictionaries/core.en.ts; fragments are merged
// into the same list as tr.ts.
import type { Dict } from './tr';
import core from './dictionaries/core.en';
import dashAudit from './dictionaries/dashAudit.en';
import dashOpt from './dictionaries/dashOpt.en';
import dashSec from './dictionaries/dashSec.en';
import dashShared from './dictionaries/dashShared.en';
import eventhub from './dictionaries/eventhub.en';
import streamRemoved from './dictionaries/streamRemoved.en';
import siem from './dictionaries/siem.en';
import kinesis from './dictionaries/kinesis.en';
import cwl from './dictionaries/cwl.en';
import groups from './dictionaries/groups.en';
import ingestPol from './dictionaries/ingestPol.en';
import login from './dictionaries/login.en';
import legal from './dictionaries/legal.en';
import settings from './dictionaries/settings.en';
import miscUi from './dictionaries/miscUi.en';
import reportsUi from './dictionaries/reportsUi.en';
import threats from './dictionaries/threats.en';
import assistant from './dictionaries/assistant.en';
import changes from './dictionaries/changes.en';
import sensReview from './dictionaries/sensReview.en';
import masking from './dictionaries/masking.en';
import entitlements from './dictionaries/entitlements.en';
import guiPort from './dictionaries/guiPort.en';
import clusterRerender from './dictionaries/clusterRerender.en';
import infraUpdate from './dictionaries/infraUpdate.en';
import archiveMove from './dictionaries/archiveMove.en';
import slowlogs from './dictionaries/slowlogs.en';
import investigate from './dictionaries/investigate.en';
import aichat from './dictionaries/aichat.en';
import briefing from './dictionaries/briefing.en';
import asstPage from './dictionaries/asstPage.en';
import dimModal from './dictionaries/dimModal.en';
import driftModal from './dictionaries/driftModal.en';
import diffModal from './dictionaries/diffModal.en';
import revModal from './dictionaries/revModal.en';
import healthC from './dictionaries/healthC.en';
import criteria from './dictionaries/criteria.en';
import commandCenter from './dictionaries/commandCenter.en';
import homeX from './dictionaries/homeX.en';
import restoreUi from './dictionaries/restoreUi.en';
import guardIngest from './dictionaries/guardIngest.en';
import policiesUi from './dictionaries/policiesUi.en';
import sysPol from './dictionaries/sysPol.en';
import reportsPage from './dictionaries/reportsPage.en';
import reportDelivery from './dictionaries/reportDelivery.en';
import reportAlert from './dictionaries/reportAlert.en';
import i18nExtra from './dictionaries/i18nExtra.en';
import sidebarX from './dictionaries/sidebarX.en';
import dataPolicy from './dictionaries/dataPolicy.en';
import guardWs from './dictionaries/guardWs.en';
import guardTls from './dictionaries/guardTls.en';
import licenseX from './dictionaries/licenseX.en';
import pipeX from './dictionaries/pipeX.en';
import pipeFlow from './dictionaries/pipeFlow.en';
import pipeWiz from './dictionaries/pipeWiz.en';
import assurance from './dictionaries/assurance.en';
import hubs from './dictionaries/hubs.en';
import patch from './dictionaries/patch.en';
import mindmap from './dictionaries/mindmap.en';
import sessionTimeline from './dictionaries/sessionTimeline.en';
import benchmark from './dictionaries/benchmark.en';
import tls from './dictionaries/tls.en';
import guardHealth from './dictionaries/guardHealth.en';
import noise from './dictionaries/noise.en';
import sso from './dictionaries/sso.en';
import edition from './dictionaries/edition.en';
import mfa from './dictionaries/mfa.en';
import lifecycle from './dictionaries/lifecycle.en';
import values from './dictionaries/values.en';
import apidocs from './dictionaries/apidocs.en';
import auditActions from './dictionaries/auditActions.en';
import ingestAllow from './dictionaries/ingestAllow.en';
import info from './dictionaries/info.en';
import directory from './dictionaries/directory.en';
import dirsrc from './dictionaries/dirsrc.en';
import aiJob from './dictionaries/aiJob.en';
import aiJobs from './dictionaries/aiJobs.en';
import personTickets from './dictionaries/personTickets.en';
import compliance from './dictionaries/compliance.en';
import aiHub from './dictionaries/aiHub.en';
import automation from './dictionaries/automation.en';
import orch from './dictionaries/orch.en';
import flows from './dictionaries/flows.en';
import flowsEngine from './dictionaries/flowsEngine.en';
import decisions from './dictionaries/decisions.en';
import aiBuilder from './dictionaries/aiBuilder.en';

const en: Dict = {
  ...core,
  ...dashAudit,
  ...dashOpt,
  ...dashSec,
  ...dashShared,
  ...eventhub,
  ...streamRemoved,
  ...siem,
  ...kinesis,
  ...cwl,
  ...groups,
  ...ingestPol,
  ...login,
  ...legal,
  ...settings,
  ...miscUi,
  ...reportsUi,
  ...threats,
  ...assistant,
  ...changes,
  ...sensReview,
  ...masking,
  ...entitlements,
  ...guiPort,
  ...clusterRerender,
  ...infraUpdate,
  ...archiveMove,
  ...slowlogs,
  ...investigate,
  ...aichat,
  ...briefing,
  ...asstPage,
  ...dimModal,
  ...driftModal,
  ...diffModal,
  ...revModal,
  ...healthC,
  ...criteria,
  ...commandCenter,
  ...homeX,
  ...restoreUi,
  ...guardIngest,
  ...policiesUi,
  ...sysPol,
  ...reportsPage,
  ...reportDelivery,
  ...reportAlert,
  ...i18nExtra,
  ...sidebarX,
  ...dataPolicy,
  ...guardWs,
  ...guardTls,
  ...licenseX,
  ...pipeX,
  ...pipeFlow,
  ...pipeWiz,
  ...assurance,
  ...hubs,
  ...patch,
  ...mindmap,
  ...sessionTimeline,
  ...benchmark,
  ...tls,
  ...guardHealth,
  ...noise,
  ...sso,
  ...edition,
  ...mfa,
  ...lifecycle,
  ...values,
  ...apidocs,
  ...auditActions,
  ...ingestAllow,
  ...info,
  ...directory,
  ...dirsrc,
  ...aiJob,
  ...aiJobs,
  ...personTickets,
  ...compliance,
  ...aiHub,
  ...automation,
  ...orch,
  ...flows,
  ...flowsEngine,
  ...decisions,
  ...aiBuilder,
};

export default en;
