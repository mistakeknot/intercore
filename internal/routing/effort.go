package routing

import (
	"fmt"
	"slices"
	"strings"
)

// Thresholds share a vocabulary, but profile efforts are compared only within
// the capability order of their backend and canonical model identity.
var effortLevels = []string{"low", "medium", "high", "xhigh"}

// effortRanks is effortLevels plus the one profile-only level above xhigh.
// It ranks a profile's effort against a floor; effortLevels alone still
// defines what a floor or an override may name, so "persistent" can be
// configured as a seat's effort but never requested or required.
var effortRanks = append(slices.Clone(effortLevels), "persistent")

// EffortFloorApplication records a transformation, including excluded profiles;
// it does not imply that the candidate was selected or executed.
type EffortFloorApplication struct {
	ProfileRef string   `json:"profile_ref"`
	Reasons    []string `json:"reasons"`
	From       string   `json:"from"`
	To         string   `json:"to"`
}

// EffortOverrideApplication records the override's target: the resolved primary
// (candidate 0 of the expanded chain) before eligibility filtering. Applied,
// Changed, and FinalEffort describe that target even if it is later excluded
// for an unrelated reason. Callers must check d.EffortOverride.ProfileRef ==
// d.ProfileRef to know whether it affected the dispatched candidate.
// FinalEffort is nil when effort resolution failed.
type EffortOverrideApplication struct {
	ProfileRef  string  `json:"profile_ref"`
	Requested   string  `json:"requested"`
	Applied     bool    `json:"applied"`
	Changed     bool    `json:"changed"`
	From        string  `json:"from"`
	To          string  `json:"to"`
	FinalEffort *string `json:"final_effort"`
}

var backendEffortOrders = map[string][]string{
	"codex/gpt-6-*":   {"low", "medium", "high", "xhigh"},
	"codex/gpt-6.1-*": {"low", "medium", "high", "xhigh"},
	"codex/gpt-6.2-*": {"low", "medium", "high", "xhigh"},
	// Same ladder as 6.2: the codex-cli 0.177.1 catalog lists max and ultra
	// for 6, 6.1 and 6.2 as well, none of them dispatch-verified, and no seat
	// asks for them, so they stay out for every version alike.
	"codex/gpt-6.3-*": {"low", "medium", "high", "xhigh"},
	// Exact identity only: codex accepts gpt-6.3-astra at persistent
	// (dispatch-verified); gpt-6.3-sol and every other model stay on their
	// ladder, where persistent is an unsupported effort.
	"codex/gpt-6.3-astra":    {"low", "medium", "high", "xhigh", "persistent"},
	"claude/claude-opus-*":   {"medium", "high"},
	"claude/claude-sonnet-*": {"medium", "high"},
	"kimi/kimi-code/k3":      {"high"},
}

func effortOrder(profile DispatchProfile) ([]string, bool) {
	key := ""
	switch {
	case profile.Backend == "codex" && strings.HasPrefix(profile.ModelIdentity, "gpt-6-"):
		key = "codex/gpt-6-*"
	case profile.Backend == "codex" && strings.HasPrefix(profile.ModelIdentity, "gpt-6.1-"):
		// "gpt-6." does not match the "gpt-6-" prefix above, so
		// without this case every effort floor on a GPT-6.1 seat is excluded as
		// unsupported_adapter. Same low..xhigh ladder as GPT-6 (codex model catalog).
		key = "codex/gpt-6.1-*"
	case profile.Backend == "codex" && strings.HasPrefix(profile.ModelIdentity, "gpt-6.2-"):
		// Same reason as gpt-6.1 above: "gpt-6.2-" matches neither earlier
		// prefix, so a floored plan-review on a GPT-6.2 seat found no eligible model.
		key = "codex/gpt-6.2-*"
	case profile.Backend == "codex" && profile.ModelIdentity == "gpt-6.3-astra":
		key = "codex/gpt-6.3-astra"
	case profile.Backend == "codex" && strings.HasPrefix(profile.ModelIdentity, "gpt-6.3-"):
		// mk-5qvgh: without this case every floored dispatch on a GPT-6.3 seat
		// was excluded as unsupported_adapter and silently fell back to 6.2.
		key = "codex/gpt-6.3-*"
	case profile.Backend == "claude" && strings.HasPrefix(profile.ModelIdentity, "claude-opus-"):
		key = "claude/claude-opus-*"
	case profile.Backend == "claude" && strings.HasPrefix(profile.ModelIdentity, "claude-sonnet-"):
		key = "claude/claude-sonnet-*"
	case profile.Backend == "kimi" && profile.ModelIdentity == "kimi-code/k3":
		key = "kimi/kimi-code/k3"
	}
	order, ok := backendEffortOrders[key]
	return order, ok
}

// effortMeetsThreshold reports whether effort is at least threshold.
// When order is non-empty (the profile's lowest->highest ladder), ranking uses
// that ladder so top-of-ladder efforts such as "persistent" (or any custom
// catalog level placed above threshold) rank consistently above threshold
// across effort_floors and role_effort_minimums. Efforts outside the ladder
// (or when no ladder is declared) fall back to standard effortLevels so
// non-catalog policies preserve global ranking while profile-only efforts
// such as "persistent" stay rejected on adapters whose ladder does not
// declare them (#78 invariant A3).
func effortMeetsThreshold(effort, threshold string, order []string) bool {
	threshRank := slices.Index(effortLevels, threshold)
	if threshRank < 0 || effort == "" {
		return false
	}
	if len(order) > 0 {
		eIdx := slices.Index(order, effort)
		if eIdx < 0 {
			return slices.Index(effortLevels, effort) >= threshRank
		}
		if tIdx := slices.Index(order, threshold); tIdx >= 0 {
			return eIdx >= tIdx
		}
		for j := 0; j <= eIdx; j++ {
			if r := slices.Index(effortRanks, order[j]); r >= threshRank {
				return true
			}
		}
		return false
	}
	return slices.Index(effortLevels, effort) >= threshRank
}

// minimumEffortIndex returns the lowest index in order naming a standard
// effortLevels value that meets or exceeds floor. Profile-only levels such as
// "persistent" are never selected as automatic floor-raise targets (#78).
func minimumEffortIndex(order []string, floor string) int {
	threshRank := slices.Index(effortLevels, floor)
	if threshRank < 0 {
		return -1
	}
	for i, effort := range order {
		if r := slices.Index(effortLevels, effort); r >= threshRank {
			return i
		}
	}
	return -1
}

// applyEffortFloor is atomic: a single unrepresentable floor returns the original
// profile and no successful raise reasons, even if other floors were satisfiable.
func applyEffortFloor(profile DispatchProfile, reasons []string, floors map[string]string) (DispatchProfile, []string, error) {
	order, known := effortOrder(profile)
	return applyEffortFloorWithOrder(profile, reasons, floors, order, known)
}

func applyEffortFloorWithOrder(profile DispatchProfile, reasons []string, floors map[string]string, order []string, known bool) (DispatchProfile, []string, error) {
	current := slices.Index(order, profile.ReasoningEffort)
	target := current
	var raisedBy []string
	for _, reason := range reasons {
		floor, matched := floors[reason]
		if !matched {
			continue
		}
		if !known || current < 0 {
			return profile, nil, fmt.Errorf("unsupported_adapter: %s/%s effort %q", profile.Backend, profile.ModelIdentity, profile.ReasoningEffort)
		}
		if effortMeetsThreshold(profile.ReasoningEffort, floor, order) {
			continue
		}
		minimum := minimumEffortIndex(order, floor)
		if minimum < 0 {
			return profile, nil, fmt.Errorf("unsupported_adapter: %s/%s cannot enforce floor %q", profile.Backend, profile.ModelIdentity, floor)
		}
		if minimum > current {
			raisedBy = append(raisedBy, reason)
			target = max(target, minimum)
		}
	}
	if len(raisedBy) == 0 {
		return profile, nil, nil
	}
	slices.Sort(raisedBy)
	raisedBy = slices.Compact(raisedBy)
	profile.ReasoningEffort = order[target]
	return profile, raisedBy, nil
}
