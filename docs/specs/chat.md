# Chat

The home chat is the user's native Claude Code main session, run by a kagent Agent. The provider owns native session history and tools; Mainloop records logical messages and delivery state.

## Go server status (G6a, G6b)

Status: **implemented** in `server/internal/sessions`, proven by tests against a scratch PostgreSQL and the fake kagent (`kagenttest`). **Not measured** against a live kagent.

History before `e776537` describes the retired Python backend. Where other text on this page differs from the Go status, the Go status is current.

- `POST /chat` records the user message and a delivery row in one transaction and answers `200` with `status: "ok"`, `pending: true`, `message: null`, `spawned_session_id: null` and `delivery_message_id`. It makes no kagent call; a reconcile loop delivers the row. `conversation_id`, when sent, must be the main session's (`404` otherwise). An empty or over-long message is `422`. While a turn is open (`recorded`, `sending` or `delivered`) or an `uncertain` delivery is within its hold (30 minutes by default, `SESSION_UNCERTAIN_HOLD_SECONDS`), a second message is recorded durably as `queued` instead of refused, and the answer is `202` with `status: "queued"` in place of `200`; everything else about the response is the same. The open-turn rule is a partial unique index on `deliveries(session_id)` that deliberately excludes `queued`, so any number of messages may wait their turn there, admitted one at a time, in order, as each open turn ends — see [sessions](sessions.md#go-server-status-g6a-g6b).
- `POST /chat` has no message id in the request, so the API gives each call a new id. The service call `Send(messageID, …)` is idempotent per id: repeating an id records nothing new.
- The reply is the task's artifact text, else the last agent message of its history. It is mirrored into `session_messages` with an id derived from the task id, in the same transaction that settles the delivery as `completed`. A task that failed, was rejected or was stopped mirrors only the artifact text it had produced, if any; its reason is the delivery's detail.
- Every transaction that settles a delivery (`completed`, `failed`, `cancelled`, including "not sent again" after the uncertain hold) publishes `session:message` last in that transaction, so the page re-reads the session whichever way the turn ended. `message_id` is the mirrored reply, or the user message when nothing was mirrored.
- `GET /main-thread` lists the newest 20 deliveries, oldest first, `queued` ones included. `turn_in_flight` is true only while a delivery blocks a send, by the rule `POST /chat` applies: an open one, or an uncertain one inside the hold (a message recorded as `queued` behind either is not itself blocking, and never shows as in flight). Inside the hold the note says new messages wait; once the hold has passed and the loop has not yet settled the row, it says the message was not sent again — looking past any `queued` message already waiting behind it, since that one has not been attempted yet and says nothing about whether the uncertain one was.
- `GET /main-thread` and `GET /conversations/{id}` only read. Before the reconciler has created the main session (it runs a sweep every `SESSION_ENSURE_SECONDS`), `GET /main-thread` answers with `session_id`, `conversation_id` and `native` null. The conversation has no summary (`summary` and `summarized_through_id` are null). `session_state` is read from kagent best effort; if kagent is down the note says so.
- Stop turn (G6b) is implemented for the main thread and every other session: see [sessions](sessions.md). When a stop cannot be confirmed (a runtime wedged inside kagent), the owner can restart the main thread's native session (`POST /sessions/{id}/restart`): the open turn fails, is not resent, and the queue moves on at once; the next message starts a new kagent Session that carries the recent conversation, and the native context is lost. The same confirmed restart is offered with no turn in flight when the thread is restartable and kagent refused its newest message (the delivery `failed` with an A2A error, such as `-32004` for a native Session that accepts no input): a retry would only be refused again. A message that failed because kagent did not answer does not offer it, and once confirmed it is not offered again for that message. See [sessions](sessions.md#go-server-status-g6a-g6b). The report queue (`task_event_deliveries`) is a separate ledger from the sessions delivery ledger's own `queued` state (see below); both now admit into a busy session instead of being refused.
- A delivery that stays `uncertain` while its hold passes and kagent lookups keep failing publishes `session:message` once when the hold passes, so the page shows the "not sent again" note without waiting for a lookup to succeed.
- While a turn runs, the page shows it live (implemented; web tests run against MSW, not a live kagent). `session:progress` events (see [events](events.md#live-progress)) carry the partial reply, a status line (`Thinking…`, `Running Bash: go test ./...`, `Reading file.go`, `Waiting for you`) and compact tool lines. The page renders them as a dimmed bubble below the last message, with a timer counting from the turn's start. Stop is unchanged. The bubble is polite to screen readers: it announces the status line only, not the growing text. Live state is memory only: the mirrored reply is still written once, at settle, and `session:message` still triggers the re-read. The closing frame repeats the last text and tool lines. When it names the stored reply, the bubble keeps showing them until the page has read that message and then disappears, so there is no gap and no duplicate. A page opened or reconnected mid-turn is brought up to date by the snapshot the stream sends after `connected`. If kagent's stream drops, the last live state stays up, with its timer still counting, while the thread is busy; the delivery then settles as before and the reply replaces it. With nothing to show (a harness that sends no text yet) the bubble shows the status and elapsed time only.

## Selecting the main provider

Status: **implemented** in `server/internal/sessions` and covered by scratch-PostgreSQL tests against the fake kagent. **Not measured** against a live kagent. The owner's Main provider choice is built in the session controls by the main composer (below). Its React tests run against MSW, not a live kagent. The routes below are the contract it uses.

`MAIN_PROVIDER=claude|codex` selects the first-use default (`claude` when unset). An existing main binding keeps its persisted selection across restarts and configuration changes. The owner reads `GET /main-thread/provider` and selects with `PUT /main-thread/provider` and `{"provider":"codex"}` (or `"claude"`). These routes sit behind the owner API boundary and the cross-origin write guard (`403` for a foreign origin). There is no MCP tool, so agents cannot select the main provider, and there is no quota-driven fallback.

The response exposes `desired_provider`, `effective_provider`, `status`, the current `kagent_session_id`, a bounded `error`, `recoverable`, and the retained native identity `history`. `/main-thread` includes the same state as `provider`. `not_started` means the binding has not created a native Session yet. `pending` means a switch contract is committed but preparation has not completed, and `failed` means its latest preparation failed; both have a null effective provider. A pending target may have a native Session id before readiness is confirmed. A switch whose preparation did not finish is still a `200` with `pending` or `failed`; the request is not the retry loop.

A switch needs an idle main: no recorded, sending, delivered, uncertain or queued delivery, no unconfirmed stop, no open native task and no unsettled native lifecycle operation (a Session in the `SUSPENDED` state, or with any operation in progress, counts as not settled and is `409` `unconfirmed`). Failing to establish idleness returns `409` and changes nothing. Before anything changes, the target Agent is read from kagent: a missing or unprepared Agent (no ready revision) returns `409` `agent_unavailable` and changes nothing, restart included. The old native Session is not suspended: it is left as it is (kagent puts it to sleep by itself), kept in the audit history, and has its MCP credential revoked. A main that never started has no old Session, so a switch of it writes no history entry. The new provider gets a new native identity and credential, with its own Secret named per identity, so revoking and cleaning up the old one never touches the new one and the create does not wait for it. Its create request, Agent reference and idempotency key are committed before any kagent call, and no transaction or lock is held across a kagent call. The product session, conversation, messages, topics, child task identities, parent references and capacity stay as they are. The new Session is not started blind: its first message carries a short, labelled preamble with the last `MAIN_CARRY_OVER_MESSAGES` (default 6, at most 100, `0` carries none) user and assistant messages of the conversation, oldest first with their roles, each cut to 600 characters. Only messages of completed deliveries are carried; failed, cancelled and uncertain ones, and any partial reply they left, are left out. The preamble opens with a context block: one line naming the main agent's role, then the shared agent guidance ([delegation](delegation.md#shared-agent-guidance)), which is sent even when there are no earlier messages to carry. It does not render the main's standing context yet (see the delegation spec), so after that block it holds only these messages. The rendered text is frozen on the delivery (`sent_text`) in the transaction that marks it sending, so a not-sent retry sends the same text under the same message id. The binding records the guidance version it has given the Session (and the delivery that gave it). A Session that has its standing context but was given an older version, or none (every main that predates the guidance), gets the context block alone in front of its next message: no earlier messages are carried, because the Session already has them. It is given once, a later version bump gives it again, and the full preamble above records the current version too. If the message ends without kagent having seen it, the next message carries the preamble again, or the context block again when that was all it carried. That covers `not sent`, a refusal, and an uncertain delivery that fails after the hold because no kagent task shows the message. An uncertain delivery keeps the preamble while it is still being looked up. The owner's conversation keeps only the text they wrote, never the preamble, and no earlier delivery is replayed.

A fresh main is created on the configured first-use provider's Agent and follows that setting. Its Agent is pinned on the binding when the first create is requested, so a later configuration change does not move a first-use main either. The pin is dropped again when kagent itself refuses that first create before reserving anything (for example the configured Agent name has a typo), so correcting the configuration takes effect on the next message; once a Session exists the pin stays. A switch pins the target's Agent on the binding, so a later change to the catalog or to `KAGENT_MAIN_CODEX_AGENT` does not move a pending or finished selection. Both main Agents must have the matching native harness and ModelConfig, MCP credential routing and `sessionIdleTTL: 0s`. Claude uses `KAGENT_MAIN_AGENT`, Codex uses `KAGENT_MAIN_CODEX_AGENT` (`mainloop-main-codex`), and one Agent cannot serve both providers. Explicit provider profiles may override the main Agent references. The Kind manifests install both.

Repeating the current selection is idempotent. Repeating a pending selection recovers the same create contract and sends no prompt. After a failed request or restart, read the status and repeat the same PUT. Another provider cannot replace an unresolved selection (`409`). Nothing retries a switch in the background.

If a repeat finds the pending target absent, or settled failed or deleted, in kagent, it records `recoverable=true` durably. The owner can then select the other provider, or repeat the same provider with `{"provider":"codex","restart_failed":true}` to admit a fresh native identity and credential; the abandoned target stays in the history. A lost create reply or an unsettled failure keeps the original contract even when `restart_failed=true` is sent. A create that kagent refuses before it reserves the request id (an Agent without a ready revision, or invalid inputs) holds nothing, so the target is `failed` with `recoverable=true`; a repeat of the same provider recovers the same contract once the Agent is back. A create that landed with its reply lost is bound by the repeat to the Session that exists.

Every refused switch, and a chat message or a `POST /sessions/{id}/message` to the main refused because a switch is pending, is a `409` whose body has a `detail` message and a stable `code`: `busy` (open work, or the main changed while the request ran), `pending` (a switch is pending and must settle or become recoverable first), `unconfirmed` (kagent could not confirm the main idle, the old Session settled or the pending target absent), `unresolved` (a native create for the main is unresolved) or `agent_unavailable`. Other conflicts carry no `code`. Only a status that kagent sent counts as a refusal before reservation; a reply Mainloop could not decode (cut short, wrong shape) leaves the create unconfirmed, because it may have committed, and a repeat binds the Session that landed.

The owner's Main provider choice is in the **session controls**: one chip below the main composer that names what the session runs on (for example `Claude · opus-5-5 · high`) and opens one picker. The picker's first section is **Provider** (Claude or Codex); under the live view the same picker holds **Model** and **Effort**, and in the chat view it says to use `/model` and `/effort`. Both views end the picker with **Web fetch** (Off or On), the session's own opt-in to the `web_fetch` tool ([web fetch](web-fetch.md)). On a phone the picker is a sheet at the bottom of the screen; on a wide screen it opens above the chip. Escape or a press outside closes it. Choosing a provider does not switch at once: the picker asks first, saying that switching starts a fresh native session and that the conversation, tasks and earlier native history are kept, with **Switch to <provider>** and **Cancel**. Only the confirmation sends the one explicit `PUT`; choosing the ready provider again asks nothing and sends nothing. The provider options and Restart are held while the main is busy, and the picker says so: offline, a send or stop in flight, the thread or conversation still loading, a switch pending, or a turn or delivery open. Retry is held by the same conditions except a pending switch, so a pending switch offers Retry; one click repeats the same `PUT` (the desired provider, `restart_failed: false`) and no other write. While a switch is pending, the page re-reads the provider state with `GET` only, on the poll interval, until it settles. Drafts and child session composers are not affected. The provider row (the confirmed provider, status words, Retry/Restart and any notice) shows under the main-thread header's row while it needs attention (failed, switching, unconfirmed, offline, or a notice from the last selection), and otherwise stays under **Session info**.

The main composer is locked while the provider is selecting, its state is unconfirmed or unknown, or the provider is failed, preparing (pending), or ready but not yet the desired one; it says why. A `not_started` main takes the first message. "Working…" shows only while a turn is in flight. An open delivery that is not a turn holds the select and Retry but does not lock the composer. A refused switch, and a chat message refused for the same reasons (its notice starts "Message not sent"), shows one notice whose wording follows the `code`: `busy`, `pending`, `unconfirmed`, `unresolved`, or `agent_unavailable` (the other provider is not installed here, and nothing changed). An unknown or missing code shows the server's `detail` instead. A chat message refused with any other 4xx shows its `detail` the same way, followed by "Your message is back in the box."; a 5xx shows only the generic line. Every notice says the state is re-read and nothing is retried on its own. The API client keeps the `code` on these errors (`ApiError` for the select, `SendError` for a chat message), so the notices come from the live response. A `code` the contract does not name is dropped and the `detail` shows.

While a switch is pending, `POST /chat` returns `409`. The orphan sweep refuses to run while a main create is pending and says so in its report, with the repeat that settles it. A child report to the main waits in the report queue and is delivered by the normal delivery reconciliation once the target is ready.

Bootstrap reuses a main only while its binding has active coordination authority. Otherwise it creates the replacement and releases the old owner slot in one transaction; concurrent requests share one replacement, on the first-use provider, and the old binding's credential is revoked. Earlier main rows are not backfilled or migrated.

## The `/model` and `/effort` commands

Status: **implemented**. The commands are client-side in `web/src/features/chat`, covered by component tests against MSW, not a live backend. The durable override, its validation and the A2A metadata it sends are implemented in `server/internal/sessions` and `server/internal/kagent`, covered by tests against a scratch PostgreSQL and the fake kagent.

Every session — the main thread and a session's own chat alike, since both are one binding with one override — has a sticky `/model` and `/effort` override, independent of each other: durable per session, surviving reloads and restarts, and applied from that session's next turn. A change made mid-turn never interrupts the turn in flight; the turn already sending keeps the model and effort it started with, and the next one picks up whatever is current when it starts. `/model default` and `/effort default` clear the override back to the provider's own default. Neither command switches the main provider (Claude Code or Codex); that remains the header's `PUT /main-thread/provider` switch (above), unrelated to this state.

`/model` lists the models the session's _current_ provider offers and sets one; `/effort` lists and sets a reasoning-effort level the same way. Both read their choices from the session's provider profile (`GET /providers`, `ProviderProfile.models` and `.effort_levels`; see [provider profiles](providers.md)) — not a value hardcoded in the web app — so an operator profile's own model list and effort levels autocomplete too. Mainloop's built-in Claude profile lists `low`, `medium`, `high`, `xhigh`, `max`; its built-in Codex profile lists `low`, `medium`, `high` (gpt-6.1-sol rejects `minimal`). `/model <name>` accepts any name matching the contract's bounded pattern (`[A-Za-z0-9._:/-]{1,200}`), even one the profile does not list: kagent is the real gate on whether a model exists, and rejects an unknown one synchronously when the next turn starts (see below), so the client is not the source of truth here. `/effort <level>` is stricter: a level the current provider profile does not offer is refused client-side (and the server itself re-checks and refuses with `422` on a direct write), since the levels are a small, known set, not an open one. Typing either command in a composer and sending it is intercepted client-side: the text is never posted as a chat message, and the sent draft is cleared the same way an accepted message's is. Each command's own output is a transient status line above its composer; it is not a conversation message, is not persisted, and is replaced or cleared by the next command or ordinary send. The composer also shows the session's current model and effort (`default` for no override) next to the input box.

The wire routes are `POST /sessions/{session_id}/model` (`{"model": "<name>"|null}`) and `POST /sessions/{session_id}/effort` (`{"effort": "<level>"|null}`), both `200` with the session's resulting `{session_id, model, effort}`, `404` for a session that is not the owner's, and `422` for an effort level the provider does not offer. They apply equally to the main thread (its `session_id` is `GET /main-thread`'s own) and to any other session.

A task-owned session's override may already be set when the composer first shows it: `TaskCreate`/`delegate`'s optional `model` and `effort` (#318) apply as this same override before the attempt's first brief, not through these routes after the fact — see [delegation](delegation.md#choosing-a-workers-model-and-effort-318).

The A2A message that starts a turn carries the override as metadata, keyed `kagent.dev/model` and `kagent.dev/effort`; `server/internal/kagent` places it on the message `server/internal/sessions` builds for `SendMessage`, without changing its no-replay or `OutcomeUnknown` behavior. A key is sent only when the owner or a supervisor chose a value for the session, or the owner set a [session default](#session-defaults) for its role and provider; otherwise it is absent and kagent runs the turn on the Agent's own ModelConfig model and the harness's default effort. The profile's `default_model` and `default_effort` are only what `/model` and `/effort` show as the default; they are never sent, so a stale built-in list cannot fail a turn (it did on production with Codex, where the built-in `gpt-5.1-codex` failed every turn against the `gpt-6.1-sol` ModelConfig). Resetting to "default" sends no key, and that takes effect on the next turn: the Claude SDK driver sets the model and effort at the start of every turn, to the metadata value or else the Agent's ModelConfig model and the default effort (measured on prod 2026-11-12: `/model opus` ran `claude-opus-5-5`, and after `/model default` the next turn ran `claude-sonnet-5-5`). A value kagent rejects (an unknown model, most often, since effort is pre-validated) is refused synchronously before the turn starts; this reads as a plain A2A error, shown on the delivery as "send rejected: …", the same clear per-message failure a bad prompt gets — never folded into the generic "could not prepare the kagent session" configuration-failure bucket.

## Session defaults

The owner can set a default model and reasoning effort by role and provider profile:
`GET /session-defaults` lists them, and `PUT /session-defaults` sets one
(`{"role": "main"|"supervisor"|"worker", "provider": "<profile id>", "model": "<name>"|null, "effort": "<level>"|null}`;
both `null` removes it) and answers with all of them. `main` is the main thread; `supervisor` is a
task without a parent (a root task's session, a project's standing supervisor included), the
planning role; `worker` is every other session, the code workers under a supervisor. They are keyed by provider because model names
and effort levels differ between providers: a Claude default never applies to a Codex session.
The provider must be a configured profile and the effort one of its `effort_levels` (`422`
otherwise); the model is checked only against the contract's pattern, as `/model` is.

A turn's model is the session's `/model` override if set, else the default for its role and
provider, else none (the Agent's ModelConfig model); effort resolves the same way. A supervisor's
turn resolves each of the two in this order: its own override; the `supervisor` default for its
provider; the `worker` default; none. So an owner who never sets `supervisor` sees no change, one
who sets only a model keeps the worker's effort, and a `worker` default never reaches a main thread
and a `supervisor` default never reaches a worker. An example: supervisors on `claude-opus-5-5` at
`medium`, workers on `claude-sonnet-5-5` at `high`. The default is read when each turn starts, not
copied into the session, so:

- a change to a default reaches running sessions from their next turn;
- `/model default` and `/effort default` clear the session's override back to the role default
  (a supervisor's falls through to the worker default; the provider's, when there is none);
- a delegation's `model` and `effort` are overrides and win over the default.

The defaults are account-wide, not per project, and nothing in a delegation path drops them: a
standing supervisor and every worker it `delegate`s start with no override, so each turn takes the
owner's default for its role and provider; a retry keeps the attempt's own override; a reassign to
another provider clears the task's model and effort, so the new provider's defaults apply. Only a
project's supervisor settings or a delegation's `model` and `effort` override them
([project supervisor](project-supervisor.md#settings)).

An effort its provider stopped offering (the profile changed after it was set, as when the built-in
Codex profile dropped `minimal`) is left out of the turn rather than failing it: a session's own
falls back to the default, and a default to the provider's.

**Settings page (implemented, checked against MSW, not a live backend).** `/settings` has a
**Session defaults** section: for **Main thread**, **Supervisors** and **Workers**, one row per enabled provider
profile with a **Model** and an **Effort** select. Each select's first choice is
**Provider default (<the profile's own default>)**, which sends `null` for that field; the profile's
default is named as a hint only, since it is never sent. The choices are the profile's `models` and
`effort_levels` from `GET /providers`. A choice saves as it is made, with one `PUT` for that role and
provider carrying both fields, so setting one never clears the other; both back to the provider
default removes the row's default. The Supervisors group says, in its caption, that unset they use the worker default. The row says **Saving…**, then **Saved.**, or **Not saved** with
the server's reason, in which case the select returns to what was saved. A saved model the profile
does not list stays selectable, and a saved effort the profile stopped offering is shown with a note
that turns leave the effort to the provider. Below it, **Import a project** (`#import-project`)
adds a repository as a project; see [projects](projects.md). Settings is on the activity bar on desktop, and in the command palette (the phone's **Search**)
on both.

**The composer says which default applies (implemented, checked against MSW).** A turn's model and
effort each come from one of three places, in the order above: the session's own choice, the owner's
default for its role and provider, or the provider. The composer names it, per field:

- **Live view:** the session controls chip ends with whose choice it is, for example
  `opus-5-5 · high (worker default)` or `Claude · opus-5-5 · high (main default)`. A session's own
  choice reads `(this session)`. The provider's own is not noted: a chip with no note is the
  provider's. When the model and the effort come from different places, each part that is not the
  provider's carries its own note: `opus-5-5 (this session) · high (worker default)`.
  The model and effort are the runner's own word while the view is attached. While the session is
  asleep or has ended the runner says nothing, so the chip shows what Mainloop has on record (the
  session's own choice, else the owner's default); a part that is the provider's own, which
  Mainloop is not told, is left out. The chip never shows a placeholder: with nothing to name it
  reads **Model and effort**.
- **Chat view:** the line under the box reads `model: claude-opus-5 (main default) · effort: default`.
  A session's own choice is shown bare, a role default with whose it is, and the provider's as
  `default`, since nothing is sent for it.

The main thread falls under the `main` defaults, a supervisor under `supervisor` (with a
`worker` default for a field it leaves unset noted as `(worker default)`), and every other session
under `worker`. An effort
the provider no longer offers reads as the turn treats it: a session's own as the default, a
default as the provider's. Until the
owner's defaults have been read the composer says nothing about them.

## Sending messages

- The input field submits one user message to the main session.
- Mainloop records the conversation message and delivery intent before contacting kagent. The message id is the A2A `messageId`.
- A prompt is sent once. If kagent reports it did not accept the message, Mainloop retries the same message for up to 30 seconds, then marks the delivery failed (not sent); a failed delivery is not requeued. If the outcome is otherwise unknown, Mainloop looks for the task by message id; if none shows it, the delivery is marked uncertain and is never replayed.
- The response is the completed A2A task's text, mirrored into the conversation once. The page learns of the reply from the `session:message` event and shows the running turn from `session:progress` frames ([live updates](events.md)); it polls for the reply only while the event stream is down.
- A message sent while a delivery is in flight is recorded as `queued` instead of rejected (`202`), and delivered in its own turn, in order, once the open one ends. The web shows it in the transcript at once, dimmed, with a `Queued` notice (no Retry: it has not been attempted yet) in place of a `Failed`/`Unconfirmed` one; both come from the same delivery ledger row read by `GET /main-thread`/`GET /sessions/{id}/native`, so the notice clears on its own, with no client timer, once that row is promoted off `queued`.
- Each user message carries its `source` (`GET /conversations/{id}` and the session conversation): `user` for the owner's own, `mainloop` for one Mainloop wrote on the owner's behalf, namely the delegated brief and the task reports sent to a supervisor or the main session. Assistant messages have none. The web shows a `mainloop` message as a collapsed "Assignment from Mainloop" (a report keeps its own label, the task's kind, short id and outcome, and is shown open so an `Owner action needed:` line is never hidden) and never as "You". It reads the source from the message, so it holds however far the thread has gone; the delivery ledger shows only the newest 20 deliveries and is not used for this.
- Each assistant message likewise carries the `provider` (`claude` or `codex`) of the native agent that actually produced it, resolved from the delivery that wrote it rather than the session's current binding, so a reply keeps its own label after the main thread switches providers — it is absent when the writer cannot be determined.
- A failed delivery keeps a short reason, stored with the delivery: the kagent/A2A error class and message (for example `not sent: SessionError: …`, `send rejected: A2AError (INVALID_PARAMS): …`, or `task failed: <kagent's message>`). Best-effort redaction covers credential assignments, authorization headers, bearer tokens, URL userinfo and long opaque tokens (a bare 40-character lowercase hex string, a git SHA-1, is kept, and so is 64-character hex right after `sha256:` or `sha256-`, an image or content digest; bare 64-character hex is redacted, since keys have that shape); arbitrary harness text is not guaranteed to be secret-free. Whitespace is collapsed, and the text is cut to 300 characters.
- The reason is shown on the message it belongs to, in a `Failed`/`Unconfirmed` notice. The header and identity strip show `last message failed` (red) or `last message unconfirmed` (yellow) instead of `ready` or `working`; a delivery still in flight takes precedence and shows `working`. The notice survives a reload because it is read from the stored delivery.
- A failed (not uncertain) owner (`user`) message offers **Retry** while it is the newest delivery and nothing is in flight. Retry checks fresh delivery state and always targets the owning conversation, even when a child session is selected. A local send guard stays held until submission and refresh finish, so polling cannot enable a second submission. Retry sends the same text as a new message with a new message id; the failed message and its id are never re-sent. An uncertain delivery is not retried, because the original may have been accepted. A failed brief or report offers no Retry: the task loop re-sends those itself.

## Pasted images

An accepted change to attachments, not yet built (a `+` button, images in the picker, any text file, files saved in the workspace) is in [chat attachments](chat-attachments.md); this section describes what runs today.

Status: **implemented** for the main thread, a worker session's chat and the live view, proven by
tests against a scratch PostgreSQL, the fake kagent, MSW and a real small PNG fixture for the
outbound multimodal part, plus a browser test of the paste against the fake runner. **Not measured**
against a live kagent or a live provider.

Storage and delivery are one path for every session: the image is a `message_images` row (bytea, in
Postgres, durable, claimed by the message that is sent with it), and the agent gets it inline as an A2A
image part with the turn. It is not written to a file in the workspace, so the agent has no path to
open; a native harness that takes the image part shows it to its model (as Claude Code does a pasted
screenshot). No scratch volume is involved.

- `POST /chat/images` uploads one image as `{"media_type": "image/png"|"image/jpeg"|"image/webp"|"image/gif", "data": "<base64>"}`, scoped to the main session (created on first use, like a chat send). It is rejected `422` for an unsupported format, an empty body, or a body over 5MB raw — Anthropic's Messages API per-image base64 limit, not an arbitrary one. The response is `{"id", "media_type", "size_bytes"}`; the row is durable (`message_images`, a bytea column, not an object store — there was no existing attachment/artifact storage to extend) but unattached to any message until a send claims it.
- `POST /sessions/{session_id}/images` is the same upload, with the same body, limits and response, for any session of the owner's, the main session included (`404` for one that is not the owner's). `POST /sessions/{session_id}/message` takes `image_ids` like `POST /chat` does: at most 20, claimed in the message's own transaction, an unknown id, another session's or one another message holds is `422` and nothing is recorded, and the text may be empty when an image is given. A message with images is never a steer, even with `steer: true`: it queues behind the open turn. The live view and the worker session's chat both send this way.
- A session holds at most 40 unclaimed image uploads at once, and one nobody claims within a day is deleted the next time that session uploads, as files are. `POST /chat/images` keeps working and is the upload to the main session.
- `POST /chat`'s `image_ids` names zero or more uploads (at most 20, Anthropic's per-request image limit) to attach to the message being sent, in order. `message` may be empty when at least one image is given — a pasted image needs no caption, as Claude.ai and Claude Code allow. Attaching is idempotent per message id like the send itself; an id that is unknown, belongs to another session, or is already claimed by a different message is `422`.
- `Message.images` (`GET /conversations/{id}` and `GET /sessions/{id}/conversation`, and the `message` a `200`/`202` chat response may carry) lists each attached image inline, as `{"id", "media_type", "data"}` with the same base64 bytes rather than a separate fetch-by-id route — the conversation is not paginated either, so this follows the same "read it all at once" shape.
- The outbound turn carries each attached image as its own A2A multimodal part (raw bytes, flattened to base64 on the wire, with its media type) alongside the text part, built in `server/internal/kagent` and sent through the same `SendMessage` both provider profiles already share. That A2A boundary is this repo's edge: translating a part into the provider's own request shape (for example Anthropic's `{"type": "image", "source": {"type": "base64", ...}}` content block) happens in the kagent harness, a separate component this repo does not own or vendor. The claude and codex harnesses are driven by the identical code path, so neither profile is specially blocked, but only the claude harness's multimodal handling has been exercised even informally; codex multimodal is unverified and is a follow-up, not a half-implementation — nothing here assumes it works.
- A message with no text and no image is still refused `422`, as before; one with no text but an image is accepted and sent once an image is attached.

### The live main thread

When the main session's agent runs the Agent SDK runner (`GET /main-thread` reports `native.live`), `/` shows the main thread as the live view that a session's page uses (see [the live view](sessions.md)). There is one row above the transcript: the main-thread header, which the live view draws in place of its own row. It carries one status word that joins the thread's state and the live channel's (for example a sleeping session reads **ready**, never "ready" beside "idle"; sleep is not shown), the live view's Retry now button when it is unavailable and model control, and the provider select and Session info as in the chat view. The view shows the transcript as Claude Code prints it, and its composer with the session's own slash commands (from the runner, not the static list below) and Up-arrow history of sent messages. The main session's pending requests, and the one `?hitl=` names, show at the end of its transcript. Its messages go through Mainloop's record exactly as the regular composer's do (`POST /sessions/{session_id}/message`), so the conversation is one record either way. The regular thread below stays in use when the session is not live, while the main input is locked (a provider switch), or after the live view's "Use the chat view" until the page is reloaded; `?live=1` forces the live view for local work. A main session keeps the runtime it was created with, so after its Agent moves to the SDK runner only a new native Session is live (a restart, `POST /sessions/{session_id}/restart`, replaces it on the next message and keeps the record). Until then the live view finds no runner and offers the chat view.

### Composer

- The composer accepts a pasted image (clipboard paste on the text box) or a dropped one (drag onto the input bar), read into memory as base64 immediately and shown as a thumbnail strip above the input row, each with a remove control, before send. An unsupported format or an over-size file is refused inline with a short reason; the real backend limits are mirrored on the client so a refusal never needs a round trip. Attached files are a separate affordance (see Files below).
- The send button (`↵`, named "Send message") and Enter send once there is text, an image, or both; a send with only images carries an empty `message`.
- The chat view's composer is drawn as the live view's is, so the main thread looks the same in either view: one bordered box holding the `❯` mark, the text and the send button, with the session controls and the model and effort line on one row below it. Its placeholder is "Message, or / for commands" where it offers slash commands and "Message" where it does not. An empty thread says "No messages yet."
- A send shows the pasted images in the optimistic bubble at once, from what the composer already has in memory, while the upload and the chat send both round-trip; the real message (echoed back with the same images) replaces the bubble once the conversation lists it, the same way the text-only bubble already worked. A refused send puts the images back in the composer alongside the text.
- A sent message's images render as a small gallery under its text in the transcript, decoded straight from the stored base64 — not through the Markdown renderer, which still never loads an image from message text (its own `img` renders only the alt text, for messages from an untrusted writer); a pasted-image attachment is Mainloop's own structured data, not text the agent wrote, so it is rendered directly.
- The main thread's chat view, a worker session's chat (`SessionChatSlot`) and the live view's composer all take a pasted or dropped image; the first two share `Composer` and `ThreadBody` (`allowImages`), the live view has its own box and shares the same paste handling and thumbnail strip (`useImageAttachments`). Files (below) are offered on the first two only.
- The live view (the main thread or a session whose agent runs the SDK runner) shows a sent message as before, with one more line, `⎿ 1 image attached`, under it: the runner echoes the text only, so the count is kept from the send and carried onto the echoed row. The thumbnails are not kept in the live transcript; a reload shows the text without the line. A send with only images shows an empty `❯` row. How the runner echoes an image-only message is not measured, so that row may show twice until a live proof.
- Sending is the same as for files: the images upload first, one request each, and the send carries their ids; a retry of the same message does not upload them again.

## Files

Status: **implemented**, proven by tests against a scratch PostgreSQL, the fake kagent and MSW, with
fictional files. **Not measured** against a live kagent or a live provider: whether each native
harness reads a non-image A2A file part is unverified (see "What the agent receives"). Pasted images
above are a separate path (`message_images`).

Both directions use one table, `message_files` (bytea, as `message_images` is; there is no object
store), and one set of limits:

- **Types:** `application/pdf`, `text/plain`, `text/csv`, `text/markdown`, `application/json`. Anything else is `422`.
  The file's name must be a plain name (at most 200 characters, no path separator or control character).
- **Size:** at most 10 MiB decoded. The upload is JSON with base64 data, so `POST /sessions/{id}/files` alone has a larger
  request body cap (about 14 MiB); every other route keeps the 8 MiB cap, and a larger body is `413`.
  A device-signed request is still held to the general cap. Multipart or streaming upload is a follow-up, not part of this.
- **Count:** at most 5 files on one message.

### Owner to agent

- `POST /sessions/{session_id}/files` uploads one file, `{"name", "media_type", "data": "<base64>"}`, to a session of the owner's:
  the main session's id (from `GET /main-thread`) or a worker's. It answers `{"id", "name", "media_type", "size_bytes"}`. The upload is
  unattached until a message claims it. A session may hold 10 unclaimed uploads (50 MiB) at once; an upload nobody
  claims within a day is deleted the next time that session uploads. A session that is not the owner's is `404`.
- `POST /chat` takes `file_ids` and `POST /sessions/{session_id}/message` takes `file_ids`: the uploads to attach, in order, claimed in
  the same transaction as the message. An id that is unknown, another session's, or claimed by another message is `422`
  and nothing is recorded; repeating the same message id repeats the same claim. `message` may be empty when a file is attached.
  A message with files is never a steer, even with `steer: true`.
- `Message.files` lists a message's files (`id`, `name`, `media_type`, `size_bytes`, `direction`), without the bytes, on
  `GET /conversations/{id}` and `GET /sessions/{id}/conversation`. `GET /sessions/{session_id}/files/{file_id}` returns one file
  with its bytes (`data`, base64) for the web client to save as a download; an upload nothing has claimed is `404`.

### What the agent receives

The turn's text names each attached file (name, type, size). A text file of 64 KiB or less is written into the turn's text between
marker lines, so the agent reads it whatever its harness does with file parts. A PDF, a larger text file, or one that is not valid UTF-8 is
sent as an A2A file part (raw bytes with the name and media type) next to the text, built in `server/internal/kagent` like an
image part. Whether a harness hands a PDF part to its model is the harness's job and is unverified; the text note names the file either way.

### Agent to owner: `share_file`

`share_file` is an MCP tool every live agent holds (main, supervisors, task children and workspace agents). Its arguments are `request_id`, `name`,
`media_type`, `content` and `encoding` (`utf8`, the default, or `base64`). The content travels inside the tool call, so a shared file is
at most 1 MiB; a session may share at most 50 files (100 MiB). It stores the file as a `to_owner` row with an assistant
message, `Shared a file.`, in the calling agent's own session, and publishes a `session:message` event so an open page re-reads.
It is idempotent per `request_id`: the same request with the same content returns the first result (`replayed`), and
different content is refused. The owner sees the message with a download chip in that session's conversation: the main thread for
main, the session page for a worker. The file is served only through the owner's authenticated API; the bytes are saved by the client
as a download (`Content-Type` of the saved file is the stored type, never rendered inline by Mainloop).

### Composer and transcript

- Both the main composer and a worker session's composer show an attach button (paperclip) and accept a dropped document. An image dropped
  on the main composer still goes to the image strip. A picked file shows as a chip with its name and size and a remove control, sent
  with the message; an unsupported type, an empty or over-size file and a sixth file are refused inline. A file alone is enough to send.
  The button is off until the thread's session is known (the main thread before it has been read).
- A file the owner attached shows as a plain chip in the optimistic bubble, and as a download chip once the conversation lists the
  message. A refused send puts the files back in the composer. A file in a message from the agent shows the same way.

## Conversation history

- User and assistant messages persist across page reloads.
- The native session remains authoritative for provider history and context management; Mainloop mirrors observed messages and delivery receipts.
- The main session keeps one kagent Session until kagent deletes it (for example after its idle TTL); then the next message starts a new one, see Sessions. Context length is managed by the provider's native auto-compaction, which is configured per harness outside Mainloop; Mainloop does not rotate the session or ask it to write out state. The first message to each kagent Session, the first ever, one after a provider switch, or one after kagent deleted the Session, carries the context block and the recent completed conversation (see the provider section); later messages go as written.

## Delegating tasks

- Main sends a project's work to the project's standing supervisor with `supervisor_send` ([project supervisor](project-supervisor.md)) and creates other durable supervisor tasks (ops, research) through `delegate`; each supervisor may create direct children in its inherited project/tree. Children cannot delegate further. The line naming main's role in its first message says so (guidance v7). Since guidance v8 that line also tells main to make a repository a project with `project_propose`, which the owner approves from one Needs-you card ([onboarding proposals](projects.md#onboarding-proposals)); existing main sessions get it with their next message. Guidance v9 shortened the line to what the tool descriptions do not already say. Guidance v10 names the owner scope of `remember` ([owner memory](owner-memory.md)); main's context block also carries the owner's memory after the guidance. Guidance v12 adds to main's role line that research and multi-step work go async through `delegate`, `supervisor_send` or `follow_up`, never as a blocking foreground subagent, with the reply linking each task at once ([delegation](delegation.md#main-async)). Guidance v13 puts the owner's instructions ([owner instructions](owner-instructions.md)) in main's context block after the guidance and before the owner's memory, in place of agent dotfiles.
- Explicit progress and result reports persist against their task attempt and queue notifications to the current authorized parent and main. Busy parents use the existing delivery ledger.
- `task_get`, `task_list` and `task_history` inspect stored progress without native turns. Task cancellation uses the shared service; retry/reassign remain unavailable until handoff is installed.
- Native turn completion creates no automatic report or task success. Coding success requires verified merged publication; coordination completion requires explicit success, no live children and confirmed runtime settlement.
- In agent text, a markdown link to `/tasks/<task id>` opens that task's page in the app. Other links work only for http, https and mailto and open in a new tab. The standing guidance tells agents to write tasks this way (see [delegation](delegation.md)).
- See [delegation](delegation.md) for inputs, scope and restart behavior.

## Identity and policy

The identity strip shows the native agent, the kagent Agent and Session with its runtime state, model, turn count, and delivery states. Tool identity comes from a per-binding credential reference injected by kagent's credential path; the native agent receives a placeholder, not the bearer. MCP discovery and calls use the binding role and persisted grant together. The main thread manages topics, pending intent and its durable task trees. Task supervisors and children can report their own current attempt and read scoped task history; children cannot delegate or inspect siblings. A newly created owner workspace can call `whoami` and `open_pull_request` within its stored project and branch scope. Merge tools remain behind the existing enablement gates. Ordinary owner workspace grants do not provide topic writes, reports or delegation. Delegated workspace grants additionally supply task tools within their persisted task scope; coordination grants never supply repository authority. Ordinary standalone and retained legacy workspace bindings stay ungranted. Inputs are validated and policy failures return tool errors. Terminal, archived and revoked bindings cannot authenticate. An MCP tool write re-reads the caller's credential `FOR SHARE` inside its transaction and requires it to be published, so a revoke waits for an in-flight write and a write after the revoke is refused (`unauthorized`). Every write tool in the contract writes inside such a transaction (a test calls each one with a revoked credential and checks that no table changed, and fails for a tool that is not classified as a write or read-only). A tool's reads are not guarded, and a revoke that waits on a tool transaction holding other locks can deadlock with it, in which case Postgres aborts one side.
The dedicated MCP origin exposes `/mcp` and the isolated `/mcp/merge-approval` tool surface; merge tools remain disabled pending the [merge enablement gates](pull-requests.md#enablement-remains-separate). REST verifies its caller ([authentication](authentication.md)) and, until a deployment enforces
that, relies on the required NetworkPolicy isolation documented in the architecture guide. The channel is
implemented with fake-backed tests; the joint gateway proof (native agent to MCP through the gateway,
blocked connections) passed on a Cilium cluster and needs a NetworkPolicy-enforcing CNI to repeat.

## Initial installation and history boundary

New main and child sessions retain their coordination grants, and new owner workspaces enroll
only through the normal workspace creation path. Existing `agent` workspaces stay ungranted, and
observed standalone sessions still receive no binding or credential. An unresolved create keeps its original grant and
credential-reference contract. Existing native history is not rewritten or transferred.

A definitively failed initial child start is terminal and revokes tool identity through durable
Secret cleanup. An uncertain creation/readiness/deletion outcome is reconciled before startup
is abandoned; the brief remains unsent, and Mainloop never starts a second writer to recover it.
Pending creation is retried with the persisted creation request ID, and pending disposal with
the existing native Session ID. Observation alone does not advance these lifecycle operations.
Identity is revoked only after confirmed absence or settled deletion; unrelated pending
lifecycle operations defer startup disposal. A durable disposal intent and the brief's send
claim are mutually exclusive across control-plane processes.
Failures after creation/readiness, including a standing-context read before the brief's send
claim, follow the same durable disposal path. They leave the brief unsent and the child
nonterminal until the reserved actor is confirmed absent or disposed. Only a proven
pre-reservation create rejection can fail startup directly.
A failed main-thread delivery remains recoverable independently of child startup failure.

## Native structured input

Pending native HITL requests are discovered without an open chat through the background
observer. Chat and inbox consumers use the same request reference and dedicated owner
response route; a normal chat message is not a structured approval. See
[HITL discovery and continuation](merge-policy.md#background-discovery-and-structured-continuation).
The main thread and session chats show the same structured-input card as the inbox. Cards
refresh while mounted and visible, with a nominal four-second interval. Tool batches require an explicit approve/reject
choice for every call; rejections may include a reason. Questions show single/multiple choices
or free text when choices are empty/null. Answers use the dedicated HITL route, never the
ordinary chat composer or generic queue response route.

A recorded answer disables further decisions. Delivery uncertainty, stale observations,
unavailable continuations and server-disabled writes are visible separately from task activity.
Refreshing reads status; it never replays a decision. An unconfirmed browser submission remains
locked until a receipt is observed. A newer request gets fresh controls keyed to its own ID.
Claude rejection reasons are included in the denial message; Codex reasons are saved but its
runtime receives rejection only. An unknown leaf provider makes no reason-delivery claim.
Valid questions render for any provider, without claiming native Claude Ask User support.

Verified aliases link to the selected continuation card. Bound requests link to the original
conversation; observed standalone requests explicitly state when no Mainloop conversation
exists. Agent-supplied request data is escaped text, and unknown fields remain inspectable.
See [inbox](inbox.md) and [project policy](projects.md).

## Go/React status

Implemented in `web/src/features/chat` against the contract (`GET /main-thread`,
`GET /conversations/{id}`, `POST /chat`). It has not run against the Go server yet; tests use
MSW fixtures typed from `api/openapi.yaml`.

- The main thread is the only chat surface. There is no session picker, no thread replies, no
  zoom, and no fallback to an older conversation list.
- A send shows the message at once. If the backend refuses it, the bubble goes away and the
  text returns to the box; once it is recorded, a later failure to refresh does not undo it. The
  bubble stays until the conversation lists the recorded message, matched on the response's
  `delivery_message_id` (the native backend returns no message body), or its `message.id`.
- A send that gets no reply (no response) is checked before its text goes back. The deliveries are
  read again just before the send, so a delivery recorded earlier is not counted. After the lost
  reply the thread is read again. Only a new user delivery counts: reports and other sources do not.
  A new user delivery is this message only when the conversation holds a user message under that
  delivery's id whose text matches the sent text (both trimmed). Then the notice says the message
  was recorded, the box clears, and the message shows in the conversation. If no new user delivery
  landed, one more read after a short delay checks for a delivery still being recorded; the send
  stays locked and no message is resent. If that also finds none, the text returns to the box.
  If a read fails, or a new user delivery's conversation cannot be read or holds no
  matching message, the text also returns to the box, and the notice says Mainloop could not confirm
  whether the message was recorded. The text match cannot tell this message from another client's
  message with the same text sent in the same moment, so that case can read as recorded.
- The box is locked until the thread has loaded, so early typing cannot land in the wrong draft.
- Drafts are kept per conversation in `sessionStorage`. Only a recorded composer send clears
  its draft; Retry leaves whatever is in the box alone.
- **Implemented:** a suggestion chip, or **Ask Mainloop** on an agent's row (its button, or the row menu from a right-click or Shift+F10), opens the main chat with the composer prefilled, for example `Start a task in <project full name>: `. There is no **New task** button. The text goes in the box once, unsent, with the caret at its end; if the box already holds a draft, the prefill goes before it. The prefill rides in the `prefill` search parameter and is removed from the URL once the composer has taken it, so a refresh does not prefill again. It works the same in the live view and the chat view: the prefill waits until the main thread has loaded, so it goes to whichever composer is then shown (before, the live view's composer never took it, and the text was lost). A task page's **I fixed it, retry** and **Answer in chat** use the same route. No task is created until the owner sends the message.
- A conversation that fails to load shows a recovery message, even when it has no messages yet.
- While a turn is in flight the thread is re-read every two seconds, for six minutes from when
  the turn was first seen in flight, as a fallback to the `session:message` event. The
  conversation is read once more when the turn ends. Reads pause while the tab is hidden.
- Pending requests of the main session and `?hitl=<id>` render through the `features/hitl`
  approval card, inside an error boundary so a failing card cannot take the thread down. They sit
  at the end of the conversation, after the newest message, and scroll with it: the message list
  is the only scroll in the centre column. The cards sit after the conversation log, not in it, so a
  screen reader does not announce their every change. While the owner is at the bottom, new messages
  keep the view there, and a card that fills in is brought into view from its top. Once the owner
  works inside a card (**Show all**, **Request data**), its growth moves nothing until the next
  message. "Keep the view there" means resting on the newest message, not on the end of the cards: a
  tall card after the reply never pushes the reply out of view. The view shows the newest message from
  its top when it fits the pane, or its bottom edge while a longer reply is written, unless the owner
  scrolled up on purpose. The scroll-to-newest button goes to that same place.
- The thread lists only the requests still waiting on the owner, plus the ones answered in this
  browser until reload. A request that was already decided when its card appears (delivered,
  approved, rejected, answered elsewhere or expired) is one closed line, such as "▸ Rejected:
  home-tools-approval secure_control · 2d ago", and opens to the whole card on a tap. A decision still
  on its way (recorded, sending, uncertain) is not folded. The same holds for a card opened by
  `?hitl=`, the inbox or the health page. A card that was waiting when it appeared stays whole after
  it is answered, so its receipt is the owner's feedback.
- An empty thread shows suggestion chips inside its empty state (**What needs me?**,
  **Start a task in <first project>**, **What's running?**, **Pause a schedule**). Each fills the
  composer, unsent. They go once the thread has a message.
- The native identity strip in the header details is supplied by the sessions slice.
- A stalled turn (no task activity past its allowance, see [orchestration health](orchestration-health.md#stalled-turns)) shows the turn recovery panel instead of leaving only the spinner: "No activity for 25m. It may still finish. Stop or restart?" (with "while a tool runs" when the last event started a tool call), a **stop** button, and **restart session** when the thread is restartable. A stalled turn stays separate from a failed one: the next task event clears the panel, and nothing is resent. The owner also gets an attention item for it. Tested with MSW only.
- A failed stop on the main thread shows the turn recovery panel below the conversation, with **restart session** behind an in-app confirmation that says the native context is lost (see [sessions](sessions.md#react-status)). The stop error now carries the server's reason. Tested with MSW only.
