package routing

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

var replayNow = time.UnixMilli(1797724800000)

const proof = `{"observedAt":1797724800000,"provider_floor_ok":true,"governor_ok":true,"governor_level":0,"prior_hard_floor":false,"five_supported":false}`
const extra = `"extraUsage":{"status":"rejected","observedAt":1797724800000}`
const weekly = `{"windowMinutes":10080,"slot":"primary","utilization":0.1,"observedAt":1797724800000,"resetAt":1798027200000,"status":"allowed"}`
const fiveHour = `{"windowMinutes":300,"slot":"secondary","utilization":0.1,"observedAt":1797724800000,"resetAt":1797733800000,"status":"allowed"}`
const common = `"enabled":true,"subscriptionType":"max","inFlight":0,` + extra
const bbAccount = `{"provider":"codex","status":"ready","observedAt":1797724800000,` + common + `,"limitWindows":[` + weekly + `]}`
const claudeAccount = `{"provider":"claude",` + common + `,"limits":[{"kind":"weekly_scoped","group":"weekly","percent":7,"percent_precise":7.1,"severity":"normal","scope_key":"fable"}],"quota":{"status":"allowed","observedAt":1797724800000,"windows":[` + weekly + `,` + fiveHour + `]}}`
const primary = `{"evidence":{"anthropic":` + proof + `},"accounts":[` + claudeAccount + "," + claudeAccount + "," + claudeAccount + `,{"enabled":false}]}`
const fallback = `{"accepting":true,"routing":{"codex":true},"evidence":{"openai":` + proof + `},"accounts":[` + bbAccount + `]}`
const neonDoc = `{"state":"available","observedAt":1797724800000,` + extra + `,"usage":{"state":"ok","dropped":0,"windows":[{"window":"weekly","remaining":0.9,"resets_at":"2026-12-22T00:00:00Z"},{"window":"5h","remaining":0.8,"resets_at":"2026-12-20T02:00:00Z"}]},"evidence":{"google":` + proof + `}}`

func TestPickTargets(t *testing.T) {
	for _, tc := range []struct {
		role, exclude string
		pin           bool
		model         string
	}{
		{"implementation", "", false, "gemini-4-neon"}, {"research", "google", false, "claude-sonnet-5-6"},
		{"routine-execution", "", true, "claude-sonnet-5-6"}, {"notion-direct-mcp", "", false, "claude-sonnet-5-6"},
		{"notion-direct-mcp", "anthropic", false, ""}, {"fable", "", false, "claude-fable-5-2"},
		{"fable", "anthropic", false, ""}, {"cross-lab-review", "anthropic", true, ""},
		{"independent_review", "openai", false, "claude-opus-5-5"}, {"review", "anthropic", false, "gemini-4-neon"},
		{"gpt-6.2-astra", "", false, ""}, {"gpt-6.2-sol", "", false, ""}, {"gpt-6.2-other", "", false, ""},
	} {
		q := PickRequest{Role: tc.role, ExcludeLab: tc.exclude, ClaudeOnly: tc.pin, Now: replayNow, Limits: []byte(primary), Neon: []byte(neonDoc)}
		r := q.Pick()
		model := ""
		if r.Selected != nil {
			model = r.Selected.Model
		}
		if model != tc.model {
			t.Errorf("%+v got %+v", tc, r)
		}
		a, _ := json.Marshal(r)
		b, _ := json.Marshal(q.Pick())
		if string(a) != string(b) || strings.Contains(string(a), "scope_key") {
			t.Fatal("unstable or unsafe output")
		}
	}
}

func TestAdapterDenials(t *testing.T) {
	for _, tc := range []struct {
		src     string
		changes [][2]string
	}{
		{primary, [][2]string{
			{"weekly_scoped", " "}, {"normal", "blocked"}, {"normal", "exceeded"}, {"normal", "rejected"}, {"normal", "unknown"}, {"7.1", "100"},
			{`"percent":7`, `"percent":100`}, {`"percent":7`, `"percent":7,"status":"rejected"`},
			{`"percent":7`, `"percent":7,"utilization":100`}, {`"percent":7`, `"percent":7,"locked_reason":"blocked"`},
			{"max", "pro"}, {"rejected", "allowed"}, {"," + fiveHour, ""}, {weekly + ",", ""}, {"allowed", "rejected"},
			{"inFlight\":0", "inFlight\":55"}, {"1797733800000", "1797724800000"}, {"1798027200000", "1798724800000"},
			{claudeAccount + ",", ""}, {`"limits"`, `"missing"`},
		}},
		{fallback, [][2]string{
			{"ready", "held"}, {"rejected", "allowed"}, {"accepting\":true", "accepting\":false"}, {"codex\":true", "codex\":false"},
			{"0.1", "0.9"}, {"0.1", "1.1"}, {"0.1", "-0.1"}, {weekly, weekly + "," + weekly}, {"10080", "30"}, {"1798027200000", "null"},
			{"five_supported\":false", "five_supported\":true"}, {"allowed", "rejected"},
		}},
		{neonDoc, [][2]string{
			{"available", "cooling-down"}, {"ok", "low"}, {"5h", "weekly"}, {"weekly", "5h"}, {"0.9", "0.1"}, {"0.8", "0.1"},
			{"0.9", "1.01"}, {"0.9", "null"}, {"rejected", "allowed"}, {"dropped\":0", "dropped\":1"},
			{"2026-12-22", "2026-12-19"}, {"2026-12-20", "2026-12-21"}, {"1797724800000", "1797723800000"},
		}},
	} {
		run := func(s string) PickReceipt {
			q := PickRequest{Now: replayNow, Role: "implementation"}
			switch tc.src {
			case primary:
				q.Limits = []byte(s)
			case fallback:
				q.BB = []byte(s)
			case neonDoc:
				q.Neon = []byte(s)
			}
			return q.Pick()
		}
		if r := run(tc.src); r.Selected == nil {
			t.Fatal(r)
		}
		for _, pair := range tc.changes {
			s := strings.Replace(tc.src, pair[0], pair[1], 1)
			if s == tc.src || run(s).Selected != nil {
				t.Errorf("missed denial %q", pair)
			}
		}
		for _, bad := range []string{"", "null", "{", tc.src + "{}", strings.Replace(tc.src, proof, "{}", 1), strings.Replace(tc.src, proof, "null", 1), strings.Replace(tc.src, "{", `{"duplicate":1,"duplicate":2,`, 1)} {
			if run(bad).Selected != nil {
				t.Error("accepted broken snapshot")
			}
		}
	}
}

func TestCrossLabAndEvidence(t *testing.T) {
	for _, role := range []string{"review", "critical_security_gates", "critical_merge_gates"} {
		q := PickRequest{Role: role, ExcludeLab: "anthropic", Now: replayNow, BB: []byte(fallback)}
		if r := q.Pick(); r.Selected == nil || r.Selected.Lab != "openai" || !r.Fallback {
			t.Fatal(r)
		}
		for _, pair := range [][2]string{
			{proof, "null"}, {proof, "{}"}, {"evidence", "no_map"}, {"observedAt", "absent"}, {"1797724800000", "1797723840000"}, {"1797724800000", "1797724860000"},
			{"provider_floor_ok", "unknown"}, {"governor_ok", "missing"}, {"governor_level\":0", "governor_level\":1"},
			{"provider_floor_ok\":true", "provider_floor_ok\":false"}, {"provider_floor_ok\":true", "provider_floor_ok\":1"}, {"governor_ok\":true", "governor_ok\":false"},
		} {
			s := strings.Replace(fallback, pair[0], pair[1], 1)
			q.BB = []byte(s)
			if s == fallback || q.Pick().Selected != nil {
				t.Error(role, pair)
			}
		}
	}
	for _, tc := range []struct{ role, exclude, band, want string }{
		{"review", "anthropic", hardFloor, ""}, {"review", "openai", hardFloor, "anthropic"},
		{"review", "anthropic", conserving, "openai"}, {"critical_merge_gates", "anthropic", hardFloor, ""},
		{"critical_security_gates", "anthropic", hardFloor, ""},
	} {
		q := PickRequest{Role: tc.role, ExcludeLab: tc.exclude}
		r := PickReceipt{ExcludeLab: tc.exclude, Headroom: map[string]PickHeadroom{
			"anthropic": {Band: surplus, Eligible: true}, "openai": {Band: tc.band, Eligible: true}, "google": {Band: hardFloor, Eligible: true}}}
		r.rank(q.preferences())
		got := ""
		if r.Selected != nil {
			got = r.Selected.Lab
		}
		if got != tc.want {
			t.Error(tc, got)
		}
	}
}

func TestAdapterPoolingAndStickyRecovery(t *testing.T) {
	q := PickRequest{Role: "architecture", Now: replayNow}
	check := func(s, band string, eligible bool) {
		q.Limits = []byte(s)
		r := q.Pick()
		if h := r.Headroom["anthropic"]; h.Band != band || h.Eligible != eligible {
			t.Fatalf("want %s %v got %+v", band, eligible, h)
		}
	}
	// (5 + 90 + 90) / 3 is below the surplus threshold of 62.5.
	check(strings.Replace(primary, "0.1", "0.95", 1), onPace, true)
	check(strings.ReplaceAll(primary, "0.1", "0.95"), hardFloor, false)
	check(strings.ReplaceAll(primary, "0.1", "0.84"), conserving, false)
	prior := strings.Replace(primary, `"prior_hard_floor":false`, `"prior_hard_floor":true`, 1)
	check(strings.Replace(prior, ","+fiveHour, "", 1), hardFloor, false)
	check(strings.Replace(prior, "governor_level", "unknown", 1), hardFloor, false)
	check(prior, surplus, true)
	check(strings.ReplaceAll(primary, fiveHour, strings.Replace(fiveHour, "0.1", "0.81", 1)), onPace, true)
}

func TestOpusScope(t *testing.T) {
	for _, role := range []string{"complex_judgment", "independent_review", "security_and_high_blast_radius", "security_contracts"} {
		seat := opusSeat
		if role == "independent_review" {
			seat = requiredReviewSeat
		}
		for _, band := range []string{surplus, onPace} {
			q := PickRequest{Role: role, ExcludeLab: "openai"}
			r := PickReceipt{Headroom: map[string]PickHeadroom{"anthropic": {Band: band, Eligible: true}}}
			r.rank(q.preferences())
			want := role != "security_contracts" || band == surplus
			if (r.Selected != nil && r.Selected.Model == seat.model) != want {
				t.Error(role, band)
			}
		}
	}
}

func TestPoolSafetyStops(t *testing.T) {
	q := PickRequest{Now: replayNow, Role: "critical_security_gates", ExcludeLab: "anthropic"}
	for _, bad := range []string{
		strings.Replace(fallback, weekly, weekly+","+strings.Replace(fiveHour, "0.1", "0.90", 1), 1),
		strings.Replace(fallback, `"status":"ready"`, `"status":"ready","usageRestriction":"blocked"`, 1),
		strings.Replace(fallback, weekly, strings.Replace(weekly, "1797724800000", "1797723899999", 1), 1),
		strings.Replace(fallback, extra, strings.Replace(extra, "1797724800000", "1797724800001", 1), 1),
	} {
		q.BB = []byte(bad)
		if r := q.Pick(); r.Selected != nil {
			t.Errorf("critical gate escaped reserve: %+v", r.Selected)
		}
	}
}

func TestPickJSONDepth(t *testing.T) {
	for _, depth := range []int{64, 65} {
		raw := strings.Repeat("[", depth) + "0" + strings.Repeat("]", depth)
		_, err := decodeJSONValue(json.NewDecoder(strings.NewReader(raw)))
		if depth == 64 && err != nil || depth == 65 && (err == nil || parseReason(err) != "nesting_too_deep") {
			t.Errorf("depth %d: %v", depth, err)
		}
	}
}

func TestPickNeonReserve(t *testing.T) {
	for _, tc := range []struct {
		week, five, band string
		eligible         bool
	}{
		{"0.10", "0.80", hardFloor, false},
		{"0.90", "0.10", hardFloor, false},
		{"0.11", "0.11", conserving, true},
		{"0.25", "0.25", conserving, true},
		{"0.30", "0.30", onPace, true},
		{"0.100000000000000001", "0.100000000000000001", conserving, true},
	} {
		doc := strings.NewReplacer("0.9", tc.week, "0.8", tc.five).Replace(neonDoc)
		r := (PickRequest{Role: "implementation", Now: replayNow, Neon: []byte(doc)}).Pick()
		h := r.Headroom["google"]
		if h.Band != tc.band || h.Eligible != tc.eligible || (r.Selected != nil) != tc.eligible {
			t.Errorf("weekly=%s 5h=%s: band=%s eligible=%t selected=%t", tc.week, tc.five, h.Band, h.Eligible, r.Selected != nil)
		}
	}
}

func TestPickNeonWindows(t *testing.T) {
	doc := strings.Replace(neonDoc, `"five_supported":false`, `"five_supported":true`, 1)
	for _, bad := range []string{
		strings.Replace(doc, "5h", "weekly", 1),
		strings.Replace(doc, "weekly", "5h", 1),
		strings.Replace(doc, `,{"window":"5h","remaining":0.8,"resets_at":"2026-12-20T02:00:00Z"}`, "", 1),
	} {
		q := PickRequest{Role: "implementation", Now: replayNow, Neon: []byte(bad), Limits: []byte(primary)}
		if r := q.Pick(); r.Reason != "invalid_input" || r.Selected != nil {
			t.Errorf("malformed Neon windows did not stop selection: %+v", r)
		}
	}
}

func TestPickQuantities(t *testing.T) {
	for raw, want := range map[string]string{"1e-05": "1/100000", "2.5E-6": "1/400000", "1.5E-4": "3/20000", "0.80": "4/5"} {
		for _, v := range []any{raw, json.Number(raw)} {
			if got := quantity(v, 1); got == nil || got.RatString() != want {
				t.Errorf("%T %s: got %v, want %s", v, raw, got, want)
			}
		}
		doc := strings.Replace(neonDoc, "0.9", raw, 1)
		r := (PickRequest{Role: "implementation", Now: replayNow, Neon: []byte(doc)}).Pick()
		if h := r.Headroom["google"]; h.Weekly == nil || raw != "0.80" && h.Band != hardFloor {
			t.Errorf("lost Neon reading %s: %+v", raw, h)
		}
	}
	for _, raw := range []string{"NaN", "Inf", "Infinity", "1/2", "0x1", "-0.01", "1.01", "1e-999999", "1_0", " 1"} {
		if quantity(raw, 1) != nil || quantity(json.Number(raw), 1) != nil {
			t.Errorf("accepted %q", raw)
		}
	}
}
