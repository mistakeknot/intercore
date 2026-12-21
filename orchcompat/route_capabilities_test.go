package orchcompat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestRouteCapabilitiesBinaryCLI(t *testing.T) {
	s := newSandbox(t)
	wantCaps := []string{
		"dispatch_models",
		"forbidden_model_enforcement",
		"model_aliases",
		"producer_lab_exclusion",
		"role_effort_minimums",
	}

	for _, args := range [][]string{
		{"route", "capabilities", "--json"},
		{"--json", "route", "capabilities"},
	} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			res := s.exec(nil, s.cwd, args...)
			if res.Code != 0 {
				t.Fatalf("exit=%d stderr=%q", res.Code, res.Stderr)
			}
			var got struct {
				Capabilities  []string `json:"capabilities"`
				SchemaVersion int      `json:"schema_version"`
			}
			if err := json.Unmarshal([]byte(res.Stdout), &got); err != nil {
				t.Fatalf("invalid json %q: %v", res.Stdout, err)
			}
			if got.SchemaVersion != 1 || !reflect.DeepEqual(got.Capabilities, wantCaps) {
				t.Fatalf("got = %+v, want schema_version=1 capabilities=%v", got, wantCaps)
			}
		})
	}

	t.Run("text", func(t *testing.T) {
		res := s.exec(nil, s.cwd, "route", "capabilities")
		if res.Code != 0 {
			t.Fatalf("exit=%d stderr=%q", res.Code, res.Stderr)
		}
		want := strings.Join(wantCaps, "\n") + "\n"
		if res.Stdout != want {
			t.Fatalf("stdout = %q, want %q", res.Stdout, want)
		}
	})

	t.Run("required-capabilities-fail-closed", func(t *testing.T) {
		pol := filepath.Join(s.root, "unknown-cap.yaml")
		body := "dispatch:\n  required_capabilities: [dispatch_models, missing_cap_42]\n  roles: {planning: astra}\n  tiers:\n    astra: {backend: codex, model: gpt-6.3-astra, reasoning_effort: high}\n"
		if err := os.WriteFile(pol, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		res := s.exec(nil, s.cwd, "--json", "route", "dispatch", "--policy="+pol, "--role=planning")
		if res.Code != 2 || !strings.Contains(res.Stderr, "missing_cap_42") {
			t.Fatalf("exit=%d stdout=%q stderr=%q, want exit 2 naming missing_cap_42", res.Code, res.Stdout, res.Stderr)
		}
	})
}
