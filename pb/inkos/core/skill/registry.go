package skill

import "strings"

// Resolution is the answer to "which skills does this request get?".
//
// The five lists are upstream's, and each answers a DIFFERENT question. Collapsing
// them into "the skills in play" would lose the two that a caller actually needs to
// act on: `missing` (you asked for a method that does not exist) and `disabled` (the
// operator turned one off, so its absence is intentional rather than a typo).
type Resolution struct {
	// UsedSkills are the skills this request will use.
	UsedSkills []AgentSkill
	// ForcedSkillIDs are the requested ids that resolved, in request order.
	ForcedSkillIDs []string
	// MissingSkillIDs are requested ids that do not exist. A caller should surface
	// these: silently proceeding means the work is done with a method the author
	// believes was applied.
	MissingSkillIDs []string
	// DisabledSkillIDs are requested ids that exist but were disabled.
	DisabledSkillIDs []string
	// AvailableSkills are every enabled skill.
	AvailableSkills []AgentSkill
	// AvailableSkillIDs are their ids.
	AvailableSkillIDs []string
}

// Registry holds the declared skills.
//
// It is a value with no locking: a registry is built once from the files at startup
// and replaced whole, so sharing it between goroutines is safe by immutability. A
// registry that could be edited at run time would need a lock AND a reload story, and
// neither is worth it for a set of Markdown files.
type Registry struct {
	skills []AgentSkill
	byID   map[string]AgentSkill
}

// NewRegistry builds a registry from declared skills.
//
// Duplicates are resolved last-wins per normalised id, which is upstream's behaviour
// and the useful one: a project skill shadows a builtin of the same name, so an author
// can override a shipped method without renaming it.
func NewRegistry(skills []AgentSkill) *Registry {
	registry := &Registry{
		skills: make([]AgentSkill, 0, len(skills)),
		byID:   make(map[string]AgentSkill, len(skills)),
	}

	for _, item := range skills {
		normalised := NormalizeID(item.ID)
		if normalised == "" {
			continue
		}

		copied := item
		copied.ID = normalised
		registry.byID[normalised] = copied
	}

	// The list keeps declaration order, deduplicated.
	for _, item := range skills {
		normalised := NormalizeID(item.ID)
		if normalised == "" {
			continue
		}

		kept, present := registry.byID[normalised]
		if !present {
			continue
		}

		registry.skills = append(registry.skills, kept)
		delete(registry.byID, normalised)
	}

	// Rebuild the map, since the loop above consumed it.
	for _, item := range registry.skills {
		registry.byID[item.ID] = item
	}

	return registry
}

// List returns every declared skill.
func (r *Registry) List() []AgentSkill {
	if r == nil {
		return nil
	}

	out := make([]AgentSkill, len(r.skills))
	copy(out, r.skills)

	return out
}

// Get returns one skill by id, or false.
func (r *Registry) Get(id string) (AgentSkill, bool) {
	if r == nil {
		return AgentSkill{}, false
	}

	item, ok := r.byID[NormalizeID(id)]

	return item, ok
}

// Resolve answers which skills a request gets.
//
// The rules are upstream's `resolveSkills`, in the same order:
//
//  1. A requested id that does not exist is MISSING (reported, not ignored).
//  2. A requested id that is disabled is skipped silently and does NOT appear in
//     `used` — the operator's switch wins over the caller's request, and the caller
//     sees why through `disabled`.
//  3. Everything not disabled is AVAILABLE, whether or not it was requested.
func (r *Registry) Resolve(requested, disabled []string) Resolution {
	if r == nil {
		return Resolution{}
	}

	disabledSet := make(map[string]bool, len(disabled))
	for _, id := range disabled {
		normalised := NormalizeID(id)
		if normalised == "" {
			continue
		}
		disabledSet[normalised] = true
	}

	resolution := Resolution{
		UsedSkills:        []AgentSkill{},
		ForcedSkillIDs:    []string{},
		MissingSkillIDs:   []string{},
		DisabledSkillIDs:  []string{},
		AvailableSkills:   []AgentSkill{},
		AvailableSkillIDs: []string{},
	}

	seenUsed := make(map[string]bool, len(requested))
	seenMissing := make(map[string]bool, len(requested))
	seenDisabled := make(map[string]bool, len(disabled))

	for _, id := range requested {
		normalised := NormalizeID(id)
		if normalised == "" {
			continue
		}

		item, exists := r.byID[normalised]
		if !exists {
			if !seenMissing[normalised] {
				resolution.MissingSkillIDs = append(resolution.MissingSkillIDs, normalised)
				seenMissing[normalised] = true
			}
			continue
		}

		if disabledSet[normalised] {
			continue
		}

		if !seenUsed[normalised] {
			resolution.UsedSkills = append(resolution.UsedSkills, item)
			resolution.ForcedSkillIDs = append(resolution.ForcedSkillIDs, normalised)
			seenUsed[normalised] = true
		}
	}

	for _, id := range disabled {
		normalised := NormalizeID(id)
		if normalised == "" || seenDisabled[normalised] {
			continue
		}
		if _, exists := r.byID[normalised]; !exists {
			continue
		}
		resolution.DisabledSkillIDs = append(resolution.DisabledSkillIDs, normalised)
		seenDisabled[normalised] = true
	}

	for _, item := range r.skills {
		if disabledSet[item.ID] {
			continue
		}
		resolution.AvailableSkills = append(resolution.AvailableSkills, item)
		resolution.AvailableSkillIDs = append(resolution.AvailableSkillIDs, item.ID)
	}

	return resolution
}

// Summary renders a skill as the shape the API serves: no body.
//
// The body is the method, and a client listing what exists does not need to download
// every method to show a menu.
func Summary(item AgentSkill) map[string]any {
	return map[string]any{
		"id":          item.ID,
		"name":        item.Name,
		"description": item.Description,
		"source":      string(item.Source),
		"has_body":    strings.TrimSpace(item.Body) != "",
	}
}
