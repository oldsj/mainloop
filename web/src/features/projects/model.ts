/**
 * Pure rules for the projects UI: which rows the boundary keeps, how a failed call reads, how a
 * workspace request is built, and the merge-policy wording. Free of React, so each rule has a unit
 * test without a router or a query client.
 */
import { z } from 'zod';
import { ApiError, TaskApiError, type components } from '@/api';
import { contractEnum } from '@/lib/contractEnum';

type Schemas = components['schemas'];
export type MergePolicy = Schemas['MergePolicy'];
export type Project = Schemas['Project'];
export type ProjectDetail = Schemas['ProjectDetail'];
export type MergePolicyView = Schemas['MergePolicyView'];
export type WorkspaceLifecycle = Schemas['WorkspaceLifecycle'];
type PullRequest = Schemas['ProjectPRSummary'];
export type Commit = Schemas['CommitSummary'];
export type AgentKind = 'claude' | 'codex';

/** A response that breaks the contract in a way the page cannot show around, such as a bad project. */
export class ContractError extends Error {}

const text = z.string();
const MERGE_POLICIES = contractEnum<MergePolicy>()(['auto', 'approval']);
const SESSION_STATUSES = contractEnum<Schemas['SessionStatus']>()([
  'pending',
  'active',
  'idle',
  'superseded',
  'completed',
  'failed',
  'cancelled',
  'waiting_on_user'
]);
const OBSERVED_STATES = contractEnum<Schemas['WorkspaceObservedState']>()([
  'running',
  'suspending',
  'suspended',
  'resuming',
  'failed',
  'unknown'
]);
const PUBLICATION_MODES = contractEnum<WorkspaceLifecycle['publication_mode']>()([
  'read_only',
  'branch'
]);
const PUBLICATION_REASONS = contractEnum<NonNullable<WorkspaceLifecycle['publication_reason']>>()([
  'default_branch',
  'protected_branch',
  'missing_metadata',
  'no_grant',
  'disabled'
]);
const NATIVE_PROVIDERS = contractEnum<Schemas['ProviderProfile']['native_provider']>()([
  'claude',
  'codex'
]);

/*
 * Each schema checks every field the UI reads from that row, so a row that would break a read is
 * dropped and the rest still render. Each one is declared against the generated type it names, so
 * a contract change that renames or retypes a checked field fails tsc here. A field a schema does
 * not check is not guaranteed by it: a row's type is its schema's output, which lists only the
 * checked fields, and components read only those.
 */
export const projectRowSchema = z.object({
  id: z.string().min(1),
  full_name: z.string().min(1),
  html_url: text,
  description: text.nullable(),
  // Empty until GitHub metadata arrives. The row stays listed; the workspace form waits for the branch.
  default_branch: z.string(),
  avatar_url: text.nullable(),
  open_pr_count: z.number().int().nonnegative(),
  merge_policy: z.enum(MERGE_POLICIES)
}) satisfies z.ZodType<
  Pick<
    Project,
    | 'id'
    | 'full_name'
    | 'html_url'
    | 'description'
    | 'default_branch'
    | 'avatar_url'
    | 'open_pr_count'
    | 'merge_policy'
  >
>;
export type ProjectRow = z.output<typeof projectRowSchema>;

/** The policy view is one object, not a list, so a bad one fails the section rather than being dropped. */
export const mergePolicyViewSchema = z.object({
  writes_enabled: z.boolean(),
  merge_policy: z.enum(MERGE_POLICIES),
  merge_policy_version: z.number().int(),
  protected_globs: z.array(text)
}) satisfies z.ZodType<
  Pick<
    MergePolicyView,
    'writes_enabled' | 'merge_policy' | 'merge_policy_version' | 'protected_globs'
  >
>;

export type WorkerLimit = Schemas['WorkerLimit'];

/** The range the server accepts for a project's own limit. */
export const WORKER_LIMIT_MIN = 1;
export const WORKER_LIMIT_MAX = 100;

/** One object, not a list, so a bad one fails the section rather than being shown half-read. */
export const workerLimitSchema = z.object({
  project_id: text,
  max_workers: z.number().int().nullable(),
  default_max_workers: z.number().int(),
  effective_max_workers: z.number().int(),
  global_max_workers: z.number().int(),
  workers_running: z.number().int()
}) satisfies z.ZodType<WorkerLimit>;

/**
 * The most workers the project can run at once. Its own limit (or the default) and the owner-wide
 * limit both apply; the server's effective limit is already the smaller of the two.
 */
export function workerBound(view: WorkerLimit): number {
  return view.effective_max_workers;
}

/** How often the count is read again while workers run: a slot can be freed with no event. */
export const WORKER_LIMIT_POLL_MS = 60_000;

export type ProjectHarness = Schemas['ProjectHarness'];

/** One object, not a list, so a bad one fails the section rather than being shown half-read. */
export const projectHarnessSchema = z.object({
  harness: text.nullable(),
  harnesses: z.array(text)
}) satisfies z.ZodType<ProjectHarness>;

/** The project's Harness in words; none means the provider's own workspace. */
export function harnessText(harness: string | null): string {
  return harness === null ? 'None: the provider’s default workspace' : harness;
}

/** "2 of 6 workers running", the line the project page leads its tasks with. */
export function workersRunningText(view: WorkerLimit): string {
  const bound = workerBound(view);
  return `${view.workers_running} of ${bound} ${bound === 1 ? 'worker' : 'workers'} running`;
}

/** Where the project's limit comes from: its own value, or the default. */
export function workerLimitSourceText(view: WorkerLimit): string {
  return view.max_workers === null
    ? `This project uses the default limit of ${view.default_max_workers}.`
    : `This project’s own limit is ${view.max_workers}. The default is ${view.default_max_workers}.`;
}

/**
 * The owner-wide limit, said louder when it is the one that binds: the project asks for more than
 * it. It is shared, so other projects' workers count against it too.
 */
export function workerLimitGlobalText(view: WorkerLimit): string {
  const all = view.global_max_workers;
  const asked = view.max_workers ?? view.default_max_workers;
  return asked > all
    ? `The limit across all projects is ${all}, which is lower, so at most ${all} run here. It is shared, so workers in other projects can hold this one back sooner.`
    : `The limit across all projects (${all}) applies as well. It is shared, so workers in other projects can hold this one back sooner.`;
}

/** The whole number a typed limit stands for, or null when it is not one the server accepts. */
export function parseWorkerLimit(input: string): number | null {
  const typed = input.trim();
  if (!/^\d+$/.test(typed)) return null;
  const value = Number(typed);
  return value >= WORKER_LIMIT_MIN && value <= WORKER_LIMIT_MAX ? value : null;
}

export type SupervisorSettings = Schemas['SupervisorSettings'];
export type SupervisorChoice = Schemas['SupervisorSettingsUpdate'];
type Profile = Schemas['ProviderProfile'];

/** One object, not a list, so a bad one fails the section rather than being shown half-read. */
export const supervisorSettingsSchema = z.object({
  project_id: text,
  provider_profile_id: text.nullable(),
  model: text.nullable(),
  effort: text.nullable(),
  effective_provider_profile_id: text,
  allowed_models: z.array(text),
  allowed_effort_levels: z.array(text),
  operation_id: text.nullable()
});

/** The project's own three choices, as the form starts from them. */
export function supervisorChoice(view: SupervisorSettings): SupervisorChoice {
  return {
    provider_profile_id: view.provider_profile_id,
    model: view.model,
    effort: view.effort
  };
}

/** A provider's name as the owner knows it, or its id before the profiles have been read. */
export function providerName(profiles: readonly Profile[], id: string): string {
  return profiles.find((profile) => profile.id === id)?.display_name ?? id;
}

/**
 * The provider a draft would run on, when it can be told: the one chosen, or with none chosen the
 * project's default. The view names the default only while the project is on it (then it is the
 * provider in force), so for a project with its own provider the default is not known here.
 */
export function draftProvider(view: SupervisorSettings, draft: SupervisorChoice): string | null {
  if (draft.provider_profile_id !== null) return draft.provider_profile_id;
  return view.provider_profile_id === null ? view.effective_provider_profile_id : null;
}

export interface SupervisorOptions {
  /** Null when the draft's provider cannot be told: only "Default" can be chosen then. */
  models: { id: string; label: string }[] | null;
  efforts: string[] | null;
}

/**
 * The models and effort levels the draft's provider offers. For the provider in force they are the
 * server's own lists, the ones a save is checked against. For another provider chosen in the form
 * and not yet saved they are that provider's profile. A choice the lists do not have is kept in its
 * own picker, marked, so it is never dropped unseen.
 */
export function supervisorOptions(
  view: SupervisorSettings,
  draft: SupervisorChoice,
  profiles: readonly Profile[]
): SupervisorOptions {
  const provider = draftProvider(view, draft);
  if (provider === null) return { models: null, efforts: null };
  const profile = profiles.find((candidate) => candidate.id === provider);
  const inForce = provider === view.effective_provider_profile_id;
  const modelIds = inForce ? view.allowed_models : (profile?.models.map((model) => model.id) ?? []);
  const efforts = inForce ? view.allowed_effort_levels : (profile?.effort_levels ?? []);
  const label = (id: string) => profile?.models.find((model) => model.id === id)?.label ?? id;
  const models = modelIds.map((id) => ({ id, label: label(id) }));
  if (draft.model !== null && !modelIds.includes(draft.model)) {
    models.push({ id: draft.model, label: `${draft.model} (not offered)` });
  }
  return {
    models,
    efforts:
      draft.effort !== null && !efforts.includes(draft.effort)
        ? [...efforts, draft.effort]
        : [...efforts]
  };
}

/**
 * The draft after the owner picks another provider: a model or effort the new provider does not
 * offer goes back to the default, since the server would refuse it.
 */
export function withProvider(
  view: SupervisorSettings,
  draft: SupervisorChoice,
  providerId: string | null,
  profiles: readonly Profile[]
): SupervisorChoice {
  const next: SupervisorChoice = { ...draft, provider_profile_id: providerId };
  const provider = draftProvider(view, next);
  if (provider === null) return { ...next, model: null, effort: null };
  const profile = profiles.find((candidate) => candidate.id === provider);
  const inForce = provider === view.effective_provider_profile_id;
  const models = inForce ? view.allowed_models : (profile?.models.map((model) => model.id) ?? []);
  const efforts: readonly string[] = inForce
    ? view.allowed_effort_levels
    : (profile?.effort_levels ?? []);
  return {
    ...next,
    model: next.model !== null && models.includes(next.model) ? next.model : null,
    effort: next.effort !== null && efforts.includes(next.effort) ? next.effort : null
  };
}

/** The profiles a supervisor can run on: enabled, with a supervisor agent. Any other is refused. */
export function supervisorProfiles(profiles: readonly Profile[] | undefined): Profile[] {
  return (profiles ?? []).filter((profile) => profile.enabled && profile.agents.supervisor);
}

/** Why a change to the supervisor's settings was refused, in words, by the server's reason code. */
const SUPERVISOR_REFUSALS: Record<string, string> = {
  operation_pending:
    'The supervisor is already restarting or changing provider. Try again when that has finished.',
  task_settling: 'The supervisor is still starting or stopping. Try again in a moment.',
  model_unavailable: 'That provider does not offer the model chosen.',
  effort_unavailable: 'That provider does not offer the effort chosen.',
  provider_unknown: 'That provider is not one Mainloop knows.',
  provider_disabled: 'That provider is disabled.',
  provider_role_unavailable: 'That provider cannot run a supervisor.',
  project_not_found: 'This project no longer exists.'
};

/** What a refused save says. The hourly limit names its number when the server sent it. */
export function supervisorRefusalText(error: unknown): string {
  if (error instanceof TaskApiError && error.reason) {
    if (error.reason === 'handoff_limit') {
      const limit = error.detail && 'limit' in error.detail ? error.detail.limit : undefined;
      return typeof limit === 'number'
        ? `The supervisor has been restarted ${limit} times in the last hour, which is the limit. Try again later.`
        : 'The supervisor has been restarted as often as it may be in an hour. Try again later.';
    }
    const known = SUPERVISOR_REFUSALS[error.reason];
    if (known) return known;
  }
  return failureText(error);
}

/** Whether the draft differs from what the project has saved. */
export function supervisorChanged(view: SupervisorSettings, draft: SupervisorChoice): boolean {
  return (
    draft.provider_profile_id !== view.provider_profile_id ||
    draft.model !== view.model ||
    draft.effort !== view.effort
  );
}

/** Whether saving the draft would move the supervisor to another provider, which restarts it. */
export function changesProvider(view: SupervisorSettings, draft: SupervisorChoice): boolean {
  if (draft.provider_profile_id === view.provider_profile_id) return false;
  const provider = draftProvider(view, draft);
  return provider === null || provider !== view.effective_provider_profile_id;
}

export const pullRequestRowSchema = z.object({
  number: z.number().int(),
  title: text,
  author: text,
  created_at: text,
  url: text,
  is_mainloop: z.boolean()
}) satisfies z.ZodType<
  Pick<PullRequest, 'number' | 'title' | 'author' | 'created_at' | 'url' | 'is_mainloop'>
>;
export type PullRequestRow = z.output<typeof pullRequestRowSchema>;

export const commitRowSchema = z.object({
  sha: z.string().min(1),
  message: text,
  author: text,
  date: text,
  url: text
}) satisfies z.ZodType<Commit>;
export type CommitRow = z.output<typeof commitRowSchema>;

/** Every session field the project's session rows read, so a row missing one is dropped. */
export const sessionRowSchema = z.object({
  id: z.string().min(1),
  title: text,
  status: z.enum(SESSION_STATUSES),
  needs_owner: z.boolean(),
  created_at: text,
  agent_kind: text.nullable(),
  topic: text.nullable(),
  error: text.nullable(),
  repo_url: text.nullable(),
  parent_session_id: text.nullable()
}) satisfies z.ZodType<
  Pick<
    Schemas['Session'],
    | 'id'
    | 'title'
    | 'status'
    | 'needs_owner'
    | 'created_at'
    | 'agent_kind'
    | 'topic'
    | 'error'
    | 'repo_url'
    | 'parent_session_id'
  >
>;
export type SessionRow = z.output<typeof sessionRowSchema>;

/** The provider fields a session row reads to name its native provider. */
export const providerRowSchema = z.object({
  id: z.string().min(1),
  native_provider: z.enum(NATIVE_PROVIDERS),
  aliases: z.array(text)
}) satisfies z.ZodType<Pick<Schemas['ProviderProfile'], 'id' | 'native_provider' | 'aliases'>>;

/** Every field the workspace badges and the branch list read, so a row missing one is dropped. */
export const workspaceRowSchema = z.object({
  workspace_id: z.string().min(1),
  session_id: z.string().min(1),
  observed_state: z.enum(OBSERVED_STATES),
  detail: text.nullable(),
  publication_mode: z.enum(PUBLICATION_MODES),
  publication_reason: z.enum(PUBLICATION_REASONS).nullable(),
  manifest: z.object({ repo_url: text, branch: text, agent_kind: text }),
  last_activity_at: text.nullable(),
  updated_at: text
}) satisfies z.ZodType<
  Pick<
    WorkspaceLifecycle,
    | 'workspace_id'
    | 'session_id'
    | 'observed_state'
    | 'detail'
    | 'publication_mode'
    | 'publication_reason'
    | 'last_activity_at'
    | 'updated_at'
  > & {
    manifest: Pick<Schemas['WorkspaceManifest'], 'repo_url' | 'branch' | 'agent_kind'>;
  }
>;
export type WorkspaceRow = z.output<typeof workspaceRowSchema>;

/** The rows that pass `schema`, in their original order, typed as the schema's output. Anything else is dropped silently. */
export function keepValid<T>(rows: unknown, schema: z.ZodType<T>): T[] {
  if (!Array.isArray(rows)) return [];
  return rows.flatMap((row: unknown) => {
    const parsed = schema.safeParse(row);
    return parsed.success ? [parsed.data] : [];
  });
}

/** The agent kind a workspace manifest names, or null when it names none this UI knows. */
export function agentKindOf(value: string): AgentKind | null {
  return value === 'claude' || value === 'codex' ? value : null;
}

/** The line shown for a failed call: the backend's own message when it sent one. */
export function failureText(error: unknown): string {
  if (error instanceof ApiError || error instanceof ContractError) return error.message;
  return "Couldn't reach Mainloop. Try again when it's back.";
}

export const POLICY_LABEL: Record<MergePolicy, string> = {
  auto: 'Auto',
  approval: 'Approval required'
};

export const POLICY_EXPLANATION =
  'Auto permits eligible merges after server checks. Approval requires an owner decision. Protected paths always require approval.';

/** The merge policy select is editable only when the server accepts writes and nothing is pending or stale. */
export function canSavePolicy(state: {
  draft: MergePolicy;
  saved: MergePolicy;
  writesEnabled: boolean;
  busy: boolean;
  stale: boolean;
}): boolean {
  return state.writesEnabled && !state.busy && !state.stale && state.draft !== state.saved;
}

/** First line of a commit message, for the commit list. */
export function commitTitle(message: string): string {
  return message.split('\n')[0] ?? '';
}

export function openPrText(count: number): string {
  return `${count} open ${count === 1 ? 'PR' : 'PRs'}`;
}

/** The owner's saved merge policy in words. Used by the section heading and the select. */
export function policyText(view: { merge_policy: MergePolicy }): string {
  return `Current policy: ${POLICY_LABEL[view.merge_policy]}`;
}

export type VerificationMode = Schemas['VerificationMode'];
export type EffectiveVerificationMode = Schemas['EffectiveVerificationMode'];
export type ProjectVerification = Schemas['ProjectVerification'];
const VERIFICATION_MODES = contractEnum<VerificationMode>()(['auto', 'ci', 'hybrid', 'local']);
const EFFECTIVE_MODES = contractEnum<EffectiveVerificationMode>()(['ci', 'hybrid', 'local']);

/** One object, like the merge policy view: a bad one fails the section rather than being dropped. */
export const projectVerificationSchema = z.object({
  mode: z.enum(VERIFICATION_MODES),
  effective_mode: z.enum(EFFECTIVE_MODES),
  source: z.enum(['owner', 'detected', 'default']),
  detection: z
    .object({
      usable: z.boolean(),
      branch: text,
      pr_number: z.number().int().nullish(),
      checks: z.number().int(),
      sources: z.array(text),
      checked_at: text
    })
    .nullable(),
  detect_error: text.nullish()
});

export const VERIFICATION_LABEL: Record<VerificationMode, string> = {
  auto: 'Automatic',
  ci: 'CI',
  hybrid: 'Hybrid',
  local: 'Workspace'
};

export const VERIFICATION_EXPLANATION: Record<EffectiveVerificationMode, string> = {
  ci: 'Agents build and lint what they changed, push, and let CI run every test.',
  hybrid: 'Agents run the tests of what they changed, push, and let CI run the full suite.',
  local: 'Agents run the full checks in their workspace before reporting done.'
};

/** What the project's agents do now, and why. */
export function verificationText(v: z.output<typeof projectVerificationSchema>): string {
  const effective = VERIFICATION_LABEL[v.effective_mode];
  if (v.source === 'owner') return `Heavy checks run in: ${effective}`;
  if (v.source === 'default') return `Heavy checks run in: ${effective} (CI not detected yet)`;
  const d = v.detection;
  const found =
    d && d.usable
      ? `CI found on ${d.pr_number ? `pull request #${d.pr_number}` : d.branch}: ${d.sources.join(', ') || `${d.checks} checks`}`
      : `no CI reported on ${d?.branch ?? 'the default branch'}`;
  return `Heavy checks run in: ${effective} (automatic, ${found})`;
}

export type ProjectInstructions = Schemas['ProjectInstructions'];

/** One object, like the merge policy view: a bad one fails the section rather than being dropped. */
export const projectInstructionsSchema = z.object({
  project_id: text,
  version: z.number().int().nonnegative(),
  text,
  max_bytes: z.number().int().positive(),
  updated_at: text.nullable()
});

export const instructionVersionListSchema = z.object({
  versions: z.array(z.object({ version: z.number().int().positive(), text, created_at: text }))
});

const utf8 = new TextEncoder();

/** The UTF-8 size of text, which is what the server bounds. */
export function utf8Bytes(value: string): number {
  return utf8.encode(value).length;
}

/**
 * What saving a draft would do. The server trims surrounding whitespace before it compares and
 * measures, so the draft is judged the same way: a draft that differs only in surrounding
 * whitespace is unchanged, and the byte count is of the trimmed text.
 */
export function instructionsDraft(draft: string, saved: string, maxBytes: number) {
  const trimmed = draft.trim();
  const bytes = utf8Bytes(trimmed);
  return { bytes, over: bytes > maxBytes, changed: trimmed !== saved };
}

/** The saved instructions' version and age, or that there are none. */
export function instructionsStatus(
  view: { version: number; text: string; updated_at: string | null },
  ago: (iso: string) => string
): string {
  if (view.version === 0) return 'No instructions yet.';
  const when = view.updated_at ? `, saved ${ago(view.updated_at)}` : '';
  if (view.text === '') return `Cleared (version ${view.version}${when}).`;
  return `Version ${view.version}${when}.`;
}

export const INSTRUCTIONS_EXPLANATION =
  "Standing instructions for every agent working on this project, added to each new task's brief. Repository facts such as build commands and code style belong in the repository's AGENTS.md instead.";

export type ProjectMemoryEntry = Schemas['ProjectMemoryEntry'];

const MEMORY_STATES = contractEnum<Schemas['ProjectMemoryState']>()([
  'proposed',
  'active',
  'rejected',
  'withdrawn',
  'forgotten',
  'replaced'
]);
const MEMORY_AUTHORS = contractEnum<ProjectMemoryEntry['author']>()(['main', 'task', 'agent']);

/** Where a project or owner memory entry came from, as the server resolved it. */
export const memorySourceSchema: z.ZodType<Schemas['ProjectMemorySource']> = z.object({
  session_id: text.nullable(),
  task_id: text.nullable(),
  attempt_id: text.nullable(),
  delivery_id: text.nullable(),
  owner_entry_id: text.nullable()
});

export const memoryEntrySchema: z.ZodType<ProjectMemoryEntry> = z.object({
  id: text,
  project_id: text,
  text,
  state: z.enum(MEMORY_STATES),
  author: z.enum(MEMORY_AUTHORS),
  source: memorySourceSchema,
  replaces_id: text.nullable(),
  created_at: text,
  decided_at: text.nullable()
});

/** The memory's totals must parse; a malformed entry is dropped rather than failing the section. */
export const projectMemorySchema = z.object({
  project_id: text,
  entries: z.array(z.unknown()),
  used_bytes: z.number().int().nonnegative(),
  max_bytes: z.number().int().positive(),
  max_entry_bytes: z.number().int().positive()
});

/** Active entries and waiting proposals, each in the server's order (oldest first). */
export function memoryLists(entries: unknown[]) {
  const valid = keepValid(entries, memoryEntrySchema);
  return {
    active: valid.filter((entry) => entry.state === 'active'),
    proposed: valid.filter((entry) => entry.state === 'proposed')
  };
}

/** Who recorded an entry and when, as the owner reads it; an accepted proposal says so. */
export function memoryOrigin(entry: ProjectMemoryEntry, ago: (iso: string) => string): string {
  if (entry.source.owner_entry_id) return `Moved from owner memory, ${ago(entry.created_at)}`;
  const who =
    entry.author === 'main' ? 'By main' : entry.author === 'task' ? 'From a task' : 'From an agent';
  const accepted =
    entry.author !== 'main' && entry.state === 'active' && entry.decided_at
      ? `, accepted ${ago(entry.decided_at)}`
      : '';
  return `${who}, ${ago(entry.created_at)}${accepted}`;
}

export const MEMORY_EXPLANATION =
  "Lessons agents recorded for every later task on this project, added to each new task's brief after the instructions. The main session's entries apply at once; other agents' entries wait for you to accept them.";
