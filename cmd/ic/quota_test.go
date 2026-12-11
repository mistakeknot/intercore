package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mistakeknot/intercore/internal/quota"
)

func setupQuotaTestDB(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	oldDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("chdir: %v", err)
	}

	oldDB := flagDB
	oldJSON := flagJSON
	oldTimeout := flagTimeout
	flagDB = filepath.Join(".clavain", "intercore.db")
	flagJSON = false
	flagTimeout = defaultBusyTimeout

	t.Cleanup(func() {
		flagDB = oldDB
		flagJSON = oldJSON
		flagTimeout = oldTimeout
		_ = os.Chdir(oldDir)
	})

	rc, _, errOut := captureQuotaIO(t, func() int {
		return cmdInit(context.Background())
	})
	if rc != 0 {
		t.Fatalf("cmdInit rc = %d, stderr = %s", rc, errOut)
	}
	return dir
}

func captureQuotaIO(t *testing.T, fn func() int) (int, string, string) {
	t.Helper()
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		t.Fatalf("stderr pipe: %v", err)
	}

	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outW, errW

	outCh := make(chan []byte, 1)
	errCh := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(outR)
		outCh <- b
	}()
	go func() {
		b, _ := io.ReadAll(errR)
		errCh <- b
	}()

	var code int
	func() {
		defer func() {
			_ = outW.Close()
			_ = errW.Close()
			os.Stdout, os.Stderr = oldOut, oldErr
		}()
		code = fn()
	}()

	outBytes := <-outCh
	errBytes := <-errCh
	_ = outR.Close()
	_ = errR.Close()
	return code, string(outBytes), string(errBytes)
}

func writeQuotaTempFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return p
}

func assertNoQuotaPII(t *testing.T, label, text string, forbidden []string) {
	t.Helper()
	for _, s := range forbidden {
		if strings.Contains(text, s) {
			t.Errorf("%s leaked forbidden string %q in output:\n%s", label, s, text)
		}
	}
}

func assertNoQuotaForbiddenJSONKeys(t *testing.T, path string, v any) {
	t.Helper()
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			lk := strings.ToLower(k)
			if strings.Contains(lk, "email") || strings.Contains(lk, "label") || strings.Contains(lk, "note") {
				t.Errorf("forbidden JSON key %q at %s", k, path)
			}
			assertNoQuotaForbiddenJSONKeys(t, path+"."+k, val)
		}
	case []any:
		for _, elem := range x {
			assertNoQuotaForbiddenJSONKeys(t, path+"[]", elem)
		}
	}
}

func TestQuotaObserveAndUnusedEndToEnd(t *testing.T) {
	setupQuotaTestDB(t)
	ctx := context.Background()
	inputDir := t.TempDir()

	base := time.Now().UTC().Truncate(time.Minute)
	reset1 := base.Add(-2 * time.Hour)
	reset1Next := reset1.Add(5 * time.Hour)
	reset2 := base.Add(-3 * time.Hour)
	reset2Next := reset2.Add(5 * time.Hour)

	forbidden := []string{
		"secret-normal@example.com",
		"secret-stale@example.com",
		"secret-disabled@example.com",
		"personal-label-normal",
		"personal-label-stale",
		"personal-label-disabled",
		"private-free-text-memo",
	}

	samplesContent := strings.Join([]string{
		// Normal reset (measured: 10 minutes before reset, utilization 0.35 -> left_pct 65.0)
		fmt.Sprintf(`{"id":"acct-normal","provider":"anthropic","email":"secret-normal@example.com","label":"personal-label-normal","note":"private-free-text-memo","observed_at":%d,"status":"ready","fiveHourUtilization":0.35,"fiveHourResetAt":%d}`,
			reset1.Add(-10*time.Minute).UnixMilli(), reset1.UnixMilli()),
		fmt.Sprintf(`{"id":"acct-normal","provider":"anthropic","email":"secret-normal@example.com","label":"personal-label-normal","note":"private-free-text-memo","observed_at":%d,"status":"ready","fiveHourUtilization":0.05,"fiveHourResetAt":%d}`,
			reset1.Add(5*time.Minute).UnixMilli(), reset1Next.UnixMilli()),
		// Stale reset (unknown: 2 hours before reset)
		fmt.Sprintf(`{"id":"acct-stale","provider":"anthropic","email":"secret-stale@example.com","label":"personal-label-stale","observed_at":%d,"status":"ready","fiveHourUtilization":0.40,"fiveHourResetAt":%d}`,
			reset2.Add(-2*time.Hour).UnixMilli(), reset2.UnixMilli()),
		fmt.Sprintf(`{"id":"acct-stale","provider":"anthropic","email":"secret-stale@example.com","label":"personal-label-stale","observed_at":%d,"status":"ready","fiveHourUtilization":0.02,"fiveHourResetAt":%d}`,
			reset2.Add(5*time.Minute).UnixMilli(), reset2Next.UnixMilli()),
		// Disabled account (excluded via --accounts-json)
		fmt.Sprintf(`{"id":"acct-disabled","provider":"openai","email":"secret-disabled@example.com","label":"personal-label-disabled","observed_at":%d,"status":"ready","windows":[{"slot":"primary","windowMinutes":300,"utilization":0.20,"resetAt":%d}]}`,
			reset1.Add(-10*time.Minute).UnixMilli(), reset1.UnixMilli()),
		fmt.Sprintf(`{"id":"acct-disabled","provider":"openai","email":"secret-disabled@example.com","label":"personal-label-disabled","observed_at":%d,"status":"ready","windows":[{"slot":"primary","windowMinutes":300,"utilization":0.0,"resetAt":%d}]}`,
			reset1.Add(5*time.Minute).UnixMilli(), reset1Next.UnixMilli()),
		// Malformed line
		`{not-valid-json`,
	}, "\n") + "\n"

	accountsContent := `[
  {"id":"acct-normal","enabled":true,"email":"secret-normal@example.com","label":"personal-label-normal"},
  {"id":"acct-stale","enabled":true,"email":"secret-stale@example.com","label":"personal-label-stale"},
  {"id":"acct-disabled","enabled":false,"email":"secret-disabled@example.com","label":"personal-label-disabled"}
]`

	samplesPath := writeQuotaTempFile(t, inputDir, "samples.jsonl", samplesContent)
	accountsPath := writeQuotaTempFile(t, inputDir, "accounts.json", accountsContent)

	observeArgs := []string{
		"observe",
		"--samples=" + samplesPath,
		"--accounts-json=" + accountsPath,
	}

	// 1. First observe (--json)
	flagJSON = true
	rc, out, errOut := captureQuotaIO(t, func() int {
		return cmdQuota(ctx, observeArgs)
	})
	if rc != 0 {
		t.Fatalf("first observe rc = %d, stderr = %s", rc, errOut)
	}
	assertNoQuotaPII(t, "observe --json stdout", out, forbidden)
	assertNoQuotaPII(t, "observe --json stderr", errOut, forbidden)

	// Verify exact JSON shape for observe.
	var rawObs map[string]any
	if err := json.Unmarshal([]byte(out), &rawObs); err != nil {
		t.Fatalf("unmarshal observe json: %v\noutput: %s", err, out)
	}
	assertNoQuotaForbiddenJSONKeys(t, "observe", rawObs)
	for _, key := range []string{"detected", "inserted", "skipped", "enabled_filter", "samples_path"} {
		if _, ok := rawObs[key]; !ok {
			t.Errorf("observe json missing key %q: %s", key, out)
		}
	}
	skippedMap, ok := rawObs["skipped"].(map[string]any)
	if !ok {
		t.Fatalf("observe json skipped is not object: %#v", rawObs["skipped"])
	}
	for _, key := range []string{"malformed_lines", "non_ready_samples", "disabled_accounts"} {
		if _, ok := skippedMap[key]; !ok {
			t.Errorf("observe json skipped missing key %q: %s", key, out)
		}
	}

	var obs quotaObserveOutput
	if err := json.Unmarshal([]byte(out), &obs); err != nil {
		t.Fatalf("unmarshal observe struct: %v", err)
	}
	if obs.Detected != 2 || obs.Inserted != 2 {
		t.Fatalf("first observe detected=%d inserted=%d, want 2/2", obs.Detected, obs.Inserted)
	}
	if obs.Skipped.MalformedLines != 1 || obs.Skipped.NonReadySamples != 0 || obs.Skipped.DisabledAccounts != 2 {
		t.Fatalf("first observe skipped=%+v, want malformed=1 non_ready=0 disabled=2", obs.Skipped)
	}
	if !obs.EnabledFilter || obs.SamplesPath != samplesPath {
		t.Fatalf("first observe enabled_filter=%v samples_path=%q, want true/%q", obs.EnabledFilter, obs.SamplesPath, samplesPath)
	}

	// 2. Second observe is idempotent (inserts 0).
	rc, out, errOut = captureQuotaIO(t, func() int {
		return cmdQuota(ctx, observeArgs)
	})
	if rc != 0 {
		t.Fatalf("second observe rc = %d, stderr = %s", rc, errOut)
	}
	var obs2 quotaObserveOutput
	if err := json.Unmarshal([]byte(out), &obs2); err != nil {
		t.Fatalf("unmarshal second observe: %v", err)
	}
	if obs2.Detected != 2 || obs2.Inserted != 0 {
		t.Fatalf("second observe detected=%d inserted=%d, want 2/0", obs2.Detected, obs2.Inserted)
	}

	// 3. Plain text observe output.
	flagJSON = false
	rc, out, errOut = captureQuotaIO(t, func() int {
		return cmdQuota(ctx, observeArgs)
	})
	if rc != 0 {
		t.Fatalf("plain observe rc = %d, stderr = %s", rc, errOut)
	}
	assertNoQuotaPII(t, "observe text stdout", out, forbidden)
	assertNoQuotaPII(t, "observe text stderr", errOut, forbidden)
	for _, wantLine := range []string{
		"samples_path: " + samplesPath,
		"detected: 2",
		"inserted: 0",
		"skipped_malformed: 1",
		"skipped_non_ready: 0",
		"skipped_disabled: 2",
		"enabled_filter: true",
	} {
		if !strings.Contains(out, wantLine) {
			t.Errorf("plain observe output missing %q:\n%s", wantLine, out)
		}
	}

	// 4. Unused (--json) shape and content.
	flagJSON = true
	rc, out, errOut = captureQuotaIO(t, func() int {
		return cmdQuota(ctx, []string{"unused"})
	})
	if rc != 0 {
		t.Fatalf("unused --json rc = %d, stderr = %s", rc, errOut)
	}
	assertNoQuotaPII(t, "unused --json stdout", out, forbidden)
	assertNoQuotaPII(t, "unused --json stderr", errOut, forbidden)

	var rawUnused map[string]any
	if err := json.Unmarshal([]byte(out), &rawUnused); err != nil {
		t.Fatalf("unmarshal unused raw json: %v\noutput: %s", err, out)
	}
	assertNoQuotaForbiddenJSONKeys(t, "unused", rawUnused)
	if len(rawUnused) != 2 {
		t.Errorf("unused json expected 2 top-level keys (resets, summary), got %d: %s", len(rawUnused), out)
	}
	if _, ok := rawUnused["resets"]; !ok {
		t.Errorf("unused json missing resets: %s", out)
	}
	if _, ok := rawUnused["summary"]; !ok {
		t.Errorf("unused json missing summary: %s", out)
	}

	var unused quotaUnusedOutput
	if err := json.Unmarshal([]byte(out), &unused); err != nil {
		t.Fatalf("unmarshal unused struct: %v", err)
	}
	if len(unused.Resets) != 2 {
		t.Fatalf("len(resets) = %d, want 2: %+v", len(unused.Resets), unused.Resets)
	}
	// Newest reset first: reset1 (acct-normal, measured) then reset2 (acct-stale, unknown).
	r0 := unused.Resets[0]
	if r0.AccountID != "acct-normal" || r0.Provider != "anthropic" || r0.WindowKey != "five_hour" || r0.Status != quota.StatusMeasured {
		t.Errorf("resets[0] = %+v, want acct-normal/anthropic/five_hour/measured", r0)
	}
	if r0.LeftPct == nil || math.Abs(*r0.LeftPct-65.0) > 1e-6 {
		t.Errorf("resets[0].LeftPct = %v, want 65.0", r0.LeftPct)
	}
	r1 := unused.Resets[1]
	if r1.AccountID != "acct-stale" || r1.Status != quota.StatusUnknown || r1.LeftPct != nil {
		t.Errorf("resets[1] = %+v, want acct-stale/unknown/nil left_pct", r1)
	}
	if len(unused.Summary) != 1 {
		t.Fatalf("len(summary) = %d, want 1: %+v", len(unused.Summary), unused.Summary)
	}
	s0 := unused.Summary[0]
	if s0.Provider != "anthropic" || s0.WindowKey != "five_hour" || s0.Count != 2 || s0.Measured != 1 || s0.Unknown != 1 {
		t.Errorf("summary[0] = %+v, want anthropic/five_hour count=2 measured=1 unknown=1", s0)
	}
	if s0.MeanLeftPct == nil || math.Abs(*s0.MeanLeftPct-65.0) > 1e-6 {
		t.Errorf("summary[0].MeanLeftPct = %v, want 65.0", s0.MeanLeftPct)
	}

	// 5. Unused filters (--account, --provider, --limit).
	rc, out, errOut = captureQuotaIO(t, func() int {
		return cmdQuota(ctx, []string{"unused", "--account=acct-normal", "--limit=1"})
	})
	if rc != 0 {
		t.Fatalf("unused filtered rc = %d, stderr = %s", rc, errOut)
	}
	var filtered quotaUnusedOutput
	if err := json.Unmarshal([]byte(out), &filtered); err != nil {
		t.Fatalf("unmarshal filtered unused: %v", err)
	}
	if len(filtered.Resets) != 1 || filtered.Resets[0].AccountID != "acct-normal" {
		t.Fatalf("filtered resets = %+v, want 1 row for acct-normal", filtered.Resets)
	}

	// --limit truncates rows but not the summary over the whole window.
	rc, out, errOut = captureQuotaIO(t, func() int {
		return cmdQuota(ctx, []string{"unused", "--limit=1"})
	})
	if rc != 0 {
		t.Fatalf("unused --limit=1 rc = %d, stderr = %s", rc, errOut)
	}
	var limited quotaUnusedOutput
	if err := json.Unmarshal([]byte(out), &limited); err != nil {
		t.Fatalf("unmarshal limited unused: %v", err)
	}
	if len(limited.Resets) != 1 || len(limited.Summary) != 1 || limited.Summary[0].Count != 2 || limited.Summary[0].Measured != 1 || limited.Summary[0].Unknown != 1 {
		t.Fatalf("limited = %+v, want 1 row but summary count=2 measured=1 unknown=1", limited)
	}

	// Empty filter result emits JSON arrays [], not null.
	rc, out, errOut = captureQuotaIO(t, func() int {
		return cmdQuota(ctx, []string{"unused", "--provider=other"})
	})
	if rc != 0 {
		t.Fatalf("unused empty rc = %d, stderr = %s", rc, errOut)
	}
	if strings.TrimSpace(out) != `{"resets":[],"summary":[]}` {
		t.Errorf("empty unused json = %q, want {\"resets\":[],\"summary\":[]}", strings.TrimSpace(out))
	}

	// 6. Plain text unused output (contains opaque account IDs, no PII).
	flagJSON = false
	rc, out, errOut = captureQuotaIO(t, func() int {
		return cmdQuota(ctx, []string{"unused"})
	})
	if rc != 0 {
		t.Fatalf("unused text rc = %d, stderr = %s", rc, errOut)
	}
	assertNoQuotaPII(t, "unused text stdout", out, forbidden)
	assertNoQuotaPII(t, "unused text stderr", errOut, forbidden)
	for _, want := range []string{"SUMMARY", "RESETS", "anthropic", "five_hour", "acct-normal", "acct-stale", "measured", "unknown", "65.0%"} {
		if !strings.Contains(out, want) {
			t.Errorf("plain unused output missing %q:\n%s", want, out)
		}
	}
}

func TestQuotaObserveSinceFilter(t *testing.T) {
	setupQuotaTestDB(t)
	ctx := context.Background()
	inputDir := t.TempDir()

	base := time.Now().UTC().Truncate(time.Minute)
	oldReset := base.Add(-6 * time.Hour)
	oldResetNext := oldReset.Add(5 * time.Hour)
	newReset := base.Add(-1 * time.Hour)
	newResetNext := newReset.Add(5 * time.Hour)
	since := newReset.Add(-5 * time.Minute) // straddles the pre-reset reading at newReset-10m

	samplesContent := strings.Join([]string{
		// Old reset: observed before --since, must be dropped.
		fmt.Sprintf(`{"id":"acct-1","provider":"anthropic","observed_at":%d,"status":"ready","fiveHourUtilization":0.80,"fiveHourResetAt":%d}`,
			oldReset.Add(-10*time.Minute).UnixMilli(), oldReset.UnixMilli()),
		fmt.Sprintf(`{"id":"acct-1","provider":"anthropic","observed_at":%d,"status":"ready","fiveHourUtilization":0.05,"fiveHourResetAt":%d}`,
			oldReset.Add(5*time.Minute).UnixMilli(), oldResetNext.UnixMilli()),
		// New reset: observed after --since, must be kept.
		fmt.Sprintf(`{"id":"acct-1","provider":"anthropic","observed_at":%d,"status":"ready","fiveHourUtilization":0.25,"fiveHourResetAt":%d}`,
			newReset.Add(-10*time.Minute).UnixMilli(), newReset.UnixMilli()),
		fmt.Sprintf(`{"id":"acct-1","provider":"anthropic","observed_at":%d,"status":"ready","fiveHourUtilization":0.02,"fiveHourResetAt":%d}`,
			newReset.Add(5*time.Minute).UnixMilli(), newResetNext.UnixMilli()),
	}, "\n") + "\n"

	samplesPath := writeQuotaTempFile(t, inputDir, "samples.jsonl", samplesContent)

	flagJSON = true
	rc, out, errOut := captureQuotaIO(t, func() int {
		return cmdQuota(ctx, []string{
			"observe",
			"--samples=" + samplesPath,
			"--since=" + since.Format(time.RFC3339),
		})
	})
	if rc != 0 {
		t.Fatalf("observe --since rc = %d, stderr = %s", rc, errOut)
	}
	var obs quotaObserveOutput
	if err := json.Unmarshal([]byte(out), &obs); err != nil {
		t.Fatalf("unmarshal observe: %v", err)
	}
	if obs.Detected != 1 || obs.Inserted != 1 || obs.EnabledFilter {
		t.Fatalf("observe --since got %+v, want detected=1 inserted=1 enabled_filter=false", obs)
	}

	rc, out, errOut = captureQuotaIO(t, func() int {
		return cmdQuota(ctx, []string{"unused"})
	})
	if rc != 0 {
		t.Fatalf("unused rc = %d, stderr = %s", rc, errOut)
	}
	var unused quotaUnusedOutput
	if err := json.Unmarshal([]byte(out), &unused); err != nil {
		t.Fatalf("unmarshal unused: %v", err)
	}
	if len(unused.Resets) != 1 {
		t.Fatalf("len(resets) = %d, want 1", len(unused.Resets))
	}
	if unused.Resets[0].Status != quota.StatusMeasured || unused.Resets[0].LeftPct == nil || math.Abs(*unused.Resets[0].LeftPct-75.0) > 1e-6 {
		t.Errorf("straddling reset = %+v, want measured with 75%% left", unused.Resets[0])
	}
	if unused.Resets[0].ResetAtMs != newReset.UnixMilli() {
		t.Errorf("stored reset_at_ms = %d, want newReset %d", unused.Resets[0].ResetAtMs, newReset.UnixMilli())
	}

	// Bad --since exits 3.
	rc, _, _ = captureQuotaIO(t, func() int {
		return cmdQuota(ctx, []string{"observe", "--samples=" + samplesPath, "--since=not-a-timestamp"})
	})
	if rc != 3 {
		t.Errorf("bad --since rc = %d, want 3", rc)
	}
}

func TestQuotaObserveBoundedLineOver1MiB(t *testing.T) {
	setupQuotaTestDB(t)
	ctx := context.Background()
	inputDir := t.TempDir()

	base := time.Now().UTC().Truncate(time.Minute)
	reset1 := base.Add(-1 * time.Hour)
	reset1Next := reset1.Add(5 * time.Hour)

	oversizedLine := `{"id":"acct-huge","provider":"anthropic","observed_at":1,"status":"ready","fiveHourUtilization":0.5,"fiveHourResetAt":2,"padding":"` + strings.Repeat("a", quotaMaxSampleLineBytes+1024) + `"}`
	samplesContent := strings.Join([]string{
		fmt.Sprintf(`{"id":"acct-bounded","provider":"anthropic","observed_at":%d,"status":"ready","fiveHourUtilization":0.20,"fiveHourResetAt":%d}`,
			reset1.Add(-10*time.Minute).UnixMilli(), reset1.UnixMilli()),
		oversizedLine,
		fmt.Sprintf(`{"id":"acct-bounded","provider":"anthropic","observed_at":%d,"status":"ready","fiveHourUtilization":0.01,"fiveHourResetAt":%d}`,
			reset1.Add(5*time.Minute).UnixMilli(), reset1Next.UnixMilli()),
	}, "\n") + "\n"

	samplesPath := writeQuotaTempFile(t, inputDir, "oversized.jsonl", samplesContent)

	flagJSON = true
	rc, out, errOut := captureQuotaIO(t, func() int {
		return cmdQuota(ctx, []string{"observe", "--samples=" + samplesPath})
	})
	if rc != 0 {
		t.Fatalf("observe with >1MiB line rc = %d, stderr = %s", rc, errOut)
	}
	var obs quotaObserveOutput
	if err := json.Unmarshal([]byte(out), &obs); err != nil {
		t.Fatalf("unmarshal observe: %v", err)
	}
	if obs.Detected != 1 || obs.Inserted != 1 || obs.Skipped.MalformedLines != 1 {
		t.Fatalf("observe with >1MiB line got %+v, want detected=1 inserted=1 malformed=1", obs)
	}
}

func TestQuotaObserveBadAccountsJSONExits3(t *testing.T) {
	setupQuotaTestDB(t)
	ctx := context.Background()
	inputDir := t.TempDir()

	samplesPath := writeQuotaTempFile(t, inputDir, "samples.jsonl", "")

	cases := []struct {
		name string
		path string
	}{
		{
			name: "missing_file",
			path: filepath.Join(inputDir, "does-not-exist.json"),
		},
		{
			name: "invalid_json",
			path: writeQuotaTempFile(t, inputDir, "invalid.json", `{not valid`),
		},
		{
			name: "object_not_array",
			path: writeQuotaTempFile(t, inputDir, "object.json", `{"id":"acct-1","enabled":false}`),
		},
		{
			name: "null_json",
			path: writeQuotaTempFile(t, inputDir, "null.json", `null`),
		},
		{
			name: "missing_enabled",
			path: writeQuotaTempFile(t, inputDir, "no-enabled.json", `[{"id":"acct-1"}]`),
		},
		{
			name: "missing_id",
			path: writeQuotaTempFile(t, inputDir, "no-id.json", `[{"enabled":false}]`),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rc, _, _ := captureQuotaIO(t, func() int {
				return cmdQuota(ctx, []string{
					"observe",
					"--samples=" + samplesPath,
					"--accounts-json=" + tc.path,
				})
			})
			if rc != 3 {
				t.Errorf("bad --accounts-json (%s): rc = %d, want 3", tc.name, rc)
			}
		})
	}
}

func TestQuotaSubcommandAndFlagUsageErrorsExit3(t *testing.T) {
	setupQuotaTestDB(t)
	ctx := context.Background()

	cases := []struct {
		name string
		args []string
	}{
		{name: "missing_subcommand", args: nil},
		{name: "unknown_subcommand", args: []string{"bogus"}},
		{name: "observe_unknown_flag", args: []string{"observe", "--unknown=1"}},
		{name: "observe_positional", args: []string{"observe", "extra"}},
		{name: "observe_empty_samples", args: []string{"observe", "--samples="}},
		{name: "unused_unknown_flag", args: []string{"unused", "--unknown=1"}},
		{name: "unused_negative_days", args: []string{"unused", "--days=-1"}},
		{name: "unused_zero_limit", args: []string{"unused", "--limit=0"}},
		{name: "unused_bad_limit", args: []string{"unused", "--limit=abc"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rc, _, _ := captureQuotaIO(t, func() int {
				return cmdQuota(ctx, tc.args)
			})
			if rc != 3 {
				t.Errorf("%s (%v): rc = %d, want 3", tc.name, tc.args, rc)
			}
		})
	}
}

func TestResolveQuotaSamplesPath(t *testing.T) {
	t.Run("explicit_flag_wins", func(t *testing.T) {
		t.Setenv("POOL_QUOTA_DIR", "/env/dir")
		got, err := resolveQuotaSamplesPath("/explicit/samples.jsonl", true)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if got != "/explicit/samples.jsonl" {
			t.Errorf("got %q, want /explicit/samples.jsonl", got)
		}
	})

	t.Run("pool_quota_dir_env", func(t *testing.T) {
		t.Setenv("POOL_QUOTA_DIR", "/tmp/pool-quota-test")
		got, err := resolveQuotaSamplesPath("", false)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		want := filepath.Join("/tmp/pool-quota-test", "samples.jsonl")
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("home_default", func(t *testing.T) {
		t.Setenv("POOL_QUOTA_DIR", "")
		t.Setenv("HOME", "/tmp/test-home")
		got, err := resolveQuotaSamplesPath("", false)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		want := filepath.Join("/tmp/test-home", ".local", "state", "pool-quota", "samples.jsonl")
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
}

func TestLoadQuotaDisabledAccounts_PoolEnvelope(t *testing.T) {
	dir := t.TempDir()
	path := writeQuotaTempFile(t, dir, "env.json", `{"accounts":[{"id":"a","enabled":false},{"id":"b","enabled":true}]}`)
	got, err := loadQuotaDisabledAccounts(path)
	if err != nil {
		t.Fatal(err)
	}
	if !got["a"] || got["b"] || len(got) != 1 {
		t.Fatalf("envelope not read: %v", got)
	}
	bad := writeQuotaTempFile(t, dir, "bad.json", `{"other":[]}`)
	if _, err := loadQuotaDisabledAccounts(bad); err == nil {
		t.Fatal("object without accounts must be rejected")
	}
}
