#!/usr/bin/env node

// Run go test through the JSON event stream and make mandatory FAIL=0/SKIP=0
// explicit. A successful package exit alone is not sufficient: a skipped test
// or an unexpectedly small test set is a failed acceptance condition for the
// monorepo test target.
const { spawnSync } = require('node:child_process');

const args = process.argv.slice(2);
if (args.length === 0) {
  console.error('Usage: strict-go-test.cjs [go test arguments]');
  process.exit(2);
}

const expectedPassRaw = process.env.STRICT_GO_TEST_EXPECTED_PASS;
let expectedPass = null;
if (expectedPassRaw !== undefined && expectedPassRaw !== '') {
  expectedPass = Number(expectedPassRaw);
  if (!Number.isInteger(expectedPass) || expectedPass < 0) {
    console.error(`STRICT_GO_TEST_EXPECTED_PASS must be a non-negative integer, got ${JSON.stringify(expectedPassRaw)}`);
    process.exit(2);
  }
}

const result = spawnSync(process.env.GO_BIN || 'go', ['test', '-json', ...args], {
  encoding: 'utf8',
  maxBuffer: 64 * 1024 * 1024,
});

if (result.stdout) process.stdout.write(result.stdout);
if (result.stderr) process.stderr.write(result.stderr);

const states = new Map();
const failedPackages = new Set();
for (const line of (result.stdout || '').split('\n')) {
  if (!line.trim()) continue;
  let event;
  try {
    event = JSON.parse(line);
  } catch {
    continue;
  }
  if (!event.Action) continue;
  if (event.Test) {
    const key = `${event.Package || ''}\0${event.Test}`;
    if (event.Action === 'pass' || event.Action === 'fail' || event.Action === 'skip') {
      states.set(key, event.Action);
    }
  } else if (event.Action === 'fail' && event.Package) {
    failedPackages.add(event.Package);
  }
}

const passed = [...states.values()].filter((state) => state === 'pass').length;
const failed = [...states.values()].filter((state) => state === 'fail').length + failedPackages.size;
const skipped = [...states.values()].filter((state) => state === 'skip').length;
const exitCode = result.status == null ? 1 : result.status;
const passCountOK = expectedPass === null || passed === expectedPass;
const passExpectation = expectedPass === null ? '' : ` expected PASS=${expectedPass}`;
console.error(`[strict-go-test] PASS=${passed} FAIL=${failed} SKIP=${skipped} exit=${exitCode}${passExpectation} (FAIL=0, SKIP=0${expectedPass === null ? '' : ', exact PASS enforced'})`);

if (exitCode !== 0 || failed !== 0 || skipped !== 0 || !passCountOK) process.exit(1);
