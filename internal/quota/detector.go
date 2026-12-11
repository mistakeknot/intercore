package quota

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// StatusMeasured indicates a reset with a valid pre-reset live observation within 1 hour.
	StatusMeasured = "measured"
	// StatusUnknown indicates a reset with no valid live observation within 1 hour before reset.
	StatusUnknown = "unknown"

	maxLiveAgeMs = int64(time.Hour / time.Millisecond)
)

// WindowReading is a single quota window observation from a pool sample.
type WindowReading struct {
	Key           string   `json:"key"`
	WindowMinutes int      `json:"window_minutes,omitempty"`
	Utilization   *float64 `json:"utilization,omitempty"`
	ResetAtMs     int64    `json:"reset_at_ms"`
	ObservedAtMs  int64    `json:"observed_at_ms"`
}

// Sample represents one parsed account-pool sample line.
// ID is an opaque account identifier (never an email or label).
type Sample struct {
	ID           string          `json:"id"`
	Provider     string          `json:"provider"`
	ObservedAtMs int64           `json:"observed_at_ms"`
	Status       string          `json:"status"`
	Windows      []WindowReading `json:"windows,omitempty"`
}

// Reset represents a detected quota window reset and its unspent quota reading.
type Reset struct {
	ID            int64    `json:"id,omitempty"`
	Provider      string   `json:"provider"`
	AccountID     string   `json:"account_id"`
	WindowKey     string   `json:"window_key"`
	WindowMinutes int      `json:"window_minutes,omitempty"`
	ResetAtMs     int64    `json:"reset_at_ms"`
	LeftPct       *float64 `json:"left_pct"`
	LastLiveObsMs *int64   `json:"last_live_obs_ms"`
	LastLiveAgeS  *int64   `json:"last_live_age_s"`
	Status        string   `json:"status"`
	RecordedAt    int64    `json:"recorded_at"`
}

// DetectOpts configures reset detection.
type DetectOpts struct {
	DisabledAccounts map[string]bool
}

// Skipped counts samples and lines skipped during parsing and detection.
type Skipped struct {
	MalformedLines   int `json:"malformed_lines"`
	NonReadySamples  int `json:"non_ready_samples"`
	DisabledAccounts int `json:"disabled_accounts"`
}

// Summary aggregates reset rows by (provider, window_key).
type Summary struct {
	Provider    string   `json:"provider"`
	WindowKey   string   `json:"window_key"`
	Count       int      `json:"count"`
	Measured    int      `json:"measured"`
	Unknown     int      `json:"unknown"`
	MeanLeftPct *float64 `json:"mean_left_pct"`
}

type rawWindow struct {
	Slot          string          `json:"slot"`
	WindowMinutes int             `json:"windowMinutes"`
	Utilization   *float64        `json:"utilization"`
	ResetAt       json.RawMessage `json:"resetAt"`
	ObservedAt    json.RawMessage `json:"observedAt"`
}

type rawFamilyWindow struct {
	WindowMinutes int             `json:"windowMinutes"`
	Utilization   *float64        `json:"utilization"`
	ResetAt       json.RawMessage `json:"resetAt"`
	ObservedAt    json.RawMessage `json:"observedAt"`
}

type rawSample struct {
	ID                  string                      `json:"id"`
	Provider            string                      `json:"provider"`
	TS                  json.RawMessage             `json:"ts"`
	ObservedAt          json.RawMessage             `json:"observed_at"`
	ObservedAtCamel     json.RawMessage             `json:"observedAt"`
	Status              string                      `json:"status"`
	Windows             []*rawWindow                `json:"windows"`
	FiveHourUtilization *float64                    `json:"fiveHourUtilization"`
	FiveHourResetAt     json.RawMessage             `json:"fiveHourResetAt"`
	FamilyWeekly        map[string]*rawFamilyWindow `json:"familyWeekly"`
	SevenDayUtilization *float64                    `json:"sevenDayUtilization"`
	SevenDayResetAt     json.RawMessage             `json:"sevenDayResetAt"`
}

// ParseSampleLine parses a single JSON pool sample line into a Sample.
// Unknown fields (including any PII such as email or label) are ignored,
// and null window entries are skipped.
func ParseSampleLine(line []byte) (Sample, error) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return Sample{}, errors.New("parse sample: empty line")
	}
	if trimmed[0] != '{' {
		return Sample{}, errors.New("parse sample: expected JSON object")
	}

	var raw rawSample
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return Sample{}, fmt.Errorf("parse sample: %w", err)
	}
	if raw.ID == "" {
		return Sample{}, errors.New("parse sample: missing id")
	}
	if raw.Provider == "" {
		return Sample{}, errors.New("parse sample: missing provider")
	}

	obsMs, hasObs, err := parseTimestampMs(firstRaw(raw.ObservedAt, raw.ObservedAtCamel))
	if err != nil {
		return Sample{}, fmt.Errorf("parse sample observed_at: %w", err)
	}
	tsMs, hasTS, err := parseTimestampMs(raw.TS)
	if err != nil {
		return Sample{}, fmt.Errorf("parse sample ts: %w", err)
	}
	sampleObsMs := obsMs
	if !hasObs || sampleObsMs == 0 {
		if hasTS {
			sampleObsMs = tsMs
		}
	}

	sample := Sample{
		ID:           raw.ID,
		Provider:     raw.Provider,
		ObservedAtMs: sampleObsMs,
		Status:       raw.Status,
	}

	for _, rw := range raw.Windows {
		if rw == nil || rw.Slot == "" {
			continue
		}
		resetMs, _, err := parseTimestampMs(rw.ResetAt)
		if err != nil {
			return Sample{}, fmt.Errorf("parse window %q resetAt: %w", rw.Slot, err)
		}
		wObsMs, hasWObs, err := parseTimestampMs(rw.ObservedAt)
		if err != nil {
			return Sample{}, fmt.Errorf("parse window %q observedAt: %w", rw.Slot, err)
		}
		if !hasWObs || wObsMs == 0 {
			wObsMs = sampleObsMs
		}
		sample.Windows = append(sample.Windows, WindowReading{
			Key:           rw.Slot,
			WindowMinutes: rw.WindowMinutes,
			Utilization:   copyFloatPtr(rw.Utilization),
			ResetAtMs:     resetMs,
			ObservedAtMs:  wObsMs,
		})
	}

	fiveResetMs, hasFiveReset, err := parseTimestampMs(raw.FiveHourResetAt)
	if err != nil {
		return Sample{}, fmt.Errorf("parse fiveHourResetAt: %w", err)
	}
	if raw.FiveHourUtilization != nil || (hasFiveReset && fiveResetMs > 0) {
		sample.Windows = append(sample.Windows, WindowReading{
			Key:           "five_hour",
			WindowMinutes: 300,
			Utilization:   copyFloatPtr(raw.FiveHourUtilization),
			ResetAtMs:     fiveResetMs,
			ObservedAtMs:  sampleObsMs,
		})
	}

	// The pool sampler's legacy weekly fields: used only when no structured
	// weekly window (10080 minutes) is present, so one sample never yields two
	// readings for the same weekly quota. They are keyed as the structured
	// weekly slot, so a reset seen once through each yields one series and one
	// stored row.
	sevenResetMs, hasSevenReset, err := parseTimestampMs(raw.SevenDayResetAt)
	if err != nil {
		return Sample{}, fmt.Errorf("parse sevenDayResetAt: %w", err)
	}
	if raw.SevenDayUtilization != nil || (hasSevenReset && sevenResetMs > 0) {
		hasWeekly := false
		for _, w := range sample.Windows {
			if w.WindowMinutes == 10080 {
				hasWeekly = true
				break
			}
		}
		if !hasWeekly {
			sample.Windows = append(sample.Windows, WindowReading{
				Key:           legacyWeeklyKey,
				WindowMinutes: 10080,
				Utilization:   copyFloatPtr(raw.SevenDayUtilization),
				ResetAtMs:     sevenResetMs,
				ObservedAtMs:  sampleObsMs,
			})
		}
	}

	if len(raw.FamilyWeekly) > 0 {
		names := make([]string, 0, len(raw.FamilyWeekly))
		for name := range raw.FamilyWeekly {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			fw := raw.FamilyWeekly[name]
			if name == "" || fw == nil {
				continue
			}
			resetMs, _, err := parseTimestampMs(fw.ResetAt)
			if err != nil {
				return Sample{}, fmt.Errorf("parse familyWeekly %q resetAt: %w", name, err)
			}
			wObsMs, hasWObs, err := parseTimestampMs(fw.ObservedAt)
			if err != nil {
				return Sample{}, fmt.Errorf("parse familyWeekly %q observedAt: %w", name, err)
			}
			if !hasWObs || wObsMs == 0 {
				wObsMs = sampleObsMs
			}
			sample.Windows = append(sample.Windows, WindowReading{
				Key:           "family:" + name,
				WindowMinutes: fw.WindowMinutes,
				Utilization:   copyFloatPtr(fw.Utilization),
				ResetAtMs:     resetMs,
				ObservedAtMs:  wObsMs,
			})
		}
	}

	return sample, nil
}

// ParseSampleLines parses JSONL sample lines from r. Malformed lines are
// counted in Skipped.MalformedLines rather than aborting the stream; blank
// lines are ignored. Only underlying read errors are returned.
func ParseSampleLines(r io.Reader) ([]Sample, Skipped, error) {
	return ReadSamplesBounded(r, MaxSampleLineBytes)
}

// DetectResetsFromReader parses JSONL samples from r and detects quota resets.
// Malformed lines are counted in Skipped.MalformedLines and are not fatal.
func DetectResetsFromReader(r io.Reader, now time.Time, opts DetectOpts) ([]Reset, Skipped, error) {
	samples, parseSkipped, err := ParseSampleLines(r)
	if err != nil {
		return nil, parseSkipped, err
	}
	rows, skipped := DetectResets(samples, now, opts)
	skipped.MalformedLines += parseSkipped.MalformedLines
	return rows, skipped, nil
}

// legacyWeeklyKey is the window key given to the legacy sevenDay* weekly
// fields. Only the Claude account adapter emits them, and its structured
// weekly (10080-minute) window is the "secondary" slot.
const legacyWeeklyKey = "secondary"

// resetJitterMs is the tolerance within which differing ResetAtMs values are
// treated as the same window rather than a reset.
const resetJitterMs = 60_000

// resetDedupeMs is the store-level window within which two resets of the same
// quota are one rollover (see RecordResets).
const resetDedupeMs = 10 * 60_000

// MaxSampleLineBytes bounds memory per JSONL sample line.
const MaxSampleLineBytes = 1 << 20

type seriesKey struct {
	provider  string
	accountID string
	windowKey string
}

// DetectResets detects quota window resets from a slice of samples.
//
// Readings are grouped by (provider, account_id, window_key) and ordered by
// ObservedAtMs. Whenever ResetAtMs moves forward between consecutive readings,
// a Reset is emitted for the ended window. The unspent quota percentage comes
// from the last reading of that ended window observed strictly before and
// within 1 hour of its ResetAtMs, provided its utilization lies in [0, 1].
// Otherwise the reset is recorded with StatusUnknown and nil LeftPct.
func DetectResets(samples []Sample, now time.Time, opts DetectOpts) (rows []Reset, skipped Skipped) {
	series := make(map[seriesKey][]WindowReading)

	for _, s := range samples {
		if s.ID == "" || s.Provider == "" {
			skipped.MalformedLines++
			continue
		}
		if opts.DisabledAccounts != nil && opts.DisabledAccounts[s.ID] {
			skipped.DisabledAccounts++
			continue
		}
		if s.Status != "ready" {
			skipped.NonReadySamples++
			continue
		}
		for _, w := range s.Windows {
			if w.Key == "" || w.ResetAtMs <= 0 {
				continue
			}
			obsMs := w.ObservedAtMs
			if obsMs <= 0 {
				obsMs = s.ObservedAtMs
			}
			if obsMs <= 0 {
				continue
			}
			reading := WindowReading{
				Key:           w.Key,
				WindowMinutes: w.WindowMinutes,
				Utilization:   copyFloatPtr(w.Utilization),
				ResetAtMs:     w.ResetAtMs,
				ObservedAtMs:  obsMs,
			}
			k := seriesKey{
				provider:  s.Provider,
				accountID: s.ID,
				windowKey: w.Key,
			}
			series[k] = append(series[k], reading)
		}
	}

	keys := make([]seriesKey, 0, len(series))
	for k := range series {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].provider != keys[j].provider {
			return keys[i].provider < keys[j].provider
		}
		if keys[i].accountID != keys[j].accountID {
			return keys[i].accountID < keys[j].accountID
		}
		return keys[i].windowKey < keys[j].windowKey
	})

	var recordedAt int64
	if !now.IsZero() {
		recordedAt = now.Unix()
	}

	for _, k := range keys {
		readings := series[k]
		if len(readings) < 2 {
			continue
		}
		sort.SliceStable(readings, func(i, j int) bool {
			if readings[i].ObservedAtMs != readings[j].ObservedAtMs {
				return readings[i].ObservedAtMs < readings[j].ObservedAtMs
			}
			return readings[i].ResetAtMs < readings[j].ResetAtMs
		})

		currResetAt := readings[0].ResetAtMs
		windowReadings := []WindowReading{readings[0]}

		for i := 1; i < len(readings); i++ {
			r := readings[i]
			delta := r.ResetAtMs - currResetAt
			if delta >= -resetJitterMs && delta <= resetJitterMs {
				// Same window: resetAt is recomputed from now+remaining by some
				// providers and wobbles by seconds.
				windowReadings = append(windowReadings, r)
			} else if delta > 0 {
				rows = append(rows, buildReset(k.provider, k.accountID, k.windowKey, currResetAt, windowReadings, recordedAt))
				currResetAt = r.ResetAtMs
				windowReadings = []WindowReading{r}
			}
		}
	}

	return rows, skipped
}

func buildReset(provider, accountID, windowKey string, oldResetAtMs int64, oldReadings []WindowReading, recordedAt int64) Reset {
	res := Reset{
		Provider:   provider,
		AccountID:  accountID,
		WindowKey:  windowKey,
		ResetAtMs:  oldResetAtMs,
		Status:     StatusUnknown,
		RecordedAt: recordedAt,
	}

	for i := len(oldReadings) - 1; i >= 0; i-- {
		if oldReadings[i].WindowMinutes > 0 {
			res.WindowMinutes = oldReadings[i].WindowMinutes
			break
		}
	}

	var cand *WindowReading
	for i := len(oldReadings) - 1; i >= 0; i-- {
		r := oldReadings[i]
		if r.ObservedAtMs < oldResetAtMs {
			ageMs := oldResetAtMs - r.ObservedAtMs
			if ageMs > maxLiveAgeMs {
				break
			}
			// An expiry snapshot (same timestamps, utilization cleared) must not
			// hide the last real reading before it.
			if r.Utilization == nil {
				continue
			}
			rc := r
			cand = &rc
			break
		}
	}

	if cand == nil || cand.Utilization == nil {
		return res
	}

	u := *cand.Utilization
	if math.IsNaN(u) || math.IsInf(u, 0) || u < 0 || u > 1 {
		return res
	}

	if cand.WindowMinutes > 0 {
		res.WindowMinutes = cand.WindowMinutes
	}
	leftPct := (1 - u) * 100
	obsMs := cand.ObservedAtMs
	ageS := (oldResetAtMs - cand.ObservedAtMs) / 1000
	res.LeftPct = &leftPct
	res.LastLiveObsMs = &obsMs
	res.LastLiveAgeS = &ageS
	res.Status = StatusMeasured
	return res
}

type summaryKey struct {
	provider  string
	windowKey string
}

type summaryAcc struct {
	count    int
	measured int
	unknown  int
	sumLeft  float64
}

// Summarize groups reset rows by (provider, window_key) and computes counts
// plus the mean left_pct over measured rows only (nil when no measured rows exist).
func Summarize(rows []Reset) []Summary {
	groups := make(map[summaryKey]*summaryAcc)
	for _, r := range rows {
		k := summaryKey{provider: r.Provider, windowKey: r.WindowKey}
		acc := groups[k]
		if acc == nil {
			acc = &summaryAcc{}
			groups[k] = acc
		}
		acc.count++
		if r.Status == StatusMeasured && r.LeftPct != nil {
			acc.measured++
			acc.sumLeft += *r.LeftPct
		} else {
			acc.unknown++
		}
	}

	keys := make([]summaryKey, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].provider != keys[j].provider {
			return keys[i].provider < keys[j].provider
		}
		return keys[i].windowKey < keys[j].windowKey
	})

	out := make([]Summary, 0, len(keys))
	for _, k := range keys {
		acc := groups[k]
		s := Summary{
			Provider:  k.provider,
			WindowKey: k.windowKey,
			Count:     acc.count,
			Measured:  acc.measured,
			Unknown:   acc.unknown,
		}
		if acc.measured > 0 {
			mean := acc.sumLeft / float64(acc.measured)
			s.MeanLeftPct = &mean
		}
		out = append(out, s)
	}
	return out
}

func parseTimestampMs(raw json.RawMessage) (int64, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, false, nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return 0, false, fmt.Errorf("invalid timestamp string: %w", err)
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return 0, false, nil
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.UnixMilli(), true, nil
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return normalizeEpochMs(n), true, nil
		}
		return 0, false, fmt.Errorf("unrecognized timestamp string %q", s)
	}
	if n, err := strconv.ParseInt(string(trimmed), 10, 64); err == nil {
		return normalizeEpochMs(n), true, nil
	}
	f, err := strconv.ParseFloat(string(trimmed), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false, fmt.Errorf("invalid timestamp %q", string(trimmed))
	}
	if f >= 1e9 && f < 1e11 {
		return int64(math.Round(f * 1000)), true, nil
	}
	return int64(math.Round(f)), true, nil
}

func normalizeEpochMs(v int64) int64 {
	if v >= 1_000_000_000 && v < 100_000_000_000 {
		return v * 1000
	}
	return v
}

func copyFloatPtr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// firstRaw returns the first non-empty, non-null raw JSON value.
func firstRaw(vals ...json.RawMessage) json.RawMessage {
	for _, v := range vals {
		if len(v) > 0 && string(v) != "null" {
			return v
		}
	}
	return nil
}
