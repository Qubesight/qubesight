// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// reportsPage - English fragment. UI strings of the Report Query Console page
// (src/app/reports/page.tsx). Guardium column terms and backend-bound values
// (operator values, the custom-reports category, 'X - Copy' report names) are
// intentionally kept literal.

const reportsPage = {
  reportsPage: {
    pageInfo: 'Run, filter and save reports on database activity; send them by e-mail on a schedule.',
    loginAttempt: { failed: 'failed', success: 'successful', all: 'all sessions' },
    templates: {
      customDesc: 'User-defined custom report ({n} selected columns).',
    },

    sidebar: {
      groupMine: 'My reports',
      groupGeneral: 'Basic reports',
      collapse: 'Collapse the report list',
      expand: 'Open the report list',
      pin: 'Keep the list open (do not collapse when a report is chosen)',
      unpin: 'The list stays open: collapse it when a report is chosen',
      switch: 'Switch report',
      switchSearch: 'Search reports',
      scheduled: 'This report has a scheduled delivery',
      title: 'Reports',
      newReportTitle: 'Create a new report',
      new: 'New',
      searchPlaceholder: 'Search reports...',
      options: 'Options',
      noMatch: 'No matching report found.',
      resizeHint: 'Drag to adjust the width',
      restoreBuiltins: 'Restore built-in templates',
      restoreBuiltinsTip: 'Brings back deleted built-in report templates; your edited and custom templates are not touched',
      restoredNotice: '{n} built-in templates restored.',
      restoredNone: 'No built-in templates are missing.',
      restoreFailed: 'Built-in templates could not be restored',
    },

    catalog: {
      show: 'Show',
      all: 'All',
      builtin: 'Built-in',
      allCategories: 'All categories',
      colName: 'Report',
      colCategory: 'Category',
      colDescription: 'Description',
      colDelivery: 'Delivery',
      colAlerts: 'Alerts',
      scheduled: 'Scheduled',
      open: 'Open',
      count: '{n} reports',
      newReport: 'New report',
      actionsFor: 'Actions for {name}',
    },

    source: {
      live: 'Live data',
      liveShort: 'Live',
      searching: 'Showing live data · searching the archive…',
      searchingShort: 'Searching archive…',
      split: 'Live: {live} days · Archive: {archive} days',
      splitShort: 'Live {live} · Archive {archive}',
      hint: 'Part of the range is not complete in ClickHouse, so it was read from the archive; archive reads are slower.',
      hintFrom: 'Live data is complete from {date}.',
      emptyNone: 'No match in live data or the archive.',
    },

    archiveDown: {
      text: 'The archive is unreachable ({place}): {n} days could not be read. Results from live data are shown.',
      hint: 'Reason: {reason}. Node that answered this request: {node}. Since: {since}. The archive days are missing from this result; the report runs in full again when the store is reachable.',
      reason: {
        timeout: 'no answer (timeout)',
        refused: 'connection refused (port closed)',
        dns: 'the store name does not resolve',
        tls: 'the certificate could not be verified',
        http: 'the store returned an error',
        other: 'unknown error',
      },
    },

    kpi: {
      duration: 'Took {d}',
      cold: 'Cold storage',
    },

    customDate: {
      title: 'Custom Time Range',
    },


    bar: {
      save: 'Save',
      back: 'All reports',
      more: 'More actions',
      unsavedShort: 'Unsaved',
      openTickets: 'Open person tickets',
      noChanges: 'No changes to save',
      moreSave: 'More save options',
      schedule: 'Schedule',
      scheduleTitle: 'E-mail this report with these filters on a schedule',
      unsaved: 'Unsaved changes',
      noDescription: 'No description',
      saveChangesDesc: 'Updates “{name}” with the current filters, search, time range and sort',
      saveAsNew: 'Save as a new report…',
      saveAsNewDesc: 'Names the current view and saves it as a separate report',
      searchPlaceholder: 'Search: SQL, user, object, IP, session id…',
      searchAs: {
        session: 'Session ID',
        log_id: 'Record ID',
        ip: 'IP address',
        user: 'DB user',
        hint: 'Searched as {kind} (exact match). To search the SQL text instead, put it in quotes or start with text:',
      },
      searchRules: 'Capital and small letters are the same (İstanbul, istanbul and ISTANBUL find each other). Several words: every word must appear, in any order. Words in double quotes are an exact phrase: "drop table".',
      searchLabel: 'Search in report',
      clearSearch: 'Clear search',
      timeRange: 'Time range',
      quickFilters: 'Quick filter',
      addFilter: 'Add filter',
      editFilter: 'Edit filter',
      enterValue: 'enter value',
      lastRun: 'Last run {time}',
      zoneHint: 'Times are in the {zone} time zone (Settings).',
      coldSource: 'Read from cold storage (slower)',
      coldSourceTitle: 'Part of this result was read from the archive; the query may be slower.',
    },

    controls: {
      applyAndRun: 'Apply & Run',
      saveAs: 'Save As',
      run: 'Run',
      running: 'Running...',
      stopTitle: 'Cancel the running report query and total count',
      stop: 'Stop',
      runTitle: 'Re-run the report (the time range is re-anchored to the current time)',
    },


    panel: {
      hintDefault: "Default: contains (case-insensitive) · use “equals” for exact",
      hintNumeric: "Numeric field: “at least (≥)”, “less than (<)” or “in range (a..b)”",
      groupBy: 'Count',
      groupByOff: 'Off (rows)',
      sessionsHint: 'One row per session. A session is listed once if its open or close record falls in the selected period (and matches the filters); a session opened before the period and closed inside it is one row with both times. A session that stays open across the whole period without opening or closing in it is not listed. Failed logins are their own rows. Records without a session id cannot be paired and stay their own rows. A session with no close record shows as "Open" with a running duration when the source writes closes. An open and a close record with the same millisecond count the open first; a second close of the same open does not add a row (the session is listed once).',
      groupByTitle: 'Group the rows by the chosen field and count them (event count instead of the time column)',
      groupDims: { user: 'User', object: 'Object (table)', database: 'Database', server: 'Server', client: 'Client IP', program: 'Program', operation: 'Operation' },
      fullSqlTitle: 'Only records with SQL text (applies to the whole query)',
      fullSqlLocked: 'The report already has a "not empty" filter on this column; remove its filter chip to turn it off',
      fullSqlOnly: 'Full SQL only',
      resetAllTitle: 'Reset all filters',
      clear: 'Clear',
    },

    quick: {
      dbUser: 'DB User',
      clientIp: 'Client IP',
      serverIp: 'Server IP',
      sqlVerb: 'SQL Verb',
      object: 'Object',
      database: 'Database',
      program: 'Program',
    },

    op: {
      contains: 'contains',
      eq: 'equals',
      neq: 'not equals',
      ingroup: 'in group',
      notin: 'not in group',
      range: 'in range (a..b)',
      gte: 'at least (≥)',
      lt: 'less than (<)',
      notempty: "not empty",
    },

    filterText: {
      outcomeFailed: "Outcome: failed or with error",
      notEmpty: "{col}: not empty",
      sqlOnly: "Request type: SQL records only",
      notEmptyHint: "records that have a value",
    },

    filterRow: {
      numberPlaceholder: 'number, e.g. 1000',
      eqHint: 'Equals: % is a wildcard — app% = starts with "app", %app = ends with, %app% = contains "app". Without % it matches the whole value exactly, but capital and small letters are the same.',
      opTitle: 'Filter operator',
      groupsLoading: 'Loading groups…',
      groupPlaceholder: 'Select a group…',
      groupTypeFallback: 'group',
      members: '{n} members',
      valuePlaceholderSearch: 'Value · to search within: %app%',
      valuePlaceholder: 'Value',
      removeTitle: 'Remove this filter (the report reruns)',
      exactMatchTitle: 'Equals without % matches exactly. To search within, wrap the value in % signs: {value}',
      exactMatchHint: 'exact match · to search within: %{value}%',
      valueWord: 'value',
    },

    fieldCombobox: {
      inlineTitle: 'Filter field: {field} — click to change',
      searchPlaceholder: 'Search fields (e.g. db user, verb, ip)…',
      matchCount: '{n} fields — click or search, Enter = first match',
      noMatch: 'No field matches "{q}"',
    },


    suggest: {
      placeholder: 'Type a value (e.g. app or %app%)',
      clearValueTitle: 'Clear the value',
      suggestedTitle: 'Suggested Values (Top 10)',
      recordCount: '{n} records',
      scanning: 'Scanning the database...',
      noMatch: 'No matching records found',
      dateRangeHint: 'Suggestions are limited to the selected date range — try widening it',
    },

    canvas: {
      loading: 'Fetching report results... {n}s',
      readyTitle: 'Report ready to run',
      readyHint: 'Use the Run button above to see results.',
    },

    empty: {
      selectTitle: 'Select a report template from the left menu',
      selectDesc: 'or create a new one with "New".',
    },

    usage: {
      title: 'This report is in use',
      alerts: 'Alert: {names}',
      deliveries: 'Delivery: {names}',
      more: '+{n} more',
      hint: 'Edit: the alerts and deliveries use the changed report. Create copy: the original report, its alerts and deliveries stay as they are.',
      edit: 'Edit',
      copy: 'Create copy',
      cancel: 'Cancel',
      copyWord: 'copy',
      nameLocked: 'Name cannot be changed',
      nameLockedHint: 'The report is used by alerts or deliveries, which are linked by name, so its name stays. Create a copy for another name.',
    },

    ctx: {
      edit: 'Edit',
      copy: 'Duplicate',
      delete: 'Delete Report Template',
    },

    inline: {
      savedNotice: 'Report template "{name}" successfully {verb}.',
      verbUpdated: 'updated',
      verbSaved: 'saved',
    },


    autoName: {
      banner: 'Saved to My reports as:',
      nameLabel: 'Report name',
      rename: 'Save name',
      ok: 'OK',
      renamed: 'Report renamed: {name}',
      nameTaken: 'A report named “{name}” already exists. Choose another name.',
      fallback: 'Assistant report – {name}',
      desc: 'Created from the assistant question: {q}',
      failed: 'The report could not be saved to My reports ({msg}); it was opened as a draft, use "Save as new report" to keep it.',
    },

    draft: {
      banner: 'New report draft based on “{name}”. Set the filters, time range and columns, then save it under a new name.',
      cancel: 'Discard',
    },

    newChooser: {
      title: 'Create a new report',
      fromExisting: 'Start from an existing report',
      recommended: 'Recommended',
      fromExistingDesc: 'Pick a report, adjust filters, time range and columns, then save it under a new name.',
      start: 'Start',
      blank: 'Build from scratch by choosing columns',
      blankDesc: 'Advanced: choose the report columns and their order from the column pool.',
      semantic: 'Describe it in plain language',
      semanticDesc: 'Describe the report in a sentence; filters and time range are set for you.',
      semanticDialogBody: 'Type your question and check the understood filters and result. "Open in report" saves it to My reports under the question as name; you can rename it afterwards.',
    },
    saveAs: {
      summaryTitle: 'What will be saved',
      sumFilters: 'Filters',
      sumSearch: 'Search',
      sumRange: 'Time range',
      sumColumns: 'Columns',
      none: 'none',
      customRange: 'Custom range (opens with the last 24 hours)',
      body: 'will be saved as a new report with its current filters ({n}).',
      nameLabel: 'New Report Name',
      namePlaceholder: 'e.g. Full SQL — DB User Group Only',
      descLabel: 'Description (optional)',
      descPlaceholder: 'What is this report for?',
      cancel: 'Cancel',
      saving: 'Saving...',
      saveButton: 'Save as New Report',
    },

    deleteModal: {
      confirmPrefix: 'Are you sure you want to delete the report template ',
      confirmSuffix: '?',
      warning: 'This permanently deletes the report definition and cannot be undone.',
      deleting: 'Deleting...',
      confirmButton: 'Yes, Delete Report',
    },

    msg: {
      backendConnError: 'Backend connection error',
      countFailed: 'Total record count could not be computed.',
      runFailed: 'An error occurred while running the report.',
      searchingMore: '{n} records found; still searching (scanned up to {date})…',
      runCancelled: 'Report execution was cancelled.',
      noRecords: 'No records found for the given time range and filters.',
      saveFiltersFailed: 'Filters could not be saved',
      savedNotice: '"{name}" was saved with its current filters — the report opens with these filters next time.',
      reportSaveFailed: 'Report could not be saved',
      filteredCopyDesc: '{name} — filtered copy',
      newDefSaveFailed: 'New report definition could not be saved: {msg}',
      saveAsSuccess: '"{name}" was created with the current filters and selected.',
      saveAsFailed: 'Save As failed',
      deletedNotice: 'Report template "{name}" deleted.',
      deleteFailed: 'Delete operation failed',
      deleteError: 'Error while deleting the report',
      copySuffix: '(Copy)',
      copyDefaultDesc: 'Copy of a user-defined custom report.',
    },
  },
};

export default reportsPage;
