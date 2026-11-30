package routing

import (
	"fmt"
	"maps"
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

var googleWrappers = []string{"google/", "google:"}

// stripGoogleWrapper removes one leading google/ or google: wrapper, but only
// when a gemini- name follows directly. Stripping it elsewhere would let
// google/gpt-... or google/kimi/... pass as a legacy identity, and a repeated
// wrapper is not a real spelling, so both keep failing closed.
func stripGoogleWrapper(model string) (string, bool) {
	for _, wrapper := range googleWrappers {
		if rest, ok := strings.CutPrefix(model, wrapper); ok && strings.HasPrefix(rest, "gemini-") {
			return rest, true
		}
	}
	return model, false
}

// stripModelDecoration is the one normalisation every model name goes through
// before any alias lookup: it lowercases, drops provider wrappers (including
// the google wrapper in front of a Gemini name) and context-window suffixes.
// Alias keys and targets are normalised the same way, so every spelling of a
// name reaches the same alias.
func stripModelDecoration(model string) string {
	model = strings.ToLower(strings.TrimSpace(model))
	for {
		previous := model
		for _, provider := range []string{"openai", "anthropic", "codex", "claude", "claude-code", "moonshot"} {
			model = strings.TrimPrefix(model, provider+"/")
			model = strings.TrimPrefix(model, provider+":")
		}
		model, _ = stripGoogleWrapper(model)
		if model == previous {
			break
		}
	}
	for _, suffix := range []string{"[1m]", "[200k]"} {
		model = strings.TrimSuffix(model, suffix)
	}
	// A context suffix written before the snapshot date (name[1m]-20261101) is
	// the same decoration in another place; leaving it there would hide the
	// dated name from every alias keyed on it.
	for {
		folded := contextBeforeDate.ReplaceAllString(model, "$1")
		if folded == model {
			break
		}
		model = folded
	}
	return model
}

var contextBeforeDate = regexp.MustCompile(`\[(?:1m|200k)\]((?:-[0-9]{4}-[0-9]{2}-[0-9]{2}|-[0-9]{8})$)`)

var dashedSnapshot = regexp.MustCompile(`-([0-9]{4})-([0-9]{2})-([0-9]{2})$`)

// aliasKey is the form a name is looked up under when no alias is keyed on its
// exact spelling: the two snapshot date formats (20261101 and 2026-11-01) name
// the same date, so they share one key. Only lookups use it; a name that no
// alias claims keeps the spelling it was written with, because that spelling
// may be the one a backend dispatches.
func aliasKey(name string) string {
	return dashedSnapshot.ReplaceAllString(name, "-$1$2$3")
}

// aliasLookup holds the configured aliases. A key is "plain" when it is already
// in normal form; any other spelling of a key (a wrapper, another case, a
// context suffix) is "decorated". Keys are grouped by aliasKey of their
// normalised name, and each group is settled once, when the table is built:
//
//   - a group with no plain key is ignored, as a decorated key always was;
//   - a decorated key that names a different target than a plain key of the
//     same group makes the whole group ambiguous, and looking up any name in it
//     is an error, because two spellings of one model disagree about what it is;
//   - plain keys are otherwise matched as written, so two plain keys that spell
//     one snapshot date differently still form the legacy chain they always did.
//
// A name with no plain key of its own but a plain key in its group (the other
// date spelling) takes that key's target. Building the table never fails, so a
// conflict affects only the names in its group.
type aliasLookup struct {
	exact  map[string]string
	groups map[string]aliasGroup
}

type aliasGroup struct {
	target    string
	ambiguous string
}

func (r *Resolver) aliasTable() aliasLookup {
	type targets struct {
		plain, decorated []string // normalised targets
	}
	byGroup := map[string]*targets{}
	table := aliasLookup{exact: map[string]string{}, groups: map[string]aliasGroup{}}
	for _, key := range slices.Sorted(maps.Keys(r.cfg.Dispatch.ModelAliases)) {
		name := stripModelDecoration(key)
		target := stripModelDecoration(r.cfg.Dispatch.ModelAliases[key])
		group := aliasKey(name)
		if byGroup[group] == nil {
			byGroup[group] = &targets{}
		}
		if name == key {
			table.exact[name] = target
			byGroup[group].plain = append(byGroup[group].plain, target)
		} else {
			byGroup[group].decorated = append(byGroup[group].decorated, target)
		}
	}
	for group, t := range byGroup {
		if len(t.plain) == 0 {
			continue
		}
		entry := aliasGroup{target: t.plain[0]}
		for _, other := range t.decorated {
			for _, plain := range t.plain {
				if aliasKey(other) != aliasKey(plain) {
					entry.ambiguous = fmt.Sprintf("ambiguous dispatch model aliases for %q: %q and %q", group, plain, other)
				}
			}
		}
		table.groups[group] = entry
	}
	// Two plain keys can spell one snapshot date differently (20261101 and
	// 2026-11-01). A chain through both is the legacy form and stays legal, but
	// the two spellings must end at the same model: otherwise one snapshot is
	// two models, possibly from two labs.
	for group, entry := range table.groups {
		if entry.ambiguous != "" {
			continue
		}
		finals := map[string]string{} // final model -> a plain key that reaches it
		for name := range table.exact {
			if aliasKey(name) != group {
				continue
			}
			if final, ok := table.exactChain(name); ok {
				finals[final] = name
			}
		}
		if len(finals) > 1 {
			keys := slices.Sorted(maps.Keys(finals))
			entry.ambiguous = fmt.Sprintf("ambiguous dispatch model aliases for %q: %q and %q resolve to different models", group, finals[keys[0]], finals[keys[1]])
			table.groups[group] = entry
		}
	}
	return table
}

// exactChain follows plain keys as written from name to the model no plain key
// claims. A cycle or an empty target reports false: expand reports those when
// the name is actually resolved.
func (t aliasLookup) exactChain(name string) (string, bool) {
	seen := map[string]bool{}
	for {
		if seen[name] {
			return "", false
		}
		seen[name] = true
		next, ok := t.exact[name]
		if !ok {
			return name, true
		}
		if next == "" {
			return "", false
		}
		name = next
	}
}

func (t aliasLookup) lookup(name string) (string, bool, error) {
	group, ok := t.groups[aliasKey(name)]
	if !ok {
		return "", false, nil
	}
	if group.ambiguous != "" {
		return "", false, fmt.Errorf("%s", group.ambiguous)
	}
	if target, ok := t.exact[name]; ok {
		return target, true, nil
	}
	// No key spells this name, but a plain key spells the same snapshot date the
	// other way. A target that is only this snapshot under its other date
	// spelling (a pin written as one format pointing at the other) names no
	// other model, so the name has no alias, as it had none before date folding.
	if aliasKey(group.target) == aliasKey(name) {
		return "", false, nil
	}
	return group.target, true, nil
}

func (t aliasLookup) expand(model string) (string, error) {
	model = stripModelDecoration(model)
	seen := map[string]bool{}
	for {
		if seen[model] {
			return "", fmt.Errorf("cyclic dispatch model alias %q", model)
		}
		seen[model] = true
		next, ok, err := t.lookup(model)
		if err != nil {
			return "", err
		}
		if !ok {
			return model, nil
		}
		model = next
		if model == "" {
			return "", fmt.Errorf("empty dispatch model alias")
		}
	}
}

// resolveModel is the one walk behind both what a profile dispatches and what
// identity it is judged as: follow aliases on the name, drop a dated snapshot
// suffix, follow aliases again. When the second step finds an alias for the
// undated name, that alias pins every dated spelling of it, so the pinned name
// is dispatched and judged. Otherwise the name keeps its own (possibly dated)
// spelling for dispatch and is judged by the undated identity. Dispatching one
// name while judging another would let a model bypass its own alias.
func (r *Resolver) resolveModel(model string) (dispatch, identity string, err error) {
	aliases := r.aliasTable()
	dispatch, err = aliases.expand(model)
	if err != nil {
		return "", "", err
	}
	undated := snapshotSuffix.ReplaceAllString(dispatch, "")
	identity, err = aliases.expand(undated)
	if err != nil {
		return "", "", err
	}
	if identity != undated {
		dispatch = identity
	}
	return dispatch, identity, nil
}

// CanonicalModelIdentity compares model families conservatively across provider
// wrappers, context-window decorations, configured aliases and dated snapshots.
// Unknown symbolic aliases fail closed instead of being treated as independent.
func (r *Resolver) CanonicalModelIdentity(model string) (string, error) {
	_, expanded, err := r.resolveModel(model)
	if err != nil {
		return "", err
	}
	if knownModelFamily(expanded) {
		return expanded, nil
	}
	return "", errUnknownIdentity(model)
}

func knownModelFamily(identity string) bool {
	for _, prefix := range []string{"gpt-", "claude-", "kimi-", "kimi/", "gemini-"} {
		if strings.HasPrefix(identity, prefix) {
			return true
		}
	}
	return false
}

func errUnknownIdentity(model string) error {
	return fmt.Errorf("unknown model identity %q: configure dispatch.model_aliases with a concrete model ID", model)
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
		model, identity, err := r.resolveModel(candidate.Profile.Model)
		if err != nil {
			return ResolvedDispatch{}, err
		}
		candidate.Profile.Model = model
		if !knownModelFamily(identity) {
			if review || producer != "" {
				return ResolvedDispatch{}, fmt.Errorf("profile %q: %w", candidate.ProfileRef, errUnknownIdentity(model))
			}
			identity = ""
		}
		candidate.Profile.ModelIdentity = identity
		if candidate.Profile.Role == "" {
			candidate.Profile.Role = role
		}
		if producer != "" && identity == resolved.ProducerModel {
			resolved.Excluded = append(resolved.Excluded, ExcludedDispatchCandidate{candidate, "producer_model_conflict"})
			if i == 0 {
				resolved.FallbackReason = "producer_model_conflict"
			}
			continue
		}
		// A Gemini producer is never reviewed by any Google seat, not only the
		// same model: the Gemini line is one lab's output, and the review tool
		// treats lab independence as the point for it.
		if producer != "" && modelLab(resolved.ProducerModel) == "google" && modelLab(identity) == "google" {
			resolved.Excluded = append(resolved.Excluded, ExcludedDispatchCandidate{candidate, "producer_lab_conflict"})
			if i == 0 {
				resolved.FallbackReason = "producer_lab_conflict"
			}
			continue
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

// CandidateReorder records a policy reordering of eligible profiles by reference.
type CandidateReorder struct {
	From []string `json:"from"`
	To   []string `json:"to"`
}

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
