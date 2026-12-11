-- intercore schema v1
-- Schema version tracked via PRAGMA user_version (no separate table)

CREATE TABLE IF NOT EXISTS state (
    key         TEXT NOT NULL,
    scope_id    TEXT NOT NULL,
    payload     TEXT NOT NULL,
    updated_at  INTEGER NOT NULL DEFAULT (unixepoch()),
    expires_at  INTEGER,
    PRIMARY KEY (key, scope_id)
);

CREATE INDEX IF NOT EXISTS idx_state_scope ON state(scope_id, key);
CREATE INDEX IF NOT EXISTS idx_state_expires ON state(expires_at) WHERE expires_at IS NOT NULL;

CREATE TABLE IF NOT EXISTS sentinels (
    name        TEXT NOT NULL,
    scope_id    TEXT NOT NULL,
    last_fired  INTEGER NOT NULL DEFAULT (unixepoch()),
    PRIMARY KEY (name, scope_id)
);

-- v2: dispatch tracking
CREATE TABLE IF NOT EXISTS dispatches (
    id              TEXT NOT NULL PRIMARY KEY,
    agent_type      TEXT NOT NULL DEFAULT 'codex',
    status          TEXT NOT NULL DEFAULT 'spawned',
    project_dir     TEXT NOT NULL,
    prompt_file     TEXT,
    prompt_hash     TEXT,
    output_file     TEXT,
    verdict_file    TEXT,
    pid             INTEGER,
    exit_code       INTEGER,
    name            TEXT,
    model           TEXT,
    sandbox         TEXT DEFAULT 'workspace-write',
    sandbox_spec    TEXT,
    sandbox_effective TEXT,
    timeout_sec     INTEGER,
    turns           INTEGER DEFAULT 0,
    commands        INTEGER DEFAULT 0,
    messages        INTEGER DEFAULT 0,
    input_tokens    INTEGER DEFAULT 0,
    output_tokens   INTEGER DEFAULT 0,
    cache_hits      INTEGER,
    created_at      INTEGER NOT NULL DEFAULT (unixepoch()),
    started_at      INTEGER,
    completed_at    INTEGER,
    verdict_status  TEXT,
    verdict_summary TEXT,
    error_message   TEXT,
    scope_id        TEXT,
    parent_id       TEXT,
    base_repo_commit TEXT,
    retry_count      INTEGER NOT NULL DEFAULT 0,
    conflict_type    TEXT,
    quarantine_reason TEXT,
    spawn_depth       INTEGER NOT NULL DEFAULT 0,
    parent_dispatch_id TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_dispatches_status ON dispatches(status) WHERE status IN ('spawned', 'running');
CREATE INDEX IF NOT EXISTS idx_dispatches_scope ON dispatches(scope_id) WHERE scope_id IS NOT NULL;

-- v11: merge intent records (transactional outbox for git+SQLite coordination)
CREATE TABLE IF NOT EXISTS merge_intents (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    dispatch_id     TEXT NOT NULL,
    run_id          TEXT,
    base_commit     TEXT NOT NULL,
    patch_hash      TEXT,
    status          TEXT NOT NULL DEFAULT 'pending',
    result_commit   TEXT,
    conflict_files  TEXT,
    error_message   TEXT,
    created_at      INTEGER NOT NULL DEFAULT (unixepoch()),
    completed_at    INTEGER
);
CREATE INDEX IF NOT EXISTS idx_merge_intents_status ON merge_intents(status) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS idx_merge_intents_dispatch ON merge_intents(dispatch_id);

-- v3: phase state machine (runs + events)
CREATE TABLE IF NOT EXISTS runs (
    id              TEXT NOT NULL PRIMARY KEY,
    project_dir     TEXT NOT NULL,
    goal            TEXT NOT NULL,
    status          TEXT NOT NULL DEFAULT 'active',
    phase           TEXT NOT NULL DEFAULT 'brainstorm',
    complexity      INTEGER NOT NULL DEFAULT 3,
    force_full      INTEGER NOT NULL DEFAULT 0,
    auto_advance    INTEGER NOT NULL DEFAULT 1,
    created_at      INTEGER NOT NULL DEFAULT (unixepoch()),
    updated_at      INTEGER NOT NULL DEFAULT (unixepoch()),
    completed_at    INTEGER,
    scope_id        TEXT,
    metadata        TEXT,
    phases          TEXT,
    token_budget    INTEGER,
    budget_warn_pct INTEGER DEFAULT 80,
    parent_run_id   TEXT,
    max_dispatches  INTEGER DEFAULT 0,
    budget_enforce  INTEGER DEFAULT 0,
    max_agents      INTEGER DEFAULT 0,
    gate_rules      TEXT,
    goal_id         TEXT
);
CREATE INDEX IF NOT EXISTS idx_runs_status ON runs(status) WHERE status = 'active';
CREATE INDEX IF NOT EXISTS idx_runs_parent ON runs(parent_run_id) WHERE parent_run_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_runs_goal ON runs(goal_id) WHERE goal_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS phase_events (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id          TEXT NOT NULL REFERENCES runs(id),
    from_phase      TEXT NOT NULL,
    to_phase        TEXT NOT NULL,
    event_type      TEXT NOT NULL DEFAULT 'advance',
    gate_result     TEXT,
    gate_tier       TEXT,
    reason          TEXT,
    envelope_json   TEXT,
    created_at      INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX IF NOT EXISTS idx_phase_events_run ON phase_events(run_id);

-- v4: run tracking (agents + artifacts)
CREATE TABLE IF NOT EXISTS run_agents (
    id          TEXT NOT NULL PRIMARY KEY,
    run_id      TEXT NOT NULL REFERENCES runs(id),
    agent_type  TEXT NOT NULL DEFAULT 'claude',
    name        TEXT,
    status      TEXT NOT NULL DEFAULT 'active',
    dispatch_id TEXT,
    created_at  INTEGER NOT NULL DEFAULT (unixepoch()),
    updated_at  INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX IF NOT EXISTS idx_run_agents_run ON run_agents(run_id);
CREATE INDEX IF NOT EXISTS idx_run_agents_status ON run_agents(status) WHERE status = 'active';

CREATE TABLE IF NOT EXISTS run_artifacts (
    id          TEXT NOT NULL PRIMARY KEY,
    run_id      TEXT NOT NULL REFERENCES runs(id),
    phase       TEXT NOT NULL,
    path        TEXT NOT NULL,
    type        TEXT NOT NULL DEFAULT 'file',
    content_hash TEXT,
    dispatch_id TEXT,
    status      TEXT NOT NULL DEFAULT 'active',
    created_at  INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX IF NOT EXISTS idx_run_artifacts_run ON run_artifacts(run_id);
CREATE INDEX IF NOT EXISTS idx_run_artifacts_phase ON run_artifacts(run_id, phase);

-- v5: dispatch events (event bus)
CREATE TABLE IF NOT EXISTS dispatch_events (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    dispatch_id     TEXT NOT NULL,
    run_id          TEXT,
    from_status     TEXT NOT NULL,
    to_status       TEXT NOT NULL,
    event_type      TEXT NOT NULL DEFAULT 'status_change',
    reason          TEXT,
    envelope_json   TEXT,
    created_at      INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX IF NOT EXISTS idx_dispatch_events_dispatch ON dispatch_events(dispatch_id);
CREATE INDEX IF NOT EXISTS idx_dispatch_events_run ON dispatch_events(run_id) WHERE run_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_dispatch_events_created ON dispatch_events(created_at);

-- v7: interspect evidence events
CREATE TABLE IF NOT EXISTS interspect_events (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id          TEXT,
    agent_name      TEXT NOT NULL,
    event_type      TEXT NOT NULL,
    override_reason TEXT,
    context_json    TEXT,
    session_id      TEXT,
    project_dir     TEXT,
    created_at      INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX IF NOT EXISTS idx_interspect_events_agent ON interspect_events(agent_name);
CREATE INDEX IF NOT EXISTS idx_interspect_events_created ON interspect_events(created_at);
CREATE INDEX IF NOT EXISTS idx_interspect_events_run ON interspect_events(run_id) WHERE run_id IS NOT NULL;

-- v38: first-class L2 agency lifecycle events
CREATE TABLE IF NOT EXISTS agency_events (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id          TEXT,
    agency_name     TEXT NOT NULL,
    event_type      TEXT NOT NULL,
    cycle_id        TEXT NOT NULL,
    stage           TEXT NOT NULL,
    context_json    TEXT NOT NULL DEFAULT '{}',
    idempotency_key TEXT NOT NULL,
    project_dir     TEXT,
    created_at      INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE (agency_name, idempotency_key)
);
CREATE INDEX IF NOT EXISTS idx_agency_events_agency ON agency_events(agency_name, id);
CREATE INDEX IF NOT EXISTS idx_agency_events_run ON agency_events(run_id, id) WHERE run_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_agency_events_created ON agency_events(created_at, id);

-- v24: review events (disagreement resolution pipeline)
-- v28: added event_type column for execution_defect support
CREATE TABLE IF NOT EXISTS review_events (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id            TEXT,
    finding_id        TEXT NOT NULL,
    agents_json       TEXT NOT NULL,
    resolution        TEXT NOT NULL,
    dismissal_reason  TEXT,
    chosen_severity   TEXT NOT NULL,
    impact            TEXT NOT NULL,
    event_type        TEXT NOT NULL DEFAULT 'disagreement_resolved',
    session_id        TEXT,
    project_dir       TEXT,
    created_at        INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX IF NOT EXISTS idx_review_events_finding ON review_events(finding_id);
CREATE INDEX IF NOT EXISTS idx_review_events_created ON review_events(created_at);
CREATE INDEX IF NOT EXISTS idx_review_events_type ON review_events(event_type);

-- v9: discovery pipeline
CREATE TABLE IF NOT EXISTS discoveries (
    id              TEXT PRIMARY KEY,
    source          TEXT NOT NULL,
    source_id       TEXT NOT NULL,
    title           TEXT NOT NULL,
    summary         TEXT NOT NULL DEFAULT '',
    url             TEXT NOT NULL DEFAULT '',
    raw_metadata    TEXT NOT NULL DEFAULT '{}',
    embedding       BLOB,
    relevance_score REAL NOT NULL DEFAULT 0.0,
    confidence_tier TEXT NOT NULL DEFAULT 'low',
    status          TEXT NOT NULL DEFAULT 'new',
    run_id          TEXT,
    bead_id         TEXT,
    discovered_at   INTEGER NOT NULL DEFAULT (unixepoch()),
    promoted_at     INTEGER,
    reviewed_at     INTEGER,
    UNIQUE(source, source_id)
);
CREATE INDEX IF NOT EXISTS idx_discoveries_source ON discoveries(source);
CREATE INDEX IF NOT EXISTS idx_discoveries_status ON discoveries(status) WHERE status NOT IN ('dismissed');
CREATE INDEX IF NOT EXISTS idx_discoveries_tier ON discoveries(confidence_tier);

CREATE TABLE IF NOT EXISTS discovery_events (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    discovery_id    TEXT NOT NULL,
    event_type      TEXT NOT NULL,
    from_status     TEXT NOT NULL DEFAULT '',
    to_status       TEXT NOT NULL DEFAULT '',
    payload         TEXT NOT NULL DEFAULT '{}',
    created_at      INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX IF NOT EXISTS idx_discovery_events_discovery ON discovery_events(discovery_id);
CREATE INDEX IF NOT EXISTS idx_discovery_events_created ON discovery_events(created_at);

-- v29: intent submission audit trail
CREATE TABLE IF NOT EXISTS intent_events (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    intent_type     TEXT NOT NULL,
    bead_id         TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    session_id      TEXT NOT NULL,
    run_id          TEXT,
    success         INTEGER NOT NULL DEFAULT 0,
    error_detail    TEXT,
    created_at      INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX IF NOT EXISTS idx_intent_events_bead ON intent_events(bead_id);
CREATE INDEX IF NOT EXISTS idx_intent_events_created ON intent_events(created_at);

CREATE TABLE IF NOT EXISTS feedback_signals (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    discovery_id    TEXT NOT NULL,
    signal_type     TEXT NOT NULL,
    signal_data     TEXT NOT NULL DEFAULT '{}',
    actor           TEXT NOT NULL DEFAULT 'system',
    created_at      INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX IF NOT EXISTS idx_feedback_signals_discovery ON feedback_signals(discovery_id);

CREATE TABLE IF NOT EXISTS feedback_idempotency (
    idempotency_key TEXT PRIMARY KEY,
    discovery_id    TEXT NOT NULL,
    signal_type     TEXT NOT NULL,
    signal_data     TEXT NOT NULL,
    actor           TEXT NOT NULL,
    signal_id       INTEGER,
    created_at      INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX IF NOT EXISTS idx_feedback_idempotency_discovery ON feedback_idempotency(discovery_id);

CREATE TABLE IF NOT EXISTS interest_profile (
    id              INTEGER PRIMARY KEY CHECK (id = 1),
    topic_vector    BLOB,
    keyword_weights TEXT NOT NULL DEFAULT '{}',
    source_weights  TEXT NOT NULL DEFAULT '{}',
    updated_at      INTEGER NOT NULL DEFAULT (unixepoch())
);

-- v10: portfolio orchestration
CREATE TABLE IF NOT EXISTS project_deps (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    portfolio_run_id    TEXT NOT NULL REFERENCES runs(id),
    upstream_project    TEXT NOT NULL,
    downstream_project  TEXT NOT NULL,
    created_at          INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE(portfolio_run_id, upstream_project, downstream_project)
);
CREATE INDEX IF NOT EXISTS idx_project_deps_portfolio ON project_deps(portfolio_run_id);

-- v13: thematic work lanes
CREATE TABLE IF NOT EXISTS lanes (
    id          TEXT NOT NULL PRIMARY KEY,
    name        TEXT NOT NULL UNIQUE,
    lane_type   TEXT NOT NULL DEFAULT 'standing',  -- 'standing' or 'arc'
    status      TEXT NOT NULL DEFAULT 'active',    -- 'active', 'closed', 'archived'
    description TEXT NOT NULL DEFAULT '',
    intent      TEXT NOT NULL DEFAULT '',           -- strategic intent for autonomous epic execution
    metadata    TEXT NOT NULL DEFAULT '{}',         -- JSON: pollard config, starvation weights
    created_at  INTEGER NOT NULL DEFAULT (unixepoch()),
    updated_at  INTEGER NOT NULL DEFAULT (unixepoch()),
    closed_at   INTEGER
);
CREATE INDEX IF NOT EXISTS idx_lanes_status ON lanes(status) WHERE status = 'active';
CREATE INDEX IF NOT EXISTS idx_lanes_type ON lanes(lane_type);

CREATE TABLE IF NOT EXISTS lane_events (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    lane_id     TEXT NOT NULL REFERENCES lanes(id),
    event_type  TEXT NOT NULL,  -- 'created', 'bead_added', 'bead_removed', 'snapshot', 'closed'
    payload     TEXT NOT NULL DEFAULT '{}',
    created_at  INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX IF NOT EXISTS idx_lane_events_lane ON lane_events(lane_id);
CREATE INDEX IF NOT EXISTS idx_lane_events_created ON lane_events(created_at);

CREATE TABLE IF NOT EXISTS lane_members (
    lane_id     TEXT NOT NULL REFERENCES lanes(id),
    bead_id     TEXT NOT NULL,
    added_at    INTEGER NOT NULL DEFAULT (unixepoch()),
    PRIMARY KEY (lane_id, bead_id)
);
CREATE INDEX IF NOT EXISTS idx_lane_members_bead ON lane_members(bead_id);

-- v14: phase actions (event-driven advancement)
CREATE TABLE IF NOT EXISTS phase_actions (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id      TEXT NOT NULL REFERENCES runs(id),
    phase       TEXT NOT NULL,
    action_type TEXT NOT NULL DEFAULT 'command',
    command     TEXT NOT NULL,
    args        TEXT,
    mode        TEXT NOT NULL DEFAULT 'interactive',
    priority    INTEGER NOT NULL DEFAULT 0,
    created_at  INTEGER NOT NULL DEFAULT (unixepoch()),
    updated_at  INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE(run_id, phase, command)
);
CREATE INDEX IF NOT EXISTS idx_phase_actions_run ON phase_actions(run_id);
CREATE INDEX IF NOT EXISTS idx_phase_actions_phase ON phase_actions(run_id, phase);

-- v15: tamper-evident audit trail
CREATE TABLE IF NOT EXISTS audit_log (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id   TEXT NOT NULL,
    event_type   TEXT NOT NULL,
    actor        TEXT NOT NULL,
    target       TEXT NOT NULL DEFAULT '',
    payload      TEXT NOT NULL DEFAULT '{}',
    metadata     TEXT NOT NULL DEFAULT '{}',
    prev_hash    TEXT NOT NULL DEFAULT '',
    checksum     TEXT NOT NULL,
    sequence_num INTEGER NOT NULL,
    trace_id     TEXT NOT NULL DEFAULT '',
    created_at   INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX IF NOT EXISTS idx_audit_log_session ON audit_log(session_id, sequence_num);
CREATE INDEX IF NOT EXISTS idx_audit_log_event_type ON audit_log(event_type);
CREATE INDEX IF NOT EXISTS idx_audit_log_actor ON audit_log(actor);
CREATE INDEX IF NOT EXISTS idx_audit_log_created ON audit_log(created_at);
CREATE INDEX IF NOT EXISTS idx_audit_log_trace ON audit_log(trace_id) WHERE trace_id != '';

-- v17: cost reconciliation records
CREATE TABLE IF NOT EXISTS cost_reconciliations (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id          TEXT NOT NULL,
    dispatch_id     TEXT,
    reported_in     INTEGER NOT NULL,
    reported_out    INTEGER NOT NULL,
    billed_in       INTEGER NOT NULL,
    billed_out      INTEGER NOT NULL,
    delta_in        INTEGER NOT NULL,
    delta_out       INTEGER NOT NULL,
    source          TEXT NOT NULL DEFAULT 'manual',
    created_at      INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX IF NOT EXISTS idx_cost_recon_run ON cost_reconciliations(run_id);
CREATE INDEX IF NOT EXISTS idx_cost_recon_dispatch ON cost_reconciliations(dispatch_id) WHERE dispatch_id IS NOT NULL;

-- v20: coordination locks (unified file reservations, named locks, write-sets)
CREATE TABLE IF NOT EXISTS coordination_locks (
    id           TEXT PRIMARY KEY,
    type         TEXT NOT NULL CHECK(type IN ('file_reservation', 'named_lock', 'write_set')),
    owner        TEXT NOT NULL,
    scope        TEXT NOT NULL,
    pattern      TEXT NOT NULL,
    exclusive    INTEGER NOT NULL DEFAULT 1,
    reason       TEXT,
    ttl_seconds  INTEGER,
    created_at   INTEGER NOT NULL,
    expires_at   INTEGER,
    released_at  INTEGER,
    dispatch_id  TEXT,
    run_id       TEXT
);
CREATE INDEX IF NOT EXISTS idx_coord_active ON coordination_locks(scope, type)
    WHERE released_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_coord_owner ON coordination_locks(owner)
    WHERE released_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_coord_expires ON coordination_locks(expires_at)
    WHERE released_at IS NULL AND expires_at IS NOT NULL;

CREATE TABLE IF NOT EXISTS coordination_events (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    lock_id    TEXT NOT NULL,
    run_id     TEXT,
    event_type TEXT NOT NULL,
    owner      TEXT NOT NULL,
    pattern    TEXT NOT NULL,
    scope      TEXT NOT NULL,
    reason     TEXT,
    envelope_json TEXT,
    created_at INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX IF NOT EXISTS idx_coord_events_run ON coordination_events(run_id)
    WHERE run_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_coord_events_scope ON coordination_events(scope);

-- v19: scheduler job queue
CREATE TABLE IF NOT EXISTS scheduler_jobs (
    id          TEXT PRIMARY KEY,
    status      TEXT NOT NULL DEFAULT 'pending',
    priority    INTEGER NOT NULL DEFAULT 2,
    agent_type  TEXT NOT NULL DEFAULT 'codex',
    session_name TEXT,
    batch_id    TEXT,
    dispatch_id TEXT,
    spawn_opts  TEXT NOT NULL,
    max_retries INTEGER NOT NULL DEFAULT 3,
    retry_count INTEGER NOT NULL DEFAULT 0,
    error_msg   TEXT,
    created_at  INTEGER NOT NULL,
    started_at  INTEGER,
    completed_at INTEGER,
    -- v41: runner state (see migrations/041_scheduler_runner.sql)
    idempotency_key TEXT,
    not_before      INTEGER NOT NULL DEFAULT 0,
    attempt_seq     INTEGER NOT NULL DEFAULT 0,
    crash_requeues  INTEGER NOT NULL DEFAULT 0,
    claim_token     TEXT,
    lease_epoch     INTEGER,
    retry_policy    TEXT,
    idempotent      INTEGER NOT NULL DEFAULT 0,
    outcome_class   TEXT,
    output_base     TEXT,
    project_dir     TEXT,
    retry_blocked   TEXT,
    updated_at      INTEGER,
    FOREIGN KEY (dispatch_id) REFERENCES dispatches(id)
);
CREATE INDEX IF NOT EXISTS idx_scheduler_jobs_status ON scheduler_jobs(status);
CREATE INDEX IF NOT EXISTS idx_scheduler_jobs_session ON scheduler_jobs(session_name);
CREATE UNIQUE INDEX IF NOT EXISTS idx_scheduler_jobs_idempotency
    ON scheduler_jobs(idempotency_key) WHERE idempotency_key IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_scheduler_jobs_claim
    ON scheduler_jobs(status, not_before, priority, created_at);

-- v41: scheduler runner singleton and per-attempt history
CREATE TABLE IF NOT EXISTS scheduler_runner (
    id            INTEGER PRIMARY KEY CHECK (id = 1),
    epoch         INTEGER NOT NULL DEFAULT 1,
    runner_id     TEXT,
    pid           INTEGER,
    pid_starttime INTEGER,
    boot_id       TEXT,
    host          TEXT,
    started_at    INTEGER,
    heartbeat_at  INTEGER,
    version       TEXT,
    state         TEXT NOT NULL DEFAULT 'stopped' CHECK (state IN ('running','draining','stopped')),
    db_identity   TEXT,
    db_path       TEXT,
    queue_id      TEXT NOT NULL,
    uid           INTEGER,
    net_ns        INTEGER
);

CREATE TABLE IF NOT EXISTS scheduler_job_attempts (
    job_id              TEXT NOT NULL REFERENCES scheduler_jobs(id) ON DELETE CASCADE,
    attempt_no          INTEGER NOT NULL,
    claim_token         TEXT NOT NULL,
    lease_epoch         INTEGER NOT NULL DEFAULT 0,
    dispatch_id         TEXT REFERENCES dispatches(id) ON DELETE SET NULL,
    linked_at           INTEGER,
    output_file         TEXT,
    cgroup_path         TEXT,
    containment         TEXT NOT NULL DEFAULT 'none' CHECK (containment IN ('cgroup','none')),
    claimed_at          INTEGER NOT NULL,
    launch_result       TEXT CHECK (launch_result IS NULL OR launch_result IN ('rejected','hook_aborted','spawn_error','started')),
    exited_at           INTEGER,
    ended_at            INTEGER,
    evidence_class      TEXT,
    evidence_sha256     TEXT,
    evidence_source     TEXT,
    outcome_class       TEXT,
    counts_toward_limit INTEGER NOT NULL DEFAULT 1 CHECK (counts_toward_limit IN (0,1)),
    legacy              INTEGER NOT NULL DEFAULT 0 CHECK (legacy IN (0,1)),
    error_msg           TEXT,
    PRIMARY KEY (job_id, attempt_no),
    UNIQUE (claim_token)
);
CREATE INDEX IF NOT EXISTS idx_scheduler_job_attempts_dispatch
    ON scheduler_job_attempts(dispatch_id) WHERE dispatch_id IS NOT NULL;

-- v25: canonical landed-change entity
CREATE TABLE IF NOT EXISTS landed_changes (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    commit_sha      TEXT NOT NULL,
    project_dir     TEXT NOT NULL,
    branch          TEXT NOT NULL DEFAULT 'main',
    dispatch_id     TEXT,
    run_id          TEXT,
    bead_id         TEXT,
    session_id      TEXT,
    merge_intent_id INTEGER,
    landed_at       INTEGER NOT NULL DEFAULT (unixepoch()),
    reverted_at     INTEGER,
    reverted_by     TEXT,
    files_changed   INTEGER,
    insertions      INTEGER,
    deletions       INTEGER,
    UNIQUE(commit_sha, project_dir)
);
CREATE INDEX IF NOT EXISTS idx_landed_changes_project ON landed_changes(project_dir, landed_at);
CREATE INDEX IF NOT EXISTS idx_landed_changes_bead ON landed_changes(bead_id) WHERE bead_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_landed_changes_dispatch ON landed_changes(dispatch_id) WHERE dispatch_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_landed_changes_run ON landed_changes(run_id) WHERE run_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_landed_changes_session ON landed_changes(session_id) WHERE session_id IS NOT NULL;

-- v22: replay input capture for deterministic run replay
CREATE TABLE IF NOT EXISTS run_replay_inputs (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id       TEXT NOT NULL REFERENCES runs(id),
    kind         TEXT NOT NULL,
    input_key    TEXT,
    payload      TEXT NOT NULL DEFAULT '{}',
    artifact_ref TEXT,
    event_source TEXT,
    event_id     INTEGER,
    created_at   INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX IF NOT EXISTS idx_replay_inputs_run_created
    ON run_replay_inputs(run_id, created_at, id);
CREATE INDEX IF NOT EXISTS idx_replay_inputs_run_kind
    ON run_replay_inputs(run_id, kind, created_at, id);

-- v26: durable session attribution ledger
CREATE TABLE IF NOT EXISTS sessions (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id      TEXT NOT NULL,
    project_dir     TEXT NOT NULL,
    agent_type      TEXT NOT NULL DEFAULT 'claude-code',
    model           TEXT,
    started_at      INTEGER NOT NULL DEFAULT (unixepoch()),
    ended_at        INTEGER,
    metadata        TEXT,
    input_tokens    INTEGER NOT NULL DEFAULT 0,
    output_tokens   INTEGER NOT NULL DEFAULT 0,
    cache_creation_tokens INTEGER NOT NULL DEFAULT 0,
    cache_read_tokens     INTEGER NOT NULL DEFAULT 0,
    UNIQUE(session_id, project_dir)
);
CREATE INDEX IF NOT EXISTS idx_sessions_project ON sessions(project_dir, started_at);
CREATE INDEX IF NOT EXISTS idx_sessions_started ON sessions(started_at);

CREATE TABLE IF NOT EXISTS session_attributions (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id      TEXT NOT NULL,
    project_dir     TEXT NOT NULL,
    bead_id         TEXT,
    run_id          TEXT,
    phase           TEXT,
    created_at      INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX IF NOT EXISTS idx_session_attr_session ON session_attributions(session_id, project_dir, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_session_attr_bead ON session_attributions(bead_id) WHERE bead_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_session_attr_created ON session_attributions(created_at);

-- v27: routing decision records (iv-godia)
CREATE TABLE IF NOT EXISTS routing_decisions (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    dispatch_id     TEXT,
    run_id          TEXT,
    session_id      TEXT,
    bead_id         TEXT,
    project_dir     TEXT NOT NULL,
    phase           TEXT,
    agent           TEXT NOT NULL,
    category        TEXT,
    selected_model  TEXT NOT NULL,
    rule_matched    TEXT NOT NULL,
    floor_applied   INTEGER NOT NULL DEFAULT 0,
    floor_from      TEXT,
    floor_to        TEXT,
    candidates      TEXT,
    excluded        TEXT,
    policy_hash     TEXT,
    override_id     TEXT,
    complexity      INTEGER,
    context_json    TEXT,
    decided_at      INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX IF NOT EXISTS idx_routing_dec_project ON routing_decisions(project_dir, decided_at DESC);
CREATE INDEX IF NOT EXISTS idx_routing_dec_agent ON routing_decisions(agent, decided_at DESC);
CREATE INDEX IF NOT EXISTS idx_routing_dec_model ON routing_decisions(selected_model, decided_at DESC);
CREATE INDEX IF NOT EXISTS idx_routing_dec_dispatch ON routing_decisions(dispatch_id) WHERE dispatch_id IS NOT NULL;

-- v32 authorizations (auto-proceed authz framework)
-- v33 signing columns appended below (see docs/canon/authz-signing-trust-model.md)
CREATE TABLE IF NOT EXISTS authorizations (
  id               TEXT PRIMARY KEY,
  op_type          TEXT NOT NULL,
  target           TEXT NOT NULL,
  agent_id         TEXT NOT NULL CHECK(length(trim(agent_id)) > 0),
  bead_id          TEXT,
  mode             TEXT NOT NULL CHECK(mode IN ('auto','confirmed','blocked','force_auto')),
  policy_match     TEXT,
  policy_hash      TEXT,
  vetted_sha       TEXT,
  vetting          TEXT CHECK(vetting IS NULL OR json_valid(vetting)),
  cross_project_id TEXT,
  created_at       INTEGER NOT NULL,
  sig_version      INTEGER NOT NULL DEFAULT 0,
  signature        BLOB,
  signed_at        INTEGER
);
CREATE INDEX IF NOT EXISTS authz_by_bead  ON authorizations(bead_id,  created_at DESC);
CREATE INDEX IF NOT EXISTS authz_by_op    ON authorizations(op_type,  created_at DESC);
CREATE INDEX IF NOT EXISTS authz_by_agent ON authorizations(agent_id, created_at DESC);
CREATE INDEX IF NOT EXISTS authz_by_xproj ON authorizations(cross_project_id) WHERE cross_project_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS authz_unsigned ON authorizations(sig_version, signed_at) WHERE signature IS NULL AND sig_version >= 1;

-- v33 cutover marker — demarcates pre-v1.5 rows (sig_version=0, NULL signature =
-- "never signed") from v1.5+ rows (sig_version ≥ 1). Fixed id + INSERT OR IGNORE
-- makes this idempotent across re-runs.
INSERT OR IGNORE INTO authorizations (
  id, op_type, target, agent_id, mode, created_at, sig_version
) VALUES (
  'migration-033-cutover-marker',
  'migration.signing-enabled',
  'authorizations',
  'system:migration-033',
  'auto',
  CAST(strftime('%s','now') AS INTEGER),
  1
);

-- v34 authz_tokens (v2 token protocol)
-- See docs/canon/authz-token-model.md for semantics.
-- See docs/canon/authz-token-payload.md for sig_version=2 canonical payload.
CREATE TABLE IF NOT EXISTS authz_tokens (
  id            TEXT PRIMARY KEY,
  op_type       TEXT NOT NULL,
  target        TEXT NOT NULL,
  agent_id      TEXT NOT NULL CHECK(length(trim(agent_id)) > 0),
  bead_id       TEXT,
  delegate_to   TEXT,
  expires_at    INTEGER NOT NULL,
  consumed_at   INTEGER,
  revoked_at    INTEGER,
  issued_by     TEXT NOT NULL,
  parent_token  TEXT REFERENCES authz_tokens(id) ON DELETE RESTRICT,
  root_token    TEXT,
  depth         INTEGER NOT NULL DEFAULT 0 CHECK (depth >= 0 AND depth <= 3),
  sig_version   INTEGER NOT NULL DEFAULT 2,
  signature     BLOB NOT NULL,
  created_at    INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS tokens_by_root    ON authz_tokens(root_token, consumed_at, revoked_at);
CREATE INDEX IF NOT EXISTS tokens_by_parent  ON authz_tokens(parent_token);
CREATE INDEX IF NOT EXISTS tokens_by_expiry  ON authz_tokens(expires_at) WHERE consumed_at IS NULL AND revoked_at IS NULL;
CREATE INDEX IF NOT EXISTS tokens_by_agent   ON authz_tokens(agent_id, created_at DESC);

-- v34 cutover marker — fixed id + INSERT OR IGNORE, idempotent across re-runs.
-- Lives in `authorizations` (v1.5-shaped), not `authz_tokens`, so the boundary
-- is auditable via `policy audit` without joining across tables.
INSERT OR IGNORE INTO authorizations (
  id, op_type, target, agent_id, mode, created_at, sig_version
) VALUES (
  'migration-034-tokens-enabled',
  'migration.tokens-enabled',
  'authz_tokens',
  'system:migration-034',
  'auto',
  CAST(strftime('%s','now') AS INTEGER),
  1
);

-- v35 — action_receipts: signed HMAC-SHA256 receipt store.
-- See docs/canon/signed-receipts-v1.md.
CREATE TABLE IF NOT EXISTS action_receipts (
    receipt_id        TEXT PRIMARY KEY,
    timestamp         TEXT NOT NULL,
    agent_id          TEXT NOT NULL,
    model             TEXT NOT NULL,
    tool_calls_json   TEXT NOT NULL,
    parent_run_id     TEXT,
    content_hash      TEXT NOT NULL,
    schema_version    INTEGER NOT NULL,
    signature         TEXT NOT NULL,
    signature_alg     TEXT NOT NULL,
    key_id            TEXT NOT NULL,
    signed_at         TEXT NOT NULL,
    payload_canonical BLOB NOT NULL,
    inserted_at       INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS receipts_by_agent_time ON action_receipts(agent_id, timestamp);
CREATE INDEX IF NOT EXISTS receipts_by_parent ON action_receipts(parent_run_id) WHERE parent_run_id IS NOT NULL;

-- INSERT-only: triggers RAISE on UPDATE/DELETE per canon §Trust claim
-- "Receipt-row deletion is forbidden by schema."
CREATE TRIGGER IF NOT EXISTS action_receipts_no_delete
BEFORE DELETE ON action_receipts
BEGIN
    SELECT RAISE(ABORT, 'action_receipts is INSERT-only per docs/canon/signed-receipts-v1.md');
END;

CREATE TRIGGER IF NOT EXISTS action_receipts_no_update
BEFORE UPDATE ON action_receipts
BEGIN
    SELECT RAISE(ABORT, 'action_receipts is INSERT-only per docs/canon/signed-receipts-v1.md');
END;

-- v35 cutover marker — fixed id + INSERT OR IGNORE, idempotent.
INSERT OR IGNORE INTO authorizations (
    id, op_type, target, agent_id, mode, created_at, sig_version
) VALUES (
    'migration-035-receipts-enabled',
    'migration.receipts-enabled',
    'action_receipts',
    'system:migration-035',
    'auto',
    CAST(strftime('%s','now') AS INTEGER),
    1
);

-- v36: authorization legacy-anchor seal.
-- There is intentionally no DDL or DML for this migration. PRAGMA
-- user_version=36 marks ledgers whose callers must require the external signed
-- legacy manifest. Migration must not create or bless a project-specific
-- manifest, nor may it mutate any authorization row.

-- v39: goals — first-class Goal entity (2026-07-19-goal-native-cycle plan, task-1).
-- Fenced close lease (fence_gen + closing_run_id CAS), per-step terminal
-- timestamps, dormancy tracking via last_run_advanced_at.
CREATE TABLE IF NOT EXISTS goals (
    id                     TEXT NOT NULL PRIMARY KEY,
    project_dir            TEXT NOT NULL,
    title                  TEXT NOT NULL,
    charter_path           TEXT,
    condition_text         TEXT NOT NULL DEFAULT '',
    status                 TEXT NOT NULL DEFAULT 'open',
    complexity             INTEGER NOT NULL DEFAULT 3,
    fence_gen              INTEGER NOT NULL DEFAULT 0,
    closing_run_id         TEXT,
    lease_owner            TEXT,
    lease_expires_at       INTEGER,
    verified_at            INTEGER,
    reflected_at           INTEGER,
    compounded_at          INTEGER,
    successor_proposed_at  INTEGER,
    successor_ref          TEXT,
    last_run_advanced_at   INTEGER,
    bead_id                TEXT,
    created_at             INTEGER NOT NULL DEFAULT (unixepoch()),
    updated_at             INTEGER NOT NULL DEFAULT (unixepoch()),
    amended_at             INTEGER,
    closed_at              INTEGER
);
CREATE INDEX IF NOT EXISTS idx_goals_live ON goals(status) WHERE status IN ('open','closing');
CREATE INDEX IF NOT EXISTS idx_goals_project ON goals(project_dir, status);

-- v40: dispatch terminal records (contract: dispatch completion contract §4)
-- One immutable terminal record per dispatch, written in the same transaction
-- as the status change and its terminal event. Supervision state, cancel
-- intents, consumption acknowledgements and delivery audit rows serve the
-- non-polling await. The triggers cover status writes that bypass the terminal
-- writer: they still record the terminal (marked unrecorded, so it never
-- counts as evidence), refuse to let a supervised dispatch become terminal
-- without its record, and keep records immutable. The outbox trigger stamps
-- created_at with unixepoch(), a documented exception to Go-side timestamps.
CREATE TABLE IF NOT EXISTS dispatch_terminals (
    dispatch_id          TEXT NOT NULL PRIMARY KEY,
    run_id               TEXT NOT NULL DEFAULT '',
    attempt              INTEGER NOT NULL,
    parent_dispatch_id   TEXT NOT NULL DEFAULT '',
    status               TEXT NOT NULL CHECK (status IN ('completed','failed','timeout','cancelled')),
    from_status          TEXT NOT NULL,
    terminal_source      TEXT NOT NULL CHECK (terminal_source IN ('supervisor','reconcile','collect','spawn','cancel_by_run','kill','spool','trigger','legacy')),
    exit_code            INTEGER,
    exit_signal          TEXT,
    failure_class        TEXT,
    evidence_status      TEXT NOT NULL CHECK (evidence_status IN ('verified','missing','malformed','mismatched','not_applicable','unrecorded')),
    usage_status         TEXT NOT NULL DEFAULT 'unknown' CHECK (usage_status IN ('complete','incomplete','unknown')),
    input_tokens         INTEGER,
    output_tokens        INTEGER,
    cache_read_tokens    INTEGER,
    cache_write_tokens   INTEGER,
    producer_backend     TEXT,
    producer_model       TEXT,
    route_decision_id    INTEGER,
    report_path          TEXT,
    report_sha256        TEXT,
    artifacts_json       TEXT NOT NULL DEFAULT '{}',
    base_commit          TEXT,
    base_worktree_digest TEXT,
    head_commit          TEXT,
    head_worktree_digest TEXT,
    orphans_killed       INTEGER NOT NULL DEFAULT 0,
    contested            INTEGER NOT NULL DEFAULT 0,
    event_id             INTEGER NOT NULL,
    created_at           INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS dispatch_supervision (
    dispatch_id          TEXT NOT NULL PRIMARY KEY,
    db_path              TEXT NOT NULL,
    supervisor_pid       INTEGER,
    supervisor_birth     TEXT,
    worker_pid           INTEGER,
    worker_birth         TEXT,
    prompt_sha256        TEXT NOT NULL,
    base_commit          TEXT,
    base_worktree_digest TEXT,
    report_path          TEXT,
    observe_lock_path    TEXT,
    deadline_unix        INTEGER,
    created_at           INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS dispatch_intents (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    dispatch_id          TEXT NOT NULL,
    kind                 TEXT NOT NULL CHECK (kind IN ('cancel','run_rollback','deadline')),
    reason               TEXT,
    requested_by         TEXT,
    created_at           INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS dispatch_consumptions (
    consumer             TEXT NOT NULL,
    dispatch_id          TEXT NOT NULL,
    run_id               TEXT NOT NULL DEFAULT '',
    stage_key            TEXT NOT NULL DEFAULT '',
    effect_kind          TEXT,
    effect_ref           TEXT,
    superseded_by        TEXT,
    supersede_reason     TEXT,
    created_at           INTEGER NOT NULL,
    PRIMARY KEY (consumer, dispatch_id)
);
CREATE UNIQUE INDEX IF NOT EXISTS ux_consumptions_stage ON dispatch_consumptions(consumer, run_id, stage_key)
    WHERE stage_key <> '' AND superseded_by IS NULL;
CREATE TABLE IF NOT EXISTS dispatch_terminal_deliveries (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    consumer             TEXT NOT NULL,
    dispatch_id          TEXT NOT NULL,
    outcome              TEXT NOT NULL,
    created_at           INTEGER NOT NULL
);

-- Safety net: a non-terminal to terminal status write with no terminal record
-- gets a terminal event and a terminal record here.
CREATE TRIGGER IF NOT EXISTS dispatches_terminal_outbox
AFTER UPDATE OF status ON dispatches
WHEN OLD.status NOT IN ('completed','failed','timeout','cancelled')
 AND NEW.status IN ('completed','failed','timeout','cancelled')
 AND NOT EXISTS (SELECT 1 FROM dispatch_terminals WHERE dispatch_id = NEW.id)
BEGIN
    INSERT INTO dispatch_events (dispatch_id, run_id, from_status, to_status, event_type, reason, created_at)
    VALUES (NEW.id, NEW.scope_id, OLD.status, NEW.status, 'terminal', 'status written without a terminal record', unixepoch());
    INSERT INTO dispatch_terminals (dispatch_id, run_id, attempt, parent_dispatch_id, status, from_status,
        terminal_source, exit_code, evidence_status, event_id, created_at)
    VALUES (NEW.id, COALESCE(NEW.scope_id, ''), NEW.retry_count, NEW.parent_dispatch_id, NEW.status, OLD.status,
        'trigger', NEW.exit_code, 'unrecorded', last_insert_rowid(), unixepoch());
END;

-- A supervised dispatch becomes terminal only through its terminal record,
-- which the terminal writer inserts before the status update.
CREATE TRIGGER IF NOT EXISTS dispatches_supervision_guard
BEFORE UPDATE OF status ON dispatches
WHEN OLD.status NOT IN ('completed','failed','timeout','cancelled')
 AND NEW.status IN ('completed','failed','timeout','cancelled')
 AND EXISTS (SELECT 1 FROM dispatch_supervision WHERE dispatch_id = NEW.id)
 AND NOT EXISTS (SELECT 1 FROM dispatch_terminals WHERE dispatch_id = NEW.id)
BEGIN
    SELECT RAISE(ABORT, 'supervised dispatch cannot become terminal without its terminal record');
END;

CREATE TRIGGER IF NOT EXISTS dispatch_terminals_no_update
BEFORE UPDATE ON dispatch_terminals
BEGIN
    SELECT RAISE(ABORT, 'dispatch terminal records are immutable');
END;

-- Erratum 3.1: a terminal record goes only after its dispatch row, the order
-- prune deletes in.
CREATE TRIGGER IF NOT EXISTS dispatch_terminals_no_delete
BEFORE DELETE ON dispatch_terminals
WHEN EXISTS (SELECT 1 FROM dispatches WHERE id = OLD.dispatch_id)
BEGIN
    SELECT RAISE(ABORT, 'dispatch terminal records are deleted only with their dispatch');
END;

-- v42: unused-quota reset records (opaque account_id only; never emails or labels)
CREATE TABLE IF NOT EXISTS quota_resets (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    provider         TEXT NOT NULL,
    account_id       TEXT NOT NULL,
    window_key       TEXT NOT NULL,
    window_minutes   INTEGER,
    reset_at_ms      INTEGER NOT NULL,
    left_pct         REAL CHECK (left_pct IS NULL OR (left_pct >= 0 AND left_pct <= 100)),
    last_live_obs_ms INTEGER,
    last_live_age_s  INTEGER,
    status           TEXT NOT NULL CHECK (status IN ('measured', 'unknown')),
    recorded_at      INTEGER NOT NULL,
    UNIQUE(provider, account_id, window_key, reset_at_ms)
);
CREATE INDEX IF NOT EXISTS idx_quota_resets_provider_window_reset
    ON quota_resets(provider, window_key, reset_at_ms);
