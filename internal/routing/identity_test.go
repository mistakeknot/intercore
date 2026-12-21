package routing

import (
	"slices"
	"testing"
)

func identityConfig() *Config {
	return &Config{Dispatch: DispatchConfig{
		ModelAliases: map[string]string{"fable": "claude-fable-5-1", "gpt-6": "gpt-6-sol"},
		Roles:        map[string]string{"validation": "fable"},
		Tiers: map[string]DispatchProfile{
			"fable": {Backend: "claude", Model: "fable", Fallbacks: []string{"sol", "astra"}},
			"sol":   {Backend: "codex", Model: "gpt-6-sol"},
			"astra": {Backend: "codex", Model: "gpt-6-astra"},
		},
	}}
}

func TestValidatorExcludesCanonicalProducerAndPreservesEvidence(t *testing.T) {
	r := NewResolver(identityConfig())
	for _, producer := range []string{"fable", "claude-fable-5-1", "anthropic/claude-fable-5-1[1m]", "claude:claude-fable-5-1-20260901"} {
		t.Run(producer, func(t *testing.T) {
			got, err := r.ResolveDispatchRoleForProducer("validation", producer)
			if err != nil {
				t.Fatal(err)
			}
			if got.Profile.Model != "gpt-6-sol" || got.ProducerModel != "claude-fable-5-1" {
				t.Fatalf("wrong separation: %#v", got)
			}
			if len(got.Excluded) != 1 || got.Excluded[0].Reason != "producer_model_conflict" || got.Excluded[0].Profile.Model != "claude-fable-5-1" {
				t.Fatalf("lost exclusion evidence: %#v", got.Excluded)
			}
			if got.ValidatorRelationship != "different-lab" || got.FallbackReason != "producer_model_conflict" || len(got.FallbackChain) != 1 {
				t.Fatalf("lost routing evidence: %#v", got)
			}
		})
	}
}

func TestValidatorFiltersMatchingFallbacksAndPinsAliases(t *testing.T) {
	got, err := NewResolver(identityConfig()).ResolveDispatchRoleForProducer("validation", "openai:gpt-6-20260901")
	if err != nil {
		t.Fatal(err)
	}
	if got.Profile.Model != "claude-fable-5-1" || len(got.FallbackChain) != 0 || len(got.Excluded) != 2 {
		t.Fatalf("unsafe chain: %#v", got)
	}
}

func TestValidatorFailsClosedWithoutKnownProducerOrDistinctModel(t *testing.T) {
	for _, producer := range []string{"", "unknown-alias"} {
		if _, err := NewResolver(identityConfig()).ResolveDispatchRoleForProducer("validation", producer); err == nil {
			t.Fatalf("accepted ambiguous producer %q", producer)
		}
	}
	cfg := identityConfig()
	cfg.Dispatch.Tiers["fable"] = DispatchProfile{Model: "fable", Backend: "claude"}
	if _, err := NewResolver(cfg).ResolveDispatchRoleForProducer("validation", "fable"); err == nil {
		t.Fatal("accepted same-model validator")
	}
	cfg.Dispatch.ModelAliases["fable"] = "fable"
	if _, err := NewResolver(cfg).ResolveDispatchRoleForProducer("validation", "gpt-6-astra"); err == nil {
		t.Fatal("accepted cyclic alias")
	}
}

func crossLabConfig() *Config {
	return &Config{
		Reasoning: ReasoningPolicy{FrontierModels: []string{"gpt-6-astra", "claude-fable-5-1", "claude-opus-5"}},
		Dispatch: DispatchConfig{
			ModelAliases:  map[string]string{"opus": "claude-opus-5"},
			Roles:         map[string]string{"validation": "opus", "plan-review": "opus"},
			CrossLabFirst: []string{"validation"},
			Tiers: map[string]DispatchProfile{
				"opus":   {Backend: "claude", Model: "opus", ReasoningEffort: "high", Fallbacks: []string{"sonnet", "sol", "kimi"}},
				"sonnet": {Backend: "claude", Model: "claude-sonnet-5", ReasoningEffort: "high"},
				"sol":    {Backend: "codex", Model: "gpt-6-sol", ReasoningEffort: "high"},
				"kimi":   {Backend: "kimi", Model: "kimi-code/k3", ReasoningEffort: "high"},
			},
		},
	}
}

// candidateByRef finds a profile among the selected seat and its fallbacks.
func candidateByRef(got ResolvedDispatch, ref string) (DispatchCandidate, bool) {
	all := append([]DispatchCandidate{{ProfileRef: got.ProfileRef, Profile: got.Profile}}, got.FallbackChain...)
	for _, c := range all {
		if c.ProfileRef == ref {
			return c, true
		}
	}
	return DispatchCandidate{}, false
}

func refsOf(got ResolvedDispatch) []string {
	out := []string{got.ProfileRef}
	for _, c := range got.FallbackChain {
		out = append(out, c.ProfileRef)
	}
	return out
}

func TestCrossLabFirstPrefersAnotherFrontierLabForClaudeWork(t *testing.T) {
	got, err := NewResolver(crossLabConfig()).ResolveDispatchRoleForProducer("validation", "claude-fable-5-1")
	if err != nil {
		t.Fatal(err)
	}
	// Both Claude seats are gone: they are the producer's lab.
	if want := []string{"sol", "kimi"}; !slices.Equal(refsOf(got), want) {
		t.Fatalf("order %v, want %v", refsOf(got), want)
	}
	if got.CrossLabReorder != nil || got.FallbackReason != "producer_lab_conflict" {
		t.Fatalf("reorder %#v, reason %q", got.CrossLabReorder, got.FallbackReason)
	}
}

func TestCrossLabFirstReasonYieldsToProducerConflict(t *testing.T) {
	// Opus is the producer here, so it is excluded outright (producer_model_conflict)
	// before the reorder ever runs. The reorder still promotes Sol ahead of
	// Kimi, but the more important producer-conflict reason must survive.
	cfg := crossLabConfig()
	opus := cfg.Dispatch.Tiers["opus"]
	opus.Fallbacks = []string{"sonnet", "kimi", "sol"}
	cfg.Dispatch.Tiers["opus"] = opus
	got, err := NewResolver(cfg).ResolveDispatchRoleForProducer("validation", "claude-opus-5")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"sol", "kimi"}; !slices.Equal(refsOf(got), want) {
		t.Fatalf("order %v, want %v", refsOf(got), want)
	}
	if got.CrossLabReorder == nil {
		t.Fatalf("expected a recorded reorder")
	}
	if got.FallbackReason != "producer_model_conflict" {
		t.Fatalf("producer conflict reason was clobbered: %q", got.FallbackReason)
	}
}

func TestCrossLabFirstKeepsPolicyOrderForOtherLabWork(t *testing.T) {
	got, err := NewResolver(crossLabConfig()).ResolveDispatchRoleForProducer("validation", "gpt-6-astra")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"opus", "sonnet", "kimi"}; !slices.Equal(refsOf(got), want) || got.CrossLabReorder != nil {
		t.Fatalf("order %v reorder %#v", refsOf(got), got.CrossLabReorder)
	}
	if got.FallbackReason != "" {
		t.Fatalf("no reorder happened, FallbackReason should stay untouched: %q", got.FallbackReason)
	}
}

func TestCrossLabFirstStillExcludesTheProducer(t *testing.T) {
	got, err := NewResolver(crossLabConfig()).ResolveDispatchRoleForProducer("validation", "gpt-6-sol")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"opus", "sonnet", "kimi"}; !slices.Equal(refsOf(got), want) {
		t.Fatalf("order %v, want %v", refsOf(got), want)
	}
}

func TestCrossLabFirstAppliesOnlyToListedRoles(t *testing.T) {
	cfg := crossLabConfig()
	opus := cfg.Dispatch.Tiers["opus"]
	opus.Fallbacks = []string{"sonnet", "kimi", "sol"}
	cfg.Dispatch.Tiers["opus"] = opus
	got, err := NewResolver(cfg).ResolveDispatchRoleForProducer("plan-review", "claude-fable-5-1")
	if err != nil {
		t.Fatal(err)
	}
	// Exclusion covers every review role; only the reorder needs listing.
	if want := []string{"kimi", "sol"}; !slices.Equal(refsOf(got), want) || got.CrossLabReorder != nil {
		t.Fatalf("unlisted role reordered: %v", refsOf(got))
	}
}

// With every other lab out, Claude work waits. It never gets a Claude reviewer.
func TestReviewHoldsWhenOnlyTheProducersLabIsAvailable(t *testing.T) {
	c := DecisionContext{AvailableModels: []string{"claude-opus-5", "claude-sonnet-5", "claude-fable-5-1"}}
	for _, producer := range []string{"claude-fable-5-1", "claude-opus-5", "claude-sonnet-5"} {
		if got, err := NewResolver(crossLabConfig()).ResolveDecision("validation", producer, "", c); err == nil {
			t.Errorf("%s work got reviewer %#v", producer, got.Profile)
		}
	}
}

func TestCrossLabFirstReorderCanLeaveThePrimaryUnchanged(t *testing.T) {
	cfg := crossLabConfig()
	// Give Sol frontier-lab company from a third lab (Moonshot/Kimi), put Sol
	// first in policy order, and seat a Gemini model from a non-frontier lab
	// between them. The reorder still promotes Kimi ahead of Gemini (a real
	// order change, recorded below), but since Sol was already first, the
	// primary never moves and FallbackReason must stay untouched.
	cfg.Reasoning.FrontierModels = append(cfg.Reasoning.FrontierModels, "kimi-code/k3")
	cfg.Dispatch.Roles["validation"] = "sol"
	cfg.Dispatch.Tiers["sol"] = DispatchProfile{Backend: "codex", Model: "gpt-6-sol", ReasoningEffort: "high", Fallbacks: []string{"sonnet", "flash", "kimi"}}
	cfg.Dispatch.Tiers["flash"] = DispatchProfile{Backend: "gemini", Model: "gemini-4-flash", ReasoningEffort: "high"}

	got, err := NewResolver(cfg).ResolveDispatchRoleForProducer("validation", "claude-fable-5-1")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"sol", "kimi", "flash"}; !slices.Equal(refsOf(got), want) {
		t.Fatalf("order %v, want %v", refsOf(got), want)
	}
	if got.CrossLabReorder == nil || !slices.Equal(got.CrossLabReorder.From, []string{"sol", "flash", "kimi"}) {
		t.Fatalf("reorder not recorded: %#v", got.CrossLabReorder)
	}
	if got.FallbackReason != "" {
		t.Fatalf("primary (sol) did not move; FallbackReason should stay empty, got %q", got.FallbackReason)
	}
}

// TestModelLabRecognizesEveryCanonicalIdentityPrefix guards the invariant
// validateFrontierModels' modelLab(id)=="" branch depends on: today every
// identity CanonicalModelIdentity can return is also one modelLab recognizes,
// making that branch defensive-only. If either prefix list changes without
// the other, this fails instead of silently reopening the gap.
func TestModelLabRecognizesEveryCanonicalIdentityPrefix(t *testing.T) {
	for _, id := range []string{"gpt-6-astra", "claude-opus-5-5", "kimi-code/k3", "kimi/k3", "gemini-4-neon"} {
		if modelLab(id) == "" {
			t.Errorf("modelLab(%q) = \"\", want a recognized lab", id)
		}
	}
}

// Reviewer independence keys on the lab, so a gpt-6.1 seat must stay openai.
func TestModelLabGPT61IsOpenAI(t *testing.T) {
	for _, id := range []string{"gpt-6-sol", "gpt-6.1-sol", "gpt-6.2-sol", "gpt-6.2-astra"} {
		if got := modelLab(id); got != "openai" {
			t.Fatalf("modelLab(%q) = %q, want openai", id, got)
		}
	}
}

// A Gemini-family producer (the Neon seat) is a known identity under its
// first-party ID, with the snapshot and context handling every family gets,
// and belongs to the google lab so reviewer independence can be judged. Other
// spellings (a google/ wrapper, a bare gemini) fail closed.
func TestGeminiProducerIdentityIsKnownAndGoogle(t *testing.T) {
	r := NewResolver(crossLabConfig())
	for _, producer := range []string{"gemini-4-neon", "gemini-4-neon[1m]", "gemini-4-neon-20261101", "gemini-4-neon-2026-11-01"} {
		id, err := r.CanonicalModelIdentity(producer)
		if err != nil || id != "gemini-4-neon" || modelLab(id) != "google" {
			t.Fatalf("producer %q: got %q lab %q err %v", producer, id, modelLab(id), err)
		}
	}
	for _, producer := range []string{"gemini", "google/gemini-4-neon", "google:gemini-4-neon"} {
		if _, err := r.CanonicalModelIdentity(producer); err == nil {
			t.Fatalf("accepted %q, which is not a first-party Gemini ID", producer)
		}
	}
}

// Neon-written code gets a reviewer from another lab, never a Google seat, and
// a same-model Gemini seat is excluded like any other producer conflict.
func TestValidatorForGeminiProducerAvoidsGoogleSeats(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.CrossLabFirst = []string{"validation"}
	cfg.Dispatch.Tiers["opus"] = DispatchProfile{Backend: "claude", Model: "opus", ReasoningEffort: "high", Fallbacks: []string{"neon", "sol"}}
	cfg.Dispatch.Tiers["neon"] = DispatchProfile{Backend: "acp", Model: "gemini-4-neon", ReasoningEffort: "high"}
	got, err := NewResolver(cfg).ResolveDispatchRoleForProducer("validation", "gemini-4-neon")
	if err != nil {
		t.Fatal(err)
	}
	if got.ProducerModel != "gemini-4-neon" || got.ValidatorRelationship != "different-lab" {
		t.Fatalf("wrong producer evidence: %#v", got)
	}
	for _, ref := range refsOf(got) {
		if ref == "neon" {
			t.Fatalf("Neon seat stayed eligible for Neon's own work: %v", refsOf(got))
		}
	}
	if len(got.Excluded) != 1 || got.Excluded[0].ProfileRef != "neon" || got.Excluded[0].Reason != "producer_model_conflict" {
		t.Fatalf("lost exclusion evidence: %#v", got.Excluded)
	}
}

// The google wrapper is stripped only around a Gemini identity. Elsewhere it
// must keep failing closed, as it did before Gemini was recognised.
func TestGoogleWrapperDoesNotLaunderOtherLabIdentities(t *testing.T) {
	r := NewResolver(crossLabConfig())
	for _, model := range []string{"google/gpt-6-sol", "google:claude-opus-5", "google/kimi/k3"} {
		if id, err := r.CanonicalModelIdentity(model); err == nil {
			t.Fatalf("%q was accepted as %q; the google wrapper must not apply to non-Gemini identities", model, id)
		}
	}
}

// A Gemini producer is reviewed by no Google seat at all, not just its own
// model: every Google seat is excluded with the lab-conflict reason, other labs
// keep their order. This fails if the lab check is removed (the distinct seat
// would stay in the chain) or widened to other labs (Claude work would lose
// its Claude seats).
func TestGeminiProducerExcludesEveryGoogleSeat(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Reasoning.FrontierModels = append(cfg.Reasoning.FrontierModels, "gemini-4-ultra")
	cfg.Dispatch.Tiers["opus"] = DispatchProfile{Backend: "claude", Model: "opus", ReasoningEffort: "high", Fallbacks: []string{"flash", "sol"}}
	cfg.Dispatch.Tiers["flash"] = DispatchProfile{Backend: "acp", Model: "gemini-4-flash", ReasoningEffort: "high"}
	got, err := NewResolver(cfg).ResolveDispatchRoleForProducer("validation", "gemini-4-neon")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"opus", "sol"}
	if refs := refsOf(got); !slices.Equal(refs, want) {
		t.Fatalf("order %v, want %v (no Google seat may review Gemini work)", refs, want)
	}
	if len(got.Excluded) != 1 || got.Excluded[0].ProfileRef != "flash" || got.Excluded[0].Reason != "producer_lab_conflict" {
		t.Fatalf("lost exclusion evidence: %#v", got.Excluded)
	}
	// Claude work still keeps its Claude seats and may use a Google seat.
	got, err = NewResolver(cfg).ResolveDispatchRoleForProducer("validation", "claude-opus-5")
	if err != nil || len(got.Excluded) != 1 || got.Excluded[0].Reason != "producer_model_conflict" || !slices.Contains(refsOf(got), "flash") {
		t.Fatalf("lab rule leaked to another lab: %#v err %v", got.Excluded, err)
	}
}

func TestGeminiProducerWithOnlyGoogleSeatsFailsClosed(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.Tiers["opus"] = DispatchProfile{Backend: "acp", Model: "gemini-4-flash", ReasoningEffort: "high"}
	if _, err := NewResolver(cfg).ResolveDispatchRoleForProducer("validation", "gemini-4-neon"); err == nil {
		t.Fatal("a Gemini producer was given a Google reviewer")
	}
}

// A Gemini producer drops every Google seat and keeps the other labs in policy
// order; a Claude producer keeps the Google seat, behind the frontier seat of
// another lab.
func TestGeminiProducerKeepsDistinctGeminiSeatBehindOtherLab(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.Tiers["opus"] = DispatchProfile{Backend: "claude", Model: "opus", ReasoningEffort: "high", Fallbacks: []string{"flash", "sol"}}
	cfg.Dispatch.Tiers["flash"] = DispatchProfile{Backend: "acp", Model: "gemini-4-flash", ReasoningEffort: "high"}
	got, err := NewResolver(cfg).ResolveDispatchRoleForProducer("validation", "gemini-4-neon")
	if err != nil {
		t.Fatal(err)
	}
	if refs := refsOf(got); !slices.Equal(refs, []string{"opus", "sol"}) {
		t.Fatalf("Gemini producer order %v, want [opus sol]", refs)
	}
	got, err = NewResolver(cfg).ResolveDispatchRoleForProducer("validation", "claude-opus-5")
	if err != nil {
		t.Fatal(err)
	}
	if refs := refsOf(got); !slices.Equal(refs, []string{"sol", "flash"}) {
		t.Fatalf("Claude producer order %v, want [sol flash]: the other lab's frontier seat first, the Google seat kept", refs)
	}
}

// Two plain keys that spell one date differently are distinct names, as they
// were before date folding: a chain through both is followed, not called cyclic.
func TestPlainAliasChainAcrossDateSpellingsStillResolves(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.ModelAliases["gpt-6-sol-20261101"] = "gpt-6-sol-2026-11-01"
	cfg.Dispatch.ModelAliases["gpt-6-sol-2026-11-01"] = "gpt-6-astra"
	for _, in := range []string{"gpt-6-sol-20261101", "gpt-6-sol-2026-11-01"} {
		id, err := NewResolver(cfg).CanonicalModelIdentity(in)
		if err != nil || id != "gpt-6-astra" {
			t.Fatalf("%q: got %q err %v, want gpt-6-astra", in, id, err)
		}
	}
	// A real cycle is still one.
	cfg.Dispatch.ModelAliases["gpt-6-sol-2026-11-01"] = "gpt-6-sol-20261101"
	if id, err := NewResolver(cfg).CanonicalModelIdentity("gpt-6-sol-20261101"); err == nil {
		t.Fatalf("cyclic chain resolved to %q", id)
	}
}

// A pin written as one date format pointing at the same snapshot in the other
// format is a legacy setting the base accepted; it must not become a cycle.
func TestSnapshotPinToItsOwnOtherDateSpellingResolves(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.ModelAliases["gpt-6-sol-20261101"] = "gpt-6-sol-2026-11-01"
	r := NewResolver(cfg)
	for _, in := range []string{"gpt-6-sol-20261101", "gpt-6-sol-2026-11-01", "openai/gpt-6-sol-2026-11-01"} {
		if id, err := r.CanonicalModelIdentity(in); err != nil || id != "gpt-6-sol" {
			t.Fatalf("%q: got %q err %v, want gpt-6-sol", in, id, err)
		}
	}
	cfg.Dispatch.Tiers["sol"] = DispatchProfile{Backend: "codex", Model: "gpt-6-sol-20261101", ReasoningEffort: "high"}
	got, err := NewResolver(cfg).ResolveDispatchRoleForProducer("validation", "claude-opus-5")
	if err != nil {
		t.Fatal(err)
	}
	c, ok := candidateByRef(got, "sol")
	if !ok || c.Profile.Model != "gpt-6-sol-2026-11-01" || c.Profile.ModelIdentity != "gpt-6-sol" {
		t.Fatalf("pinned profile: %#v ok=%v", c.Profile, ok)
	}
	// A real self-cycle is still a cycle.
	cfg.Dispatch.ModelAliases["gpt-6-sol-20261101"] = "gpt-6-sol-20261101"
	if id, err := NewResolver(cfg).CanonicalModelIdentity("gpt-6-sol-20261101"); err == nil {
		t.Fatalf("self-alias resolved to %q", id)
	}
}

// Repeated wrappers are not a real spelling and fail closed.
func TestRepeatedGoogleWrapperFailsClosed(t *testing.T) {
	r := NewResolver(crossLabConfig())
	for _, in := range []string{"google/google/gemini-4-neon", "google:google/gemini-4-neon"} {
		if id, err := r.CanonicalModelIdentity(in); err == nil {
			t.Fatalf("%q accepted as %q", in, id)
		}
	}
}

// A pin to a dated version of the same model keeps working for every lab, and
// Gemini gets it like the others.
func TestSnapshotPinAliasStillResolvesToItsDatedTarget(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.ModelAliases["gpt-6-sol"] = "gpt-6-sol-20261101"
	cfg.Dispatch.ModelAliases["gemini-4-neon"] = "gemini-4-neon-20261101"
	for in, want := range map[string]string{
		"gpt-6-sol":              "gpt-6-sol-20261101",
		"gpt-6-sol-20261101":     "gpt-6-sol-20261101",
		"gemini-4-neon":          "gemini-4-neon-20261101",
		"gemini-4-neon-20261101": "gemini-4-neon-20261101",
	} {
		id, err := NewResolver(cfg).CanonicalModelIdentity(in)
		if err != nil || id != want {
			t.Fatalf("%q: got %q err %v, want %q", in, id, err, want)
		}
	}
}

// A dated profile whose undated name is aliased to another model is dispatched
// as that model, so the model sent the work is the model judged. Before, the
// dated name went to its own backend while the alias target set its lab, for
// every lab.
func TestDatedProfileWithAliasedUndatedNameDispatchesTheAliasTarget(t *testing.T) {
	for _, tc := range []struct{ name, model, alias, producer, wantModel string }{
		{"gpt to claude", "gpt-6-sol-20261101", "gpt-6-sol", "kimi-code/k3", "claude-opus-5"},
		{"gemini to claude", "gemini-4-flash-2026-11-01", "gemini-4-flash", "gemini-4-neon", "claude-opus-5"},
		{"dashed gemini date to claude", "gemini-4-flash-20261101", "gemini-4-flash", "gemini-4-neon", "claude-opus-5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := crossLabConfig()
			cfg.Dispatch.ModelAliases[tc.alias] = "claude-opus-5"
			cfg.Dispatch.Tiers["sol"] = DispatchProfile{Backend: "codex", Model: tc.model, ReasoningEffort: "high"}
			got, err := NewResolver(cfg).ResolveDispatchRoleForProducer("validation", tc.producer)
			if err != nil {
				t.Fatal(err)
			}
			c, ok := candidateByRef(got, "sol")
			if tc.producer == "kimi-code/k3" && !ok {
				t.Fatalf("sol seat missing: %#v", got)
			}
			if ok && (c.Profile.Model != tc.wantModel || c.Profile.ModelIdentity != tc.wantModel) {
				t.Fatalf("dispatches %q but judged %q, want both %q", c.Profile.Model, c.Profile.ModelIdentity, tc.wantModel)
			}
		})
	}
}

// A dated Gemini seat is a Google seat even when an alias on its undated name
// points at another Gemini model: it is excluded for a Gemini producer.
func TestDatedGeminiSeatAliasedToAnotherGeminiStaysExcluded(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.ModelAliases["gemini-4-flash"] = "gemini-4-pro"
	cfg.Dispatch.Tiers["sol"] = DispatchProfile{Backend: "gemini", Model: "gemini-4-flash-2026-11-01", ReasoningEffort: "high"}
	got, err := NewResolver(cfg).ResolveDispatchRoleForProducer("validation", "gemini-4-neon")
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := candidateByRef(got, "sol"); ok {
		t.Fatalf("Google seat stayed eligible: %#v", c)
	}
	found := false
	for _, e := range got.Excluded {
		if e.ProfileRef == "sol" && e.Reason == "producer_lab_conflict" && e.Profile.Model == "gemini-4-pro" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing lab-conflict exclusion: %#v", got.Excluded)
	}
}

// Dated Gemini names are accepted the way dated GPT and Claude names are.
func TestDatedGeminiNamesAreAcceptedLikeOtherFamilies(t *testing.T) {
	r := NewResolver(crossLabConfig())
	for in, want := range map[string]string{
		"gemini-4-neon-20261101":      "gemini-4-neon",
		"gemini-4-neon-2026-11-01":    "gemini-4-neon",
		"gpt-6-sol-20261101":          "gpt-6-sol",
		"claude-fable-5-1-2026-09-01": "claude-fable-5-1",
	} {
		if id, err := r.CanonicalModelIdentity(in); err != nil || id != want {
			t.Fatalf("%q: got %q err %v, want %q", in, id, err, want)
		}
	}
}

// Opus, Sonnet and Fable of every version are one lab. None may review another's
// work, and a role with no other lab left is refused.
func TestReviewRolesExcludeTheProducersWholeLab(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.Tiers["opus"] = DispatchProfile{Backend: "claude", Model: "claude-opus-5-5", ReasoningEffort: "high", Fallbacks: []string{"sonnet", "sol", "astra"}}
	cfg.Dispatch.Tiers["sonnet"] = DispatchProfile{Backend: "claude", Model: "claude-sonnet-5-5", ReasoningEffort: "high"}
	cfg.Dispatch.Tiers["sol"] = DispatchProfile{Backend: "codex", Model: "gpt-6.1-sol", ReasoningEffort: "high"}
	cfg.Dispatch.Tiers["astra"] = DispatchProfile{Backend: "codex", Model: "gpt-6.3-astra", ReasoningEffort: "high"}
	for _, role := range []string{"validation", "cross-lab-review", "plan-review"} {
		cfg.Dispatch.Roles[role] = "opus"
		for producer, want := range map[string][]string{
			"claude-opus-5-6": {"sol", "astra"}, "claude-opus-5-5": {"sol", "astra"},
			"claude-sonnet-5-6": {"sol", "astra"}, "claude-sonnet-5-5": {"sol", "astra"},
			"claude-fable-5-2": {"sol", "astra"}, "anthropic/claude-opus-5-6[1m]": {"sol", "astra"},
			"gpt-6.3-astra": {"opus", "sonnet"}, "gpt-6.1-sol": {"opus", "sonnet"},
		} {
			got, err := NewResolver(cfg).ResolveDispatchRoleForProducer(role, producer)
			if err != nil {
				t.Fatalf("%s for %s: %v", role, producer, err)
			}
			if refs := refsOf(got); !slices.Equal(refs, want) {
				t.Errorf("%s for %s: seats %v, want %v", role, producer, refs, want)
			}
			if len(got.Excluded) != 2 || got.ValidatorRelationship != "different-lab" {
				t.Errorf("%s for %s: lost exclusion evidence: %#v", role, producer, got)
			}
		}
	}
	cfg.Dispatch.Tiers["opus"] = DispatchProfile{Backend: "claude", Model: "claude-opus-5-5", ReasoningEffort: "high", Fallbacks: []string{"sonnet"}}
	for _, producer := range []string{"claude-opus-5-6", "claude-sonnet-5-6", "claude-fable-5-2"} {
		if got, err := NewResolver(cfg).ResolveDispatchRoleForProducer("plan-review", producer); err == nil {
			t.Errorf("%s work was given Claude reviewer %#v", producer, got.Profile)
		}
	}
}

// An identity that does not name a whole model is not evidence of independence.
func TestMalformedProducerIdentityIsRefused(t *testing.T) {
	for _, producer := range []string{
		"claude-", "claude", "claude-opus", "claude-opus-", "claude-opus-5-6-", "claude-5-6", "claude-opus-5-6 x",
		"claude-opus-5-6;gpt-6.1-sol", "claude-opus-5-6[2m]", "gpt-", "gpt-sol", "gpt-6.1-", "kimi-", "kimi/", "gemini-", "gemini-neon", " ", "-",
	} {
		if got, err := NewResolver(crossLabConfig()).ResolveDispatchRoleForProducer("validation", producer); err == nil {
			t.Errorf("producer %q was accepted: %#v", producer, got.Profile)
		}
	}
}
