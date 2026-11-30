import { Link } from '@tanstack/react-router';
import { ChevronDown, ChevronRight } from 'lucide-react';
import { useId, useMemo, useState, type ReactNode } from 'react';
import { ErrorRecovery } from '@/components/shared/error-recovery';
import { BACK_LINK, BackIcon, PageHeader } from '@/components/shared/page-header';
import { STATUS_ICON, StatusIcon } from '@/components/shared/status-icon';
import { cn } from '@/components/ui/cn';
import { attentionItems } from '@/features/inbox/model';
import { useAttention } from '@/features/inbox/queries';
import { keepValid, projectRowSchema } from '@/features/projects/model';
import { useProjects } from '@/features/projects/queries';
import { useTaskList } from '@/features/tasks/queries';
import {
  buildBoard,
  cardAge,
  columnsOf,
  filterCards,
  lanesOf,
  NO_PROJECT,
  type BoardCard,
  type ColumnView
} from './model';
import type { BoardSearch } from './search';

const SELECT_CLASS =
  'bg-background border-border text-foreground px-sm min-h-control border text-field rounded-none';

/**
 * Every task as a card in one of four columns, read from where the task stands: Needs you, Working,
 * Waiting and Done. The columns are derived, never set: nothing here moves a task, and a card only
 * opens it. The filters are the URL's (`search`), written back through `onSearch`.
 */
export function BoardPage({
  search,
  onSearch
}: {
  search: BoardSearch;
  onSearch: (next: BoardSearch) => void;
}) {
  const tasks = useTaskList();
  const attention = useAttention();
  const projectsRead = useProjects();
  const projects = useMemo(
    () => keepValid(projectsRead.data, projectRowSchema),
    [projectsRead.data]
  );
  const [doneOpen, setDoneOpen] = useState(false);
  const [showOlder, setShowOlder] = useState(false);
  const selectId = useId();

  const cards = useMemo(() => {
    if (tasks.data === undefined) return [];
    return buildBoard({
      tasks: tasks.data,
      attention: attentionItems(attention.data),
      projects
    });
  }, [tasks.data, attention.data, projects]);
  const shown = useMemo(
    () =>
      filterCards(
        cards,
        { project: search.project, hideTests: search.hideTests, idle: search.idle },
        projects
      ),
    [cards, search.project, search.hideTests, search.idle, projects]
  );
  const sorted = [...projects].sort((a, b) => a.full_name.localeCompare(b.full_name));
  const patch = (next: Partial<BoardSearch>) => onSearch({ ...search, ...next });
  const failed = tasks.isError && tasks.data === undefined;

  return (
    <article
      data-testid="board"
      className="p-md gap-md @container flex w-full min-w-0 flex-col"
      aria-labelledby="board-title"
    >
      <PageHeader
        headingId="board-title"
        title="Board"
        description="Where every task stands, read from its own state. Answer a card to move it; there is nothing to drag."
        back={
          <Link to="/" search={{}} aria-label="Back to the main chat" className={BACK_LINK}>
            <BackIcon />
          </Link>
        }
      />

      <form
        role="search"
        aria-label="Board filters"
        data-testid="board-filters"
        className="gap-sm border-border-subtle py-sm text-body flex flex-wrap items-center border-y"
        onSubmit={(event) => event.preventDefault()}
      >
        <label htmlFor={selectId} className="text-muted-foreground">
          Project
        </label>
        <select
          id={selectId}
          value={search.project ?? ''}
          onChange={(event) => patch({ project: event.target.value || undefined })}
          className={SELECT_CLASS}
        >
          <option value="">All projects</option>
          {sorted.map((row) => (
            <option key={row.id} value={row.id}>
              {row.full_name}
            </option>
          ))}
          <option value={NO_PROJECT}>No project</option>
        </select>
        <Toggle
          label="One lane per project"
          checked={!!search.lanes}
          onChange={(lanes) => patch({ lanes: lanes || undefined })}
        />
        <Toggle
          label="Hide test projects"
          checked={!!search.hideTests}
          onChange={(hideTests) => patch({ hideTests: hideTests || undefined })}
        />
        <Toggle
          label="Idle supervisors"
          checked={!!search.idle}
          onChange={(idle) => patch({ idle: idle || undefined })}
        />
      </form>

      {tasks.isPending ? (
        <p role="status" aria-busy="true" className="text-muted-foreground text-body">
          Loading the board…
        </p>
      ) : null}
      {failed ? (
        <ErrorRecovery
          title="The board could not be loaded."
          message="Mainloop could not read the task list."
          onRetry={() => void tasks.refetch()}
          pending={tasks.isFetching}
        />
      ) : null}

      {tasks.data !== undefined ? (
        search.lanes ? (
          <Lanes
            cards={shown}
            doneOpen={doneOpen}
            onDone={setDoneOpen}
            showOlder={showOlder}
            onOlder={setShowOlder}
          />
        ) : (
          <Columns
            cards={shown}
            level={2}
            doneOpen={doneOpen}
            onDone={setDoneOpen}
            showOlder={showOlder}
            onOlder={setShowOlder}
          />
        )
      ) : null}
    </article>
  );
}

function Toggle({
  label,
  checked,
  onChange
}: {
  label: string;
  checked: boolean;
  onChange: (checked: boolean) => void;
}) {
  return (
    <label className="gap-xs min-h-control inline-flex items-center">
      <input
        type="checkbox"
        checked={checked}
        onChange={(event) => onChange(event.target.checked)}
        className="accent-primary size-4"
      />
      {label}
    </label>
  );
}

interface ColumnsProps {
  cards: BoardCard[];
  /** The heading level of each column's title. */
  level: 2 | 3;
  doneOpen: boolean;
  onDone: (open: boolean) => void;
  showOlder: boolean;
  onOlder: (show: boolean) => void;
  /** In a lane, a column with nothing in it says nothing. */
  quiet?: boolean;
}

/** The four columns: side by side when the pane is wide, stacked sections when it is not. */
function Columns({ cards, level, doneOpen, onDone, showOlder, onOlder, quiet }: ColumnsProps) {
  const columns = columnsOf(cards, showOlder);
  return (
    <div className="gap-md grid grid-cols-1 items-start @4xl:grid-cols-4">
      {columns.map((column) => (
        <Column
          key={column.id}
          column={column}
          level={level}
          open={column.id !== 'done' || doneOpen}
          onToggle={column.id === 'done' ? () => onDone(!doneOpen) : undefined}
          showOlder={showOlder}
          onOlder={onOlder}
          quiet={quiet}
        />
      ))}
    </div>
  );
}

function Lanes(props: Omit<ColumnsProps, 'level' | 'quiet'>) {
  const lanes = lanesOf(props.cards);
  if (lanes.length === 0) {
    return <Columns {...props} level={3} />;
  }
  return (
    <div className="gap-lg flex flex-col">
      {lanes.map((lane) => (
        <section
          key={lane.id}
          aria-label={`${lane.label} lane`}
          data-testid="board-lane"
          className="gap-sm flex flex-col"
        >
          <h2 className="text-body border-border-subtle pb-xs border-b font-semibold">
            {lane.label}{' '}
            <span className="text-muted-foreground font-normal">{lane.cards.length}</span>
          </h2>
          <Columns {...props} cards={lane.cards} level={3} quiet />
        </section>
      ))}
    </div>
  );
}

function Column({
  column,
  level,
  open,
  onToggle,
  showOlder,
  onOlder,
  quiet
}: {
  column: ColumnView;
  level: 2 | 3;
  open: boolean;
  onToggle?: () => void;
  showOlder: boolean;
  onOlder: (show: boolean) => void;
  quiet?: boolean;
}) {
  const Heading = level === 2 ? 'h2' : 'h3';
  const bodyId = useId();
  const title = (
    <>
      {column.label}{' '}
      <span className="text-muted-foreground font-normal tabular-nums">{column.total}</span>
    </>
  );
  return (
    <section
      aria-label={column.label}
      data-testid={`board-column-${column.id}`}
      className="gap-sm flex min-w-0 flex-col"
    >
      <Heading className="text-body min-h-control flex items-center font-semibold">
        {onToggle ? (
          <button
            type="button"
            aria-expanded={open}
            aria-controls={bodyId}
            onClick={onToggle}
            data-testid="board-done-toggle"
            className="gap-xs min-h-control inline-flex w-full items-center text-left font-semibold"
          >
            {open ? (
              <ChevronDown className="size-4" aria-hidden="true" />
            ) : (
              <ChevronRight className="size-4" aria-hidden="true" />
            )}
            {title}
          </button>
        ) : (
          title
        )}
      </Heading>
      {open ? (
        <div id={bodyId} className="gap-sm flex flex-col">
          {column.cards.length === 0 && !quiet ? (
            <p className="text-muted-foreground text-caption">
              {column.id === 'done' ? 'Nothing finished in the last day.' : 'Nothing here.'}
            </p>
          ) : null}
          {column.cards.length > 0 ? (
            <ul className="gap-sm flex flex-col">
              {column.cards.map((card) => (
                <Card key={card.id} card={card} />
              ))}
            </ul>
          ) : null}
          {column.id === 'done' && column.older > 0 ? (
            <button
              type="button"
              onClick={() => onOlder(!showOlder)}
              data-testid="board-older"
              className="text-muted-foreground hover:text-foreground text-caption min-h-control self-start underline underline-offset-2"
            >
              {showOlder ? 'Hide older' : `Show older (${column.older})`}
            </button>
          ) : null}
        </div>
      ) : null}
    </section>
  );
}

function Chip({ children, className }: { children: ReactNode; className?: string }) {
  return (
    <span
      className={cn(
        'border-border-subtle text-muted-foreground px-xs text-label inline-flex max-w-full items-center border leading-4',
        className
      )}
    >
      {children}
    </span>
  );
}

/**
 * One task. The title is the card's link, stretched over the whole card, so the card is one tab
 * stop; the pull request link sits above it so it stays a link of its own.
 */
function Card({ card }: { card: BoardCard }) {
  const age = cardAge(card);
  return (
    <li
      data-testid="board-card"
      data-column={card.column}
      className="border-border-subtle bg-card p-sm gap-xs hover:bg-accent relative flex flex-col border"
    >
      <div className="gap-xs flex items-start">
        <StatusIcon tone={card.tone} testId="board-card-dot" className="mt-0.5" />
        <span className="sr-only">{STATUS_ICON[card.tone].word}: </span>
        <CardLink card={card} />
        {age ? (
          <span className="text-muted-foreground text-caption shrink-0 tabular-nums">{age}</span>
        ) : null}
      </div>
      <div className="gap-xs flex flex-wrap items-center">
        {card.project ? <Chip>{card.project}</Chip> : null}
        {card.supervisor ? <Chip>Supervisor</Chip> : null}
        {card.pr ? <PrLink pr={card.pr} /> : null}
      </div>
      {card.column === 'needs' ? (
        <>
          {card.reason ? <p className="text-body break-words">{card.reason}</p> : null}
          {card.action ? (
            <p className="text-muted-foreground text-caption break-words">
              Recommended: {card.action}
            </p>
          ) : null}
          {card.more > 0 ? (
            <p className="text-muted-foreground text-caption">
              {card.more === 1 ? '1 more request' : `${card.more} more requests`}
            </p>
          ) : null}
        </>
      ) : (
        <p className="text-muted-foreground text-caption truncate" title={card.line}>
          {card.line}
        </p>
      )}
    </li>
  );
}

const TITLE_LINK =
  'text-body focus-visible:ring-ring min-w-0 flex-1 font-medium break-words outline-none after:absolute after:inset-0 focus-visible:ring-1 focus-visible:ring-inset';

function CardLink({ card }: { card: BoardCard }) {
  if (card.target.kind === 'task') {
    return (
      <Link to="/tasks/$id" params={{ id: card.target.id }} search={{}} className={TITLE_LINK}>
        {card.title}
      </Link>
    );
  }
  return (
    <Link to="/inbox" search={{ item: card.target.item }} className={TITLE_LINK}>
      {card.title}
    </Link>
  );
}

function PrLink({ pr }: { pr: NonNullable<BoardCard['pr']> }) {
  const label = pr.number != null ? `PR #${pr.number}` : 'PR';
  if (!pr.url) return <Chip>{label}</Chip>;
  return (
    <a
      href={pr.url}
      target="_blank"
      rel="noopener noreferrer"
      aria-label={`${label} (opens GitHub)`}
      className="border-border-subtle text-primary px-xs text-label relative z-10 inline-flex items-center border leading-4 underline underline-offset-2"
    >
      {label}
    </a>
  );
}
