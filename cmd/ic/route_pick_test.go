package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mistakeknot/intercore/internal/routing"
)

const pickNeonInput = `{"state":"available","observedAt":1797724800000,"extraUsage":{"status":"rejected","observedAt":1797724800000},"usage":{"state":"ok","dropped":0,"windows":[{"window":"weekly","remaining":0.9,"resets_at":"2026-12-22T00:00:00Z"},{"window":"5h","remaining":0.8,"resets_at":"2026-12-20T02:00:00Z"}]},"evidence":{"google":{"observedAt":1797724800000,"provider_floor_ok":true,"governor_ok":true,"governor_level":0,"five_supported":true,"prior_hard_floor":false}}}`

func TestRoutePick(t *testing.T) {
	p := filepath.Join(t.TempDir(), "neon.json")
	if err := os.WriteFile(p, []byte(pickNeonInput), 0600); err != nil {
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
		{"--role=implementation --policy=", 3, ""},
		{"-role=implementation", 3, ""},
		{"--role=implementation extra", 3, ""},
		{"--role=implementation --unknown", 3, ""},
		{"--role=fable --now=bad", 3, ""},
		{"--role=fable --limits-file=a --bb-pool-json=b", 3, ""},
		{"--role=implementation --neon-status-file=no-such-file", 1, "invalid_input"},
	} {
		args := append([]string{"pick", "--json", "--now", "2026-12-20T00:00:00Z"}, strings.Fields(tc.args)...)
		code, out := captureRouteStdout(t, func() int { return cmdRoute(context.Background(), args) })
		if code != tc.code || !strings.Contains(string(out), tc.want) || (code == 3 && len(out) != 0) || (code != 3 && !json.Valid(out)) {
			t.Errorf("%s: code %d, %s", tc.args, code, out)
		}
	}
}

// Run the real entry point with a deadline so a blocking open fails the test.
func runPickCLI(t *testing.T, code int, flags ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"route", "pick", "--json", "--role=implementation"}, flags...)...)
	cmd.Env = append(os.Environ(), goldenExecMain+"=1")
	out, err := cmd.Output()
	if ctx.Err() != nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
		t.Fatalf("%v: %v, deadline error %v, stdout %s", flags, err, ctx.Err(), out)
	}
	return out
}

func checkPickCLI(t *testing.T, code int, reason string, verified bool, flags ...string) {
	t.Helper()
	out := runPickCLI(t, code, flags...)
	if code == 3 {
		if len(out) != 0 {
			t.Errorf("unexpected stdout: %s", out)
		}
		return
	}
	var r map[string]any
	if json.Unmarshal(out, &r) != nil || r["status"] != "hold" || r["reason"] != reason ||
		r["policy_verified"] != verified || r["policy_sha256"] != routing.PickPolicySHA256 {
		t.Errorf("%v: unexpected receipt %s", flags, out)
	}
}

func pickPolicyRoot(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("IC_PICK_POLICY_DIR")
	if dir == "" {
		t.Skip("set IC_PICK_POLICY_DIR to policy-v1.8 or its parent")
	}
	if filepath.Base(dir) == "policy-v1.8" {
		return filepath.Dir(filepath.Clean(dir))
	}
	return dir
}

func TestRoutePickPolicyVerified(t *testing.T) {
	checkPickCLI(t, 1, "no_eligible_provider", false)
	t.Run("fixture", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "fleet-policy.yaml")
		data := []byte("status: fixture\n")
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		pin := fmt.Sprintf("%x", sha256.Sum256(data))
		code, out := captureRouteStdout(t, func() int {
			return runRoutePick([]string{"--role=implementation", "--json", "--policy", path}, pin)
		})
		var r routing.PickReceipt
		if code != 1 || json.Unmarshal(out, &r) != nil || !r.PolicyVerified || r.Policy != pin || r.Reason != "no_eligible_provider" {
			t.Fatalf("expected verified fixture, got exit %d, receipt %s", code, out)
		}
	})
	t.Run("matched", func(t *testing.T) {
		policy := filepath.Join(pickPolicyRoot(t), "policy-v1.8", "fleet-policy.yaml")
		checkPickCLI(t, 1, "no_eligible_provider", true, "--policy", policy)
		target, err := filepath.Abs(policy)
		if err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(t.TempDir(), "policy")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		checkPickCLI(t, 3, "", false, "--policy", link)
	})
}

func TestRoutePickRejectsStalePolicies(t *testing.T) {
	dir := pickPolicyRoot(t)
	for version, digest := range map[string]string{
		"policy-v1.6": "34005a9998f2460186916f36ed11fbb5ca1bad1d882d907d1bfc979937d7581b",
		"policy-v1.7": "e80848efe387606274aff652b33058a1dfefe300ac54126346422b7e3b7a0d44",
	} {
		t.Run(version, func(t *testing.T) {
			path := filepath.Join(dir, version, "fleet-policy.yaml")
			data, err := os.ReadFile(path)
			if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != digest {
				t.Fatal("missing or changed historical policy")
			}
			checkPickCLI(t, 3, "", false, "--policy", path)
		})
	}
}

func TestRoutePickContract(t *testing.T) {
	policy := filepath.Join(pickPolicyRoot(t), "policy-v1.8", "fleet-policy.yaml")
	data, err := os.ReadFile("../../internal/routing/testdata/pick-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var contract struct {
		Receipts map[string]json.RawMessage `json:"receipts"`
	}
	if err := json.Unmarshal(data, &contract); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		status, week string
		exit         int
	}{{"selected", "0.25", 0}, {"hold", "0.10", 1}} {
		path := filepath.Join(t.TempDir(), "neon.json")
		doc := strings.NewReplacer("0.9", tc.week, "0.8", "0.25").Replace(pickNeonInput)
		if err := os.WriteFile(path, []byte(doc), 0600); err != nil {
			t.Fatal(err)
		}
		out := runPickCLI(t, tc.exit, "--now=2026-12-20T00:00:00Z", "--policy", policy, "--neon-status-file", path)
		var want bytes.Buffer
		if json.Compact(&want, contract.Receipts[tc.status]) != nil || !bytes.Equal(bytes.TrimSpace(out), want.Bytes()) {
			t.Fatalf("%s receipt differs from verified picker output", tc.status)
		}
	}
}

func TestRoutePickExponentRange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "neon.json")
	for value, reason := range map[string]string{
		"1e+308":   "no_eligible_provider",
		"1e+309":   "invalid_input",
		`"1e+309"`: "no_eligible_provider",
	} {
		input := strings.Replace(pickNeonInput, "0.9", value, 1)
		if err := os.WriteFile(path, []byte(input), 0600); err != nil {
			t.Fatal(err)
		}
		checkPickCLI(t, 1, reason, false, "--neon-status-file", path, "--now=2026-12-20T00:00:00Z")
	}
}

func TestRoutePickFiles(t *testing.T) {
	dir := t.TempDir()
	write := func(name, data string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	valid := write("valid", `{"accounts":[],"usage":{"windows":[{"window":"weekly"},{"window":"5h"}]}}`)
	link, fifo := filepath.Join(dir, "link"), filepath.Join(dir, "fifo")
	if err := os.Symlink(valid, link); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	deep := write("deep", `{"accounts":[],"unused":`+strings.Repeat("[", 65)+"0"+strings.Repeat("]", 65)+"}")
	checkPickCLI(t, 1, "invalid_input", false, "--limits-file", deep)
	const prefix = `{"accounts":[]}`
	sized := prefix + strings.Repeat(" ", (4<<20)-len(prefix))
	checkPickCLI(t, 1, "no_eligible_provider", false, "--limits-file", write("limit", sized))
	oversize := write("oversize", sized+" ")
	for _, path := range []string{link, dir, oversize, fifo} {
		for _, flag := range []string{"--limits-file", "--bb-pool-json", "--neon-status-file", "--policy"} {
			t.Run(filepath.Base(path)+flag, func(t *testing.T) {
				if flag == "--policy" {
					checkPickCLI(t, 3, "", false, flag, path)
				} else {
					checkPickCLI(t, 1, "invalid_input", false, flag, path)
				}
			})
		}
	}
}
