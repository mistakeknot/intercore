package routing

import (
	"math/big"
	"time"
)

// PickPolicySHA256 binds the compiled advisory rules to ratified policy-v1.8.
const PickPolicySHA256 = "99dec50712e078379689825d82f0d86f70884c4fe285e09dac57d0f38be506a8"

const (
	surplus    = "surplus"
	onPace     = "on_pace"
	conserving = "conserving"
	hardFloor  = "hard_floor"
)

var bandOrder = map[string]int{surplus: 0, onPace: 1, conserving: 2, hardFloor: 3}

type reading struct {
	points, clock *big.Rat
	fresh         bool
}

func whole(x int64) *big.Rat              { return big.NewRat(x, 1) }
func atMost(n *big.Rat, limit int64) bool { return n != nil && n.Cmp(whole(limit)) <= 0 }

// Ratio comparisons use points for both operands, including the 5% clock clamp.
func (w reading) atLeast(hundredths int64) bool {
	c := w.clock
	if atMost(c, 5) {
		c = whole(5)
	}
	return w.points.Cmp(new(big.Rat).Mul(c, big.NewRat(hundredths, 100))) >= 0
}

func posture(week, five reading, supported, prior bool, governor int64) string {
	if governor > 0 || atMost(week.points, 10) || atMost(five.points, 10) {
		return hardFloor
	}
	if governor < 0 || !week.fresh || supported && !five.fresh {
		if prior {
			return hardFloor
		}
		return conserving
	}
	if !week.atLeast(85) || atMost(week.points, 15) {
		return conserving
	}
	band := onPace
	if week.atLeast(125) && !atMost(week.points, 25) || week.atLeast(95) && week.points.Cmp(whole(80)) >= 0 {
		band = surplus
	}
	if supported && (five.points.Cmp(whole(20)) < 0 || !five.atLeast(70)) {
		if band == surplus {
			return onPace
		}
		return conserving
	}
	return band
}

// PickRequest is a point-in-time replay. No external state is consulted.
type PickRequest struct {
	Role, ExcludeLab string
	ClaudeOnly       bool
	Now              time.Time
	Limits, BB, Neon []byte
}

type PickHeadroom struct {
	Band      string  `json:"pace_band"`
	Supported bool    `json:"five_supported"`
	Eligible  bool    `json:"eligible"`
	Weekly    *string `json:"weekly_pct"`
	Five      *string `json:"five_hour_pct"`
}
type PickTarget struct {
	Lab      string            `json:"lab"`
	Provider string            `json:"provider"`
	Driver   string            `json:"driverKind"`
	Model    string            `json:"model"`
	Options  map[string]string `json:"options"`
	Band     string            `json:"pace_band"`
}
type PickReceipt struct {
	Version        int                     `json:"schema_version"`
	Status         string                  `json:"status"`
	Reason         string                  `json:"reason"`
	Policy         string                  `json:"policy_sha256"`
	PolicyVerified bool                    `json:"policy_verified"`
	At             time.Time               `json:"evaluated_at"`
	Role           string                  `json:"role"`
	ExcludeLab     string                  `json:"exclude_lab"`
	ClaudeOnly     bool                    `json:"claude_only"`
	Fallback       bool                    `json:"fallback"`
	Headroom       map[string]PickHeadroom `json:"headroom"`
	Selected       *PickTarget             `json:"selected"`
}

// Targets are closed over the supported catalog subset. No model or option
// supplied in telemetry can enter a receipt. A release changes this table only,
// after review; the picker loads no routing catalog.
type seat struct{ lab, provider, driver, model, option, effort string }

var (
	astraSeat = seat{"openai", "codex", "codex", "gpt-6.3-astra", "reasoningEffort", "high"}
	neonSeat  = seat{"google", "google_neon", "antigravity", "gemini-4-neon", "thought_level", "high"}
	// Sonnet 5.6 never runs above medium (mk-z0lht.5).
	sonnetSeat = seat{"anthropic", "claude", "claudeAgent", "claude-sonnet-5-6", "effort", "medium"}
	fableSeat  = seat{"anthropic", "claude", "claudeAgent", "claude-fable-5-2", "effort", "high"}
	// Ratified policy names the Opus version for complex judgment, security and
	// required independent reviews (mk-cc1kp). Move this seat only when that
	// policy text moves; a new release alone does not.
	policyOpusSeat = seat{"anthropic", "claude", "claudeAgent", "claude-opus-5-5", "effort", "high"}
)

type preference struct {
	seat
	worst string
}

func (q PickRequest) preferences() []preference {
	switch q.ExcludeLab {
	case "", "anthropic", "openai", "google":
	default:
		return nil
	}
	switch q.Role {
	case "implementation", "research", "routine-execution":
		return []preference{{neonSeat, conserving}, {sonnetSeat, conserving}, {astraSeat, surplus}}
	case "architecture":
		return []preference{{astraSeat, conserving}, {fableSeat, conserving}}
	case "review", "independent_review", "cross-lab-review", "critical_security_gates", "critical_merge_gates":
		if q.ExcludeLab == "" {
			return nil
		}
		// Even critical gates need passing reserves and a clear governor.
		return []preference{{policyOpusSeat, conserving}, {astraSeat, conserving}, {neonSeat, conserving}}
	case "complex_judgment", "security_and_high_blast_radius":
		return []preference{{policyOpusSeat, onPace}, {astraSeat, onPace}}
	case "security_contracts":
		return []preference{{policyOpusSeat, surplus}, {astraSeat, onPace}}
	case "notion-direct-mcp":
		return []preference{{sonnetSeat, conserving}}
	case "fable":
		return []preference{{fableSeat, onPace}}
	}
	return nil
}

func (q PickRequest) Valid() bool {
	return q.preferences() != nil && (q.Limits == nil || q.BB == nil) && !q.Now.IsZero()
}

// Pick ranks admissible labs. A selected target is advice, never a reservation.
func (q PickRequest) Pick() PickReceipt {
	r := PickReceipt{Version: 1, Status: "hold", Reason: "invalid_input", Policy: PickPolicySHA256, At: q.Now.UTC(), Headroom: map[string]PickHeadroom{}}
	if !q.Valid() {
		return r
	}
	r.Role, r.ExcludeLab, r.ClaudeOnly = q.Role, q.ExcludeLab, q.ClaudeOnly
	for i, raw := range [][]byte{q.Limits, q.BB, q.Neon} {
		if raw == nil {
			continue
		}
		// The shared decoder rejects unquoted numbers that overflow float64
		// (1e+309) as invalid_input. Finite 1e+308 and quoted "1e+309"
		// reach quantity's exact range check and disqualify only that pool.
		value, err := decodeStrictJSON(raw)
		root := object(value)
		if err != nil || root == nil {
			return r
		}
		if i == 2 {
			h, ok := neonHeadroom(root, q.Now)
			if !ok {
				return r
			}
			r.Headroom["google"] = h
		} else if !poolHeadroom(root, i == 1, q.Now, r.Headroom) {
			return r
		}
	}
	r.Reason = "no_eligible_provider"
	r.rank(q.preferences())
	return r
}

func (r *PickReceipt) rank(order []preference) {
	for i, s := range order {
		h := r.Headroom[s.lab]
		rank, known := bandOrder[h.Band]
		if !known || !h.Eligible || s.lab == r.ExcludeLab || r.ClaudeOnly && s.lab != "anthropic" || rank > bandOrder[s.worst] {
			continue
		}
		if r.Selected != nil && rank >= bandOrder[r.Selected.Band] {
			continue
		}
		r.Selected = &PickTarget{s.lab, s.provider, s.driver, s.model, map[string]string{s.option: s.effort}, h.Band}
		r.Status, r.Reason, r.Fallback = "selected", "best_eligible", i != 0
	}
}
