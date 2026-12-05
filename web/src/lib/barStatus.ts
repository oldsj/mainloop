/** The one status a session's row shows, from the thread's delivery ledger and reachability. */
import type { ThreadStatus } from './delivery';
import type { Tone } from './taskState';

export type BarStatus =
  | 'unreachable'
  | 'working'
  | 'ready'
  | 'idle'
  | 'last message failed'
  | 'last message unconfirmed';

/** The words for a thread status. A failed or unconfirmed last delivery is never called ready. */
export function threadWords(status: ThreadStatus): BarStatus {
  if (status === 'failed') return 'last message failed';
  if (status === 'unconfirmed') return 'last message unconfirmed';
  return status;
}

/**
 * The status's place in the status language, so its icon is the sidebar's: an unconfirmed message
 * is the owner's turn; a turn running is working; the backend unreachable or the last message
 * failed is a failure; everything else is at rest.
 */
const TONE: Record<BarStatus, Tone> = {
  'last message unconfirmed': 'attention',
  working: 'active',
  unreachable: 'bad',
  'last message failed': 'bad',
  ready: 'muted',
  idle: 'muted'
};

export function barStatusTone(status: BarStatus): Tone {
  return TONE[status];
}
