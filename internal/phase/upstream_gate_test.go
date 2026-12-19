package phase

import (
	"context"
	"slices"
	"testing"
)

func TestUpstreamTieAcrossQueryPlans(t *testing.T) {
	ctx := context.Background()
	store := setupTestStore(t)
	parent, ids, err := store.CreatePortfolio(ctx, &Run{Goal: "portfolio", Complexity: 3}, []*Run{
		{ProjectDir: "up", Goal: "first", Complexity: 3},
		{ProjectDir: "up", Goal: "second", Complexity: 3},
		{ProjectDir: "down", Goal: "target", Complexity: 3, AutoAdvance: true, Phases: []string{PhaseBrainstorm, PhasePlanned, PhaseDone}},
	})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO project_deps(portfolio_run_id, upstream_project, downstream_project) VALUES(?, 'up', 'down')", parent)
	// CreatePortfolio uses one timestamp for all children. Leave the lower ID
	// behind, and make the higher ID terminal.
	exec("UPDATE runs SET status = ? WHERE id = ?", StatusCompleted, max(ids[0], ids[1]))
	deps := &txDepQuerier{q: store.db}
	cfg := GateConfig{Priority: 0}
	var evidence string
	for _, order := range []string{"ASC", "DESC"} {
		// Check the actual row order below so a change in SQLite's index
		// selection cannot silently turn this into two identical probes.
		exec("CREATE INDEX fixture_order ON runs(parent_run_id, created_at, id " + order + ")")
		siblings, err := store.GetChildren(ctx, parent)
		if err != nil {
			t.Fatal(err)
		}
		var upstream []*Run
		for _, s := range siblings {
			if s.ProjectDir == "up" {
				upstream = append(upstream, s)
			}
		}
		if len(upstream) != 2 || upstream[0].CreatedAt != upstream[1].CreatedAt || (upstream[0].ID < upstream[1].ID) != (order == "ASC") {
			t.Fatalf("%s did not produce the requested tie order", order)
		}
		read, err := EvaluateGate(ctx, store, ids[2], cfg, nil, nil, store, deps, nil)
		if err != nil {
			t.Fatal(err)
		}
		result, err := Advance(ctx, store, ids[2], cfg, nil, nil, store, deps, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		after, err := store.Get(ctx, ids[2])
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s read=%s advance=%s advanced=%t persisted=%s", order, read.Result, result.GateResult, result.Advanced, after.Phase)
		if read.Result != GateFail || read.Tier != TierHard || read.Evidence == nil || len(read.Evidence.Conditions) != 1 || read.Evidence.Conditions[0].Check != CheckUpstreamsAtPhase {
			t.Errorf("%s gate = %+v", order, read)
		}
		if result.Advanced || result.EventType != EventBlock || result.GateResult != GateFail || result.GateTier != TierHard || after.Phase != PhaseBrainstorm {
			t.Errorf("%s advance = %+v, phase = %s", order, result, after.Phase)
		}
		if evidence == "" {
			evidence = read.Evidence.String()
		}
		if read.Evidence.String() != evidence || result.Reason != evidence {
			t.Errorf("%s evidence differs: read=%s advance=%s want=%s", order, read.Evidence.String(), result.Reason, evidence)
		}
		exec("DROP INDEX fixture_order")
	}
}

type upstreamFixture struct {
	siblings []*Run
	deps     []string
}

func (f upstreamFixture) GetChildren(context.Context, string) ([]*Run, error) { return f.siblings, nil }
func (f upstreamFixture) GetUpstream(context.Context, string, string) ([]string, error) {
	return f.deps, nil
}

func TestUpstreamTierAndBypass(t *testing.T) {
	parent := "portfolio"
	f := upstreamFixture{[]*Run{
		{ProjectDir: "up", Status: StatusCompleted},
		{ProjectDir: "up", Status: StatusActive, Phase: PhaseBrainstorm},
	}, []string{"up"}}
	hard := map[string]string{GateCalibrationKey(CheckUpstreamsAtPhase, PhaseBrainstorm, PhasePlanned): TierHard}
	softRule := []SpecGateRule{{Check: CheckBudgetNotExceeded, Tier: TierSoft}}
	for _, tc := range []struct {
		name, source, tier string
		config             GateConfig
		perRun             []SpecGateRule
	}{
		{"ordinary", "default", TierSoft, GateConfig{Priority: 2}, nil},
		{"default escalation", "calibrated", TierHard, GateConfig{Priority: 2, CalibratedTiers: hard}, nil},
		{"per run", "per-run", TierSoft, GateConfig{Priority: 2, CalibratedTiers: hard}, softRule},
		{"spec", "spec", TierSoft, GateConfig{Priority: 2, CalibratedTiers: hard, SpecRules: softRule}, nil},
		{"hard rule", "spec", TierHard, GateConfig{Priority: 2, SpecRules: []SpecGateRule{{Check: CheckBudgetNotExceeded, Tier: TierHard}}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			down := &Run{ProjectDir: "down", ParentRunID: &parent}
			if tc.perRun != nil {
				down.GateRules = map[string][]SpecGateRule{PhaseBrainstorm + "→" + PhasePlanned: tc.perRun}
			}
			result, tier, source, _, err := evaluateGate(context.Background(), down, tc.config, PhaseBrainstorm, PhasePlanned, nil, nil, f, f, nil)
			if err != nil || result != GateFail || tier != tc.tier || source != tc.source {
				t.Fatalf("result=%s tier=%s source=%s err=%v", result, tier, source, err)
			}
		})
	}
	for _, cfg := range []GateConfig{{Priority: 4}, {DisableAll: true}} {
		down := &Run{ProjectDir: "down", ParentRunID: &parent, GateRules: map[string][]SpecGateRule{}}
		// Only a required runtime check can block this otherwise clear gate.
		clear := upstreamFixture{}
		check := func(want, wantTier string) {
			t.Helper()
			result, tier, _, _, err := evaluateGate(context.Background(), down, cfg, PhaseReflect, PhaseDone, nil, nil, clear, clear, nil)
			if err != nil || result != want || tier != wantTier {
				t.Fatalf("bypass %+v result=%s tier=%s err=%v", cfg, result, tier, err)
			}
		}
		check(GateNone, TierNone)
		optional := `{"close_gate":{"requirements":[]}}`
		down.Metadata = &optional
		check(GateNone, TierNone)
		malformed := `{"close_gate":{"requirements":"invalid"}}`
		down.Metadata = &malformed
		check(GateFail, TierHard)
	}
}

func TestUpstreamSelection(t *testing.T) {
	parent := "portfolio"
	down := &Run{ProjectDir: "down", ParentRunID: &parent}
	behind := &Run{ProjectDir: "a", Phase: PhaseBrainstorm, Status: StatusActive, CreatedAt: 1}
	terminal := &Run{ProjectDir: "a", Phase: PhaseBrainstorm, Status: StatusCompleted, CreatedAt: 1}
	ahead := &Run{ProjectDir: "a", Phase: PhaseExecuting, Status: StatusActive, CreatedAt: 1}
	other := &Run{ProjectDir: "b", Phase: PhaseStrategized, Status: StatusActive, CreatedAt: 1}
	missing := &Run{ProjectDir: "a", Phase: PhaseBrainstorm, Phases: []string{PhaseBrainstorm, PhaseDone}, Status: StatusActive, CreatedAt: 1}
	unknown := &Run{ProjectDir: "a", Phase: "unknown", Status: StatusActive, CreatedAt: 1}
	laterBehind, laterTerminal := *behind, *terminal
	laterBehind.CreatedAt, laterTerminal.CreatedAt = 2, 2
	for _, tc := range []struct {
		name     string
		siblings []*Run
		count    int
		detail   string
	}{
		{"missing and unrelated", []*Run{{ProjectDir: "unrelated", Phase: PhaseBrainstorm}}, 0, ""},
		{"both terminal", []*Run{terminal, terminal}, 0, ""},
		{"both ahead", []*Run{ahead, ahead}, 0, ""},
		{"absent target", []*Run{missing}, 0, ""},
		{"oldest terminal", []*Run{terminal, &laterBehind}, 0, ""},
		{"oldest behind", []*Run{behind, &laterTerminal}, 1, "a at brainstorm"},
		{"different chains", []*Run{missing, behind}, 1, "a at brainstorm"},
		{"active and terminal", []*Run{terminal, behind}, 1, "a at brainstorm"},
		{"ahead and behind", []*Run{ahead, behind}, 1, "a at brainstorm"},
		{"unknown phase", []*Run{unknown, ahead}, 1, "a at unknown"},
		{"multiple blockers", []*Run{other, unknown, behind, behind, terminal}, 2, "a at brainstorm a at unknown b at strategized"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := upstreamFixture{tc.siblings, []string{"b", "a"}}
			for range 2 {
				got, _, _, ev, err := evaluateGate(context.Background(), down, GateConfig{}, PhaseBrainstorm, PhasePlanned, nil, nil, fixture, fixture, nil)
				if err != nil {
					t.Fatal(err)
				}
				want, detail := GatePass, ""
				if tc.count > 0 {
					want = GateFail
					detail = "upstreams behind phase \"planned\": [" + tc.detail + "]"
				}
				c := ev.Conditions[0]
				if got != want || c.Result != want || c.Count == nil || *c.Count != tc.count || c.Detail != detail {
					t.Errorf("got %s, want %s count %d detail %q", ev.String(), want, tc.count, detail)
				}
				slices.Reverse(fixture.siblings)
				slices.Reverse(fixture.deps)
			}
		})
	}
}
