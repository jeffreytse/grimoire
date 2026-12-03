package search

import (
	"testing"

	"github.com/jeffreytse/grimoire/internal/skills"
)

// A word that appears only in a skill's reference files still finds it.
func TestHybridSearch_MatchesReferenceText(t *testing.T) {
	corpus := []skills.Skill{
		{Name: "design-library-project-structure", Description: "Use when publishing a library", Body: "public API and packaging"},
		{Name: "write-readme", Description: "Use when writing a README", Body: "project front door"},
	}
	if hits := HybridSearch([]string{"pyproject"}, corpus, 5, Options{Body: true}); len(hits) != 0 {
		t.Fatalf("precondition: no skill mentions pyproject yet, got %v", hits)
	}
	corpus[0].RefText = "\n\n# Python\n\nDeclare metadata in pyproject.toml."
	hits := HybridSearch([]string{"pyproject"}, corpus, 5, Options{Body: true})
	if len(hits) == 0 || hits[0].Skill.Name != "design-library-project-structure" {
		t.Errorf("reference-only term should find the skill, got %v", hits)
	}
}
