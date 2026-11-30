import { describe, expect, it } from 'vitest';
import type { Entry } from './store';
import { logItems, toolCounts } from './turns';

const user = (id: number): Entry => ({ t: 'user', id, text: 'q', queued: false });
const text = (id: number): Entry => ({ t: 'text', id, text: 'a' });
const tool = (id: number, status: 'run' | 'ok' | 'err' = 'ok'): Entry => ({
  t: 'tool',
  id,
  name: 'Bash',
  arg: 'ls',
  out: [],
  status
});
const diff = (id: number): Entry => ({ t: 'diff', id, verb: 'Update', file: 'a', lines: [] });
const shape = (entries: Entry[]) =>
  logItems(entries).map((i) =>
    i.t === 'tools' ? `tools:${i.entries.map((e) => e.id)}` : i.entry.t
  );

describe('logItems', () => {
  it('folds a turn into one group at its first tool call, so the answer follows the question', () => {
    expect(shape([user(1), text(2), tool(3), text(4), tool(5), diff(6), text(7)])).toEqual([
      'user',
      'text',
      'tools:3,5,6',
      'text',
      'text'
    ]);
  });

  it('starts a new group at the next user message or system line', () => {
    const sys: Entry = { t: 'sys', id: 5, text: 'Live' };
    expect(shape([user(1), tool(2), user(3), tool(4), sys, tool(6)])).toEqual([
      'user',
      'tools:2',
      'user',
      'tools:4',
      'sys',
      'tools:6'
    ]);
  });

  it('leaves a permission prompt where it is', () => {
    expect(shape([user(1), tool(2), { t: 'perm', id: 3, permId: 'p' }, tool(4)])).toEqual([
      'user',
      'tools:2,4',
      'perm'
    ]);
  });

  it('keeps the first entry id as the group id while it grows', () => {
    const before = logItems([user(1), tool(2)]);
    const after = logItems([user(1), tool(2), text(3), tool(4)]);
    expect(before[1]).toMatchObject({ t: 'tools', id: 2 });
    expect(after[1]).toMatchObject({ t: 'tools', id: 2 });
  });
});

describe('toolCounts', () => {
  it('counts calls, failures and running calls, and not the edits', () => {
    const group = logItems([tool(1), tool(2, 'err'), tool(3, 'run'), diff(4)])[0];
    expect(group?.t === 'tools' ? toolCounts(group.entries) : null).toEqual({
      calls: 3,
      failed: 1,
      running: 1
    });
  });
});
