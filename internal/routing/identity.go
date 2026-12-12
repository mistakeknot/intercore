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
		// kimi/ is a provider wrapper only around a full kimi-code/ ID; kimi/k3
		// is left for the configured alias to expand.
		if strings.HasPrefix(model, "kimi/kimi-code/") {
			model = strings.TrimPrefix(model, "kimi/")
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

// CanonicalModelIdentity compares model families conservatively across provider
// wrappers, context-window decorations, configured aliases and dated snapshots.
// Unknown symbolic aliases fail closed instead of being treated as independent.
//
// The identity is derived from the model launchModel sends the work to: its
// undated name, or the snapshot that name is pinned to. Judging a model and
// judging what it launches therefore always agree.
func (r *Resolver) CanonicalModelIdentity(model string) (string, error) {
	launch, err := r.launchModel(model)
	if err != nil {
		return "", err
	}
	expanded, err := r.expandModelAlias(snapshotSuffix.ReplaceAllString(launch, ""))
	if err != nil {
		return "", err
	}
	// A seated lab's identity must also name its family: a spelling such as
	// gpt-6.3-astra.latest passes the character grammar, names no family, and
	// would differ from every seat, so the same model could review itself.
	// Gemini has no per-line families; producer_lab_conflict covers it.
	if knownModelFamily(expanded) && identityGrammar.MatchString(expanded) &&
		(modelFamily(expanded) != "" || modelLab(expanded) == "google") {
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
func knownModelFamily(identity string) bool {
	for _, prefix := range []string{"gpt-", "claude-", "kimi-", "kimi/", "gemini-"} {
		if strings.HasPrefix(identity, prefix) {
			return true
		}
	}
	return false
}

// ResolveDispatchRoleForProducer is the executable role contract. It pins
// configured aliases and removes all same-model validators, including fallbacks.
// Legacy tier resolution remains unchanged for model-only consumers.
func (r *Resolver) ResolveDispatchRoleForProducer(role, producer string) (ResolvedDispatch, error) {
	resolved, ok := r.ResolveDispatchRole(role)
	if !ok {
		return ResolvedDispatch{}, fmt.Errorf("role %q: no dispatch profile found", role)
	}
	review := role == "validation" || role == "cross-lab-review" || role == "plan-review"
	if review && producer == "" {
		return ResolvedDispatch{}, fmt.Errorf("role %q requires --producer-identity", role)
	}
	if producer != "" {
		identity, err := r.CanonicalModelIdentity(producer)
		if err != nil {
			return ResolvedDispatch{}, fmt.Errorf("producer: %w", err)
		}
		resolved.ProducerIdentity, resolved.ProducerModel = producer, identity
	}
	candidates := append([]DispatchCandidate{{ProfileRef: resolved.ProfileRef, Profile: resolved.Profile}}, resolved.FallbackChain...)
	eligible := []DispatchCandidate{}
	for i, candidate := range candidates {
		model, err := r.launchModel(candidate.Profile.Model)
		if err != nil {
			return ResolvedDispatch{}, err
		}
		candidate.Profile.Model = model
		identity, err := r.CanonicalModelIdentity(model)
		if err != nil && (review || producer != "") {
			return ResolvedDispatch{}, fmt.Errorf("profile %q: %w", candidate.ProfileRef, err)
		}
		candidate.Profile.ModelIdentity = identity
		if candidate.Profile.Role == "" {
			candidate.Profile.Role = role
		}
		if producer != "" {
			if reason := conflictReason(identity, resolved.ProducerModel); reason != "" {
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
		return ResolvedDispatch{}, fmt.Errorf("role %q has no model distinct from producer %q", role, producer)
	}
	if producer != "" && slices.Contains(r.cfg.Dispatch.CrossLabFirst, role) {
		primaryBeforeReorder := eligible[0].ProfileRef
		eligible, resolved.CrossLabReorder = r.crossLabFirst(eligible, resolved.ProducerModel)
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
		resolved.ValidatorRelationship = "different-model"
	}
	return resolved, nil
}

// conflictReason says why a reviewer identity is not independent of a producer
// identity, or "" when it is. Both are canonical. Order matters only for the
// recorded reason: the exact model keeps producer_model_conflict so older
// receipts read alike.
//   - producer_model_conflict: the same model.
//   - producer_family_conflict (mk-5qvgh): another version of the producer's
//     own line (gpt-6.2-astra on gpt-6.3-astra work).
//   - producer_lab_conflict: a Gemini producer is never reviewed by any Google
//     seat, since the review tool treats lab independence as the point for it.
func conflictReason(identity, producer string) string {
	switch {
	case identity == producer:
		return "producer_model_conflict"
	case familiesConflict(modelFamily(identity), modelFamily(producer)):
		return "producer_family_conflict"
	case modelLab(producer) == "google" && modelLab(identity) == "google":
		return "producer_lab_conflict"
	}
	return ""
}

// launchModel is the model role resolution sends a seat to: its aliases
// expanded, and an alias on the undated name pinning every dated spelling of
// it. Judge and dispatch the same model: otherwise the dated name goes to its
// own backend while the alias target decides which lab it counts as.
//
// It repeats until neither rule applies. A pin may name a dated model whose
// own undated name is aliased again; stopping after one hop launched one model
// while judging another, so a producer could review itself (GPT-6.3 Astra
// review of e9bee86a, P1). A cycle through a pin fails closed, like a plain
// alias cycle.
func (r *Resolver) launchModel(model string) (string, error) {
	seen := map[string]bool{}
	for {
		expanded, err := r.expandModelAlias(model)
		if err != nil {
			return "", err
		}
		if seen[expanded] {
			return "", fmt.Errorf("cyclic dispatch model alias through a snapshot pin at %q", expanded)
		}
		seen[expanded] = true
		undated := snapshotSuffix.ReplaceAllString(expanded, "")
		pinned, err := r.expandModelAlias(undated)
		if err != nil {
			return "", err
		}
		// No pin, or a pin to this very snapshot (gpt-6-sol: gpt-6-sol-20261101).
		if pinned == undated || pinned == expanded {
			return expanded, nil
		}
		model = pinned
	}
}

// Independence is the review-admission rule for one producer and one reviewer
// model, for callers that launch a model without resolving a role here (a
// replayed resolved route, a spawned review seat). It applies the same rules
// as ResolveDispatchRoleForProducer. Reason is "" when the model is
// independent; an identity that cannot be canonicalized is an error.
//
// The approval covers LaunchModel, the model role resolution would send the
// work to, under the policy bytes PolicyHash names. A caller launches
// LaunchModel, not its own spelling: an alias may name another lab entirely
// (mk-5qvgh round 3).
type Independence struct {
	ProducerIdentity string `json:"producer_identity"`
	ModelIdentity    string `json:"model_identity"`
	LaunchModel      string `json:"launch_model"`
	PolicyHash       string `json:"policy_hash,omitempty"`
	Independent      bool   `json:"independent"`
	Reason           string `json:"reason,omitempty"`
}

func (r *Resolver) ReviewerIndependence(producer, model string) (Independence, error) {
	producerID, err := r.CanonicalModelIdentity(producer)
	if err != nil {
		return Independence{}, fmt.Errorf("producer: %w", err)
	}
	launch, err := r.launchModel(model)
	if err != nil {
		return Independence{}, fmt.Errorf("model: %w", err)
	}
	modelID, err := r.CanonicalModelIdentity(launch)
	if err != nil {
		return Independence{}, fmt.Errorf("model: %w", err)
	}
	reason := conflictReason(modelID, producerID)
	return Independence{ProducerIdentity: producerID, ModelIdentity: modelID, LaunchModel: launch,
		PolicyHash: r.cfg.PolicyHash, Independent: reason == "", Reason: reason}, nil
}

// CandidateReorder records a policy reordering of eligible profiles by reference.
type CandidateReorder struct {
	From []string `json:"from"`
	To   []string `json:"to"`
}

// identityGrammar is the one spelling a canonical identity may have once
// providers, context tags, aliases and dated snapshots are removed: lowercase
// name tokens joined by single dots and dashes, never ending in one. Only Kimi
// Code's documented IDs carry a path segment (kimi-code/k3). Anything else,
// such as gpt-6.3-astra@20261211, gpt-6.3-astra:latest, claude-opus-5-5/latest
// or gpt-6.3-astra-/current, fails closed: it would name a model no seat
// names, and a decoration must never make a model look independent of itself.
var identityGrammar = regexp.MustCompile(`^(?:kimi-code/)?[a-z0-9]+(?:[.-][a-z0-9]+)*$`)

var (
	gptFamily    = regexp.MustCompile(`^gpt-\d+(?:\.\d+)*-([a-z]+)(?:-|$)`)
	gptBase      = regexp.MustCompile(`^gpt-\d+(?:\.\d+)*$`)
	gptOSS       = regexp.MustCompile(`^gpt-oss(?:-|$)`)
	claudeFamily = regexp.MustCompile(`^claude-([a-z]+)-\d`)
	claudeLegacy = regexp.MustCompile(`^claude-\d+(?:[.-]\d+)*-([a-z]+)(?:-|$)`)
	kimiFamily   = regexp.MustCompile(`^kimi(?:-code)?[/-]`)
)

// modelFamily names a model line across its versions ("openai/astra" for
// gpt-6.2-astra and gpt-6.3-astra), or "" when the identity names no line.
// The line is the first name token after the version, so a variant such as
// gpt-5.3-codex-spark shares its parent's family: over-matching only removes
// reviewers, never admits one. Clavain's tests compare its partition with
// config/roster-families.yaml through `ic route identity --json`.
func modelFamily(identity string) string {
	switch {
	case gptOSS.MatchString(identity):
		return "openai/oss"
	case gptBase.MatchString(identity):
		return "openai/gpt"
	}
	if m := gptFamily.FindStringSubmatch(identity); m != nil {
		return "openai/" + m[1]
	}
	if m := claudeFamily.FindStringSubmatch(identity); m != nil {
		return "anthropic/" + m[1]
	}
	if m := claudeLegacy.FindStringSubmatch(identity); m != nil {
		return "anthropic/" + m[1]
	}
	if kimiFamily.MatchString(identity) {
		return "moonshot/kimi"
	}
	return ""
}

// familiesConflict reports whether a reviewer of family a could be the same
// model line as a producer of family b. A bare GPT version (gpt-5.6, family
// openai/gpt) names no line: Clavain treats gpt-5.6 as gpt-5.6-sol, and the
// next bare name could be any line, so it conflicts with every OpenAI family.
// Over-matching only removes reviewers, never admits one.
func familiesConflict(a, b string) bool {
	switch {
	case a == "" || b == "":
		return false
	case a == b:
		return true
	case a == "openai/gpt":
		return strings.HasPrefix(b, "openai/")
	case b == "openai/gpt":
		return strings.HasPrefix(a, "openai/")
	}
	return false
}

// ModelFamily is modelFamily for callers outside the package.
func ModelFamily(identity string) string { return modelFamily(identity) }

// modelLab names the lab behind a canonical model identity, or "" if unknown.
func modelLab(identity string) string {
	switch {
	case strings.HasPrefix(identity, "gpt-"):
		return "openai"
	case strings.HasPrefix(identity, "claude-"):
		return "anthropic"
	case strings.HasPrefix(identity, "kimi"):
		return "moonshot"
	case strings.HasPrefix(identity, "gemini-"):
		return "google"
	}
	return ""
}

// crossLabFirst stably moves candidates from a frontier lab other than the
// producer's ahead of the rest, so a review role reaches another lab before a
// same-lab seat. Non-frontier labs keep their policy position. Policy order is
// otherwise preserved, and a nil reorder means the order did not change.
func (r *Resolver) crossLabFirst(eligible []DispatchCandidate, producerModel string) ([]DispatchCandidate, *CandidateReorder) {
	producerLab := modelLab(producerModel)
	if producerLab == "" {
		return eligible, nil
	}
	frontierLabs := map[string]bool{}
	for _, m := range r.cfg.Reasoning.FrontierModels {
		if id, err := r.CanonicalModelIdentity(m); err == nil && modelLab(id) != "" {
			frontierLabs[modelLab(id)] = true
		}
	}
	var first, rest []DispatchCandidate
	for _, c := range eligible {
		lab := modelLab(c.Profile.ModelIdentity)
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
