import { describe, expect, it } from 'vitest';
import { followTop, isFollowing } from './scrollPin';

/** A scroller with a transcript: content coordinates, since jsdom has no layout. */
function pane(opts: {
  scrollTop: number;
  scrollHeight: number;
  clientHeight: number;
  transcriptBottom?: number;
  newestTop?: number;
}) {
  const scroller = document.createElement('div');
  Object.defineProperty(scroller, 'scrollHeight', { value: opts.scrollHeight });
  Object.defineProperty(scroller, 'clientHeight', { value: opts.clientHeight });
  scroller.scrollTop = opts.scrollTop;
  scroller.getBoundingClientRect = () => ({ top: 0 }) as DOMRect;
  const transcript = document.createElement('div');
  const newest = document.createElement('div');
  transcript.append(newest);
  transcript.getBoundingClientRect = () =>
    ({ bottom: (opts.transcriptBottom ?? 0) - opts.scrollTop }) as DOMRect;
  newest.getBoundingClientRect = () => ({ top: (opts.newestTop ?? 0) - opts.scrollTop }) as DOMRect;
  return { scroller, transcript };
}

describe('followTop', () => {
  it('is the very end when nothing follows the transcript', () => {
    const { scroller } = pane({ scrollTop: 0, scrollHeight: 1000, clientHeight: 300 });
    expect(followTop(scroller, null)).toBe(1000);
  });

  it('rests on the newest message, not on the tall card after it', () => {
    const { scroller, transcript } = pane({
      scrollTop: 0,
      scrollHeight: 2000,
      clientHeight: 300,
      transcriptBottom: 1000,
      newestTop: 900
    });
    expect(followTop(scroller, transcript)).toBe(892);
  });

  it('rests on the bottom of a reply taller than the pane', () => {
    const { scroller, transcript } = pane({
      scrollTop: 0,
      scrollHeight: 2000,
      clientHeight: 300,
      transcriptBottom: 1000,
      newestTop: 200
    });
    expect(followTop(scroller, transcript)).toBe(700);
  });

  it('takes the very end when the cards after it are short', () => {
    const { scroller, transcript } = pane({
      scrollTop: 0,
      scrollHeight: 1100,
      clientHeight: 300,
      transcriptBottom: 1000,
      newestTop: 900
    });
    expect(followTop(scroller, transcript)).toBe(800);
  });
});

describe('isFollowing', () => {
  it('holds at the resting place and near it, not for a reader who scrolled up', () => {
    const base = { scrollHeight: 2000, clientHeight: 300, transcriptBottom: 1000, newestTop: 900 };
    const at = pane({ ...base, scrollTop: 892 });
    expect(isFollowing(at.scroller, at.transcript, 60)).toBe(true);
    const up = pane({ ...base, scrollTop: 300 });
    expect(isFollowing(up.scroller, up.transcript, 60)).toBe(false);
  });
});
