package quota

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/mistakeknot/intercore/internal/db"
)

// ListOpts filters quota reset queries.
type ListOpts struct {
	Provider  string
	AccountID string
	SinceMs   int64
	Limit     int
}

// Store persists and queries detected quota resets in SQLite.
type Store struct {
	db *sql.DB
}

// MaxListLimit is the largest row count List returns.
const MaxListLimit = 1_000_000

// NewStore creates a quota reset store backed by db.
func NewStore(db *sql.DB) *Store {
	return &Store{db: db}
}

// resetDupSQL finds a stored reset of the same (provider, account, window_key)
// within resetDedupeMs: that is the same rollover seen from another import,
// because the detector anchors a jitter group on its first timestamp and
// imports that start at different samples can differ by more than
// resetJitterMs. Real windows are hours long, so no genuine second reset falls
// this close. Only the exact window_key matches; distinct slots of equal length
// are distinct quotas. The predicate is an equality prefix plus a range on the
// UNIQUE(provider, account_id, window_key, reset_at_ms) index, so the lookup
// stays narrow however much history the account has. A measured row sorts
// first: if one covers the rollover, nothing is written; otherwise an unknown
// row may be upgraded (see upgradeSQL).
const resetDupSQL = `
	SELECT id, status FROM quota_resets
	WHERE provider = ? AND account_id = ? AND window_key = ?
	  AND reset_at_ms BETWEEN ? AND ?
	ORDER BY status = 'measured' DESC, reset_at_ms
	LIMIT 1`

// upgradeSQL turns a stored unknown reset into a measured one when another
// import of the same rollover carries the measurement, as when a sampler
// switches field formats mid-window and the two formats estimate the reset a
// few minutes apart. The stored reset_at_ms is kept, so the unique key never
// moves; the measurement fields are stored as measured. The status guard keeps
// a measured row from ever being overwritten.
const upgradeSQL = `
	UPDATE quota_resets SET
		left_pct = ?, last_live_obs_ms = ?, last_live_age_s = ?,
		status = 'measured',
		window_minutes = COALESCE(NULLIF(?, 0), window_minutes),
		recorded_at = ?
	WHERE id = ? AND status = 'unknown'`

// legacyRowsSQL lists rows that an earlier revision of the detector wrote for
// the legacy weekly fields under window_key "seven_day". The detector now keys
// them as legacyWeeklyKey; see normalizeLegacyWeekly. The provider equality
// prefix uses idx_quota_resets_provider_window_reset.
const legacyRowsSQL = `
	SELECT id, account_id, reset_at_ms, left_pct, last_live_obs_ms,
		last_live_age_s, status, recorded_at
	FROM quota_resets
	WHERE provider = ? AND window_key = 'seven_day' AND window_minutes = 10080
	ORDER BY account_id, reset_at_ms, id`

// RecordResets inserts detected quota resets. A reset that a stored row of the
// same quota already covers (see resetDupSQL) is not inserted; if the stored
// row is unknown and the incoming reset is measured, the stored row is
// upgraded in place. ON CONFLICT DO NOTHING on the (provider, account_id,
// window_key, reset_at_ms) unique key backs the lookup up. Before writing, it
// normalizes legacy weekly rows of the batch's providers (see
// normalizeLegacyWeekly). It returns the number of newly inserted rows;
// upgrades are not counted.
func (s *Store) RecordResets(ctx context.Context, resets []Reset) (int, error) {
	if len(resets) == 0 {
		return 0, nil
	}

	for i, r := range resets {
		if r.Provider == "" {
			return 0, fmt.Errorf("record quota resets: row %d: missing provider", i)
		}
		if r.AccountID == "" {
			return 0, fmt.Errorf("record quota resets: row %d: missing account_id", i)
		}
		if r.WindowKey == "" {
			return 0, fmt.Errorf("record quota resets: row %d: missing window_key", i)
		}
		if r.Status != StatusMeasured && r.Status != StatusUnknown {
			return 0, fmt.Errorf("record quota resets: row %d: invalid status %q", i, r.Status)
		}
		if r.ResetAtMs <= 0 {
			return 0, fmt.Errorf("record quota resets: row %d: reset_at_ms must be positive", i)
		}
		if (r.Status == StatusMeasured) != (r.LeftPct != nil) {
			return 0, fmt.Errorf("record quota resets: row %d: status %q inconsistent with left_pct", i, r.Status)
		}
		if r.LeftPct != nil {
			v := *r.LeftPct
			if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 100 {
				return 0, fmt.Errorf("record quota resets: row %d: left_pct %v out of range [0, 100]", i, v)
			}
		}
	}

	// Immediate: the dedupe read below must not start a deferred read snapshot
	// that a concurrent writer can invalidate (SQLITE_BUSY_SNAPSHOT).
	tx, err := db.BeginImmediate(ctx, s.db)
	if err != nil {
		return 0, fmt.Errorf("record quota resets: begin: %w", err)
	}
	defer tx.Rollback()

	nowUnix := time.Now().Unix()
	seenProvider := make(map[string]bool)
	for _, r := range resets {
		if seenProvider[r.Provider] {
			continue
		}
		seenProvider[r.Provider] = true
		if err := normalizeLegacyWeekly(ctx, tx, r.Provider); err != nil {
			return 0, fmt.Errorf("record quota resets: normalize legacy weekly: %w", err)
		}
	}

	const insertSQL = `
		INSERT INTO quota_resets (
			provider, account_id, window_key, window_minutes,
			reset_at_ms, left_pct, last_live_obs_ms, last_live_age_s,
			status, recorded_at
		) VALUES (?, ?, ?, NULLIF(?, 0), ?, ?, ?, ?, ?, ?)
		ON CONFLICT(provider, account_id, window_key, reset_at_ms) DO NOTHING`

	inserted := 0
	for _, r := range resets {
		recordedAt := r.RecordedAt
		if recordedAt == 0 {
			recordedAt = nowUnix
		}
		covered, err := mergeIntoCovering(ctx, tx, r.Provider, r.AccountID, r.WindowKey, r.ResetAtMs,
			r.WindowMinutes, r.LeftPct, r.LastLiveObsMs, r.LastLiveAgeS, recordedAt)
		if err != nil {
			return 0, fmt.Errorf("record quota resets: dedupe: %w", err)
		}
		if covered {
			continue
		}
		result, err := tx.ExecContext(ctx, insertSQL,
			r.Provider,
			r.AccountID,
			r.WindowKey,
			r.WindowMinutes,
			r.ResetAtMs,
			toNullFloat64(r.LeftPct),
			toNullInt64(r.LastLiveObsMs),
			toNullInt64(r.LastLiveAgeS),
			r.Status,
			recordedAt,
		)
		if err != nil {
			return 0, fmt.Errorf("record quota resets: insert: %w", err)
		}
		n, err := result.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("record quota resets: rows affected: %w", err)
		}
		inserted += int(n)
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("record quota resets: commit: %w", err)
	}
	return inserted, nil
}

// mergeIntoCovering looks for a stored row of the same quota within
// resetDedupeMs of resetAtMs. It reports false when there is none. When there
// is one, it reports true and, if that row is unknown and leftPct is non-nil
// (a measured reset), upgrades the row to the measured values. A measured
// stored row is never changed, and an unknown reset never changes anything.
func mergeIntoCovering(ctx context.Context, tx *db.ImmediateTx, provider, accountID, windowKey string,
	resetAtMs int64, windowMinutes int, leftPct *float64, lastLiveObsMs, lastLiveAgeS *int64,
	recordedAt int64) (bool, error) {
	var id int64
	var status string
	err := tx.QueryRowContext(ctx, resetDupSQL, provider, accountID, windowKey,
		resetAtMs-resetDedupeMs, resetAtMs+resetDedupeMs).Scan(&id, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if status == StatusMeasured || leftPct == nil {
		return true, nil
	}
	if _, err := tx.ExecContext(ctx, upgradeSQL,
		toNullFloat64(leftPct),
		toNullInt64(lastLiveObsMs),
		toNullInt64(lastLiveAgeS),
		windowMinutes,
		recordedAt,
		id,
	); err != nil {
		return true, fmt.Errorf("upgrade unknown reset: %w", err)
	}
	return true, nil
}

// normalizeLegacyWeekly rewrites provider's rows that an earlier revision of
// the detector stored under window_key "seven_day" (window_minutes 10080) to
// legacyWeeklyKey, the key the detector now gives the same quota, so a replay
// does not count one rollover under both keys. A legacy row with no
// legacyWeeklyKey row of the same account within resetDedupeMs is renamed;
// nothing else can hold that key and time, so the unique index holds.
// Otherwise the legacy row is merged into that row by the same rules as an
// incoming reset (a measured legacy row upgrades an unknown one) and deleted.
// Once no legacy rows remain it only runs the empty lookup, so it is
// idempotent.
func normalizeLegacyWeekly(ctx context.Context, tx *db.ImmediateTx, provider string) error {
	type legacyRow struct {
		id, resetAtMs, recordedAt int64
		accountID, status         string
		leftPct                   sql.NullFloat64
		lastLiveObsMs             sql.NullInt64
		lastLiveAgeS              sql.NullInt64
	}
	rows, err := tx.QueryContext(ctx, legacyRowsSQL, provider)
	if err != nil {
		return err
	}
	var legacy []legacyRow
	for rows.Next() {
		var lr legacyRow
		if err := rows.Scan(&lr.id, &lr.accountID, &lr.resetAtMs, &lr.leftPct,
			&lr.lastLiveObsMs, &lr.lastLiveAgeS, &lr.status, &lr.recordedAt); err != nil {
			rows.Close()
			return err
		}
		legacy = append(legacy, lr)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}

	for _, lr := range legacy {
		var leftPct *float64
		if lr.status == StatusMeasured {
			leftPct = fromNullFloat64(lr.leftPct)
		}
		covered, err := mergeIntoCovering(ctx, tx, provider, lr.accountID, legacyWeeklyKey, lr.resetAtMs,
			10080, leftPct, fromNullInt64(lr.lastLiveObsMs), fromNullInt64(lr.lastLiveAgeS), lr.recordedAt)
		if err != nil {
			return err
		}
		if covered {
			if _, err := tx.ExecContext(ctx, `DELETE FROM quota_resets WHERE id = ?`, lr.id); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE quota_resets SET window_key = ? WHERE id = ?`,
			legacyWeeklyKey, lr.id); err != nil {
			return err
		}
	}
	return nil
}

// List returns quota reset rows matching the given filters, newest reset first.
func (s *Store) List(ctx context.Context, opts ListOpts) ([]Reset, error) {
	var where []string
	var args []any

	if opts.Provider != "" {
		where = append(where, "provider = ?")
		args = append(args, opts.Provider)
	}
	if opts.AccountID != "" {
		where = append(where, "account_id = ?")
		args = append(args, opts.AccountID)
	}
	if opts.SinceMs > 0 {
		where = append(where, "reset_at_ms >= ?")
		args = append(args, opts.SinceMs)
	}

	query := `SELECT id, provider, account_id, window_key, window_minutes,
		reset_at_ms, left_pct, last_live_obs_ms, last_live_age_s,
		status, recorded_at
	FROM quota_resets`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY reset_at_ms DESC, id DESC"

	limit := opts.Limit
	if limit <= 0 {
		limit = 1000
	}
	if limit > MaxListLimit {
		limit = MaxListLimit
	}
	query += " LIMIT ?"
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list quota resets: %w", err)
	}
	defer rows.Close()

	var resets []Reset
	for rows.Next() {
		var r Reset
		var windowMinutes sql.NullInt64
		var leftPct sql.NullFloat64
		var lastLiveObsMs sql.NullInt64
		var lastLiveAgeS sql.NullInt64

		if err := rows.Scan(
			&r.ID,
			&r.Provider,
			&r.AccountID,
			&r.WindowKey,
			&windowMinutes,
			&r.ResetAtMs,
			&leftPct,
			&lastLiveObsMs,
			&lastLiveAgeS,
			&r.Status,
			&r.RecordedAt,
		); err != nil {
			return nil, fmt.Errorf("list quota resets: scan: %w", err)
		}

		if windowMinutes.Valid {
			r.WindowMinutes = int(windowMinutes.Int64)
		}
		r.LeftPct = fromNullFloat64(leftPct)
		r.LastLiveObsMs = fromNullInt64(lastLiveObsMs)
		r.LastLiveAgeS = fromNullInt64(lastLiveAgeS)
		resets = append(resets, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list quota resets: %w", err)
	}
	return resets, nil
}

func toNullFloat64(p *float64) sql.NullFloat64 {
	if p == nil {
		return sql.NullFloat64{}
	}
	return sql.NullFloat64{Float64: *p, Valid: true}
}

func fromNullFloat64(nf sql.NullFloat64) *float64 {
	if !nf.Valid {
		return nil
	}
	v := nf.Float64
	return &v
}

func toNullInt64(p *int64) sql.NullInt64 {
	if p == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: *p, Valid: true}
}

func fromNullInt64(ni sql.NullInt64) *int64 {
	if !ni.Valid {
		return nil
	}
	v := ni.Int64
	return &v
}
