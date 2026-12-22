package routing

import "testing"

// claudeSeatByRole is written by hand from the reviewed contract (mk-cc1kp), not
// derived from the seat table: general Sonnet work runs 5.6. Complex judgment,
// security and required reviews keep the Opus version that ratified policy names.
var claudeSeatByRole = []struct{ role, exclude, model, previous string }{
	{"implementation", "", "claude-sonnet-5-6", "claude-sonnet-5-5"},
	{"research", "", "claude-sonnet-5-6", "claude-sonnet-5-5"},
	{"routine-execution", "", "claude-sonnet-5-6", "claude-sonnet-5-5"},
	{"notion-direct-mcp", "", "claude-sonnet-5-6", "claude-sonnet-5-5"},
	{"complex_judgment", "", "claude-opus-5-5", "claude-opus-5-5"},
	{"security_and_high_blast_radius", "", "claude-opus-5-5", "claude-opus-5-5"},
	{"security_contracts", "", "claude-opus-5-5", "claude-opus-5-5"},
	{"review", "openai", "claude-opus-5-5", "claude-opus-5-5"},
	{"independent_review", "openai", "claude-opus-5-5", "claude-opus-5-5"},
	{"cross-lab-review", "openai", "claude-opus-5-5", "claude-opus-5-5"},
	{"critical_security_gates", "openai", "claude-opus-5-5", "claude-opus-5-5"},
	{"critical_merge_gates", "openai", "claude-opus-5-5", "claude-opus-5-5"},
	{"architecture", "", "claude-fable-5-2", "claude-fable-5-2"},
	{"fable", "", "claude-fable-5-2", "claude-fable-5-2"},
}

func pickWithOnly(lab string, q PickRequest) *PickTarget {
	r := PickReceipt{ExcludeLab: q.ExcludeLab, Headroom: map[string]PickHeadroom{lab: {Band: surplus, Eligible: true}}}
	r.rank(q.preferences())
	return r.Selected
}

func checkClaudeSeats(t *testing.T, rolledBack bool) {
	t.Helper()
	for _, tc := range claudeSeatByRole {
		want := tc.model
		if rolledBack {
			want = tc.previous
		}
		got := pickWithOnly("anthropic", PickRequest{Role: tc.role, ExcludeLab: tc.exclude})
		// Sonnet 5.6 never runs above medium (mk-z0lht.5); every other seat is at high.
		effort := "high"
		if want == "claude-sonnet-5-6" {
			effort = "medium"
		}
		if got == nil || got.Model != want || got.Lab != "anthropic" || got.Options["effort"] != effort {
			t.Errorf("%s: want %s at %s, got %+v", tc.role, want, effort, got)
		}
	}
}

func TestClaudeSeatForEveryRole(t *testing.T) { checkClaudeSeats(t, false) }

func TestGeneralSeatsRollBackToPreviousRelease(t *testing.T) {
	sonnet := sonnetSeat
	t.Cleanup(func() { sonnetSeat = sonnet })
	sonnetSeat.model, sonnetSeat.effort = "claude-sonnet-5-5", "high"
	checkClaudeSeats(t, true)
}

// Every Claude version is one lab, so a Claude author gets no Claude reviewer,
// even when Claude is the only provider with headroom.
func TestClaudeAuthorNeverGetsClaudeReviewer(t *testing.T) {
	for _, role := range []string{"review", "independent_review", "cross-lab-review", "critical_security_gates", "critical_merge_gates"} {
		q := PickRequest{Role: role, ExcludeLab: "anthropic"}
		if got := pickWithOnly("anthropic", q); got != nil {
			t.Errorf("%s: Claude author got Claude reviewer %+v", role, got)
		}
		for _, lab := range []string{"openai", "google"} {
			if got := pickWithOnly(lab, q); got == nil || got.Lab != lab {
				t.Errorf("%s: want a %s reviewer, got %+v", role, lab, got)
			}
		}
	}
}
