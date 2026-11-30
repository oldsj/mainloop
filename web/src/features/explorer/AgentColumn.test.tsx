import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';
import { AgentColumn, type AgentColumnProps } from './AgentColumn';
import { MAINLOOP_SPACE, type AgentColumnModel, type AgentRow, type SpaceRow } from './agents';

const NOW = Date.parse('2026-01-01T12:00:00Z');

const space = (overrides: Partial<SpaceRow> = {}): SpaceRow => ({
  id: 'project-1',
  label: 'widgets',
  title: 'acme/widgets',
  detail: '1 working',
  tone: 'active',
  needs: 1,
  working: 1,
  target: { to: 'project', id: 'project-1' },
  done: [],
  ...overrides
});

const agent = (overrides: Partial<AgentRow> = {}): AgentRow => ({
  id: 'task:a',
  space: 'project-1',
  spaceLabel: 'widgets',
  label: 'Add retry button',
  role: 'worker',
  standing: false,
  detail: 'Running',
  at: '2026-01-01T09:00:00Z',
  tone: 'active',
  problem: false,
  target: { to: 'task', id: 'a' },
  pages: [
    { to: 'task', id: 'a' },
    { to: 'session', id: 'session-a' }
  ],
  ask: 'About task Add retry button (a): ',
  ...overrides
});

const MAIN = agent({
  id: 'main',
  space: MAINLOOP_SPACE,
  spaceLabel: 'main',
  label: 'Mainloop',
  role: 'main',
  detail: 'Working',
  at: undefined,
  target: { to: 'chat' },
  pages: [{ to: 'chat' }],
  ask: undefined
});

const finished = (id: string, label: string, tone: AgentRow['tone']) =>
  agent({
    id: `task:${id}`,
    label,
    tone,
    detail: 'Completed',
    target: { to: 'task', id },
    pages: [{ to: 'task', id }]
  });

const MODEL: AgentColumnModel = {
  spaces: [
    space({
      id: MAINLOOP_SPACE,
      label: 'main',
      title: undefined,
      detail: 'working',
      needs: 0,
      target: { to: 'chat' }
    }),
    space({
      done: [finished('d1', 'Ship the docs', 'ok'), finished('d2', 'Old cleanup', 'muted')]
    })
  ],
  agents: [
    MAIN,
    agent({
      id: 'task:sup',
      label: 'Supervisor',
      role: 'supervisor',
      standing: true,
      detail: '2 working',
      target: { to: 'session', id: 'session-sup' },
      pages: [
        { to: 'task', id: 'sup' },
        { to: 'session', id: 'session-sup' }
      ],
      ask: 'About task Supervisor (sup): '
    }),
    agent(),
    agent({
      id: 'task:b',
      label: 'Fix CI flake',
      detail: 'Failed',
      tone: 'bad',
      target: { to: 'task', id: 'b' },
      pages: [{ to: 'task', id: 'b' }],
      ask: 'About task Fix CI flake (b): '
    }),
    agent({
      id: 'task:u',
      label: 'Pick a region for the cache',
      detail: 'Choose eu or us',
      tone: 'attention',
      target: { to: 'task', id: 'u' },
      pages: [{ to: 'task', id: 'u' }],
      ask: 'About task Pick a region (u): '
    }),
    agent({
      id: 'task:c',
      space: MAINLOOP_SPACE,
      spaceLabel: 'main',
      label: 'Check the logs',
      detail: 'Fix the logs credential',
      tone: 'attention',
      target: { to: 'task', id: 'c' },
      pages: [{ to: 'task', id: 'c' }],
      ask: 'About task Check the logs (c): '
    })
  ],
  main: { needs: 2, working: 1 }
};

function renderColumn(overrides: Partial<AgentColumnProps> = {}) {
  const onOpen = vi.fn();
  const onAsk = vi.fn();
  render(
    <AgentColumn
      model={MODEL}
      page={{ to: 'chat' }}
      space={MAINLOOP_SPACE}
      ready
      failed={false}
      onOpen={onOpen}
      onAsk={onAsk}
      now={NOW}
      {...overrides}
    />
  );
  return { onOpen, onAsk };
}

const agents = () => within(screen.getByRole('group', { name: 'Agents' }));
/** The full rows: each project's supervisor, then the workers that need the owner. */
const rows = () => agents().getAllByTestId('agent-row');
const chips = () => agents().getAllByTestId('worker-chip');

describe('AgentColumn', () => {
  it('pins the main thread at the top, with what it speaks for, in no group', () => {
    renderColumn();

    const main = screen.getByTestId('main-entry');
    expect(main).toHaveAccessibleName('Mainloop, 2 need you, 1 working');
    expect(within(main).getByTestId('main-state')).toHaveTextContent('2 need you· 1 working');
    // On the main chat it is the current page
    expect(main).toHaveAttribute('aria-current', 'page');
    // It is not listed again among the agents
    expect(agents().queryByText('Mainloop')).toBeNull();
  });

  it('groups the agents by project, then No project, each heading with its counts', () => {
    renderColumn();

    expect(
      agents()
        .getAllByTestId('agent-space')
        .map((heading) => heading.textContent)
    ).toEqual(['widgets11', 'No project']);
    const widgets = agents().getByTestId('space-row');
    expect(widgets).toHaveAccessibleName('widgets, 1 needs you, 1 working');
    expect(widgets).toHaveAttribute('title', 'acme/widgets: open the project');
    // The supervisor and the worker that needs the owner are rows; the other workers are chips
    expect(
      within(agents().getByRole('list', { name: /^widgets/ })).getAllByTestId('agent-row')
    ).toHaveLength(2);
    expect(
      within(agents().getByRole('list', { name: 'No project' })).getAllByTestId('agent-row')
    ).toHaveLength(1);
  });

  it('leads a project with its supervisor: name, state, one line, and a badge only if it needs you', () => {
    renderColumn();

    const [supervisor] = rows();
    expect(within(supervisor!).getByText('Supervisor')).toBeInTheDocument();
    expect(within(supervisor!).getByTestId('agent-dot')).toHaveAttribute('data-tone', 'active');
    expect(within(supervisor!).getByTestId('agent-meta')).toHaveTextContent('2 working');
    expect(within(supervisor!).queryByTestId('agent-needs')).toBeNull();
  });

  it('badges a supervisor that needs the owner', () => {
    const model: AgentColumnModel = {
      ...MODEL,
      agents: MODEL.agents.map((row) =>
        row.standing ? { ...row, tone: 'attention', detail: 'Approve the deploy' } : row
      )
    };
    render(
      <AgentColumn
        model={model}
        page={{ to: 'chat' }}
        space={MAINLOOP_SPACE}
        ready
        failed={false}
        onOpen={vi.fn()}
        onAsk={vi.fn()}
        now={NOW}
      />
    );

    expect(within(rows()[0]!).getByTestId('agent-needs')).toHaveTextContent('Needs you');
  });

  it('draws the other workers as chips on one line: a dot and a few words, the full title on hover', () => {
    renderColumn();

    const line = within(agents().getByRole('list', { name: /^widgets/ })).getByTestId(
      'worker-line'
    );
    expect(within(line).getAllByTestId('worker-chip')).toHaveLength(2);
    const [retry, flake] = chips();
    expect(within(retry!).getByTestId('agent-dot')).toHaveAttribute('data-tone', 'active');
    expect(retry).toHaveTextContent('Add retry button');
    expect(retry).toHaveAccessibleName('Add retry button, Working');
    expect(retry).toHaveAttribute('title', 'Add retry button · Working · Running');
    expect(within(flake!).getByTestId('agent-dot')).toHaveAttribute('data-tone', 'bad');
    expect(flake).toHaveAccessibleName('Fix CI flake, Failed');
    // A chip is a button, so a keyboard or a phone reaches it
    expect(retry).toHaveAttribute('type', 'button');
  });

  it('keeps a worker that needs the owner as a row of its own, with its reason', () => {
    renderColumn();

    const needs = rows()[1]!;
    expect(within(needs).getByTestId('agent-dot')).toHaveAttribute('data-tone', 'attention');
    expect(within(needs).getByTestId('agent-meta')).toHaveTextContent(
      'Needs you · Choose eu or us'
    );
    // It is not also a chip
    expect(chips().map((chip) => chip.textContent)).not.toContain('Pick a region for the cache');
  });

  it('gives a row an icon, a title with its age, and one line of state', () => {
    renderColumn();

    const needs = rows()[2]!;
    expect(within(needs).getByTestId('agent-dot')).toHaveAttribute('data-tone', 'attention');
    expect(within(needs).getByText('Check the logs')).toBeInTheDocument();
    expect(within(needs).getByTestId('agent-age')).toHaveTextContent('3h');
    expect(within(needs).getByTestId('agent-meta')).toHaveTextContent(
      'Needs you · Fix the logs credential'
    );
  });

  it('folds the chips past six behind a count that opens the rest', async () => {
    const user = userEvent.setup();
    const many = Array.from({ length: 9 }, (_, i) =>
      agent({
        id: `task:w${i}`,
        label: `Worker number ${i}`,
        target: { to: 'task', id: `w${i}` },
        pages: [{ to: 'task', id: `w${i}` }]
      })
    );
    renderColumn({ model: { ...MODEL, agents: [MAIN, ...many] } });

    expect(chips()).toHaveLength(6);
    const more = screen.getByTestId('worker-more');
    expect(more).toHaveTextContent('+3');
    await user.click(more);
    expect(chips()).toHaveLength(9);
    expect(screen.getByTestId('worker-more')).toHaveTextContent('Fewer');
  });

  it('keeps finished work behind a quiet count, closed until it is asked for', async () => {
    const user = userEvent.setup();
    const { onOpen } = renderColumn();

    const toggle = screen.getByTestId('done-toggle');
    expect(toggle).toHaveTextContent('2 done');
    expect(toggle).toHaveAttribute('aria-expanded', 'false');
    expect(screen.queryByTestId('done-row')).toBeNull();

    await user.click(toggle);
    expect(toggle).toHaveAttribute('aria-expanded', 'true');
    expect(screen.getAllByTestId('done-row').map((row) => row.textContent)).toEqual([
      expect.stringContaining('Ship the docs'),
      expect.stringContaining('Old cleanup')
    ]);
    await user.click(screen.getAllByTestId('done-row')[0]!);
    expect(onOpen).toHaveBeenCalledWith({ to: 'task', id: 'd1' });
  });

  it('has no done line when nothing has finished', () => {
    renderColumn({
      model: { ...MODEL, spaces: MODEL.spaces.map((row) => ({ ...row, done: [] })) }
    });

    expect(screen.queryByTestId('done-toggle')).toBeNull();
  });

  it('marks the agent whose page is showing, and the project it belongs to', () => {
    // Given the owner is on the session of the supervisor
    renderColumn({ page: { to: 'session', id: 'session-sup' }, space: 'project-1' });

    // Then that agent is the current page, and its project's heading is marked as where they are
    expect(screen.getByRole('button', { name: /Supervisor/, current: 'page' })).toBe(rows()[0]);
    expect(agents().getByRole('button', { current: true })).toHaveTextContent('widgets');
    expect(screen.getAllByRole('button', { current: 'page' })).toHaveLength(1);
  });

  it('marks a chip as the current page too', () => {
    renderColumn({ page: { to: 'session', id: 'session-a' }, space: 'project-1' });

    expect(chips()[0]).toHaveAttribute('aria-current', 'page');
  });

  it('marks no agent on a page that belongs to none, and the main thread as its space', () => {
    renderColumn({ page: { to: 'health' } });

    expect(screen.queryByRole('button', { name: /.*/, current: 'page' })).toBeNull();
    expect(screen.getByTestId('main-entry')).toHaveAttribute('aria-current', 'true');
  });

  it('opens the main thread, a project, an agent or a worker on a click', async () => {
    const user = userEvent.setup();
    const { onOpen } = renderColumn();

    await user.click(screen.getByTestId('main-entry'));
    await user.click(agents().getByTestId('space-row'));
    await user.click(rows()[1]!);
    await user.click(chips()[1]!);

    expect(onOpen.mock.calls).toEqual([
      [{ to: 'chat' }],
      [{ to: 'project', id: 'project-1' }],
      [{ to: 'task', id: 'u' }],
      [{ to: 'task', id: 'b' }]
    ]);
  });

  it('is one Tab stop: the arrow keys move through every row and chip, and Enter opens', async () => {
    const user = userEvent.setup();
    const { onOpen } = renderColumn();

    // When the owner tabs in and presses down twice
    await user.tab();
    expect(screen.getByTestId('main-entry')).toHaveFocus();
    await user.keyboard('{ArrowDown}{ArrowDown}');

    // Then focus has passed the project's heading to its supervisor
    expect(rows()[0]).toHaveFocus();

    // Down goes to the worker that needs the owner, then along the chips; right and left walk them
    await user.keyboard('{ArrowDown}');
    expect(rows()[1]).toHaveFocus();
    await user.keyboard('{ArrowDown}');
    expect(chips()[0]).toHaveFocus();
    await user.keyboard('{ArrowRight}');
    expect(chips()[1]).toHaveFocus();
    await user.keyboard('{ArrowLeft}');
    expect(chips()[0]).toHaveFocus();

    // And End, then Enter, opens the last agent
    await user.keyboard('{End}{Enter}');
    expect(onOpen).toHaveBeenCalledWith({ to: 'task', id: 'c' });

    // And the next Tab leaves the column
    await user.keyboard('{Home}');
    expect(screen.getByTestId('main-entry')).toHaveFocus();
    await user.tab();
    expect(screen.getByTestId('agent-column')).not.toContainElement(
      document.activeElement as HTMLElement
    );
  });

  it('asks Mainloop about an agent from its button and with the a key', async () => {
    const user = userEvent.setup();
    const { onAsk } = renderColumn();

    await user.click(screen.getByRole('button', { name: 'Ask Mainloop about Supervisor' }));
    chips()[1]!.focus();
    await user.keyboard('a');

    expect(onAsk.mock.calls).toEqual([
      ['About task Supervisor (sup): '],
      ['About task Fix CI flake (b): ']
    ]);
    // The main thread has nothing to ask itself about
    expect(screen.queryByRole('button', { name: 'Ask Mainloop about Mainloop' })).toBeNull();
  });

  it('offers a row’s actions in a menu from the keyboard', async () => {
    const user = userEvent.setup();
    const { onAsk } = renderColumn();

    chips()[0]!.focus();
    await user.keyboard('{Shift>}{F10}{/Shift}');
    await user.click(await screen.findByRole('menuitem', { name: 'Ask Mainloop' }));

    expect(onAsk).toHaveBeenCalledWith('About task Add retry button (a): ');
  });

  it('has its buttons on the Agents heading: new task, and search and commands', async () => {
    const user = userEvent.setup();
    const onMenu = vi.fn();
    // Given the owner is in the widgets project
    const { onOpen, onAsk } = renderColumn({
      onMenu,
      space: 'project-1',
      page: { to: 'project', id: 'project-1' }
    });
    const row = within(screen.getByTestId('column-actions'));

    // When the owner presses each
    await user.click(row.getByRole('button', { name: 'New task in widgets' }));
    await user.click(row.getByRole('button', { name: 'Search and commands' }));

    // Then new fills the main chat for this project, and search opens the palette
    expect(onAsk).toHaveBeenCalledWith('Start a task in acme/widgets: ');
    expect(onOpen).not.toHaveBeenCalled();
    expect(onMenu).toHaveBeenCalledTimes(1);
  });

  it('calls new a word with Mainloop in the main thread’s space', () => {
    renderColumn({ onMenu: vi.fn() });

    expect(screen.getByRole('button', { name: 'New: ask Mainloop' })).toBeInTheDocument();
  });

  it('keeps the buttons while the list loads, so search works from the start', () => {
    renderColumn({ onMenu: vi.fn(), ready: false });

    expect(screen.getByRole('button', { name: 'Search and commands' })).toBeInTheDocument();
    expect(screen.queryByTestId('agent-row')).toBeNull();
  });

  it('holds its place with placeholder rows while the first read is out', () => {
    renderColumn({ ready: false });

    expect(screen.getByRole('status')).toHaveTextContent('Loading Mainloop…');
    expect(screen.getByTestId('explorer-loading')).toBeInTheDocument();
    expect(screen.queryByTestId('agent-row')).toBeNull();
  });

  it('says so when the agents could not be read', () => {
    renderColumn({ failed: true });

    expect(screen.getByRole('alert')).toHaveTextContent('Couldn’t load the agents.');
  });
});
