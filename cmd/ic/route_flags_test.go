package main

import (
	"context"
	"strings"
	"testing"
)

// `ic route dispatch` and `ic route identity` refuse a flag they do not know,
// a stray argument and an empty --policy before any policy is chosen, so a
// typo cannot fall back to the environment's policy or a default effort
// (GPT-6.3 Astra review of intercore #75 at e9bee86a, P2).
func TestRouteDispatchAndIdentityRejectInvalidFlags(t *testing.T) {
	policy, _ := independencePolicy(t)
	t.Setenv("CLAVAIN_ROUTING_POLICY", policy)
	for _, tc := range []struct {
		name string
		args []string
		code int
	}{
		{"dispatch misspelt policy", []string{"dispatch", "--role=validation", "--producer-identity=gpt-6.3-astra", "--polciy=" + policy}, 3},
		{"dispatch misspelt effort override", []string{"dispatch", "--role=validation", "--producer-identity=gpt-6.3-astra", "--policy=" + policy, "--effort-overide=xhigh"}, 3},
		{"dispatch role with a stray argument", []string{"dispatch", "--role=validation", "--producer-identity=gpt-6.3-astra", "--policy=" + policy, "opus"}, 3},
		{"dispatch empty policy", []string{"dispatch", "--role=validation", "--producer-identity=gpt-6.3-astra", "--policy="}, 3},
		{"dispatch bare policy", []string{"dispatch", "--role=validation", "--producer-identity=gpt-6.3-astra", "--policy", policy}, 3},
		{"dispatch tier and a positional tier", []string{"dispatch", "--tier=opus", "--policy=" + policy, "opus"}, 3},
		{"dispatch two positional tiers", []string{"dispatch", "--policy=" + policy, "opus", "opus"}, 3},
		{"identity misspelt policy", []string{"identity", "--polciy=" + policy, "--model=opus"}, 3},
		{"identity misspelt model", []string{"identity", "--policy=" + policy, "--modle=opus"}, 3},
		{"identity positional model", []string{"identity", "--policy=" + policy, "opus"}, 3},
		{"identity empty policy", []string{"identity", "--policy=", "--model=opus"}, 3},
		// Valid calls, including the shapes Clavain sends.
		{"dispatch role", []string{"dispatch", "--role=validation", "--producer-identity=gpt-6.3-astra", "--policy=" + policy}, 0},
		{"dispatch role as Clavain's experiment check", []string{"dispatch", "--policy=" + policy, "--role=validation", "--context-file=", "--policy-profile=", "--producer-identity=gpt-6.3-astra", "--validator-relationship=different-model"}, 0},
		{"dispatch role with effort override", []string{"dispatch", "--role=validation", "--producer-identity=gpt-6.3-astra", "--policy=" + policy, "--effort-override=high"}, 0},
		{"dispatch tier flag", []string{"dispatch", "--tier=opus", "--policy=" + policy}, 0},
		{"dispatch legacy positional tier", []string{"dispatch", "opus", "--policy=" + policy}, 0},
		{"dispatch legacy positional tier, environment policy", []string{"dispatch", "opus"}, 0},
		{"identity", []string{"identity", "--policy=" + policy, "--model=opus"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out := captureRouteStdout(t, func() int { return cmdRoute(context.Background(), tc.args) })
			if code != tc.code {
				t.Fatalf("code=%d, want %d; output=%q", code, tc.code, out)
			}
			if tc.code != 0 && len(out) > 0 {
				t.Fatalf("refused call printed %q", out)
			}
			// The tier path reports the tier's own model name (opus); role and
			// identity resolution report the expanded claude-opus-5.
			if tc.code == 0 && !strings.Contains(string(out), "opus") {
				t.Fatalf("output %q does not name the Opus seat", out)
			}
		})
	}
}
