import type { Entry } from './store';

type Tool = Extract<Entry, { t: 'tool' }>;
type Diff = Extract<Entry, { t: 'diff' }>;

/** One thing the log draws: an entry as it is, or a turn's tool calls folded into one line. */
export type ToolGroupEntries = (Tool | Diff)[];

export type LogItem =
  | { t: 'entry'; entry: Entry }
  /** `id` is the first entry's: stable while the group grows. */
  | { t: 'tools'; id: number; entries: ToolGroupEntries };

/**
 * Folds each turn's tool calls (and the edits they made) into one group, placed where the turn's
 * first tool call is, so the log reads question, one quiet tool line, answer. A turn runs from one
 * user message or system line to the next; a permission prompt is not folded, because the owner has
 * to answer it where it is.
 */
export function logItems(entries: readonly Entry[]): LogItem[] {
  const out: LogItem[] = [];
  // The open group of the current turn, which later tool calls of the same turn join.
  let group: Extract<LogItem, { t: 'tools' }> | null = null;
  for (const entry of entries) {
    if (entry.t === 'tool' || entry.t === 'diff') {
      if (group) {
        group.entries.push(entry);
      } else {
        group = { t: 'tools', id: entry.id, entries: [entry] };
        out.push(group);
      }
      continue;
    }
    if (entry.t === 'user' || entry.t === 'sys') group = null;
    out.push({ t: 'entry', entry });
  }
  return out;
}

export interface ToolCounts {
  calls: number;
  failed: number;
  running: number;
}

/** The numbers on a group's line. Edits are shown with the call that made them, not counted twice. */
export function toolCounts(entries: Readonly<ToolGroupEntries>): ToolCounts {
  const counts: ToolCounts = { calls: 0, failed: 0, running: 0 };
  for (const e of entries) {
    if (e.t !== 'tool') continue;
    counts.calls += 1;
    if (e.status === 'err') counts.failed += 1;
    if (e.status === 'run') counts.running += 1;
  }
  return counts;
}
