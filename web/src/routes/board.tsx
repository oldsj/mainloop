import { createFileRoute } from '@tanstack/react-router';
import { BoardPage, boardSearch } from '@/features/board';

// The filters are the URL's: an unreadable value is dropped to its default, not a failed page.
export const Route = createFileRoute('/board')({
  validateSearch: (search) => boardSearch.parse(search),
  head: () => ({ meta: [{ title: 'Board · Mainloop' }] }),
  component: Board
});

function Board() {
  const search = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <BoardPage
      search={search}
      onSearch={(next) => void navigate({ search: (prev) => ({ ...prev, ...clean(next) }) })}
    />
  );
}

/** Every filter named, so one that was switched off leaves the URL instead of lingering. */
function clean(next: ReturnType<typeof boardSearch.parse>) {
  return {
    project: next.project,
    lanes: next.lanes,
    hideTests: next.hideTests,
    idle: next.idle
  };
}
