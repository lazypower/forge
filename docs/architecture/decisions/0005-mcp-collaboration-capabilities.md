# ADR 0005: Add collaboration tools and composable MCP capability scopes

- Status: Proposed
- Date: 2026-12-21
- Decision owner: Forge maintainer
- Depends on: [ADR 0002](0002-native-semantic-mcp.md),
  [ADR 0004](0004-safe-mcp-work-planning.md)
- Will partially supersede upon acceptance: ADR 0002's rejection of
  MCP-specific OAuth scopes and its deferral of comment mutations; ADR 0004's
  two exact consent profiles and its deferral of MCP scope beyond work planning

## Context

The native MCP endpoint exposes pull request inspection (ADR 0002) and the
work-planning vocabulary (ADR 0004). Agents that work a forge day to day also
need four generic operations that neither decision covers:

- find issues and pull requests in a repository;
- read and post comments on them;
- add and remove labels; and
- re-run a failed Actions workflow run.

Without them, an MCP client must fall back to a separate REST adapter holding a
general credential, which is the arrangement ADR 0002 set out to replace. The
fallback credential is not audience-bound, carries no per-installation consent,
and produces no MCP receipt.

These operations are forge semantics, not orchestration semantics. A label is a
label whether a human, a triage bot, or a scheduler sets it. What a particular
label means to a particular consumer stays with that consumer.

ADR 0004 grants authority through two exact profiles: `Read`
(`read:repository`) and `Work Planning`
(`read:repository write:issue write:repository`). Extending that model to the
new operations fails in two ways:

- Forge's access-token scopes are too coarse to separate the operations.
  Labels, comments, and planning all fall under `write:issue`; re-running
  Actions and planning both fall under `write:repository`. No set of existing
  scopes can grant "comment but not plan" or "re-run CI but not edit issues".
- Each new combination would need another exact profile. Profiles multiply
  with every capability, and each one duplicates a scope set that the grant
  already records.

ADR 0002 rejected MCP-specific scopes "unless a future semantic operation
cannot be safely bounded by the existing model". That condition now holds.
ADR 0004 also made MCP credentials audience-bound: an MCP token cannot
authorize REST, and a general token cannot authorize MCP. A new scope therefore
caps only MCP tools and cannot widen any other Forge interface.

## Decision

### Capability scopes

An MCP grant scope is the read baseline plus any subset of enabled capability
scopes:

| Scope | Permits |
| --- | --- |
| `read:repository` | Every read tool. Always present. |
| `work:plan` | `work_plan.begin`, `work_item.revise`, `work_plan.revise` |
| `issue:label` | `issue.label` |
| `issue:comment` | `issue.comment` |
| `actions:rerun` | `actions_run.rerun` |

A capability scope names one class of forge mutation. It never names an agent,
client, harness, or workflow, and Forge attaches no meaning to who holds it.

Forge canonicalizes the set with `read:repository` first and capabilities in
the order of the table above. It rejects empty, duplicate, unknown, or disabled
members, and any set missing `read:repository`, at every point ADR 0004 checks
scope: authorization, code exchange, refresh, token verification, bootstrap,
metadata, and challenges.

The grant's canonical scope string is the only authority record. The named
profiles and the stored receipt profile are removed rather than kept beside it.
Receipts already store the exact scope.

Scopes only cap a credential. Every call still rechecks repository state, unit
state, and native permissions, as ADR 0004 requires.

MCP grants no longer carry `write:issue` or `write:repository`. A grant issued
under the old Work Planning scope fails verification, and its holder
re-consents with `read:repository work:plan`. Consistent with ADR 0004, Forge
adds no alias, grant migration, or dual-read path.

### Consent

The consent page lists the read baseline and each requested capability with a
one-line description of what it allows. It keeps ADR 0004's statement of what
MCP cannot do: push or merge code, administer repositories, or run agents.

Changing the scope set remains a new consent decision that replaces the
previous grant and invalidates its credential lineage. The Applications page
shows the granted capabilities in place of a profile name.

### Operator enablement

Each capability is independently default-off:

| Setting | Enables |
| --- | --- |
| `WORK_MUTATION_ENABLED` | `work:plan` and its tools (unchanged) |
| `ISSUE_COLLABORATION_ENABLED` | `issue:label`, `issue:comment`, and the issue read tools |
| `ACTIONS_RERUN_ENABLED` | `actions:rerun` and `actions_run.rerun` |

A disabled capability is neither advertised in Protected Resource Metadata nor
grantable. An established grant that names a later-disabled capability stays
valid but exercises only its enabled members, so disabling one capability never
removes a client's read access or its other capabilities. Re-enabling restores
what the principal already consented to. Tool discovery stays instance-scoped and permission-neutral, as in
ADR 0004: tools are listed by operator enablement, never by the caller's grant.

### Tools

Read tools accept any authenticated MCP credential, including the read-only PAT
fallback:

| Tool | Purpose |
| --- | --- |
| `issue.search` | Bounded keyword, state, kind, and label search over one repository's issues and pull requests |
| `issue_comment.list` | Bounded page of one issue's or pull request's comments |
| `label.list` | Labels available to one repository, including organization labels |

Mutation tools require OAuth, the matching capability, client attribution, and
current native permission:

| Tool | Capability | Native authority | Idempotency |
| --- | --- | --- | --- |
| `issue.label` | `issue:label` | Issue or pull request write | Durable receipt |
| `issue.comment` | `issue:comment` | Existing comment authority; locked issues respected | Durable receipt |
| `actions_run.rerun` | `actions:rerun` | Actions write | Finished-run precondition |

`issue.label` and `issue.comment` reuse ADR 0004's receipt store, attribution,
and post-commit effect sequencing. A retried call with the same idempotency key
replays the recorded outcome and never posts a second comment. The receipt
links the Issue artifact and, for comments, the comment event, so provenance
renders on the timeline as it does for work mutations.

`actions_run.rerun` acts only on a finished run and returns `unchanged` for a
run that is still queued or running, including when a concurrent call starts
the same re-run first. A retry while the re-run is active is therefore a no-op.
A retry that arrives after the re-run has itself finished starts another
attempt; the cost is bounded CI time under Forge's per-run attempt cap, with no
data effect, so the tool takes no receipt. Exact-once re-run would need a
caller-supplied expected attempt, which waits on a run-inspection tool. The
re-run is recorded natively against the authenticated principal.

All tools invoke the same services as the web and REST interfaces, use the
shared executor budget, bound their output, and return `unavailable` for both
nonexistent and unreadable targets.

## Consequences

### Benefits

- An agent can triage, discuss, and recover CI through one audience-bound,
  per-installation, consented credential.
- Consent can be narrowed to the operations a client needs. A commenting client
  no longer holds planning authority, and a CI-recovery client no longer holds
  issue authority.
- Adding a mutation class later adds one capability scope and one consent line,
  not another profile.
- One authority answers "what may this credential do": the canonical scope
  string.

### Costs and risks

- Existing Work Planning grants stop working at cutover and must re-consent.
- MCP now has scope names that do not exist elsewhere in Forge. Audience binding
  keeps them from affecting other interfaces, but operators must learn them.
- Label and comment mutations widen the receipt store's write volume.
- `issue.search` and `issue_comment.list` add read load proportional to agent
  activity; the shared executor budget is the only limiter until per-principal
  rate limiting exists.

## Alternatives considered

### Add more exact profiles

Rejected. Every useful combination becomes a profile, and each duplicates the
scope set the grant already records.

### Reuse Forge access-token scopes as the capability unit

Rejected. They cannot separate labeling from commenting from planning, or
re-running CI from planning, which is the separation this decision exists to
provide.

### One scope per tool

Rejected for now. Read tools carry no mutation risk and share the baseline.
Each current capability maps to one mutation class; splitting further would add
consent lines without a case that needs the separation.

### Encode consumer workflows as tools

Rejected. Tools such as "queue for review" or "hand off to an agent" would make
Forge interpret one consumer's conventions. Forge exposes the native operation;
consumers own what a label or comment means to them.

### Continue using an external REST adapter for these operations

Rejected for the reasons in ADR 0002: a general, non-audience-bound credential,
no per-installation consent, and no MCP receipt.

## Acceptance criteria

An implementation conforms when:

- grant scopes are `read:repository` plus any subset of enabled capabilities,
  canonicalized and validated at every ADR 0004 scope check;
- the profile concept and stored receipt profile are removed, and legacy Work
  Planning grants fail verification;
- each mutation tool requires OAuth, its capability, client attribution, and
  current native permission, and PAT credentials never invoke one;
- `issue.label` and `issue.comment` replay on same-key retry without a second
  native effect;
- `actions_run.rerun` returns `unchanged` for an unfinished run;
- read tools do not disclose issues, pull requests, or comments the principal
  cannot read;
- each setting in the enablement table controls exactly its capability and
  tools; and
- consent and the Applications page describe capabilities, not profiles.

## Deferred decisions

- Review submission, merge, and code mutation through MCP.
- Comment editing and deletion.
- Label creation and management.
- Actions run inspection, log retrieval, and cancellation through MCP, and an
  expected-attempt precondition for exact-once re-run.
- Cross-repository search.
- Per-principal rate limiting.
