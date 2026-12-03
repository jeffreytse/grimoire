package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/jeffreytse/grimoire/internal/skills"
)

// Reference files let a skill keep bulky lookup material (tables, checklists,
// per-platform detail) beside SKILL.md and load it only when a step needs it.
// SKILL.md stays the self-contained 50–300 line workflow; each file under
// references/ is plain Markdown that SKILL.md links to.
const (
	referencesDir      = skills.ReferencesDir
	referenceMaxLines  = 300
	referenceMaxFiles  = 10
	referenceExtension = ".md"
)

// referenceLinkRe finds references/<file>.md mentions in SKILL.md, whether
// written as a Markdown link target or inline code. The path must start at
// references/ (optionally ./references/): a mention inside a longer path such
// as other-skill/references/x.md points elsewhere and is not this skill's link.
var referenceLinkRe = regexp.MustCompile(`(?:^|[^A-Za-z0-9_./-]|\./)references/([A-Za-z0-9][A-Za-z0-9._-]*\.md)`)

// referenceStepsRe flags a reference file that carries its own workflow.
var referenceStepsRe = regexp.MustCompile(`(?m)^##\s+(Steps|Core Pattern)\s*$`)

// referencesDirPath and listReferenceFiles share the skills package's rules
// (real folder, regular .md files only) so validation, MCP, check, search and
// install all see the same set of reference files.
func referencesDirPath(skillDir string) (string, bool) { return skills.ReferencesDirPath(skillDir) }

func listReferenceFiles(skillDir string) []string { return skills.ReferenceFiles(skillDir) }

// stripFencedBlocks drops fenced code blocks (``` or ~~~, closed by the same
// fence of at least the opening length), whose contents are examples, not
// links. An unclosed fence runs to the end, as in CommonMark.
func stripFencedBlocks(content string) string {
	var b strings.Builder
	fence := ""
	for _, line := range strings.SplitAfter(content, "\n") {
		t := strings.TrimLeft(line, " \t")
		if fence == "" {
			if f := fenceMarker(t); f != "" {
				fence = f
				continue
			}
			b.WriteString(line)
			continue
		}
		if f := fenceMarker(t); f != "" && f[0] == fence[0] && len(f) >= len(fence) && strings.TrimSpace(t[len(f):]) == "" {
			fence = ""
		}
	}
	return b.String()
}

// fenceMarker returns the run of 3+ backticks or tildes opening line, or "".
func fenceMarker(line string) string {
	for _, c := range []byte{'`', '~'} {
		n := 0
		for n < len(line) && line[n] == c {
			n++
		}
		if n >= 3 {
			return line[:n]
		}
	}
	return ""
}

// linkedReferences returns the reference file names SKILL.md links to,
// ignoring mentions inside fenced code blocks (example trees and snippets).
func linkedReferences(content string) map[string]bool {
	linked := map[string]bool{}
	prose := stripFencedBlocks(content)
	for _, m := range referenceLinkRe.FindAllStringSubmatch(prose, -1) {
		linked[m[1]] = true
	}
	return linked
}

// validateReferences checks a skill's references/ folder against the
// standard: only Markdown files, no subfolders, at most referenceMaxFiles,
// each ≤referenceMaxLines lines, no frontmatter or Steps section, every file
// linked from SKILL.md, and every link in SKILL.md resolving to a file.
func validateReferences(skillMDPath, content string, fail, warn func(string)) {
	skillDir := filepath.Dir(skillMDPath)
	refDir := filepath.Join(skillDir, referencesDir)

	linked := linkedReferences(content)

	if info, lErr := os.Lstat(refDir); lErr == nil && info.Mode()&os.ModeSymlink != 0 {
		fail(fmt.Sprintf("references: %s/ must be a real folder, not a symlink", referencesDir))
		return
	}
	entries, err := os.ReadDir(refDir)
	if err != nil {
		for name := range linked {
			fail(fmt.Sprintf("references: SKILL.md links %s/%s but the file does not exist", referencesDir, name))
		}
		return
	}

	present := map[string]bool{}
	count := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			fail(fmt.Sprintf("references: subfolder %s/%s not allowed — keep reference files flat", referencesDir, name))
			continue
		}
		if !e.Type().IsRegular() {
			fail(fmt.Sprintf("references: %s/%s must be a regular file — symlinks and special files are not allowed", referencesDir, name))
			continue
		}
		if !strings.HasSuffix(name, referenceExtension) {
			fail(fmt.Sprintf("references: %s/%s must be a Markdown (.md) file", referencesDir, name))
			continue
		}
		count++
		present[name] = true

		raw, readErr := os.ReadFile(filepath.Join(refDir, name))
		if readErr != nil {
			fail(fmt.Sprintf("references: cannot read %s/%s: %v", referencesDir, name, readErr))
			continue
		}
		body := string(raw)
		if lines := strings.Count(body, "\n") + 1; lines > referenceMaxLines {
			fail(fmt.Sprintf("references: %s/%s has %d lines — exceeds %d-line limit, split it", referencesDir, name, lines, referenceMaxLines))
		}
		if strings.HasPrefix(body, "---") {
			fail(fmt.Sprintf("references: %s/%s must not have frontmatter — only SKILL.md is a skill", referencesDir, name))
		}
		if referenceStepsRe.MatchString(body) {
			fail(fmt.Sprintf("references: %s/%s has a Steps section — core steps belong in SKILL.md", referencesDir, name))
		}
		if !linked[name] {
			fail(fmt.Sprintf("references: %s/%s is not linked from SKILL.md — link it from the step that needs it", referencesDir, name))
		}
	}
	if count > referenceMaxFiles {
		warn(fmt.Sprintf("references: %d files — more than %d usually means the skill should be split", count, referenceMaxFiles))
	}
	for name := range linked {
		if !present[name] {
			fail(fmt.Sprintf("references: SKILL.md links %s/%s but the file does not exist", referencesDir, name))
		}
	}
}

// readReferenceFile returns one reference file of a skill. The name must be
// a bare file name (optionally prefixed "references/") ending in .md, so the
// read can never escape the skill's references/ folder.
func readReferenceFile(skillDir, file string) (string, error) {
	name := strings.TrimPrefix(strings.TrimSpace(file), referencesDir+"/")
	if name == "" || name != filepath.Base(name) || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, referenceExtension) {
		return "", fmt.Errorf("invalid reference file %q: pass a file name like %s/<name>.md", file, referencesDir)
	}
	dir, ok := referencesDirPath(skillDir)
	if !ok {
		return "", fmt.Errorf("skill has no reference files")
	}
	path := filepath.Join(dir, name)
	// Lstat, not Stat: a symlinked reference file in a third-party package
	// could point anywhere on disk (keys, dotfiles), so only regular files
	// are served.
	if info, lErr := os.Lstat(path); lErr == nil && !info.Mode().IsRegular() {
		return "", fmt.Errorf("reference file %q is not a regular file", name)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			avail := listReferenceFiles(skillDir)
			if len(avail) == 0 {
				return "", fmt.Errorf("skill has no reference files")
			}
			return "", fmt.Errorf("reference file %q not found; available: %s", name, strings.Join(avail, ", "))
		}
		return "", err
	}
	return string(raw), nil
}

// referencePaths lists a skill's reference files as "references/<name>.md",
// the form grimoire_get_skill accepts in file (nil when there are none).
func referencePaths(skillDir string) []string {
	names := listReferenceFiles(skillDir)
	if len(names) == 0 {
		return nil
	}
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = referencesDir + "/" + n
	}
	return out
}

// referenceAppendix renders a skill's reference files as Markdown sections
// to append to its body, so whole-practice consumers (the `grimoire check`
// rubric) see the lookup criteria too. Empty when there are none.
func referenceAppendix(skillDir string) string {
	var b strings.Builder
	for _, name := range listReferenceFiles(skillDir) {
		raw, err := os.ReadFile(filepath.Join(skillDir, referencesDir, name))
		if err != nil {
			continue
		}
		fmt.Fprintf(&b, "\n\n## Reference: %s/%s\n\n%s", referencesDir, name, strings.TrimSpace(string(raw)))
	}
	return b.String()
}

// referencesNote tells an agent reading a skill outside grimoire_get_skill
// (the MCP skill prompt) how to load the reference files its steps link.
func referencesNote(name, skillDir string) string {
	refs := referencePaths(skillDir)
	if len(refs) == 0 {
		return ""
	}
	return fmt.Sprintf(" This skill has reference files (%s); when a step links one, load it with grimoire_get_skill name=%q file=<path>.", strings.Join(refs, ", "), name)
}
