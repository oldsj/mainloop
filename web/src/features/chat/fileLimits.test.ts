import { describe, expect, it } from 'vitest';
import { fileMediaType, formatBytes, MAX_FILE_BYTES, saveFile } from './fileLimits';

describe('fileMediaType', () => {
  it('takes the browser type when the chat accepts it', () => {
    expect(fileMediaType({ name: 'menu.pdf', type: 'application/pdf' })).toBe('application/pdf');
    expect(fileMediaType({ name: 'notes', type: 'text/markdown' })).toBe('text/markdown');
  });

  it('falls back on the extension when the browser reports no type, or a spreadsheet one', () => {
    expect(fileMediaType({ name: 'sales.csv', type: '' })).toBe('text/csv');
    expect(fileMediaType({ name: 'Sales.CSV', type: 'application/vnd.ms-excel' })).toBe('text/csv');
    expect(fileMediaType({ name: 'README.md', type: '' })).toBe('text/markdown');
    expect(fileMediaType({ name: 'data.json', type: '' })).toBe('application/json');
    expect(fileMediaType({ name: 'run.log', type: '' })).toBe('text/plain');
  });

  it('refuses what the chat does not take', () => {
    expect(fileMediaType({ name: 'run.sh', type: 'application/x-sh' })).toBeNull();
    expect(fileMediaType({ name: 'photo.png', type: 'image/png' })).toBeNull();
    expect(fileMediaType({ name: 'noextension', type: '' })).toBeNull();
  });
});

describe('formatBytes', () => {
  it('reads as bytes, kilobytes and megabytes', () => {
    expect(formatBytes(12)).toBe('12 B');
    expect(formatBytes(2048)).toBe('2 KB');
    expect(formatBytes(MAX_FILE_BYTES)).toBe('10.0 MB');
  });
});

describe('saveFile', () => {
  it('saves the decoded bytes under the file name', async () => {
    let blob: Blob | undefined;
    URL.createObjectURL = (b: Blob | MediaSource) => {
      blob = b as Blob;
      return 'blob:fictional';
    };
    URL.revokeObjectURL = () => undefined;
    let downloaded = '';
    const click = HTMLAnchorElement.prototype.click;
    HTMLAnchorElement.prototype.click = function (this: HTMLAnchorElement) {
      downloaded = this.download;
    };
    try {
      saveFile({ name: 'sales.csv', media_type: 'text/csv', data: btoa('item,units\nrye,25\n') });
    } finally {
      HTMLAnchorElement.prototype.click = click;
    }
    expect(downloaded).toBe('sales.csv');
    expect(blob?.type).toBe('text/csv');
    expect(await blob?.text()).toBe('item,units\nrye,25\n');
  });
});
