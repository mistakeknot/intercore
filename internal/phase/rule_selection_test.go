package phase

import (
	"context"
	"slices"
	"testing"
)

func TestDeclaredRulesIncludeInjectedObligations(t *testing.T) {
	parent, bad := "parent", "{"
	run := &Run{ProjectDir: ".", ParentRunID: &parent, Metadata: &bad, BudgetEnforce: true}
	rules, source := DeclaredRules(run, PhaseReflect, PhaseDone)
	want := []GateRuleInfo{
		{Check: CheckArtifactExists, Phase: PhaseReflect},
		{Check: CheckUpstreamsAtPhase, Phase: PhaseDone},
		{Check: CheckBudgetNotExceeded},
		{Check: CheckRuntimeEvidence, Tier: TierHard},
	}
	if source != "default" || !slices.Equal(rules, want) {
		t.Fatalf("%s %+v", source, rules)
	}
	run.GateRules = map[string][]SpecGateRule{PhaseReflect + "→" + PhaseDone: {}}
	rules, source = DeclaredRules(run, PhaseReflect, PhaseDone)
	if source != "per-run" || !slices.Equal(rules, want[1:]) {
		t.Fatalf("%s %+v", source, rules)
	}
}

func TestGateSelectionContract(t *testing.T) {
	malformed := "{"
	project := &Run{ProjectDir: "."}
	empty := &Run{ProjectDir: ".", GateRules: map[string][]SpecGateRule{}}
	cfg := GateConfig{Priority: 2, SpecRules: []SpecGateRule{{Check: CheckVerdictExists, Tier: TierHard}}}
	for _, tc := range []struct {
		name                        string
		run                         *Run
		config                      GateConfig
		result, tier, source, check string
	}{
		{"default", project, GateConfig{Priority: 2}, GateFail, TierSoft, "default", CheckArtifactExists},
		{"spec", project, cfg, GateFail, TierHard, "spec", CheckVerdictExists},
		{"explicit empty overrides spec", empty, cfg, GatePass, TierSoft, "per-run", ""},
		{"disabled", project, GateConfig{DisableAll: true}, GateNone, TierNone, "default", ""},
		{"malformed cannot bypass", &Run{ProjectDir: ".", Metadata: &malformed, GateRules: empty.GateRules}, GateConfig{DisableAll: true, Priority: 4}, GateFail, TierHard, "required", CheckRuntimeEvidence},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, tier, source, e, err := evaluateGate(context.Background(), tc.run, tc.config, PhaseReflect, PhaseDone, nil, nil, nil, nil, nil)
			if err != nil || result != tc.result || tier != tc.tier || source != tc.source {
				t.Fatalf("got %s %s %s err=%v", result, tier, source, err)
			}
			if tc.check != "" && (e == nil || len(e.Conditions) != 1 || e.Conditions[0].Check != tc.check) {
				t.Fatalf("evidence %+v", e)
			}
		})
	}
}
