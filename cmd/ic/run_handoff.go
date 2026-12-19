package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/mistakeknot/intercore/internal/db"
	"github.com/mistakeknot/intercore/internal/handoff"
)

var (
	handoffID       = regexp.MustCompile("^[a-z0-9]{8}$")
	handoffDigest   = regexp.MustCompile("^[0-9a-f]{64}$")
	handoffHead     = regexp.MustCompile("^([0-9a-f]{40}|[0-9a-f]{64})$")
	gateSlug        = regexp.MustCompile("^[a-z0-9-]{1,64}$")
	errHandoffInput = errors.New("invalid handoff input")
)

type handoffOptions struct {
	id, policy, expect string
	gates              []string
}

func parseHandoff(args []string) (handoffOptions, error) {
	opts := handoffOptions{gates: []string{}}
	if flagDB == "" || len(args) == 0 || !handoffID.MatchString(args[0]) || validateDBPath(flagDB) != nil {
		return opts, errHandoffInput
	}
	opts.id = args[0]
	for _, arg := range args[1:] {
		key, val, ok := strings.Cut(arg, "=")
		if !ok || val == "" {
			return opts, errHandoffInput
		}
		switch key {
		case "--expect":
			if opts.expect != "" || !handoffDigest.MatchString(val) {
				return opts, errHandoffInput
			}
			opts.expect = val
		case "--policy":
			if opts.policy != "" {
				return opts, errHandoffInput
			}
			opts.policy = val
		case "--open-gate":
			if !gateSlug.MatchString(val) || len(opts.gates) >= 64 || slices.Contains(opts.gates, val) {
				return opts, errHandoffInput
			}
			opts.gates = append(opts.gates, val)
		default:
			return opts, errHandoffInput
		}
	}
	if opts.policy == "" {
		return opts, errHandoffInput
	}
	slices.Sort(opts.gates)
	return opts, nil
}

func handoffGit(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-optional-locks", "--no-replace-objects", "-c", "core.fsmonitor=false"}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1"}
	b, err := cmd.Output()
	return strings.TrimSuffix(string(b), "\n"), err
}

func realHandoffPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

type handoffCheckout struct {
	handoff.Binding
	identity string
}

// The doctor reports paths and HEAD. Also observe the directories behind
// those paths so a replacement checkout can invalidate a prior pin.
func checkoutBinding(ctx context.Context, root, store, id string) (handoffCheckout, error) {
	var b handoffCheckout
	paths := [3]string{"--show-toplevel", "--git-common-dir", "--git-dir"}
	for i, flag := range paths {
		raw, err := handoffGit(ctx, "rev-parse", flag)
		if err != nil {
			return b, err
		}
		paths[i], err = realHandoffPath(raw)
		if err != nil {
			return b, err
		}
	}
	if paths[0] != root {
		return b, handoff.ErrMismatch
	}
	if _, err := handoffGit(ctx, "check-ignore", "-q", "--", store); err != nil {
		return b, handoff.ErrMismatch
	}
	changes, err := handoffGit(ctx, "status", "--porcelain=v1", "-z", "--untracked-files=normal", "--ignore-submodules=none")
	if err != nil {
		return b, err
	}
	if changes != "" {
		return b, handoff.ErrMismatch
	}
	head, err := handoffGit(ctx, "rev-parse", "--verify", "HEAD")
	if err != nil || !handoffHead.MatchString(head) {
		return b, errHandoffInput
	}
	b.Head = head
	b.Repository = handoff.SHA([]byte(paths[1]))
	b.Worktree = handoff.SHA([]byte(paths[0] + "\x00" + paths[2]))
	b.identity, err = checkoutIdentity(id, paths)
	return b, err
}

func handoffPolicy(path string) (string, error) {
	const max = 4 << 20
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > max {
		return "", errHandoffInput
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, max+1))
	if err != nil || int64(len(data)) != info.Size() {
		return "", errHandoffInput
	}
	return handoff.SHA(data), nil
}

func captureHandoff(ctx context.Context, opts handoffOptions) (handoff.Snapshot, error) {
	var zero handoff.Snapshot
	root, err := realHandoffPath(".")
	if err != nil {
		return zero, err
	}
	store, err := realHandoffPath(flagDB)
	if err != nil {
		return zero, err
	}
	relative, err := filepath.Rel(root, store)
	if err != nil || !filepath.IsLocal(relative) {
		return zero, handoff.ErrMismatch
	}
	info, err := os.Lstat(flagDB)
	if err != nil || !info.Mode().IsRegular() {
		return zero, errHandoffInput
	}
	policy, err := handoffPolicy(opts.policy)
	if err != nil {
		return zero, err
	}
	before, err := checkoutBinding(ctx, root, relative, opts.id)
	if err != nil {
		return zero, err
	}
	d, err := db.OpenReadOnly(flagDB, flagTimeout)
	if err != nil {
		return zero, err
	}
	defer d.Close()
	snapshot, err := handoff.Capture(ctx, d, opts.id, root, store, policy, before.Binding, before.identity, opts.gates)
	if err != nil {
		return zero, err
	}
	after, err := checkoutBinding(ctx, root, relative, opts.id)
	if err != nil {
		return zero, err
	}
	now, err := handoffPolicy(opts.policy)
	if err != nil {
		return zero, err
	}
	current, err := os.Lstat(flagDB)
	if err != nil || !os.SameFile(info, current) || after != before || now != policy {
		return zero, handoff.ErrMismatch
	}
	return snapshot, nil
}

func cmdRunHandoff(ctx context.Context, args []string) int {
	// Do not forward errors from Git, SQLite or argument parsing to the next
	// host. They may contain paths, user input, or confidential record values.
	emit := func(code int, status string, snapshot *handoff.Snapshot, digest string) int {
		out := map[string]any{"status": status, "permissions": false, "acceptance": false}
		if snapshot != nil {
			out["snapshot"] = snapshot
			out["digest"] = digest
		}
		if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
			return 2
		}
		return code
	}
	opts, err := parseHandoff(args)
	if err != nil {
		return emit(3, "invalid-arguments", nil, "")
	}
	snapshot, err := captureHandoff(ctx, opts)
	if errors.Is(err, handoff.ErrMismatch) {
		return emit(1, "unverified", nil, "")
	}
	if err != nil {
		return emit(2, "unavailable", nil, "")
	}
	digest, err := snapshot.Digest()
	if err != nil {
		return emit(2, "unavailable", nil, "")
	}
	if opts.expect == "" {
		return emit(0, "observed", &snapshot, digest)
	}
	if opts.expect != digest {
		return emit(1, "unverified", nil, "")
	}
	return emit(0, "matched", &snapshot, digest)
}
