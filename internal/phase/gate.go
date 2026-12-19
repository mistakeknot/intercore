package phase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/mistakeknot/intercore/internal/runtrack"
	exported "github.com/mistakeknot/intercore/pkg/phase"
	"github.com/mistakeknot/intercore/pkg/runtimeproof"
)

// EventOverride is the event type for manual gate overrides.
const EventOverride = "override"

// Check type constants for gateRules.
const (
	CheckArtifactExists         = "artifact_exists"
	CheckAgentsComplete         = "agents_complete"
	CheckVerdictExists          = "verdict_exists"
	CheckVerdictClean           = "verdict_clean"
	CheckChildrenAtPhase        = "children_at_phase"
	CheckUpstreamsAtPhase       = "upstreams_at_phase"
	CheckBudgetNotExceeded      = "budget_not_exceeded"
	CheckRuntimeEvidence        = "runtime_evidence"
	RuntimeEvidenceArtifactType = "runtime-evidence/v1"
)

// RuntrackQuerier abstracts runtrack.Store queries needed by gate evaluation.
// Implemented by runtrack.Store; tests can use stubs.
type RuntrackQuerier interface {
	CountArtifacts(ctx context.Context, runID, phase string) (int, error)
	CountActiveAgents(ctx context.Context, runID string) (int, error)
	LatestActiveArtifactByType(ctx context.Context, runID, typ string) (*runtrack.Artifact, error)
}

// VerdictQuerier abstracts dispatch.Store queries needed by gate evaluation.
// Implemented by dispatch.Store; tests can use stubs.
type VerdictQuerier interface {
	HasVerdict(ctx context.Context, scopeID string) (bool, error)
	// CountUncleanVerdicts returns the number of dispatches in scope whose
	// verdict_status indicates a non-clean outcome (fail/error). Used by the
	// verdict_clean ship gate.
	CountUncleanVerdicts(ctx context.Context, scopeID string) (int, error)
}

// PortfolioQuerier abstracts queries for portfolio run children.
// Implemented by phase.Store; tests can use stubs.
type PortfolioQuerier interface {
	GetChildren(ctx context.Context, runID string) ([]*Run, error)
}

// DepQuerier abstracts dependency graph queries for gate evaluation.
// Implemented by portfolio.DepStore; tests can use stubs.
type DepQuerier interface {
	GetUpstream(ctx context.Context, portfolioRunID, downstream string) ([]string, error)
}

// BudgetQuerier abstracts budget checking for gate evaluation.
// Implemented by budget.Checker via an adapter; tests can use stubs.
type BudgetQuerier interface {
	IsBudgetExceeded(ctx context.Context, runID string) (bool, error)
}

// GateCondition represents a single check within a gate evaluation.
type GateCondition struct {
	Check  string `json:"check"`
	Phase  string `json:"phase,omitempty"`
	Result string `json:"result"`
	Count  *int   `json:"count,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// GateEvidence is the structured result of a gate evaluation.
type GateEvidence struct {
	Conditions []GateCondition `json:"conditions"`
}

// String serializes evidence to JSON for storage in phase_events.reason.
func (e *GateEvidence) String() string {
	b, err := json.Marshal(e)
	if err != nil {
		return fmt.Sprintf(`{"error":%q}`, err.Error())
	}
	return string(b)
}

// GateCheckResult is the public result of a dry-run gate evaluation.
type GateCheckResult struct {
	RunID     string
	FromPhase string
	ToPhase   string
	Result    string
	Tier      string
	Source    string // "default", "calibrated", "spec", "per-run"
	Evidence  *GateEvidence
}

// GateCalibrationKey returns the canonical map key for calibrated tier lookups.
// Delegates to pkg/phase.GateCalibrationKey for internal callers.
func GateCalibrationKey(checkType, fromPhase, toPhase string) string {
	return exported.GateCalibrationKey(checkType, fromPhase, toPhase)
}

// gateRule defines a single gate check to perform for a phase transition.
type gateRule struct {
	check string // CheckArtifactExists, CheckAgentsComplete, CheckVerdictExists
	phase string // which phase's artifacts to check (empty = not applicable)
	tier  string // "hard" or "soft" — per-rule tier override (empty = use cfg.Priority)
}

// gateRules maps (from, to) phase pairs to their required checks.
// Transitions not in this table have no gate requirements.
// Skip-transitions (complexity-based phase skipping) bypass this table entirely.
var gateRules = map[[2]string][]gateRule{
	{PhaseGoalFormed, PhasePlanned}: {
		{check: CheckArtifactExists, phase: PhaseGoalFormed},
	},
	{PhaseBrainstorm, PhaseBrainstormReviewed}: {
		{check: CheckArtifactExists, phase: PhaseBrainstorm},
	},
	{PhaseBrainstormReviewed, PhaseStrategized}: {
		{check: CheckArtifactExists, phase: PhaseBrainstormReviewed},
	},
	{PhaseStrategized, PhasePlanned}: {
		{check: CheckArtifactExists, phase: PhaseStrategized},
	},
	{PhasePlanned, PhaseExecuting}: {
		{check: CheckArtifactExists, phase: PhasePlanned},
	},
	{PhaseExecuting, PhaseReview}: {
		{check: CheckAgentsComplete},
	},
	{PhaseReview, PhasePolish}: {
		{check: CheckVerdictExists},
	},
	// polish → reflect: no gate requirements (pass-through)
	// reflect → done: soft gate — requires reflect artifact
	{PhaseReflect, PhaseDone}: {
		{check: CheckArtifactExists, phase: PhaseReflect},
	},
}

// transitionRules is shared by evaluation and inspection. Never append to a
// shared backing array when injecting per-run checks.
func transitionRules(run *Run, cfg GateConfig, from, to string, runtimeTerminal bool) (rules []gateRule, source string, usingDefaults bool) {
	// Look up rules for this transition.
	// Precedence: per-run stored rules > agency spec rules > hardcoded defaults.
	key := from + "→" + to
	if run.GateRules != nil {
		source = "per-run"
		if rr, ok := run.GateRules[key]; ok {
			for _, r := range rr {
				rules = append(rules, gateRule{check: r.Check, phase: r.Phase, tier: r.Tier})
			}
		}
	} else if len(cfg.SpecRules) > 0 {
		source = "spec"
		for _, sr := range cfg.SpecRules {
			rules = append(rules, gateRule{check: sr.Check, phase: sr.Phase, tier: sr.Tier})
		}
	} else if hr, ok := gateRules[[2]string{from, to}]; ok {
		source = "default"
		usingDefaults = true
		rules = hr[:len(hr):len(hr)]
	} else {
		source = "default"
		usingDefaults = true
	}

	// Portfolio runs: inject children_at_phase check for every transition
	isPortfolio := run.ProjectDir == ""
	if isPortfolio {
		rules = append(rules, gateRule{check: CheckChildrenAtPhase, phase: to})
	}

	// Child runs with a parent: inject upstreams_at_phase check for every transition
	if run.ParentRunID != nil && *run.ParentRunID != "" {
		rules = append(rules, gateRule{check: CheckUpstreamsAtPhase, phase: to})
	}

	// Budget enforcement: inject budget check for runs with budget_enforce=true
	if run.BudgetEnforce {
		rules = append(rules, gateRule{check: CheckBudgetNotExceeded})
	}

	if runtimeTerminal {
		found := false
		for _, rule := range rules {
			if rule.check == CheckRuntimeEvidence {
				found = true
				break
			}
		}
		if !found {
			rules = append(rules, gateRule{check: CheckRuntimeEvidence, tier: TierHard})
		}
		if source == "" || cfg.Priority >= 4 {
			source = "required"
		}
	}
	return rules, source, usingDefaults
}

// DeclaredRules lists stored and built-in obligations, including injected
// checks. Caller-supplied specs, priorities and calibration are not persisted.
// No condition is evaluated and no bypass is applied here.
func DeclaredRules(run *Run, from, to string) ([]GateRuleInfo, string) {
	config, err := RuntimeEvidenceForRun(run)
	required := to == PhaseDone && ChainIsTerminal(ResolveChain(run), to) && (config.Required || err != nil)
	rules, source, _ := transitionRules(run, GateConfig{}, from, to, required)
	out := make([]GateRuleInfo, 0, len(rules))
	for _, r := range rules {
		out = append(out, GateRuleInfo{Check: r.check, Phase: r.phase, Tier: r.tier})
	}
	return out, source
}

// evaluateGate checks whether a phase transition should be allowed.
// Returns gate result, tier, source, structured evidence, and any error.
func evaluateGate(ctx context.Context, run *Run, cfg GateConfig, from, to string, rt RuntrackQuerier, vq VerdictQuerier, pq PortfolioQuerier, dq DepQuerier, bq BudgetQuerier) (result, tier, source string, evidence *GateEvidence, err error) {
	runtimeConfig, runtimeMetadataErr := RuntimeEvidenceForRun(run)
	terminalTransition := to == PhaseDone && ChainIsTerminal(ResolveChain(run), to)
	// Malformed close-gate metadata is itself a hard terminal failure. Treating
	// the parse error as "not required" would let priority/disable bypasses run
	// before the structured runtime condition is injected.
	runtimeTerminal := terminalTransition && (runtimeConfig.Required || runtimeMetadataErr != nil)

	if cfg.DisableAll && !runtimeTerminal {
		slog.Warn("gate bypass: --disable-gates used", "run_id", run.ID, "from", from, "to", to)
		return GateNone, TierNone, "default", nil, nil
	}

	// Determine tier from priority
	switch {
	case cfg.Priority <= 1:
		tier = TierHard
	case cfg.Priority <= 3:
		tier = TierSoft
	default:
		if !runtimeTerminal {
			slog.Warn("gate bypass: priority >= 4 disables all gate checks", "run_id", run.ID, "priority", cfg.Priority, "from", from, "to", to)
			return GateNone, TierNone, "default", nil, nil
		}
		tier = TierHard
	}

	rules, source, usingDefaults := transitionRules(run, cfg, from, to, runtimeTerminal)
	if runtimeTerminal {
		tier = TierHard
	}

	if len(rules) == 0 {
		return GatePass, tier, source, nil, nil
	}

	// Per-rule tier overrides: escalate overall tier if any rule is stricter.
	// "hard" > "soft" > "" (default from cfg.Priority).
	for _, rule := range rules {
		if rule.tier == TierHard {
			tier = TierHard
			break // can't escalate further
		}
		if rule.tier == TierSoft && tier != TierHard {
			tier = TierSoft
		}
	}

	// Calibrated tier overrides: only apply when using hardcoded defaults.
	// Per-run and spec rules represent explicit user configuration — calibration
	// should not override those. Calibration can only escalate (soft→hard).
	if usingDefaults && cfg.CalibratedTiers != nil {
		for _, rule := range rules {
			calKey := GateCalibrationKey(rule.check, from, to)
			if calTier, ok := cfg.CalibratedTiers[calKey]; ok && calTier == TierHard {
				tier = TierHard
				source = "calibrated"
				break // can't escalate further
			}
		}
	}

	evidence = &GateEvidence{}
	allPass := true

	for _, rule := range rules {
		cond := GateCondition{
			Check: rule.check,
			Phase: rule.phase,
		}

		switch rule.check {
		case CheckArtifactExists:
			if rt == nil {
				cond.Result = GateFail
				cond.Detail = "no runtrack querier provided"
				allPass = false
				break
			}
			count, qerr := rt.CountArtifacts(ctx, run.ID, rule.phase)
			if qerr != nil {
				return "", "", "", nil, fmt.Errorf("gate check: %w", qerr)
			}
			cond.Count = &count
			if count > 0 {
				cond.Result = GatePass
			} else {
				cond.Result = GateFail
				cond.Detail = fmt.Sprintf("no artifacts found for phase %q", rule.phase)
				allPass = false
			}

		case CheckAgentsComplete:
			if rt == nil {
				cond.Result = GateFail
				cond.Detail = "no runtrack querier provided"
				allPass = false
				break
			}
			count, qerr := rt.CountActiveAgents(ctx, run.ID)
			if qerr != nil {
				return "", "", "", nil, fmt.Errorf("gate check: %w", qerr)
			}
			cond.Count = &count
			if count == 0 {
				cond.Result = GatePass
			} else {
				cond.Result = GateFail
				cond.Detail = fmt.Sprintf("%d agents still active", count)
				allPass = false
			}

		case CheckVerdictExists:
			if vq == nil {
				cond.Result = GateFail
				cond.Detail = "no verdict querier provided"
				allPass = false
				break
			}
			scopeID := ""
			if run.ScopeID != nil {
				scopeID = *run.ScopeID
			}
			has, qerr := vq.HasVerdict(ctx, scopeID)
			if qerr != nil {
				return "", "", "", nil, fmt.Errorf("gate check: %w", qerr)
			}
			if has {
				cond.Result = GatePass
			} else {
				cond.Result = GateFail
				cond.Detail = "no passing verdict found"
				allPass = false
			}

		case CheckVerdictClean:
			// verdict_clean: the strongest ship gate. Requires that a verdict
			// exists AND that zero dispatches in scope returned a non-clean
			// (fail/error) verdict — i.e. no NEEDS_ATTENTION findings survive.
			// Wires the executor for the spec's review_clean=verdict_clean gate;
			// previously declared in YAML with no evaluator.
			if vq == nil {
				cond.Result = GateFail
				cond.Detail = "no verdict querier provided"
				allPass = false
				break
			}
			scopeID := ""
			if run.ScopeID != nil {
				scopeID = *run.ScopeID
			}
			has, qerr := vq.HasVerdict(ctx, scopeID)
			if qerr != nil {
				return "", "", "", nil, fmt.Errorf("gate check: %w", qerr)
			}
			if !has {
				cond.Result = GateFail
				cond.Detail = "no verdict found — review did not run (fail-closed)"
				allPass = false
				break
			}
			unclean, qerr := vq.CountUncleanVerdicts(ctx, scopeID)
			if qerr != nil {
				return "", "", "", nil, fmt.Errorf("gate check: %w", qerr)
			}
			cond.Count = &unclean
			if unclean == 0 {
				cond.Result = GatePass
			} else {
				cond.Result = GateFail
				cond.Detail = fmt.Sprintf("%d verdict(s) NEEDS_ATTENTION (fail/error) — not clean", unclean)
				allPass = false
			}

		case CheckChildrenAtPhase:
			if pq == nil {
				cond.Result = GateFail
				cond.Detail = "no portfolio querier provided"
				allPass = false
				break
			}
			children, qerr := pq.GetChildren(ctx, run.ID)
			if qerr != nil {
				return "", "", "", nil, fmt.Errorf("gate check: %w", qerr)
			}
			behind := 0
			for _, child := range children {
				if child.Status == StatusCompleted || child.Status == StatusCancelled {
					continue // completed/cancelled children don't block
				}
				// Failed children DO block — portfolio should not advance past a failed child
				childChain := ResolveChain(child)
				targetIdx := ChainPhaseIndex(childChain, rule.phase)
				if targetIdx < 0 {
					continue // child's chain doesn't have this phase — treat as past it
				}
				childIdx := ChainPhaseIndex(childChain, child.Phase)
				if childIdx < targetIdx {
					behind++
				}
			}
			count := behind
			cond.Count = &count
			if behind == 0 {
				cond.Result = GatePass
			} else {
				cond.Result = GateFail
				cond.Detail = fmt.Sprintf("%d children behind phase %q", behind, rule.phase)
				allPass = false
			}

		case CheckUpstreamsAtPhase:
			if dq == nil || pq == nil {
				cond.Result = GateFail
				cond.Detail = "no dep/portfolio querier provided"
				allPass = false
				break
			}
			upstreams, qerr := dq.GetUpstream(ctx, *run.ParentRunID, run.ProjectDir)
			if qerr != nil {
				return "", "", "", nil, fmt.Errorf("gate check: get upstreams: %w", qerr)
			}
			if len(upstreams) == 0 {
				cond.Result = GatePass
				cond.Detail = "no upstream dependencies"
				break
			}
			// Load all siblings to find upstream runs
			siblings, qerr := pq.GetChildren(ctx, *run.ParentRunID)
			if qerr != nil {
				return "", "", "", nil, fmt.Errorf("gate check: get siblings: %w", qerr)
			}
			count, behindDetails := upstreamBlockers(upstreams, siblings, rule.phase)
			cond.Count = &count
			if count == 0 {
				cond.Result = GatePass
			} else {
				cond.Result = GateFail
				cond.Detail = fmt.Sprintf("upstreams behind phase %q: %v", rule.phase, behindDetails)
				allPass = false
			}

		case CheckBudgetNotExceeded:
			if bq == nil {
				cond.Result = GatePass
				cond.Detail = "no budget querier provided, skipping"
				break
			}
			exceeded, qerr := bq.IsBudgetExceeded(ctx, run.ID)
			if qerr != nil {
				return "", "", "", nil, fmt.Errorf("gate check: budget: %w", qerr)
			}
			if !exceeded {
				cond.Result = GatePass
			} else {
				cond.Result = GateFail
				cond.Detail = "token budget exceeded"
				allPass = false
			}

		case CheckRuntimeEvidence:
			if cfg.DisableAll {
				cond.Result = GateFail
				cond.Detail = "runtime evidence gate cannot be disabled"
				allPass = false
				break
			}
			if runtimeMetadataErr != nil {
				cond.Result = GateFail
				cond.Detail = "runtime evidence metadata is invalid"
				allPass = false
				break
			}
			if !runtimeConfig.Ready {
				cond.Result = GateFail
				cond.Detail = "runtime evidence expectations are not sealed"
				allPass = false
				break
			}
			if rt == nil {
				cond.Result = GateFail
				cond.Detail = "runtime evidence store is unavailable"
				allPass = false
				break
			}
			artifact, qerr := rt.LatestActiveArtifactByType(ctx, run.ID, RuntimeEvidenceArtifactType)
			if qerr != nil {
				if errors.Is(qerr, runtrack.ErrArtifactNotFound) {
					cond.Result = GateFail
					cond.Detail = "runtime evidence receipt is missing"
					allPass = false
					break
				}
				return "", "", "", nil, fmt.Errorf("gate runtime evidence lookup: %w", qerr)
			}
			if artifact.ContentHash == nil || *artifact.ContentHash == "" {
				cond.Result = GateFail
				cond.Detail = "runtime evidence receipt content hash is missing"
				allPass = false
				break
			}
			verified, verr := runtimeproof.VerifyFile(ctx, artifact.Path, runtimeproof.VerifyOptions{
				ExpectedBeadID:       runtimeConfig.BeadID,
				ExpectedRunID:        run.ID,
				ExpectedProjectRoot:  run.ProjectDir,
				ExpectedArtifactHash: *artifact.ContentHash,
				RunCreatedAt:         time.Unix(run.CreatedAt, 0),
				Expectations:         runtimeConfig.Expectations,
				Environment:          cfg.RuntimeProofEnvironment,
			})
			if verr != nil {
				cond.Result = GateFail
				cond.Detail = "runtime evidence receipt is invalid"
				allPass = false
				break
			}
			cond.Result = GatePass
			cond.Detail = "verified proof " + verified.ProofHash

		default:
			cond.Result = GateFail
			cond.Detail = fmt.Sprintf("unknown check type: %q", rule.check)
			allPass = false
		}

		evidence.Conditions = append(evidence.Conditions, cond)
	}

	if allPass {
		return GatePass, tier, source, evidence, nil
	}
	return GateFail, tier, source, evidence, nil
}

// upstreamBlockers preserves the oldest run per project. CreatePortfolio
// timestamps all children together, so a tie cannot be resolved by SQL row
// order. Every earliest sibling must clear the check on its own phase chain.
func upstreamBlockers(upstreams []string, siblings []*Run, target string) (int, []string) {
	earliest := make(map[string][]*Run)
	for _, s := range siblings {
		group := earliest[s.ProjectDir]
		switch {
		case len(group) == 0 || s.CreatedAt < group[0].CreatedAt:
			earliest[s.ProjectDir] = []*Run{s}
		case s.CreatedAt == group[0].CreatedAt:
			earliest[s.ProjectDir] = append(group, s)
		}
	}

	projects := slices.Sorted(slices.Values(upstreams))
	var count int
	var details []string
	for _, project := range slices.Compact(projects) {
		var phases []string
		for _, s := range earliest[project] {
			if IsTerminalStatus(s.Status) {
				continue
			}
			chain := ResolveChain(s)
			if idx := ChainPhaseIndex(chain, target); idx >= 0 && ChainPhaseIndex(chain, s.Phase) < idx {
				phases = append(phases, s.Phase)
			}
		}
		if len(phases) > 0 {
			count++
			slices.Sort(phases)
			for _, phase := range slices.Compact(phases) {
				details = append(details, fmt.Sprintf("%s at %s", project, phase))
			}
		}
	}
	return count, details
}

// EvaluateGate performs a dry-run gate check for the next transition.
// This is the public entry point used by `ic gate check`.
func EvaluateGate(ctx context.Context, store *Store, runID string, cfg GateConfig, rt RuntrackQuerier, vq VerdictQuerier, pq PortfolioQuerier, dq DepQuerier, bq BudgetQuerier) (*GateCheckResult, error) {
	run, err := store.Get(ctx, runID)
	if err != nil {
		return nil, fmt.Errorf("evaluate gate: %w", err)
	}
	if IsTerminalStatus(run.Status) {
		return nil, ErrTerminalRun
	}

	chain := ResolveChain(run)
	if ChainIsTerminal(chain, run.Phase) {
		return nil, ErrTerminalPhase
	}

	toPhase, err := ChainNextPhase(chain, run.Phase)
	if err != nil {
		return nil, fmt.Errorf("evaluate gate: %w", err)
	}
	result, tier, source, evidence, err := evaluateGate(ctx, run, cfg, run.Phase, toPhase, rt, vq, pq, dq, bq)
	if err != nil {
		return nil, fmt.Errorf("evaluate gate: %w", err)
	}

	return &GateCheckResult{
		RunID:     runID,
		FromPhase: run.Phase,
		ToPhase:   toPhase,
		Result:    result,
		Tier:      tier,
		Source:    source,
		Evidence:  evidence,
	}, nil
}

// GateRulesInfo returns a list of all gate rules for display purposes.
func GateRulesInfo() []struct {
	From   string
	To     string
	Checks []struct {
		Check string
		Phase string
	}
} {
	var rules []struct {
		From   string
		To     string
		Checks []struct {
			Check string
			Phase string
		}
	}

	// Iterate in phase order for deterministic output
	for i := 0; i < len(DefaultPhaseChain)-1; i++ {
		from := DefaultPhaseChain[i]
		to := DefaultPhaseChain[i+1]
		gr, ok := gateRules[[2]string{from, to}]
		if !ok {
			continue
		}
		entry := struct {
			From   string
			To     string
			Checks []struct {
				Check string
				Phase string
			}
		}{From: from, To: to}
		for _, r := range gr {
			entry.Checks = append(entry.Checks, struct {
				Check string
				Phase string
			}{Check: r.check, Phase: r.phase})
		}
		rules = append(rules, entry)
	}
	return rules
}

// GateRuleInfo is an exported view of an internal gateRule for calibration.
type GateRuleInfo struct {
	Check string
	Phase string
	Tier  string
}

// GateRulesForCalibration returns a copy of the hardcoded gateRules table
// for use by calibration loading (promotion-only enforcement).
func GateRulesForCalibration() map[[2]string][]GateRuleInfo {
	result := make(map[[2]string][]GateRuleInfo, len(gateRules))
	for key, rules := range gateRules {
		exported := make([]GateRuleInfo, len(rules))
		for i, r := range rules {
			exported[i] = GateRuleInfo{Check: r.check, Phase: r.phase, Tier: r.tier}
		}
		result[key] = exported
	}
	return result
}

// GateChecksForTransition returns the check names required for a specific
// phase transition. Returns nil if no gates are defined for this transition.
func GateChecksForTransition(from, to string) []string {
	gr, ok := gateRules[[2]string{from, to}]
	if !ok {
		return nil
	}
	checks := make([]string, len(gr))
	for i, r := range gr {
		checks[i] = r.check
	}
	return checks
}
