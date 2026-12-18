// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// miscUi - English fragment (AppShell, CapabilityRouteGuard, Toast, DataTable). Key-parallel with miscUi.tr.ts.
const miscUi = {
  miscUi: {
    appShell: {
      verifyingSession: 'Verifying session status...',
    },
    capGuard: {
      errorTitle: 'Could not load module information',
      errorFallback: 'Module information is missing, so this page was not opened.',
      bannerFallback: 'The module information service gave no valid answer.',
      limitedHint: 'Module tabs are hidden; update and licence stay open.',
      patchLink: 'Update screen',
      retry: 'Retry',
      disabledTitle: 'This module is unavailable',
      disabledMessage: 'This module is off in this installation; direct links are blocked.',
      enterpriseMessage: 'This page needs the Enterprise edition. Enter the licence key in Settings > License.',
      licenseLink: 'License',
      homeLink: 'Home',
    },
    notFound: {
      title: 'Page not found',
      message: 'This address does not exist or has moved.',
    },
    pageError: {
      title: 'Something went wrong',
      message: 'This page could not be displayed. Try again; if it keeps happening, go back to Home.',
    },
    toast: {
      close: 'Close',
    },
    confirmModal: {
      confirm: 'Confirm',
      cancel: 'Cancel',
      ok: 'OK',
      typeToConfirm: 'Type {text} to confirm',
    },
    dataTable: {
      noRecords: 'No records',
      selectAll: 'Select all',
      selectRow: 'Select row',
      prevPage: 'Previous page',
      nextPage: 'Next page',
      group: 'Group',
      actions: 'Actions',
      expandGroup: 'Show {n} more',
      collapseGroup: 'Hide {n} more',
      groupCount: '×{n}',
    },
    tabs: {
      more: 'More',
    },
    rowActions: {
      more: 'More actions',
    },
    toolbar: {
      search: 'Search',
    },
    flow: {
      controls: 'Map controls',
      zoomIn: 'Zoom in',
      zoomOut: 'Zoom out',
      fitView: 'Fit to view',
      interactive: 'Toggle interactivity',
      minimap: 'Mini map',
    },
  },
};

export default miscUi;
