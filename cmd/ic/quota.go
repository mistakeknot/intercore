package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/mistakeknot/intercore/internal/cli"
	"github.com/mistakeknot/intercore/internal/quota"
)

const (
	quotaMaxSampleLineBytes   = 1 << 20  // 1 MiB max line length for samples JSONL
	quotaMaxAccountsJSONBytes = 16 << 20 // 16 MiB safety cap for --accounts-json
	quotaDefaultDays          = 30
	quotaDefaultLimit         = 200
)

type quotaObserveOutput struct {
	Detected      int           `json:"detected"`
	Inserted      int           `json:"inserted"`
	Skipped       quota.Skipped `json:"skipped"`
	EnabledFilter bool          `json:"enabled_filter"`
	SamplesPath   string        `json:"samples_path"`
}

type quotaUnusedOutput struct {
	Resets  []quota.Reset   `json:"resets"`
	Summary []quota.Summary `json:"summary"`
}

type quotaPoolAccount struct {
	ID      string `json:"id"`
	Enabled *bool  `json:"enabled"`
}

func cmdQuota(ctx context.Context, args []string) int {
	if len(args) == 0 {
		fmt.Fprintf(os.Stderr, "ic: quota: usage: ic quota <observe|unused> [args]\n")
		return 3
	}

	switch args[0] {
	case "observe":
		return cmdQuotaObserve(ctx, args[1:])
	case "unused":
		return cmdQuotaUnused(ctx, args[1:])
	default:
		fmt.Fprintf(os.Stderr, "ic: quota: unknown subcommand %q (expected: observe, unused)\n", args[0])
		return 3
	}
}

func cmdQuotaObserve(ctx context.Context, args []string) int {
	f := cli.ParseFlags(args)
	if bad := f.Unknown("samples", "since", "accounts-json"); len(bad) > 0 {
		fmt.Fprintf(os.Stderr, "ic: quota observe: unknown flag(s): --%s\n", strings.Join(bad, ", --"))
		return 3
	}
	if len(f.Positionals) > 0 {
		fmt.Fprintf(os.Stderr, "ic: quota observe: unexpected positional argument(s): %s\n", strings.Join(f.Positionals, " "))
		return 3
	}

	samplesArg, hasSamples, err := quotaOptionalValueFlag(f, "samples")
	if err != nil {
		fmt.Fprintf(os.Stderr, "ic: quota observe: %v\n", err)
		return 3
	}
	sinceArg, hasSince, err := quotaOptionalValueFlag(f, "since")
	if err != nil {
		fmt.Fprintf(os.Stderr, "ic: quota observe: %v\n", err)
		return 3
	}
	accountsArg, hasAccounts, err := quotaOptionalValueFlag(f, "accounts-json")
	if err != nil {
		fmt.Fprintf(os.Stderr, "ic: quota observe: %v\n", err)
		return 3
	}

	var sinceMs int64
	if hasSince {
		t, err := time.Parse(time.RFC3339Nano, sinceArg)
		if err != nil {
			slog.Error("quota observe: invalid --since (use RFC3339)", "error", err)
			return 3
		}
		sinceMs = t.UnixMilli()
	}

	var detectOpts quota.DetectOpts
	if hasAccounts {
		disabled, err := loadQuotaDisabledAccounts(accountsArg)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ic: quota observe: --accounts-json: %v\n", err)
			return 3
		}
		detectOpts.DisabledAccounts = disabled
	}

	samplesPath, err := resolveQuotaSamplesPath(samplesArg, hasSamples)
	if err != nil {
		slog.Error("quota observe: cannot resolve samples path", "error", err)
		return 2
	}

	file, err := os.Open(samplesPath)
	if err != nil {
		slog.Error("quota observe: cannot open samples file", "path", samplesPath, "error", err)
		return 2
	}
	samples, parseSkipped, err := quota.ReadSamplesBounded(file, quotaMaxSampleLineBytes)
	_ = file.Close()
	if err != nil {
		slog.Error("quota observe: cannot read samples file", "path", samplesPath, "error", err)
		return 2
	}

	// Detect over the full stream so resets that straddle --since keep their
	// pre-reset readings; --since then filters the detected resets.
	resets, skipped := quota.DetectResets(samples, time.Now(), detectOpts)
	if hasSince {
		kept := resets[:0]
		for _, r := range resets {
			if r.ResetAtMs >= sinceMs {
				kept = append(kept, r)
			}
		}
		resets = kept
	}
	skipped.MalformedLines += parseSkipped.MalformedLines

	d, err := openDB()
	if err != nil {
		slog.Error("quota observe failed", "error", err)
		return 2
	}
	defer d.Close()

	store := quota.NewStore(d.SqlDB())
	inserted, err := store.RecordResets(ctx, resets)
	if err != nil {
		slog.Error("quota observe: record resets failed", "error", err)
		return 2
	}

	out := quotaObserveOutput{
		Detected:      len(resets),
		Inserted:      inserted,
		Skipped:       skipped,
		EnabledFilter: hasAccounts,
		SamplesPath:   samplesPath,
	}

	if flagJSON {
		if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
			slog.Error("quota observe: encode json failed", "error", err)
			return 2
		}
	} else {
		printQuotaObserveText(os.Stdout, out)
	}
	return 0
}

func cmdQuotaUnused(ctx context.Context, args []string) int {
	f := cli.ParseFlags(args)
	if bad := f.Unknown("provider", "account", "days", "limit"); len(bad) > 0 {
		fmt.Fprintf(os.Stderr, "ic: quota unused: unknown flag(s): --%s\n", strings.Join(bad, ", --"))
		return 3
	}
	if len(f.Positionals) > 0 {
		fmt.Fprintf(os.Stderr, "ic: quota unused: unexpected positional argument(s): %s\n", strings.Join(f.Positionals, " "))
		return 3
	}

	provider, _, err := quotaOptionalValueFlag(f, "provider")
	if err != nil {
		fmt.Fprintf(os.Stderr, "ic: quota unused: %v\n", err)
		return 3
	}
	account, _, err := quotaOptionalValueFlag(f, "account")
	if err != nil {
		fmt.Fprintf(os.Stderr, "ic: quota unused: %v\n", err)
		return 3
	}
	if _, _, err := quotaOptionalValueFlag(f, "days"); err != nil {
		fmt.Fprintf(os.Stderr, "ic: quota unused: %v\n", err)
		return 3
	}
	if _, _, err := quotaOptionalValueFlag(f, "limit"); err != nil {
		fmt.Fprintf(os.Stderr, "ic: quota unused: %v\n", err)
		return 3
	}

	days, err := f.Int("days", quotaDefaultDays)
	if err != nil || days < 0 {
		fmt.Fprintf(os.Stderr, "ic: quota unused: invalid --days (must be a non-negative integer)\n")
		return 3
	}

	limit, err := f.Int("limit", quotaDefaultLimit)
	if err != nil || limit <= 0 {
		fmt.Fprintf(os.Stderr, "ic: quota unused: invalid --limit (must be a positive integer)\n")
		return 3
	}

	opts := quota.ListOpts{
		Provider:  provider,
		AccountID: account,
		Limit:     limit,
	}
	if days > 0 {
		opts.SinceMs = time.Now().UTC().AddDate(0, 0, -days).UnixMilli()
	}

	d, err := openDB()
	if err != nil {
		slog.Error("quota unused failed", "error", err)
		return 2
	}
	defer d.Close()

	store := quota.NewStore(d.SqlDB())
	resets, err := store.List(ctx, opts)
	if err != nil {
		slog.Error("quota unused: list failed", "error", err)
		return 2
	}
	if resets == nil {
		resets = []quota.Reset{}
	}

	// Summarize the full --days window, not the --limit-truncated rows.
	summaryRows := resets
	if len(resets) >= limit {
		all := opts
		all.Limit = quota.MaxListLimit
		summaryRows, err = store.List(ctx, all)
		if err != nil {
			slog.Error("quota unused: summary list failed", "error", err)
			return 2
		}
	}
	summary := quota.Summarize(summaryRows)
	if summary == nil {
		summary = []quota.Summary{}
	}

	if flagJSON {
		out := quotaUnusedOutput{
			Resets:  resets,
			Summary: summary,
		}
		if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
			slog.Error("quota unused: encode json failed", "error", err)
			return 2
		}
	} else {
		printQuotaUnusedText(os.Stdout, resets, summary)
	}
	return 0
}

func quotaOptionalValueFlag(f *cli.Flags, name string) (string, bool, error) {
	if !f.Has(name) {
		return "", false, nil
	}
	val, ok := f.Raw(name)
	if !ok || strings.TrimSpace(val) == "" {
		return "", false, fmt.Errorf("--%s requires a non-empty value (--%s=<value>)", name, name)
	}
	return val, true, nil
}

func resolveQuotaSamplesPath(explicit string, hasExplicit bool) (string, error) {
	if hasExplicit {
		return explicit, nil
	}
	if dir := os.Getenv("POOL_QUOTA_DIR"); dir != "" {
		return filepath.Join(dir, "samples.jsonl"), nil
	}
	home := os.Getenv("HOME")
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil || home == "" {
			return "", errors.New("cannot determine home directory for default samples path")
		}
	}
	return filepath.Join(home, ".local", "state", "pool-quota", "samples.jsonl"), nil
}

func loadQuotaDisabledAccounts(path string) (map[string]bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open file: %w", err)
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, quotaMaxAccountsJSONBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read file: %w", err)
	}
	if len(data) > quotaMaxAccountsJSONBytes {
		return nil, fmt.Errorf("file exceeds %d byte limit", quotaMaxAccountsJSONBytes)
	}

	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || (trimmed[0] != '[' && trimmed[0] != '{') {
		return nil, errors.New("expected a JSON array of account objects, or an object with an accounts array")
	}

	// `bb pool account list --json` wraps the accounts in {"accounts": [...]}.
	var entries []*quotaPoolAccount
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if trimmed[0] == '{' {
		var env struct {
			Accounts *[]*quotaPoolAccount `json:"accounts"`
		}
		if err := dec.Decode(&env); err != nil {
			return nil, fmt.Errorf("parse JSON: %w", err)
		}
		if env.Accounts == nil {
			return nil, errors.New("object has no accounts array")
		}
		entries = *env.Accounts
	} else if err := dec.Decode(&entries); err != nil {
		return nil, fmt.Errorf("parse JSON: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected trailing data after JSON document")
	}

	disabled := make(map[string]bool)
	for i, entry := range entries {
		if entry == nil {
			return nil, fmt.Errorf("entry %d: null account", i)
		}
		if entry.ID == "" {
			return nil, fmt.Errorf("entry %d: missing id", i)
		}
		if entry.Enabled == nil {
			return nil, fmt.Errorf("entry %d: missing enabled boolean", i)
		}
		if !*entry.Enabled {
			disabled[entry.ID] = true
		}
	}
	return disabled, nil
}

func printQuotaObserveText(w io.Writer, out quotaObserveOutput) {
	fmt.Fprintf(w, "samples_path: %s\n", out.SamplesPath)
	fmt.Fprintf(w, "detected: %d\n", out.Detected)
	fmt.Fprintf(w, "inserted: %d\n", out.Inserted)
	fmt.Fprintf(w, "skipped_malformed: %d\n", out.Skipped.MalformedLines)
	fmt.Fprintf(w, "skipped_non_ready: %d\n", out.Skipped.NonReadySamples)
	fmt.Fprintf(w, "skipped_disabled: %d\n", out.Skipped.DisabledAccounts)
	fmt.Fprintf(w, "enabled_filter: %t\n", out.EnabledFilter)
}

func printQuotaUnusedText(w io.Writer, resets []quota.Reset, summary []quota.Summary) {
	if len(resets) == 0 {
		fmt.Fprintln(w, "No quota resets found.")
		return
	}

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SUMMARY")
	fmt.Fprintln(tw, "PROVIDER\tWINDOW\tCOUNT\tMEASURED\tUNKNOWN\tMEAN_LEFT_PCT")
	for _, s := range summary {
		mean := "-"
		if s.MeanLeftPct != nil {
			mean = fmt.Sprintf("%.1f%%", *s.MeanLeftPct)
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%d\t%s\n",
			s.Provider, s.WindowKey, s.Count, s.Measured, s.Unknown, mean)
	}
	fmt.Fprintln(tw)
	fmt.Fprintln(tw, "RESETS")
	fmt.Fprintln(tw, "RESET_AT\tPROVIDER\tACCOUNT\tWINDOW\tSTATUS\tLEFT_PCT\tAGE_S")
	for _, r := range resets {
		resetAt := time.UnixMilli(r.ResetAtMs).UTC().Format(time.RFC3339)
		leftPct := "-"
		if r.LeftPct != nil {
			leftPct = fmt.Sprintf("%.1f%%", *r.LeftPct)
		}
		ageS := "-"
		if r.LastLiveAgeS != nil {
			ageS = fmt.Sprintf("%d", *r.LastLiveAgeS)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			resetAt, r.Provider, r.AccountID, r.WindowKey, r.Status, leftPct, ageS)
	}
	_ = tw.Flush()
}
