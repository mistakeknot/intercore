package routing

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestEffortOrderBackendCapabilities(t *testing.T) {
	for _, tc := range []struct {
		backend, identity string
		want              []string
	}{
		{"codex", "gpt-6-astra", []string{"low", "medium", "high", "xhigh"}},
		{"codex", "gpt-6-sol", []string{"low", "medium", "high", "xhigh"}},
		{"codex", "gpt-6.1-sol", []string{"low", "medium", "high", "xhigh"}},
		{"codex", "gpt-6.2-sol", []string{"low", "medium", "high", "xhigh"}},
		{"codex", "gpt-6.2-astra", []string{"low", "medium", "high", "xhigh"}},
		{"codex", "gpt-6.3-astra", []string{"low", "medium", "high", "xhigh", "persistent"}},
		{"codex", "gpt-6.3-sol", []string{"low", "medium", "high", "xhigh"}},
		// The exact key is for this identity only; a longer name keeps the 6.3 prefix ladder.
		{"codex", "gpt-6.3-astra-pro", []string{"low", "medium", "high", "xhigh"}},
		{"claude", "gpt-6.3-astra", nil}, {"kimi", "gpt-6.3-astra", nil},
		{"codex", "gpt-6.4-astra", nil}, {"main", "gpt-6.3-astra", nil},
		{"claude", "claude-opus-5", []string{"medium", "high"}},
		{"claude", "claude-sonnet-5", []string{"medium", "high"}},
		{"kimi", "kimi-code/k3", []string{"high"}},
		{"main", "gpt-6-astra", nil}, {"claude", "gpt-6-astra", nil},
		{"codex", "claude-opus-5", nil}, {"validation-kimi", "kimi-code/k3", nil},
		{"kimi", "kimi-code/k30", nil}, {"kimi", "kimi-code/k3-preview", nil},
		{"codex", "gpt-5.6-sol", nil}, {"codex", "", nil},
		{"unknown", "gpt-6-astra", nil}, {"claude", "claude-fable-5-1", nil},
	} {
		t.Run(tc.backend+"/"+tc.identity, func(t *testing.T) {
			got, ok := effortOrder(DispatchProfile{Backend: tc.backend, ModelIdentity: tc.identity, Model: "gpt-6-astra"})
			if ok != (tc.want != nil) || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("order = %v, %v; want %v", got, ok, tc.want)
			}
		})
	}
}

func TestApplyEffortFloorBackendOrder(t *testing.T) {
	for _, tc := range []struct {
		backend, identity, from, floor, want string
		fail                                 bool
	}{
		{"codex", "gpt-6-astra", "medium", "high", "high", false},
		{"codex", "gpt-6-astra", "xhigh", "high", "xhigh", false},
		{"codex", "gpt-6.3-astra", "medium", "high", "high", false},
		{"codex", "gpt-6.3-astra", "xhigh", "high", "xhigh", false},
		{"codex", "gpt-6.3-astra", "persistent", "high", "persistent", false},
		{"codex", "gpt-6.3-astra", "persistent", "xhigh", "persistent", false},
		{"codex", "gpt-6.3-astra", "persistent", "low", "persistent", false},
		{"codex", "gpt-6.3-astra", "persistent", "ultra", "persistent", true},
		{"codex", "gpt-6.3-astra", "max", "high", "max", true},
		// Persistent is refused everywhere else, including the rest of the 6.3 line.
		{"codex", "gpt-6.3-sol", "persistent", "high", "persistent", true},
		{"codex", "gpt-6.3-astra-pro", "persistent", "high", "persistent", true},
		{"codex", "gpt-6.2-astra", "persistent", "high", "persistent", true},
		{"codex", "gpt-6.1-sol", "persistent", "high", "persistent", true},
		{"codex", "gpt-6-astra", "persistent", "high", "persistent", true},
		{"claude", "claude-opus-5", "persistent", "high", "persistent", true},
		{"claude", "claude-sonnet-5", "persistent", "high", "persistent", true},
		{"kimi", "kimi-code/k3", "persistent", "high", "persistent", true},
		{"main", "gpt-6.3-astra", "persistent", "high", "persistent", true},
		{"claude", "claude-opus-5", "medium", "high", "high", false},
		{"claude", "claude-opus-5", "high", "low", "high", false},
		{"kimi", "kimi-code/k3", "high", "medium", "high", false},
		{"kimi", "kimi-code/k3", "high", "high", "high", false},
		{"kimi", "kimi-code/k3", "high", "xhigh", "high", true},
		{"claude", "claude-opus-5", "medium", "xhigh", "medium", true},
		{"claude", "claude-opus-5", "low", "high", "low", true},
		{"main", "gpt-6-astra", "medium", "high", "medium", true},
	} {
		t.Run(tc.backend+"/"+tc.from+"/"+tc.floor, func(t *testing.T) {
			p := DispatchProfile{Backend: tc.backend, ModelIdentity: tc.identity, ReasoningEffort: tc.from}
			got, reasons, err := applyEffortFloor(p, []string{"reason", "reason"}, map[string]string{"reason": tc.floor})
			if (err != nil) != tc.fail || got.ReasoningEffort != tc.want {
				t.Fatalf("got %+v, %v; want %s, fail=%v", got, err, tc.want, tc.fail)
			}
			wantReasons := []string(nil)
			if tc.from != tc.want {
				wantReasons = []string{"reason"}
			}
			if !reflect.DeepEqual(reasons, wantReasons) {
				t.Fatalf("reasons = %v", reasons)
			}
			if p.ReasoningEffort != tc.from {
				t.Fatal("mutated input")
			}
		})
	}
	t.Run("unsatisfiable-floor-is-atomic", func(t *testing.T) {
		p := DispatchProfile{Backend: "claude", ModelIdentity: "claude-opus-5", ReasoningEffort: "medium"}
		got, reasons, err := applyEffortFloor(p, []string{"first", "second"}, map[string]string{"first": "high", "second": "xhigh"})
		if err == nil || !reflect.DeepEqual(got, p) || len(reasons) != 0 {
			t.Fatalf("partial result = %+v, %v, %v", got, reasons, err)
		}
	})
	t.Run("unknown-adapter-without-matching-floor", func(t *testing.T) {
		p := DispatchProfile{Backend: "main", ModelIdentity: "gpt-6-astra", ReasoningEffort: "high"}
		got, reasons, err := applyEffortFloor(p, []string{"unmatched"}, map[string]string{"first": "high"})
		if err != nil || !reflect.DeepEqual(got, p) || len(reasons) != 0 {
			t.Fatalf("inactive floors changed profile: %+v, %v, %v", got, reasons, err)
		}
	})
}

// persistentConfig seats gpt-6.3-astra at the literal effort "persistent", with
// 6.3 Sol and 6.2 Astra behind it, as the configured profile does.
func persistentConfig() *Config {
	return &Config{
		Reasoning: ReasoningPolicy{
			FrontierModels:  []string{"gpt-6.3-astra", "gpt-6.3-sol", "gpt-6.2-astra"},
			FrontierReasons: []string{"foundational-invariants", "difficult-verification", "capability-failure", "broad-consequences"},
		},
		Dispatch: DispatchConfig{
			EffortFloors: map[string]string{"foundational-invariants": "high"},
			Roles:        map[string]string{"deep-execution": "astra63", "frontier-planning": "astra63"},
			Tiers: map[string]DispatchProfile{
				"astra63": {Backend: "codex", Model: "gpt-6.3-astra", ReasoningEffort: "persistent", Fallbacks: []string{"sol63", "astra62"}},
				"sol63":   {Backend: "codex", Model: "gpt-6.3-sol", ReasoningEffort: "xhigh"},
				"astra62": {Backend: "codex", Model: "gpt-6.2-astra", ReasoningEffort: "xhigh"},
			},
		},
	}
}

// The configured profile (codex, gpt-6.3-astra, persistent) must survive a
// foundational-invariants decision with a high floor and no override: same
// seat, same model, persistent effort kept, and the identity actually resolved.
func TestResolveDecisionKeepsGPT63AstraPersistentEffort(t *testing.T) {
	for _, model := range []string{"gpt-6.3-astra", "codex/gpt-6.3-astra", "gpt-6.3-astra-2026-12-11"} {
		t.Run(model, func(t *testing.T) {
			cfg := persistentConfig()
			p := cfg.Dispatch.Tiers["astra63"]
			p.Model = model
			cfg.Dispatch.Tiers["astra63"] = p
			c := effortContext("foundational-invariants")
			c.Handoff = nil // no ready handoff: deep-execution stays frontier-required
			d, err := NewResolver(cfg).ResolveDecision("deep-execution", "", "", c)
			if err != nil {
				t.Fatalf("persistent effort was refused: %v\n%+v", err, d)
			}
			if !d.FrontierRequired || d.EffortOverride != nil {
				t.Fatalf("not the foundational/no-override case: %+v", d)
			}
			if d.ProfileRef != "astra63" || d.Profile.Backend != "codex" || d.Profile.ModelIdentity != "gpt-6.3-astra" {
				t.Fatalf("selected %s %s/%s, want astra63 codex/gpt-6.3-astra", d.ProfileRef, d.Profile.Backend, d.Profile.ModelIdentity)
			}
			if d.Profile.ReasoningEffort != "persistent" {
				t.Fatalf("effort = %q, want persistent (no substitution or downgrade)", d.Profile.ReasoningEffort)
			}
			if d.FallbackReason != "" || len(d.Excluded) != 0 {
				t.Fatalf("fell back or excluded: reason=%q excluded=%+v", d.FallbackReason, d.Excluded)
			}
			requireFloorEntries(t, d) // persistent already satisfies the high floor
			if got, want := refsOf(d.ResolvedDispatch), []string{"astra63", "sol63", "astra62"}; !slices.Equal(got, want) {
				t.Fatalf("chain = %v, want %v", got, want)
			}
			// Fallbacks keep their own efforts and are not given persistent.
			if d.FallbackChain[0].Profile.ReasoningEffort != "xhigh" || d.FallbackChain[1].Profile.ReasoningEffort != "xhigh" {
				t.Fatalf("fallback efforts changed: %+v", d.FallbackChain)
			}
			id, err := NewResolver(cfg).CanonicalModelIdentity(model)
			if err != nil || id != "gpt-6.3-astra" {
				t.Fatalf("identity = %q, %v", id, err)
			}
		})
	}
}

// Floors above, at and below persistent leave an astra persistent seat alone.
func TestResolveDecisionGPT63AstraPersistentUnderEveryFloor(t *testing.T) {
	for _, floor := range []string{"low", "medium", "high", "xhigh"} {
		t.Run(floor, func(t *testing.T) {
			cfg := persistentConfig()
			cfg.Dispatch.EffortFloors["foundational-invariants"] = floor
			d, err := NewResolver(cfg).ResolveDecision("deep-execution", "", "", effortContext("foundational-invariants"))
			if err != nil || d.ProfileRef != "astra63" || d.Profile.ReasoningEffort != "persistent" || len(d.EffortFloorsApplied) != 0 {
				t.Fatalf("decision = %+v, %v", d, err)
			}
		})
	}
}

// A seat below persistent is still raised only to the configured floor, not to persistent.
func TestResolveDecisionGPT63AstraBelowPersistentRaisesToFloor(t *testing.T) {
	cfg := persistentConfig()
	p := cfg.Dispatch.Tiers["astra63"]
	p.ReasoningEffort = "medium"
	cfg.Dispatch.Tiers["astra63"] = p
	d, err := NewResolver(cfg).ResolveDecision("deep-execution", "", "", effortContext("foundational-invariants"))
	if err != nil || d.ProfileRef != "astra63" || d.Profile.ReasoningEffort != "high" {
		t.Fatalf("decision = %+v, %v", d, err)
	}
}

// Persistent stays unsupported for every other model: a seat configured with it
// is excluded as unsupported_adapter under a floor, never rewritten or downgraded.
func TestResolveDecisionRefusesPersistentOnOtherModels(t *testing.T) {
	for _, model := range []string{"gpt-6.3-sol", "gpt-6.2-astra", "gpt-6.2-sol", "gpt-6.1-sol", "gpt-6-astra", "gpt-6.3-astra-pro"} {
		t.Run(model, func(t *testing.T) {
			cfg := persistentConfig()
			cfg.Reasoning.FrontierModels = append(cfg.Reasoning.FrontierModels, model)
			p := cfg.Dispatch.Tiers["astra63"]
			p.Model = model
			cfg.Dispatch.Tiers["astra63"] = p
			d, err := NewResolver(cfg).ResolveDecision("deep-execution", "", "", effortContext("foundational-invariants"))
			if err != nil {
				t.Fatalf("fallbacks should remain eligible: %v", err)
			}
			if d.ProfileRef == "astra63" || d.FallbackReason == "" {
				t.Fatalf("persistent seat on %s was kept: %+v", model, d)
			}
			if !slices.ContainsFunc(d.Excluded, func(e ExcludedDispatchCandidate) bool {
				return e.ProfileRef == "astra63" && e.Reason == "unsupported_adapter" && e.Profile.ReasoningEffort == "persistent"
			}) {
				t.Fatalf("missing unsupported_adapter exclusion: %+v", d.Excluded)
			}
		})
	}
	t.Run("gpt-6.3-sol alone is an error", func(t *testing.T) {
		cfg := persistentConfig()
		cfg.Dispatch.Tiers = map[string]DispatchProfile{"astra63": {Backend: "codex", Model: "gpt-6.3-sol", ReasoningEffort: "persistent"}}
		if _, err := NewResolver(cfg).ResolveDecision("deep-execution", "", "", effortContext("foundational-invariants")); err == nil {
			t.Fatal("gpt-6.3-sol accepted persistent")
		}
	})
}

// The override and floor vocabularies are unchanged: persistent is not an
// accepted override or floor value, even for gpt-6.3-astra.
func TestPersistentIsNotAnOverrideOrFloorLevel(t *testing.T) {
	cfg := persistentConfig()
	c := effortContext("foundational-invariants")
	persistent := "persistent"
	c.EffortOverride = &persistent
	if _, err := NewResolver(cfg).ResolveDecision("deep-execution", "", "", c); err == nil || !strings.Contains(err.Error(), "invalid effort_override") {
		t.Fatalf("override err = %v", err)
	}
	cfg.Dispatch.EffortFloors["foundational-invariants"] = "persistent"
	if err := cfg.validateEffortFloors(); err == nil {
		t.Fatal("persistent accepted as a floor")
	}
	if !reflect.DeepEqual(effortLevels, []string{"low", "medium", "high", "xhigh"}) {
		t.Fatalf("effortLevels = %v", effortLevels)
	}
}
