import type { components } from '@/api/schema.gen';
import type { Session } from '@/lib/contract';

type Schemas = components['schemas'];
export type ProjectFixture = Schemas['Project'];
export type DetailFixture = Schemas['ProjectDetail'];
export type PolicyFixture = Schemas['MergePolicyView'];
export type VerificationFixture = Schemas['ProjectVerification'];
export type InstructionsFixture = Schemas['ProjectInstructions'];
export type MemoryFixture = Schemas['ProjectMemory'];
export type MemoryEntryFixture = Schemas['ProjectMemoryEntry'];
export type WorkspaceFixture = Schemas['WorkspaceLifecycle'];

export const REPO_URL = 'https://github.com/acme/widgets';

export function project(overrides: Partial<ProjectFixture> = {}): ProjectFixture {
  return {
    id: 'project-a',
    user_id: 'dev-user',
    merge_policy: 'auto',
    merge_policy_version: 1,
    owner: 'acme',
    name: 'widgets',
    full_name: 'acme/widgets',
    description: 'Widget things',
    default_branch: 'main',
    avatar_url: 'https://avatars.githubusercontent.com/u/1?v=4',
    html_url: REPO_URL,
    created_at: '2026-01-01T00:00:00Z',
    last_used_at: '2026-01-02T00:00:00Z',
    metadata_updated_at: null,
    open_pr_count: 1,
    open_issue_count: 0,
    supervisor: null,
    max_workers: null,
    ...overrides
  };
}

export function pullRequest(overrides: Partial<Schemas['ProjectPRSummary']> = {}) {
  return {
    number: 42,
    title: 'Add the widget cache',
    state: 'open',
    author: 'octocat',
    created_at: '2026-01-03T00:00:00Z',
    updated_at: '2026-01-03T00:00:00Z',
    url: 'https://github.com/acme/widgets/pull/42',
    is_mainloop: false,
    ...overrides
  };
}

export function commit(overrides: Partial<Schemas['CommitSummary']> = {}) {
  return {
    sha: 'abcdef1234567890',
    message: 'Fix the widget lookup\n\nLong body that is not shown.',
    author: 'octocat',
    date: '2026-01-04T00:00:00Z',
    url: 'https://github.com/acme/widgets/commit/abcdef1234567890',
    ...overrides
  };
}

export type SupervisorSettingsFixture = Schemas['SupervisorSettings'];

/** A project whose supervisor runs on the default provider (Claude), with nothing of its own set. */
export function supervisorSettings(
  overrides: Partial<SupervisorSettingsFixture> = {}
): SupervisorSettingsFixture {
  return {
    project_id: 'project-a',
    provider_profile_id: null,
    model: null,
    effort: null,
    effective_provider_profile_id: 'claude-default',
    allowed_models: ['claude-sonnet-5', 'claude-opus-5'],
    allowed_effort_levels: ['low', 'medium', 'high', 'xhigh', 'max'],
    operation_id: null,
    ...overrides
  };
}

export type WorkerLimitFixture = Schemas['WorkerLimit'];

/** A project on the default limit of 6, under an owner-wide 20, with two workers running. */
export function workerLimit(overrides: Partial<WorkerLimitFixture> = {}): WorkerLimitFixture {
  return {
    project_id: 'project-a',
    max_workers: null,
    default_max_workers: 6,
    effective_max_workers: 6,
    global_max_workers: 20,
    workers_running: 2,
    ...overrides
  };
}

export type HarnessFixture = Schemas['ProjectHarness'];

/** A project on no Harness, with two declared. */
export function harness(overrides: Partial<HarnessFixture> = {}): HarnessFixture {
  return {
    harness: null,
    harnesses: ['mainloop-dev', 'widgets-gpu'],
    ...overrides
  };
}

export function policy(overrides: Partial<PolicyFixture> = {}): PolicyFixture {
  return {
    writes_enabled: false,
    merge_policy: 'auto',
    merge_policy_version: 3,
    protected_globs: ['k8s/**', 'docs/specs/**'],
    protected_globs_version: 3,
    ...overrides
  };
}

export function workspace(overrides: Partial<WorkspaceFixture> = {}): WorkspaceFixture {
  return {
    workspace_id: 'ws-1',
    session_id: 'sess-1',
    publication_mode: 'branch',
    publication_reason: null,
    observed_state: 'running',
    detail: null,
    manifest: {
      repo_url: REPO_URL,
      ref: 'main',
      branch: 'feature/widgets',
      depth: 0,
      agent_kind: 'claude',
      dev: { ports: [], idle_timeout_minutes: 30 }
    },
    last_activity_at: null,
    updated_at: '2026-01-05T00:00:00Z',
    ...overrides
  } as WorkspaceFixture;
}

export function detail(overrides: Partial<DetailFixture> = {}): DetailFixture {
  return {
    project: project(),
    open_prs: [pullRequest()],
    recent_commits: [commit()],
    sessions: [] as Session[],
    ...overrides
  };
}

export function verification(overrides: Partial<VerificationFixture> = {}): VerificationFixture {
  return {
    mode: 'auto',
    effective_mode: 'hybrid',
    source: 'detected',
    detection: {
      usable: true,
      branch: 'main',
      sha: '0123456789abcdef0123456789abcdef01234567',
      checks: 4,
      sources: ['github-actions'],
      checked_at: '2026-11-01T12:00:00Z'
    },
    ...overrides
  };
}

export function instructions(overrides: Partial<InstructionsFixture> = {}): InstructionsFixture {
  return {
    project_id: 'project-a',
    version: 0,
    text: '',
    max_bytes: 8192,
    updated_at: null,
    ...overrides
  };
}

export function memoryEntry(overrides: Partial<MemoryEntryFixture> = {}): MemoryEntryFixture {
  return {
    id: 'mem-1',
    project_id: 'project-a',
    text: 'The owner reviews UI on a phone.',
    state: 'active',
    author: 'main',
    source: {
      session_id: 'main-1',
      task_id: null,
      attempt_id: null,
      delivery_id: 'd-1',
      owner_entry_id: null
    },
    replaces_id: null,
    created_at: '2026-11-01T12:00:00Z',
    decided_at: '2026-11-01T12:00:00Z',
    ...overrides
  };
}

export function memory(overrides: Partial<MemoryFixture> = {}): MemoryFixture {
  return {
    project_id: 'project-a',
    entries: [],
    used_bytes: 0,
    max_bytes: 4096,
    max_entry_bytes: 500,
    ...overrides
  };
}
