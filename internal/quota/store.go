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
// stays narrow however much history the account has.
const resetDupSQL = `
	SELECT 1 FROM quota_resets
	WHERE provider = ? AND account_id = ? AND window_key = ?
	  AND reset_at_ms BETWEEN ? AND ?
	LIMIT 1`

// RecordResets inserts detected quota resets, skipping any reset that a stored
// row already covers (see resetDupSQL); ON CONFLICT DO NOTHING on the
// (provider, account_id, window_key, reset_at_ms) unique key backs that up.
// It returns the number of newly inserted rows.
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

	const insertSQL = `
		INSERT INTO quota_resets (
			provider, account_id, window_key, window_minutes,
			reset_at_ms, left_pct, last_live_obs_ms, last_live_age_s,
			status, recorded_at
		) VALUES (?, ?, ?, NULLIF(?, 0), ?, ?, ?, ?, ?, ?)
		ON CONFLICT(provider, account_id, window_key, reset_at_ms) DO NOTHING`

	nowUnix := time.Now().Unix()
	inserted := 0
	for _, r := range resets {
		var one int
		switch err := tx.QueryRowContext(ctx, resetDupSQL, r.Provider, r.AccountID,
			r.WindowKey, r.ResetAtMs-resetDedupeMs, r.ResetAtMs+resetDedupeMs).Scan(&one); {
		case err == nil:
			continue
		case !errors.Is(err, sql.ErrNoRows):
			return 0, fmt.Errorf("record quota resets: dedupe: %w", err)
		}
		recordedAt := r.RecordedAt
		if recordedAt == 0 {
			recordedAt = nowUnix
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
