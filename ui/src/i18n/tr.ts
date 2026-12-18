// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Turkish dictionary - source of truth (the Dict type is derived from here).
// Key layout: <page>.<section>.<text>
// The core section is in i18n/dictionaries/core.tr.ts; per-page fragments
// are kept in the same directory as <page>.tr.ts and merged below.
import core from './dictionaries/core.tr';
import dashAudit from './dictionaries/dashAudit.tr';
import dashOpt from './dictionaries/dashOpt.tr';
import dashSec from './dictionaries/dashSec.tr';
import dashShared from './dictionaries/dashShared.tr';
import eventhub from './dictionaries/eventhub.tr';
import streamRemoved from './dictionaries/streamRemoved.tr';
import siem from './dictionaries/siem.tr';
import kinesis from './dictionaries/kinesis.tr';
import cwl from './dictionaries/cwl.tr';
import groups from './dictionaries/groups.tr';
import ingestPol from './dictionaries/ingestPol.tr';
import login from './dictionaries/login.tr';
import legal from './dictionaries/legal.tr';
import settings from './dictionaries/settings.tr';
import miscUi from './dictionaries/miscUi.tr';
import reportsUi from './dictionaries/reportsUi.tr';
import threats from './dictionaries/threats.tr';
import assistant from './dictionaries/assistant.tr';
import changes from './dictionaries/changes.tr';
import sensReview from './dictionaries/sensReview.tr';
import masking from './dictionaries/masking.tr';
import entitlements from './dictionaries/entitlements.tr';
import guiPort from './dictionaries/guiPort.tr';
import clusterRerender from './dictionaries/clusterRerender.tr';
import infraUpdate from './dictionaries/infraUpdate.tr';
import archiveMove from './dictionaries/archiveMove.tr';
import slowlogs from './dictionaries/slowlogs.tr';
import investigate from './dictionaries/investigate.tr';
import aichat from './dictionaries/aichat.tr';
import briefing from './dictionaries/briefing.tr';
import asstPage from './dictionaries/asstPage.tr';
import dimModal from './dictionaries/dimModal.tr';
import driftModal from './dictionaries/driftModal.tr';
import diffModal from './dictionaries/diffModal.tr';
import revModal from './dictionaries/revModal.tr';
import healthC from './dictionaries/healthC.tr';
import criteria from './dictionaries/criteria.tr';
import commandCenter from './dictionaries/commandCenter.tr';
import homeX from './dictionaries/homeX.tr';
import restoreUi from './dictionaries/restoreUi.tr';
import guardIngest from './dictionaries/guardIngest.tr';
import policiesUi from './dictionaries/policiesUi.tr';
import sysPol from './dictionaries/sysPol.tr';
import reportsPage from './dictionaries/reportsPage.tr';
import reportDelivery from './dictionaries/reportDelivery.tr';
import reportAlert from './dictionaries/reportAlert.tr';
import i18nExtra from './dictionaries/i18nExtra.tr';
import sidebarX from './dictionaries/sidebarX.tr';
import dataPolicy from './dictionaries/dataPolicy.tr';
import guardWs from './dictionaries/guardWs.tr';
import guardTls from './dictionaries/guardTls.tr';
import licenseX from './dictionaries/licenseX.tr';
import pipeX from './dictionaries/pipeX.tr';
import pipeFlow from './dictionaries/pipeFlow.tr';
import pipeWiz from './dictionaries/pipeWiz.tr';
import assurance from './dictionaries/assurance.tr';
import hubs from './dictionaries/hubs.tr';
import patch from './dictionaries/patch.tr';
import mindmap from './dictionaries/mindmap.tr';
import sessionTimeline from './dictionaries/sessionTimeline.tr';
import benchmark from './dictionaries/benchmark.tr';
import tls from './dictionaries/tls.tr';
import guardHealth from './dictionaries/guardHealth.tr';
import noise from './dictionaries/noise.tr';
import sso from './dictionaries/sso.tr';
import edition from './dictionaries/edition.tr';
import mfa from './dictionaries/mfa.tr';
import lifecycle from './dictionaries/lifecycle.tr';
import values from './dictionaries/values.tr';
import apidocs from './dictionaries/apidocs.tr';
import auditActions from './dictionaries/auditActions.tr';
import ingestAllow from './dictionaries/ingestAllow.tr';
import info from './dictionaries/info.tr';
import directory from './dictionaries/directory.tr';
import dirsrc from './dictionaries/dirsrc.tr';
import aiJob from './dictionaries/aiJob.tr';
import aiJobs from './dictionaries/aiJobs.tr';
import personTickets from './dictionaries/personTickets.tr';
import compliance from './dictionaries/compliance.tr';
import aiHub from './dictionaries/aiHub.tr';
import automation from './dictionaries/automation.tr';
import orch from './dictionaries/orch.tr';
import flows from './dictionaries/flows.tr';
import flowsEngine from './dictionaries/flowsEngine.tr';
import decisions from './dictionaries/decisions.tr';
import aiBuilder from './dictionaries/aiBuilder.tr';

const tr = {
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

export type Dict = typeof tr;
export default tr;
