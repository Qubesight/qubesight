// Every yes/no prompt of install.sh accepts both languages' answers whatever language the question was asked in
// (e/evet/y/yes and h/hayır/hayir/n/no, any case). The helpers answer_is_yes / answer_is_no are extracted from install.sh and driven directly;
// a source scan makes sure no prompt went back to a hand-written one-language pattern.
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { describe, it } from 'node:test';
import { REPO } from './helpers.mjs';

const SRC = fs.readFileSync(path.join(REPO, 'install.sh'), 'utf8');
const helpers = SRC.split('\n').filter((l) => /^(answer_norm|answer_is_yes|answer_is_no)\(\)/.test(l)).join('\n');
const verdict = (fn, a) => spawnSync('bash', ['-c', `${helpers}\n${fn} "$1"`, 'x', a], { encoding: 'utf8' }).status === 0;

describe('install.sh yes/no answers', () => {
  it('the three helpers exist', () => assert.equal(helpers.split('\n').length, 3));
  it('yes in both languages, any case', () => {
    for (const a of ['e', 'E', 'evet', 'Evet', 'EVET', 'y', 'Y', 'yes', 'Yes', 'YES', ' yes ']) assert.ok(verdict('answer_is_yes', a), a);
    for (const a of ['', 'h', 'hayır', 'n', 'no', 'ok', 'yess', '1']) assert.ok(!verdict('answer_is_yes', a), a);
  });
  it('no in both languages, any case (including Turkish dotless i and its capital)', () => {
    for (const a of ['h', 'H', 'hayır', 'Hayır', 'HAYIR', 'hayir', 'n', 'N', 'no', 'No', 'NO']) assert.ok(verdict('answer_is_no', a), a);
    for (const a of ['', 'e', 'evet', 'y', 'yes', 'nope', 'x']) assert.ok(!verdict('answer_is_no', a), a);
  });
  it('no prompt keeps a hand-written one-language yes/no pattern', () => {
    const bad = SRC.split('\n').filter((l) => /case "\$(answer|qs_answer)" in (e\||h\|)/.test(l));
    assert.deepEqual(bad, []);
  });
  it('the decline paths use the shared helper', () => {
    // the cold-store confirm (answer_is_no) and the sizing prompt use the helper, not an inline list
    assert.match(SRC, /if answer_is_no "\$answer"; then COLD_YEARS=""/);
    assert.match(SRC, /if answer_is_no "\$answer"; then apply=0; fi/);
  });
});
