package quota

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mistakeknot/intercore/internal/db"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	d, err := db.Open(path, 100*time.Millisecond)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { d.Close() })

	if err := d.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return NewStore(d.SqlDB())
}

func f64Ptr(v float64) *float64 { return &v }
func i64Ptr(v int64) *int64     { return &v }

func almostEqual(a, b, tol float64) bool {
	return math.Abs(a-b) <= tol
}

func TestParseSampleLine(t *testing.T) {
	baseMs := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC).UnixMilli()
	reset1Ms := time.Date(2026, 10, 1, 17, 0, 0, 0, time.UTC).UnixMilli()
	reset2Ms := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC).UnixMilli()

	tests := []struct {
		name        string
		line        string
		wantErr     bool
		wantID      string
		wantProv    string
		wantObsMs   int64
		wantStatus  string
		wantWinKeys []string
	}{
		{
			name:        "windows_five_hour_and_family_weekly_skipping_nulls_and_unknown_fields",
			line:        `{"id":"acct-1","provider":"anthropic","ts":1790856000000,"observed_at":1790856000000,"status":"ready","email":"ignore@example.com","label":"ignore-me","windows":[{"slot":"primary","windowMinutes":10080,"utilization":0.42,"resetAt":1791460800000,"observedAt":1790856000000},null,{"slot":"secondary","windowMinutes":300,"utilization":0.1,"resetAt":1790874000000}],"fiveHourUtilization":0.25,"fiveHourResetAt":1790874000000,"familyWeekly":{"fable":{"utilization":0.6,"resetAt":1791460800000,"observedAt":1790856000000},"haiku":null}}`,
			wantID:      "acct-1",
			wantProv:    "anthropic",
			wantObsMs:   baseMs,
			wantStatus:  "ready",
			wantWinKeys: []string{"primary", "secondary", "five_hour", "family:fable"},
		},
		{
			name:        "rfc3339_timestamps_and_ts_fallback",
			line:        `{"id":"acct-2","provider":"openai","ts":"2026-10-01T12:00:00Z","status":"ready","windows":[{"slot":"primary","windowMinutes":300,"utilization":0.5,"resetAt":"2026-10-01T17:00:00Z"}]}`,
			wantID:      "acct-2",
			wantProv:    "openai",
			wantObsMs:   baseMs,
			wantStatus:  "ready",
			wantWinKeys: []string{"primary"},
		},
		{
			name:    "invalid_json",
			line:    `{"id":`,
			wantErr: true,
		},
		{
			name:    "non_object_json",
			line:    `[1,2,3]`,
			wantErr: true,
		},
		{
			name:    "missing_id",
			line:    `{"provider":"anthropic","status":"ready"}`,
			wantErr: true,
		},
		{
			name:    "missing_provider",
			line:    `{"id":"acct-1","status":"ready"}`,
			wantErr: true,
		},
		{
			name:    "bad_timestamp",
			line:    `{"id":"acct-1","provider":"anthropic","observed_at":"not-a-time","status":"ready"}`,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseSampleLine([]byte(tc.line))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseSampleLine() error = nil, want non-nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseSampleLine() unexpected error: %v", err)
			}
			if got.ID != tc.wantID {
				t.Errorf("ID = %q, want %q", got.ID, tc.wantID)
			}
			if got.Provider != tc.wantProv {
				t.Errorf("Provider = %q, want %q", got.Provider, tc.wantProv)
			}
			if got.ObservedAtMs != tc.wantObsMs {
				t.Errorf("ObservedAtMs = %d, want %d", got.ObservedAtMs, tc.wantObsMs)
			}
			if got.Status != tc.wantStatus {
				t.Errorf("Status = %q, want %q", got.Status, tc.wantStatus)
			}
			if len(got.Windows) != len(tc.wantWinKeys) {
				t.Fatalf("len(Windows) = %d (%+v), want %d (%v)", len(got.Windows), got.Windows, len(tc.wantWinKeys), tc.wantWinKeys)
			}
			for i, wantKey := range tc.wantWinKeys {
				if got.Windows[i].Key != wantKey {
					t.Errorf("Windows[%d].Key = %q, want %q", i, got.Windows[i].Key, wantKey)
				}
			}
			if tc.name == "rfc3339_timestamps_and_ts_fallback" {
				if got.Windows[0].ResetAtMs != reset1Ms {
					t.Errorf("Windows[0].ResetAtMs = %d, want %d", got.Windows[0].ResetAtMs, reset1Ms)
				}
				if got.Windows[0].ObservedAtMs != baseMs {
					t.Errorf("Windows[0].ObservedAtMs = %d, want %d", got.Windows[0].ObservedAtMs, baseMs)
				}
			}
			if tc.name == "windows_five_hour_and_family_weekly_skipping_nulls_and_unknown_fields" {
				if got.Windows[0].ResetAtMs != reset2Ms {
					t.Errorf("primary ResetAtMs = %d, want %d", got.Windows[0].ResetAtMs, reset2Ms)
				}
				if got.Windows[2].ObservedAtMs != baseMs {
					t.Errorf("five_hour ObservedAtMs = %d, want %d", got.Windows[2].ObservedAtMs, baseMs)
				}
				if got.Windows[3].Utilization == nil || !almostEqual(*got.Windows[3].Utilization, 0.6, 1e-9) {
					t.Errorf("family:fable Utilization = %v, want 0.6", got.Windows[3].Utilization)
				}
			}
		})
	}
}

func TestDetectResets(t *testing.T) {
	now := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)
	reset1 := time.Date(2026, 10, 10, 10, 0, 0, 0, time.UTC).UnixMilli()
	reset2 := time.Date(2026, 10, 10, 15, 0, 0, 0, time.UTC).UnixMilli()
	reset3 := time.Date(2026, 10, 10, 20, 0, 0, 0, time.UTC).UnixMilli()
	minMs := int64(time.Minute / time.Millisecond)
	hourMs := int64(time.Hour / time.Millisecond)

	type wantReset struct {
		provider      string
		accountID     string
		windowKey     string
		windowMinutes int
		resetAtMs     int64
		status        string
		leftPct       *float64
		lastLiveObsMs *int64
		lastLiveAgeS  *int64
	}

	tests := []struct {
		name        string
		samples     []Sample
		opts        DetectOpts
		want        []wantReset
		wantSkipped Skipped
	}{
		{
			name: "normal_reset_10_minutes_before",
			samples: []Sample{
				{
					ID: "acct-1", Provider: "anthropic", ObservedAtMs: reset1 - 90*minMs, Status: "ready",
					Windows: []WindowReading{{Key: "five_hour", WindowMinutes: 300, Utilization: f64Ptr(0.10), ResetAtMs: reset1, ObservedAtMs: reset1 - 90*minMs}},
				},
				{
					ID: "acct-1", Provider: "anthropic", ObservedAtMs: reset1 - 10*minMs, Status: "ready",
					Windows: []WindowReading{{Key: "five_hour", WindowMinutes: 300, Utilization: f64Ptr(0.35), ResetAtMs: reset1, ObservedAtMs: reset1 - 10*minMs}},
				},
				{
					ID: "acct-1", Provider: "anthropic", ObservedAtMs: reset1 + 5*minMs, Status: "ready",
					Windows: []WindowReading{{Key: "five_hour", WindowMinutes: 300, Utilization: f64Ptr(0.02), ResetAtMs: reset2, ObservedAtMs: reset1 + 5*minMs}},
				},
			},
			want: []wantReset{
				{
					provider: "anthropic", accountID: "acct-1", windowKey: "five_hour",
					windowMinutes: 300, resetAtMs: reset1, status: StatusMeasured,
					leftPct: f64Ptr(65.0), lastLiveObsMs: i64Ptr(reset1 - 10*minMs), lastLiveAgeS: i64Ptr(600),
				},
			},
		},
		{
			name: "last_reading_2_hours_before_reset_is_unknown",
			samples: []Sample{
				{
					ID: "acct-1", Provider: "anthropic", ObservedAtMs: reset1 - 2*hourMs, Status: "ready",
					Windows: []WindowReading{{Key: "primary", WindowMinutes: 10080, Utilization: f64Ptr(0.40), ResetAtMs: reset1, ObservedAtMs: reset1 - 2*hourMs}},
				},
				{
					ID: "acct-1", Provider: "anthropic", ObservedAtMs: reset1 + 5*minMs, Status: "ready",
					Windows: []WindowReading{{Key: "primary", WindowMinutes: 10080, Utilization: f64Ptr(0.05), ResetAtMs: reset2, ObservedAtMs: reset1 + 5*minMs}},
				},
			},
			want: []wantReset{
				{
					provider: "anthropic", accountID: "acct-1", windowKey: "primary",
					windowMinutes: 10080, resetAtMs: reset1, status: StatusUnknown,
					leftPct: nil, lastLiveObsMs: nil, lastLiveAgeS: nil,
				},
			},
		},
		{
			name: "utilization_1_2_is_unknown_never_clamped",
			samples: []Sample{
				{
					ID: "acct-1", Provider: "openai", ObservedAtMs: reset1 - 10*minMs, Status: "ready",
					Windows: []WindowReading{{Key: "primary", WindowMinutes: 300, Utilization: f64Ptr(1.2), ResetAtMs: reset1, ObservedAtMs: reset1 - 10*minMs}},
				},
				{
					ID: "acct-1", Provider: "openai", ObservedAtMs: reset1 + 5*minMs, Status: "ready",
					Windows: []WindowReading{{Key: "primary", WindowMinutes: 300, Utilization: f64Ptr(0.0), ResetAtMs: reset2, ObservedAtMs: reset1 + 5*minMs}},
				},
			},
			want: []wantReset{
				{
					provider: "openai", accountID: "acct-1", windowKey: "primary",
					windowMinutes: 300, resetAtMs: reset1, status: StatusUnknown,
					leftPct: nil, lastLiveObsMs: nil, lastLiveAgeS: nil,
				},
			},
		},
		{
			name: "non_ready_sample_skipped",
			samples: []Sample{
				{
					ID: "acct-1", Provider: "anthropic", ObservedAtMs: reset1 - 10*minMs, Status: "ready",
					Windows: []WindowReading{{Key: "primary", Utilization: f64Ptr(0.5), ResetAtMs: reset1, ObservedAtMs: reset1 - 10*minMs}},
				},
				{
					ID: "acct-1", Provider: "anthropic", ObservedAtMs: reset1 + 5*minMs, Status: "cooldown",
					Windows: []WindowReading{{Key: "primary", Utilization: f64Ptr(0.0), ResetAtMs: reset2, ObservedAtMs: reset1 + 5*minMs}},
				},
			},
			want:        nil,
			wantSkipped: Skipped{NonReadySamples: 1},
		},
		{
			name: "disabled_account_skipped",
			samples: []Sample{
				{
					ID: "acct-disabled", Provider: "anthropic", ObservedAtMs: reset1 - 10*minMs, Status: "ready",
					Windows: []WindowReading{{Key: "primary", Utilization: f64Ptr(0.5), ResetAtMs: reset1, ObservedAtMs: reset1 - 10*minMs}},
				},
				{
					ID: "acct-disabled", Provider: "anthropic", ObservedAtMs: reset1 + 5*minMs, Status: "ready",
					Windows: []WindowReading{{Key: "primary", Utilization: f64Ptr(0.0), ResetAtMs: reset2, ObservedAtMs: reset1 + 5*minMs}},
				},
			},
			opts:        DetectOpts{DisabledAccounts: map[string]bool{"acct-disabled": true}},
			want:        nil,
			wantSkipped: Skipped{DisabledAccounts: 2},
		},
		{
			name: "family_fable_window",
			samples: []Sample{
				{
					ID: "acct-1", Provider: "anthropic", ObservedAtMs: reset1 - 15*minMs, Status: "ready",
					Windows: []WindowReading{{Key: "family:fable", Utilization: f64Ptr(0.25), ResetAtMs: reset1, ObservedAtMs: reset1 - 15*minMs}},
				},
				{
					ID: "acct-1", Provider: "anthropic", ObservedAtMs: reset1 + 2*minMs, Status: "ready",
					Windows: []WindowReading{{Key: "family:fable", Utilization: f64Ptr(0.01), ResetAtMs: reset2, ObservedAtMs: reset1 + 2*minMs}},
				},
			},
			want: []wantReset{
				{
					provider: "anthropic", accountID: "acct-1", windowKey: "family:fable",
					resetAtMs: reset1, status: StatusMeasured,
					leftPct: f64Ptr(75.0), lastLiveObsMs: i64Ptr(reset1 - 15*minMs), lastLiveAgeS: i64Ptr(900),
				},
			},
		},
		{
			name: "two_resets_in_one_sequence",
			samples: []Sample{
				{
					ID: "acct-1", Provider: "anthropic", ObservedAtMs: reset1 - 20*minMs, Status: "ready",
					Windows: []WindowReading{{Key: "five_hour", WindowMinutes: 300, Utilization: f64Ptr(0.60), ResetAtMs: reset1, ObservedAtMs: reset1 - 20*minMs}},
				},
				{
					ID: "acct-1", Provider: "anthropic", ObservedAtMs: reset1 + 10*minMs, Status: "ready",
					Windows: []WindowReading{{Key: "five_hour", WindowMinutes: 300, Utilization: f64Ptr(0.10), ResetAtMs: reset2, ObservedAtMs: reset1 + 10*minMs}},
				},
				{
					ID: "acct-1", Provider: "anthropic", ObservedAtMs: reset2 - 5*minMs, Status: "ready",
					Windows: []WindowReading{{Key: "five_hour", WindowMinutes: 300, Utilization: f64Ptr(0.80), ResetAtMs: reset2, ObservedAtMs: reset2 - 5*minMs}},
				},
				{
					ID: "acct-1", Provider: "anthropic", ObservedAtMs: reset2 + 10*minMs, Status: "ready",
					Windows: []WindowReading{{Key: "five_hour", WindowMinutes: 300, Utilization: f64Ptr(0.0), ResetAtMs: reset3, ObservedAtMs: reset2 + 10*minMs}},
				},
			},
			want: []wantReset{
				{
					provider: "anthropic", accountID: "acct-1", windowKey: "five_hour",
					windowMinutes: 300, resetAtMs: reset1, status: StatusMeasured,
					leftPct: f64Ptr(40.0), lastLiveObsMs: i64Ptr(reset1 - 20*minMs), lastLiveAgeS: i64Ptr(1200),
				},
				{
					provider: "anthropic", accountID: "acct-1", windowKey: "five_hour",
					windowMinutes: 300, resetAtMs: reset2, status: StatusMeasured,
					leftPct: f64Ptr(20.0), lastLiveObsMs: i64Ptr(reset2 - 5*minMs), lastLiveAgeS: i64Ptr(300),
				},
			},
		},
		{
			name: "out_of_order_samples_sorted_by_observed_at",
			samples: []Sample{
				{
					ID: "acct-1", Provider: "anthropic", ObservedAtMs: reset1 + 5*minMs, Status: "ready",
					Windows: []WindowReading{{Key: "primary", Utilization: f64Ptr(0.0), ResetAtMs: reset2, ObservedAtMs: reset1 + 5*minMs}},
				},
				{
					ID: "acct-1", Provider: "anthropic", ObservedAtMs: reset1 - 10*minMs, Status: "ready",
					Windows: []WindowReading{{Key: "primary", Utilization: f64Ptr(0.70), ResetAtMs: reset1, ObservedAtMs: reset1 - 10*minMs}},
				},
			},
			want: []wantReset{
				{
					provider: "anthropic", accountID: "acct-1", windowKey: "primary",
					resetAtMs: reset1, status: StatusMeasured,
					leftPct: f64Ptr(30.0), lastLiveObsMs: i64Ptr(reset1 - 10*minMs), lastLiveAgeS: i64Ptr(600),
				},
			},
		},
		{
			name: "boundary_exact_1h_measured_and_1h_plus_1ms_unknown",
			samples: []Sample{
				{
					ID: "acct-exact", Provider: "anthropic", ObservedAtMs: reset1 - hourMs, Status: "ready",
					Windows: []WindowReading{{Key: "primary", Utilization: f64Ptr(0.50), ResetAtMs: reset1, ObservedAtMs: reset1 - hourMs}},
				},
				{
					ID: "acct-exact", Provider: "anthropic", ObservedAtMs: reset1 + minMs, Status: "ready",
					Windows: []WindowReading{{Key: "primary", Utilization: f64Ptr(0.0), ResetAtMs: reset2, ObservedAtMs: reset1 + minMs}},
				},
				{
					ID: "acct-stale", Provider: "anthropic", ObservedAtMs: reset1 - hourMs - 1, Status: "ready",
					Windows: []WindowReading{{Key: "primary", Utilization: f64Ptr(0.50), ResetAtMs: reset1, ObservedAtMs: reset1 - hourMs - 1}},
				},
				{
					ID: "acct-stale", Provider: "anthropic", ObservedAtMs: reset1 + minMs, Status: "ready",
					Windows: []WindowReading{{Key: "primary", Utilization: f64Ptr(0.0), ResetAtMs: reset2, ObservedAtMs: reset1 + minMs}},
				},
			},
			want: []wantReset{
				{
					provider: "anthropic", accountID: "acct-exact", windowKey: "primary",
					resetAtMs: reset1, status: StatusMeasured,
					leftPct: f64Ptr(50.0), lastLiveObsMs: i64Ptr(reset1 - hourMs), lastLiveAgeS: i64Ptr(3600),
				},
				{
					provider: "anthropic", accountID: "acct-stale", windowKey: "primary",
					resetAtMs: reset1, status: StatusUnknown,
					leftPct: nil, lastLiveObsMs: nil, lastLiveAgeS: nil,
				},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, skipped := DetectResets(tc.samples, now, tc.opts)
			if skipped != tc.wantSkipped {
				t.Errorf("skipped = %+v, want %+v", skipped, tc.wantSkipped)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("len(resets) = %d (%+v), want %d", len(got), got, len(tc.want))
			}
			for i, w := range tc.want {
				r := got[i]
				if r.Provider != w.provider || r.AccountID != w.accountID || r.WindowKey != w.windowKey {
					t.Errorf("[%d] key = (%s, %s, %s), want (%s, %s, %s)",
						i, r.Provider, r.AccountID, r.WindowKey, w.provider, w.accountID, w.windowKey)
				}
				if r.WindowMinutes != w.windowMinutes {
					t.Errorf("[%d] WindowMinutes = %d, want %d", i, r.WindowMinutes, w.windowMinutes)
				}
				if r.ResetAtMs != w.resetAtMs {
					t.Errorf("[%d] ResetAtMs = %d, want %d", i, r.ResetAtMs, w.resetAtMs)
				}
				if r.Status != w.status {
					t.Errorf("[%d] Status = %q, want %q", i, r.Status, w.status)
				}
				if r.RecordedAt != now.Unix() {
					t.Errorf("[%d] RecordedAt = %d, want %d", i, r.RecordedAt, now.Unix())
				}
				if w.leftPct == nil {
					if r.LeftPct != nil {
						t.Errorf("[%d] LeftPct = %v, want nil", i, *r.LeftPct)
					}
				} else if r.LeftPct == nil || !almostEqual(*r.LeftPct, *w.leftPct, 1e-9) {
					t.Errorf("[%d] LeftPct = %v, want %v", i, r.LeftPct, *w.leftPct)
				}
				if w.lastLiveObsMs == nil {
					if r.LastLiveObsMs != nil {
						t.Errorf("[%d] LastLiveObsMs = %v, want nil", i, *r.LastLiveObsMs)
					}
				} else if r.LastLiveObsMs == nil || *r.LastLiveObsMs != *w.lastLiveObsMs {
					t.Errorf("[%d] LastLiveObsMs = %v, want %d", i, r.LastLiveObsMs, *w.lastLiveObsMs)
				}
				if w.lastLiveAgeS == nil {
					if r.LastLiveAgeS != nil {
						t.Errorf("[%d] LastLiveAgeS = %v, want nil", i, *r.LastLiveAgeS)
					}
				} else if r.LastLiveAgeS == nil || *r.LastLiveAgeS != *w.lastLiveAgeS {
					t.Errorf("[%d] LastLiveAgeS = %v, want %d", i, r.LastLiveAgeS, *w.lastLiveAgeS)
				}
			}
		})
	}
}

func TestDetectResetsFromReader_MalformedLineCountedNotFatal(t *testing.T) {
	now := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)
	stream := strings.Join([]string{
		`not-valid-json`,
		``,
		`{"id":"acct-1","provider":"anthropic","observed_at":1791625800000,"status":"ready","fiveHourUtilization":0.30,"fiveHourResetAt":1791626400000}`,
		`{"provider":"anthropic","status":"ready"}`,
		`{"id":"acct-1","provider":"anthropic","observed_at":1791626700000,"status":"ready","fiveHourUtilization":0.05,"fiveHourResetAt":1791644400000}`,
		`[1, 2, 3]`,
	}, "\n")

	rows, skipped, err := DetectResetsFromReader(strings.NewReader(stream), now, DetectOpts{})
	if err != nil {
		t.Fatalf("DetectResetsFromReader returned fatal error on malformed lines: %v", err)
	}
	if skipped.MalformedLines != 3 {
		t.Errorf("skipped.MalformedLines = %d, want 3", skipped.MalformedLines)
	}
	if len(rows) != 1 {
		t.Fatalf("len(rows) = %d, want 1", len(rows))
	}
	if rows[0].Status != StatusMeasured || rows[0].LeftPct == nil || !almostEqual(*rows[0].LeftPct, 70.0, 1e-9) {
		t.Errorf("rows[0] = %+v, want measured with left_pct=70", rows[0])
	}
}

func TestStore_RecordResets_IdempotentAndList(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()

	obsMs := int64(1791625800000)
	ageS := int64(600)
	batch := []Reset{
		{
			Provider:      "anthropic",
			AccountID:     "acct-1",
			WindowKey:     "five_hour",
			WindowMinutes: 300,
			ResetAtMs:     1791626400000,
			LeftPct:       f64Ptr(65.0),
			LastLiveObsMs: &obsMs,
			LastLiveAgeS:  &ageS,
			Status:        StatusMeasured,
			RecordedAt:    1791626500,
		},
		{
			Provider:   "openai",
			AccountID:  "acct-2",
			WindowKey:  "primary",
			ResetAtMs:  1791630000000,
			Status:     StatusUnknown,
			RecordedAt: 1791630100,
		},
	}

	inserted, err := store.RecordResets(ctx, batch)
	if err != nil {
		t.Fatalf("RecordResets first call: %v", err)
	}
	if inserted != 2 {
		t.Fatalf("first RecordResets inserted = %d, want 2", inserted)
	}

	// Re-running RecordResets with the same resets must insert 0 rows.
	inserted, err = store.RecordResets(ctx, batch)
	if err != nil {
		t.Fatalf("RecordResets second call: %v", err)
	}
	if inserted != 0 {
		t.Fatalf("re-run RecordResets inserted = %d, want 0", inserted)
	}

	// Partial overlap inserts only the new row.
	more := []Reset{
		batch[0],
		{
			Provider:   "anthropic",
			AccountID:  "acct-1",
			WindowKey:  "family:fable",
			ResetAtMs:  1791700000000,
			LeftPct:    f64Ptr(25.0),
			Status:     StatusMeasured,
			RecordedAt: 1791700100,
		},
	}
	inserted, err = store.RecordResets(ctx, more)
	if err != nil {
		t.Fatalf("RecordResets overlap call: %v", err)
	}
	if inserted != 1 {
		t.Fatalf("overlap RecordResets inserted = %d, want 1", inserted)
	}

	filterTests := []struct {
		name      string
		opts      ListOpts
		wantCount int
	}{
		{name: "all", opts: ListOpts{}, wantCount: 3},
		{name: "by_provider", opts: ListOpts{Provider: "anthropic"}, wantCount: 2},
		{name: "by_account", opts: ListOpts{AccountID: "acct-2"}, wantCount: 1},
		{name: "by_since_ms", opts: ListOpts{SinceMs: 1791630000000}, wantCount: 2},
		{name: "by_limit", opts: ListOpts{Limit: 2}, wantCount: 2},
		{name: "combined", opts: ListOpts{Provider: "anthropic", AccountID: "acct-1", SinceMs: 1791650000000}, wantCount: 1},
	}
	for _, tc := range filterTests {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := store.List(ctx, tc.opts)
			if err != nil {
				t.Fatalf("List(%+v): %v", tc.opts, err)
			}
			if len(rows) != tc.wantCount {
				t.Fatalf("len(List(%+v)) = %d, want %d", tc.opts, len(rows), tc.wantCount)
			}
		})
	}

	// Verify round-trip values for both measured and unknown rows.
	openaiRows, err := store.List(ctx, ListOpts{Provider: "openai"})
	if err != nil {
		t.Fatalf("List openai: %v", err)
	}
	if len(openaiRows) != 1 {
		t.Fatalf("len(openaiRows) = %d, want 1", len(openaiRows))
	}
	u := openaiRows[0]
	if u.Status != StatusUnknown || u.LeftPct != nil || u.LastLiveObsMs != nil || u.LastLiveAgeS != nil || u.WindowMinutes != 0 {
		t.Errorf("unknown row round-trip = %+v, want nil nullable fields", u)
	}

	anthRows, err := store.List(ctx, ListOpts{Provider: "anthropic"})
	if err != nil {
		t.Fatalf("List anthropic: %v", err)
	}
	var foundFiveHour bool
	for _, r := range anthRows {
		if r.WindowKey == "five_hour" {
			foundFiveHour = true
			if r.WindowMinutes != 300 || r.LeftPct == nil || !almostEqual(*r.LeftPct, 65.0, 1e-9) {
				t.Errorf("five_hour row = %+v, want window_minutes=300 left_pct=65", r)
			}
			if r.LastLiveObsMs == nil || *r.LastLiveObsMs != obsMs || r.LastLiveAgeS == nil || *r.LastLiveAgeS != ageS {
				t.Errorf("five_hour live obs = (%v, %v), want (%d, %d)", r.LastLiveObsMs, r.LastLiveAgeS, obsMs, ageS)
			}
		}
	}
	if !foundFiveHour {
		t.Errorf("five_hour row not found in anthropic list")
	}
}

func TestSummarize(t *testing.T) {
	tests := []struct {
		name string
		rows []Reset
		want []Summary
	}{
		{
			name: "mean_ignores_unknown_rows",
			rows: []Reset{
				{Provider: "anthropic", WindowKey: "five_hour", Status: StatusMeasured, LeftPct: f64Ptr(40.0)},
				{Provider: "anthropic", WindowKey: "five_hour", Status: StatusUnknown, LeftPct: nil},
				{Provider: "anthropic", WindowKey: "five_hour", Status: StatusMeasured, LeftPct: f64Ptr(60.0)},
			},
			want: []Summary{
				{Provider: "anthropic", WindowKey: "five_hour", Count: 3, Measured: 2, Unknown: 1, MeanLeftPct: f64Ptr(50.0)},
			},
		},
		{
			name: "all_unknown_returns_nil_mean",
			rows: []Reset{
				{Provider: "openai", WindowKey: "primary", Status: StatusUnknown, LeftPct: nil},
				{Provider: "openai", WindowKey: "primary", Status: StatusUnknown, LeftPct: nil},
			},
			want: []Summary{
				{Provider: "openai", WindowKey: "primary", Count: 2, Measured: 0, Unknown: 2, MeanLeftPct: nil},
			},
		},
		{
			name: "multiple_groups_sorted",
			rows: []Reset{
				{Provider: "openai", WindowKey: "primary", Status: StatusMeasured, LeftPct: f64Ptr(80.0)},
				{Provider: "anthropic", WindowKey: "five_hour", Status: StatusMeasured, LeftPct: f64Ptr(20.0)},
				{Provider: "anthropic", WindowKey: "family:fable", Status: StatusMeasured, LeftPct: f64Ptr(30.0)},
			},
			want: []Summary{
				{Provider: "anthropic", WindowKey: "family:fable", Count: 1, Measured: 1, Unknown: 0, MeanLeftPct: f64Ptr(30.0)},
				{Provider: "anthropic", WindowKey: "five_hour", Count: 1, Measured: 1, Unknown: 0, MeanLeftPct: f64Ptr(20.0)},
				{Provider: "openai", WindowKey: "primary", Count: 1, Measured: 1, Unknown: 0, MeanLeftPct: f64Ptr(80.0)},
			},
		},
		{
			name: "empty_rows",
			rows: nil,
			want: []Summary{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Summarize(tc.rows)
			if len(got) != len(tc.want) {
				t.Fatalf("len(Summarize) = %d (%+v), want %d", len(got), got, len(tc.want))
			}
			for i, w := range tc.want {
				g := got[i]
				if g.Provider != w.Provider || g.WindowKey != w.WindowKey ||
					g.Count != w.Count || g.Measured != w.Measured || g.Unknown != w.Unknown {
					t.Errorf("[%d] got %+v, want %+v", i, g, w)
				}
				if w.MeanLeftPct == nil {
					if g.MeanLeftPct != nil {
						t.Errorf("[%d] MeanLeftPct = %v, want nil", i, *g.MeanLeftPct)
					}
				} else if g.MeanLeftPct == nil || !almostEqual(*g.MeanLeftPct, *w.MeanLeftPct, 1e-9) {
					t.Errorf("[%d] MeanLeftPct = %v, want %v", i, g.MeanLeftPct, *w.MeanLeftPct)
				}
			}
		})
	}
}

func TestStructJSON_NoEmailOrLabel(t *testing.T) {
	line1 := `{"id":"acct-opaque-1","provider":"anthropic","email":"secret@example.com","label":"personal-acct","observed_at":1791625800000,"status":"ready","fiveHourUtilization":0.4,"fiveHourResetAt":1791626400000}`
	line2 := `{"id":"acct-opaque-1","provider":"anthropic","email":"secret@example.com","label":"personal-acct","observed_at":1791626700000,"status":"ready","fiveHourUtilization":0.05,"fiveHourResetAt":1791644400000}`

	s1, err := ParseSampleLine([]byte(line1))
	if err != nil {
		t.Fatalf("ParseSampleLine 1: %v", err)
	}
	s2, err := ParseSampleLine([]byte(line2))
	if err != nil {
		t.Fatalf("ParseSampleLine 2: %v", err)
	}
	resets, skipped := DetectResets([]Sample{s1, s2}, time.Unix(1791626800, 0), DetectOpts{})
	if len(resets) != 1 {
		t.Fatalf("len(resets) = %d, want 1", len(resets))
	}
	summaries := Summarize(resets)

	var checkNoForbiddenKeys func(path string, v any)
	checkNoForbiddenKeys = func(path string, v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, val := range x {
				lk := strings.ToLower(k)
				if strings.Contains(lk, "email") || strings.Contains(lk, "label") {
					t.Errorf("forbidden JSON key %q at %s", k, path)
				}
				checkNoForbiddenKeys(path+"."+k, val)
			}
		case []any:
			for idx, elem := range x {
				checkNoForbiddenKeys(path+"[]", elem)
				_ = idx
			}
		}
	}

	values := []struct {
		name string
		val  any
	}{
		{"Sample", s1},
		{"WindowReading", s1.Windows[0]},
		{"Reset", resets[0]},
		{"Summary", summaries[0]},
		{"Skipped", skipped},
	}

	for _, item := range values {
		t.Run(item.name, func(t *testing.T) {
			raw, err := json.Marshal(item.val)
			if err != nil {
				t.Fatalf("json.Marshal(%s): %v", item.name, err)
			}
			text := string(raw)
			if strings.Contains(text, "secret@example.com") || strings.Contains(text, "personal-acct") {
				t.Errorf("%s JSON leaked email or label value: %s", item.name, text)
			}
			var decoded any
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatalf("json.Unmarshal(%s): %v", item.name, err)
			}
			checkNoForbiddenKeys(item.name, decoded)
		})
	}
}

func TestDetectResets_JitterIsNotAReset(t *testing.T) {
	const minMs = int64(60_000)
	reset1 := time.Date(2026, 10, 1, 17, 0, 0, 0, time.UTC).UnixMilli()
	reset2 := reset1 + 300*minMs
	mk := func(obs, resetAt int64, util float64) Sample {
		return Sample{ID: "a", Provider: "p", ObservedAtMs: obs, Status: "ready",
			Windows: []WindowReading{{Key: "five_hour", WindowMinutes: 300, Utilization: f64Ptr(util), ResetAtMs: resetAt, ObservedAtMs: obs}}}
	}
	samples := []Sample{
		mk(reset1-50*minMs, reset1, 0.10),
		mk(reset1-40*minMs, reset1+1000, 0.20), // +1s wobble
		mk(reset1-10*minMs, reset1-1000, 0.30), // back -1s
		mk(reset1+5*minMs, reset2, 0.01),
	}
	rows, _ := DetectResets(samples, time.Now(), DetectOpts{})
	if len(rows) != 1 {
		t.Fatalf("want 1 reset, got %d: %+v", len(rows), rows)
	}
	if rows[0].Status != StatusMeasured || rows[0].LeftPct == nil || !almostEqual(*rows[0].LeftPct, 70, 1e-9) {
		t.Fatalf("want measured 70%% left from last live reading, got %+v", rows[0])
	}
}

func TestParseSampleLines_OversizedLineDrainedNotFatal(t *testing.T) {
	big := `{"id":"x","pad":"` + strings.Repeat("a", 5<<20) + `"}`
	good := `{"id":"a","provider":"p","status":"ready","observed_at":"2026-10-01T12:00:00Z","fiveHourUtilization":0.5,"fiveHourResetAt":"2026-10-01T17:00:00Z"}`
	samples, skipped, err := ParseSampleLines(strings.NewReader(big + "\n" + good + "\n"))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if len(samples) != 1 || skipped.MalformedLines != 1 {
		t.Fatalf("want 1 sample and 1 malformed, got %d / %d", len(samples), skipped.MalformedLines)
	}
	if samples[0].ObservedAtMs == 0 || samples[0].Windows[0].ObservedAtMs == 0 {
		t.Fatalf("observedAt not parsed: %+v", samples[0])
	}
	if samples[0].Windows[0].WindowMinutes != 300 {
		t.Fatalf("five_hour WindowMinutes = %d, want 300", samples[0].Windows[0].WindowMinutes)
	}
}

func TestStore_RecordResets_RejectsInconsistentStatus(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	base := Reset{Provider: "p", AccountID: "a", WindowKey: "five_hour", ResetAtMs: 1000}
	bad1 := base
	bad1.Status = StatusUnknown
	bad1.LeftPct = f64Ptr(50)
	bad2 := base
	bad2.Status = StatusMeasured
	bad3 := base
	bad3.Status = StatusUnknown
	bad3.ResetAtMs = 0
	for i, r := range []Reset{bad1, bad2, bad3} {
		if _, err := s.RecordResets(ctx, []Reset{r}); err == nil {
			t.Fatalf("case %d: want error", i)
		}
	}
}

func TestDetectResets_ExpirySnapshotKeepsLastLiveReading(t *testing.T) {
	const minMs = int64(60_000)
	reset1 := time.Date(2026, 10, 1, 17, 0, 0, 0, time.UTC).UnixMilli()
	reset2 := reset1 + 300*minMs
	w := func(obs, resetAt int64, util *float64) Sample {
		return Sample{ID: "a", Provider: "p", ObservedAtMs: obs, Status: "ready",
			Windows: []WindowReading{{Key: "five_hour", WindowMinutes: 300, Utilization: util, ResetAtMs: resetAt, ObservedAtMs: obs}}}
	}
	samples := []Sample{
		w(reset1-10*minMs, reset1, f64Ptr(0.30)),
		w(reset1-10*minMs, reset1, nil), // expiry snapshot: same timestamps, utilization cleared
		w(reset1+5*minMs, reset2, f64Ptr(0.01)),
	}
	rows, _ := DetectResets(samples, time.Now(), DetectOpts{})
	if len(rows) != 1 || rows[0].Status != StatusMeasured || rows[0].LeftPct == nil || !almostEqual(*rows[0].LeftPct, 70, 1e-9) {
		t.Fatalf("want one measured reset with 70%% left, got %+v", rows)
	}
}

func TestParseSampleLine_LegacyWeeklyFields(t *testing.T) {
	legacy := `{"id":"a","provider":"anthropic","observed_at":1790856000000,"status":"ready","sevenDayUtilization":0.4,"sevenDayResetAt":1791460800000}`
	s, err := ParseSampleLine([]byte(legacy))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Windows) != 1 || s.Windows[0].Key != legacyWeeklyKey || s.Windows[0].WindowMinutes != 10080 ||
		s.Windows[0].Utilization == nil || *s.Windows[0].Utilization != 0.4 || s.Windows[0].ResetAtMs != 1791460800000 {
		t.Fatalf("legacy weekly not parsed: %+v", s.Windows)
	}
	both := `{"id":"a","provider":"anthropic","observed_at":1790856000000,"status":"ready","windows":[{"slot":"primary","windowMinutes":10080,"utilization":0.42,"resetAt":1791460800000}],"sevenDayUtilization":0.4,"sevenDayResetAt":1791460800000}`
	s, err = ParseSampleLine([]byte(both))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Windows) != 1 || s.Windows[0].Key != "primary" {
		t.Fatalf("structured weekly must win without a second reading: %+v", s.Windows)
	}
}

func TestStore_RecordResets_JitteredOverlapIsOneReset(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	base := time.Date(2026, 10, 1, 17, 0, 0, 0, time.UTC).UnixMilli()
	mk := func(resetAt int64) Reset {
		return Reset{Provider: "p", AccountID: "a", WindowKey: "five_hour", ResetAtMs: resetAt, Status: StatusUnknown}
	}
	if n, err := s.RecordResets(ctx, []Reset{mk(base)}); err != nil || n != 1 {
		t.Fatalf("first import: n=%d err=%v", n, err)
	}
	if n, err := s.RecordResets(ctx, []Reset{mk(base + 30_000)}); err != nil || n != 0 {
		t.Fatalf("overlapping import with a 30s-shifted estimate must add nothing: n=%d err=%v", n, err)
	}
	if n, err := s.RecordResets(ctx, []Reset{mk(base + 5*3600_000)}); err != nil || n != 1 {
		t.Fatalf("a real next window must still insert: n=%d err=%v", n, err)
	}
}

func TestStore_RecordResets_SameKeyWithinTenMinutesIsOneReset(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	base := time.Date(2026, 10, 1, 17, 0, 0, 0, time.UTC).UnixMilli()
	mk := func(resetAt int64) Reset {
		return Reset{Provider: "p", AccountID: "a", WindowKey: "five_hour", WindowMinutes: 300, ResetAtMs: resetAt, Status: StatusUnknown}
	}
	if n, err := s.RecordResets(ctx, []Reset{mk(base)}); err != nil || n != 1 {
		t.Fatalf("first import: n=%d err=%v", n, err)
	}
	// Anchors that differ by 90s (T+45s vs T-45s) are one rollover.
	if n, err := s.RecordResets(ctx, []Reset{mk(base - 90_000)}); err != nil || n != 0 {
		t.Fatalf("90s-shifted anchor must dedupe: n=%d err=%v", n, err)
	}
	if n, err := s.RecordResets(ctx, []Reset{mk(base + 9*60_000)}); err != nil || n != 0 {
		t.Fatalf("same key 9 minutes later must dedupe: n=%d err=%v", n, err)
	}
	if n, err := s.RecordResets(ctx, []Reset{mk(base + 11*60_000)}); err != nil || n != 1 {
		t.Fatalf("same key 11 minutes later must insert: n=%d err=%v", n, err)
	}
	rows, err := s.List(ctx, ListOpts{})
	if err != nil || len(rows) != 2 {
		t.Fatalf("want 2 stored resets, got %d (err=%v)", len(rows), err)
	}
}

func TestStore_RecordResets_EqualLengthDistinctKeysBothRecord(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	week := time.Date(2026, 10, 4, 17, 0, 0, 0, time.UTC).UnixMilli()
	mk := func(key string) Reset {
		return Reset{Provider: "p", AccountID: "a", WindowKey: key, WindowMinutes: 10080, ResetAtMs: week, Status: StatusUnknown}
	}
	if n, err := s.RecordResets(ctx, []Reset{mk("primary")}); err != nil || n != 1 {
		t.Fatalf("primary: n=%d err=%v", n, err)
	}
	if n, err := s.RecordResets(ctx, []Reset{mk("secondary")}); err != nil || n != 1 {
		t.Fatalf("a distinct slot of equal length must record: n=%d err=%v", n, err)
	}
	if n, err := s.RecordResets(ctx, []Reset{mk("family:opus"), mk("family:sonnet")}); err != nil || n != 2 {
		t.Fatalf("family windows must stay separate: n=%d err=%v", n, err)
	}
}

func TestStore_RecordResets_UnknownRowDoesNotSuppressOtherKey(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	week := time.Date(2026, 10, 4, 17, 0, 0, 0, time.UTC).UnixMilli()
	unknown := Reset{Provider: "p", AccountID: "a", WindowKey: "primary", WindowMinutes: 10080, ResetAtMs: week, Status: StatusUnknown}
	if n, err := s.RecordResets(ctx, []Reset{unknown}); err != nil || n != 1 {
		t.Fatalf("unknown row: n=%d err=%v", n, err)
	}
	measured := Reset{Provider: "p", AccountID: "a", WindowKey: "secondary", WindowMinutes: 10080, ResetAtMs: week + 20_000,
		LeftPct: f64Ptr(35), LastLiveObsMs: i64Ptr(week - 60_000), LastLiveAgeS: i64Ptr(80), Status: StatusMeasured}
	if n, err := s.RecordResets(ctx, []Reset{measured}); err != nil || n != 1 {
		t.Fatalf("measured reset under another key must record: n=%d err=%v", n, err)
	}
	rows, err := s.List(ctx, ListOpts{})
	if err != nil {
		t.Fatal(err)
	}
	var gotMeasured bool
	for _, r := range rows {
		if r.WindowKey == "secondary" && r.Status == StatusMeasured && r.LeftPct != nil && *r.LeftPct == 35 {
			gotMeasured = true
		}
	}
	if !gotMeasured {
		t.Fatalf("measured reset missing: %+v", rows)
	}
}

// Legacy sevenDay* fields and the structured weekly slot describe one quota:
// the same rollover seen through each, in one import or across two, is one row.
func TestLegacyAndStructuredWeekly_SameResetIsOneRow(t *testing.T) {
	const obs0 = int64(1790856000000)
	w1 := obs0 + 30*60_000
	w2 := w1 + 7*24*3600_000
	legacyLine := func(obs, reset int64, util float64) string {
		return fmt.Sprintf(`{"id":"a","provider":"claude","observed_at":%d,"status":"ready","sevenDayUtilization":%g,"sevenDayResetAt":%d}`, obs, util, reset)
	}
	structLine := func(obs, reset int64, util float64) string {
		return fmt.Sprintf(`{"id":"a","provider":"claude","observed_at":%d,"status":"ready","windows":[{"slot":"secondary","windowMinutes":10080,"utilization":%g,"resetAt":%d}]}`, obs, util, reset)
	}
	detect := func(lines ...string) []Reset {
		t.Helper()
		rows, _, err := DetectResetsFromReader(strings.NewReader(strings.Join(lines, "\n")), time.Now(), DetectOpts{})
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}

	// One import that switches from legacy to structured across the reset.
	mixed := detect(legacyLine(obs0, w1, 0.6), structLine(w1+5*60_000, w2, 0.01))
	if len(mixed) != 1 || mixed[0].WindowKey != legacyWeeklyKey || mixed[0].ResetAtMs != w1 || mixed[0].Status != StatusMeasured {
		t.Fatalf("mixed import: want one measured reset at w1, got %+v", mixed)
	}

	// Two imports, one per format, with the structured estimate 20s off.
	s := testStore(t)
	ctx := context.Background()
	legacyRows := detect(legacyLine(obs0, w1, 0.6), legacyLine(w1+5*60_000, w2, 0.01))
	structRows := detect(structLine(obs0, w1+20_000, 0.6), structLine(w1+5*60_000, w2, 0.01))
	if len(legacyRows) != 1 || len(structRows) != 1 {
		t.Fatalf("each import must detect one reset: legacy=%+v struct=%+v", legacyRows, structRows)
	}
	if n, err := s.RecordResets(ctx, legacyRows); err != nil || n != 1 {
		t.Fatalf("legacy import: n=%d err=%v", n, err)
	}
	if n, err := s.RecordResets(ctx, structRows); err != nil || n != 0 {
		t.Fatalf("structured import of the same reset must add nothing: n=%d err=%v", n, err)
	}
}

func measuredReset(key string, resetAt int64, left float64) Reset {
	return Reset{Provider: "p", AccountID: "a", WindowKey: key, WindowMinutes: 10080, ResetAtMs: resetAt,
		LeftPct: f64Ptr(left), LastLiveObsMs: i64Ptr(resetAt - 600_000), LastLiveAgeS: i64Ptr(600), Status: StatusMeasured}
}

func unknownReset(key string, resetAt int64) Reset {
	return Reset{Provider: "p", AccountID: "a", WindowKey: key, WindowMinutes: 10080, ResetAtMs: resetAt, Status: StatusUnknown}
}

func listAll(t *testing.T, s *Store) []Reset {
	t.Helper()
	rows, err := s.List(context.Background(), ListOpts{})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// An unknown row stored first is upgraded in place by a measured import of
// the same rollover; its reset time and unique key do not move.
func TestStore_RecordResets_MeasuredUpgradesUnknown(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	week := time.Date(2026, 10, 4, 17, 0, 0, 0, time.UTC).UnixMilli()
	if n, err := s.RecordResets(ctx, []Reset{unknownReset("secondary", week)}); err != nil || n != 1 {
		t.Fatalf("unknown: n=%d err=%v", n, err)
	}
	m := measuredReset("secondary", week+2*60_000, 30)
	m.RecordedAt = 1791000000
	if n, err := s.RecordResets(ctx, []Reset{m}); err != nil || n != 0 {
		t.Fatalf("measured upgrade must insert nothing: n=%d err=%v", n, err)
	}
	rows := listAll(t, s)
	if len(rows) != 1 {
		t.Fatalf("want one row, got %+v", rows)
	}
	r := rows[0]
	if r.Status != StatusMeasured || r.LeftPct == nil || *r.LeftPct != 30 || r.ResetAtMs != week ||
		r.LastLiveObsMs == nil || *r.LastLiveObsMs != *m.LastLiveObsMs ||
		r.LastLiveAgeS == nil || *r.LastLiveAgeS != 600 || r.RecordedAt != 1791000000 || r.WindowMinutes != 10080 {
		t.Fatalf("want the unknown row upgraded to the measurement at the stored time, got %+v", r)
	}
	// Another measured import of the same rollover changes nothing.
	if n, err := s.RecordResets(ctx, []Reset{measuredReset("secondary", week-60_000, 80)}); err != nil || n != 0 {
		t.Fatalf("second measured: n=%d err=%v", n, err)
	}
	if rows := listAll(t, s); len(rows) != 1 || *rows[0].LeftPct != 30 {
		t.Fatalf("a measured row must not be replaced, got %+v", rows)
	}
}

// A measured row is never replaced by an unknown import, and an unknown
// import never inserts beside it.
func TestStore_RecordResets_UnknownLeavesMeasured(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	week := time.Date(2026, 10, 4, 17, 0, 0, 0, time.UTC).UnixMilli()
	m := measuredReset("secondary", week, 42)
	m.RecordedAt = 1791000000
	if n, err := s.RecordResets(ctx, []Reset{m}); err != nil || n != 1 {
		t.Fatalf("measured: n=%d err=%v", n, err)
	}
	u := unknownReset("secondary", week+3*60_000)
	u.RecordedAt = 1792000000
	if n, err := s.RecordResets(ctx, []Reset{u}); err != nil || n != 0 {
		t.Fatalf("unknown: n=%d err=%v", n, err)
	}
	rows := listAll(t, s)
	if len(rows) != 1 {
		t.Fatalf("want one row, got %+v", rows)
	}
	r := rows[0]
	if r.Status != StatusMeasured || *r.LeftPct != 42 || r.ResetAtMs != week || r.RecordedAt != 1791000000 {
		t.Fatalf("measured row changed: %+v", r)
	}
}

// A sampler that switches from the legacy weekly fields to the structured
// window shortly before a reset gives the detector two estimates of that reset
// further apart than its jitter tolerance: an unknown one from the stale legacy
// reading and a measured one from the structured reading. The store keeps one
// measured row.
func TestFormatSwitchBeforeReset_KeepsMeasurement(t *testing.T) {
	w1 := time.Date(2026, 10, 4, 17, 0, 0, 0, time.UTC).UnixMilli()
	w2 := w1 + 2*60_000 + 7*24*3600_000
	legacy := fmt.Sprintf(`{"id":"a","provider":"claude","observed_at":%d,"status":"ready","sevenDayUtilization":0.6,"sevenDayResetAt":%d}`,
		w1-2*3600_000, w1)
	structLine := func(obs, reset int64, util float64) string {
		return fmt.Sprintf(`{"id":"a","provider":"claude","observed_at":%d,"status":"ready","windows":[{"slot":"secondary","windowMinutes":10080,"utilization":%g,"resetAt":%d}]}`, obs, util, reset)
	}
	lines := strings.Join([]string{legacy, structLine(w1-10*60_000, w1+2*60_000, 0.7), structLine(w1+5*60_000, w2, 0.01)}, "\n")
	resets, _, err := DetectResetsFromReader(strings.NewReader(lines), time.Now(), DetectOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if len(resets) != 2 || resets[0].Status != StatusUnknown || resets[1].Status != StatusMeasured {
		t.Fatalf("detector: want unknown then measured, got %+v", resets)
	}

	s := testStore(t)
	ctx := context.Background()
	if n, err := s.RecordResets(ctx, resets); err != nil || n != 1 {
		t.Fatalf("record: n=%d err=%v", n, err)
	}
	rows := listAll(t, s)
	if len(rows) != 1 || rows[0].Status != StatusMeasured || rows[0].LeftPct == nil || !almostEqual(*rows[0].LeftPct, 30, 1e-9) ||
		rows[0].WindowKey != legacyWeeklyKey || rows[0].ResetAtMs != w1 {
		t.Fatalf("want one measured row at the first estimate, got %+v", rows)
	}
	sum := Summarize(rows)
	if len(sum) != 1 || sum[0].Count != 1 || sum[0].Measured != 1 {
		t.Fatalf("summary: %+v", sum)
	}
}

// insertRaw writes a row directly, as an earlier revision of the detector and
// store would have.
func insertRaw(t *testing.T, s *Store, provider, key string, minutes int, resetAt int64, left *float64) {
	t.Helper()
	status := StatusUnknown
	var obs, age *int64
	if left != nil {
		status = StatusMeasured
		obs, age = i64Ptr(resetAt-600_000), i64Ptr(600)
	}
	if _, err := s.db.Exec(`INSERT INTO quota_resets (provider, account_id, window_key, window_minutes,
		reset_at_ms, left_pct, last_live_obs_ms, last_live_age_s, status, recorded_at)
		VALUES (?, 'a', ?, ?, ?, ?, ?, ?, ?, 1)`,
		provider, key, minutes, resetAt, toNullFloat64(left), toNullInt64(obs), toNullInt64(age), status); err != nil {
		t.Fatal(err)
	}
}

// Rows an earlier revision stored under "seven_day" are the weekly slot now
// keyed legacyWeeklyKey: a replay must not count one rollover under both keys.
func TestStore_RecordResets_NormalizesLegacyWeeklyKey(t *testing.T) {
	ctx := context.Background()
	week := time.Date(2026, 10, 4, 17, 0, 0, 0, time.UTC).UnixMilli()
	five := Reset{Provider: "p", AccountID: "a", WindowKey: "five_hour", WindowMinutes: 300, ResetAtMs: week + 3600_000, Status: StatusUnknown}

	cases := []struct {
		name       string
		seed       func(s *Store)
		replay     []Reset
		wantLeft   *float64
		wantInsert int
	}{
		{"lone legacy row is renamed", func(s *Store) { insertRaw(t, s, "p", "seven_day", 10080, week, f64Ptr(55)) },
			[]Reset{five}, f64Ptr(55), 1},
		{"measured legacy, unknown replay", func(s *Store) { insertRaw(t, s, "p", "seven_day", 10080, week, f64Ptr(55)) },
			[]Reset{unknownReset("secondary", week+90_000)}, f64Ptr(55), 0},
		{"unknown legacy, measured replay", func(s *Store) { insertRaw(t, s, "p", "seven_day", 10080, week, nil) },
			[]Reset{measuredReset("secondary", week+5*60_000, 20)}, f64Ptr(20), 0},
		{"measured legacy beside unknown secondary", func(s *Store) {
			insertRaw(t, s, "p", "seven_day", 10080, week, f64Ptr(55))
			insertRaw(t, s, "p", "secondary", 10080, week+60_000, nil)
		}, []Reset{five}, f64Ptr(55), 1},
		{"unknown legacy beside measured secondary", func(s *Store) {
			insertRaw(t, s, "p", "seven_day", 10080, week, nil)
			insertRaw(t, s, "p", "secondary", 10080, week, f64Ptr(66))
		}, []Reset{five}, f64Ptr(66), 1},
		{"unknown legacy beside unknown secondary", func(s *Store) {
			insertRaw(t, s, "p", "seven_day", 10080, week, nil)
			insertRaw(t, s, "p", "secondary", 10080, week-60_000, nil)
		}, []Reset{five}, nil, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := testStore(t)
			tc.seed(s)
			if n, err := s.RecordResets(ctx, tc.replay); err != nil || n != tc.wantInsert {
				t.Fatalf("record: n=%d err=%v", n, err)
			}
			var weekly []Reset
			for _, r := range listAll(t, s) {
				if r.WindowKey == "seven_day" {
					t.Fatalf("legacy row left behind: %+v", r)
				}
				if r.WindowKey == "secondary" {
					weekly = append(weekly, r)
				}
			}
			if len(weekly) != 1 {
				t.Fatalf("want one weekly row, got %+v", weekly)
			}
			got := weekly[0]
			if (tc.wantLeft == nil) != (got.LeftPct == nil) || (tc.wantLeft != nil && *got.LeftPct != *tc.wantLeft) {
				t.Fatalf("weekly row left_pct: got %+v, want %v", got, tc.wantLeft)
			}
			if (got.Status == StatusMeasured) != (got.LeftPct != nil) {
				t.Fatalf("status inconsistent with left_pct: %+v", got)
			}
			for _, sm := range Summarize(listAll(t, s)) {
				if sm.WindowKey == "secondary" && sm.Count != 1 {
					t.Fatalf("summary counts the rollover %d times", sm.Count)
				}
			}
		})
	}
}

// Normalization renames only "seven_day" rows of 10080 minutes for the
// providers being recorded, merges only within the same provider and account,
// and is a no-op on a second run.
func TestStore_RecordResets_LegacyNormalizationIsScopedAndIdempotent(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	week := time.Date(2026, 10, 4, 17, 0, 0, 0, time.UTC).UnixMilli()
	insertRaw(t, s, "p", "seven_day", 10080, week, nil)
	insertRaw(t, s, "p", "seven_day", 300, week+30_000, nil)
	insertRaw(t, s, "p", "primary", 10080, week, f64Ptr(10))
	insertRaw(t, s, "q", "seven_day", 10080, week, nil)
	insertRaw(t, s, "q", "secondary", 10080, week, f64Ptr(70))

	snapshot := func() map[string]string {
		out := map[string]string{}
		for _, r := range listAll(t, s) {
			left := "nil"
			if r.LeftPct != nil {
				left = fmt.Sprint(*r.LeftPct)
			}
			out[fmt.Sprintf("%s/%s/%d/%d", r.Provider, r.WindowKey, r.WindowMinutes, r.ResetAtMs)] = r.Status + ":" + left
		}
		return out
	}

	five := Reset{Provider: "p", AccountID: "a", WindowKey: "five_hour", WindowMinutes: 300, ResetAtMs: week + 3600_000, Status: StatusUnknown}
	if n, err := s.RecordResets(ctx, []Reset{five}); err != nil || n != 1 {
		t.Fatalf("first: n=%d err=%v", n, err)
	}
	first := snapshot()
	want := map[string]string{
		fmt.Sprintf("p/secondary/10080/%d", week):        "unknown:nil",
		fmt.Sprintf("p/seven_day/300/%d", week+30_000):   "unknown:nil",
		fmt.Sprintf("p/primary/10080/%d", week):          "measured:10",
		fmt.Sprintf("q/seven_day/10080/%d", week):        "unknown:nil",
		fmt.Sprintf("q/secondary/10080/%d", week):        "measured:70",
		fmt.Sprintf("p/five_hour/300/%d", week+3600_000): "unknown:nil",
	}
	if fmt.Sprint(first) != fmt.Sprint(want) {
		t.Fatalf("after first run:\n got %v\nwant %v", first, want)
	}
	if n, err := s.RecordResets(ctx, []Reset{five}); err != nil || n != 0 {
		t.Fatalf("second: n=%d err=%v", n, err)
	}
	if second := snapshot(); fmt.Sprint(second) != fmt.Sprint(first) {
		t.Fatalf("second run changed rows:\n got %v\nwant %v", second, first)
	}
}

// The dedupe lookup runs under the write lock, so it must be an index range
// probe, never a scan of the account's history.
func TestStore_ResetDupQueryUsesIndex(t *testing.T) {
	s := testStore(t)
	rows, err := s.db.Query("EXPLAIN QUERY PLAN "+resetDupSQL, "p", "a", "k", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plan, "; ")
	if !strings.Contains(joined, "SEARCH") || !strings.Contains(joined, "INDEX") ||
		!strings.Contains(joined, "window_key=?") || !strings.Contains(joined, "reset_at_ms>") {
		t.Fatalf("dedupe query must probe an index on key and time range, plan: %s", joined)
	}
}

// RecordResets reads (dedupe) and then writes. A deferred transaction that does
// so fails at once with SQLITE_BUSY_SNAPSHOT when another connection commits in
// between; it must begin immediate and wait instead.
func TestStore_RecordResets_ConcurrentWritersDoNotAbort(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "test.db")
	const handles = 4
	stores := make([]*Store, handles)
	for i := range stores {
		d, err := db.Open(path, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { d.Close() })
		if i == 0 {
			if err := d.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
		}
		stores[i] = NewStore(d.SqlDB())
	}
	base := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	for r := 0; r < 30; r++ {
		start := make(chan struct{})
		errs := make([]error, handles)
		var wg sync.WaitGroup
		for i, st := range stores {
			wg.Add(1)
			go func(i int, st *Store) {
				defer wg.Done()
				<-start
				_, errs[i] = st.RecordResets(ctx, []Reset{{Provider: "p", AccountID: fmt.Sprintf("a%d", i), WindowKey: "five_hour",
					WindowMinutes: 300, ResetAtMs: base + int64(r)*3600_000*6, Status: StatusUnknown}})
			}(i, st)
		}
		close(start)
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d handle %d: %v", r, i, err)
			}
		}
	}
}
