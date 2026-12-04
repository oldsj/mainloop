import { describe, expect, it } from 'vitest';
import { barStatus, barStatusTone, type LiveStatus } from './barStatus';

describe('barStatus', () => {
  it('uses the thread status alone when there is no live view', () => {
    expect(barStatus('ready', null)).toBe('ready');
    expect(barStatus('idle', null)).toBe('idle');
    expect(barStatus('working', null)).toBe('working');
    expect(barStatus('failed', null)).toBe('last message failed');
    expect(barStatus('unconfirmed', null)).toBe('last message unconfirmed');
    expect(barStatus('unreachable', null)).toBe('unreachable');
  });

  it('puts unreachable above everything the live view says', () => {
    for (const live of ['needs you', 'working', 'ready'] as LiveStatus[])
      expect(barStatus('unreachable', live)).toBe('unreachable');
  });

  it('puts needs you and a running turn above a failed last message', () => {
    expect(barStatus('failed', 'needs you')).toBe('needs you');
    expect(barStatus('failed', 'working')).toBe('working');
    expect(barStatus('unconfirmed', 'starting')).toBe('starting');
  });

  it('never shows a failed or unconfirmed last message as ready or connecting', () => {
    for (const live of ['ready', 'connecting…', 'reconnecting…'] as LiveStatus[]) {
      expect(barStatus('failed', live)).toBe('last message failed');
      expect(barStatus('unconfirmed', live)).toBe('last message unconfirmed');
    }
  });

  it('shows a delivery in flight as working while the live view is not attached', () => {
    expect(barStatus('working', 'reconnecting…')).toBe('working');
    expect(barStatus('working', 'ready')).toBe('working');
  });

  it('says stalled over whatever the runner last reported, as something to act on', () => {
    expect(barStatus(null, 'stalled')).toBe('stalled');
    expect(barStatus('working', 'stalled')).toBe('stalled');
    expect(barStatusTone('stalled')).toBe('attention');
  });

  it('otherwise says what the live channel is doing', () => {
    expect(barStatus('ready', 'ready')).toBe('ready');
    expect(barStatus('ready', 'unavailable')).toBe('unavailable');
    expect(barStatus(null, 'connecting…')).toBe('connecting…');
  });
});

describe('barStatusTone', () => {
  it('speaks the sidebar’s status language: the owner’s turn, working, failed, or at rest', () => {
    expect(barStatusTone('needs you')).toBe('attention');
    expect(barStatusTone('last message unconfirmed')).toBe('attention');
    expect(barStatusTone('working')).toBe('active');
    expect(barStatusTone('last message failed')).toBe('bad');
    expect(barStatusTone('unreachable')).toBe('bad');
    for (const rest of ['ready', 'idle', 'reconnecting…'] as const) {
      expect(barStatusTone(rest)).toBe('muted');
    }
  });
});
