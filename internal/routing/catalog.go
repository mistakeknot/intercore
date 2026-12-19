package routing

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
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
		"role_effort_minimums",
	}
}

func (c *Config) hasModelCatalog() bool {
	return c != nil && len(c.Dispatch.Models) > 0
}

// lookupCatalogModel finds a model entry in dispatch.models by exact canonical
// identity first, then by undated identity when a dated snapshot pin is used.
func (c *Config) lookupCatalogModel(identity string) (ModelCatalogEntry, bool) {
	if !c.hasModelCatalog() || identity == "" {
		return ModelCatalogEntry{}, false
	}
	if entry, ok := c.Dispatch.Models[identity]; ok {
		return entry, true
	}
	if undated := snapshotSuffix.ReplaceAllString(identity, ""); undated != identity {
		if entry, ok := c.Dispatch.Models[undated]; ok {
			return entry, true
		}
	}
	return ModelCatalogEntry{}, false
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
		id, err := r.CanonicalModelIdentity(profile.Model)
		if err != nil {
			return fmt.Errorf("dispatch.tiers[%q]: %w", tierName, err)
		}
		entry, ok := c.lookupCatalogModel(id)
		if !ok {
			return fmt.Errorf("dispatch.tiers[%q]: model %q resolves to %q, which is not declared in dispatch.models", tierName, profile.Model, id)
		}
		if entry.Status == ModelStatusForbidden {
			return fmt.Errorf("dispatch.tiers[%q]: model %q resolves to forbidden model %q", tierName, profile.Model, id)
		}
	}

	for _, m := range c.Reasoning.FrontierModels {
		id, err := r.CanonicalModelIdentity(m)
		if err != nil {
			return fmt.Errorf("reasoning.frontier_models entry %q: %w", m, err)
		}
		entry, ok := c.lookupCatalogModel(id)
		if !ok {
			return fmt.Errorf("reasoning.frontier_models entry %q resolves to %q, which is not declared in dispatch.models", m, id)
		}
		if entry.Status == ModelStatusForbidden {
			return fmt.Errorf("reasoning.frontier_models entry %q resolves to forbidden model %q", m, id)
		}
	}

	return nil
}

// modelLab resolves the lab for a canonical model identity, consulting
// dispatch.models first when present and falling back to built-in family
// prefixes for uncataloged external identities (such as producer identities)
// or legacy policies without dispatch.models.
func (c *Config) modelLab(identity string) string {
	if c != nil && c.hasModelCatalog() {
		if entry, ok := c.lookupCatalogModel(identity); ok {
			return strings.ToLower(strings.TrimSpace(entry.Lab))
		}
	}
	return modelLab(identity)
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
	entry, ok := c.lookupCatalogModel(profile.ModelIdentity)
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
// a tier override and a catalog default.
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
	return tierVersion
}
