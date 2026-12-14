-- Migration 042: unused-quota reset records.
-- Stores per-(provider, account_id, window_key, reset_at_ms) window-end
-- measurements using opaque account identifiers only (never emails or labels).

-- ic:chunk ddl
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
