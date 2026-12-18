// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

const fs = require('node:fs');
const path = require('node:path');

function browserCandidates() {
  const candidates = [
    process.env.BROWSER_EXECUTABLE_PATH,
    process.env.PUPPETEER_EXECUTABLE_PATH,
    '/Applications/Brave Browser.app/Contents/MacOS/Brave Browser',
    '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
    '/Applications/Chromium.app/Contents/MacOS/Chromium',
    '/usr/bin/google-chrome',
    '/usr/bin/google-chrome-stable',
    '/usr/bin/chromium',
    '/usr/bin/chromium-browser',
    '/snap/bin/chromium',
  ];

  // CI and developer machines often expose Chromium through PATH rather
  // than one of the platform-specific installation paths above.
  for (const directory of String(process.env.PATH || '').split(path.delimiter).filter(Boolean)) {
    for (const executable of ['brave-browser', 'google-chrome', 'google-chrome-stable', 'chromium', 'chromium-browser']) {
      candidates.push(path.join(directory, executable));
    }
  }

  if (process.env.PROGRAMFILES) {
    candidates.push(
      path.join(process.env.PROGRAMFILES, 'Google', 'Chrome', 'Application', 'chrome.exe'),
      path.join(process.env.PROGRAMFILES, 'BraveSoftware', 'Brave-Browser', 'Application', 'brave.exe'),
    );
  }

  return [...new Set(candidates.filter(Boolean))];
}

function resolveBrowserPath() {
  const candidates = browserCandidates();
  const executablePath = candidates.find((candidate) => {
    try {
      if (!fs.statSync(candidate).isFile()) return false;
      fs.accessSync(candidate, fs.constants.X_OK);
      return true;
    } catch (_) {
      return false;
    }
  });
  if (!executablePath) {
    throw new Error(
      `No Chromium/Chrome/Brave executable found. Set BROWSER_EXECUTABLE_PATH; checked: ${candidates.join(', ')}`,
    );
  }
  return executablePath;
}

module.exports = { browserCandidates, resolveBrowserPath };
