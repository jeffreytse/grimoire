package skills

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ReferencesDir is the optional folder of lookup material beside SKILL.md.
const ReferencesDir = "references"

// ReferencesDirPath returns the skill's references/ folder when it is a real
// directory. A symlinked folder is refused: it could expose any directory on
// disk to agents, search, or the check rubric.
func ReferencesDirPath(skillDir string) (string, bool) {
	p := filepath.Join(skillDir, ReferencesDir)
	info, err := os.Lstat(p)
	if err != nil || !info.IsDir() {
		return p, false
	}
	return p, true
}

// ReferenceFiles returns the sorted names of the regular .md files directly
// under a skill's references/ folder (nil when there are none). Symlinks,
// subfolders and other files are skipped.
func ReferenceFiles(skillDir string) []string {
	dir, ok := ReferencesDirPath(skillDir)
	if !ok {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".md") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names
}

// ReferenceText returns the concatenated text of a skill's reference files,
// for full-text search. Empty when there are none.
func ReferenceText(skillDir string) string {
	var b strings.Builder
	for _, name := range ReferenceFiles(skillDir) {
		raw, err := os.ReadFile(filepath.Join(skillDir, ReferencesDir, name))
		if err != nil {
			continue
		}
		b.WriteString("\n\n")
		_, _ = b.Write(raw) // strings.Builder.Write never returns an error
	}
	return b.String()
}
