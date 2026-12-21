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
		t.Skip("set IC_PICK_POLICY_DIR to policy-v1.8 or its parent")
	}
	if filepath.Base(dir) == "policy-v1.8" {
		dir = filepath.Dir(filepath.Clean(dir))
	}
	sources := map[string]string{}
	for version, pin := range map[string]string{
		"1.3": "1e11f9a43eb18f47e44fa70150bc016608518179a3be66272c9a4288619ef185",
		"1.4": "af1f467993b65f0ba5dd52933c8a547eaa154af32d1dc804cf3f5de598f99b80",
		"1.5": "67dcda68e97ec843c7e94e50e01346259f6ca8f4ee5b4c40857a845d2cda8a92",
		"1.6": "34005a9998f2460186916f36ed11fbb5ca1bad1d882d907d1bfc979937d7581b",
		"1.7": "e80848efe387606274aff652b33058a1dfefe300ac54126346422b7e3b7a0d44",
		"1.8": PickPolicySHA256,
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
	checkPickPolicyParity(t, dir, sources)
	checkNeonReserveParity(t, dir, sources)
}

func checkNeonReserveParity(t *testing.T, dir string, sources map[string]string) {
	t.Helper()
	prev, current := row{}, row{}
	if yaml.Unmarshal([]byte(sources["1.7"]), &prev) != nil || yaml.Unmarshal([]byte(sources["1.8"]), &current) != nil {
		t.Fatal("bad policy YAML")
	}
	if _, err := os.Stat(filepath.Join(dir, "policy-v1.8", "approval.json")); err != nil ||
		current["schema_version"] != "1.8" || current["supersedes"] != "policy-v1.7" ||
		current["status"] != "ratified" || current["operator_ratification_utc"] != "2026-12-21T16:40:00Z" {
		t.Fatal("missing v1.8 ratification")
	}
	for _, key := range []string{"schema_version", "updated_utc", "operator_ratification_utc", "supersedes"} {
		current[key] = prev[key]
	}
	delete(object(current["authority_sources"]), "neon_reserve_parity_with_codex")
	deductions := func(policy row) row {
		providers := object(object(policy["review_reserves"])["providers"])
		return object(object(providers["google_neon"])["deductions_per_window_points"])
	}
	before, after := deductions(prev), deductions(current)
	for _, key := range []string{"lag_points", "review_allowance_points"} {
		if before[key] != 10 || after[key] != 0 {
			t.Fatalf("unexpected Neon deduction: %s", key)
		}
		after[key] = before[key]
	}
	if !reflect.DeepEqual(prev, current) {
		t.Fatal("policy drift beyond Neon reserve parity")
	}
}

// Compare fresh copies because the historical v1.5 -> v1.6 checks normalize
// their inputs. Native provider parity must leave picker rules unchanged.
func checkPickPolicyParity(t *testing.T, dir string, sources map[string]string) {
	t.Helper()
	prev, current := row{}, row{}
	if yaml.Unmarshal([]byte(sources["1.6"]), &prev) != nil || yaml.Unmarshal([]byte(sources["1.7"]), &current) != nil {
		t.Fatal("bad policy YAML")
	}
	if _, err := os.Stat(filepath.Join(dir, "policy-v1.7", "approval.json")); err != nil ||
		current["schema_version"] != "1.7" || current["supersedes"] != "policy-v1.6" ||
		current["status"] != "ratified" || current["operator_ratification_utc"] != "2026-12-21T01:39:00Z" {
		t.Fatal("missing v1.7 ratification")
	}
	for _, key := range []string{"schema_version", "updated_utc", "operator_ratification_utc", "supersedes"} {
		current[key] = prev[key]
	}
	delete(object(current["authority_sources"]), "provider_data_parity_neon_codex_claude")
	review := func(policy row) row {
		return object(object(policy["governance_custody"])["t3_native_independent_review"])
	}
	const scan = "require_scanned_executor_for_private_neon"
	if review(prev)[scan] != true || review(current)[scan] != false {
		t.Fatal("unexpected native review scan policy")
	}
	delete(review(prev), scan)
	delete(review(current), scan)
	before, after := object(prev["execution_routing"]), object(current["execution_routing"])
	delete(before, "native_t3_neon_private_repo_exception")
	delete(after, "native_t3_neon_private_repo_exception")
	delete(before, "native_t3_antigravity_neon_default_for_non_sensitive")
	delete(after, "native_t3_antigravity_neon_default_for_routine_execution")
	delete(after, "provider_data_and_execution_parity")
	guards := func(policy row) row {
		return object(object(object(policy["review_reserves"])["adaptive_pace_routing"])["guards"])
	}
	if guards(prev)["neon_confinement_and_input_scan_unchanged"] != true || guards(current)["provider_data_confinement_parity"] != true {
		t.Fatal("unexpected provider parity guards")
	}
	delete(guards(prev), "neon_confinement_and_input_scan_unchanged")
	delete(guards(current), "provider_data_confinement_parity")
	if !reflect.DeepEqual(prev, current) {
		t.Fatal("policy drift beyond native provider parity")
	}
}
