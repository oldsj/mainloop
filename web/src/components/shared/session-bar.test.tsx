import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { SessionState } from './session-bar';

const spinner = (container: HTMLElement) => container.querySelector('.motion-safe\\:animate-spin');

describe('the session status chip', () => {
  it('turns while a turn is running', () => {
    const { container } = render(<SessionState status="working" testId="state" />);
    expect(screen.getByTestId('state')).toHaveTextContent('working');
    expect(spinner(container)).not.toBeNull();
  });
});
