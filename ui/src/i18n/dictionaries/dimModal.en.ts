// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// dimModal - DimensionDetailModal English fragment (key-parallel with .tr.ts).
const dimModal = {
  dimModal: {
    users: {
      title: 'Active Database Users',
      subtitle: 'Query Distribution and Activity by User',
      colName: 'DB User Name',
    },
    dbs: {
      title: 'Active Databases',
      subtitle: 'Traffic and Access Statistics by Database',
      colName: 'Database Name (DB Name)',
    },
    sources: {
      title: 'Active Devices and Sources',
      subtitle: 'Collector, CM, Live and Restore Sources',
      colName: 'Device / Source Name',
    },
    clients: {
      title: 'Active Clients (Client IP)',
      subtitle: 'Source Client IP Addresses and Connection Volumes',
      colName: 'Client IP Address',
    },
    metaRange: 'Range',
    metaRecords: 'Records',
    metaVolume: 'Events in window',
    queries: 'events (all types)',
    closeTooltip: 'Close (ESC)',
    searchPlaceholder: 'Search the list by name or type...',
    perPage: 'Per Page:',
    refreshTitle: 'Re-query',
    refresh: 'Refresh',
    errorPrefix: 'Error while fetching data: {msg}',
    retry: 'Retry',
    loading: 'Loading data...',
    emptySearch: 'No records match the search criteria',
    emptyRange: 'No records in this time range',
    clearSearch: 'Clear Search',
    colKind: 'Source Type',
    colQueryVolume: 'Events',
    colShare: 'Distribution Share',
    relatedUser: 'User',
    relatedDb: 'Database',
    relatedUserMany: 'Users',
    relatedDbMany: 'Databases',
    colRelated: 'Related {label}',
    approxLong: 'A range longer than 1 year: counts come from summary tables (about ±0.5%); related counts are not kept for this range.',
    colLastActivity: 'Last Activity',
    colActions: 'Action',
    unknown: 'Unknown',
    system: 'System',
    shareLabel: 'Share:',
    copyName: 'Copy Name',
    pageInfoTotal: 'Total',
    pageInfoOf: 'records, showing',
    pageInfoOfOne: 'record, showing',
    pageInfoRange: '',
    prev: 'Previous',
    next: 'Next',
    pageInfo: 'Page {page} / {total}',
    errorLoadFailed: 'Failed to load data',
    errorConnection: 'An error occurred while connecting to the server',
  },
};

export default dimModal;
