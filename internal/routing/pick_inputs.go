package routing

import (
	"encoding/json"
	"math/big"
	"regexp"
	"strings"
	"time"
)

// Only explicit, correctly typed fields from the strict decoder are evidence.
// Do not propagate input text (including decoder errors) into receipts.
type row = map[string]any

func object(v any) row { m, _ := v.(row); return m }
func integer(v any) int64 {
	n, ok := v.(json.Number)
	if !ok {
		return -1
	}
	i, err := n.Int64()
	if err != nil || i < 0 {
		return -1
	}
	return i
}

// SetString also accepts fractions and non-decimal bases. Restrict both wire
// forms to JSON numbers and bound exponent expansion before allocating a Rat.
var decimalQuantity = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?0*[0-9]{1,3})?$`)

func quantity(v any, max int64) *big.Rat {
	var raw string
	switch n := v.(type) {
	case json.Number:
		raw = n.String()
	case string:
		raw = n
	default:
		return nil
	}
	if len(raw) > 40 || !decimalQuantity.MatchString(raw) {
		return nil
	}
	x, ok := new(big.Rat).SetString(raw)
	if !ok || x.Sign() < 0 || !atMost(x, max) {
		return nil
	}
	return x
}
func observed(v any, now time.Time) bool {
	ms := integer(v)
	age := now.Sub(time.UnixMilli(ms))
	return ms > 0 && age >= 0 && age <= 15*time.Minute
}
func window(remaining *big.Rat, reset, now time.Time, length time.Duration, fresh bool) reading {
	left := reset.Sub(now)
	clock := new(big.Rat).Mul(whole(100), big.NewRat(int64(left), int64(length)))
	return reading{remaining, clock, fresh && remaining != nil && left > 0 && left <= length}
}
func pointsString(x *big.Rat) *string {
	if x == nil {
		return nil
	}
	s := x.RatString()
	return &s
}
func extraRejected(a row, now time.Time) bool {
	x := object(a["extraUsage"])
	return x["status"] == "rejected" && observed(x["observedAt"], now)
}
func allowed(v any) bool { return v == "allowed" || v == "allowed_warning" }

func limitsOK(v any) bool {
	limits, ok := v.([]any)
	if !ok {
		return false
	}
	for _, item := range limits {
		if item == nil {
			continue
		}
		l := object(item)
		if l == nil || l["locked_reason"] != nil {
			return false
		}
		_, hasPct := l["percent"]
		_, hasPrecise := l["percent_precise"]
		_, hasSeverity := l["severity"]
		scoped := hasPct || hasPrecise || hasSeverity
		if scoped {
			kind, _ := l["kind"].(string)
			group, _ := l["group"].(string)
			if strings.TrimSpace(kind) == "" || strings.TrimSpace(group) == "" || l["percent"] == nil {
				return false
			}
			switch l["severity"] {
			case "normal", "warning", "critical":
			default:
				return false
			}
		}
		if !scoped && l["status"] == nil && l["utilization"] == nil {
			return false
		}
		if l["status"] != nil && !allowed(l["status"]) {
			return false
		}
		for _, key := range []string{"percent", "percent_precise", "utilization"} {
			if l[key] != nil {
				n := quantity(l[key], 100)
				if n == nil || n.Cmp(whole(100)) == 0 {
					return false
				}
			}
		}
	}
	return true
}

type member struct {
	tier       string
	week, five reading
	seenFive   bool
}

// A missing reading invalidates the aggregate balance, while a stale but
// complete balance still provides evidence of a known hard floor.
func aggregate(members []member, five bool) (reading, bool) {
	exposing := map[string]bool{}
	for _, m := range members {
		if m.five.points != nil {
			exposing[m.tier] = true
		}
	}
	total := new(big.Rat)
	longest := new(big.Rat)
	count := int64(0)
	fresh := true
	for _, m := range members {
		w := m.week
		if five {
			if !m.seenFive && !exposing[m.tier] {
				continue
			}
			w = m.five
		}
		if w.points == nil {
			return reading{}, true
		}
		count++
		fresh = fresh && w.fresh
		total.Add(total, w.points)
		if w.clock != nil && w.clock.Cmp(longest) > 0 {
			longest = w.clock
		}
	}
	if count == 0 {
		return reading{}, false
	}
	return reading{total.Quo(total, whole(count)), longest, fresh}, true
}

func snapshot(root row, lab string, now time.Time, week, five reading, supported, reserve bool) PickHeadroom {
	evidence := object(object(root["evidence"])[lab])
	prior, hasPrior := evidence["prior_hard_floor"].(bool)
	seen, hasSeen := evidence["five_supported"].(bool)
	supported = supported || seen
	level := integer(evidence["governor_level"])
	valid := hasPrior && hasSeen && level == 0 && observed(evidence["observedAt"], now) &&
		evidence["provider_floor_ok"] == true && evidence["governor_ok"] == true && reserve
	if !valid && level == 0 {
		level = -1
	}
	band := posture(week, five, supported, prior, level)
	return PickHeadroom{band, supported, valid && week.fresh && (!supported || five.fresh), pointsString(week.points), pointsString(five.points)}
}

func accountWindows(v any, now time.Time) (member, bool) {
	var m member
	rows, ok := v.([]any)
	seen := map[int64]bool{}
	for _, item := range rows {
		w := object(item)
		mins := integer(w["windowMinutes"])
		if seen[mins] || mins != 300 && mins != 10080 {
			return m, false
		}
		seen[mins] = true
		used := quantity(w["utilization"], 1)
		if used == nil {
			return m, false
		}
		left := new(big.Rat).Mul(whole(100), new(big.Rat).Sub(whole(1), used))
		sample := window(left, time.UnixMilli(integer(w["resetAt"])), now, time.Duration(mins)*time.Minute, observed(w["observedAt"], now) && allowed(w["status"]))
		if mins == 300 {
			m.five = sample
			m.seenFive = true
		} else {
			m.week = sample
		}
	}
	return m, ok
}

func poolHeadroom(root row, bb bool, now time.Time, out map[string]PickHeadroom) bool {
	accounts, ok := root["accounts"].([]any)
	if !ok {
		return false
	}
	groups := map[string][]member{}
	denied := map[string]bool{}
	inflight := int64(0)
	for _, raw := range accounts {
		a := object(raw)
		if a["enabled"] == false {
			continue
		}
		provider, _ := a["provider"].(string)
		if a["enabled"] != true || provider != "codex" && provider != "claude" {
			return false
		}
		q := object(a["quota"])
		windows := q["windows"]
		valid := allowed(q["status"]) && observed(q["observedAt"], now)
		if bb {
			windows = a["limitWindows"]
			valid = root["accepting"] == true && object(root["routing"])[provider] == true &&
				a["status"] == "ready" && observed(a["observedAt"], now) &&
				a["error"] == nil && a["heldUntil"] == nil && a["usageRestriction"] == nil
		} else if provider == "claude" {
			valid = valid && limitsOK(a["limits"])
		}
		m, ok := accountWindows(windows, now)
		m.tier, _ = a["subscriptionType"].(string)
		n := integer(a["inFlight"])
		if !ok || !valid || !extraRejected(a, now) || n < 0 || strings.TrimSpace(m.tier) == "" {
			denied[provider] = true
		}
		if provider == "claude" && n >= 0 {
			// 50 in flight already consumes all 300 points including reserves.
			inflight += min(n, 50)
		}
		groups[provider] = append(groups[provider], m)
	}
	for provider, members := range groups {
		week, _ := aggregate(members, false)
		five, supported := aggregate(members, true)
		lab := "openai"
		reserve := len(members) == 1 && week.points != nil && !atMost(week.points, 10)
		if provider == "claude" {
			lab = "anthropic"
			reserve = len(members) == 3 && week.points != nil && new(big.Rat).Mul(week.points, whole(3)).Cmp(whole(30+20+5*inflight)) > 0
			for _, m := range members {
				reserve = reserve && m.tier == members[0].tier
			}
		}
		// A generic attestation cannot override a measured exhausted window.
		reserve = reserve && !atMost(five.points, 10)
		out[lab] = snapshot(root, lab, now, week, five, supported, reserve && !denied[provider])
	}
	return true
}

func neonHeadroom(root row, now time.Time) (PickHeadroom, bool) {
	usage := object(root["usage"])
	rows, _ := usage["windows"].([]any)
	// Neon always requires both windows, regardless of reported history.
	if len(rows) != 2 {
		return PickHeadroom{}, false
	}
	fresh := observed(root["observedAt"], now)
	valid := root["state"] == "available" && usage["state"] == "ok" && integer(usage["dropped"]) == 0 && extraRejected(root, now)
	var week, five reading
	seen := map[string]bool{}
	for _, v := range rows {
		w := object(v)
		kind, _ := w["window"].(string)
		if seen[kind] || kind != "weekly" && kind != "5h" {
			return PickHeadroom{}, false
		}
		seen[kind] = true
		fraction := quantity(w["remaining"], 1)
		if fraction == nil {
			valid = false
			continue
		}
		left := new(big.Rat).Mul(whole(100), fraction)
		stamp, _ := w["resets_at"].(string)
		reset, err := time.Parse(time.RFC3339Nano, stamp)
		// Policy v1.8 removes both fixed deductions on each Neon window.
		valid = valid && err == nil && !atMost(left, 10)
		if kind == "weekly" {
			week = window(left, reset, now, 7*24*time.Hour, fresh)
		} else {
			five = window(left, reset, now, 5*time.Hour, fresh)
		}
	}
	return snapshot(root, "google", now, week, five, true, valid), true
}
