# Board

The Board (`/board`) shows every task as a card in one of four columns. It is a second way to read
the same state the sidebar and the [Inbox](inbox.md) read, for the owner who wants the whole picture
at a glance instead of a list per project. It adds no server state: the columns are derived in the
client from the task list (`GET /tasks`), `GET /attention` and the project list, with the rules the
rest of the app already uses.

## Opening it

- **Desktop:** the **Board** item (a kanban icon, tooltip and accessible name "Board") in the activity
  bar, between Inbox and the sidebar button. It is a link, so Tab reaches it and Enter opens it, and it
  is marked while the board shows. It carries no count: the Needs-you number is the Inbox's, and a
  second badge would say it twice.
- **Phone:** the **Board** item in the bottom bar.
- **Command palette:** the **Board** page.

The page has a back link to the main chat, as the Inbox has.

## Columns

A task is in exactly one column. A column is a reading of the task's own state; nothing the owner does
on the board changes it.

| Column        | A task is here when                                                                                                                                                                                                                                                                                                                                                                       | The card also shows                                                                                                                                                                                                                   |
| ------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **Needs you** | `/attention` lists an owner action for it (an approval, a question, an owner decision or a review), or it needs a decision `/attention` does not list: a failure that can still be retried, reassigned or cancelled, a blocked task, a pull request that is open with CI passed and waits on the owner. An owner action that names no task is a card of its own and opens that Inbox row. | Why, in the server's words, and the **recommended action** when the agent named one (the task's open `owner_decision`, or its latest report's `owner_action`). A task with several owner actions is one card, with "N more requests". |
| **Working**   | The agent's turn is under way: queued or running, or waiting in a way that is not on anything else.                                                                                                                                                                                                                                                                                       | The task's latest report as one line, else its status.                                                                                                                                                                                |
| **Waiting**   | It waits on CI, a publication or a child; its pull request is open with CI passing and awaits review, or is merging; the main thread set it aside (`task_hold`); or Mainloop is recovering it (a [problem](inbox.md), not a decision).                                                                                                                                                    | Where it waits, such as `PR #41 · CI passing, waiting for review`, `Waiting · awaiting CI` or `Set aside until 15:40`.                                                                                                                |
| **Done**      | Completed or cancelled. The column is **collapsed** (its heading shows the count) and, once opened, lists the last 24 hours. A **Show older (N)** link adds the older ones, newest first, at most 50; **Hide older** puts them away.                                                                                                                                                      | The task's last report, else its status.                                                                                                                                                                                              |

A failed task that nobody can act on, a failure older than seven days that asks the owner nothing, and a
standing supervisor at rest are on no column. A standing supervisor at rest waits on nothing, so it is
shown only when **Idle supervisors** is on, in Waiting.

The precedence is the one the sidebar and the Inbox use (`workGroup`, `ownerWork`), so a task needs
you on the board exactly when the Inbox counts it. The held, problem and pull-request rules are the
sidebar's. Task lifecycle, agent activity, message delivery, user attention and publication stay
separate: the board reads each from its own field and never folds them into a new status.

## Cards

A card is a task, a worker or a supervisor:

- a status dot (the same icons as the sidebar, with the state also in words for a screen reader) and the
  title;
- its age, from its last change (`now`, `5m`, `3h`, `2d`);
- a chip for its project (the repository without its owner), a **Supervisor** chip for a standing
  supervisor or a coordinating task, and the pull request when it has one (`PR #41`, a link that opens
  GitHub in a new tab; only an https URL is linked);
- one line of latest status, or in Needs you the reason and recommended action.

The title is the card's link, stretched over the whole card, so a click opens the task and the card is
one Tab stop. The pull request link stays a link of its own.

**Rename** (accepted, not implemented): a task card has a **Rename** button in its top row that
edits the task's title in place, through `PATCH /tasks/{id}`. It sits above the card's link, so it
does not open the task, and it is the only write a card makes. A title is not state, so this does
not move the card. The control, its errors and its keyboard behaviour are in
[tasks](tasks.md#rename-in-the-app).

**There is no drag and drop.** State belongs to the agents and to the owner's decisions, not to the
board: a task is in Needs you because something needs the owner, and it leaves when the owner answers
it (from its card's task page or the Inbox). A column move would be a claim about state that the board
cannot make true, so the cards cannot be dragged and no control moves one.

## Filters and lanes

The filters are the URL's (`/board?project=...&lanes=true&hideTests=true&idle=true`), so a link or a
reload shows the same view. A value that cannot be read is dropped to its default.

- **Project**: all projects by default; one project, or **No project** for tasks that belong to none.
- **One lane per project**: a swimlane per project, by name with the tasks of no project last, each
  holding the four columns for that project. A project with nothing on the board has no lane. The
  Done column's open or closed state is shared by every lane.
- **Hide test projects**: leaves out proof and test projects. A project counts as one when its short name
  (the repository without its owner) starts with `testrepo`, or has `test`, `tests`, `proof`,
  `proofs`, `sandbox`, `scratch` or `playground` as a word between `-`, `_` or `.`. This is a name rule
  only; no project field marks a test project. Off by default.
- **Idle supervisors**: shows the standing supervisors at rest. Off by default.

## Layout

The board is as wide as its pane. When the pane is wide (about 64 rem), the four columns sit side by
side; below that, on a phone or a narrow window, the columns are stacked sections in the same order, each
with its heading. In lane mode each lane stacks the same way. The page scrolls as a whole; a column
does not scroll on its own.

## Loading and failure

Until the task list answers, the page says **Loading the board…**. If it cannot be read, the page shows
**The board could not be loaded.** with a retry. It refreshes with the same reads and polls as the
sidebar (the shell polls tasks and attention while it is on screen, and events refresh them).

## Proof

Unit tests cover the column rules, the filters and the page (`web/src/features/board`). A browser test
(`web/e2e/board.spec.ts`) runs the page against fake data (`web/src/test/msw/board-seed.ts`, loaded
with `?seed=board`) at a desktop width and a phone width: where each task sits, side by side or
stacked, Done and Show older, filters and lanes, and opening a task. It is fixture-backed, not a live
proof.
