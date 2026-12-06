package skill

import (
	"testing"
)

// declared builds a registry from names.
func declared(names ...string) *Registry {
	built := make([]AgentSkill, 0, len(names))
	for _, name := range names {
		built = append(built, AgentSkill{
			ID:          DeriveID(name),
			Name:        name,
			Description: "does " + name,
			Body:        "method for " + name,
			Source:      SourceBuiltin,
		})
	}

	return NewRegistry(built)
}

// TestResolve_TheFourAnswersAreDifferent pins why the resolution has five lists.
//
// "Which skills are in play" is one question; "you asked for one that does not exist"
// and "the operator turned one off" are two more, and collapsing them loses the
// information a caller needs to act.
func TestResolve_TheFourAnswersAreDifferent(t *testing.T) {
	registry := declared("story-review", "imitation-writing", "translation")

	resolution := registry.Resolve(
		[]string{"story-review", "does-not-exist", "translation"},
		[]string{"translation"},
	)

	if len(resolution.UsedSkills) != 1 || resolution.UsedSkills[0].ID != "story-review" {
		t.Fatalf("expected only story-review in use, got %+v", resolution.UsedSkills)
	}
	if len(resolution.ForcedSkillIDs) != 1 || resolution.ForcedSkillIDs[0] != "story-review" {
		t.Errorf("expected one forced id, got %v", resolution.ForcedSkillIDs)
	}
	if len(resolution.MissingSkillIDs) != 1 || resolution.MissingSkillIDs[0] != "does-not-exist" {
		t.Errorf("a requested skill that does not exist must be REPORTED, got %v", resolution.MissingSkillIDs)
	}
	if len(resolution.DisabledSkillIDs) != 1 || resolution.DisabledSkillIDs[0] != "translation" {
		t.Errorf("expected translation reported as disabled, got %v", resolution.DisabledSkillIDs)
	}

	// Available is everything enabled, requested or not.
	if len(resolution.AvailableSkillIDs) != 2 {
		t.Errorf("expected the two enabled skills available, got %v", resolution.AvailableSkillIDs)
	}
	for _, id := range resolution.AvailableSkillIDs {
		if id == "translation" {
			t.Error("a disabled skill must not be available")
		}
	}
}

// TestResolve_DisabledIsNotUsedEvenWhenRequested pins that the operator's switch wins.
func TestResolve_DisabledIsNotUsedEvenWhenRequested(t *testing.T) {
	registry := declared("story-review")

	resolution := registry.Resolve([]string{"story-review"}, []string{"story-review"})

	if len(resolution.UsedSkills) != 0 {
		t.Errorf("a disabled skill must not be used, got %+v", resolution.UsedSkills)
	}
	if len(resolution.MissingSkillIDs) != 0 {
		t.Errorf("a disabled skill is not missing, got %v", resolution.MissingSkillIDs)
	}
}

// TestResolve_NormalisesOnBothSides pins case and whitespace tolerance.
func TestResolve_NormalisesOnBothSides(t *testing.T) {
	registry := declared("Story Review")

	if _, found := registry.Get("  STORY-REVIEW  "); !found {
		t.Fatal("a lookup must normalise the id it is given")
	}

	resolution := registry.Resolve([]string{"story-review"}, nil)
	if len(resolution.UsedSkills) != 1 {
		t.Errorf("expected a normalised match, got %+v", resolution)
	}
}

// TestNewRegistry_ALaterDeclarationShadowsAnEarlierOne pins override:
// a project skill of the same name replaces a builtin, so an author can correct a
// shipped method without renaming it.
func TestNewRegistry_ALaterDeclarationShadowsAnEarlierOne(t *testing.T) {
	registry := NewRegistry([]AgentSkill{
		{ID: "review", Name: "review", Description: "builtin", Body: "builtin method", Source: SourceBuiltin},
		{ID: "review", Name: "review", Description: "project", Body: "project method", Source: SourceProject},
	})

	if len(registry.List()) != 1 {
		t.Fatalf("a shadowed skill must appear once, got %d", len(registry.List()))
	}

	resolved, found := registry.Get("review")
	if !found {
		t.Fatal("expected the skill")
	}
	if resolved.Source != SourceProject || resolved.Body != "project method" {
		t.Errorf("the later declaration must win, got %+v", resolved)
	}
}

// TestResolve_AnUnrequestedRegistryGivesEverythingAvailable pins the empty request.
func TestResolve_AnUnrequestedRegistryGivesEverythingAvailable(t *testing.T) {
	registry := declared("a", "b")

	resolution := registry.Resolve(nil, nil)

	if len(resolution.UsedSkills) != 0 {
		t.Errorf("nothing was requested, so nothing is forced: %+v", resolution.UsedSkills)
	}
	if len(resolution.AvailableSkillIDs) != 2 {
		t.Errorf("both must be available, got %v", resolution.AvailableSkillIDs)
	}
}

// TestNilRegistry_IsUsable pins that a module with no skills still answers.
func TestNilRegistry_IsUsable(t *testing.T) {
	var empty *Registry

	if len(empty.List()) != 0 {
		t.Error("a nil registry lists nothing")
	}
	if _, found := empty.Get("anything"); found {
		t.Error("a nil registry finds nothing")
	}
	if resolution := empty.Resolve([]string{"anything"}, nil); len(resolution.MissingSkillIDs) != 0 {
		t.Error("a nil registry resolves nothing rather than reporting misses")
	}
}
