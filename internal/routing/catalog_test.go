package routing

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
)

func writePolicyFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "routing.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSupportedCapabilitiesSorted(t *testing.T) {
	caps := SupportedCapabilities()
	want := []string{
		"dispatch_models",
		"forbidden_model_enforcement",
		"model_aliases",
		"producer_lab_exclusion",
		"role_effort_minimums",
	}
	if !reflect.DeepEqual(caps, want) {
		t.Fatalf("SupportedCapabilities() = %v, want %v", caps, want)
	}
	if !slices.IsSorted(caps) {
		t.Fatalf("SupportedCapabilities() is not sorted: %v", caps)
	}
	// Mutating the returned slice must not affect subsequent calls.
	caps[0] = "mutated"
	if got := SupportedCapabilities(); !reflect.DeepEqual(got, want) {
		t.Fatalf("SupportedCapabilities() was mutated: %v", got)
	}
}

func TestRequiredCapabilitiesValidation(t *testing.T) {
	t.Run("accepts-all-supported", func(t *testing.T) {
		p := writePolicyFile(t, `
dispatch:
  required_capabilities: [dispatch_models, forbidden_model_enforcement, model_aliases, role_effort_minimums]
  roles: {planning: astra}
  tiers:
    astra: {backend: codex, model: gpt-6.3-astra, reasoning_effort: high}
`)
		if _, err := LoadConfig(p, ""); err != nil {
			t.Fatalf("LoadConfig failed: %v", err)
		}
	})

	t.Run("rejects-unknown-capability", func(t *testing.T) {
		p := writePolicyFile(t, `
dispatch:
  required_capabilities: [dispatch_models, quantum_routing_v9]
  roles: {planning: astra}
  tiers:
    astra: {backend: codex, model: gpt-6.3-astra, reasoning_effort: high}
`)
		_, err := LoadConfig(p, "")
		if err == nil || !strings.Contains(err.Error(), "dispatch.required_capabilities") || !strings.Contains(err.Error(), "quantum_routing_v9") {
			t.Fatalf("err = %v, want error naming quantum_routing_v9", err)
		}
	})

	t.Run("rejects-empty-capability-token", func(t *testing.T) {
		p := writePolicyFile(t, `
dispatch:
  required_capabilities: [""]
`)
		_, err := LoadConfig(p, "")
		if err == nil || !strings.Contains(err.Error(), "dispatch.required_capabilities") {
			t.Fatalf("err = %v, want required_capabilities error", err)
		}
	})

	t.Run("in-memory-config-fails-closed", func(t *testing.T) {
		cfg := &Config{
			Dispatch: DispatchConfig{
				RequiredCapabilities: []string{"future_feature"},
				Roles:                map[string]string{"planning": "astra"},
				Tiers:                map[string]DispatchProfile{"astra": {Backend: "codex", Model: "gpt-6.3-astra", ReasoningEffort: "high"}},
			},
		}
		if _, err := NewResolver(cfg).ResolveDecision("planning", "", "", DecisionContext{}); err == nil || !strings.Contains(err.Error(), "future_feature") {
			t.Fatalf("ResolveDecision err = %v, want future_feature error", err)
		}
	})
}

func TestAbsentOrEmptyModelCatalogPreservesLegacyBehavior(t *testing.T) {
	for _, block := range []string{"", "  models: {}\n"} {
		t.Run("block="+strings.TrimSpace(block), func(t *testing.T) {
			p := writePolicyFile(t, `
reasoning:
  frontier_models: [gpt-6.3-astra, claude-opus-5-5]
  frontier_reasons: [foundational-invariants]
dispatch:
`+block+`  effort_floors: {foundational-invariants: high}
  roles: {deep-execution: astra}
  tiers:
    astra: {backend: codex, model: gpt-6.3-astra, reasoning_effort: medium, fallbacks: [opus]}
    opus: {backend: claude, model: claude-opus-5-5, reasoning_effort: medium}
`)
			cfg, err := LoadConfig(p, "")
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			d, err := NewResolver(cfg).ResolveDecision("deep-execution", "", "", effortContext("foundational-invariants"))
			if err != nil {
				t.Fatalf("ResolveDecision: %v", err)
			}
			if d.ProfileRef != "astra" || d.Profile.ReasoningEffort != "high" {
				t.Fatalf("decision = %+v", d)
			}
			if len(d.FallbackChain) != 1 || d.FallbackChain[0].Profile.ReasoningEffort != "high" {
				t.Fatalf("fallbacks = %+v", d.FallbackChain)
			}
		})
	}
}

func TestCatalogDrivenLaddersUnknownModelAndFable(t *testing.T) {
	p := writePolicyFile(t, `
reasoning:
  frontier_models: [openai_frontier, claude-fable-5-2, local_frontier]
  frontier_reasons: [foundational-invariants, broad-consequences]
  dual_review_reasons: [foundational-invariants]
dispatch:
  required_capabilities: [dispatch_models, forbidden_model_enforcement, model_aliases, role_effort_minimums]
  models:
    gpt-6.4-astra:
      lab: openai
      backend: codex
      efforts: [low, medium, high, xhigh, persistent]
      min_cli: "0.185.0"
      status: active
    claude-fable-5-2:
      lab: anthropic
      backend: claude
      efforts: [medium, high]
      status: active
    local-frontier-1:
      lab: local
      backend: localcli
      efforts: [low, medium, high, xhigh]
      status: active
    gpt-6.2-astra:
      lab: openai
      backend: codex
      status: forbidden
  model_aliases:
    openai_frontier: gpt-6.4-astra
    local_frontier: local-frontier-1
  effort_floors:
    foundational-invariants: high
  cross_lab_first: [plan-review]
  roles:
    frontier-planning: plan-astra
    one-shot-author: one-shot-fable
    plan-review: review-local
  tiers:
    plan-astra:
      backend: codex
      model: openai_frontier
      reasoning_effort: medium
      service_tier: standard
      fallbacks: [plan-local]
    plan-local:
      backend: localcli
      model: local_frontier
      reasoning_effort: low
      service_tier: standard
    one-shot-fable:
      backend: claude
      model: claude-fable-5-2
      reasoning_effort: medium
      service_tier: standard
    review-local:
      backend: localcli
      model: local_frontier
      reasoning_effort: medium
      service_tier: standard
      fallbacks: [plan-astra]
`)
	cfg, err := LoadConfig(p, "")
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	r := NewResolver(cfg)

	t.Run("gpt-6.4-astra-unknown-to-go-raises-and-inherits-min-cli", func(t *testing.T) {
		d, err := r.ResolveDecision("frontier-planning", "", "", effortContext("foundational-invariants"))
		if err != nil {
			t.Fatalf("ResolveDecision: %v", err)
		}
		if d.ProfileRef != "plan-astra" || d.Profile.Model != "gpt-6.4-astra" || d.Profile.ModelIdentity != "gpt-6.4-astra" {
			t.Fatalf("selected = %+v", d.Profile)
		}
		if d.Profile.ReasoningEffort != "high" {
			t.Fatalf("effort = %q, want high", d.Profile.ReasoningEffort)
		}
		if d.Profile.MinimumCodexVersion != "0.185.0" {
			t.Fatalf("MinimumCodexVersion = %q, want 0.185.0", d.Profile.MinimumCodexVersion)
		}
		if len(d.FallbackChain) != 1 || d.FallbackChain[0].Profile.Model != "local-frontier-1" || d.FallbackChain[0].Profile.ReasoningEffort != "high" {
			t.Fatalf("fallback chain = %+v", d.FallbackChain)
		}
	})

	t.Run("fable-with-catalog-ladder-survives-floor", func(t *testing.T) {
		d, err := r.ResolveDecision("one-shot-author", "", "", effortContext("foundational-invariants"))
		if err != nil {
			t.Fatalf("ResolveDecision: %v", err)
		}
		if d.ProfileRef != "one-shot-fable" || d.Profile.Model != "claude-fable-5-2" || d.Profile.ReasoningEffort != "high" {
			t.Fatalf("decision = %+v", d)
		}
		if len(d.Excluded) != 0 {
			t.Fatalf("unexpected exclusions: %+v", d.Excluded)
		}
	})

	t.Run("local-lab-cross-lab-independence", func(t *testing.T) {
		// Producer is local-frontier-1 (lab: local); review-local is excluded by
		// producer_model_conflict and plan-astra (lab: openai) is selected.
		d, err := r.ResolveDecision("plan-review", "local-frontier-1", "", effortContext("foundational-invariants"))
		if err != nil {
			t.Fatalf("ResolveDecision: %v", err)
		}
		if d.ProfileRef != "plan-astra" || d.Profile.Model != "gpt-6.4-astra" {
			t.Fatalf("decision = %+v", d)
		}
		// Producer is gpt-6.4-astra (lab: openai); review-local (lab: local) is another frontier lab!
		d2, err := r.ResolveDecision("plan-review", "gpt-6.4-astra", "", effortContext("foundational-invariants"))
		if err != nil {
			t.Fatalf("ResolveDecision: %v", err)
		}
		if d2.ProfileRef != "review-local" || d2.Profile.Model != "local-frontier-1" || d2.Profile.ReasoningEffort != "high" {
			t.Fatalf("decision = %+v", d2)
		}
	})

	t.Run("forbidden-model-still-valid-as-external-producer-identity", func(t *testing.T) {
		// Reviewing work produced by a forbidden legacy model must still work!
		d, err := r.ResolveDecision("plan-review", "gpt-6.2-astra", "", effortContext("foundational-invariants"))
		if err != nil {
			t.Fatalf("ResolveDecision for forbidden producer: %v", err)
		}
		if d.ProducerModel != "gpt-6.2-astra" || d.ProfileRef != "review-local" {
			t.Fatalf("decision = %+v", d)
		}
	})

	t.Run("tier-expands-slot-alias-when-catalog-present", func(t *testing.T) {
		if got := r.ResolveDispatchTier("plan-astra"); got != "gpt-6.4-astra" {
			t.Fatalf("ResolveDispatchTier(plan-astra) = %q, want gpt-6.4-astra", got)
		}
	})
}

func TestCatalogBackendModelKeyingIsolatesMainBackend(t *testing.T) {
	p := writePolicyFile(t, `
reasoning:
  frontier_models: [gpt-6.3-astra]
  frontier_reasons: [foundational-invariants]
dispatch:
  models:
    gpt-6.3-astra:
      lab: openai
      backend: codex
      efforts: [low, medium, high, xhigh, persistent]
      min_cli: "0.177.1"
      status: active
  effort_floors:
    foundational-invariants: high
  roles:
    deep-execution: codex-astra
    release-authority: release-authority-main
  tiers:
    codex-astra:
      backend: codex
      model: gpt-6.3-astra
      reasoning_effort: medium
    release-authority-main:
      backend: main
      model: gpt-6.3-astra
      reasoning_effort: xhigh
`)
	cfg, err := LoadConfig(p, "")
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	r := NewResolver(cfg)

	// codex backend gets the codex ladder and inherits min_cli.
	d, err := r.ResolveDecision("deep-execution", "", "", effortContext("foundational-invariants"))
	if err != nil {
		t.Fatalf("codex floored decision failed: %v", err)
	}
	if d.Profile.ReasoningEffort != "high" || d.Profile.MinimumCodexVersion != "0.177.1" {
		t.Fatalf("codex profile = %+v", d.Profile)
	}

	// main backend resolves unfloored without inheriting codex min_cli.
	dUnfloored, err := r.ResolveDecision("release-authority", "", "", DecisionContext{})
	if err != nil {
		t.Fatalf("release-authority unfloored failed: %v", err)
	}
	if dUnfloored.ProfileRef != "release-authority-main" || dUnfloored.Profile.MinimumCodexVersion != "" {
		t.Fatalf("release-authority unfloored = %+v", dUnfloored.Profile)
	}

	// main backend MUST NOT inherit codex's effort ladder on floored work: fails closed!
	dFloored, err := r.ResolveDecision("release-authority", "", "", effortContext("foundational-invariants"))
	if err == nil {
		t.Fatalf("release-authority floored unexpectedly succeeded: %+v", dFloored)
	}
	if !slices.ContainsFunc(dFloored.Excluded, func(e ExcludedDispatchCandidate) bool {
		return e.ProfileRef == "release-authority-main" && e.Reason == "unsupported_adapter"
	}) {
		t.Fatalf("expected unsupported_adapter exclusion for backend: main, got %+v", dFloored.Excluded)
	}
}

func TestCatalogMinCLIInheritanceAndStricterOverride(t *testing.T) {
	p := writePolicyFile(t, `
dispatch:
  models:
    gpt-6.3-astra:
      lab: openai
      backend: codex
      efforts: [low, medium, high, xhigh]
      min_cli: "0.177.1"
      status: active
    claude-opus-5-5:
      lab: anthropic
      backend: claude
      efforts: [medium, high]
      min_cli: "2.1.0"
      status: active
  roles:
    r-inherit: t-inherit
    r-weaker: t-weaker
    r-stricter: t-stricter
    r-claude: t-claude
    r-main: t-main
  tiers:
    t-inherit:  {backend: codex, model: gpt-6.3-astra, reasoning_effort: high, fallbacks: [t-weaker]}
    t-weaker:   {backend: codex, model: gpt-6.3-astra, reasoning_effort: high, minimum_codex_version: "0.99.9"}
    t-stricter: {backend: codex, model: gpt-6.3-astra, reasoning_effort: high, minimum_codex_version: "0.180.0"}
    t-claude:   {backend: claude, model: claude-opus-5-5, reasoning_effort: high}
    t-main:     {backend: main, model: gpt-6.3-astra, reasoning_effort: high, minimum_codex_version: "0.153.1"}
`)
	cfg, err := LoadConfig(p, "")
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	r := NewResolver(cfg)

	for _, tc := range []struct {
		role, want string
	}{
		{"r-inherit", "0.177.1"},
		{"r-weaker", "0.177.1"},   // 0.177.1 > 0.99.9 numerically!
		{"r-stricter", "0.180.0"}, // tier override is stricter
		{"r-claude", ""},          // non-codex backend does not set MinimumCodexVersion
		{"r-main", "0.153.1"},     // backend: main keeps its own explicit version, not codex min_cli
	} {
		t.Run(tc.role, func(t *testing.T) {
			d, err := r.ResolveDecision(tc.role, "", "", DecisionContext{})
			if err != nil {
				t.Fatalf("ResolveDecision(%s): %v", tc.role, err)
			}
			if d.Profile.MinimumCodexVersion != tc.want {
				t.Fatalf("MinimumCodexVersion = %q, want %q", d.Profile.MinimumCodexVersion, tc.want)
			}
			if tc.role == "r-inherit" && (len(d.FallbackChain) != 1 || d.FallbackChain[0].Profile.MinimumCodexVersion != "0.177.1") {
				t.Fatalf("fallback MinimumCodexVersion = %+v, want 0.177.1", d.FallbackChain)
			}
		})
	}
}

func TestCatalogRejectsForbiddenModelsInPrimaryFallbackFrontierAndAlias(t *testing.T) {
	baseModels := `
  models:
    gpt-6.3-astra: {lab: openai, backend: codex, efforts: [low, medium, high, xhigh], status: active}
    gpt-6.1-sol:   {lab: openai, backend: codex, efforts: [low, medium, high, xhigh], status: deprecated}
    gpt-6.2-astra: {lab: openai, backend: codex, status: forbidden}
    gpt-6.2-sol:   {lab: openai, backend: codex, status: forbidden}
`
	cases := []struct {
		name, yaml, want string
	}{
		{
			name: "forbidden-primary",
			yaml: "dispatch:\n" + baseModels + `
  roles: {planning: bad}
  tiers:
    bad: {backend: codex, model: gpt-6.2-astra, reasoning_effort: high}
`,
			want: `forbidden model "gpt-6.2-astra"`,
		},
		{
			name: "forbidden-via-alias",
			yaml: "dispatch:\n" + baseModels + `
  model_aliases: {openai_frontier: gpt-6.2-astra}
  roles: {planning: bad}
  tiers:
    bad: {backend: codex, model: openai_frontier, reasoning_effort: high}
`,
			want: `forbidden model "gpt-6.2-astra"`,
		},
		{
			name: "forbidden-fallback",
			yaml: "dispatch:\n" + baseModels + `
  roles: {planning: good}
  tiers:
    good: {backend: codex, model: gpt-6.3-astra, reasoning_effort: high, fallbacks: [bad-fb]}
    bad-fb: {backend: codex, model: gpt-6.2-sol, reasoning_effort: high}
`,
			want: `forbidden model "gpt-6.2-sol"`,
		},
		{
			name: "forbidden-frontier-model",
			yaml: "reasoning:\n  frontier_models: [gpt-6.3-astra, gpt-6.2-astra]\ndispatch:\n" + baseModels + `
  roles: {planning: good}
  tiers:
    good: {backend: codex, model: gpt-6.3-astra, reasoning_effort: high}
`,
			want: `forbidden model "gpt-6.2-astra"`,
		},
		{
			name: "forbidden-frontier-via-alias",
			yaml: "reasoning:\n  frontier_models: [bad_slot]\ndispatch:\n" + baseModels + `
  model_aliases: {bad_slot: gpt-6.2-sol}
  roles: {planning: good}
  tiers:
    good: {backend: codex, model: gpt-6.3-astra, reasoning_effort: high}
`,
			want: `forbidden model "gpt-6.2-sol"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := writePolicyFile(t, tc.yaml)
			_, err := LoadConfig(p, "")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadConfig err = %v, want substring %q", err, tc.want)
			}
		})
	}

	t.Run("deprecated-is-allowed", func(t *testing.T) {
		p := writePolicyFile(t, "reasoning:\n  frontier_models: [gpt-6.3-astra]\ndispatch:\n"+baseModels+`
  roles: {routine-execution: dep}
  tiers:
    dep: {backend: codex, model: gpt-6.1-sol, reasoning_effort: high}
`)
		if _, err := LoadConfig(p, ""); err != nil {
			t.Fatalf("deprecated model should be permitted: %v", err)
		}
	})
}

func TestCatalogFailsClosedOnUndeclaredModels(t *testing.T) {
	baseModels := `
  models:
    gpt-6.3-astra: {lab: openai, backend: codex, efforts: [low, medium, high, xhigh], status: active}
`
	cases := []struct {
		name, yaml, want string
	}{
		{
			name: "undeclared-legacy-known-tier",
			yaml: "dispatch:\n" + baseModels + `
  roles: {routine-execution: sol}
  tiers:
    sol: {backend: codex, model: gpt-6.1-sol, reasoning_effort: high}
`,
			want: `not declared in dispatch.models`,
		},
		{
			name: "undeclared-fallback",
			yaml: "dispatch:\n" + baseModels + `
  roles: {deep-execution: astra}
  tiers:
    astra: {backend: codex, model: gpt-6.3-astra, reasoning_effort: high, fallbacks: [opus]}
    opus: {backend: claude, model: claude-opus-5-5, reasoning_effort: high}
`,
			want: `not declared in dispatch.models`,
		},
		{
			name: "undeclared-frontier",
			yaml: "reasoning:\n  frontier_models: [gpt-6.3-astra, claude-opus-5-5]\ndispatch:\n" + baseModels + `
  roles: {deep-execution: astra}
  tiers:
    astra: {backend: codex, model: gpt-6.3-astra, reasoning_effort: high}
`,
			want: `not declared in dispatch.models`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := writePolicyFile(t, tc.yaml)
			_, err := LoadConfig(p, "")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadConfig err = %v, want substring %q", err, tc.want)
			}
		})
	}

	t.Run("effortOrder-never-falls-back-to-legacy-when-catalog-present", func(t *testing.T) {
		cfg := &Config{
			Dispatch: DispatchConfig{
				Models: map[string]ModelCatalogEntry{
					"gpt-6.3-astra": {Lab: "openai", Backend: "codex", Efforts: []string{"low", "medium", "high", "xhigh"}, Status: ModelStatusActive},
				},
			},
		}
		if order, ok := cfg.effortOrder(DispatchProfile{Backend: "codex", ModelIdentity: "gpt-6.1-sol"}); ok || order != nil {
			t.Fatalf("undeclared model fell back to legacy ladder: %v, %v", order, ok)
		}
	})
}

func TestCatalogEntrySchemaValidation(t *testing.T) {
	cases := []struct {
		name, modelsYAML, want string
	}{
		{"missing-lab", `gpt-6.3-astra: {backend: codex, status: active}`, "lab is required"},
		{"missing-backend", `gpt-6.3-astra: {lab: openai, status: active}`, "backend is required"},
		{"missing-status", `gpt-6.3-astra: {lab: openai, backend: codex}`, "invalid status"},
		{"invalid-status", `gpt-6.3-astra: {lab: openai, backend: codex, status: retired}`, "invalid status"},
		{"invalid-min-cli", `gpt-6.3-astra: {lab: openai, backend: codex, min_cli: "latest", status: active}`, "invalid min_cli"},
		{"duplicate-effort", `gpt-6.3-astra: {lab: openai, backend: codex, efforts: [high, high], status: active}`, "duplicate effort"},
		{"inverted-efforts", `gpt-6.3-astra: {lab: openai, backend: codex, efforts: [high, low], status: active}`, "lowest to highest"},
		{"decorated-key", `"codex/gpt-6.3-astra": {lab: openai, backend: codex, status: active}`, "lowercase and undecorated"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := writePolicyFile(t, "dispatch:\n  models:\n    "+tc.modelsYAML+"\n")
			_, err := LoadConfig(p, "")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadConfig err = %v, want %q", err, tc.want)
			}
		})
	}
}

// Regression test for Opus #78 review P2: persistent (and any top-of-ladder
// catalog effort) must rank above xhigh/high/medium/low across both
// config.go:validateEffortFloors and reasoning.go:ResolveDecision for both
// primary and fallback seats under role_effort_minimums.
func TestPersistentAndTopOfLadderRankAboveRoleEffortMinimums(t *testing.T) {
	t.Run("legacy-persistent-primary-and-fallback", func(t *testing.T) {
		for _, minLevel := range []string{"low", "medium", "high", "xhigh"} {
			t.Run("min="+minLevel, func(t *testing.T) {
				p := writePolicyFile(t, `
reasoning:
  frontier_models: [gpt-6.3-astra]
  frontier_reasons: [foundational-invariants]
dispatch:
  effort_floors: {foundational-invariants: xhigh}
  role_effort_minimums:
    deep-execution: `+minLevel+`
    design-author: `+minLevel+`
  roles:
    deep-execution: astra-persistent
    design-author: astra-xhigh
  tiers:
    astra-persistent: {backend: codex, model: gpt-6.3-astra, reasoning_effort: persistent}
    astra-xhigh: {backend: codex, model: gpt-6.3-astra, reasoning_effort: xhigh, fallbacks: [astra-persistent]}
`)
				cfg, err := LoadConfig(p, "")
				if err != nil {
					t.Fatalf("LoadConfig rejected persistent primary under min %s: %v", minLevel, err)
				}
				r := NewResolver(cfg)
				dPrimary, err := r.ResolveDecision("deep-execution", "", "", effortContext("foundational-invariants"))
				if err != nil || dPrimary.ProfileRef != "astra-persistent" || dPrimary.Profile.ReasoningEffort != "persistent" {
					t.Fatalf("primary persistent rejected under min %s: %+v, err=%v", minLevel, dPrimary, err)
				}
				dFallback, err := r.ResolveDecision("design-author", "", "", effortContext("foundational-invariants"))
				if err != nil || len(dFallback.FallbackChain) != 1 || dFallback.FallbackChain[0].ProfileRef != "astra-persistent" {
					t.Fatalf("fallback persistent excluded under min %s: %+v, err=%v", minLevel, dFallback, err)
				}
			})
		}
	})

	t.Run("catalog-custom-top-of-ladder-primary-and-fallback", func(t *testing.T) {
		p := writePolicyFile(t, `
reasoning:
  frontier_models: [gpt-6.4-astra]
  frontier_reasons: [foundational-invariants]
dispatch:
  models:
    gpt-6.4-astra:
      lab: openai
      backend: codex
      efforts: [low, medium, high, xhigh, persistent, max_deep]
      status: active
    gpt-6.3-sol:
      lab: openai
      backend: codex
      efforts: [low, medium, high, xhigh]
      status: active
  effort_floors: {foundational-invariants: xhigh}
  role_effort_minimums:
    design-author: xhigh
  roles:
    design-author: astra-max
  tiers:
    astra-max:  {backend: codex, model: gpt-6.4-astra, reasoning_effort: max_deep, fallbacks: [astra-pers, sol-high]}
    astra-pers: {backend: codex, model: gpt-6.4-astra, reasoning_effort: persistent}
    sol-high:   {backend: codex, model: gpt-6.3-sol, reasoning_effort: high}
`)
		cfg, err := LoadConfig(p, "")
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		d, err := NewResolver(cfg).ResolveDecision("design-author", "", "", DecisionContext{})
		if err != nil {
			t.Fatalf("ResolveDecision: %v", err)
		}
		if d.ProfileRef != "astra-max" || d.Profile.ReasoningEffort != "max_deep" {
			t.Fatalf("primary = %+v", d.Profile)
		}
		if len(d.FallbackChain) != 1 || d.FallbackChain[0].ProfileRef != "astra-pers" {
			t.Fatalf("fallback chain = %+v, want [astra-pers]", d.FallbackChain)
		}
		if len(d.Excluded) != 1 || d.Excluded[0].ProfileRef != "sol-high" || d.Excluded[0].Reason != "below_role_minimum" {
			t.Fatalf("excluded = %+v, want sol-high below_role_minimum", d.Excluded)
		}
	})

	t.Run("unsupported-persistent-on-sol-still-rejected", func(t *testing.T) {
		p := writePolicyFile(t, `
dispatch:
  models:
    gpt-6.3-sol:
      lab: openai
      backend: codex
      efforts: [low, medium, high, xhigh]
      status: active
  role_effort_minimums:
    deep-execution: low
  roles:
    deep-execution: sol-bad
  tiers:
    sol-bad: {backend: codex, model: gpt-6.3-sol, reasoning_effort: persistent}
`)
		if _, err := LoadConfig(p, ""); err == nil {
			t.Fatal("expected persistent on gpt-6.3-sol to be rejected")
		}
	})
}

func TestModelCatalogConcurrentResolve(t *testing.T) {
	p := writePolicyFile(t, `
reasoning:
  frontier_models: [openai_frontier, anthropic_frontier]
  frontier_reasons: [foundational-invariants]
  dual_review_reasons: [foundational-invariants]
dispatch:
  required_capabilities: [dispatch_models, forbidden_model_enforcement, model_aliases, role_effort_minimums]
  models:
    gpt-6.4-astra:    {lab: openai, backend: codex, efforts: [low, medium, high, xhigh, persistent], min_cli: "0.185.0", status: active}
    claude-opus-5-5:  {lab: anthropic, backend: claude, efforts: [medium, high], status: active}
    gpt-6.2-astra:    {lab: openai, backend: codex, status: forbidden}
  model_aliases:
    openai_frontier: gpt-6.4-astra
    anthropic_frontier: claude-opus-5-5
  effort_floors: {foundational-invariants: high}
  role_effort_minimums: {deep-execution: xhigh}
  cross_lab_first: [plan-review]
  roles:
    deep-execution: deep-astra
    plan-review: rev-opus
  tiers:
    deep-astra: {backend: codex, model: openai_frontier, reasoning_effort: persistent}
    rev-opus:   {backend: claude, model: anthropic_frontier, reasoning_effort: medium, fallbacks: [deep-astra]}
`)
	cfg, err := LoadConfig(p, "")
	if err != nil {
		t.Fatal(err)
	}
	r := NewResolver(cfg)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				if (id+j)%2 == 0 {
					d, err := r.ResolveDecision("deep-execution", "", "", effortContext("foundational-invariants"))
					if err != nil || d.Profile.Model != "gpt-6.4-astra" || d.Profile.MinimumCodexVersion != "0.185.0" || d.Profile.ReasoningEffort != "persistent" {
						t.Errorf("deep-execution got %+v, %v", d, err)
						return
					}
				} else {
					d, err := r.ResolveDecision("plan-review", "claude-opus-5-5", "", effortContext("foundational-invariants"))
					if err != nil || d.Profile.Model != "gpt-6.4-astra" {
						t.Errorf("plan-review got %+v, %v", d, err)
						return
					}
				}
			}
		}(i)
	}
	wg.Wait()
}

// Regression tests for Round 2 review findings (P2-1 through P2-5 and P3-1 through P3-4).

// P2-1: Policies without dispatch.models must keep legacy global effortLevels
// ranking for standard efforts outside a model's built-in ladder (e.g. Opus
// xhigh vs role minimum high), while preserving all #78 invariants A1–A4.
func TestP2_1_NonCatalogRoleEffortMinimumsAndPR78Invariants(t *testing.T) {
	t.Run("non-catalog-standard-efforts-outside-builtin-ladder", func(t *testing.T) {
		cases := []struct {
			name, backend, model, effort, minimum string
			wantPass                              bool
		}{
			{"opus-xhigh-vs-high", "claude", "claude-opus-5-5", "xhigh", "high", true},
			{"opus-low-vs-low", "claude", "claude-opus-5-5", "low", "low", true},
			{"opus-low-vs-medium-rejected", "claude", "claude-opus-5-5", "low", "medium", false},
			{"sonnet-xhigh-vs-high", "claude", "claude-sonnet-5-5", "xhigh", "high", true},
			{"kimi-medium-vs-medium", "kimi", "kimi-code/k3", "medium", "medium", true},
			{"kimi-low-vs-medium-rejected", "kimi", "kimi-code/k3", "low", "medium", false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				p := writePolicyFile(t, `
dispatch:
  role_effort_minimums: {planning: `+tc.minimum+`}
  roles: {planning: seat}
  tiers:
    seat: {backend: `+tc.backend+`, model: `+tc.model+`, reasoning_effort: `+tc.effort+`}
`)
				cfg, err := LoadConfig(p, "")
				if tc.wantPass {
					if err != nil {
						t.Fatalf("LoadConfig failed: %v", err)
					}
					d, err := NewResolver(cfg).ResolveDecision("planning", "", "", DecisionContext{})
					if err != nil || d.ProfileRef != "seat" || d.Profile.ReasoningEffort != tc.effort {
						t.Fatalf("ResolveDecision = %+v, err=%v", d, err)
					}
				} else if err == nil {
					t.Fatalf("expected LoadConfig to reject %s (%s < %s)", tc.name, tc.effort, tc.minimum)
				}
			})
		}
	})

	t.Run("non-catalog-opus-xhigh-fallback-selected", func(t *testing.T) {
		p := writePolicyFile(t, `
reasoning:
  frontier_models: [gpt-6.3-astra, claude-opus-5-5]
dispatch:
  role_effort_minimums: {validation: high}
  roles: {validation: astra}
  tiers:
    astra: {backend: codex, model: gpt-6.3-astra, reasoning_effort: xhigh, fallbacks: [opus-xhigh]}
    opus-xhigh: {backend: claude, model: claude-opus-5-5, reasoning_effort: xhigh}
`)
		cfg, err := LoadConfig(p, "")
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		d, err := NewResolver(cfg).ResolveDecision("validation", "gpt-6.3-astra", "", DecisionContext{})
		if err != nil || d.ProfileRef != "opus-xhigh" || d.Profile.ReasoningEffort != "xhigh" {
			t.Fatalf("expected opus-xhigh fallback to be selected, got %+v, err=%v", d, err)
		}
	})

	t.Run("pr78-invariants-A1-A4-without-catalog", func(t *testing.T) {
		// A1 & A2: exact gpt-6.3-astra persistent survives high/xhigh floor and role_effort_minimums.
		pAstra := writePolicyFile(t, `
reasoning:
  frontier_models: [gpt-6.3-astra]
  frontier_reasons: [foundational-invariants]
dispatch:
  effort_floors: {foundational-invariants: high}
  role_effort_minimums: {deep-execution: xhigh}
  roles: {deep-execution: astra}
  tiers:
    astra: {backend: codex, model: gpt-6.3-astra, reasoning_effort: persistent}
`)
		cfg, err := LoadConfig(pAstra, "")
		if err != nil {
			t.Fatalf("A2 LoadConfig failed: %v", err)
		}
		d, err := NewResolver(cfg).ResolveDecision("deep-execution", "", "", effortContext("foundational-invariants"))
		if err != nil || d.Profile.ReasoningEffort != "persistent" {
			t.Fatalf("A2 ResolveDecision failed: %+v, err=%v", d, err)
		}

		// A1 & A3: persistent is rejected on every non-Astra adapter under BOTH
		// role_effort_minimums (even minimum=low) and effort floors.
		for _, tc := range []struct{ backend, model string }{
			{"codex", "gpt-6.3-sol"},
			{"codex", "gpt-6.3-astra-pro"}, // A1: prefix must not match exact gpt-6.3-astra
			{"codex", "gpt-6.2-astra"},
			{"claude", "claude-opus-5-5"},
			{"claude", "claude-sonnet-5-5"},
			{"kimi", "kimi-code/k3"},
			{"main", "gpt-6.3-astra"}, // backend: main has no ladder granting persistent
		} {
			t.Run("A3/"+tc.backend+"/"+tc.model, func(t *testing.T) {
				pMin := writePolicyFile(t, `
dispatch:
  role_effort_minimums: {deep-execution: low}
  roles: {deep-execution: seat}
  tiers:
    seat: {backend: `+tc.backend+`, model: `+tc.model+`, reasoning_effort: persistent}
`)
				if _, err := LoadConfig(pMin, ""); err == nil {
					t.Fatalf("A3 violated: %s/%s persistent passed role_effort_minimums=low", tc.backend, tc.model)
				}
				pFloor := writePolicyFile(t, `
reasoning:
  frontier_reasons: [foundational-invariants]
dispatch:
  effort_floors: {foundational-invariants: high}
  roles: {planning: seat}
  tiers:
    seat: {backend: `+tc.backend+`, model: `+tc.model+`, reasoning_effort: persistent}
`)
				cfgFloor, err := LoadConfig(pFloor, "")
				if err != nil {
					t.Fatalf("unexpected load error without role_effort_minimums: %v", err)
				}
				if _, err := NewResolver(cfgFloor).ResolveDecision("planning", "", "", effortContext("foundational-invariants")); err == nil {
					t.Fatalf("A3 violated: %s/%s persistent passed effort floor", tc.backend, tc.model)
				}
			})
		}

		// A4: persistent is rejected as effort_override, effort_floors, and role_effort_minimums.
		persistent := "persistent"
		c := effortContext("foundational-invariants")
		c.EffortOverride = &persistent
		if _, err := NewResolver(cfg).ResolveDecision("deep-execution", "", "", c); err == nil {
			t.Fatal("A4 violated: persistent accepted as effort_override")
		}
		pBadFloor := writePolicyFile(t, `
reasoning: {frontier_reasons: [foundational-invariants]}
dispatch:
  effort_floors: {foundational-invariants: persistent}
  roles: {deep-execution: astra}
  tiers: {astra: {backend: codex, model: gpt-6.3-astra, reasoning_effort: persistent}}
`)
		if _, err := LoadConfig(pBadFloor, ""); err == nil {
			t.Fatal("A4 violated: persistent accepted in effort_floors")
		}
		pBadMin := writePolicyFile(t, `
dispatch:
  role_effort_minimums: {deep-execution: persistent}
  roles: {deep-execution: astra}
  tiers: {astra: {backend: codex, model: gpt-6.3-astra, reasoning_effort: persistent}}
`)
		if _, err := LoadConfig(pBadMin, ""); err == nil {
			t.Fatal("A4 violated: persistent accepted in role_effort_minimums")
		}
	})
}

// P2-2: Explicitly forbidden dated model cannot be dispatched via normalized-ID fallback.
func TestP2_2_ForbiddenDatedModelNotDispatchableViaNormalizedFallback(t *testing.T) {
	modelsBlock := `
  models:
    claude-haiku-4-5-20251001: {lab: anthropic, backend: claude, status: forbidden}
    claude-haiku-4-5:          {lab: anthropic, backend: claude, efforts: [medium, high], status: active}
`
	for _, tc := range []struct {
		name, yaml, want string
	}{
		{
			name: "direct-dated-tier",
			yaml: "dispatch:\n" + modelsBlock + `
  roles: {scout: bad-haiku}
  tiers:
    bad-haiku: {backend: claude, model: claude-haiku-4-5-20251001, reasoning_effort: high}
`,
			want: `forbidden model "claude-haiku-4-5-20251001"`,
		},
		{
			name: "decorated-dated-tier",
			yaml: "dispatch:\n" + modelsBlock + `
  roles: {scout: bad-haiku}
  tiers:
    bad-haiku: {backend: claude, model: "anthropic/claude-haiku-4-5-20251001[1m]", reasoning_effort: high}
`,
			want: `forbidden model "claude-haiku-4-5-20251001"`,
		},
		{
			name: "aliased-dated-tier",
			yaml: "dispatch:\n" + modelsBlock + `
  model_aliases: {legacy_haiku: claude-haiku-4-5-20251001}
  roles: {scout: bad-haiku}
  tiers:
    bad-haiku: {backend: claude, model: legacy_haiku, reasoning_effort: high}
`,
			want: `forbidden model "claude-haiku-4-5-20251001"`,
		},
		{
			name: "dated-frontier-model",
			yaml: "reasoning:\n  frontier_models: [claude-haiku-4-5-20251001]\ndispatch:\n" + modelsBlock + `
  roles: {scout: ok-haiku}
  tiers:
    ok-haiku: {backend: claude, model: claude-haiku-4-5, reasoning_effort: high}
`,
			want: `forbidden model "claude-haiku-4-5-20251001"`,
		},
		{
			name: "forbidden-undated-family-beats-active-dated-pin",
			yaml: `dispatch:
  models:
    claude-haiku-4-5-20251001: {lab: anthropic, backend: claude, status: active}
    claude-haiku-4-5:          {lab: anthropic, backend: claude, status: forbidden}
  roles: {scout: bad-haiku}
  tiers:
    bad-haiku: {backend: claude, model: claude-haiku-4-5-20251001, reasoning_effort: high}
`,
			want: `forbidden model "claude-haiku-4-5"`,
		},
		{
			name: "only-dated-forbidden-entry-reports-forbidden-not-undeclared",
			yaml: `dispatch:
  models:
    claude-haiku-4-5-20251001: {lab: anthropic, backend: claude, status: forbidden}
  roles: {scout: bad-haiku}
  tiers:
    bad-haiku: {backend: claude, model: claude-haiku-4-5-20251001, reasoning_effort: high}
`,
			want: `forbidden model "claude-haiku-4-5-20251001"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := writePolicyFile(t, tc.yaml)
			_, err := LoadConfig(p, "")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadConfig err = %v, want substring %q", err, tc.want)
			}
		})
	}

	t.Run("undated-and-other-date-stay-active", func(t *testing.T) {
		p := writePolicyFile(t, "dispatch:\n"+modelsBlock+`
  roles: {scout: ok-undated, routine-execution: ok-other-date}
  tiers:
    ok-undated:    {backend: claude, model: claude-haiku-4-5, reasoning_effort: high}
    ok-other-date: {backend: claude, model: claude-haiku-4-5-20251101, reasoning_effort: high}
`)
		cfg, err := LoadConfig(p, "")
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		r := NewResolver(cfg)
		if d, err := r.ResolveDecision("scout", "", "", DecisionContext{}); err != nil || d.Profile.Model != "claude-haiku-4-5" {
			t.Fatalf("undated failed: %+v, %v", d, err)
		}
		if d, err := r.ResolveDecision("routine-execution", "", "", DecisionContext{}); err != nil || d.Profile.Model != "claude-haiku-4-5-20251101" {
			t.Fatalf("other dated snapshot failed: %+v, %v", d, err)
		}
	})

	t.Run("in-memory-resolve-blocks-forbidden-dated-tier", func(t *testing.T) {
		cfg := &Config{
			Dispatch: DispatchConfig{
				Models: map[string]ModelCatalogEntry{
					"claude-haiku-4-5-20251001": {Lab: LabAnthropic, Backend: "claude", Status: ModelStatusForbidden},
					"claude-haiku-4-5":          {Lab: LabAnthropic, Backend: "claude", Status: ModelStatusActive},
				},
				Roles: map[string]string{"scout": "bad"},
				Tiers: map[string]DispatchProfile{"bad": {Backend: "claude", Model: "claude-haiku-4-5-20251001", ReasoningEffort: "high"}},
			},
		}
		r := NewResolver(cfg)
		if _, err := r.ResolveDecision("scout", "", "", DecisionContext{}); err == nil || !strings.Contains(err.Error(), "forbidden") {
			t.Fatalf("ResolveDecision err = %v, want forbidden error", err)
		}
		if got := r.ResolveDispatchTier("bad"); got != "" {
			t.Fatalf("ResolveDispatchTier = %q, want empty (fail closed)", got)
		}
	})
}

// P2-3: Canonical lab allowlist and family-lab consistency prevent misspelled
// labs (e.g. deepmind, open-ai) from silently disabling cross-lab protection.
func TestP2_3_CatalogLabAllowlistAndFamilyConsistency(t *testing.T) {
	for _, tc := range []struct {
		name, modelsYAML, want string
	}{
		{"misspelled-deepmind", `gemini-4-neon: {lab: deepmind, backend: gemini, status: active}`, `unsupported lab "deepmind"`},
		{"misspelled-open-ai", `gpt-6.3-sol: {lab: open-ai, backend: codex, status: active}`, `unsupported lab "open-ai"`},
		{"arbitrary-lab", `custom-model-1: {lab: acme, backend: custom, status: active}`, `unsupported lab "acme"`},
		{"contradicting-google-family", `gemini-4-neon: {lab: anthropic, backend: gemini, status: active}`, `contradicts built-in family lab "google"`},
		{"contradicting-openai-family", `gpt-6.3-astra: {lab: google, backend: codex, status: active}`, `contradicts built-in family lab "openai"`},
		{"contradicting-anthropic-dated", `claude-opus-5-5-20260101: {lab: openai, backend: claude, status: active}`, `contradicts built-in family lab "anthropic"`},
		{"contradicting-moonshot-family", `kimi-code/k3: {lab: local, backend: kimi, status: active}`, `contradicts built-in family lab "moonshot"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := writePolicyFile(t, "dispatch:\n  models:\n    "+tc.modelsYAML+"\n")
			_, err := LoadConfig(p, "")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadConfig err = %v, want %q", err, tc.want)
			}
		})
	}

	t.Run("canonical-labs-and-case-only-accepted", func(t *testing.T) {
		p := writePolicyFile(t, `
reasoning:
  frontier_models: [gpt-6.3-astra, claude-opus-5-5, gemini-4-neon]
dispatch:
  models:
    gpt-6.3-astra:   {lab: OpenAI, backend: codex, status: active}
    claude-opus-5-5: {lab: Anthropic, backend: claude, status: active}
    gemini-4-neon:   {lab: google, backend: gemini, status: active}
    kimi-code/k3:    {lab: moonshot, backend: kimi, status: active}
    qwen3.6-35b:     {lab: local, backend: localcli, status: active}
  roles: {validation: rev-gemini}
  tiers:
    rev-gemini: {backend: gemini, model: gemini-4-neon, reasoning_effort: high, fallbacks: [rev-opus]}
    rev-opus:   {backend: claude, model: claude-opus-5-5, reasoning_effort: high}
`)
		cfg, err := LoadConfig(p, "")
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		// Google self-review exclusion holds for gemini producer vs gemini seat.
		d, err := NewResolver(cfg).ResolveDecision("validation", "gemini-3-pro", "", DecisionContext{})
		if err != nil {
			t.Fatalf("ResolveDecision: %v", err)
		}
		if d.ProfileRef != "rev-opus" || len(d.Excluded) != 1 || d.Excluded[0].Reason != "producer_lab_conflict" {
			t.Fatalf("expected google self-review exclusion, got %+v", d)
		}
	})
}

// P2-4: min_cli inheritance is strictly scoped to matching backend so a
// claude or main catalog entry never leaks min_cli onto a codex tier.
func TestP2_4_MinCLIInheritanceScopedToMatchingBackend(t *testing.T) {
	p := writePolicyFile(t, `
dispatch:
  models:
    gpt-6.3-sol:   {lab: openai, backend: claude, min_cli: "2.5.0", status: active}
    gpt-6.3-astra: {lab: openai, backend: main, min_cli: "3.0.0", status: active}
    gpt-6.1-sol:   {lab: openai, backend: codex, min_cli: "0.177.1", status: active}
  roles:
    codex-from-claude-entry: t-codex-claude
    codex-from-main-entry:   t-codex-main
    codex-matching-entry:    t-codex-ok
  tiers:
    t-codex-claude: {backend: codex, model: gpt-6.3-sol, reasoning_effort: high}
    t-codex-main:   {backend: codex, model: gpt-6.3-astra, reasoning_effort: high}
    t-codex-ok:     {backend: codex, model: gpt-6.1-sol, reasoning_effort: high}
`)
	cfg, err := LoadConfig(p, "")
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	r := NewResolver(cfg)
	for _, tc := range []struct{ role, want string }{
		{"codex-from-claude-entry", ""},
		{"codex-from-main-entry", ""},
		{"codex-matching-entry", "0.177.1"},
	} {
		t.Run(tc.role, func(t *testing.T) {
			d, err := r.ResolveDecision(tc.role, "", "", DecisionContext{})
			if err != nil {
				t.Fatalf("ResolveDecision(%s): %v", tc.role, err)
			}
			if d.Profile.MinimumCodexVersion != tc.want {
				t.Fatalf("MinimumCodexVersion = %q, want %q", d.Profile.MinimumCodexVersion, tc.want)
			}
		})
	}
}

// P2-5: Subagent defaults, phases, overrides, and complexity overrides enforce
// status: forbidden (direct, dated, and aliased) when dispatch.models is present,
// while preserving undeclared short tier names such as sonnet/haiku/opus/fable.
func TestP2_5_SubagentsEnforceForbiddenModelsAndPreserveShortNames(t *testing.T) {
	catalog := `
dispatch:
  models:
    claude-haiku-4-5:          {lab: anthropic, backend: claude, status: forbidden}
    claude-sonnet-5-5-20260101: {lab: anthropic, backend: claude, status: forbidden}
    claude-sonnet-5-5:         {lab: anthropic, backend: claude, efforts: [medium, high], status: active}
    claude-opus-5-5:           {lab: anthropic, backend: claude, efforts: [medium, high], status: active}
  model_aliases:
    sonnet: claude-sonnet-5-5
    opus: claude-opus-5-5
    legacy_haiku: claude-haiku-4-5
    pinned_bad_sonnet: claude-sonnet-5-5-20260101
`
	rejectCases := []struct {
		name, subagentsYAML, want string
	}{
		{
			name: "explicit-override",
			subagentsYAML: `
subagents:
  defaults: {model: sonnet}
  overrides:
    interflux:review:fd-safety: claude-haiku-4-5
`,
			want: `subagents.overrides["interflux:review:fd-safety"]`,
		},
		{
			name: "aliased-override",
			subagentsYAML: `
subagents:
  defaults: {model: sonnet}
  overrides:
    worker: legacy_haiku
`,
			want: `subagents.overrides["worker"]`,
		},
		{
			name: "dated-forbidden-override",
			subagentsYAML: `
subagents:
  defaults: {model: sonnet}
  overrides:
    worker: claude-sonnet-5-5-20260101
`,
			want: `forbidden model "claude-sonnet-5-5-20260101"`,
		},
		{
			name: "aliased-dated-forbidden-override",
			subagentsYAML: `
subagents:
  defaults: {model: sonnet}
  overrides:
    worker: pinned_bad_sonnet
`,
			want: `forbidden model "claude-sonnet-5-5-20260101"`,
		},
		{
			name: "forbidden-defaults-model",
			subagentsYAML: `
subagents:
  defaults: {model: claude-haiku-4-5}
`,
			want: `subagents.defaults.model`,
		},
		{
			name: "forbidden-defaults-category",
			subagentsYAML: `
subagents:
  defaults:
    model: sonnet
    categories: {research: legacy_haiku}
`,
			want: `subagents.defaults.categories["research"]`,
		},
		{
			name: "forbidden-phase-model",
			subagentsYAML: `
subagents:
  defaults: {model: sonnet}
  phases:
    brainstorm: {model: claude-haiku-4-5}
`,
			want: `subagents.phases["brainstorm"].model`,
		},
		{
			name: "forbidden-phase-category",
			subagentsYAML: `
subagents:
  defaults: {model: sonnet}
  phases:
    executing:
      categories: {review: legacy_haiku}
`,
			want: `subagents.phases["executing"].categories["review"]`,
		},
		{
			name: "forbidden-complexity-override",
			subagentsYAML: `
subagents:
  defaults: {model: sonnet}
complexity:
  mode: enforce
  overrides:
    C1: {subagent_model: claude-haiku-4-5}
`,
			want: `complexity.overrides["C1"].subagent_model`,
		},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			p := writePolicyFile(t, tc.subagentsYAML+catalog)
			_, err := LoadConfig(p, "")
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "forbidden") {
				t.Fatalf("LoadConfig err = %v, want forbidden error mentioning %q", err, tc.want)
			}
		})
	}

	t.Run("undeclared-short-names-keep-working", func(t *testing.T) {
		p := writePolicyFile(t, `
subagents:
  defaults:
    model: sonnet
    categories: {research: haiku, review: sonnet}
  overrides:
    interflux:review:fd-safety: sonnet
    proto: fable
  phases:
    brainstorm:
      model: opus
      categories: {research: haiku, workflow: inherit}
`+catalog)
		cfg, err := LoadConfig(p, "")
		if err != nil {
			t.Fatalf("LoadConfig rejected valid short names: %v", err)
		}
		r := NewResolver(cfg)
		if got := r.ResolveModel(ResolveOpts{Category: "research"}); got != "haiku" {
			t.Fatalf("research = %q, want haiku", got)
		}
		if got := r.ResolveModel(ResolveOpts{Agent: "interflux:review:fd-safety"}); got != "sonnet" {
			t.Fatalf("override = %q, want sonnet", got)
		}
		if got := r.ResolveModel(ResolveOpts{Phase: "brainstorm"}); got != "opus" {
			t.Fatalf("phase = %q, want opus", got)
		}
	})

	t.Run("in-memory-resolve-fails-closed-on-forbidden-overrides", func(t *testing.T) {
		cfg := &Config{
			Subagents: SubagentConfig{
				Defaults: SubagentDefaults{Model: "sonnet"},
				Overrides: map[string]string{
					"direct":  "claude-haiku-4-5",
					"aliased": "legacy_haiku",
					"good":    "sonnet",
				},
			},
			Dispatch: DispatchConfig{
				Models: map[string]ModelCatalogEntry{
					"claude-haiku-4-5":  {Lab: LabAnthropic, Backend: "claude", Status: ModelStatusForbidden},
					"claude-sonnet-5-5": {Lab: LabAnthropic, Backend: "claude", Status: ModelStatusActive},
				},
				ModelAliases: map[string]string{
					"sonnet":       "claude-sonnet-5-5",
					"legacy_haiku": "claude-haiku-4-5",
				},
			},
			Roles: RolesConfig{
				Roles: map[string]RoleEntry{
					"guarded": {MinModel: "sonnet", Agents: []string{"direct"}},
				},
			},
		}
		r := NewResolver(cfg)
		if got := r.ResolveModel(ResolveOpts{Agent: "direct"}); got != "" {
			t.Fatalf("direct forbidden override returned %q, want empty", got)
		}
		if got := r.ResolveModel(ResolveOpts{Agent: "aliased"}); got != "" {
			t.Fatalf("aliased forbidden override returned %q, want empty", got)
		}
		if got := r.ResolveModel(ResolveOpts{Agent: "good"}); got != "sonnet" {
			t.Fatalf("good override returned %q, want sonnet", got)
		}
	})
}

// P3-1..P3-4 regressions: strict ModelCatalogEntry fields, invalid tier CLI
// version validation, lowercase & tier-vs-ladder effort checks, and no floor
// auto-promotion to persistent on gapped ladders.
func TestP3_HardeningRegressions(t *testing.T) {
	t.Run("P3-1-unknown-field-in-catalog-entry-rejected", func(t *testing.T) {
		for _, bad := range []string{
			`gpt-6.3-astra: {lab: openai, backend: codex, min_clii: "0.177.1", status: active}`,
			`gpt-6.3-astra: {lab: openai, backend: codex, effort: [high], status: active}`,
		} {
			p := writePolicyFile(t, "dispatch:\n  models:\n    "+bad+"\n")
			if _, err := LoadConfig(p, ""); err == nil || !strings.Contains(err.Error(), "unknown field") {
				t.Fatalf("LoadConfig(%s) err = %v, want unknown field error", bad, err)
			}
		}
		// Outer Clavain-owned sections still load cleanly alongside dispatch.models.
		p := writePolicyFile(t, `
decision_models: {route: {backend: heuristic, mode: shadow}}
executor_routing: {mode: enforce}
dispatch:
  models:
    gpt-6.3-astra: {lab: openai, backend: codex, efforts: [low, medium, high, xhigh], status: active}
  roles: {planning: astra}
  tiers: {astra: {backend: codex, model: gpt-6.3-astra, reasoning_effort: high}}
`)
		if _, err := LoadConfig(p, ""); err != nil {
			t.Fatalf("outer Clavain keys broke LoadConfig: %v", err)
		}
	})

	t.Run("P3-2-unparsable-tier-minimum-codex-version-rejected", func(t *testing.T) {
		for _, badVer := range []string{"bogus", "v0.99.0"} {
			p := writePolicyFile(t, `
dispatch:
  models:
    gpt-6.3-astra: {lab: openai, backend: codex, min_cli: "0.177.1", status: active}
  roles: {planning: astra}
  tiers:
    astra: {backend: codex, model: gpt-6.3-astra, reasoning_effort: high, minimum_codex_version: `+badVer+`}
`)
			if _, err := LoadConfig(p, ""); err == nil || !strings.Contains(err.Error(), "invalid minimum_codex_version") {
				t.Fatalf("badVer=%q err = %v, want invalid minimum_codex_version", badVer, err)
			}
		}
		if got := stricterCLIVersion("bogus", "0.177.1"); got != "0.177.1" {
			t.Fatalf("stricterCLIVersion(bogus, 0.177.1) = %q, want 0.177.1", got)
		}
	})

	t.Run("P3-3-mixed-case-effort-and-unfloored-tier-effort-checked", func(t *testing.T) {
		pCase := writePolicyFile(t, `
dispatch:
  models:
    gpt-6.3-astra: {lab: openai, backend: codex, efforts: [High, high], status: active}
`)
		if _, err := LoadConfig(pCase, ""); err == nil || !strings.Contains(err.Error(), "must be lowercase") {
			t.Fatalf("mixed case efforts err = %v, want must be lowercase", err)
		}

		pMissing := writePolicyFile(t, `
dispatch:
  models:
    gpt-6.3-sol: {lab: openai, backend: codex, efforts: [low, medium, high, xhigh], status: active}
  roles: {deep-execution: sol}
  tiers:
    sol: {backend: codex, model: gpt-6.3-sol, reasoning_effort: persistent}
`)
		if _, err := LoadConfig(pMissing, ""); err == nil || !strings.Contains(err.Error(), "not in dispatch.models") {
			t.Fatalf("unfloored out-of-ladder tier err = %v, want ladder membership error", err)
		}
	})

	t.Run("P3-4-gapped-ladder-never-auto-raises-to-persistent", func(t *testing.T) {
		p := writePolicyFile(t, `
reasoning:
  frontier_reasons: [foundational-invariants]
dispatch:
  models:
    gpt-6.4-astra: {lab: openai, backend: codex, efforts: [low, persistent], status: active}
  effort_floors: {foundational-invariants: high}
  roles:
    low-seat: astra-low
    pers-seat: astra-pers
  tiers:
    astra-low:  {backend: codex, model: gpt-6.4-astra, reasoning_effort: low}
    astra-pers: {backend: codex, model: gpt-6.4-astra, reasoning_effort: persistent}
`)
		cfg, err := LoadConfig(p, "")
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		r := NewResolver(cfg)
		// low seat MUST NOT be auto-raised to persistent by a high floor.
		dLow, err := r.ResolveDecision("low-seat", "", "", effortContext("foundational-invariants"))
		if err == nil {
			t.Fatalf("gapped ladder auto-raised low seat to %q", dLow.Profile.ReasoningEffort)
		}
		if !slices.ContainsFunc(dLow.Excluded, func(e ExcludedDispatchCandidate) bool {
			return e.ProfileRef == "astra-low" && e.Reason == "unsupported_adapter"
		}) {
			t.Fatalf("expected unsupported_adapter exclusion, got %+v", dLow.Excluded)
		}
		// Seat already configured at persistent still satisfies the high floor.
		dPers, err := r.ResolveDecision("pers-seat", "", "", effortContext("foundational-invariants"))
		if err != nil || dPers.Profile.ReasoningEffort != "persistent" || len(dPers.EffortFloorsApplied) != 0 {
			t.Fatalf("persistent seat on gapped ladder failed: %+v, err=%v", dPers, err)
		}
	})
}
