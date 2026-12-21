package main

import (
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/mistakeknot/intercore/internal/routing"
)

func pickFile(path string) []byte {
	if path == "" {
		return nil
	}
	// Reject the final symlink at open and never wait for a FIFO writer.
	// Stat the same descriptor we read, even if the path is replaced.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return []byte{}
	}
	defer f.Close()
	const limit = 4 << 20
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return []byte{}
	}
	// The file can grow after Stat.
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(b) > limit {
		return []byte{}
	}
	return b
}

func cmdRoutePick(args []string) int {
	return runRoutePick(args, routing.PickPolicySHA256)
}

func runRoutePick(args []string, policySHA256 string) int {
	// Unlike the legacy --key=value parser, accept separate values too.
	fs := flag.NewFlagSet("pick", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var q routing.PickRequest
	fs.StringVar(&q.Role, "role", "", "")
	fs.StringVar(&q.ExcludeLab, "exclude-lab", "", "")
	fs.BoolVar(&q.ClaudeOnly, "claude-only", false, "")
	policy := fs.String("policy", "", "")
	limits := fs.String("limits-file", "", "")
	bb := fs.String("bb-pool-json", "", "")
	neon := fs.String("neon-status-file", "", "")
	now := fs.String("now", "", "")
	asJSON := fs.Bool("json", flagJSON, "")
	seen := map[string]bool{}
	for _, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			continue
		}
		name, val, has := strings.Cut(strings.TrimPrefix(arg, "--"), "=")
		if !strings.HasPrefix(arg, "--") || seen[name] || has && val == "" {
			return 3
		}
		seen[name] = true
	}
	if fs.Parse(args) != nil || fs.NArg() != 0 || *limits != "" && *bb != "" {
		return 3
	}
	bad := false
	fs.Visit(func(f *flag.Flag) {
		if f.Value.String() == "" || strings.HasPrefix(f.Value.String(), "--") {
			bad = true
		}
	})
	if bad {
		return 3
	}
	q.Now = time.Now().UTC()
	if *now != "" {
		t, err := time.Parse(time.RFC3339Nano, *now)
		if err != nil {
			return 3
		}
		q.Now = t
	}
	if !q.Valid() {
		return 3
	}
	if *policy != "" && fmt.Sprintf("%x", sha256.Sum256(pickFile(*policy))) != policySHA256 {
		return 3
	}
	q.Limits, q.BB, q.Neon = pickFile(*limits), pickFile(*bb), pickFile(*neon)
	r := q.Pick()
	r.Policy = policySHA256
	r.PolicyVerified = *policy != "" // A supplied policy passed the digest check above.
	if *asJSON {
		if err := json.NewEncoder(os.Stdout).Encode(r); err != nil {
			return 3
		}
	} else if r.Selected != nil {
		fmt.Println(r.Selected.Provider, r.Selected.Model, r.Selected.Band)
	} else {
		fmt.Println(r.Status, r.Reason)
	}
	if r.Selected == nil {
		return 1
	}
	return 0
}
