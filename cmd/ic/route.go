package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mistakeknot/intercore/internal/cli"
	"github.com/mistakeknot/intercore/internal/routing"
)

// --- Route Commands ---

func cmdRoute(ctx context.Context, args []string) int {
	if len(args) == 0 {
		fmt.Fprintf(os.Stderr, `ic route — cost-aware model routing

Usage: ic route <subcommand> [args]

Subcommands:
  decide  --class=<c> --role=<r> [--data=<sensitivity>] [--harness=<h>] --registry=<path>
                                                    Registry-based routing decision (constraint-enforced)
  record-evidence --kind=escalation|gate ...        Record an escalation/gate evidence event (observable via 'list')
  model   --phase=<p> --category=<c> --agent=<a> [--calibration=<path>]   Resolve a single model
  batch   --phase=<p> [--calibration=<path>] <agent1> <agent2> ...         Resolve models for multiple agents
  dispatch --tier=<name>                            Resolve a dispatch tier to model
  dispatch --role=<name> [--policy=<path>] [--context-file=<json>] [--effort-override=<level>] [--policy-profile=<name>] [--producer-identity=<id>] [--calibration=<path>] --json  Resolve independent role profiles
  identity --model=<id>                            Canonical model identity for review separation
  independence --producer=<id> --model=<id> [--policy-hash=<sha256>]
                                                    Whether a reviewer model is independent of a producer (exit 0 yes, 4 no);
                                                    approval covers launch_model under policy_hash
  dispatch --type=<name> [--phase=<p>]             Resolve subagent type to model
  table   [--phase=<p>]                             Show full routing table
  record  --agent=<a> --model=<m> --rule=<r> ...    Record a routing decision
  list    [--agent=<a>] [--model=<m>] [--limit=N]   List routing decisions
  prune   [--older-than=30d] [--archive-dir=<dir>|--no-archive] [--dry-run] [--vacuum]
                                                    Archive and delete routing decisions older than the window
  restore <archive.jsonl.gz|dir>...                 Re-insert archived routing decisions (undo a prune)

Exit codes (decide): 0 decision, 1 no-eligible-model, 3 malformed-input, 4 constraint-violation.
On a non-zero exit the caller MUST halt; it MUST NOT fall back to a native model knob.
`)
		return 3
	}

	switch args[0] {
	case "decide":
		return cmdRouteDecide(ctx, args[1:])
	case "record-evidence":
		return cmdRouteRecordEvidence(ctx, args[1:])
	case "model":
		return cmdRouteModel(ctx, args[1:])
	case "batch":
		return cmdRouteBatch(ctx, args[1:])
	case "dispatch":
		return cmdRouteDispatch(ctx, args[1:])
	case "identity":
		f := cli.ParseFlags(args[1:])
		if !routeFlagsValid("identity", f, "policy", "model") {
			return exitMalformed
		}
		if len(f.Positionals) > 0 {
			slog.Error("route identity: unexpected arguments (use --model=<id>)", "args", f.Positionals)
			return exitMalformed
		}
		cfg, err := loadSelectedRoutingConfig(f.String("policy", ""))
		if err != nil {
			slog.Error("route identity", "error", err)
			return 2
		}
		model, err := routing.NewResolver(cfg).CanonicalModelIdentity(f.String("model", ""))
		if err != nil {
			slog.Error("route identity", "error", err)
			return 1
		}
		if flagJSON {
			// family lets Clavain check its roster-families.yaml partition
			// against the one review admission actually uses (mk-5qvgh).
			_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"model_identity": model, "family": routing.ModelFamily(model)})
		} else {
			fmt.Println(model)
		}
		return 0
	case "independence":
		return cmdRouteIndependence(ctx, args[1:])
	case "table":
		return cmdRouteTable(ctx, args[1:])
	case "record":
		return cmdRouteRecord(ctx, args[1:])
	case "list":
		return cmdRouteList(ctx, args[1:])
	case "prune":
		return cmdRoutePrune(ctx, args[1:])
	case "restore":
		return cmdRouteRestore(ctx, args[1:])
	default:
		slog.Error("route: unknown subcommand", "subcommand", args[0])
		return 3
	}
}

// cmdRouteIndependence answers review admission for one producer and one
// reviewer model (mk-5qvgh). A caller that launches a reviewer without
// resolving the role here (a replayed resolved route, a spawned review seat)
// asks this. An older ic has no such command and fails, so the call also
// proves the resolver applies family exclusion.
//
// Approval binds to the answer's launch_model and policy_hash. --policy-hash
// names the policy bytes the caller already verified: a policy that changed
// since is refused (exit 2) rather than judged by other aliases. A misspelt
// flag or a stray argument is refused (exit 3) before any policy is chosen,
// so a typo can never fall back to the environment's policy.
func cmdRouteIndependence(_ context.Context, args []string) int {
	f := cli.ParseFlags(args)
	if !routeFlagsValid("independence", f, "policy", "policy-hash", "producer", "model") {
		return exitMalformed
	}
	if len(f.Positionals) > 0 {
		slog.Error("route independence: unexpected arguments (use --flag=value)", "args", f.Positionals)
		return exitMalformed
	}
	producer, model := f.String("producer", ""), f.String("model", "")
	if producer == "" || model == "" {
		slog.Error("route independence: --producer and --model are required")
		return exitMalformed
	}
	wantHash, pinned := f.StringPtr("policy-hash"), f.Has("policy-hash")
	if pinned && (wantHash == nil || *wantHash == "") {
		slog.Error("route independence: --policy-hash needs a value")
		return exitMalformed
	}
	cfg, err := loadSelectedRoutingConfig(f.String("policy", ""))
	if err != nil {
		slog.Error("route independence", "error", err)
		return 2
	}
	if pinned && *wantHash != cfg.PolicyHash {
		slog.Error("route independence: the policy changed since it was verified", "policy", cfg.PolicySource, "verified", *wantHash, "now", cfg.PolicyHash)
		return 2
	}
	got, err := routing.NewResolver(cfg).ReviewerIndependence(producer, model)
	if err != nil {
		slog.Error("route independence", "error", err)
		return 1
	}
	if flagJSON {
		_ = json.NewEncoder(os.Stdout).Encode(got)
	} else if got.Independent {
		fmt.Println("independent")
	} else {
		fmt.Println(got.Reason)
	}
	if !got.Independent {
		return exitConstraintViolation
	}
	return 0
}

// routeFlagsValid refuses, before any policy is chosen, a flag the subcommand
// does not take and a --policy given with no value. Either would otherwise
// fall back silently: a misspelt --policy or an empty expansion of one to the
// environment's policy, a misspelt --effort-override to the default effort
// (GPT-6.3 Astra review of intercore #75 at e9bee86a). Global flags such as
// --json never reach a subcommand.
func routeFlagsValid(cmd string, f *cli.Flags, allowed ...string) bool {
	if bad := f.Unknown(allowed...); len(bad) > 0 {
		slog.Error("route "+cmd+": unknown flags", "flags", bad)
		return false
	}
	if f.Has("policy") && f.String("policy", "") == "" {
		slog.Error("route " + cmd + ": --policy needs a value (use --policy=<path>)")
		return false
	}
	return true
}

// Exit codes for `ic route decide` — the spec's typed failures (§3, Q-3.2).
// Distinct codes let a harness adapter detect WHY routing failed and honor the
// fail-closed obligation: any non-zero exit means halt, never native fallback.
const (
	exitDecision            = 0 // a decision was produced
	exitNoEligible          = 1 // no deployment survived filtering
	exitMalformed           = 3 // bad/missing input
	exitConstraintViolation = 4 // an applicable constraint blocked every candidate
)

// cmdRouteRecordEvidence records an escalation or gate evidence event to the
// decision store, so a harness (e.g. the Hermes adapter on a local host) can make
// escalation/gate outcomes observable via `ic route list` by shelling out to
// `ic`, with no Go library linkage. This is the emission entry point for the
// DoD's "escalation/gate-execution observable in evidence" clause.
func cmdRouteRecordEvidence(ctx context.Context, args []string) int {
	f := cli.ParseFlags(args)
	kind := f.String("kind", "")
	if kind != "escalation" && kind != "gate" {
		fmt.Fprintln(os.Stderr, "ic route record-evidence: --kind=escalation|gate is required")
		return exitMalformed
	}
	if len(f.Positionals) > 0 {
		fmt.Fprintf(os.Stderr, "ic route record-evidence: unexpected arguments %q (use --flag=value)\n", f.Positionals)
		return exitMalformed
	}

	projectDir := f.String("project", "")
	if projectDir == "" {
		if wd, werr := os.Getwd(); werr == nil {
			projectDir = wd
		}
	}

	boolKey := "executed"
	if kind == "escalation" {
		boolKey = "exhausted"
	}
	flagTrue, berr := strictBoolFlag(f, boolKey)
	if berr != nil {
		fmt.Fprintf(os.Stderr, "ic route record-evidence: %v\n", berr)
		return exitMalformed
	}

	var esc routing.EscalationEvidence
	var gate routing.GateEvidence
	var verr error
	switch kind {
	case "escalation":
		esc = routing.EscalationEvidence{
			ChainKey:   f.String("chain", ""),
			FromModel:  f.String("from", ""),
			ToModel:    f.String("to", ""),
			StrikeMode: f.String("mode", ""),
			Detail:     f.String("detail", ""),
			Exhausted:  flagTrue,
			Agent:      f.String("agent", ""),
			ProjectDir: projectDir,
			RunID:      f.String("run", ""),
			SessionID:  f.String("session", ""),
		}
		verr = esc.Validate()
	case "gate":
		gate = routing.GateEvidence{
			Gate:       f.String("gate", ""),
			Model:      f.String("model", ""),
			Executed:   flagTrue,
			Agent:      f.String("agent", ""),
			ProjectDir: projectDir,
			RunID:      f.String("run", ""),
			SessionID:  f.String("session", ""),
		}
		verr = gate.Validate()
	}
	if verr != nil {
		fmt.Fprintf(os.Stderr, "ic route record-evidence: %v\n", verr)
		return exitMalformed
	}

	d, err := openDB()
	if err != nil {
		slog.Error("route record-evidence", "error", err)
		return 2
	}
	defer d.Close()
	store := routing.NewDecisionStore(d.SqlDB())

	var id int64
	if kind == "escalation" {
		id, err = store.RecordEscalation(ctx, esc)
	} else {
		id, err = store.RecordGate(ctx, gate)
	}
	if err != nil {
		slog.Error("route record-evidence", "error", err)
		return 2
	}

	if flagJSON {
		json.NewEncoder(os.Stdout).Encode(map[string]any{"id": id, "kind": kind})
	} else {
		fmt.Printf("Evidence recorded: id=%d kind=%s\n", id, kind)
	}
	return 0
}

// dataLabelRE is the shape of a data-sensitivity label. A value that does not
// match could never equal a constraint's label, so it would silently skip the
// trust-zone rule; reject it instead.
var dataLabelRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// strictBoolFlag reads an optional boolean flag. A bare flag is true; a value
// must parse as a boolean, so a typo such as --executed=flase is an error
// rather than a silent false.
func strictBoolFlag(f *cli.Flags, key string) (bool, error) {
	if !f.Has(key) {
		return false, nil
	}
	p := f.StringPtr(key)
	if p == nil {
		return true, nil // bare --flag
	}
	v := *p
	if v == "" {
		return false, fmt.Errorf("--%s= has an empty value (use --%s, --%s=true or --%s=false)", key, key, key, key)
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("--%s=%q is not a boolean (use true or false)", key, v)
	}
	return b, nil
}

// knownDataLabelList renders the accepted labels, sorted, for error messages.
func knownDataLabelList() string {
	labels := make([]string, 0, len(routing.KnownDataLabels))
	for l := range routing.KnownDataLabels {
		labels = append(labels, l)
	}
	sort.Strings(labels)
	return strings.Join(labels, ", ")
}

// harnessNote formats the optional harness for the rationale string.
func harnessNote(h string) string {
	if h == "" {
		return ""
	}
	return " harness=" + h
}

// cmdRouteDecide is the registry-based, constraint-enforcing decision path
// (spec §3). It loads the registry, applies trust-zone constraints against the
// task descriptor, and emits the eligible deployments (or a typed block).
// This is what a harness (Clavain, Codex, Hermes) actually calls.
func cmdRouteDecide(ctx context.Context, args []string) int {
	f := cli.ParseFlags(args)
	class := f.String("class", "")
	role := f.String("role", "")
	data := f.String("data", "")       // data-sensitivity label, e.g. client-confidential
	harness := f.String("harness", "") // selects the per-harness binding (Q-3.1); optional
	registryPath := f.String("registry", "")

	if class == "" || role == "" {
		fmt.Fprintln(os.Stderr, "ic route decide: --class and --role are required")
		return exitMalformed
	}
	// The sensitivity label gates trust-zone enforcement, so a malformed
	// spelling must fail closed rather than silently drop the constraint:
	// `--data client-confidential` (space form) parses as a bare flag plus a
	// positional and would otherwise leave data empty.
	if len(f.Positionals) > 0 {
		fmt.Fprintf(os.Stderr, "ic route decide: unexpected arguments %q (use --flag=value)\n", f.Positionals)
		return exitMalformed
	}
	// An unrecognised flag (`--dtaa=client-confidential`) would otherwise be
	// ignored and drop the trust-zone constraint, so it fails closed too.
	if bad := f.Unknown("class", "role", "data", "harness", "registry"); len(bad) > 0 {
		fmt.Fprintf(os.Stderr, "ic route decide: unknown flag(s) --%s (known: --class, --role, --data, --harness, --registry)\n", strings.Join(bad, ", --"))
		return exitMalformed
	}
	for _, k := range []string{"class", "role", "data", "harness", "registry"} {
		if f.Has(k) && f.String(k, "") == "" {
			fmt.Fprintf(os.Stderr, "ic route decide: --%s needs a value (use --%s=<value>)\n", k, k)
			return exitMalformed
		}
	}
	if data != "" && !dataLabelRE.MatchString(data) {
		fmt.Fprintf(os.Stderr, "ic route decide: --data %q is not a sensitivity label (lowercase letters, digits and hyphens)\n", data)
		return exitMalformed
	}
	if data != "" && !routing.KnownDataLabels[data] {
		fmt.Fprintf(os.Stderr, "ic route decide: --data %q is not a known sensitivity label (known: %s)\n", data, knownDataLabelList())
		return exitMalformed
	}
	if registryPath == "" {
		registryPath = findConfigFile("registry.yaml")
	}
	if registryPath == "" {
		fmt.Fprintln(os.Stderr, "ic route decide: registry not found (pass --registry=<path>)")
		return exitMalformed
	}

	reg, err := routing.LoadRegistry(registryPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ic route decide: %v\n", err)
		return exitMalformed
	}

	td := routing.TaskDescriptor{Role: role, Class: class, Fields: map[string]string{}}
	if data != "" {
		td.Fields["data"] = data
	}
	if harness != "" {
		td.Fields["harness"] = harness // selects per-harness binding once bindings load from routing.yaml
	}

	// v1 constraint set: the client-confidential trust-zone rule (the DoD's
	// first clause). Future: load the constraints block from routing.yaml.
	constraints := []routing.Constraint{{
		Match:            map[string]string{"data": "client-confidential"},
		RequireTrustZone: []routing.TrustZone{routing.ZoneLocal, routing.ZoneApprovedVendor},
	}}

	eligible := reg.EligibleDeployments(constraints, td)

	// Distinguish "constraint blocked everything" from "registry was empty":
	// if a constraint applies and nothing is eligible, that is a fail-closed
	// constraint violation (exit 4), not a plain no-model (exit 1).
	if len(eligible) == 0 {
		constraintApplied := false
		for _, c := range constraints {
			if c.Applies(td) {
				constraintApplied = true
				break
			}
		}
		code := exitNoEligible
		reason := "no eligible deployment"
		if constraintApplied {
			code = exitConstraintViolation
			reason = "constraint-violation: no deployment satisfies the trust-zone requirement for this task"
		}
		if flagJSON {
			json.NewEncoder(os.Stdout).Encode(map[string]any{
				"decision": nil, "eligible": []string{}, "reason": reason,
				"exit_code": code,
			})
		} else {
			fmt.Fprintln(os.Stderr, reason)
		}
		return code
	}

	// Deterministic pick for now: first eligible by sorted key. (Vector-based
	// ranking is the next mechanism step; the contract surface is stable.)
	sort.Strings(eligible)
	chosen := eligible[0]

	rationale := fmt.Sprintf("role=%s class=%s%s → %s (%d eligible)",
		role, class, harnessNote(harness), chosen, len(eligible))
	out := map[string]any{
		"model":              chosen,
		"role":               role,
		"class":              class,
		"harness":            harness,
		"eligible":           eligible,
		"registry_as_of":     reg.Version,
		"verification_gates": []string{}, // populated when gates wire in
		"rationale":          rationale,  // one-liner (Q-3.3); full trace via `ic route explain`
	}
	if flagJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.Encode(out)
	} else {
		fmt.Println(chosen)
	}
	return exitDecision
}

// findConfigFile searches for a config file by walking up from CWD.
func findConfigFile(name string) string {
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}

	for {
		// Check common config locations relative to project root
		candidates := []string{
			filepath.Join(dir, "os", "clavain", "config", name),
			filepath.Join(dir, "config", name),
		}
		for _, c := range candidates {
			if _, err := os.Stat(c); err == nil {
				return c
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

func loadRoutingConfig() (*routing.Config, error) { return loadSelectedRoutingConfig("") }

func loadSelectedRoutingConfig(policy string) (*routing.Config, error) {
	routingPath, err := routing.ResolvePolicyPath(policy)
	if err != nil {
		return nil, err
	}

	// Look for agent-roles.yaml near the routing.yaml (sibling or known paths)
	rolesPath := ""
	routingDir := filepath.Dir(routingPath)
	// Walk up from routingDir to find project root, then check known locations
	candidates := []string{
		filepath.Join(routingDir, "agent-roles.yaml"),
	}
	// From os/clavain/config/ → project root is ../../../
	// From config/ → project root is ../
	for _, rel := range []string{
		filepath.Join(routingDir, "..", "..", "..", "interverse", "interflux", "config", "flux-drive", "agent-roles.yaml"),
		filepath.Join(routingDir, "..", "interverse", "interflux", "config", "flux-drive", "agent-roles.yaml"),
	} {
		candidates = append(candidates, rel)
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			rolesPath = c
			break
		}
	}

	return routing.LoadConfig(routingPath, rolesPath)
}

func cmdRouteModel(ctx context.Context, args []string) int {
	f := cli.ParseFlags(args)
	phase := f.String("phase", "")
	category := f.String("category", "")
	agent := f.String("agent", "")

	cfg, err := loadSelectedRoutingConfig(f.String("policy", ""))
	if err != nil {
		slog.Error("route model", "error", err)
		return 2
	}

	r := routing.NewResolver(cfg)
	opts := routing.ResolveOpts{
		Phase:    phase,
		Category: category,
		Agent:    agent,
	}
	var calibration *routing.CalibrationArtifact
	if f.Has("calibration") {
		calibration = routing.ReadCalibration(f.String("calibration", ""))
	}
	resolved := r.ResolveModelDetailed(opts, calibration)
	model := resolved.Model

	if flagJSON {
		out := map[string]any{
			"model":    model,
			"phase":    phase,
			"category": category,
			"agent":    agent,
		}
		if resolved.Calibration != nil {
			out["calibration"] = resolved.Calibration
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.Encode(out)
	} else {
		fmt.Println(model)
	}
	return 0
}

func cmdRouteBatch(ctx context.Context, args []string) int {
	f := cli.ParseFlags(args)
	phase := f.String("phase", "")
	agents := f.Positionals

	if len(agents) == 0 {
		fmt.Fprintf(os.Stderr, "ic route batch: provide agent names as positional args\n")
		return 3
	}

	cfg, err := loadSelectedRoutingConfig(f.String("policy", ""))
	if err != nil {
		slog.Error("route batch", "error", err)
		return 2
	}

	r := routing.NewResolver(cfg)
	var calibration *routing.CalibrationArtifact
	if f.Has("calibration") {
		calibration = routing.ReadCalibration(f.String("calibration", ""))
	}
	result := r.ResolveBatchDetailed(agents, phase, calibration)

	if flagJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if calibration == nil {
			enc.Encode(result.Models)
		} else {
			enc.Encode(result)
		}
	} else {
		for _, agent := range agents {
			fmt.Printf("%s\t%s\n", agent, result.Models[agent])
		}
	}
	return 0
}

func cmdRouteDispatch(ctx context.Context, args []string) int {
	f := cli.ParseFlags(args)
	// validator-relationship is accepted and unused here: Clavain passes it
	// when it re-resolves an experiment route.
	if !routeFlagsValid("dispatch", f, "tier", "role", "type", "phase", "policy", "context-file",
		"producer-identity", "policy-profile", "effort-override", "calibration", "validator-relationship") {
		return exitMalformed
	}
	tier := f.String("tier", "")
	role := f.String("role", "")
	subagentType := f.String("type", "")
	currentPhase := f.String("phase", "")
	// The only positional is the legacy tier (`ic route dispatch <tier>`), and
	// only when no flag names what to resolve.
	if len(f.Positionals) > 0 {
		if role != "" || subagentType != "" || f.Has("tier") || len(f.Positionals) > 1 {
			slog.Error("route dispatch: unexpected arguments (use --flag=value)", "args", f.Positionals)
			return exitMalformed
		}
		tier = f.Positionals[0]
	}
	if f.Has("effort-override") && (role == "" || f.String("effort-override", "") == "") {
		fmt.Fprintln(os.Stderr, "--effort-override requires --role and a nonempty value (low, medium, high, xhigh)")
		return 3
	}

	if role != "" {
		cfg, err := loadSelectedRoutingConfig(f.String("policy", ""))
		if err != nil {
			slog.Error("route dispatch", "error", err)
			return 2
		}
		decisionContext, err := readDecisionContext(f.String("context-file", ""))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 3
		}
		if f.Has("effort-override") {
			effort := f.String("effort-override", "")
			decisionContext.EffortOverride = &effort
		}
		resolver := routing.NewResolver(cfg)
		resolved, err := resolver.ResolveDecision(role, f.String("producer-identity", ""), f.String("policy-profile", ""), decisionContext)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if f.Has("calibration") {
			artifact := routing.ReadCalibration(f.String("calibration", ""))
			resolved.Calibration = resolver.DiagnoseRoleCalibration(artifact)
		}
		if flagJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(resolved)
		} else {
			fmt.Println(resolved.Profile.Model)
		}
		return 0
	}

	// When --type is provided, resolve subagent type to model via dispatch tiers
	if subagentType != "" {
		cfg, err := loadSelectedRoutingConfig(f.String("policy", ""))
		if err != nil {
			slog.Error("route dispatch", "error", err)
			return 2
		}
		r := routing.NewResolver(cfg)

		// Try type:phase first, then type alone
		var model string
		if currentPhase != "" {
			model = r.ResolveDispatchTier(subagentType + ":" + currentPhase)
		}
		if model == "" {
			model = r.ResolveDispatchTier(subagentType)
		}

		if flagJSON {
			out := map[string]string{"type": subagentType, "phase": currentPhase, "model": model}
			enc := json.NewEncoder(os.Stdout)
			enc.Encode(out)
		} else {
			if model == "" {
				fmt.Fprintf(os.Stderr, "type %q: no dispatch tier found\n", subagentType)
				return 1
			}
			fmt.Println(model)
		}
		return 0
	}

	// Original --tier path (backward compat)
	if tier == "" {
		fmt.Fprintf(os.Stderr, "ic route dispatch: requires --role=<name>, --tier=<name>, or --type=<name>\n")
		return 3
	}

	cfg, err := loadSelectedRoutingConfig(f.String("policy", ""))
	if err != nil {
		slog.Error("route dispatch", "error", err)
		return 2
	}

	r := routing.NewResolver(cfg)
	model := r.ResolveDispatchTier(tier)

	if model == "" {
		fmt.Fprintf(os.Stderr, "tier %q: not found (checked fallbacks)\n", tier)
		return 1
	}

	if flagJSON {
		out := map[string]string{"tier": tier, "model": model}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.Encode(out)
	} else {
		fmt.Println(model)
	}
	return 0
}

func cmdRouteTable(ctx context.Context, args []string) int {
	f := cli.ParseFlags(args)
	phase := f.String("phase", "")

	cfg, err := loadSelectedRoutingConfig(f.String("policy", ""))
	if err != nil {
		slog.Error("route table", "error", err)
		return 2
	}

	r := routing.NewResolver(cfg)

	if flagJSON {
		table := buildRouteTable(r, cfg, phase)
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.Encode(table)
	} else {
		printRouteTable(r, cfg, phase)
	}
	return 0
}

type routeTableEntry struct {
	Agent    string `json:"agent"`
	Category string `json:"category"`
	Model    string `json:"model"`
	Floor    string `json:"floor,omitempty"`
}

func buildRouteTable(r *routing.Resolver, cfg *routing.Config, phase string) []routeTableEntry {
	var entries []routeTableEntry

	// Collect all known agents from overrides and roles
	agents := map[string]bool{}
	for a := range cfg.Subagents.Overrides {
		agents[a] = true
	}
	for _, role := range cfg.Roles.Roles {
		for _, a := range role.Agents {
			agents[a] = true
		}
	}

	floors := cfg.SafetyFloors()

	for agent := range agents {
		category := routing.InferCategoryExported(agent)
		model := r.ResolveModel(routing.ResolveOpts{
			Phase:    phase,
			Category: category,
			Agent:    agent,
		})
		entry := routeTableEntry{
			Agent:    agent,
			Category: category,
			Model:    model,
		}
		// Check if floor was applied (try full name, then stripped short name)
		if f, ok := floors[agent]; ok {
			entry.Floor = f
		} else if strings.Contains(agent, ":") {
			parts := strings.Split(agent, ":")
			short := parts[len(parts)-1]
			if f, ok := floors[short]; ok {
				entry.Floor = f
			}
		}
		entries = append(entries, entry)
	}

	return entries
}

func printRouteTable(r *routing.Resolver, cfg *routing.Config, phase string) {
	entries := buildRouteTable(r, cfg, phase)

	if phase != "" {
		fmt.Printf("Phase: %s\n", phase)
	}
	fmt.Printf("%-40s %-12s %-8s %s\n", "AGENT", "CATEGORY", "MODEL", "FLOOR")
	fmt.Println(strings.Repeat("-", 72))

	for _, e := range entries {
		floor := e.Floor
		if floor == "" {
			floor = "-"
		}
		fmt.Printf("%-40s %-12s %-8s %s\n", e.Agent, e.Category, e.Model, floor)
	}
}

// isPermutation reports whether b is a reordering of a: same elements, same
// multiplicities, in any order. Used to fail closed on a --cross-lab-reorder
// value whose to/from lists don't actually describe a reordering.
func isPermutation(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	count := make(map[string]int, len(a))
	for _, x := range a {
		count[x]++
	}
	for _, x := range b {
		count[x]--
	}
	for _, v := range count {
		if v != 0 {
			return false
		}
	}
	return true
}

func cmdRouteRecord(ctx context.Context, args []string) int {
	f := cli.ParseFlags(args)
	var opts routing.RecordDecisionOpts
	opts.DispatchID = f.String("dispatch", "")
	opts.RunID = f.String("run", "")
	opts.SessionID = f.String("session", "")
	opts.BeadID = f.String("bead", "")
	opts.ProjectDir = f.String("project", "")
	opts.Phase = f.String("phase", "")
	opts.Agent = f.String("agent", "")
	opts.Category = f.String("category", "")
	opts.SelectedModel = f.String("model", "")
	opts.RuleMatched = f.String("rule", "")
	opts.FloorApplied = f.Bool("floor-applied")
	opts.FloorFrom = f.String("floor-from", "")
	opts.FloorTo = f.String("floor-to", "")
	opts.Candidates = f.String("candidates", "")
	opts.Excluded = f.String("excluded", "")
	opts.PolicyHash = f.String("policy-hash", "")
	opts.OverrideID = f.String("override-id", "")
	opts.ContextJSON = f.String("context", "")
	contextFields := routing.DecisionContextFields{
		Role:                  f.String("role", ""),
		Profile:               f.String("profile", ""),
		ProducerIdentity:      f.String("producer-identity", ""),
		ValidatorRelationship: f.String("validator-relationship", ""),
		FallbackReason:        f.String("fallback-reason", ""),
	}
	if raw := f.String("cross-lab-reorder", ""); raw != "" {
		var reorder routing.CandidateReorder
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&reorder); err != nil {
			slog.Error("route record: invalid --cross-lab-reorder", "error", err)
			return 3
		}
		// dec.More() only reports another element within the current array or
		// object; it does not see trailing bytes after a complete top-level
		// value (e.g. a stray "}" or a second JSON value). Reading one more
		// token and requiring io.EOF catches both: a malformed trailing byte
		// surfaces its own decode error, and a well-formed extra value simply
		// succeeds in reading a token, so report that case explicitly instead
		// of stringifying a nil error.
		if tok, err := dec.Token(); err != io.EOF {
			if err == nil {
				err = fmt.Errorf("unexpected additional value starting with %v", tok)
			}
			slog.Error("route record: invalid --cross-lab-reorder", "error", fmt.Errorf("trailing data after JSON value: %w", err))
			return 3
		}
		if len(reorder.From) == 0 || len(reorder.To) == 0 || !isPermutation(reorder.From, reorder.To) {
			slog.Error("route record: --cross-lab-reorder requires non-empty from/to that are permutations of each other")
			return 3
		}
		contextFields.CrossLabReorder = &reorder
	}
	if opts.ContextJSON != "" || contextFields != (routing.DecisionContextFields{}) {
		merged, err := routing.BuildDecisionContext(opts.ContextJSON, contextFields)
		if err != nil {
			slog.Error("route record: invalid context", "error", err)
			return 3
		}
		opts.ContextJSON = merged
	}

	if complexity := f.String("complexity", ""); complexity != "" {
		if v, err := strconv.Atoi(complexity); err == nil {
			opts.Complexity = v
		}
	}

	if opts.Agent == "" || opts.SelectedModel == "" || opts.RuleMatched == "" {
		slog.Error("route record: --agent, --model, and --rule are required")
		return 3
	}
	if opts.ProjectDir == "" {
		if wd, err := os.Getwd(); err == nil {
			opts.ProjectDir = wd
		}
	}

	d, err := openDB()
	if err != nil {
		slog.Error("route record failed", "error", err)
		return 2
	}
	defer d.Close()

	store := routing.NewDecisionStore(d.SqlDB())
	id, err := store.Record(ctx, opts)
	if err != nil {
		slog.Error("route record failed", "error", err)
		return 2
	}

	if flagJSON {
		json.NewEncoder(os.Stdout).Encode(map[string]interface{}{
			"id":    id,
			"agent": opts.Agent,
			"model": opts.SelectedModel,
			"rule":  opts.RuleMatched,
		})
	} else {
		fmt.Printf("Routing decision recorded: id=%d agent=%s model=%s rule=%s\n",
			id, opts.Agent, opts.SelectedModel, opts.RuleMatched)
	}
	return 0
}

func cmdRouteList(ctx context.Context, args []string) int {
	f := cli.ParseFlags(args)
	var opts routing.ListDecisionOpts
	opts.ProjectDir = f.String("project", "")
	opts.Agent = f.String("agent", "")
	opts.Model = f.String("model", "")
	opts.DispatchID = f.String("dispatch", "")

	if f.Has("since") {
		v, err := f.Int64("since", 0)
		if err == nil {
			opts.Since = v
		}
	}
	if f.Has("until") {
		v, err := f.Int64("until", 0)
		if err == nil {
			opts.Until = v
		}
	}
	if f.Has("limit") {
		v, err := f.Int("limit", 0)
		if err == nil {
			opts.Limit = v
		}
	}

	d, err := openDB()
	if err != nil {
		slog.Error("route list failed", "error", err)
		return 2
	}
	defer d.Close()

	store := routing.NewDecisionStore(d.SqlDB())
	decisions, err := store.List(ctx, opts)
	if err != nil {
		slog.Error("route list failed", "error", err)
		return 2
	}

	if flagJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.Encode(decisions)
	} else {
		if len(decisions) == 0 {
			fmt.Println("No routing decisions found.")
			return 0
		}
		fmt.Printf("%-6s %-35s %-8s %-18s %s\n", "ID", "AGENT", "MODEL", "RULE", "DECIDED")
		fmt.Println(strings.Repeat("-", 80))
		for _, dec := range decisions {
			fmt.Printf("%-6d %-35s %-8s %-18s %s\n",
				dec.ID, dec.Agent, dec.SelectedModel, dec.RuleMatched,
				time.Unix(dec.DecidedAt, 0).Format("2006-01-02 15:04"))
		}
	}
	return 0
}

// Strict decoding catches misspelled classification fields instead of demoting work.
func readDecisionContext(path string) (routing.DecisionContext, error) {
	var c routing.DecisionContext
	if path == "" {
		return c, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, err
	}
	var extra interface{}
	if err := dec.Decode(&extra); err != io.EOF {
		return c, fmt.Errorf("decision context must contain one JSON object")
	}
	return c, nil
}
