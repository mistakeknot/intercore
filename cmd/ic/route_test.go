package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/mistakeknot/intercore/internal/routing"
)

func effortRoutePolicy(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "routing.yaml")
	policy := `reasoning:
  frontier_models: [gpt-6-astra, claude-opus-5]
  frontier_reasons: [foundational-invariants]
dispatch:
  effort_floors: {foundational-invariants: high}
  roles: {planning: astra, frontier-planning: astra}
  tiers:
    astra: {backend: codex, model: gpt-6-astra, reasoning_effort: high, fallbacks: [opus]}
    opus: {backend: claude, model: claude-opus-5, reasoning_effort: medium}
`
	if err := os.WriteFile(path, []byte(policy), 0600); err != nil {
		t.Fatal(err)
	}
	oldJSON := flagJSON
	flagJSON = true
	t.Cleanup(func() { flagJSON = oldJSON })
	return path
}

func effortRouteContext(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "context.json")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRouteDispatchEffortOverrideJSON(t *testing.T) {
	policy := effortRoutePolicy(t)
	contextPath := effortRouteContext(t, `{"reasons":["foundational-invariants"],"rationale":"specified floor"}`)
	for _, value := range []string{"medium", "high"} {
		t.Run(value, func(t *testing.T) {
			code, out := captureRouteStdout(t, func() int {
				return cmdRouteDispatch(context.Background(), []string{"--policy=" + policy, "--role=planning", "--context-file=" + contextPath, "--effort-override=" + value})
			})
			if code != 0 {
				t.Fatalf("code=%d, output=%s", code, out)
			}
			var got map[string]any
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatal(err)
			}
			want := map[string]any{"profile_ref": "astra", "requested": value, "applied": true, "changed": value != "high", "from": "high", "to": value, "final_effort": "high"}
			if !reflect.DeepEqual(got["effort_override"], want) {
				t.Fatalf("override = %#v, want %#v", got["effort_override"], want)
			}
			var decision routing.ReasoningDecision
			if err := json.Unmarshal(out, &decision); err != nil {
				t.Fatal(err)
			}
			if decision.Profile.ReasoningEffort != "high" || decision.FallbackChain[0].Profile.ReasoningEffort != "high" || decision.Context.EffortOverride == nil || *decision.Context.EffortOverride != value {
				t.Fatalf("decision = %s", out)
			}
			wantFloors := []routing.EffortFloorApplication{{ProfileRef: "opus", Reasons: []string{"foundational-invariants"}, From: "medium", To: "high"}}
			if value == "medium" {
				wantFloors = append([]routing.EffortFloorApplication{{ProfileRef: "astra", Reasons: []string{"foundational-invariants"}, From: "medium", To: "high"}}, wantFloors...)
			}
			if !reflect.DeepEqual(decision.EffortFloorsApplied, wantFloors) {
				t.Fatalf("floors = %+v", decision.EffortFloorsApplied)
			}
		})
	}
}

func TestRouteDispatchEffortOverrideContextPrecedence(t *testing.T) {
	policy := effortRoutePolicy(t)
	for _, tc := range []struct{ name, context, flag, want string }{
		{"context-only", `{"effort_override":"medium"}`, "", "medium"},
		{"cli-wins", `{"effort_override":"medium"}`, "xhigh", "xhigh"},
		{"cli-replaces-invalid", `{"effort_override":"invalid"}`, "low", "low"},
		{"null", `{"effort_override":null}`, "", "high"},
		{"omitted", `{}`, "", "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"--policy=" + policy, "--role=planning", "--context-file=" + effortRouteContext(t, tc.context)}
			if tc.flag != "" {
				args = append(args, "--effort-override="+tc.flag)
			}
			code, out := captureRouteStdout(t, func() int { return cmdRouteDispatch(context.Background(), args) })
			if code != 0 {
				t.Fatalf("code=%d, output=%s", code, out)
			}
			var got routing.ReasoningDecision
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatal(err)
			}
			if got.Profile.ReasoningEffort != tc.want || got.FallbackChain[0].Profile.ReasoningEffort != "medium" {
				t.Fatalf("decision = %s", out)
			}
			if tc.name == "null" || tc.name == "omitted" {
				if bytes.Contains(out, []byte(`"effort_override"`)) {
					t.Fatalf("absent override serialized: %s", out)
				}
			} else if got.EffortOverride == nil || got.EffortOverride.Requested != tc.want {
				t.Fatalf("receipt = %s", out)
			}
		})
	}
}

func TestRouteDispatchEffortOverrideRejectsInvalidUsage(t *testing.T) {
	policy := effortRoutePolicy(t)
	for _, tc := range []struct {
		name string
		args []string
		code int
	}{
		{"bare", []string{"--role=planning", "--effort-override"}, 3},
		{"empty", []string{"--role=planning", "--effort-override="}, 3},
		{"unknown", []string{"--role=planning", "--effort-override=extreme"}, 1},
		{"no-role", []string{"--effort-override=high"}, 3},
		{"tier", []string{"--tier=astra", "--effort-override=high"}, 3},
		{"type", []string{"--type=review", "--effort-override=high"}, 3},
		{"positional-tier", []string{"astra", "--effort-override=high"}, 3},
		{"empty-context", []string{"--role=planning", "--context-file=" + effortRouteContext(t, `{"effort_override":""}`)}, 1},
		{"strict-context", []string{"--role=planning", "--context-file=" + effortRouteContext(t, `{"effort_overrid":"high"}`)}, 3},
		{"all-excluded", []string{"--role=planning", "--effort-override=high", "--context-file=" + effortRouteContext(t, `{"available_models":[]}`)}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out := captureRouteStdout(t, func() int {
				return cmdRouteDispatch(context.Background(), append([]string{"--policy=" + policy}, tc.args...))
			})
			if code != tc.code || len(out) != 0 {
				t.Fatalf("code=%d, want %d; output=%s", code, tc.code, out)
			}
		})
	}
}

func captureRouteStdout(t *testing.T, fn func() int) (int, []byte) {
	t.Helper()
	readEnd, writeEnd, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	os.Stdout = writeEnd
	code := fn()
	_ = writeEnd.Close()
	os.Stdout = oldStdout
	out, err := io.ReadAll(readEnd)
	_ = readEnd.Close()
	if err != nil {
		t.Fatal(err)
	}
	return code, out
}

func stringValue(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func TestRouteDispatchRoleJSON(t *testing.T) {
	dir := t.TempDir()
	configDir := filepath.Join(dir, "config")
	if err := os.Mkdir(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	config := `
dispatch:
  model_aliases:
    fable: claude-fable-5-1
  roles:
    deep-execution: deep-astra
    validation: fable-review
  tiers:
    fable-review:
      backend: claude
      model: fable
      fallbacks: [deep-sol]
    deep-astra:
      role: deep-execution
      backend: codex
      model: gpt-6-astra
      reasoning_effort: high
      service_tier: standard
      minimum_codex_version: 0.153.1
      fallbacks: [deep-sol]
    deep-sol:
      role: deep-execution
      backend: codex
      model: gpt-6-sol
      reasoning_effort: xhigh
      service_tier: standard
`
	if err := os.WriteFile(filepath.Join(configDir, "routing.yaml"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}

	oldDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chdir(oldDir)
		flagJSON = false
	})
	flagJSON = true

	readEnd, writeEnd, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	os.Stdout = writeEnd
	code := cmdRouteDispatch(context.Background(), []string{"--policy=" + filepath.Join(configDir, "routing.yaml"), "--role=deep-execution"})
	_ = writeEnd.Close()
	os.Stdout = oldStdout
	out, err := io.ReadAll(readEnd)
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 {
		t.Fatalf("cmdRouteDispatch code = %d, want 0; output=%s", code, out)
	}
	if bytes.Contains(out, []byte(`"calibration"`)) {
		t.Fatalf("omitted calibration changed role JSON: %s", out)
	}

	var got routing.ResolvedDispatch
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal output %q: %v", out, err)
	}
	if got.RequestedRole != "deep-execution" || got.ProfileRef != "deep-astra" {
		t.Errorf("resolved identity = %q/%q, want deep-execution/deep-astra", got.RequestedRole, got.ProfileRef)
	}
	if got.Profile.Model != "gpt-6-astra" || got.Profile.ReasoningEffort != "high" {
		t.Errorf("profile = %#v, want Astra/high", got.Profile)
	}
	if len(got.FallbackChain) != 1 || got.FallbackChain[0].Profile.Model != "gpt-6-sol" {
		t.Errorf("fallback chain = %#v, want one Sol fallback", got.FallbackChain)
	}
	readEnd, writeEnd, err = os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = writeEnd
	code = cmdRouteDispatch(context.Background(), []string{"--policy=" + filepath.Join(configDir, "routing.yaml"), "--role=validation", "--producer-identity=anthropic/claude-fable-5-1[1m]"})
	_ = writeEnd.Close()
	os.Stdout = oldStdout
	out, err = io.ReadAll(readEnd)
	_ = readEnd.Close()
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 {
		t.Fatalf("validation code = %d; output=%s", code, out)
	}
	got = routing.ResolvedDispatch{}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got.Profile.Model != "gpt-6-sol" || got.ProducerModel != "claude-fable-5-1" || len(got.Excluded) != 1 {
		t.Fatalf("CLI did not enforce canonical separation: %#v", got)
	}
}

func TestRouteModelCalibrationJSONAndOmittedCompatibility(t *testing.T) {
	dir := t.TempDir()
	policy := filepath.Join(dir, "routing.yaml")
	calibration := filepath.Join(dir, "calibration.json")
	if err := os.WriteFile(policy, []byte("subagents:\n  defaults:\n    model: sonnet\ncalibration:\n  mode: enforce\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(calibration, []byte(`{"schema_version":2,"agents":{"worker":{"recommended_model":"haiku","confidence":0.9,"evidence_sessions":3,"propagation_eligible":true}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { flagJSON = false })
	flagJSON = true

	code, out := captureRouteStdout(t, func() int {
		return cmdRouteModel(context.Background(), []string{"--policy=" + policy, "--agent=worker"})
	})
	if code != 0 || bytes.Contains(out, []byte(`"calibration"`)) {
		t.Fatalf("omitted artifact changed JSON: code=%d out=%s", code, out)
	}
	var legacy map[string]string
	if err := json.Unmarshal(out, &legacy); err != nil || legacy["model"] != "sonnet" {
		t.Fatalf("legacy JSON = %s, %v", out, err)
	}

	code, out = captureRouteStdout(t, func() int {
		return cmdRouteModel(context.Background(), []string{"--policy=" + policy, "--agent=worker", "--calibration=" + calibration})
	})
	if code != 0 {
		t.Fatalf("calibrated route code=%d out=%s", code, out)
	}
	var got struct {
		Model       string                      `json:"model"`
		Calibration routing.CalibrationMetadata `json:"calibration"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got.Model != "haiku" || got.Calibration.Disposition != "applied" || got.Calibration.SHA256 == nil || got.Calibration.SchemaVersion == nil {
		t.Fatalf("calibrated JSON = %#v", got)
	}
}

func TestRouteBatchCalibrationPreservesTextAndNestsJSONMetadata(t *testing.T) {
	dir := t.TempDir()
	policy := filepath.Join(dir, "routing.yaml")
	calibration := filepath.Join(dir, "calibration.json")
	if err := os.WriteFile(policy, []byte("subagents:\n  defaults:\n    model: sonnet\ncalibration:\n  mode: enforce\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(calibration, []byte(`{"schema_version":3,"skills":{"kept":true},"agents":{"one":{"recommended_model":"haiku","confidence":0.9,"evidence_sessions":3,"propagation_eligible":true},"two":{"recommended_model":"opus","confidence":0.9,"evidence_sessions":3,"propagation_eligible":true}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { flagJSON = false })

	flagJSON = false
	code, out := captureRouteStdout(t, func() int {
		return cmdRouteBatch(context.Background(), []string{"--policy=" + policy, "--calibration=" + calibration, "one", "two"})
	})
	if code != 0 || string(out) != "one\thaiku\ntwo\topus\n" {
		t.Fatalf("batch text changed: code=%d out=%q", code, out)
	}

	flagJSON = true
	code, out = captureRouteStdout(t, func() int {
		return cmdRouteBatch(context.Background(), []string{"--policy=" + policy, "one", "two"})
	})
	var legacy map[string]string
	if err := json.Unmarshal(out, &legacy); err != nil || code != 0 || legacy["one"] != "sonnet" || bytes.Contains(out, []byte(`"models"`)) {
		t.Fatalf("omitted calibration changed batch JSON: code=%d out=%s err=%v", code, out, err)
	}

	code, out = captureRouteStdout(t, func() int {
		return cmdRouteBatch(context.Background(), []string{"--policy=" + policy, "--calibration=" + calibration, "one", "two"})
	})
	var got struct {
		Models      map[string]string                      `json:"models"`
		Calibration map[string]routing.CalibrationMetadata `json:"calibration"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if code != 0 || got.Models["one"] != "haiku" || got.Calibration["two"].Disposition != "applied" {
		t.Fatalf("batch JSON: code=%d got=%#v", code, got)
	}
}

func TestRouteRecordRejectsInvalidCrossLabReorderJSON(t *testing.T) {
	for _, raw := range []string{
		`{not valid json`,
		`null`,
		`{}`,
		`{"from":[],"to":[]}`,
		`{"from":["a","b"],"to":["a"]}`,       // not a permutation: different length
		`{"from":["a","b"],"to":["a","c"]}`,   // not a permutation: different elements
		`{"from":["a"],"to":["a"],"frm":[1]}`, // unknown field
		`{"from":["a"],"to":["a"]}}`,          // trailing "}": dec.More() doesn't see this
		`{"from":["a"],"to":["a"]}]`,          // trailing "]": dec.More() doesn't see this
		`{"from":["a"],"to":["a"]} {"from":["a"],"to":["a"]}`, // trailing second value
	} {
		raw := raw
		t.Run(raw, func(t *testing.T) {
			code, _ := captureRouteStdout(t, func() int {
				return cmdRouteRecord(context.Background(), []string{
					"--agent=fd-safety", "--model=opus", "--rule=override",
					"--cross-lab-reorder=" + raw,
				})
			})
			if code != 3 {
				t.Fatalf("expected exit 3 for --cross-lab-reorder=%s, got %d", raw, code)
			}
		})
	}
}

func TestRouteRecordPersistsAndReadsBackCrossLabReorder(t *testing.T) {
	setupCommandMetadataDB(t)
	code, _ := captureRouteStdout(t, func() int {
		return cmdRouteRecord(context.Background(), []string{
			"--agent=fd-safety", "--model=claude-opus-5", "--rule=cross_lab_first",
			`--cross-lab-reorder={"from":["opus","sonnet","sol","kimi"],"to":["sol","opus","sonnet","kimi"]}`,
		})
	})
	if code != 0 {
		t.Fatalf("cmdRouteRecord rc = %d", code)
	}

	d, err := openDB()
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	decisions, err := routing.NewDecisionStore(d.SqlDB()).List(context.Background(), routing.ListDecisionOpts{Agent: "fd-safety"})
	if err != nil {
		t.Fatal(err)
	}
	if len(decisions) != 1 || decisions[0].ContextJSON == nil {
		t.Fatalf("decisions = %#v", decisions)
	}
	var context struct {
		CrossLabReorder routing.CandidateReorder `json:"cross_lab_reorder"`
	}
	if err := json.Unmarshal([]byte(*decisions[0].ContextJSON), &context); err != nil {
		t.Fatalf("unmarshal context_json: %v", err)
	}
	if want := []string{"sol", "opus", "sonnet", "kimi"}; len(context.CrossLabReorder.To) != len(want) || context.CrossLabReorder.To[0] != want[0] {
		t.Fatalf("cross_lab_reorder.to = %#v, want %#v", context.CrossLabReorder.To, want)
	}
	if len(context.CrossLabReorder.From) != 4 || context.CrossLabReorder.From[0] != "opus" {
		t.Fatalf("cross_lab_reorder.from = %#v", context.CrossLabReorder.From)
	}
}

func TestRouteRoleCalibrationIsDiagnosticOnly(t *testing.T) {
	dir := t.TempDir()
	policy := filepath.Join(dir, "routing.yaml")
	contextPath := filepath.Join(dir, "context.json")
	calibration := filepath.Join(dir, "calibration.json")
	config := `
reasoning:
  frontier_models: [gpt-6-astra]
  frontier_reasons: [foundational-invariants]
  dual_review_reasons: [foundational-invariants]
dispatch:
  roles: {frontier-planning: astra}
  tiers:
    astra: {role: frontier-planning, backend: codex, model: gpt-6-astra, reasoning_effort: xhigh, service_tier: standard}
calibration: {mode: enforce}
`
	for path, body := range map[string]string{
		policy:      config,
		contextPath: `{"reasons":["foundational-invariants"],"rationale":"shared invariant"}`,
		calibration: `{"schema_version":2,"agents":{"planning":{"recommended_model":"haiku","confidence":0.9,"evidence_sessions":3,"propagation_eligible":true}}}`,
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { flagJSON = false })
	flagJSON = true
	code, out := captureRouteStdout(t, func() int {
		return cmdRouteDispatch(context.Background(), []string{"--policy=" + policy, "--role=planning", "--context-file=" + contextPath, "--calibration=" + calibration})
	})
	if code != 0 {
		t.Fatalf("role code=%d out=%s", code, out)
	}
	var got routing.ReasoningDecision
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got.Profile.Model != "gpt-6-astra" || got.Calibration == nil || got.Calibration.Disposition != "static" || got.Calibration.SelectedArm != nil || stringValue(got.Calibration.FallbackReason) != "unsupported_artifact_kind_for_role" {
		t.Fatalf("role calibration escaped diagnostics: %#v", got)
	}
}

func minimumRoutePolicy(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "routing.yaml")
	policy := `reasoning:
  frontier_models: [gpt-6.3-astra, gpt-6-astra, claude-opus-5]
  frontier_reasons: [foundational-invariants]
dispatch:
  effort_floors: {foundational-invariants: xhigh}
  role_effort_minimums: {design-author: xhigh, deep-execution: medium}
  roles: {design-author: design-author-astra, planning: astra, frontier-planning: astra, deep-execution: astra}
  tiers:
    design-author-astra: {backend: codex, model: gpt-6.3-astra, reasoning_effort: xhigh, fallbacks: []}
    astra: {backend: codex, model: gpt-6-astra, reasoning_effort: high, fallbacks: [opus]}
    opus: {backend: claude, model: claude-opus-5, reasoning_effort: medium}
`
	if err := os.WriteFile(path, []byte(policy), 0600); err != nil {
		t.Fatal(err)
	}
	oldJSON := flagJSON
	flagJSON = true
	t.Cleanup(func() { flagJSON = oldJSON })
	return path
}

// A direct route dispatch refuses an override below the role's declared
// minimum, with and without classification reasons whose floor would raise it.
func TestRouteDispatchRefusesOverrideBelowRoleMinimum(t *testing.T) {
	policy := minimumRoutePolicy(t)
	for _, ctx := range []string{`{"reasons":[]}`, `{"reasons":["foundational-invariants"],"rationale":"floored"}`} {
		for _, value := range []string{"low", "medium", "high"} {
			for _, via := range []string{"flag", "context"} {
				t.Run(value+"/"+via+"/"+ctx, func(t *testing.T) {
					content := ctx
					args := []string{"--policy=" + policy, "--role=design-author"}
					if via == "flag" {
						args = append(args, "--effort-override="+value)
					} else {
						content = ctx[:len(ctx)-1] + `,"effort_override":"` + value + `"}`
					}
					args = append(args, "--context-file="+effortRouteContext(t, content))
					code, out := captureRouteStdout(t, func() int { return cmdRouteDispatch(context.Background(), args) })
					if code != 1 || len(out) != 0 {
						t.Fatalf("code=%d, output=%s", code, out)
					}
				})
			}
		}
	}
}

func TestRouteDispatchRoleMinimumAllowsEqualAndHigher(t *testing.T) {
	policy := minimumRoutePolicy(t)
	for _, tc := range []struct{ role, override, context, want string }{
		{"design-author", "xhigh", `{"reasons":[]}`, "xhigh"},
		{"design-author", "xhigh", `{"reasons":["foundational-invariants"],"rationale":"floored"}`, "xhigh"},
		{"design-author", "", `{"reasons":[]}`, "xhigh"},
		{"deep-execution", "medium", `{"reasons":[]}`, "medium"},
		{"deep-execution", "xhigh", `{"reasons":[]}`, "xhigh"},
	} {
		t.Run(tc.role+"/"+tc.override+"/"+tc.context, func(t *testing.T) {
			args := []string{"--policy=" + policy, "--role=" + tc.role, "--context-file=" + effortRouteContext(t, tc.context)}
			if tc.override != "" {
				args = append(args, "--effort-override="+tc.override)
			}
			code, out := captureRouteStdout(t, func() int { return cmdRouteDispatch(context.Background(), args) })
			if code != 0 {
				t.Fatalf("code=%d, output=%s", code, out)
			}
			var got routing.ReasoningDecision
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatal(err)
			}
			if got.Profile.ReasoningEffort != tc.want {
				t.Fatalf("decision = %s", out)
			}
		})
	}
	code, _ := captureRouteStdout(t, func() int {
		return cmdRouteDispatch(context.Background(), []string{"--policy=" + policy, "--role=deep-execution", "--effort-override=low"})
	})
	if code == 0 {
		t.Fatal("deep-execution accepted an override below its medium minimum")
	}
}

// Roles without a declared minimum keep the existing override behaviour.
func TestRouteDispatchRoleMinimumLeavesOrdinaryRolesUnchanged(t *testing.T) {
	for _, policy := range []string{effortRoutePolicy(t), minimumRoutePolicy(t)} {
		code, out := captureRouteStdout(t, func() int {
			return cmdRouteDispatch(context.Background(), []string{"--policy=" + policy, "--role=planning", "--effort-override=low"})
		})
		if code != 0 {
			t.Fatalf("code=%d, output=%s", code, out)
		}
		var got routing.ReasoningDecision
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatal(err)
		}
		if got.Profile.ReasoningEffort != "low" || len(got.FallbackChain) != 1 || got.FallbackChain[0].Profile.ReasoningEffort != "medium" {
			t.Fatalf("decision = %s", out)
		}
	}
}

func TestRouteCapabilitiesJSONAndText(t *testing.T) {
	oldJSON := flagJSON
	t.Cleanup(func() { flagJSON = oldJSON })

	wantCaps := []string{
		"dispatch_models",
		"forbidden_model_enforcement",
		"model_aliases",
		"producer_lab_exclusion",
		"role_effort_minimums",
	}

	t.Run("global-json-flag", func(t *testing.T) {
		flagJSON = true
		code, out := captureRouteStdout(t, func() int {
			return cmdRoute(context.Background(), []string{"capabilities"})
		})
		if code != 0 {
			t.Fatalf("code=%d, output=%s", code, out)
		}
		var got routing.CapabilitiesResponse
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatalf("unmarshal %q: %v", out, err)
		}
		if got.SchemaVersion != 1 || !reflect.DeepEqual(got.Capabilities, wantCaps) {
			t.Fatalf("got = %+v, want schema_version=1 capabilities=%v", got, wantCaps)
		}
	})

	t.Run("subcommand-json-flag", func(t *testing.T) {
		flagJSON = false
		code, out := captureRouteStdout(t, func() int {
			return cmdRoute(context.Background(), []string{"capabilities", "--json"})
		})
		if code != 0 {
			t.Fatalf("code=%d, output=%s", code, out)
		}
		var got routing.CapabilitiesResponse
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatalf("unmarshal %q: %v", out, err)
		}
		if got.SchemaVersion != 1 || !reflect.DeepEqual(got.Capabilities, wantCaps) {
			t.Fatalf("got = %+v, want schema_version=1 capabilities=%v", got, wantCaps)
		}
	})

	t.Run("text-output", func(t *testing.T) {
		flagJSON = false
		code, out := captureRouteStdout(t, func() int {
			return cmdRoute(context.Background(), []string{"capabilities"})
		})
		if code != 0 {
			t.Fatalf("code=%d, output=%s", code, out)
		}
		want := "dispatch_models\nforbidden_model_enforcement\nmodel_aliases\nproducer_lab_exclusion\nrole_effort_minimums\n"
		if string(out) != want {
			t.Fatalf("text output = %q, want %q", string(out), want)
		}
	})

	t.Run("rejects-unknown-flag-and-positionals", func(t *testing.T) {
		flagJSON = false
		if code, _ := captureRouteStdout(t, func() int {
			return cmdRoute(context.Background(), []string{"capabilities", "--bogus"})
		}); code != 3 {
			t.Fatalf("unknown flag code=%d, want 3", code)
		}
		if code, _ := captureRouteStdout(t, func() int {
			return cmdRoute(context.Background(), []string{"capabilities", "extra"})
		}); code != 3 {
			t.Fatalf("positional arg code=%d, want 3", code)
		}
	})
}

func TestRouteDispatchCatalogAndRequiredCapabilities(t *testing.T) {
	oldJSON := flagJSON
	flagJSON = true
	t.Cleanup(func() { flagJSON = oldJSON })

	t.Run("catalog-policy-resolves-and-inherits-min-cli", func(t *testing.T) {
		policy := filepath.Join(t.TempDir(), "routing.yaml")
		body := `reasoning:
  frontier_models: [openai_frontier]
  frontier_reasons: [foundational-invariants]
dispatch:
  required_capabilities: [dispatch_models, forbidden_model_enforcement, model_aliases, role_effort_minimums]
  models:
    gpt-6.4-astra:
      lab: openai
      backend: codex
      efforts: [low, medium, high, xhigh, persistent]
      min_cli: "0.185.0"
      status: active
    gpt-6.2-astra:
      lab: openai
      backend: codex
      status: forbidden
  model_aliases:
    openai_frontier: gpt-6.4-astra
  effort_floors: {foundational-invariants: high}
  role_effort_minimums: {deep-execution: xhigh}
  roles: {deep-execution: deep-astra}
  tiers:
    deep-astra: {backend: codex, model: openai_frontier, reasoning_effort: persistent}
`
		if err := os.WriteFile(policy, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		ctxPath := effortRouteContext(t, `{"reasons":["foundational-invariants"],"rationale":"catalog test"}`)
		code, out := captureRouteStdout(t, func() int {
			return cmdRouteDispatch(context.Background(), []string{"--policy=" + policy, "--role=deep-execution", "--context-file=" + ctxPath})
		})
		if code != 0 {
			t.Fatalf("code=%d, output=%s", code, out)
		}
		var got routing.ReasoningDecision
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatal(err)
		}
		if got.Profile.Model != "gpt-6.4-astra" || got.Profile.ReasoningEffort != "persistent" || got.Profile.MinimumCodexVersion != "0.185.0" {
			t.Fatalf("profile = %+v", got.Profile)
		}
	})

	t.Run("unknown-required-capability-fails-closed", func(t *testing.T) {
		policy := filepath.Join(t.TempDir(), "routing.yaml")
		body := `dispatch:
  required_capabilities: [dispatch_models, unknown_cap_xyz]
  roles: {planning: astra}
  tiers:
    astra: {backend: codex, model: gpt-6.3-astra, reasoning_effort: high}
`
		if err := os.WriteFile(policy, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out := captureRouteStdout(t, func() int {
			return cmdRouteDispatch(context.Background(), []string{"--policy=" + policy, "--role=planning"})
		})
		if code != 2 || len(out) != 0 {
			t.Fatalf("code=%d, want 2; output=%s", code, out)
		}
	})

	t.Run("forbidden-fallback-fails-closed", func(t *testing.T) {
		policy := filepath.Join(t.TempDir(), "routing.yaml")
		body := `dispatch:
  models:
    gpt-6.3-astra: {lab: openai, backend: codex, efforts: [low, medium, high, xhigh], status: active}
    gpt-6.2-sol:   {lab: openai, backend: codex, status: forbidden}
  roles: {planning: astra}
  tiers:
    astra: {backend: codex, model: gpt-6.3-astra, reasoning_effort: high, fallbacks: [bad]}
    bad:   {backend: codex, model: gpt-6.2-sol, reasoning_effort: high}
`
		if err := os.WriteFile(policy, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out := captureRouteStdout(t, func() int {
			return cmdRouteDispatch(context.Background(), []string{"--policy=" + policy, "--role=planning"})
		})
		if code != 2 || len(out) != 0 {
			t.Fatalf("code=%d, want 2; output=%s", code, out)
		}
	})

	t.Run("forbidden-subagent-override-fails-closed-across-model-batch-table", func(t *testing.T) {
		policy := filepath.Join(t.TempDir(), "routing.yaml")
		body := `subagents:
  defaults: {model: sonnet}
  overrides:
    worker: claude-haiku-4-5
dispatch:
  models:
    claude-haiku-4-5:  {lab: anthropic, backend: claude, status: forbidden}
    claude-sonnet-5-5: {lab: anthropic, backend: claude, status: active}
  model_aliases:
    sonnet: claude-sonnet-5-5
`
		if err := os.WriteFile(policy, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if code, out := captureRouteStdout(t, func() int {
			return cmdRouteModel(context.Background(), []string{"--policy=" + policy, "--agent=worker"})
		}); code != 2 || len(out) != 0 {
			t.Fatalf("route model code=%d, want 2; output=%s", code, out)
		}
		if code, out := captureRouteStdout(t, func() int {
			return cmdRouteBatch(context.Background(), []string{"--policy=" + policy, "worker"})
		}); code != 2 || len(out) != 0 {
			t.Fatalf("route batch code=%d, want 2; output=%s", code, out)
		}
		if code, out := captureRouteStdout(t, func() int {
			return cmdRouteTable(context.Background(), []string{"--policy=" + policy})
		}); code != 2 || len(out) != 0 {
			t.Fatalf("route table code=%d, want 2; output=%s", code, out)
		}
	})
}
