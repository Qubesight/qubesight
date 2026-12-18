// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// English singular/plural for "{n} things" texts. A dictionary text keeps its plural form ("{n} rows"); when the number put in front of a
// known noun is exactly 1 the noun is made singular ("1 row"). Turkish needs no change (a noun after a number is singular there).
// A `<key>One` text in the dictionary still wins over this rule (for texts whose verb or article must change too).
// Pure module (no React): the script tests load it directly.

// Plural nouns that follow a number in the EN dictionaries, with their singular. Verbs ("{o} matches", "{id} stays") are not listed, so
// they never change. scripts/plural.test.cjs fails when a dictionary text puts a number before a plural noun missing from this list.
const IRREGULAR: Record<string, string> = {
  activities: 'activity', batches: 'batch', categories: 'category', copies: 'copy', entries: 'entry', people: 'person',
  policies: 'policy', queries: 'query', identities: 'identity', properties: 'property', retries: 'retry', replies: 'reply', deliveries: 'delivery',
  addresses: 'address', branches: 'branch', processes: 'process', statuses: 'status', indexes: 'index', boxes: 'box', searches: 'search',
};
const REGULAR = new Set([
  'actions', 'accounts', 'applications', 'agents', 'alerts', 'archives', 'attempts', 'blocks', 'bytes', 'calls', 'candidates', 'characters', 'checks',
  'collectors', 'columns', 'components', 'connections', 'controls', 'cores', 'databases', 'days', 'decisions', 'dirs', 'drills', 'errors',
  'events', 'exceptions', 'executions', 'fields', 'files', 'filters', 'findings', 'groups', 'hours', 'instances', 'integrations',
  'interventions', 'joins', 'lines', 'lockouts', 'mails', 'mappings', 'members', 'migrations', 'minutes', 'models', 'nodes', 'objects',
  'packets', 'pairs', 'partitions', 'passwords', 'patterns', 'placeholders', 'proposals', 'questions', 'readers', 'recipients', 'records',
  'releases', 'reports', 'results', 'rows', 'rules', 'runs', 'samples', 'servers', 'sessions', 'shapes', 'signals', 'sources', 'statements',
  'steps', 'suggestions', 'topics', 'tables', 'tickets', 'times', 'tokens', 'tools', 'values', 'violations', 'years', 'seconds', 'weeks', 'months',
  'users', 'items', 'hosts', 'targets', 'channels', 'jobs', 'changes', 'principals', 'roles', 'privileges', 'clusters', 'messages',
  'notifications', 'keys', 'certificates', 'snapshots', 'backups', 'logins', 'failures', 'warnings', 'logs', 'requests', 'hits', 'problems',
  'tags', 'versions', 'layers', 'passphrases', 'tuples', 'secrets', 'modules', 'operations', 'devices', 'tables', 'sentences', 'markers', 'replicas',
]);

/** Singular of a known English plural noun ("rows" -> "row", "Queries" -> "Query"); null when the word is not a known plural noun. */
export function singularEn(word: string): string | null {
  const lower = word.toLowerCase();
  let one: string | null = null;
  if (IRREGULAR[lower]) one = IRREGULAR[lower];
  else if (REGULAR.has(lower)) one = lower.slice(0, -1);
  if (one === null) return null;
  return word[0] === word[0].toUpperCase() ? one[0].toUpperCase() + one.slice(1) : one;
}

/** True for the number one, as a number or as its plain text ("1"); "1.000" (TR thousands) and "1,5" are not one. */
export const isOne = (v: unknown): boolean => v === 1 || v === '1';

// Words that may stand between the number and its noun ("{n} distinct activities", "{n} enabled alert rules"); a preposition or article
// ends the noun phrase ("{n} of the rows" stays as it is).
const NOT_MODIFIERS = new Set(['of', 'in', 'on', 'at', 'for', 'to', 'from', 'by', 'with', 'the', 'a', 'an', 'and', 'or', 'than', 'per', 'out', 'into', 'over']);
// Verb right after the noun that follows the number in agreement ("1 item needs", "1 rule has").
const VERB_ONE: Record<string, string> = { are: 'is', were: 'was', have: 'has', need: 'needs' };

/**
 * Replaces each "{param} [modifiers] <plural noun>" of an EN template whose param is exactly 1 with the singular noun (and a following
 * are/were/have/need with its singular form); called before the parameters are filled in. Other languages are returned unchanged.
 */
export function pluralizeTemplate(locale: string, template: string, params?: Record<string, string | number>): string {
  if (locale !== 'en' || !params) return template;
  return template.replace(/\{(\w+)\}((?:\s+[A-Za-z][A-Za-z-]*){1,4})(\s+[a-z]+)?/g, (all, name: string, words: string, after = '') => {
    if (!isOne(params[name])) return all;
    const parts = words.split(/(\s+)/).filter((x) => x !== '');
    // parts: [gap, word, gap, word, ...]; the noun is the first known plural noun, every word before it must be a modifier.
    for (let i = 1; i < parts.length; i += 2) {
      const w = parts[i];
      const one = singularEn(w);
      if (one) {
        parts[i] = one;
        let tail = after;
        if (i + 2 < parts.length) {
          if (VERB_ONE[parts[i + 2]]) parts[i + 2] = VERB_ONE[parts[i + 2]];
        } else if (after && VERB_ONE[after.trim()]) tail = after.replace(after.trim(), VERB_ONE[after.trim()]);
        return `{${name}}${parts.join('')}${tail}`;
      }
      if (NOT_MODIFIERS.has(w.toLowerCase()) || !(/^[a-z][a-z-]*$/.test(w) || /^[A-Z]{2,}$/.test(w))) return all;
    }
    return all;
  });
}

/** The English plural nouns this module knows (for the dictionary test). */
export const knownPluralNouns = (): string[] => [...Object.keys(IRREGULAR), ...REGULAR];
