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

// A Gemini-family producer (the Neon seat) is a known identity, wrapped or not,
// and belongs to the google lab so reviewer independence can be judged.
func TestGeminiProducerIdentityIsKnownAndGoogle(t *testing.T) {
	r := NewResolver(crossLabConfig())
	for _, producer := range []string{"gemini-4-neon", "google/gemini-4-neon", "google:gemini-4-neon", "gemini-4-neon-20261101"} {
		id, err := r.CanonicalModelIdentity(producer)
		if err != nil || id != "gemini-4-neon" || modelLab(id) != "google" {
			t.Fatalf("producer %q: got %q lab %q err %v", producer, id, modelLab(id), err)
		}
	}
	if _, err := r.CanonicalModelIdentity("gemini"); err == nil {
		t.Fatal("accepted a bare symbolic gemini alias")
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

// An alias key written with a wrapper and no plain key for the same name is
// ignored, as a decorated key always was: the wrapped input is judged by its own
// stripped name, not by the ignored key's target.
func TestDecoratedAliasKeyWithoutPlainKeyIsIgnored(t *testing.T) {
	for _, key := range []string{"google/gemini-4-neon-preview", "google:gemini-4-neon-preview", "Gemini-4-Neon-Preview", "openai/google/gemini-4-neon-preview"} {
		cfg := crossLabConfig()
		cfg.Dispatch.ModelAliases[key] = "claude-opus-5"
		for _, in := range []string{"google/gemini-4-neon-preview", "gemini-4-neon-preview", "google:gemini-4-neon-preview-20261101"} {
			id, err := NewResolver(cfg).CanonicalModelIdentity(in)
			if err != nil || id != "gemini-4-neon-preview" {
				t.Fatalf("key %q input %q: got %q err %v, want its own name gemini-4-neon-preview", key, in, id, err)
			}
		}
	}
	// And the base case: an ignored prefixed key never reclassifies a plain name.
	cfg := crossLabConfig()
	cfg.Dispatch.ModelAliases["openai/gpt-6-sol"] = "claude-opus-5"
	if id, err := NewResolver(cfg).CanonicalModelIdentity("gpt-6-sol"); err != nil || id != "gpt-6-sol" {
		t.Fatalf("a prefixed key with no plain key reclassified gpt-6-sol: %q err %v", id, err)
	}
}

// A plain alias key and a wrapped key for the same name that disagree make that
// name (every spelling, both date formats) an error instead of one winning.
func TestPlainAndWrappedAliasKeysThatDisagreeRefuseTheName(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.ModelAliases["gemini-4-neon-preview"] = "claude-opus-5"
	cfg.Dispatch.ModelAliases["google/gemini-4-neon-preview"] = "gemini-4-neon"
	r := NewResolver(cfg)
	for _, in := range []string{"gemini-4-neon-preview", "google/gemini-4-neon-preview", "google:gemini-4-neon-preview-20261101", "gemini-4-neon-preview-2026-11-01"} {
		if id, err := r.CanonicalModelIdentity(in); err == nil {
			t.Fatalf("%q resolved to %q although two spellings disagree", in, id)
		}
	}
	if id, err := r.CanonicalModelIdentity("gemini-4-neon"); err != nil || id != "gemini-4-neon" {
		t.Fatalf("refusing one name rejected an unrelated one: %q err %v", id, err)
	}
}

// A wrapped compact-date key and a bare dashed-date key for one snapshot that
// disagree must not resolve the two spellings to different labs.
func TestDateSpellingsKeyedToDifferentTargetsRefuseTheSnapshot(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.ModelAliases["gemini-4-neon-preview-2026-11-01"] = "claude-opus-5"
	cfg.Dispatch.ModelAliases["google/gemini-4-neon-preview-20261101"] = "gemini-4-neon"
	for _, in := range []string{"google/gemini-4-neon-preview-20261101", "google:gemini-4-neon-preview-2026-11-01"} {
		if id, err := NewResolver(cfg).CanonicalModelIdentity(in); err == nil {
			t.Fatalf("%q resolved to %q although the two date spellings disagree", in, id)
		}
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

func TestAliasKeyedOnUnwrappedGeminiNameAppliesToWrappedForms(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.ModelAliases["gemini-4-neon-preview"] = "claude-opus-5"
	for _, in := range []string{
		"gemini-4-neon-preview",
		"google/gemini-4-neon-preview",
		"google:gemini-4-neon-preview",
		"google/gemini-4-neon-preview-20261101",
		"google:gemini-4-neon-preview-2026-11-01",
	} {
		id, err := NewResolver(cfg).CanonicalModelIdentity(in)
		if err != nil || id != "claude-opus-5" {
			t.Fatalf("%q: got %q err %v, want claude-opus-5", in, id, err)
		}
	}
}

func TestAliasKeyedOnUnwrappedGeminiNameResolvesWrappedFormToSameTarget(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.ModelAliases["gemini-4-neon-preview"] = "gemini-4-neon"
	want, err := NewResolver(cfg).CanonicalModelIdentity("gemini-4-neon-preview")
	if err != nil || want != "gemini-4-neon" {
		t.Fatalf("unwrapped: got %q err %v", want, err)
	}
	got, err := NewResolver(cfg).CanonicalModelIdentity("google/gemini-4-neon-preview")
	if err != nil || got != want {
		t.Fatalf("wrapped: got %q err %v, want %q", got, err, want)
	}
}

// An alias that maps a bare Gemini name to its own google-wrapped form is a
// cycle: it must fail closed with an error, never recurse until the stack
// overflows.
func TestBareAliasPointingAtItsWrappedFormIsACycleNotACrash(t *testing.T) {
	for _, target := range []string{"google/gemini-4-neon", "google:gemini-4-neon"} {
		cfg := crossLabConfig()
		cfg.Dispatch.ModelAliases["gemini-4-neon"] = target
		for _, in := range []string{"gemini-4-neon", "google/gemini-4-neon"} {
			if id, err := NewResolver(cfg).CanonicalModelIdentity(in); err == nil {
				t.Fatalf("alias to %q, input %q: accepted as %q, want a cycle error", target, in, id)
			}
		}
	}
}

// An exact dated alias keyed on the bare name applies to the wrapped forms
// of the same dated name, like it does to the bare one.
func TestDatedAliasKeyedOnBareNameAppliesToWrappedDatedForms(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.ModelAliases["gemini-4-neon-preview-20261101"] = "claude-opus-5"
	for _, in := range []string{
		"gemini-4-neon-preview-20261101",
		"google/gemini-4-neon-preview-20261101",
		"google:gemini-4-neon-preview-20261101",
	} {
		id, err := NewResolver(cfg).CanonicalModelIdentity(in)
		if err != nil || id != "claude-opus-5" {
			t.Fatalf("%q: got %q err %v, want claude-opus-5", in, id, err)
		}
	}
}

// A reviewer profile written in wrapped form must dispatch the model its
// identity names, not the wrapped string the alias table never saw.
func TestWrappedProfileModelDispatchesItsResolvedIdentity(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.ModelAliases["gemini-4-neon-preview"] = "gemini-4-neon"
	cfg.Dispatch.Tiers["opus"] = DispatchProfile{Backend: "claude", Model: "opus", ReasoningEffort: "high", Fallbacks: []string{"wrapped"}}
	cfg.Dispatch.Tiers["wrapped"] = DispatchProfile{Backend: "acp", Model: "google/gemini-4-neon-preview", ReasoningEffort: "high"}
	got, err := NewResolver(cfg).ResolveDispatchRoleForProducer("validation", "claude-opus-5-5")
	if err != nil {
		t.Fatal(err)
	}
	c, ok := candidateByRef(got, "wrapped")
	if !ok || c.Profile.Model != "gemini-4-neon" || c.Profile.ModelIdentity != "gemini-4-neon" {
		t.Fatalf("wrapped profile: model %q identity %q ok=%v, want both gemini-4-neon", c.Profile.Model, c.Profile.ModelIdentity, ok)
	}
	// And against a Neon producer the wrapped profile is that very model.
	cfg.Dispatch.Tiers["opus"] = DispatchProfile{Backend: "claude", Model: "opus", ReasoningEffort: "high", Fallbacks: []string{"wrapped", "sol"}}
	got, err = NewResolver(cfg).ResolveDispatchRoleForProducer("validation", "gemini-4-neon")
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range refsOf(got) {
		if ref == "wrapped" {
			t.Fatalf("wrapped Neon alias stayed eligible against a Neon producer: %v", refsOf(got))
		}
	}
}

// A pin to a dated version of the same model worked before wrapper handling
// existed and must keep working, for every lab.
func TestSnapshotPinAliasStillResolvesToItsDatedTarget(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.ModelAliases["gpt-6-sol"] = "gpt-6-sol-20261101"
	cfg.Dispatch.ModelAliases["gemini-4-neon"] = "gemini-4-neon-20261101"
	for in, want := range map[string]string{
		"gpt-6-sol":                     "gpt-6-sol-20261101",
		"gpt-6-sol-20261101":            "gpt-6-sol-20261101",
		"gemini-4-neon":                 "gemini-4-neon-20261101",
		"google/gemini-4-neon":          "gemini-4-neon-20261101",
		"google:gemini-4-neon-20261101": "gemini-4-neon-20261101",
	} {
		id, err := NewResolver(cfg).CanonicalModelIdentity(in)
		if err != nil || id != want {
			t.Fatalf("%q: got %q err %v, want %q", in, id, err, want)
		}
	}
}

// A plain alias key applies to every spelling of the name, and a wrapped or
// differently-cased key that agrees with it changes nothing.
func TestAliasAppliesToEverySpellingOfTheName(t *testing.T) {
	spellings := []string{
		"gemini-4-neon-preview", "google/gemini-4-neon-preview", "google:gemini-4-neon-preview",
		"gemini-4-neon-preview-20261101", "google/gemini-4-neon-preview-20261101", "google:gemini-4-neon-preview-2026-11-01",
		"Google/Gemini-4-Neon-Preview", "GOOGLE:gemini-4-neon-preview-20261101",
	}
	for _, extra := range []string{"", "google/gemini-4-neon-preview", "google:gemini-4-neon-preview", "Gemini-4-Neon-Preview", "GOOGLE/gemini-4-neon-preview"} {
		cfg := crossLabConfig()
		cfg.Dispatch.ModelAliases["gemini-4-neon-preview"] = "gemini-4-neon"
		if extra != "" {
			cfg.Dispatch.ModelAliases[extra] = "gemini-4-neon"
		}
		for _, in := range spellings {
			id, err := NewResolver(cfg).CanonicalModelIdentity(in)
			if err != nil || id != "gemini-4-neon" {
				t.Fatalf("extra key %q input %q: got %q err %v, want gemini-4-neon", extra, in, id, err)
			}
		}
	}
}

// Decorated spellings that disagree, with no plain key, are all ignored, so they
// can neither win nor make the table fail for other names.
func TestDecoratedAliasKeysThatDisagreeAreIgnoredWithoutAPlainKey(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.ModelAliases["google/gemini-4-neon-preview"] = "gemini-4-neon"
	cfg.Dispatch.ModelAliases["google:gemini-4-neon-preview"] = "claude-opus-5"
	r := NewResolver(cfg)
	if id, err := r.CanonicalModelIdentity("gemini-4-neon-preview"); err != nil || id != "gemini-4-neon-preview" {
		t.Fatalf("ignored keys resolved: %q err %v", id, err)
	}
	if id, err := r.CanonicalModelIdentity("claude-opus-5"); err != nil || id != "claude-opus-5" {
		t.Fatalf("unrelated name: %q err %v", id, err)
	}
}

// A plain key and a provider-prefixed key for one name that disagree refuse that
// name, and only that name.
func TestPlainAndPrefixedAliasKeysThatDisagreeRefuseOnlyThatName(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.ModelAliases["gpt-6-sol"] = "gpt-6-astra"
	cfg.Dispatch.ModelAliases["openai/gpt-6-sol"] = "claude-opus-5"
	r := NewResolver(cfg)
	for _, in := range []string{"gpt-6-sol", "openai/gpt-6-sol", "openai:gpt-6-sol-20261101"} {
		if id, err := r.CanonicalModelIdentity(in); err == nil {
			t.Fatalf("%q resolved to %q although two spellings disagree", in, id)
		}
	}
	if id, err := r.CanonicalModelIdentity("claude-sonnet-5"); err != nil || id != "claude-sonnet-5" {
		t.Fatalf("unrelated name: %q err %v", id, err)
	}
	// Agreeing keys are fine.
	cfg.Dispatch.ModelAliases["openai/gpt-6-sol"] = "gpt-6-astra"
	if id, err := NewResolver(cfg).CanonicalModelIdentity("openai/gpt-6-sol"); err != nil || id != "gpt-6-astra" {
		t.Fatalf("agreeing keys: %q err %v", id, err)
	}
}

// Both snapshot date formats name one date, so a plain alias keyed on either
// spelling applies to both, and a name no alias claims keeps the spelling it
// was given.
func TestSnapshotDateFormatsShareAnAlias(t *testing.T) {
	for _, key := range []string{"gemini-4-neon-preview-20261101", "gemini-4-neon-preview-2026-11-01"} {
		cfg := crossLabConfig()
		cfg.Dispatch.ModelAliases[key] = "gemini-4-neon-pinned"
		r := NewResolver(cfg)
		for _, in := range []string{"google:gemini-4-neon-preview-20261101", "google:gemini-4-neon-preview-2026-11-01", "gemini-4-neon-preview-2026-11-01"} {
			if id, err := r.CanonicalModelIdentity(in); err != nil || id != "gemini-4-neon-pinned" {
				t.Fatalf("key %q input %q: got %q err %v, want gemini-4-neon-pinned", key, in, id, err)
			}
		}
	}
	cfg := crossLabConfig()
	cfg.Dispatch.Tiers["sol"] = DispatchProfile{Backend: "codex", Model: "gpt-6-sol-2026-09-01", ReasoningEffort: "high"}
	got, err := NewResolver(cfg).ResolveDispatchRoleForProducer("validation", "claude-opus-5")
	if err != nil {
		t.Fatal(err)
	}
	c, ok := candidateByRef(got, "sol")
	if !ok || c.Profile.Model != "gpt-6-sol-2026-09-01" || c.Profile.ModelIdentity != "gpt-6-sol" {
		t.Fatalf("unaliased dated name changed spelling or the seat vanished: %#v ok=%v", c.Profile, ok)
	}
}

// A dated wrapped profile whose undated name has a plain alias is dispatched as
// that alias target, so the model sent to a backend is the model judged for
// independence, even when the producer is from another lab.
func TestDatedWrappedProfileDispatchesItsAliasTarget(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.ModelAliases["gemini-4-neon-preview"] = "gemini-4-neon"
	cfg.Dispatch.Tiers["opus"] = DispatchProfile{Backend: "claude", Model: "opus", ReasoningEffort: "high", Fallbacks: []string{"wrapped"}}
	cfg.Dispatch.Tiers["wrapped"] = DispatchProfile{Backend: "acp", Model: "google:gemini-4-neon-preview-20261101", ReasoningEffort: "high"}
	got, err := NewResolver(cfg).ResolveDispatchRoleForProducer("validation", "claude-opus-5-5")
	if err != nil {
		t.Fatal(err)
	}
	c, ok := candidateByRef(got, "wrapped")
	if !ok || c.Profile.Model != "gemini-4-neon" || c.Profile.ModelIdentity != "gemini-4-neon" {
		t.Fatalf("model %q identity %q ok=%v, want both gemini-4-neon", c.Profile.Model, c.Profile.ModelIdentity, ok)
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

// A dated wrapped reviewer profile is the same model as the producer when an
// undated wrapped alias maps both to it, so it is excluded from reviewing it.
func TestDatedWrappedProfileMatchesUndatedWrappedAliasProducer(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.ModelAliases["gemini-4-neon-preview"] = "gemini-4-neon"
	cfg.Dispatch.Tiers["opus"] = DispatchProfile{Backend: "claude", Model: "opus", ReasoningEffort: "high", Fallbacks: []string{"wrapped", "sol"}}
	cfg.Dispatch.Tiers["wrapped"] = DispatchProfile{Backend: "acp", Model: "google:gemini-4-neon-preview-20261101", ReasoningEffort: "high"}
	for _, producer := range []string{"google/gemini-4-neon-preview-20261101", "gemini-4-neon"} {
		got, err := NewResolver(cfg).ResolveDispatchRoleForProducer("validation", producer)
		if err != nil {
			t.Fatal(err)
		}
		for _, ref := range refsOf(got) {
			if ref == "wrapped" {
				t.Fatalf("producer %q: the same model stayed eligible as its own reviewer: %v", producer, refsOf(got))
			}
		}
	}
}

// Two plain keys that spell one snapshot date differently and end at different
// models make that snapshot an error, whichever spelling is used; a chain that
// converges (the legacy form) stays legal.
func TestPlainDateSpellingsEndingAtDifferentModelsRefuseTheSnapshot(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.ModelAliases["gemini-4-neon-20261101"] = "gemini-4-neon"
	cfg.Dispatch.ModelAliases["gemini-4-neon-2026-11-01"] = "claude-opus-5"
	r := NewResolver(cfg)
	for _, in := range []string{"gemini-4-neon-20261101", "gemini-4-neon-2026-11-01", "google:gemini-4-neon-2026-11-01", "google/gemini-4-neon-20261101[1m]"} {
		if id, err := r.CanonicalModelIdentity(in); err == nil {
			t.Fatalf("%q resolved to %q although its two date spellings end at different models", in, id)
		}
	}
	if id, err := r.CanonicalModelIdentity("claude-opus-5"); err != nil || id != "claude-opus-5" {
		t.Fatalf("unrelated name: %q err %v", id, err)
	}
	// The same two keys through a chain that ends at one model are fine.
	cfg.Dispatch.ModelAliases["gemini-4-neon-20261101"] = "gemini-4-neon-2026-11-01"
	cfg.Dispatch.ModelAliases["gemini-4-neon-2026-11-01"] = "gemini-4-neon"
	for _, in := range []string{"gemini-4-neon-20261101", "gemini-4-neon-2026-11-01"} {
		if id, err := NewResolver(cfg).CanonicalModelIdentity(in); err != nil || id != "gemini-4-neon" {
			t.Fatalf("converging chain %q: got %q err %v", in, id, err)
		}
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

// A context suffix written before the snapshot date is the same decoration as
// one written after it: both spellings follow a snapshot alias, and neither
// can be used to step around it.
func TestContextSuffixBeforeTheDateFollowsTheSnapshotAlias(t *testing.T) {
	cfg := crossLabConfig()
	cfg.Dispatch.ModelAliases["gemini-4-neon-20261101"] = "claude-opus-5"
	r := NewResolver(cfg)
	for _, in := range []string{
		"google/gemini-4-neon-20261101[1m]", "google/gemini-4-neon[1m]-20261101", "google:gemini-4-neon[200k]-2026-11-01",
		"gemini-4-neon[1m]-20261101[200k]",
	} {
		if id, err := r.CanonicalModelIdentity(in); err != nil || id != "claude-opus-5" {
			t.Fatalf("%q: got %q err %v, want the alias target claude-opus-5", in, id, err)
		}
	}
	// Without an alias the same spellings are the plain model.
	for _, in := range []string{"gemini-4-neon[1m]-20261101", "google/gemini-4-neon[200k]-2026-11-01"} {
		if id, err := NewResolver(crossLabConfig()).CanonicalModelIdentity(in); err != nil || id != "gemini-4-neon" {
			t.Fatalf("%q: got %q err %v, want gemini-4-neon", in, id, err)
		}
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
