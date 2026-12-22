package routing

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Model catalog statuses declared in dispatch.models.<id>.status.
const (
	ModelStatusActive     = "active"
	ModelStatusDeprecated = "deprecated"
	ModelStatusForbidden  = "forbidden"
)

// RoutingCapabilitiesSchemaVersion is the JSON schema version reported by
// `ic route capabilities --json`.
const RoutingCapabilitiesSchemaVersion = 1

// ModelCatalogEntry declares a model's routing metadata under dispatch.models.
type ModelCatalogEntry struct {
	Lab     string   `yaml:"lab" json:"lab"`
	Backend string   `yaml:"backend" json:"backend"`
	Efforts []string `yaml:"efforts,omitempty" json:"efforts,omitempty"`
	MinCLI  string   `yaml:"min_cli,omitempty" json:"min_cli,omitempty"`
	Status  string   `yaml:"status" json:"status"`
}

// UnmarshalYAML rejects unknown fields inside a dispatch.models.<id> entry
// (such as misspelled `min_clii` or `effort`) while leaving the outer routing
// Config tolerant of keys owned by other Clavain subsystems.
func (e *ModelCatalogEntry) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.AliasNode && value.Alias != nil {
		value = value.Alias
	}
	if value.Kind != yaml.MappingNode {
		return fmt.Errorf("dispatch.models entry must be a YAML mapping")
	}
	if err := checkCatalogEntryMappingKeys(value); err != nil {
		return err
	}
	type rawModelCatalogEntry ModelCatalogEntry
	return value.Decode((*rawModelCatalogEntry)(e))
}

func checkCatalogEntryMappingKeys(node *yaml.Node) error {
	for i := 0; i+1 < len(node.Content); i += 2 {
		k := node.Content[i]
		v := node.Content[i+1]
		if k.Tag == "!!merge" || k.Value == "<<" {
			target := v
			if target.Kind == yaml.AliasNode && target.Alias != nil {
				target = target.Alias
			}
			switch target.Kind {
			case yaml.MappingNode:
				if err := checkCatalogEntryMappingKeys(target); err != nil {
					return err
				}
			case yaml.SequenceNode:
				for _, item := range target.Content {
					if item.Kind == yaml.AliasNode && item.Alias != nil {
						item = item.Alias
					}
					if item.Kind == yaml.MappingNode {
						if err := checkCatalogEntryMappingKeys(item); err != nil {
							return err
						}
					}
				}
			}
			continue
		}
		switch k.Value {
		case "lab", "backend", "efforts", "min_cli", "status":
		default:
			return fmt.Errorf("dispatch.models entry: unknown field %q (allowed: lab, backend, efforts, min_cli, status)", k.Value)
		}
	}
	return nil
}

// CapabilitiesResponse is the JSON payload emitted by `ic route capabilities --json`.
type CapabilitiesResponse struct {
	Capabilities  []string `json:"capabilities"`
	SchemaVersion int      `json:"schema_version"`
}

// SupportedCapabilities returns the sorted list of routing policy feature
// tokens enforced by this binary.
func SupportedCapabilities() []string {
	return []string{
		"dispatch_models",
		"forbidden_model_enforcement",
		"model_aliases",
		"producer_lab_exclusion",
		"role_effort_minimums",
	}
}

func (c *Config) hasModelCatalog() bool {
	return c != nil && len(c.Dispatch.Models) > 0
}

// lookupCatalogEntry resolves a dispatched (alias-expanded, possibly dated)
// model and its canonical (undated) identity against dispatch.models.
// Exact matches take precedence over undated matches; if either the exact
// entry or the canonical undated entry is marked forbidden, the forbidden
// entry is returned so an explicitly forbidden dated pin (or forbidden family)
// can never bypass enforcement via normalized-ID fallback.
func (c *Config) lookupCatalogEntry(dispatchedModel, canonicalID string) (ModelCatalogEntry, string, bool) {
	if !c.hasModelCatalog() {
		return ModelCatalogEntry{}, "", false
	}
	var exactEntry ModelCatalogEntry
	exactOK := false
	if dispatchedModel != "" {
		exactEntry, exactOK = c.Dispatch.Models[dispatchedModel]
	}
	var canonEntry ModelCatalogEntry
	canonOK := false
	if canonicalID != "" && canonicalID != dispatchedModel {
		canonEntry, canonOK = c.Dispatch.Models[canonicalID]
	}
	if exactOK && exactEntry.Status == ModelStatusForbidden {
		return exactEntry, dispatchedModel, true
	}
	if canonOK && canonEntry.Status == ModelStatusForbidden {
		return canonEntry, canonicalID, true
	}
	if exactOK {
		return exactEntry, dispatchedModel, true
	}
	if canonOK {
		return canonEntry, canonicalID, true
	}
	if undated := snapshotSuffix.ReplaceAllString(dispatchedModel, ""); undated != "" && undated != dispatchedModel && undated != canonicalID {
		if entry, ok := c.Dispatch.Models[undated]; ok {
			return entry, undated, true
		}
	}
	return ModelCatalogEntry{}, "", false
}

// lookupCatalogModel finds a model entry in dispatch.models by exact identity
// first, then by undated identity when a dated snapshot pin is used.
func (c *Config) lookupCatalogModel(identity string) (ModelCatalogEntry, bool) {
	entry, _, ok := c.lookupCatalogEntry(identity, snapshotSuffix.ReplaceAllString(identity, ""))
	return entry, ok
}

// validateRequiredCapabilities fails closed if the policy asks for any routing
// capability token this binary does not support.
func (c *Config) validateRequiredCapabilities() error {
	if c == nil || len(c.Dispatch.RequiredCapabilities) == 0 {
		return nil
	}
	supported := SupportedCapabilities()
	for _, capToken := range c.Dispatch.RequiredCapabilities {
		if strings.TrimSpace(capToken) == "" {
			return fmt.Errorf("dispatch.required_capabilities: empty capability token")
		}
		if !slices.Contains(supported, capToken) {
			return fmt.Errorf("dispatch.required_capabilities: unsupported capability %q (supported: %s)", capToken, strings.Join(supported, ", "))
		}
	}
	return nil
}

// validateModelCatalog validates dispatch.models entries and enforces
// catalog-authoritative fail-closed rules on all tiers and frontier_models
// whenever dispatch.models is present.
func (c *Config) validateModelCatalog() error {
	if !c.hasModelCatalog() {
		return nil
	}

	modelIDs := make([]string, 0, len(c.Dispatch.Models))
	for id := range c.Dispatch.Models {
		modelIDs = append(modelIDs, id)
	}
	sort.Strings(modelIDs)

	for _, id := range modelIDs {
		entry := c.Dispatch.Models[id]
		if strings.TrimSpace(id) == "" {
			return fmt.Errorf("dispatch.models: empty model id")
		}
		if stripModelDecoration(id) != id {
			return fmt.Errorf("dispatch.models[%q]: model id must be lowercase and undecorated", id)
		}
		if strings.TrimSpace(entry.Lab) == "" || strings.TrimSpace(entry.Lab) != entry.Lab {
			return fmt.Errorf("dispatch.models[%q]: lab is required", id)
		}
		normalizedLab := strings.ToLower(entry.Lab)
		if !slices.Contains(canonicalLabs, normalizedLab) {
			return fmt.Errorf("dispatch.models[%q]: unsupported lab %q (must be one of: %s)", id, entry.Lab, strings.Join(canonicalLabs, ", "))
		}
		if builtInLab := modelLab(snapshotSuffix.ReplaceAllString(id, "")); builtInLab != "" && normalizedLab != builtInLab {
			return fmt.Errorf("dispatch.models[%q]: lab %q contradicts built-in family lab %q", id, entry.Lab, builtInLab)
		}
		if strings.TrimSpace(entry.Backend) == "" || strings.TrimSpace(entry.Backend) != entry.Backend {
			return fmt.Errorf("dispatch.models[%q]: backend is required", id)
		}
		switch entry.Status {
		case ModelStatusActive, ModelStatusDeprecated, ModelStatusForbidden:
		default:
			return fmt.Errorf("dispatch.models[%q]: invalid status %q (must be active, deprecated, or forbidden)", id, entry.Status)
		}
		if entry.MinCLI != "" {
			if _, ok := parseCLIVersion(entry.MinCLI); !ok {
				return fmt.Errorf("dispatch.models[%q]: invalid min_cli %q (expected dotted numeric version)", id, entry.MinCLI)
			}
		}
		seenEfforts := make(map[string]bool, len(entry.Efforts))
		lastStandardRank := -1
		for _, effort := range entry.Efforts {
			if strings.TrimSpace(effort) == "" || strings.TrimSpace(effort) != effort {
				return fmt.Errorf("dispatch.models[%q]: empty or padded effort in efforts ladder", id)
			}
			if strings.ToLower(effort) != effort {
				return fmt.Errorf("dispatch.models[%q]: effort %q in efforts ladder must be lowercase", id, effort)
			}
			if seenEfforts[effort] {
				return fmt.Errorf("dispatch.models[%q]: duplicate effort %q in efforts ladder", id, effort)
			}
			seenEfforts[effort] = true
			if rank := slices.Index(effortRanks, effort); rank >= 0 {
				if rank < lastStandardRank {
					return fmt.Errorf("dispatch.models[%q]: efforts ladder %v must be ordered lowest to highest", id, entry.Efforts)
				}
				lastStandardRank = rank
			}
		}
	}

	r := NewResolver(c)

	tierNames := make([]string, 0, len(c.Dispatch.Tiers))
	for name := range c.Dispatch.Tiers {
		tierNames = append(tierNames, name)
	}
	sort.Strings(tierNames)

	for _, tierName := range tierNames {
		profile := c.Dispatch.Tiers[tierName]
		if strings.TrimSpace(profile.Model) == "" {
			return fmt.Errorf("dispatch.tiers[%q]: empty model (must reference a model declared in dispatch.models)", tierName)
		}
		if profile.MinimumCodexVersion != "" {
			if _, ok := parseCLIVersion(profile.MinimumCodexVersion); !ok {
				return fmt.Errorf("dispatch.tiers[%q]: invalid minimum_codex_version %q (expected dotted numeric version)", tierName, profile.MinimumCodexVersion)
			}
		}
		dispatched, err := r.resolveDispatchedModel(profile.Model)
		if err != nil {
			return fmt.Errorf("dispatch.tiers[%q]: %w", tierName, err)
		}
		id, err := r.CanonicalModelIdentity(profile.Model)
		if err != nil {
			return fmt.Errorf("dispatch.tiers[%q]: %w", tierName, err)
		}
		entry, matchedKey, ok := c.lookupCatalogEntry(dispatched, id)
		if !ok {
			return fmt.Errorf("dispatch.tiers[%q]: model %q resolves to %q, which is not declared in dispatch.models", tierName, profile.Model, id)
		}
		if entry.Status == ModelStatusForbidden {
			return fmt.Errorf("dispatch.tiers[%q]: model %q resolves to forbidden model %q", tierName, profile.Model, matchedKey)
		}
		if profile.ReasoningEffort != "" {
			checkProfile := profile
			checkProfile.Model = dispatched
			checkProfile.ModelIdentity = id
			if order, known := c.effortOrder(checkProfile); known && !slices.Contains(order, checkProfile.ReasoningEffort) {
				return fmt.Errorf("dispatch.tiers[%q]: reasoning_effort %q is not in dispatch.models[%q] efforts ladder %v", tierName, profile.ReasoningEffort, matchedKey, order)
			}
		}
	}

	for _, m := range c.Reasoning.FrontierModels {
		dispatched, err := r.resolveDispatchedModel(m)
		if err != nil {
			return fmt.Errorf("reasoning.frontier_models entry %q: %w", m, err)
		}
		id, err := r.CanonicalModelIdentity(m)
		if err != nil {
			return fmt.Errorf("reasoning.frontier_models entry %q: %w", m, err)
		}
		entry, matchedKey, ok := c.lookupCatalogEntry(dispatched, id)
		if !ok {
			return fmt.Errorf("reasoning.frontier_models entry %q resolves to %q, which is not declared in dispatch.models", m, id)
		}
		if entry.Status == ModelStatusForbidden {
			return fmt.Errorf("reasoning.frontier_models entry %q resolves to forbidden model %q", m, matchedKey)
		}
	}

	if err := r.validateSubagentForbiddenModels(); err != nil {
		return err
	}

	return nil
}

func (r *Resolver) validateSubagentModelNotForbidden(field, rawModel string) error {
	trimmed := strings.TrimSpace(rawModel)
	if trimmed == "" || trimmed == "inherit" {
		return nil
	}
	dispatched, err := r.resolveDispatchedModel(trimmed)
	if err != nil {
		return fmt.Errorf("%s: %w", field, err)
	}
	undated := snapshotSuffix.ReplaceAllString(dispatched, "")
	entry, matchedKey, ok := r.cfg.lookupCatalogEntry(dispatched, undated)
	if ok && entry.Status == ModelStatusForbidden {
		return fmt.Errorf("%s: model %q resolves to forbidden model %q", field, rawModel, matchedKey)
	}
	return nil
}

// validateSubagentForbiddenModels enforces status: forbidden across subagent
// defaults, phase mappings, per-agent overrides, and complexity overrides
// whenever dispatch.models is present, while leaving undeclared short tier
// names (e.g. sonnet, haiku, opus, fable) permitted unless aliased to a
// forbidden catalog model.
func (r *Resolver) validateSubagentForbiddenModels() error {
	c := r.cfg
	if err := r.validateSubagentModelNotForbidden("subagents.defaults.model", c.Subagents.Defaults.Model); err != nil {
		return err
	}
	defCats := make([]string, 0, len(c.Subagents.Defaults.Categories))
	for cat := range c.Subagents.Defaults.Categories {
		defCats = append(defCats, cat)
	}
	sort.Strings(defCats)
	for _, cat := range defCats {
		if err := r.validateSubagentModelNotForbidden(fmt.Sprintf("subagents.defaults.categories[%q]", cat), c.Subagents.Defaults.Categories[cat]); err != nil {
			return err
		}
	}

	overrideKeys := make([]string, 0, len(c.Subagents.Overrides))
	for agent := range c.Subagents.Overrides {
		overrideKeys = append(overrideKeys, agent)
	}
	sort.Strings(overrideKeys)
	for _, agent := range overrideKeys {
		if err := r.validateSubagentModelNotForbidden(fmt.Sprintf("subagents.overrides[%q]", agent), c.Subagents.Overrides[agent]); err != nil {
			return err
		}
	}

	phaseKeys := make([]string, 0, len(c.Subagents.Phases))
	for phase := range c.Subagents.Phases {
		phaseKeys = append(phaseKeys, phase)
	}
	sort.Strings(phaseKeys)
	for _, phase := range phaseKeys {
		pc := c.Subagents.Phases[phase]
		if err := r.validateSubagentModelNotForbidden(fmt.Sprintf("subagents.phases[%q].model", phase), pc.Model); err != nil {
			return err
		}
		cats := make([]string, 0, len(pc.Categories))
		for cat := range pc.Categories {
			cats = append(cats, cat)
		}
		sort.Strings(cats)
		for _, cat := range cats {
			if err := r.validateSubagentModelNotForbidden(fmt.Sprintf("subagents.phases[%q].categories[%q]", phase, cat), pc.Categories[cat]); err != nil {
				return err
			}
		}
	}

	compKeys := make([]string, 0, len(c.Complexity.Overrides))
	for tier := range c.Complexity.Overrides {
		compKeys = append(compKeys, tier)
	}
	sort.Strings(compKeys)
	for _, tier := range compKeys {
		if err := r.validateSubagentModelNotForbidden(fmt.Sprintf("complexity.overrides[%q].subagent_model", tier), c.Complexity.Overrides[tier].SubagentModel); err != nil {
			return err
		}
	}

	return nil
}

// isForbiddenSubagentModel reports whether rawModel (directly, stripped of
// decorations/snapshot suffix, or through dispatch.model_aliases) resolves to
// a forbidden entry in dispatch.models. Undeclared short names (e.g. sonnet,
// haiku) return false unless aliased to a forbidden model.
func (r *Resolver) isForbiddenSubagentModel(rawModel string) bool {
	if r == nil || r.cfg == nil || !r.cfg.hasModelCatalog() {
		return false
	}
	trimmed := strings.TrimSpace(rawModel)
	if trimmed == "" || trimmed == "inherit" {
		return false
	}
	dispatched, err := r.resolveDispatchedModel(trimmed)
	if err != nil {
		return true
	}
	undated := snapshotSuffix.ReplaceAllString(dispatched, "")
	entry, _, ok := r.cfg.lookupCatalogEntry(dispatched, undated)
	return ok && entry.Status == ModelStatusForbidden
}

// modelLabFor resolves the lab for a model, consulting dispatch.models first
// (exact dispatched model then canonical undated identity) when present and
// falling back to built-in family prefixes for uncataloged external identities
// (such as producer identities) or legacy policies without dispatch.models.
func (c *Config) modelLabFor(dispatchedModel, canonicalID string) string {
	if c != nil && c.hasModelCatalog() {
		if entry, _, ok := c.lookupCatalogEntry(dispatchedModel, canonicalID); ok {
			return strings.ToLower(strings.TrimSpace(entry.Lab))
		}
	}
	return modelLab(canonicalID)
}

// modelLab resolves the lab for a canonical model identity.
func (c *Config) modelLab(identity string) string {
	return c.modelLabFor(identity, identity)
}

// effortOrder resolves the effort ladder for a profile. When dispatch.models
// is present, ladders are read exclusively from the catalog and keyed strictly
// by (backend, model_identity) so a backend: main seat never inherits a codex
// or claude ladder. When dispatch.models is absent/empty, the legacy built-in
// table is used for backwards compatibility.
func (c *Config) effortOrder(profile DispatchProfile) ([]string, bool) {
	if c == nil || !c.hasModelCatalog() {
		return effortOrder(profile)
	}
	entry, _, ok := c.lookupCatalogEntry(profile.Model, profile.ModelIdentity)
	if !ok || entry.Backend != profile.Backend || len(entry.Efforts) == 0 {
		return nil, false
	}
	return entry.Efforts, true
}

func (c *Config) applyEffortFloor(profile DispatchProfile, reasons []string, floors map[string]string) (DispatchProfile, []string, error) {
	order, known := c.effortOrder(profile)
	return applyEffortFloorWithOrder(profile, reasons, floors, order, known)
}

func parseCLIVersion(v string) ([]int, bool) {
	if v == "" {
		return nil, false
	}
	parts := strings.Split(v, ".")
	nums := make([]int, len(parts))
	for i, part := range parts {
		if part == "" {
			return nil, false
		}
		for _, ch := range part {
			if ch < '0' || ch > '9' {
				return nil, false
			}
		}
		n, err := strconv.Atoi(part)
		if err != nil {
			return nil, false
		}
		nums[i] = n
	}
	return nums, true
}

func compareCLIVersion(a, b string) (int, bool) {
	va, okA := parseCLIVersion(a)
	vb, okB := parseCLIVersion(b)
	if !okA || !okB {
		return 0, false
	}
	n := max(len(va), len(vb))
	for i := 0; i < n; i++ {
		var ai, bi int
		if i < len(va) {
			ai = va[i]
		}
		if i < len(vb) {
			bi = vb[i]
		}
		if ai < bi {
			return -1, true
		}
		if ai > bi {
			return 1, true
		}
	}
	return 0, true
}

// stricterCLIVersion returns the stricter (higher) minimum CLI version between
// a tier override and a catalog default. If the tier version is unparsable
// while the catalog version is valid, the catalog default wins.
func stricterCLIVersion(tierVersion, catalogVersion string) string {
	if catalogVersion == "" {
		return tierVersion
	}
	if tierVersion == "" {
		return catalogVersion
	}
	if cmp, ok := compareCLIVersion(tierVersion, catalogVersion); ok {
		if cmp >= 0 {
			return tierVersion
		}
		return catalogVersion
	}
	if _, ok := parseCLIVersion(catalogVersion); ok {
		return catalogVersion
	}
	return tierVersion
}
