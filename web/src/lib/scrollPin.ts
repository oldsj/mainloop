/** A margin kept above the newest message when it is shown from its top. */
const TOP_GAP_PX = 8;
/** Within this of the very end (the pane's own padding), the end is where it rests. */
const NEAR_END_PX = 24;

/**
 * Where a thread's scroller rests to follow the conversation. With nothing after the transcript it is
 * the very end. With request cards after it, the end would be the cards' end, and a tall card pushes
 * the newest message out of view: so the rest is the newest message's top when it fits the pane, or
 * its bottom when it does not (a long reply being written), never further than the very end.
 *
 * `transcript` is the element holding the messages, whose last child is the newest one. Pass null
 * when nothing follows it.
 */
export function followTop(scroller: HTMLElement, transcript: HTMLElement | null): number {
  const last = transcript?.lastElementChild;
  // No browser clamps this: with nothing to keep in view, asking for the scroll height is the end.
  if (!transcript || !last) return scroller.scrollHeight;
  const end = Math.max(0, scroller.scrollHeight - scroller.clientHeight);
  const origin = scroller.getBoundingClientRect().top - scroller.scrollTop;
  const bottom = transcript.getBoundingClientRect().bottom - origin;
  const top = last.getBoundingClientRect().top - origin;
  const rest = Math.max(bottom - scroller.clientHeight, top - TOP_GAP_PX);
  return end - rest <= NEAR_END_PX ? end : Math.max(0, rest);
}

/** Whether the reader is at, or within `slack` of, the resting position `followTop` names. */
export function isFollowing(
  scroller: HTMLElement,
  transcript: HTMLElement | null,
  slack: number
): boolean {
  const end = scroller.scrollHeight - scroller.clientHeight;
  return (
    end - scroller.scrollTop <= slack ||
    scroller.scrollTop >= followTop(scroller, transcript) - slack
  );
}
