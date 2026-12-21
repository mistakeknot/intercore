package routing

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Source qualification is opt-in so ordinary builds need no operator files.
// The byte pins also cover every comment, authority source and immutable rule.
func TestPickPolicySources(t *testing.T) {
	dir := os.Getenv("IC_PICK_POLICY_DIR")
	if dir == "" {
		t.Skip("set IC_PICK_POLICY_DIR to the parent of the versioned policy directories")
	}
	sources := map[string]string{}
	for version, pin := range map[string]string{
		"1.3": "1e11f9a43eb18f47e44fa70150bc016608518179a3be66272c9a4288619ef185",
		"1.4": "af1f467993b65f0ba5dd52933c8a547eaa154af32d1dc804cf3f5de598f99b80",
		"1.5": "67dcda68e97ec843c7e94e50e01346259f6ca8f4ee5b4c40857a845d2cda8a92",
		"1.6": PickPolicySHA256,
	} {
		data, err := os.ReadFile(filepath.Join(dir, "policy-v"+version, "fleet-policy.yaml"))
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != pin {
			t.Fatalf("policy %s unavailable or changed", version)
		}
		sources[version] = string(data)
	}
	old, newer := row{}, row{}
	if yaml.Unmarshal([]byte(sources["1.5"]), &old) != nil || yaml.Unmarshal([]byte(sources["1.6"]), &newer) != nil {
		t.Fatal("bad policy YAML")
	}
	if _, err := os.Stat(filepath.Join(dir, "policy-v1.6", "approval.json")); err != nil || newer["schema_version"] != "1.6" || newer["supersedes"] != "policy-v1.5" || newer["status"] != "ratified" || newer["operator_ratification_utc"] == nil {
		t.Fatal("missing ratification")
	}
	auth := object(newer["authority_sources"])
	for _, key := range []string{"adaptive_pace_quota_routing", "pollard_dual_lab_design_review"} {
		if auth[key] == nil {
			t.Error(key)
		}
		delete(auth, key)
	}
	for _, key := range []string{"hard_invariants", "escalation_boundary", "hold_management"} {
		block := func(version string) string {
			_, body, ok := strings.Cut(sources[version], "\n"+key+":\n")
			if !ok {
				t.Fatal(key)
			}
			return strings.SplitN(body, "\n\n", 2)[0]
		}
		if block("1.5") != block("1.6") {
			t.Error(key)
		}
	}
	if len(newer["hard_invariants"].([]any)) != 7 {
		t.Error("invariants")
	}
	lines := strings.Split(sources["1.6"], "\n")
	for _, line := range strings.Split(sources["1.5"], "\n")[10:] {
		i := slices.Index(lines, line)
		if i < 0 {
			t.Fatal("body changed beyond insertions")
		}
		lines = lines[i+1:]
	}
	forbidden := []any{"gpt-6.2-astra", "gpt-6.2-sol"}
	for section, key := range map[string]string{"execution_routing": "forbidden_models_primary_and_fallback", "private_builds": "forbidden_primary_models"} {
		if !reflect.DeepEqual(object(newer[section])[key], forbidden) {
			t.Error(section)
		}
	}
	reserves := object(newer["review_reserves"])
	rules := object(reserves["adaptive_pace_routing"])
	guards := object(rules["guards"])
	providers := object(reserves["providers"])
	claude := object(providers["claude"])
	if guards["cross_lab_review_required"] != true || guards["same_lab_fallback_allowed"] != false || guards["no_eligible_cross_lab_reviewer_disposition"] != "hold" || guards["paid_overage_allowed"] != false {
		t.Error("guards")
	}
	postures := object(rules["postures"])
	for _, p := range postures {
		for _, v := range object(p) {
			if list, ok := v.([]any); ok {
				for _, f := range forbidden {
					if slices.Contains(list, f) {
						t.Error("forbidden seat")
					}
				}
			}
		}
	}
	if claude["extra_usage_required"] != "rejected" || claude["pool_floor_points"] != 30 || claude["pool_scale_points"] != 300 || object(providers["codex"])["floor_points"] != 10 || rules["hard_floor_remaining_weekly_pct"] != 10 || object(postures[hardFloor])["remaining_weekly_pct_at_or_below"] != 10 {
		t.Error("reserve floors")
	}
	pool := object(object(rules["five_hour_burst_damper"])["claude_pool"])
	if pool["floor_comparison_requires_every_expected_member"] != true || pool["any_expected_member_reading_missing"] != "pooled_balance_and_clock_unknown" {
		t.Error("pool")
	}
	if !slices.Contains(object(rules["window_support"])["five_hour_required_by_existing_floor"].([]any), any("google_neon")) {
		t.Error("required window")
	}
	for _, key := range []string{"schema_version", "status", "updated_utc", "operator_ratification_utc", "supersedes"} {
		newer[key] = old[key]
	}
	delete(reserves, "adaptive_pace_routing")
	if !reflect.DeepEqual(old, newer) {
		t.Fatal("unrelated policy drift, including confinement or reserves")
	}
}
