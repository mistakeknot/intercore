# CLI Reference

Complete `ic` command reference, flags, and exit codes.

## Architecture

```
cmd/ic/          CLI entry point + 21 subcommand files (run, dispatch, gate, lock, events, coordination, scheduler, lane, discovery, portfolio, cost, interspect, agency, action, config, publish, route, landed, session, situation, quota)
internal/        30 packages — key ones: db/, state/, dispatch/, phase/, event/, coordination/, scheduler/, lane/, discovery/, portfolio/, budget/, lock/, agency/, redaction/, publish/
lib-intercore.sh Bash wrappers for hooks (45 functions)
```

## CLI Commands

### Core

```
ic init                                    Create/migrate the database
ic health                                  Check DB readable, schema current, disk space
ic version                                 Print CLI and schema versions
ic compat status                           Show legacy temp file vs DB coverage
ic compat check <key>                      Check if key has data in DB
```

### State & Sentinels

```
ic state set <key> <scope> [--ttl=<dur>]   Write JSON (stdin or @filepath)
ic state get <key> <scope>                 Read JSON (exit 0=found, 1=not found)
ic state delete <key> <scope>              Remove a state entry
ic state list <key>                        List scope_ids for a key
ic state prune                             Remove expired state entries
ic sentinel check <name> <scope> --interval=<sec>   Atomic claim (exit 0=allowed, 1=throttled)
ic sentinel reset <name> <scope>           Clear a sentinel
ic sentinel list                           List all sentinels
ic sentinel prune --older-than=<dur>       Remove old sentinels
```

### Dispatch

```
ic dispatch spawn [flags]                  Spawn an agent dispatch (prints ID)
ic dispatch status <id>                    Show dispatch details
ic dispatch list [--active] [--scope=<s>]  List dispatches
ic dispatch poll <id>                      Check liveness, update stats
ic dispatch wait <id> [--timeout=<dur>]    Poll until terminal; at --timeout, kill the worker
ic dispatch kill <id>                      SIGTERM then SIGKILL a dispatch
ic dispatch reconcile <id>                 Append later Flere terminal proof; preserve the original attempt
ic dispatch reconcile [--lease=<dur>]      Record dead agents and release abandoned reservations (signals nothing)
ic dispatch tokens <id> --set --in=N --out=N [--cache=N]   Update token counts
ic dispatch prune --older-than=<dur>       Remove old terminal dispatches
```

`dispatch spawn --run-id=<id>` requires an existing run and binds the dispatch
scope to it. A different `--scope-id` is invalid. Parent scope/depth, stored enforced
budget, stored agent cap, caller concurrency limits, and insertion are checked in
one SQLite write transaction. An advisory budget remains advisory. A configured
legacy budget checker can veto enforced admission but cannot replace the stored
budget. Active work can still consume tokens after admission; admission is not a
reservation of an estimated token allotment.

Stored `kernel.global_max_dispatches` and `kernel.max_spawn_depth` limits apply
in that same transaction and cannot be relaxed by caller flags. Invalid stored
limits fail admission. A scoped retry must still reference an existing run and
rechecks stored limits; it preserves the original depth while reserving a new
attempt. This includes `dispatch retry --escalate`; Flere and indeterminate
attempts are ineligible for either retry path. Retry, token, and kill rejections
return exit 1 and a structured reason under `--json`; unexpected storage errors
remain exit 2. Terminal Flere usage cannot be overwritten through `dispatch tokens`.
Host timeout or cancellation records a failed indeterminate Flere attempt;
later proof can be appended through reconciliation.

`dispatch spawn --timeout` is not enforced by `ic`: it is stored on the dispatch
and passed to `dispatch.sh --timeout`, and the wrapper enforces it. A wrapper
that ignores it leaves the agent running until it exits or is killed. Only
`dispatch wait --timeout` is a deadline `ic` enforces itself, by killing the
worker at expiry.

Dead agents and abandoned reservations do not stay active. `dispatch status <id>`,
`dispatch list --active` and `dispatch reconcile` (no id) record the outcome of an
unsupervised dispatch whose process has exited, as `poll` does, proved by its
birth identity and never by the bare PID. `dispatch list --active` and
`dispatch reconcile` also cancel a `spawned` row that never started a process once
it is older than the lease (default 10 minutes; `dispatch reconcile --lease=<dur>`
overrides it), which frees the cap slot it held. `dispatch status <id>` never
rewrites a row that has no process. A row with no recorded birth identity (a
legacy row) is left alone. The reservation check repeats inside the write
transaction, so a spawn that starts its process first is never cancelled.
`dispatch retry` creates exactly such a reservation row, and the caller must start
the process inside the lease. Supervised dispatches are never touched: their
supervisor is the only writer of their outcome.

`run rollback` stops the agent processes of the run's unsupervised active
dispatches, signalling the whole process group as `dispatch kill` does and only
after the recorded birth identity proves the process is still the admitted one,
before it records them cancelled. A process whose identity cannot be proved is
not signalled; its row is recorded failed with an indeterminate outcome.
Supervised dispatches get a `run_rollback` intent instead.

Spawn requires host process inspection before starting a child. On macOS this
includes `kern.proc.pid`, `kern.proc.all`, and `kern.bootsessionuuid`. A sandbox
denying these queries receives `process_identity_unavailable` (exit 1, structured
under `--json`); there is no weaker fallback. Hooks, CLI callers, and application
hosts must supply that permission in their actual execution context. No hook in
this package grants permissions or moves execution out of a caller's sandbox.

For a supported host invocation, prepare the explicit Flere executable/profile
as described in Clavain's `docs/guides/flere-worker.md`, then run from a normal
host terminal or application supervisor with process inspection permission:

```bash
cd "$PROJECT_ROOT"
ic --json dispatch spawn --run-id="$RUN_ID" --type=flere \
  --project="$PWD" --prompt-file="$PROMPT_FILE" --model="$FLERE_MODEL" \
  --sandbox=read-only --dispatch-sh="$CLAVAIN_SOURCE/scripts/dispatch.sh"
```

Running that command inside a restricted agent tool does not move it to the
host. A `process_identity_unavailable` rejection requires a permitted host
supervisor; changing policy, disabling checks, or retrying the same context
does not provide that permission.

Spawn records a versioned host birth identity in existing state under
`dispatch.process`, scoped by dispatch ID. Darwin uses the boot-session UUID and
the recorded fork time, so calendar changes do not change the birth. On macOS and
Linux, detached kill requires matching birth, PID, and group before signalling.
Group members observed before signalling can prove continued group ownership
after the leader exits during that termination call. A leader already gone before
inspection is collected; this does not prove cleanup of its orphaned descendants.

A successfully read different birth proves the original process exited: poll,
wait, and kill collect its evidence without signalling the new PID owner. Missing,
invalid, or legacy unversioned identities, denied inspection, and lost membership
do not prove exit. Cancellation then records an indeterminate failure and reports
`process_identity_unverified`; wait returns the terminal dispatch and exit 1.
Such attempts cannot automatically retry. Pruning an attempt also removes its
identity, while retained attempts keep theirs. These are host/application checks,
not an atomic operating-system handle for a Unix group; identities are rechecked
before each signal. Windows uses a creation-time-validated process handle and
TerminateProcess; Go does not implement sending os.Interrupt on Windows.

`--type=flere` forwards to Clavain's explicit fixed worker. It requires a run,
reviewed executable/profile, and a provider/model. It uses application-level
canonical-root read-only enforcement. Completion requires the host receipt bound
to this dispatch attempt and the native session's user/final assistant entries.
Missing or inconsistent evidence yields `failed` with
`failure_class=worker_outcome_indeterminate`; output text does not establish
success. No Flere attempt is automatically retried. Reconciliation appends an
event without rewriting the terminal attempt or granting task acceptance.

`dispatch spawn --scheduled` persists the complete spawn configuration. Queue
insertion grants no admission: execution must enter `dispatch.Spawn` again,
which reads current policy in the admission transaction. The scheduler library
requires an explicit executor; `scheduler.DispatchExecutor` decodes stored
options, invokes admission, collects terminal evidence, and disables replay.
Hosts own queue loading and persistence hooks. There is no scheduler daemon
consumer in this repository, so this is not live automatic scheduling proof.
Legacy queued snake_case maps are rejected rather than silently losing fields;
new `scheduler submit` records use the complete typed representation.

### Run

```
ic run create --project=<dir> --goal=<text> [--complexity=N] [--scope-id=S] [--phases='[...]'] [--token-budget=N] [--budget-warn-pct=N] [--budget-enforce] [--max-agents=N] [--actions='{}']
ic run status <id>                         Show run details
ic run advance <id> [--priority=N] [--disable-gates] [--skip-reason=S]
ic run phase <id>                          Print current phase (scripting)
ic run list [--active] [--scope=S] [--portfolio]  List runs
ic run events <id>                         Phase event audit trail
ic run cancel <id>                         Cancel a run
ic run current [--project=<dir>]           Print active run ID for project
ic run set <id> [--complexity=N] [--auto-advance=bool] [--force-full=bool] [--max-dispatches=N]
ic run skip <id> <phase> [--reason=<text>] [--actor=<name>]   Pre-skip a phase
ic run rollback <id> --to-phase=<phase> --reason=<text> [--dry-run]   Workflow rollback
ic run rollback <id> --layer=code [--phase=<p>] [--format=json|text]  Code rollback metadata
ic run tokens <id> [--project=<dir>] [--json]   Token aggregation across dispatches
ic run budget <id> [--json]                Check budget thresholds (exit 1=exceeded)
ic run agent add <run> --type=<t> [--name=<n>] [--dispatch-id=<id>]
ic run agent list <run>                    List agents for a run
ic run agent update <id> --status=<s>      Update agent status (active|completed|failed)
ic run artifact add <run> --phase=<p> --path=<f> [--type=<t>]
ic run artifact list <run> [--phase=<p>]   List artifacts for a run
ic run action add <run> --phase=<p> --command=<cmd> [--args=<json>] [--mode=<m>] [--type=<t>] [--priority=N]
ic run action list <run> [--phase=<p>]     List actions for a run
ic run action update <run> --phase=<p> --command=<cmd> [--args=<json>]
ic run action delete <run> --phase=<p> --command=<cmd>
```

### Gate

```
ic gate check <run_id> [--priority=N]      Dry-run gate evaluation (exit 0=pass, 1=fail)
ic gate override <run_id> --reason=<text>  Force-advance past a failed gate
ic gate rules [--phase=<p>]                Display gate rules table
```

### Lock (filesystem-only, no SQLite)

```
ic lock acquire <name> <scope> [--timeout=<dur>] [--owner=<id>]
ic lock release <name> <scope> [--owner=<id>]
ic lock list                               List all held locks
ic lock stale [--older-than=<dur>]         List stale locks
ic lock clean [--older-than=<dur>]         Remove stale locks (PID-liveness check)
```

### Events

```
ic events tail <run_id> [--consumer=<name>] [--follow] [--since-phase=N] [--since-dispatch=N] [--limit=N] [--poll-interval=<dur>]
ic events tail --all [flags]               Tail events across all runs
ic events record --source=<s> --type=<t> --payload=<json> [--run=<id>] [--session=<id>] [--project=<dir>]
  Sources: interspect, review, coordination, intent
  Payload validated per source (see below)
ic events cursor list                      List consumer cursors
ic events cursor reset <consumer>          Reset a consumer cursor
```

**`events record` payload requirements:**

| Source | Required fields | Notes |
|--------|----------------|-------|
| `interspect` | `agent_name` | Optional: `override_reason`, `context` |
| `review` | `finding_id`, `agents` (map), `resolution`, `chosen_severity`, `impact` | `--type` must be `disagreement_resolved` or `execution_defect` |
| `coordination` | `lock_id`, `owner`, `pattern`, `scope` | Optional: `reason` |
| `intent` | `intent_type`, `bead_id`, `idempotency_key` | Optional: `success` (bool), `error_detail` |

### Coordination (SQLite-backed, v20)

```
ic coordination reserve --owner=<o> --scope=<s> --pattern=<p> [--type=file_reservation|named_lock|write_set] [--ttl=<sec>] [--exclusive] [--reason=<text>] [--dispatch=<id>] [--run=<id>]
ic coordination release <id>               Release by lock ID
ic coordination release --owner=<o> --scope=<s>   Release by owner+scope
ic coordination check --scope=<s> --pattern=<p> [--exclude-owner=<o>]   Check for conflicts (exit 0=clear, 1=conflict)
ic coordination list [--scope=<s>] [--owner=<o>] [--type=<t>] [--active]
ic coordination sweep                      Expire TTL-based locks
ic coordination transfer <id> --to=<new-owner>   Transfer lock ownership
```

### Scheduler (v19)

```
ic scheduler submit --prompt-file=<f> --project=<dir> [--type=codex] [--session=<name>] [--name=<label>] [--priority=N]
ic scheduler status <job-id>               Check job status
ic scheduler stats                         Queue stats by status
ic scheduler list [--status=pending]       List jobs
ic scheduler cancel <job-id>               Cancel a job
ic scheduler pause                         Pause processing
ic scheduler resume                        Resume processing
ic scheduler prune --older-than=<dur>      Clean completed jobs
```

### Lane (v13)

```
ic lane create --name=<n> [--type=standing|arc] [--description=<d>]
ic lane list [--active] [--status=<s>]     List lanes
ic lane status <id-or-name>                Show lane details + members
ic lane close <id-or-name>                 Close a lane
ic lane events <id-or-name>                Lane event history
ic lane sync <id-or-name>                  Sync lane membership
ic lane members <id-or-name>               List bead members
ic lane velocity [--window=<days>]         Compute starvation/throughput scores
```

### Discovery (v9)

```
ic discovery submit --source=<s> --source-id=<id> --title=<t> [--score=<0-1>] [--summary=<s>] [--url=<u>] [--metadata=@<file>] [--embedding=@<file>]
ic discovery status <id> [--json]
ic discovery list [--source=<s>] [--status=<s>] [--tier=<t>] [--limit=N]
ic discovery score <id> --score=<0.0-1.0>
ic discovery promote <id> --bead-id=<bid> [--force]
ic discovery dismiss <id>
ic discovery feedback <id> --signal=<type> [--data=@<file>] [--actor=<name>]
ic discovery profile [--json]
ic discovery profile update --keyword-weights=<json> --source-weights=<json>
ic discovery decay --rate=<0.0-1.0> [--min-age=<sec>]
ic discovery rollback --source=<s> --since=<unix-ts>
ic discovery search --embedding=@<file> [--source=<s>] [--min-score=<f>] [--limit=N]
```

### Cost

```
ic cost reconcile <run_id> --billed-in=N --billed-out=N [--dispatch=<id>] [--source=<s>]
ic cost list <run_id> [--limit=N]
```

### Interspect

```
ic interspect record --agent=<name> --type=<type> [--run=<id>] [--reason=<text>] [--context=<json>] [--session=<id>] [--project=<dir>]
ic interspect query [--agent=<name>] [--since=<id>] [--limit=N]
```

### Portfolio

```
ic run create --projects=<p1>,<p2> --goal=<text> [--max-dispatches=N]
ic portfolio dep add <id> --upstream=<path> --downstream=<path>
ic portfolio dep list <id>
ic portfolio dep remove <id> --upstream=<path> --downstream=<path>
ic portfolio relay <id> [--interval=2s]
ic portfolio order <id>                    Topological build order (deterministic)
ic portfolio status <id>                   Per-child readiness with blocked-by details
```

### Situation

Unified observation layer for OODARC loops.

```
ic situation snapshot                      JSON snapshot of all active runs, dispatches, events, queue depth
ic situation snapshot --run=<id>           Scoped to a specific run (includes budget)
ic situation snapshot --events=50          Control event history depth (default: 20)
```

### Config & Agency

```
ic config set <key> <value>                Set kernel config (global_max_dispatches, max_spawn_depth)
ic config get <key>                        Get kernel config value
ic config list [--verbose]                 List all kernel config values
ic agency load <stage|all> --run=<id> --spec-dir=<path>
ic agency validate <file> | --all --spec-dir=<path>
ic agency show <stage> --spec-dir=<path>
ic agency capabilities <run-id>
```

### Route

Model routing. Run `ic route` with no subcommand for the full help; exit codes for `decide`: 0 decision, 1 no eligible model, 3 malformed input, 4 constraint violation (the caller must halt, never fall back to a native model setting).

```
ic route decide --class=<c> --role=<r> [--data=<sensitivity>] [--harness=<h>] --registry=<path>
ic route record-evidence --kind=escalation|gate ...   Record an escalation or gate evidence event
ic route model --phase=<p> --category=<c> --agent=<a> [--calibration=<path>]
ic route batch --phase=<p> [--calibration=<path>] <agent1> <agent2> ...
ic route dispatch --tier=<name>                       Resolve a dispatch tier to a model
ic route dispatch --role=<name> [--policy=<path>] [--context-file=<json>] [--effort-override=<level>] [--policy-profile=<name>] [--producer-identity=<id>] [--calibration=<path>] --json
ic route dispatch --type=<name> [--phase=<p>]         Resolve a subagent type to a model
ic route identity --model=<id>                        Canonical model identity for review separation
ic route table [--phase=<p>]                          Full routing table
ic route record --agent=<a> --model=<m> --rule=<r>    Record a routing decision
ic route list [--agent=<a>] [--model=<m>] [--limit=N]
```

### Goal

```
ic goal create --title=<t> --project=<dir> --condition=<text>|--condition-file=<f> [--charter=<text>] [--bead=<id>] [--complexity=N] [--force]
ic goal show <id>
ic goal list [--project=<dir>] [--status=<s>]
ic goal close begin <id> [--owner=<o>] [--run=<id>] [--ttl=<sec>]   Take the close lease (prints JSON with a fence; ttl default 1800)
ic goal close step <id> --fence=<N> [--name=<step>]                 Stamp a close step
ic goal close finish <id> --fence=<N>
ic goal close release <id> --fence=<N>
ic goal audit [--project=<dir>] [--dormant-after=<sec>]   (default 604800, seven days)
ic goal lint-condition --text=<text>|--file=<f>       Check a condition for a stated bar
ic goal successor <id> --ref=<bead-or-goal-or-text>   Record what continues a goal
```

### Autonomy

```
ic autonomy status                         Declared delegation level and what it derives
```

### Landed

```
ic landed record --commit=<sha> --project=<dir> [--branch=<b>] [--dispatch=<id>] [--run=<id>] [--bead=<id>] [--session=<id>] [--files=N] [--insertions=N] [--deletions=N]
ic landed list [--project=<dir>] [--bead=<id>] [--run=<id>] [--session=<id>] [--since=<rfc3339>] [--limit=N] [--include-reverted]
ic landed revert --commit=<sha> --project=<dir> --reverted-by=<sha>
ic landed summary [--project=<dir>] [--bead=<id>] [--since=<rfc3339>] [--days=N]
```

### Session

```
ic session start --session=<id> --project=<dir> [--agent-type=<t>] [--model=<m>] [--metadata=<json>]
ic session attribute --session=<id> [--project=<dir>] [--bead=<id>] [--run=<id>] [--phase=<p>]
ic session end --session=<id>
ic session current --session=<id> [--project=<dir>]
ic session list [--project=<dir>] [--session=<id>] [--active-only] [--since=<ts>] [--limit=N]
ic session tokens --session=<id> [--input=N] [--output=N] [--cache-creation=N] [--cache-read=N] [--project=<dir>]
```

### Receipt

Signed action receipts.

```
ic receipt emit --agent=<id> --model=<m> --content=<s>|--content-hash=<hex> [--parent-run=<id>] [--tool-calls=<json-array>] [--keys=<dir>] [--epoch=<id>]
ic receipt find --agent=<id> --parent-run=<id> --content-hash=<hex>
ic receipt verify <receipt_id> [--keys=<dir>]   Exit 0=valid, 1=not found, 2=bad signature, 3=bad schema, 4=unknown key
ic receipt verify --since=<dur>                  Bulk verify; JSONL summary
ic receipt keygen --agent=<id> [--keys=<dir>] [--epoch=<id>] [--force]   (epoch defaults to the current calendar quarter)
```

### Quota

Unused-quota meter: ingest account-pool samples, detect window resets, and report unspent quota.

```
ic quota observe [--samples=<path>] [--since=<rfc3339>] [--accounts-json=<path>]   Parse samples and record detected resets
ic quota unused [--provider=<p>] [--account=<id>] [--days=N] [--limit=N]           List stored resets and per-window summary
```

`--samples` defaults to `$POOL_QUOTA_DIR/samples.jsonl` when `POOL_QUOTA_DIR` is set, else `~/.local/state/pool-quota/samples.jsonl`. `--since` filters reset timestamps only; earlier observations are still read so a reset just after the cutoff is detected. `--accounts-json` takes `bb pool account list --json` output (an object with an `accounts` array) or a bare array. `--days=0` selects all history. Samples may carry the legacy `sevenDay*` weekly fields; they are used only when no structured weekly window is present.

### Publish

```
ic publish <version>                      Bump to exact version and publish
ic publish --patch                        Auto-increment patch version
ic publish --minor                        Auto-increment minor version
ic publish --auto [--cwd=<d>]             Auto mode (hooks): patch, no prompts
ic publish --dry-run                      Show what would happen
ic publish --patch --scoped               Preserve unrelated local state and peer marketplace checkouts
ic publish init [--name=<name>]           Register plugin in marketplace
ic publish status [--all]                 Show publish state
ic publish doctor [--fix] [--json]        Detect/repair drift
ic publish clean [--dry-run]              Prune orphans, stale versions
```

**Pipeline phases:** discovery -> validation -> bump -> commit plugin -> push plugin -> update marketplace -> sync local -> sync agent-rig.json -> done. Each phase is tracked in SQLite for crash recovery. The agent-rig sync is best-effort: after marketplace sync, checks if the plugin is listed in `os/clavain/agent-rig.json` and adds it to the recommended tier if missing.

`--scoped` retains versioning, validation, plugin and canonical marketplace
commits/pushes, the selected plugin's cache, installed record, hook bridges and
release canary. It skips all peer marketplace synchronization/refresh, global
cache pruning (including orphans and dangling links), cross-repo rig updates and
diagram generation. Peer indexes intentionally remain unchanged and may report
version drift; the immediate release probe checks the canonical marketplace.
Canonical means the checkout selected by normal discovery; outside the monorepo
this can be the Claude Code checkout itself. Inspect the printed path.
No cleanup is scheduled for later. Combine with `--dry-run` to preview the scope.
The default publish pipeline is unchanged. This flag does not bypass dirty-worktree,
approval or release-artifact gates. Normal Git push protection still applies;
the flag does not impose a branch policy.

The canary records scoped mode and the resolved canonical checkout path.
`ic publish rollback <plugin>` honors that record even when invoked elsewhere:
it restores the selected plugin and canonical marketplace without syncing or
refreshing peers. If that checkout is gone, rollback fails instead of using a
peer. Unreadable canary state also fails closed; legacy records without scoped
mode retain the existing rollback behavior.

## Exit Codes

| Code | Meaning | Example |
|------|---------|---------|
| 0 | Success / allowed / found | `ic state get` returns payload |
| 1 | Expected negative result | `ic sentinel check` throttled, `ic coordination check` conflict |
| 2 | Unexpected error | Invalid JSON, DB corruption |
| 3 | Usage error | Missing required argument |

## Global Flags

- `--db=<path>` -- Database path (default: `.clavain/intercore.db`, auto-discovered)
- `--busy-timeout=<dur>` -- SQLite busy timeout (default: 5s)
- `--timeout=<dur>` -- Deadline for `dispatch spawn`, `dispatch wait` and `lock acquire`, wherever it appears on the command line; for every other command it is still accepted as the busy timeout, and `--busy-timeout` wins if both are given
- `--verbose` -- Verbose output
- `--json` -- JSON output (must appear before subcommand)
