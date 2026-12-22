package routing

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// ExcludedDispatchCandidate preserves the immutable profile and exclusion rule.
type ExcludedDispatchCandidate struct {
	DispatchCandidate
	Reason string `json:"reason"`
}

var snapshotSuffix = regexp.MustCompile(`-(?:[0-9]{4}-[0-9]{2}-[0-9]{2}|[0-9]{8})$`)

func stripModelDecoration(model string) string {
	model = strings.ToLower(strings.TrimSpace(model))
	for {
		previous := model
		for _, provider := range []string{"openai", "anthropic", "codex", "claude", "claude-code", "moonshot"} {
			model = strings.TrimPrefix(model, provider+"/")
			model = strings.TrimPrefix(model, provider+":")
		}
		if model == previous {
			break
		}
	}
	for _, suffix := range []string{"[1m]", "[200k]"} {
		model = strings.TrimSuffix(model, suffix)
	}
	return model
}

// Canonical lab identifiers shared between built-in family inference and
// dispatch.models catalog validation.
const (
	LabAnthropic = "anthropic"
	LabGoogle    = "google"
	LabLocal     = "local"
	LabMoonshot  = "moonshot"
	LabOpenAI    = "openai"
)

var canonicalLabs = []string{
	LabAnthropic,
	LabGoogle,
	LabLocal,
	LabMoonshot,
	LabOpenAI,
}

func (r *Resolver) expandModelAlias(model string) (string, error) {
	model = stripModelDecoration(model)
	seen := map[string]bool{}
	for {
		if seen[model] {
			return "", fmt.Errorf("cyclic dispatch model alias %q", model)
		}
		seen[model] = true
		next, ok := r.cfg.Dispatch.ModelAliases[model]
		if !ok {
			return model, nil
		}
		model = stripModelDecoration(next)
		if model == "" {
			return "", fmt.Errorf("empty dispatch model alias")
		}
	}
}

// resolveDispatchedModel strips provider/context decorations, expands configured
// aliases, and applies undated-alias pinning while preserving dated snapshot
// pins whenever the undated name itself is not aliased away.
func (r *Resolver) resolveDispatchedModel(model string) (string, error) {
	expanded, err := r.expandModelAlias(model)
	if err != nil {
		return "", err
	}
	// An alias on the undated name pins every dated spelling of it. Judge and
	// dispatch the same model: otherwise the dated name goes to its own
	// backend while the alias target decides which lab it counts as.
	undated := snapshotSuffix.ReplaceAllString(expanded, "")
	pinned, err := r.expandModelAlias(undated)
	if err != nil {
		return "", err
	}
	if pinned != undated {
		return pinned, nil
	}
	return expanded, nil
}

// CanonicalModelIdentity compares model families conservatively across provider
// wrappers, context-window decorations, configured aliases and dated snapshots.
// Unknown symbolic aliases fail closed instead of being treated as independent.
func (r *Resolver) CanonicalModelIdentity(model string) (string, error) {
	rawExpanded, err := r.expandModelAlias(model)
	if err != nil {
		return "", err
	}
	expanded, err := r.expandModelAlias(snapshotSuffix.ReplaceAllString(rawExpanded, ""))
	if err != nil {
		return "", err
	}
	if r.cfg != nil && r.cfg.hasModelCatalog() {
		if _, _, ok := r.cfg.lookupCatalogEntry(rawExpanded, expanded); ok {
			return expanded, nil
		}
	}
	if knownModelFamily(expanded) {
		return expanded, nil
	}
	return "", fmt.Errorf("unknown model identity %q: configure dispatch.model_aliases with a concrete model ID", model)
}

// knownModelFamily recognises a model by its first-party ID. Gemini models are
// documented under bare lowercase IDs such as gemini-4-neon, so a Gemini name
// is recognised by that ID. Dated snapshots and context tags are accepted for
// Gemini exactly as for every other family. Provider wrappers (google/) and
// other spellings of the name fail closed like any unknown identity, and a
// configured alias can map them to the official ID.
//
// The whole ID must be well formed. A bare prefix ("claude-"), a name with no
// version ("claude-opus") or trailing text is not evidence of who wrote the work.
func knownModelFamily(identity string) bool {
	return modelFamilyID.MatchString(identity)
}

var modelFamilyID = regexp.MustCompile(`^(?:` +
	`claude-[a-z]+-[0-9]+(?:-[0-9]+)*|` + // claude-opus-5-6
	`claude-[0-9]+(?:-[0-9]+)*-[a-z]+|` + // claude-3-5-sonnet
	`gpt-[0-9]+[a-z]?(?:\.[0-9]+)*(?:-[a-z0-9]+)*|` + // gpt-6.3-astra, gpt-4o
	`kimi[-/][a-z0-9]+(?:[./-][a-z0-9]+)*|` + // kimi-k3, kimi-code/k3
	`gemini-[0-9]+(?:\.[0-9]+)*(?:-[a-z0-9]+)*` + // gemini-4-neon
	`)$`)

// ResolveDispatchRoleForProducer is the executable role contract. It pins
// configured aliases and removes every validator from the producer's lab, including
// fallbacks. Other roles given a producer drop the producer's own
// model, and every Google seat when the producer is Google's.
// Legacy tier resolution remains unchanged for model-only consumers.
func (r *Resolver) ResolveDispatchRoleForProducer(role, producer string) (ResolvedDispatch, error) {
	if err := r.cfg.validateRequiredCapabilities(); err != nil {
		return ResolvedDispatch{}, err
	}
	if err := r.cfg.validateModelCatalog(); err != nil {
		return ResolvedDispatch{}, err
	}
	resolved, ok := r.ResolveDispatchRole(role)
	if !ok {
		return ResolvedDispatch{}, fmt.Errorf("role %q: no dispatch profile found", role)
	}
	review := role == "validation" || role == "cross-lab-review" || role == "plan-review"
	if review && producer == "" {
		return ResolvedDispatch{}, fmt.Errorf("role %q requires --producer-identity", role)
	}
	producerDispatched, producerLab := "", ""
	if producer != "" {
		var err error
		producerDispatched, err = r.resolveDispatchedModel(producer)
		if err != nil {
			return ResolvedDispatch{}, fmt.Errorf("producer: %w", err)
		}
		identity, err := r.CanonicalModelIdentity(producer)
		if err != nil {
			return ResolvedDispatch{}, fmt.Errorf("producer: %w", err)
		}
		if producerLab = r.cfg.modelLabFor(producerDispatched, identity); producerLab == "" {
			return ResolvedDispatch{}, fmt.Errorf("producer: model %q has no known lab", identity)
		}
		resolved.ProducerIdentity, resolved.ProducerModel = producer, identity
	}
	candidates := append([]DispatchCandidate{{ProfileRef: resolved.ProfileRef, Profile: resolved.Profile}}, resolved.FallbackChain...)
	eligible := []DispatchCandidate{}
	for i, candidate := range candidates {
		model, err := r.resolveDispatchedModel(candidate.Profile.Model)
		if err != nil {
			return ResolvedDispatch{}, err
		}
		candidate.Profile.Model = model
		identity, err := r.CanonicalModelIdentity(model)
		if err != nil && (review || producer != "" || r.cfg.hasModelCatalog()) {
			return ResolvedDispatch{}, fmt.Errorf("profile %q: %w", candidate.ProfileRef, err)
		}
		candidate.Profile.ModelIdentity = identity
		if r.cfg.hasModelCatalog() {
			entry, matchedKey, ok := r.cfg.lookupCatalogEntry(model, identity)
			if !ok {
				return ResolvedDispatch{}, fmt.Errorf("profile %q: model %q resolves to %q, which is not declared in dispatch.models", candidate.ProfileRef, candidate.Profile.Model, identity)
			}
			if entry.Status == ModelStatusForbidden {
				return ResolvedDispatch{}, fmt.Errorf("profile %q: model %q resolves to forbidden model %q", candidate.ProfileRef, candidate.Profile.Model, matchedKey)
			}
			if candidate.Profile.Backend == "codex" && entry.Backend == candidate.Profile.Backend && entry.MinCLI != "" {
				candidate.Profile.MinimumCodexVersion = stricterCLIVersion(candidate.Profile.MinimumCodexVersion, entry.MinCLI)
			}
		}
		if candidate.Profile.Role == "" {
			candidate.Profile.Role = role
		}
		// No review seat may come from the producer's lab, whatever the model,
		// version or position in the chain. Ratified fleet policy allows no
		// same-lab fallback, so a chain with nothing else left holds. For Google
		// work the rule already covered every role given a producer.
		if producer != "" {
			reason := ""
			if identity == resolved.ProducerModel {
				reason = "producer_model_conflict"
			} else if review || producerLab == LabGoogle {
				lab := r.cfg.modelLabFor(candidate.Profile.Model, identity)
				if lab == "" {
					return ResolvedDispatch{}, fmt.Errorf("profile %q: model %q has no known lab", candidate.ProfileRef, identity)
				}
				if lab == producerLab {
					reason = "producer_lab_conflict"
				}
			}
			if reason != "" {
				resolved.Excluded = append(resolved.Excluded, ExcludedDispatchCandidate{candidate, reason})
				if i == 0 {
					resolved.FallbackReason = reason
				}
				continue
			}
		}
		eligible = append(eligible, candidate)
	}
	if len(eligible) == 0 {
		if review {
			return ResolvedDispatch{}, fmt.Errorf("role %q has no seat outside the lab of producer %q", role, producer)
		}
		return ResolvedDispatch{}, fmt.Errorf("role %q has no model distinct from producer %q", role, producer)
	}
	if producer != "" && slices.Contains(r.cfg.Dispatch.CrossLabFirst, role) {
		primaryBeforeReorder := eligible[0].ProfileRef
		eligible, resolved.CrossLabReorder = r.crossLabFirst(eligible, producerDispatched, resolved.ProducerModel)
		// A reorder can promote a different eligible candidate to primary. Record
		// that as the fallback reason, but never clobber a reason already set
		// above by the producer-conflict exclusion: that reason explains why the
		// originally-first candidate was dropped at all, which is more important
		// than the policy reordering that picked among what remained. When the
		// reorder does not move the primary, FallbackReason is left untouched.
		if eligible[0].ProfileRef != primaryBeforeReorder && resolved.FallbackReason == "" {
			resolved.FallbackReason = "cross_lab_reorder"
		}
	}
	resolved.ProfileRef, resolved.Profile = eligible[0].ProfileRef, eligible[0].Profile
	resolved.FallbackChain = eligible[1:]
	if review {
		resolved.ValidatorRelationship = "different-lab"
	}
	return resolved, nil
}

// CandidateReorder records a policy reordering of eligible profiles by reference.
type CandidateReorder struct {
	From []string `json:"from"`
	To   []string `json:"to"`
}

// modelLab names the lab behind a canonical model identity, or "" if unknown.
func modelLab(identity string) string {
	switch {
	case strings.HasPrefix(identity, "gpt-"):
		return LabOpenAI
	case strings.HasPrefix(identity, "claude-"):
		return LabAnthropic
	case strings.HasPrefix(identity, "kimi"):
		return LabMoonshot
	case strings.HasPrefix(identity, "gemini-"):
		return LabGoogle
	}
	return ""
}

// crossLabFirst stably moves candidates from a frontier lab other than the
// producer's ahead of the rest, so a review role reaches a frontier lab before a
// smaller one. Same-lab seats are already gone from review roles. Non-frontier
// labs keep their policy position. Policy order is otherwise preserved, and a
// nil reorder means the order did not change.
func (r *Resolver) crossLabFirst(eligible []DispatchCandidate, producerDispatched, producerModel string) ([]DispatchCandidate, *CandidateReorder) {
	producerLab := r.cfg.modelLabFor(producerDispatched, producerModel)
	if producerLab == "" {
		return eligible, nil
	}
	frontierLabs := map[string]bool{}
	for _, m := range r.cfg.Reasoning.FrontierModels {
		dispatched, _ := r.resolveDispatchedModel(m)
		if id, err := r.CanonicalModelIdentity(m); err == nil {
			if lab := r.cfg.modelLabFor(dispatched, id); lab != "" {
				frontierLabs[lab] = true
			}
		}
	}
	var first, rest []DispatchCandidate
	for _, c := range eligible {
		lab := r.cfg.modelLabFor(c.Profile.Model, c.Profile.ModelIdentity)
		if lab != producerLab && frontierLabs[lab] {
			first = append(first, c)
		} else {
			rest = append(rest, c)
		}
	}
	ordered := append(first, rest...)
	refs := func(cs []DispatchCandidate) []string {
		out := make([]string, len(cs))
		for i, c := range cs {
			out[i] = c.ProfileRef
		}
		return out
	}
	if slices.Equal(refs(eligible), refs(ordered)) {
		return eligible, nil
	}
	return ordered, &CandidateReorder{From: refs(eligible), To: refs(ordered)}
}
