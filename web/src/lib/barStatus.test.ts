import { describe, expect, it } from 'vitest';
import { barStatusTone, threadWords } from './barStatus';

describe('threadWords', () => {
  it('never calls a failed or unconfirmed last message ready', () => {
    expect(threadWords('ready')).toBe('ready');
    expect(threadWords('idle')).toBe('idle');
    expect(threadWords('working')).toBe('working');
    expect(threadWords('failed')).toBe('last message failed');
    expect(threadWords('unconfirmed')).toBe('last message unconfirmed');
    expect(threadWords('unreachable')).toBe('unreachable');
  });
});

describe('barStatusTone', () => {
  it('speaks the sidebar’s status language: the owner’s turn, working, failed, or at rest', () => {
    expect(barStatusTone('last message unconfirmed')).toBe('attention');
    expect(barStatusTone('working')).toBe('active');
    expect(barStatusTone('last message failed')).toBe('bad');
    expect(barStatusTone('unreachable')).toBe('bad');
    for (const rest of ['ready', 'idle'] as const) {
      expect(barStatusTone(rest)).toBe('muted');
    }
  });
});
