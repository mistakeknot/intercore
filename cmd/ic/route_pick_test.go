package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRoutePick(t *testing.T) {
	p := filepath.Join(t.TempDir(), "neon.json")
	const input = `{"state":"available","observedAt":1797724800000,"extraUsage":{"status":"rejected","observedAt":1797724800000},"usage":{"state":"ok","dropped":0,"windows":[{"window":"weekly","remaining":0.9,"resets_at":"2026-12-22T00:00:00Z"},{"window":"5h","remaining":0.8,"resets_at":"2026-12-20T02:00:00Z"}]},"evidence":{"google":{"observedAt":1797724800000,"provider_floor_ok":true,"governor_ok":true,"governor_level":0,"five_supported":true,"prior_hard_floor":false}}}`
	if err := os.WriteFile(p, []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args string
		code int
		want string
	}{
		{"--role implementation", 1, "no_eligible_provider"},
		{"--role=implementation --neon-status-file " + p, 0, "gemini-4-neon"},
		{"--role=implementation --neon-status-file=" + p + " --claude-only", 1, "no_eligible_provider"},
		{"--role=implementation --policy=" + p, 3, ""},
		{"--role=review", 3, ""},
		{"--role=fable --exclude-lab=invalid", 3, ""},
		{"--role=gpt-6.2-astra", 3, ""},
		{"--role=implementation --role=fable", 3, ""},
		{"--role=fable --now=bad", 3, ""},
		{"--role=fable --limits-file=a --bb-pool-json=b", 3, ""},
		{"--role=implementation --neon-status-file=no-such-file", 1, "invalid_input"},
	} {
		args := append([]string{"pick", "--json", "--now", "2026-12-20T00:00:00Z"}, strings.Fields(tc.args)...)
		code, out := captureRouteStdout(t, func() int { return cmdRoute(context.Background(), args) })
		if code != tc.code || !strings.Contains(string(out), tc.want) || (code != 3 && !json.Valid(out)) {
			t.Errorf("%s: code %d, %s", tc.args, code, out)
		}
	}
}
