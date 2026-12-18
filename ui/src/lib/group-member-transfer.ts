// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

import { translate } from '@/i18n';

interface GroupTransfer {
  name?: string;
  type?: string;
  application?: string;
  members: string[];
}

const MAX_MEMBERS = 10000;

function normalizeMembers(values: unknown[]): string[] {
  const members: string[] = [];
  const seen = new Set<string>();
  for (const item of values) {
    const raw = typeof item === 'string' ? item : item && typeof item === 'object'
      ? (item as Record<string, unknown>).member ?? (item as Record<string, unknown>).Member ?? (item as Record<string, unknown>).value
      : null;
    if (typeof raw !== 'string') throw new Error(translate('i18nExtra.transfer.membersNotText'));
    const member = raw.trim();
    if (!member || new TextEncoder().encode(member).length > 2048) {
      throw new Error(translate('i18nExtra.transfer.memberInvalid'));
    }
    if (!seen.has(member)) { seen.add(member); members.push(member); }
    if (members.length > MAX_MEMBERS) throw new Error(translate('i18nExtra.transfer.tooMany'));
  }
  if (members.length === 0) throw new Error(translate('i18nExtra.transfer.noMembers'));
  return members;
}

export function parseGroupMembersFile(contents: string, fileName: string): GroupTransfer {
  const trimmed = contents.trim();
  if (fileName.toLowerCase().endsWith('.json') || trimmed.startsWith('{') || trimmed.startsWith('[')) {
    let data: unknown;
    try { data = JSON.parse(contents); } catch { throw new Error(translate('i18nExtra.transfer.invalidJson')); }
    const root = data && typeof data === 'object' && !Array.isArray(data) ? data as Record<string, unknown> : null;
    const group = root?.group && typeof root.group === 'object' && !Array.isArray(root.group)
      ? root.group as Record<string, unknown> : null;
    const raw = Array.isArray(data) ? data : root?.members ?? root?.group_members ?? group?.members;
    if (!Array.isArray(raw)) throw new Error(translate('i18nExtra.transfer.jsonNoList'));
    return {
      name: typeof group?.name === 'string' ? group.name : undefined,
      type: typeof group?.type === 'string' ? group.type : undefined,
      application: typeof group?.application === 'string' ? group.application : undefined,
      members: normalizeMembers(raw),
    };
  }
  if (/<!DOCTYPE|<!ENTITY/i.test(contents)) throw new Error(translate('i18nExtra.transfer.xmlForbidden'));
  const document = new DOMParser().parseFromString(contents, 'application/xml');
  if (document.getElementsByTagName('parsererror').length > 0) throw new Error(translate('i18nExtra.transfer.invalidXml'));
  const root = document.documentElement;
  const values: string[] = [];
  for (const element of Array.from(root.getElementsByTagName('*'))) {
    const tag = element.localName.toLowerCase();
    if (tag !== 'member' && tag !== 'group_member') continue;
    if (tag === 'group_member' && Array.from(element.children).some(child => child.localName.toLowerCase() === 'member')) continue;
    values.push(element.getAttribute('value') ?? element.textContent ?? '');
  }
  return {
    name: root.getAttribute('name') ?? undefined,
    type: root.getAttribute('type') ?? undefined,
    application: root.getAttribute('application') ?? undefined,
    members: normalizeMembers(values),
  };
}

function xmlEscape(value: string): string {
  return value.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;').replace(/'/g, '&apos;');
}

export function downloadGroupMembers(group: GroupTransfer, format: 'json' | 'xml'): void {
  if (group.members.length === 0) throw new Error(translate('i18nExtra.transfer.nothingToExport'));
  const contents = format === 'json'
    ? JSON.stringify({ format: 'qubesight-group-v1', group: {
      name: group.name ?? '', type: group.type ?? '', application: group.application ?? 'Public',
    }, members: group.members }, null, 2)
    : `<?xml version="1.0" encoding="UTF-8"?>\n<group name="${xmlEscape(group.name ?? '')}" type="${xmlEscape(group.type ?? '')}" application="${xmlEscape(group.application ?? 'Public')}">\n  <members>\n${group.members.map(member => `    <member>${xmlEscape(member)}</member>`).join('\n')}\n  </members>\n</group>\n`;
  const safeName = (group.name || 'qubesight-group').replace(/[^a-zA-Z0-9._-]+/g, '_').slice(0, 80);
  const blob = new Blob([contents], { type: format === 'json' ? 'application/json;charset=utf-8' : 'application/xml;charset=utf-8' });
  const url = URL.createObjectURL(blob);
  const link = document.createElement('a');
  link.href = url;
  link.download = `${safeName}.${format}`;
  document.body.appendChild(link);
  link.click();
  link.remove();
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
}
