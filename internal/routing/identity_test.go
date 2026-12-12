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
			if got.ValidatorRelationship != "different-model" || got.FallbackReason != "producer_model_conflict" || len(got.FallbackChain) != 1 {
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
	if got.Profile.Model != "claude-fable-5-1" || len(got.FallbackChain) != 1 || got.FallbackChain[0].Profile.Model != "gpt-6-astra" {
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
	// Opus before Sonnet is kept; Kimi is not a frontier lab and keeps its place.
	if want := []string{"sol", "opus", "sonnet", "kimi"}; !slices.Equal(refsOf(got), want) {
		t.Fatalf("order %v, want %v", refsOf(got), want)
	}
	if got.CrossLabReorder == nil || !slices.Equal(got.CrossLabReorder.From, []string{"opus", "sonnet", "sol", "kimi"}) {
		t.Fatalf("reorder not recorded: %#v", got.CrossLabReorder)
	}
	if got.FallbackReason != "cross_lab_reorder" {
		t.Fatalf("reorder changed the primary but FallbackReason = %q", got.FallbackReason)
	}
}

func TestCrossLabFirstReasonYieldsToProducerConflict(t *testing.T) {
	// Opus is the producer here, so it is excluded outright (producer_model_conflict)
	// before the reorder ever runs. The reorder still promotes Sol ahead of
	// Sonnet, but the more important producer-conflict reason must survive.
	got, err := NewResolver(crossLabConfig()).ResolveDispatchRoleForProducer("validation", "claude-opus-5")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"sol", "sonnet", "kimi"}; !slices.Equal(refsOf(got), want) {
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
	if want := []string{"opus", "sonnet", "sol", "kimi"}; !slices.Equal(refsOf(got), want) || got.CrossLabReorder != nil {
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
	got, err := NewResolver(crossLabConfig()).ResolveDispatchRoleForProducer("plan-review", "claude-fable-5-1")
	if err != nil {
		t.Fatal(err)
	}
	if refsOf(got)[0] != "opus" || got.CrossLabReorder != nil {
		t.Fatalf("unlisted role reordered: %v", refsOf(got))
	}
}

func TestCrossLabFirstFallsBackToOpusWhenCodexIsOut(t *testing.T) {
	c := DecisionContext{AvailableModels: []string{"claude-opus-5", "claude-sonnet-5", "kimi-code/k3", "claude-fable-5-1"}}
	got, err := NewResolver(crossLabConfig()).ResolveDecision("validation", "claude-fable-5-1", "", c)
	if err != nil {
		t.Fatal(err)
	}
	if got.Profile.Model != "claude-opus-5" {
		t.Fatalf("selected %q, want Opus", got.Profile.Model)
	}
	// Sol was excluded as unavailable, so no reorder remains over the kept seats.
	if got.CrossLabReorder != nil {
		t.Fatalf("receipt names an excluded seat: %#v", got.CrossLabReorder)
	}
	got, err = NewResolver(crossLabConfig()).ResolveDecision("validation", "claude-opus-5", "", DecisionContext{})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"sol", "sonnet", "kimi"}; !slices.Equal(refsOf(got.ResolvedDispatch), want) || got.CrossLabReorder.To[0] != "sol" {
		t.Fatalf("opus producer order %v", refsOf(got.ResolvedDispatch))
	}
}

func TestCrossLabFirstReorderCanLeaveThePrimaryUnchanged(t *testing.T) {
	cfg := crossLabConfig()
	// Give Sol frontier-lab company from a third lab (Moonshot/Kimi), and put
	// Sol first in policy order. The reorder still promotes Kimi ahead of the
	// same-lab Claude seats (a real order change, recorded below), but since
	// Sol was already first, the primary never moves and FallbackReason must
	// stay untouched.
	cfg.Reasoning.FrontierModels = append(cfg.Reasoning.FrontierModels, "kimi-code/k3")
	cfg.Dispatch.Roles["validation"] = "sol"
	cfg.Dispatch.Tiers["sol"] = DispatchProfile{Backend: "codex", Model: "gpt-6-sol", ReasoningEffort: "high", Fallbacks: []string{"opus", "sonnet", "kimi"}}

	got, err := NewResolver(cfg).ResolveDispatchRoleForProducer("validation", "claude-fable-5-1")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"sol", "kimi", "opus", "sonnet"}; !slices.Equal(refsOf(got), want) {
		t.Fatalf("order %v, want %v", refsOf(got), want)
	}
	if got.CrossLabReorder == nil || !slices.Equal(got.CrossLabReorder.From, []string{"sol", "opus", "sonnet", "kimi"}) {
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
	if got.ProducerModel != "gemini-4-neon" || got.ValidatorRelationship != "different-model" {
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
		{"gpt to claude", "gpt-6-sol-20261101", "gpt-6-sol", "claude-fable-5-1", "claude-opus-5"},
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
			if tc.producer == "claude-fable-5-1" && !ok {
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

// mk-5qvgh: another version of the producer's own model is not an independent
// reviewer. A GPT-6.3 Astra producer drops a GPT-6.2 Astra seat (family
// conflict) but keeps Sol, which is the same lab and a different family.
func TestProducerFamilyConflictExcludesOtherVersions(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.Tiers["opus"] = DispatchProfile{Backend: "claude", Model: "opus", ReasoningEffort: "high", Fallbacks: []string{"astra62", "sol"}}
	cfg.Dispatch.Tiers["astra62"] = DispatchProfile{Backend: "codex", Model: "gpt-6.2-astra", ReasoningEffort: "high"}
	got, err := NewResolver(cfg).ResolveDispatchRoleForProducer("validation", "gpt-6.3-astra")
	if err != nil {
		t.Fatal(err)
	}
	if refs := refsOf(got); slices.Contains(refs, "astra62") || !slices.Contains(refs, "sol") {
		t.Fatalf("order %v: an older Astra may not review Astra work, Sol may", refs)
	}
	found := false
	for _, e := range got.Excluded {
		found = found || (e.ProfileRef == "astra62" && e.Reason == "producer_family_conflict")
	}
	if !found {
		t.Fatalf("lost exclusion evidence: %#v", got.Excluded)
	}
	// The exact model keeps its own reason.
	got, err = NewResolver(cfg).ResolveDispatchRoleForProducer("validation", "gpt-6.2-astra")
	if err != nil || len(got.Excluded) == 0 || got.Excluded[0].ProfileRef != "astra62" || got.Excluded[0].Reason != "producer_model_conflict" {
		t.Fatalf("exact match must stay producer_model_conflict: %#v err %v", got.Excluded, err)
	}
}

func TestModelFamily(t *testing.T) {
	for id, want := range map[string]string{
		"gpt-6.3-astra": "openai/astra", "gpt-6.2-astra": "openai/astra", "gpt-6-astra": "openai/astra",
		"gpt-6.2-sol": "openai/sol", "gpt-6.2-luna": "openai/luna",
		// The line is the first name token, so a variant shares its parent's
		// family. Over-matching only removes reviewers; it never admits one.
		"gpt-5.3-codex-spark": "openai/codex", "gpt-9-fixture-a": "openai/fixture",
		"gpt-5.4": "openai/gpt", "gpt-5.5": "openai/gpt", "gpt-oss-120b": "openai/oss",
		"claude-opus-5-5": "anthropic/opus", "claude-opus-5": "anthropic/opus", "claude-fable-5-2": "anthropic/fable",
		// The older Claude spelling puts the version first.
		"claude-3-5-sonnet": "anthropic/sonnet", "claude-3.5-sonnet": "anthropic/sonnet", "claude-3-opus": "anthropic/opus",
		"kimi-code/k3": "moonshot/kimi", "kimi-k4": "moonshot/kimi", "kimi/k3": "moonshot/kimi",
		"gemini-4-neon": "", "": "",
	} {
		if got := modelFamily(id); got != want {
			t.Errorf("modelFamily(%q) = %q, want %q", id, got, want)
		}
	}
}

// mk-5qvgh review (gpt-6.3-astra, 2026-12-11): an identity the family rule
// cannot parse must not reach review admission. A decorated spelling such as
// gpt-6.3-astra@20261211 used to canonicalize to itself, match no family and
// differ from every seat, so the same model could review its own work.
func TestCanonicalIdentityRejectsUnknownDecorations(t *testing.T) {
	r := NewResolver(crossLabConfig())
	// The second group passes the character grammar but names no family, so it
	// would still differ from every seat (gpt-6.3-astra re-review, 2026-12-11).
	for _, bad := range []string{"gpt-6.3-astra@20261211", "gpt-6.3-astra:latest", "gpt-6.3-astra latest", "claude-opus-5-5#1",
		"gpt-6.3-astra.latest", "gpt-6.3-astra.20261211", "gpt-6.3-astra/current", "gpt-6.3-astra/20261211", "gpt-", "claude-opus",
		// Round 2 (2026-12-12): a path segment outside kimi-code/, and a token
		// that ends in a separator, still passed the character grammar.
		"claude-opus-5-5/latest", "gpt-6.3-astra-/current", "gpt-6.3-astra-", "gpt-6.3--astra", "kimi-code/k3/latest"} {
		if got, err := r.CanonicalModelIdentity(bad); err == nil {
			t.Errorf("CanonicalModelIdentity(%q) = %q, want an error", bad, got)
		}
		if _, err := r.ResolveDispatchRoleForProducer("validation", bad); err == nil {
			t.Errorf("producer %q was admitted for review", bad)
		}
	}
	for good, want := range map[string]string{
		"gpt-6.3-astra-2026-12-11": "gpt-6.3-astra", "openai/gpt-6.3-astra": "gpt-6.3-astra",
		"claude-opus-5-5[1m]": "claude-opus-5-5", "kimi-code/k3": "kimi-code/k3",
		// The Kimi provider wrapper is normalized, not refused: base ic accepted it.
		"kimi/kimi-code/k3": "kimi-code/k3", "gemini-4-neon": "gemini-4-neon",
	} {
		if got, err := r.CanonicalModelIdentity(good); err != nil || got != want {
			t.Errorf("CanonicalModelIdentity(%q) = %q, %v; want %q", good, got, err, want)
		}
	}
}

func TestLegacyClaudeSpellingIsSameFamily(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.Tiers["sonnet55"] = DispatchProfile{Backend: "claude", Model: "claude-sonnet-5-5", ReasoningEffort: "high"}
	cfg.Dispatch.Tiers["opus"] = DispatchProfile{Backend: "claude", Model: "opus", ReasoningEffort: "high", Fallbacks: []string{"sonnet55", "sol"}}
	got, err := NewResolver(cfg).ResolveDispatchRoleForProducer("validation", "claude-3-5-sonnet-20241022")
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(refsOf(got), "sonnet55") {
		t.Fatalf("order %v: a Sonnet seat may not review Sonnet work under the older spelling", refsOf(got))
	}
}

// mk-5qvgh round 2: a bare GPT version (gpt-5.6) names no line. Clavain treats
// gpt-5.6 as gpt-5.6-sol, so a Sol seat must not review it, and no other OpenAI
// line may either; a different lab still can.
func TestBareGPTProducerConflictsWithEveryOpenAILine(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.Tiers["opus"] = DispatchProfile{Backend: "claude", Model: "opus", ReasoningEffort: "high", Fallbacks: []string{"sol", "astra62", "kimi"}}
	cfg.Dispatch.Tiers["astra62"] = DispatchProfile{Backend: "codex", Model: "gpt-6.2-astra", ReasoningEffort: "high"}
	got, err := NewResolver(cfg).ResolveDispatchRoleForProducer("validation", "gpt-5.6")
	if err != nil {
		t.Fatal(err)
	}
	refs := refsOf(got)
	if slices.Contains(refs, "sol") || slices.Contains(refs, "astra62") || !slices.Contains(refs, "opus") {
		t.Fatalf("order %v: no OpenAI line may review a bare GPT producer; another lab may", refs)
	}
	for _, ref := range []string{"sol", "astra62"} {
		found := false
		for _, e := range got.Excluded {
			found = found || (e.ProfileRef == ref && e.Reason == "producer_family_conflict")
		}
		if !found {
			t.Fatalf("%s lost its producer_family_conflict evidence: %#v", ref, got.Excluded)
		}
	}
	// A named line still keeps the other OpenAI lines eligible.
	got, err = NewResolver(cfg).ResolveDispatchRoleForProducer("validation", "gpt-5.6-sol")
	if err != nil || !slices.Contains(refsOf(got), "astra62") || slices.Contains(refsOf(got), "sol") {
		t.Fatalf("gpt-5.6-sol producer: order %v err %v", refsOf(got), err)
	}
}

func TestFamiliesConflict(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"openai/astra", "openai/astra", true}, {"openai/astra", "openai/sol", false},
		{"openai/gpt", "openai/sol", true}, {"openai/sol", "openai/gpt", true}, {"openai/gpt", "openai/oss", true},
		{"openai/gpt", "anthropic/opus", false}, {"", "", false}, {"", "openai/gpt", false},
	} {
		if got := familiesConflict(tc.a, tc.b); got != tc.want {
			t.Errorf("familiesConflict(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

// mk-5qvgh: callers that launch a reviewer without resolving the role here ask
// ReviewerIndependence. For every pair, role resolution with that model as a
// seat must reach the same verdict, judge the same identity and launch the
// same model, including an alias on a dated model (round 3).
func TestReviewerIndependenceMatchesRoleResolution(t *testing.T) {
	for _, tc := range []struct {
		producer, model, reason string
	}{
		{"gpt-6.3-astra", "gpt-6.2-astra", "producer_family_conflict"},
		{"gpt-6.3-astra", "gpt-6.3-astra-2026-12-11", "producer_model_conflict"},
		{"openai/gpt-6.3-astra", "codex:gpt-6.3-astra", "producer_model_conflict"},
		{"gpt-6.3-astra", "gpt-6-sol", ""},
		{"gpt-5.6", "gpt-6-sol", "producer_family_conflict"},
		{"claude-opus-5", "opus", "producer_model_conflict"}, {"claude-opus-5-5", "opus", "producer_family_conflict"},
		{"claude-opus-5-5", "claude-opus-5", "producer_family_conflict"},
		{"claude-3-5-sonnet-20241022", "claude-sonnet-5", "producer_family_conflict"},
		{"claude-opus-5-5", "gpt-6.2-astra", ""},
		{"gemini-4-neon", "gemini-4-flare", "producer_lab_conflict"},
		{"gemini-4-neon", "gemini", "producer_model_conflict"},
		{"kimi/kimi-code/k3", "kimi-code/k3", "producer_model_conflict"},
		// The undated name is aliased to Opus, so the dated spelling is
		// launched and judged as Opus, not as Sol.
		{"gpt-6.3-astra", "gpt-6-astra-20261101", ""},
		{"claude-opus-5", "gpt-6-astra-20261101", "producer_model_conflict"},
	} {
		t.Run(tc.producer+" by "+tc.model, func(t *testing.T) {
			cfg := crossLabConfig()
			cfg.Dispatch.ModelAliases["gemini"] = "gemini-4-neon"
			cfg.Dispatch.ModelAliases["gpt-6-astra"] = "claude-opus-5"
			// The seat under test, with two anchors so some candidate always
			// survives: no producer here conflicts with both Sonnet and Sol.
			cfg.Dispatch.Roles = map[string]string{"validation": "seat"}
			cfg.Dispatch.Tiers = map[string]DispatchProfile{
				"seat":   {Backend: "codex", Model: tc.model, ReasoningEffort: "high", Fallbacks: []string{"sonnet", "sol"}},
				"sonnet": {Backend: "claude", Model: "claude-sonnet-5", ReasoningEffort: "high"},
				"sol":    {Backend: "codex", Model: "gpt-6-sol", ReasoningEffort: "high"},
			}
			r := NewResolver(cfg)
			got, err := r.ReviewerIndependence(tc.producer, tc.model)
			if err != nil {
				t.Fatal(err)
			}
			if got.Reason != tc.reason || got.Independent != (tc.reason == "") {
				t.Fatalf("got %+v, want reason %q", got, tc.reason)
			}
			resolved, err := r.ResolveDispatchRoleForProducer("validation", tc.producer)
			if err != nil {
				t.Fatal(err)
			}
			seat, eligible := candidateByRef(resolved, "seat")
			if eligible != got.Independent {
				t.Fatalf("standalone independent=%v, role resolution eligible=%v (%#v)", got.Independent, eligible, resolved.Excluded)
			}
			if !eligible {
				for _, e := range resolved.Excluded {
					if e.ProfileRef == "seat" {
						seat = e.DispatchCandidate
						if e.Reason != got.Reason {
							t.Fatalf("role resolution excluded for %q, standalone %q", e.Reason, got.Reason)
						}
					}
				}
			}
			if seat.Profile.Model != got.LaunchModel || seat.Profile.ModelIdentity != got.ModelIdentity {
				t.Fatalf("role resolution launches %q judged %q; standalone launches %q judged %q",
					seat.Profile.Model, seat.Profile.ModelIdentity, got.LaunchModel, got.ModelIdentity)
			}
		})
	}
	r := NewResolver(crossLabConfig())
	for _, tc := range [][2]string{{"gpt-6.3-astra.latest", "gpt-6-sol"}, {"gpt-6.3-astra", "claude-opus-5-5/latest"}, {"", "gpt-6-sol"}} {
		if got, err := r.ReviewerIndependence(tc[0], tc[1]); err == nil {
			t.Errorf("%q reviewed by %q: got %+v, want an error", tc[0], tc[1], got)
		}
	}
}

// chainedAliasConfig pins the undated gpt-6-astra to a dated 6.2 Astra, whose
// undated name is itself aliased to Sol: two hops, each through a snapshot
// pin. Resolving it a fixed number of times named one model two ways, so the
// producer could review its own work (GPT-6.3 Astra review of e9bee86a, P1).
func chainedAliasConfig() *Config {
	cfg := crossLabConfig()
	cfg.Dispatch.ModelAliases["gpt-6-astra"] = "gpt-6.2-astra-20261101"
	cfg.Dispatch.ModelAliases["gpt-6.2-astra"] = "gpt-6.2-sol"
	cfg.Dispatch.Roles = map[string]string{"validation": "seat"}
	cfg.Dispatch.Tiers = map[string]DispatchProfile{
		"seat":   {Backend: "codex", Model: "gpt-6-astra-20261001", ReasoningEffort: "high", Fallbacks: []string{"sonnet"}},
		"sonnet": {Backend: "claude", Model: "claude-sonnet-5", ReasoningEffort: "high"},
	}
	return cfg
}

// Both admission paths refuse a model as its own reviewer however many alias
// hops lie between its spelling and the model actually launched.
func TestChainedAliasesCannotAdmitSelfReview(t *testing.T) {
	r := NewResolver(chainedAliasConfig())
	for _, producer := range []string{"gpt-6-astra-20261001", "gpt-6-astra", "gpt-6.2-astra-20261101", "gpt-6.2-sol"} {
		t.Run(producer, func(t *testing.T) {
			got, err := r.ReviewerIndependence(producer, "gpt-6-astra-20261001")
			if err != nil {
				t.Fatal(err)
			}
			if got.Independent || got.Reason != "producer_model_conflict" {
				t.Fatalf("got %+v, want producer_model_conflict", got)
			}
			if got.LaunchModel != "gpt-6.2-sol" || got.ModelIdentity != "gpt-6.2-sol" || got.ProducerIdentity != "gpt-6.2-sol" {
				t.Fatalf("got %+v, want every identity and the launch model to be gpt-6.2-sol", got)
			}
			resolved, err := r.ResolveDispatchRoleForProducer("validation", producer)
			if err != nil {
				t.Fatal(err)
			}
			if _, eligible := candidateByRef(resolved, "seat"); eligible {
				t.Fatalf("role resolution admitted the producer's own model: %+v", resolved)
			}
			if resolved.ProfileRef != "sonnet" || resolved.FallbackReason != "producer_model_conflict" {
				t.Fatalf("got primary %q (%q), want sonnet after producer_model_conflict", resolved.ProfileRef, resolved.FallbackReason)
			}
		})
	}
}

// Resolution reaches a fixed point: the identity of what is launched is the
// identity that was judged, and resolving either again changes nothing.
func TestAliasResolutionIsStable(t *testing.T) {
	r := NewResolver(chainedAliasConfig())
	for _, model := range []string{"gpt-6-astra-20261001", "gpt-6-astra", "gpt-6.2-astra", "gpt-6.2-astra-20261101", "gpt-6.2-sol", "codex:gpt-6-astra", "opus", "gpt-6-sol-20261101"} {
		identity, err := r.CanonicalModelIdentity(model)
		if err != nil {
			t.Fatalf("%s: %v", model, err)
		}
		launch, err := r.launchModel(model)
		if err != nil {
			t.Fatalf("%s: %v", model, err)
		}
		again, err := r.CanonicalModelIdentity(launch)
		if err != nil || again != identity {
			t.Errorf("%s: judged %q but launches %q, judged %q (%v)", model, identity, launch, again, err)
		}
		if twice, err := r.CanonicalModelIdentity(identity); err != nil || twice != identity {
			t.Errorf("%s: identity %q canonicalizes again to %q (%v)", model, identity, twice, err)
		}
		if relaunch, err := r.launchModel(launch); err != nil || relaunch != launch {
			t.Errorf("%s: launch model %q resolves again to %q (%v)", model, launch, relaunch, err)
		}
	}
}

// A cycle that passes through a snapshot pin fails closed on every path.
func TestAliasCycleThroughSnapshotFailsClosed(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.ModelAliases["gpt-6-astra"] = "gpt-6.1-astra-20260101"
	cfg.Dispatch.ModelAliases["gpt-6.1-astra"] = "gpt-6-astra-20260101"
	r := NewResolver(cfg)
	if got, err := r.CanonicalModelIdentity("gpt-6-astra"); err == nil {
		t.Errorf("identity: got %q, want an error", got)
	}
	if got, err := r.launchModel("gpt-6-astra"); err == nil {
		t.Errorf("launch: got %q, want an error", got)
	}
	if got, err := r.ReviewerIndependence("claude-opus-5", "gpt-6-astra"); err == nil {
		t.Errorf("independence: got %+v, want an error", got)
	}
}
