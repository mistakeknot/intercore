package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// independencePolicy aliases the undated Sol name to Opus, so a dated Sol
// spelling is launched as Opus by role resolution (mk-5qvgh round 3).
func independencePolicy(t *testing.T) (string, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "routing.yaml")
	policy := `dispatch:
  model_aliases: {opus: claude-opus-5, gpt-6-sol: claude-opus-5}
  roles: {validation: opus}
  tiers:
    opus: {backend: claude, model: opus, reasoning_effort: high}
`
	if err := os.WriteFile(path, []byte(policy), 0600); err != nil {
		t.Fatal(err)
	}
	oldJSON := flagJSON
	flagJSON = true
	t.Cleanup(func() { flagJSON = oldJSON })
	return path, fmt.Sprintf("%x", sha256.Sum256([]byte(policy)))
}

func runIndependence(t *testing.T, args ...string) (int, map[string]any) {
	t.Helper()
	code, out := captureRouteStdout(t, func() int { return cmdRouteIndependence(context.Background(), args) })
	var got map[string]any
	if len(out) > 0 {
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatalf("output %q: %v", out, err)
		}
	}
	return code, got
}

// The answer names the model a caller must launch and the policy bytes that
// decided it, so approval binds to both.
func TestRouteIndependenceReportsLaunchModelAndPolicyHash(t *testing.T) {
	policy, hash := independencePolicy(t)
	code, got := runIndependence(t, "--policy="+policy, "--producer=gpt-6.3-astra", "--model=gpt-6-sol-20261101")
	if code != 0 {
		t.Fatalf("code=%d out=%v", code, got)
	}
	if got["launch_model"] != "claude-opus-5" || got["model_identity"] != "claude-opus-5" || got["policy_hash"] != hash {
		t.Fatalf("got %v, want launch_model and model_identity claude-opus-5 and policy_hash %s", got, hash)
	}
	code, got = runIndependence(t, "--policy="+policy, "--policy-hash="+hash, "--producer=gpt-6.3-astra", "--model=opus")
	if code != 0 || got["launch_model"] != "claude-opus-5" {
		t.Fatalf("matching hash: code=%d out=%v", code, got)
	}
}

func TestRouteIndependenceRejectsInvalidUsage(t *testing.T) {
	policy, _ := independencePolicy(t)
	for _, tc := range []struct {
		name string
		args []string
		code int
	}{
		{"misspelt policy flag", []string{"--polciy=" + policy, "--producer=gpt-6.3-astra", "--model=opus"}, 3},
		{"unknown flag", []string{"--policy=" + policy, "--producer=gpt-6.3-astra", "--model=opus", "--role=validation"}, 3},
		{"positional", []string{"--policy=" + policy, "--producer=gpt-6.3-astra", "--model=opus", "opus"}, 3},
		{"no producer", []string{"--policy=" + policy, "--model=opus"}, 3},
		{"policy changed", []string{"--policy=" + policy, "--policy-hash=0000", "--producer=gpt-6.3-astra", "--model=opus"}, 2},
		// A well-formed digest of other bytes: a check of length alone passes it.
		{"policy changed, valid digest", []string{"--policy=" + policy, "--policy-hash=" + fmt.Sprintf("%x", sha256.Sum256([]byte("other policy"))), "--producer=gpt-6.3-astra", "--model=opus"}, 2},
		{"empty policy hash", []string{"--policy=" + policy, "--policy-hash=", "--producer=gpt-6.3-astra", "--model=opus"}, 3},
		// An empty expansion must not fall through to discovery.
		{"empty policy", []string{"--policy=", "--producer=gpt-6.3-astra", "--model=opus"}, 3},
		{"bare policy", []string{"--policy", "--producer=gpt-6.3-astra", "--model=opus"}, 3},
		{"missing explicit policy", []string{"--policy=" + filepath.Join(t.TempDir(), "absent.yaml"), "--producer=gpt-6.3-astra", "--model=opus"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A usable policy in the environment must never stand in for the
			// one the caller named.
			t.Setenv("CLAVAIN_ROUTING_POLICY", policy)
			code, got := runIndependence(t, tc.args...)
			if code != tc.code || got != nil {
				t.Fatalf("code=%d, want %d; output=%v", code, tc.code, got)
			}
		})
	}
}
