// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// sidebarX - English fragment. Side menu (src/components/Sidebar.tsx) control strings: pin, capability loading state, help menu,
// account row. Menu groups and page names live in hubs.en.ts (hubs.groups/hubs.nav) and assurance.nav.*.

const sidebarX = {
  sidebarX: {


    brand: {
      homeTitle: 'QubeSight home',
    },

    pin: {
      on: 'Pin menu open',
      off: 'Unpin menu',
    },

    collapse: {
      open: 'Expand menu',
      close: 'Collapse menu',
    },

    // Phone / small tablet (< lg): the sidebar becomes an off-canvas drawer opened from the top bar.
    mobile: {
      open: 'Open menu',
      close: 'Close menu',
      navLabel: 'Main navigation',
    },

    caps: {
      loadingTitle: 'Loading module menus',
      loading: 'Loading module menus…',
      errorTitle: 'Failed to load module menus',
      errorRetryAria: 'Reload module menus',
      error: 'Failed to load module menus.',
      staleError: 'Module status could not be refreshed; showing the last known state.',
    },


    user: {
      defaultRole: 'User',
      account: 'My account',
      accountOf: 'My account: {name}',
      logout: 'Log out',
    },

    theme: {
      toLight: 'Switch to Light Theme',
      toDark: 'Switch to Dark Theme',
      toggleAria: 'Toggle theme',
      light: 'Light',
      dark: 'Dark',
    },

    appearance: {
      title: 'Appearance',
      info: 'Language and theme are personal preferences, saved for your account in this browser. Changing them here or under My account is the same setting.',
      language: 'Language',
      theme: 'Theme',
      textSize: 'Text size',
      textNormal: 'Normal',
      textLarge: 'Large',
      menu: 'Language and appearance',
    },
    header: {
      alerts: '{n} open alerts',
      alertsHigh: '{n} critical or high',
      alertsMedium: '{n} medium',
    },

    dock: {
      api: 'API',
      docs: 'Docs',
      apiFull: 'API docs',
      docsFull: 'Documentation',
      help: 'Help',
    },

  },
};

export default sidebarX;
