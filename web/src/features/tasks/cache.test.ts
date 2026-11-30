import { describe, expect, it } from 'vitest';
import { attempt, projection, view } from '@/test/fixtures/tasks';
import {
  hasAvailableAction,
  isTaskView,
  mergeTaskCache,
  mergeTaskListCache,
  readableTaskRows,
  tasksNeedingOwner,
  unreadableTaskCount
} from './cache';

describe('isTaskView', () => {
  it('accepts a complete view', () => {
    expect(isTaskView(view())).toBe(true);
  });

  it.each([
    ['null', null],
    ['an array', []],
    ['no task', { attempts: [] }],
    ['a task without an id', { task: { ...view().task, id: undefined } }],
    ['a task with a numeric title', { task: { ...view().task, title: 7 } }],
    ['a task whose version is a string', { task: { ...view().task, version: '3' } }],
    ['a task without created_at', { task: { ...view().task, created_at: undefined } }],
    ['attempts that are not a list', { ...view(), attempts: {} }],
    ['a projection that is a string', { ...view(), projection: 'observed' }],
    ['actions that are null', { ...view(), actions: null }]
  ])('rejects %s', (_label, value) => {
    expect(isTaskView(value)).toBe(false);
  });
});

describe('mergeTaskCache', () => {
  it('takes the first view when none is held', () => {
    const next = view({ version: 4 });
    expect(mergeTaskCache(undefined, next)).toMatchObject({ task: { version: 4 } });
  });

  it('keeps the held view when a late read is older', () => {
    const held = view({ version: 5, title: 'Newer' });
    const late = view({ version: 4, title: 'Older' });
    expect(mergeTaskCache(held, late)).toBe(held);
  });

  it('takes a newer view', () => {
    const held = view({ version: 5, title: 'Old title' });
    const next = view({ version: 6, title: 'New title' });
    expect(mergeTaskCache(held, next)).toMatchObject({ task: { version: 6, title: 'New title' } });
  });

  it('keeps the held reference when an equal view arrives', () => {
    const held = view({ version: 5 });
    const same = view({ version: 5 });
    expect(mergeTaskCache(held, same)).toBe(held);
  });

  it('passes a malformed payload through when no view is held, so the page can report it', () => {
    const broken = { task: { id: 'task-1' } };
    expect(mergeTaskCache(undefined, broken)).toBe(broken);
  });

  it('keeps a valid held view when the next payload is malformed', () => {
    const held = view({ version: 5 });
    expect(mergeTaskCache(held, { task: { id: 'task-1' } })).toBe(held);
    expect(mergeTaskCache(held, { task: null })).toBe(held);
  });

  it('drops a malformed attempt and keeps the rest of the task', () => {
    const malformed = { ...view(), attempts: [null, attempt({ id: 'a2' })] };
    const merged = mergeTaskCache(undefined, malformed);
    expect(merged).toMatchObject({ attempts: [{ id: 'a2' }] });
  });
});

describe('mergeTaskListCache', () => {
  it('takes the rows of a fresh list', () => {
    const rows = [view({ id: 'a' }), view({ id: 'b' })];
    expect(mergeTaskListCache(undefined, rows)).toEqual(rows);
  });

  it('takes membership from the latest read, so a task that left the list leaves it', () => {
    const held = [view({ id: 'a' }), view({ id: 'b' })];
    const next = [view({ id: 'a' })];
    const merged = mergeTaskListCache(held, next) as unknown[];
    expect(merged).toHaveLength(1);
    expect(merged[0]).toMatchObject({ task: { id: 'a' } });
  });

  it('keeps a held row that is newer than the row just read', () => {
    const heldRow = view({ id: 'a', version: 7 });
    const merged = mergeTaskListCache([heldRow], [view({ id: 'a', version: 6 })]) as unknown[];
    expect(merged[0]).toBe(heldRow);
  });

  it('keeps invalid rows in the cache, so the list can count them, without failing the list', () => {
    const merged = mergeTaskListCache(undefined, [
      view({ id: 'a' }),
      { task: { id: 'broken' } },
      null
    ]) as unknown[];
    expect(merged).toHaveLength(3);
    expect(readableTaskRows(merged)).toEqual([merged[0]]);
    expect(unreadableTaskCount(merged)).toBe(2);
  });

  it('counts a malformed row that arrives for a held task, rather than showing the old row', () => {
    const heldRow = view({ id: 'a', version: 3 });
    const malformed = { task: { id: 'a' } };
    const merged = mergeTaskListCache([heldRow], [malformed]) as unknown[];
    expect(merged).toEqual([malformed]);
    expect(readableTaskRows(merged)).toEqual([]);
    expect(unreadableTaskCount(merged)).toBe(1);
  });

  it('keeps the previous list reference when nothing changed', () => {
    const held = [view({ id: 'a', version: 2 })];
    expect(mergeTaskListCache(held, [view({ id: 'a', version: 2 })])).toBe(held);
  });

  it('passes a non-list payload through', () => {
    const body = { detail: 'unexpected' };
    expect(mergeTaskListCache([], body)).toBe(body);
  });
});

describe('tasksNeedingOwner', () => {
  it('includes a task with a pending approval', () => {
    const waiting = view(
      { id: 'approve' },
      {
        projection: projection({ pending_approval_ids: ['approval-1'] })
      }
    );
    expect(tasksNeedingOwner([waiting]).map((v) => v.task.id)).toEqual(['approve']);
  });

  it('includes a task whose reason needs an owner decision', () => {
    const decide = view({ id: 'decide', reason: 'owner_decision' });
    expect(tasksNeedingOwner([decide]).map((v) => v.task.id)).toEqual(['decide']);
  });

  it('excludes a task that is simply running', () => {
    const running = view({ id: 'running', reason: null }, { attempts: [attempt()] });
    expect(tasksNeedingOwner([running])).toEqual([]);
  });

  it('includes a waiting/publication task whose PR is open with green CI', () => {
    const stalled = view(
      { id: 'stalled', status: 'waiting', reason: 'publication' },
      { projection: projection({ pr_state: 'open', ci_state: 'success' }) }
    );
    expect(tasksNeedingOwner([stalled]).map((v) => v.task.id)).toEqual(['stalled']);
  });

  it('excludes a waiting/publication task whose CI has not gone green yet', () => {
    const pending = view(
      { id: 'pending', status: 'waiting', reason: 'publication' },
      { projection: projection({ pr_state: 'open', ci_state: 'pending' }) }
    );
    expect(tasksNeedingOwner([pending])).toEqual([]);
  });

  it('excludes a waiting/publication task whose PR already merged', () => {
    const merged = view(
      { id: 'merged', status: 'waiting', reason: 'publication' },
      { projection: projection({ pr_state: 'merged', ci_state: 'success' }) }
    );
    expect(tasksNeedingOwner([merged])).toEqual([]);
  });

  it('includes a waiting/publication task whose PR was closed without merging', () => {
    // The superseded-PR case: nothing will ever merge it, so only the owner can end the task.
    const closed = view(
      { id: 'closed', status: 'waiting', reason: 'publication' },
      { projection: projection({ pr_state: 'closed', pr_number: 228 }) }
    );
    expect(tasksNeedingOwner([closed]).map((v) => v.task.id)).toEqual(['closed']);
  });

  it('excludes a closed PR on a task that is not waiting on publication', () => {
    const done = view(
      { id: 'done', status: 'completed', reason: null },
      { projection: projection({ pr_state: 'closed' }) }
    );
    expect(tasksNeedingOwner([done])).toEqual([]);
  });

  it('excludes an open, green PR on a task that is not waiting on publication', () => {
    const running = view(
      { id: 'running', status: 'running', reason: null },
      { projection: projection({ pr_state: 'open', ci_state: 'success' }) }
    );
    expect(tasksNeedingOwner([running])).toEqual([]);
  });
});

describe('hasAvailableAction', () => {
  it('is true by default, since the fixture offers reassign and cancel', () => {
    expect(hasAvailableAction(view())).toBe(true);
  });

  it('is false once every action is refused', () => {
    const stuck = view(
      {},
      {
        actions: {
          retry: { available: false, reason: 'handoff_unavailable' },
          reassign: { available: false, reason: 'handoff_unavailable' },
          cancel: { available: false, reason: 'cancel_unavailable' }
        }
      }
    );
    expect(hasAvailableAction(stuck)).toBe(false);
  });

  it('is true when only one action is available', () => {
    const resumable = view({}, { actions: { cancel: { available: true, reason: null } } });
    expect(hasAvailableAction(resumable)).toBe(true);
  });

  it('is false with no actions reported at all', () => {
    expect(hasAvailableAction(view({}, { actions: {} }))).toBe(false);
  });
});
