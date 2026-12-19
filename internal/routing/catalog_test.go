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
  frontier_models: [openai_frontier, claude-fable-5-2, acme_frontier]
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
    acme-frontier-1:
      lab: acme
      backend: acmecli
      efforts: [low, medium, high, xhigh]
      status: active
    gpt-6.2-astra:
      lab: openai
      backend: codex
      status: forbidden
  model_aliases:
    openai_frontier: gpt-6.4-astra
    acme_frontier: acme-frontier-1
  effort_floors:
    foundational-invariants: high
  cross_lab_first: [plan-review]
  roles:
    frontier-planning: plan-astra
    one-shot-author: one-shot-fable
    plan-review: review-acme
  tiers:
    plan-astra:
      backend: codex
      model: openai_frontier
      reasoning_effort: medium
      service_tier: standard
      fallbacks: [plan-acme]
    plan-acme:
      backend: acmecli
      model: acme_frontier
      reasoning_effort: low
      service_tier: standard
    one-shot-fable:
      backend: claude
      model: claude-fable-5-2
      reasoning_effort: medium
      service_tier: standard
    review-acme:
      backend: acmecli
      model: acme_frontier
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
		if len(d.FallbackChain) != 1 || d.FallbackChain[0].Profile.Model != "acme-frontier-1" || d.FallbackChain[0].Profile.ReasoningEffort != "high" {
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

	t.Run("custom-lab-cross-lab-independence", func(t *testing.T) {
		// Producer is acme-frontier-1 (lab: acme); review-acme is excluded by
		// producer_model_conflict and plan-astra (lab: openai) is selected.
		d, err := r.ResolveDecision("plan-review", "acme-frontier-1", "", effortContext("foundational-invariants"))
		if err != nil {
			t.Fatalf("ResolveDecision: %v", err)
		}
		if d.ProfileRef != "plan-astra" || d.Profile.Model != "gpt-6.4-astra" {
			t.Fatalf("decision = %+v", d)
		}
		// Producer is gpt-6.4-astra (lab: openai); review-acme (lab: acme) is another frontier lab!
		d2, err := r.ResolveDecision("plan-review", "gpt-6.4-astra", "", effortContext("foundational-invariants"))
		if err != nil {
			t.Fatalf("ResolveDecision: %v", err)
		}
		if d2.ProfileRef != "review-acme" || d2.Profile.Model != "acme-frontier-1" || d2.Profile.ReasoningEffort != "high" {
			t.Fatalf("decision = %+v", d2)
		}
	})

	t.Run("forbidden-model-still-valid-as-external-producer-identity", func(t *testing.T) {
		// Reviewing work produced by a forbidden legacy model must still work!
		d, err := r.ResolveDecision("plan-review", "gpt-6.2-astra", "", effortContext("foundational-invariants"))
		if err != nil {
			t.Fatalf("ResolveDecision for forbidden producer: %v", err)
		}
		if d.ProducerModel != "gpt-6.2-astra" || d.ProfileRef != "review-acme" {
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
