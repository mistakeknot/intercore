package routing

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"gopkg.in/yaml.v3"
)

// Config is the unified routing configuration.
type Config struct {
	PolicySource string            `yaml:"-"`
	PolicyHash   string            `yaml:"-"`
	Reasoning    ReasoningPolicy   `yaml:"reasoning"`
	Subagents    SubagentConfig    `yaml:"subagents"`
	Dispatch     DispatchConfig    `yaml:"dispatch"`
	Complexity   ComplexityConfig  `yaml:"complexity"`
	Calibration  CalibrationConfig `yaml:"calibration"`
	Roles        RolesConfig       `yaml:"-"` // loaded from separate file
}

// CalibrationConfig controls consumption of diagnostic B3 agent calibration.
type CalibrationConfig struct {
	Mode      string `yaml:"mode"` // off, shadow, enforce
	defaulted bool
}

// SubagentConfig holds Claude Code subagent routing rules.
type SubagentConfig struct {
	Defaults  SubagentDefaults       `yaml:"defaults"`
	Phases    map[string]PhaseConfig `yaml:"phases"`
	Overrides map[string]string      `yaml:"overrides"`
}

// SubagentDefaults holds the base routing defaults.
type SubagentDefaults struct {
	Model      string            `yaml:"model"`
	Categories map[string]string `yaml:"categories"`
}

// PhaseConfig holds per-phase model routing.
type PhaseConfig struct {
	Model      string            `yaml:"model"`
	Categories map[string]string `yaml:"categories"`
}

// DispatchConfig holds Codex CLI dispatch tier routing.
type DispatchConfig struct {
	// RequiredCapabilities lists routing feature tokens the loaded ic binary
	// must support; unknown tokens fail config load cleanly.
	RequiredCapabilities []string `yaml:"required_capabilities"`
	// Models is the optional declarative model catalog (lab, backend, efforts,
	// min_cli, status). When absent/empty, legacy built-in tables are used.
	Models       map[string]ModelCatalogEntry `yaml:"models"`
	EffortFloors map[string]string            `yaml:"effort_floors"`
	// EffortFloorExemptions maps a requested role to floor reasons that do not
	// raise its candidates' effort. The reasons still classify the decision.
	EffortFloorExemptions map[string][]string `yaml:"effort_floor_exemptions"`
	// RoleEffortMinimums maps a role to the lowest reasoning effort it may be
	// dispatched at. An effort_override below it is refused whatever floors
	// apply, and no seat whose final effort is below it is selected.
	RoleEffortMinimums map[string]string          `yaml:"role_effort_minimums"`
	ModelAliases       map[string]string          `yaml:"model_aliases"`
	Roles              map[string]string          `yaml:"roles"`
	Tiers              map[string]DispatchProfile `yaml:"tiers"`
	Fallback           map[string]string          `yaml:"fallback"` // legacy missing-tier aliases
	// CrossLabFirst lists review roles whose eligible seats from another
	// frontier lab than the producer's are tried before same-lab seats.
	CrossLabFirst []string `yaml:"cross_lab_first"`
}

// DispatchProfile is a complete, executable routing choice. Fallbacks contain
// ordered references to other profiles in DispatchConfig.Tiers.
type DispatchProfile struct {
	ModelIdentity       string   `json:"model_identity,omitempty" yaml:"-"`
	Role                string   `json:"role" yaml:"role"`
	Backend             string   `json:"backend" yaml:"backend"`
	Model               string   `json:"model" yaml:"model"`
	ReasoningEffort     string   `json:"reasoning_effort" yaml:"reasoning_effort"`
	ServiceTier         string   `json:"service_tier" yaml:"service_tier"`
	MinimumCodexVersion string   `json:"minimum_codex_version,omitempty" yaml:"minimum_codex_version"`
	Fallbacks           []string `json:"fallbacks,omitempty" yaml:"fallbacks"`
	Description         string   `json:"description,omitempty" yaml:"description"`
}

// TierConfig is retained as a source-compatible alias for older callers.
type TierConfig = DispatchProfile

// ComplexityConfig holds B2 complexity-aware routing.
type ComplexityConfig struct {
	Mode      string                        `yaml:"mode"` // off, shadow, enforce
	Tiers     map[string]ComplexityTier     `yaml:"tiers"`
	Overrides map[string]ComplexityOverride `yaml:"overrides"`
}

// ComplexityTier defines thresholds for a complexity class.
type ComplexityTier struct {
	Description    string `yaml:"description"`
	PromptTokens   int    `yaml:"prompt_tokens"`
	FileCount      int    `yaml:"file_count"`
	ReasoningDepth int    `yaml:"reasoning_depth"`
}

// ComplexityOverride defines model overrides for a complexity class.
type ComplexityOverride struct {
	SubagentModel string `yaml:"subagent_model"`
	DispatchTier  string `yaml:"dispatch_tier"`
}

// RolesConfig holds agent-roles.yaml data (safety floors).
type RolesConfig struct {
	Roles map[string]RoleEntry `yaml:"roles"`
}

// RoleEntry defines a single role with its agents and floor.
type RoleEntry struct {
	Description string   `yaml:"description"`
	ModelTier   string   `yaml:"model_tier"`
	MinModel    string   `yaml:"min_model"`
	Agents      []string `yaml:"agents"`
}

// LoadConfig loads routing.yaml and optionally agent-roles.yaml.
func LoadConfig(routingPath, rolesPath string) (*Config, error) {
	cfg := &Config{}

	data, err := os.ReadFile(routingPath)
	if err != nil {
		return nil, fmt.Errorf("read routing.yaml: %w", err)
	}
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse routing.yaml: %w", err)
	}
	cfg.PolicySource, _ = filepath.Abs(routingPath)
	if canonical, err := filepath.EvalSymlinks(cfg.PolicySource); err == nil {
		cfg.PolicySource = canonical
	}
	cfg.PolicyHash = fmt.Sprintf("%x", sha256.Sum256(data))

	// Initialize nil maps
	if cfg.Subagents.Phases == nil {
		cfg.Subagents.Phases = map[string]PhaseConfig{}
	}
	if cfg.Subagents.Overrides == nil {
		cfg.Subagents.Overrides = map[string]string{}
	}
	if cfg.Subagents.Defaults.Categories == nil {
		cfg.Subagents.Defaults.Categories = map[string]string{}
	}
	if cfg.Dispatch.Tiers == nil {
		cfg.Dispatch.Tiers = map[string]DispatchProfile{}
	}
	if cfg.Dispatch.Roles == nil {
		cfg.Dispatch.Roles = map[string]string{}
	}
	if cfg.Dispatch.Fallback == nil {
		cfg.Dispatch.Fallback = map[string]string{}
	}
	if cfg.Complexity.Mode == "" {
		cfg.Complexity.Mode = "off"
	}
	if cfg.Calibration.Mode == "" {
		cfg.Calibration.Mode = "off"
		cfg.Calibration.defaulted = true
	}

	// Load agent-roles.yaml if path provided
	if rolesPath != "" {
		rolesData, err := os.ReadFile(rolesPath)
		if err == nil {
			var roles RolesConfig
			if err := yaml.Unmarshal(rolesData, &roles); err == nil {
				cfg.Roles = roles
			}
		}
		// Non-fatal: safety floors are a progressive enhancement
	}

	if err := cfg.validateRequiredCapabilities(); err != nil {
		return nil, err
	}
	if err := cfg.validateModelCatalog(); err != nil {
		return nil, err
	}
	if err := cfg.validateFrontierModels(); err != nil {
		return nil, err
	}
	if err := cfg.validateEffortFloors(); err != nil {
		return nil, err
	}

	return cfg, nil
}

func (c *Config) validateEffortFloors() error {
	for reason, effort := range c.Dispatch.EffortFloors {
		if !slices.Contains(c.Reasoning.FrontierReasons, reason) {
			return fmt.Errorf("dispatch.effort_floors entry %q: unknown classification reason", reason)
		}
		if !slices.Contains(effortLevels, effort) {
			return fmt.Errorf("dispatch.effort_floors entry %q: unknown effort %q", reason, effort)
		}
	}
	for role, reasons := range c.Dispatch.EffortFloorExemptions {
		if _, ok := c.Dispatch.Roles[role]; !ok {
			return fmt.Errorf("dispatch.effort_floor_exemptions entry %q: unknown role", role)
		}
		for _, reason := range reasons {
			if _, ok := c.Dispatch.EffortFloors[reason]; !ok {
				return fmt.Errorf("dispatch.effort_floor_exemptions entry %q: %q is not an effort floor", role, reason)
			}
		}
	}
	for role, minimum := range c.Dispatch.RoleEffortMinimums {
		ref, ok := c.Dispatch.Roles[role]
		if !ok {
			return fmt.Errorf("dispatch.role_effort_minimums entry %q: unknown role", role)
		}
		if !slices.Contains(effortLevels, minimum) {
			return fmt.Errorf("dispatch.role_effort_minimums entry %q: unknown effort %q", role, minimum)
		}
		if p, ok := c.Dispatch.Tiers[ref]; ok {
			r := NewResolver(c)
			if dispatched, err := r.resolveDispatchedModel(p.Model); err == nil {
				p.Model = dispatched
			}
			if id, err := r.CanonicalModelIdentity(p.Model); err == nil {
				p.ModelIdentity = id
			}
			order, _ := c.effortOrder(p)
			if !effortMeetsThreshold(p.ReasoningEffort, minimum, order) {
				return fmt.Errorf("dispatch.role_effort_minimums entry %q: tier %q declares effort %q, below the minimum %q", role, ref, p.ReasoningEffort, minimum)
			}
		}
	}
	return nil
}

// roleEffortMinimum returns the strictest declared minimum among roles, so a
// minimum on a requested role still holds after it is elevated to another.
func (c *Config) roleEffortMinimum(roles ...string) string {
	minimum := ""
	for _, role := range roles {
		if m, ok := c.Dispatch.RoleEffortMinimums[role]; ok && slices.Index(effortLevels, m) > slices.Index(effortLevels, minimum) {
			minimum = m
		}
	}
	return minimum
}

// validateFrontierModels fails config load loudly, naming the bad entry,
// instead of letting crossLabFirst silently drop an unresolvable
// reasoning.frontier_models entry from the frontier-lab set it builds.
func (c *Config) validateFrontierModels() error {
	r := NewResolver(c)
	for _, m := range c.Reasoning.FrontierModels {
		dispatched, _ := r.resolveDispatchedModel(m)
		id, err := r.CanonicalModelIdentity(m)
		if err != nil {
			return fmt.Errorf("reasoning.frontier_models entry %q: %w", m, err)
		}
		if c.modelLabFor(dispatched, id) == "" {
			// Defensive: given the current prefix lists, CanonicalModelIdentity
			// only ever returns gpt-/claude-/kimi(-|/)/gemini- identities, all of which
			// modelLab already recognizes, so this branch is unreachable today.
			// Kept so the two lists diverging in the future fails loudly here
			// instead of silently reopening the crossLabFirst gap this guards.
			return fmt.Errorf("reasoning.frontier_models entry %q resolves to %q, which is not a recognized lab family (gpt-/claude-/kimi-/gemini-)", m, id)
		}
	}
	return nil
}

// SafetyFloors extracts agent → min_model mapping from roles config.
func (c *Config) SafetyFloors() map[string]string {
	floors := make(map[string]string)
	for _, role := range c.Roles.Roles {
		if role.MinModel == "" {
			continue
		}
		for _, agent := range role.Agents {
			floors[agent] = role.MinModel
		}
	}
	return floors
}
