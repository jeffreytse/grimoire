package cmd

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
)

// writeRefSkill creates dir/SKILL.md with the given body and each
// references/<name> file, returning the SKILL.md path.
func writeRefSkill(t *testing.T, body string, refs map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "apply-thing")
	if err := os.MkdirAll(filepath.Join(dir, referencesDir), 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, content := range refs {
		if err := os.WriteFile(filepath.Join(dir, referencesDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func collectRefFindings(skillMD string) (fails, warns []string) {
	raw, _ := os.ReadFile(skillMD)
	validateReferences(skillMD, string(raw),
		func(m string) { fails = append(fails, m) },
		func(m string) { warns = append(warns, m) })
	return fails, warns
}

func TestValidateReferences_Valid(t *testing.T) {
	p := writeRefSkill(t, "Step 2: load [python](references/python.md) and `references/go.md`.",
		map[string]string{"python.md": "# Python\n\n| a | b |\n", "go.md": "# Go\n"})
	if fails, warns := collectRefFindings(p); len(fails)+len(warns) != 0 {
		t.Errorf("want no findings, got fails=%v warns=%v", fails, warns)
	}
}

func TestValidateReferences_NoFolderNoLinks(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "apply-thing")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(p, []byte("plain skill"), 0o644); err != nil {
		t.Fatal(err)
	}
	if fails, _ := collectRefFindings(p); len(fails) != 0 {
		t.Errorf("want no findings, got %v", fails)
	}
}

func TestValidateReferences_Failures(t *testing.T) {
	long := strings.Repeat("line\n", referenceMaxLines+1)
	p := writeRefSkill(t, "See references/missing.md, references/long.md, references/fm.md, references/steps.md.",
		map[string]string{
			"long.md":     long,
			"fm.md":       "---\nname: x\n---\n",
			"steps.md":    "# X\n\n## Steps\n\n1. do\n",
			"orphan.md":   "# Orphan\n",
			"diagram.png": "binary",
		})
	fails, _ := collectRefFindings(p)
	joined := strings.Join(fails, "\n")
	for _, want := range []string{
		"missing.md but the file does not exist",
		"long.md has",
		"fm.md must not have frontmatter",
		"steps.md has a Steps section",
		"orphan.md is not linked",
		"diagram.png must be a Markdown",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing finding %q in:\n%s", want, joined)
		}
	}
}

func TestReadReferenceFile_RejectsEscapes(t *testing.T) {
	p := writeRefSkill(t, "x", map[string]string{"python.md": "PY"})
	dir := filepath.Dir(p)
	if got, err := readReferenceFile(dir, "references/python.md"); err != nil || got != "PY" {
		t.Errorf("prefixed read = %q, %v", got, err)
	}
	if got, err := readReferenceFile(dir, "python.md"); err != nil || got != "PY" {
		t.Errorf("bare read = %q, %v", got, err)
	}
	for _, bad := range []string{"../SKILL.md", "references/../../x.md", "/etc/passwd", "SKILL", ".hidden.md", ""} {
		if _, err := readReferenceFile(dir, bad); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
	if _, err := readReferenceFile(dir, "nope.md"); err == nil || !strings.Contains(err.Error(), "python.md") {
		t.Errorf("missing file should list available, got %v", err)
	}
}

func TestGetSkillTool_ReferenceFile(t *testing.T) {
	setupListSkillsHome(t)
	_, skillPath, err := resolveSkillOrSuggest("write-readme")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(skillPath, referencesDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillPath, referencesDir, "badges.md"), []byte("REF-MARKER"), 0o644); err != nil {
		t.Fatal(err)
	}
	call := func(args map[string]any) (string, bool) {
		req := mcp.CallToolRequest{}
		req.Params.Arguments = args
		res, err := toolGrimoireGetSkill(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		tc, ok := res.Content[0].(mcp.TextContent)
		if !ok {
			t.Fatalf("content is %T", res.Content[0])
		}
		return tc.Text, res.IsError
	}

	out, isErr := call(map[string]any{"name": "write-readme"})
	if isErr {
		t.Fatalf("get skill errored: %s", out)
	}
	var sk mcpGetSkillOutput
	if err := json.Unmarshal([]byte(out), &sk); err != nil {
		t.Fatal(err)
	}
	if len(sk.References) != 1 || sk.References[0] != "references/badges.md" {
		t.Errorf("references = %v", sk.References)
	}

	out, isErr = call(map[string]any{"name": "write-readme", "file": "references/badges.md"})
	if isErr {
		t.Fatalf("get reference errored: %s", out)
	}
	var ref mcpGetReferenceOutput
	if err := json.Unmarshal([]byte(out), &ref); err != nil {
		t.Fatal(err)
	}
	if ref.Content != "REF-MARKER" || ref.File != "references/badges.md" {
		t.Errorf("reference = %+v", ref)
	}

	if _, isErr := call(map[string]any{"name": "write-readme", "file": "../SKILL.md"}); !isErr {
		t.Error("path escape should error")
	}
}

func TestReferenceAppendix(t *testing.T) {
	p := writeRefSkill(t, "x", map[string]string{"b.md": "BBB\n", "a.md": "AAA"})
	got := referenceAppendix(filepath.Dir(p))
	ia, ib := strings.Index(got, "## Reference: references/a.md\n\nAAA"), strings.Index(got, "## Reference: references/b.md\n\nBBB")
	if ia < 0 || ib < 0 || ia > ib {
		t.Errorf("appendix = %q", got)
	}
	if referenceAppendix(t.TempDir()) != "" {
		t.Error("want empty appendix without references/")
	}
}

func TestReferenceLinkRe_Anchoring(t *testing.T) {
	cases := map[string]bool{
		"load `references/a.md`":           true,
		"[a](references/a.md)":             true,
		"[a](./references/a.md)":           true,
		"references/a.md at line start":    true,
		"see other-skill/references/a.md":  false,
		"docs/references/a.md":             false,
		"`references/<language>.md` rules": false,
	}
	for in, want := range cases {
		if got := referenceLinkRe.MatchString(in); got != want {
			t.Errorf("%q: match = %v; want %v", in, got, want)
		}
	}
}

func TestReferences_RefuseSymlinks(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "secret.md")
	if err := os.WriteFile(secret, []byte("SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := writeRefSkill(t, "load references/leak.md", nil)
	dir := filepath.Dir(p)
	if err := os.Symlink(secret, filepath.Join(dir, referencesDir, "leak.md")); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	if _, err := readReferenceFile(dir, "leak.md"); err == nil {
		t.Error("symlinked reference file must not be served")
	}
	if strings.Contains(referenceAppendix(dir), "SECRET") || len(referencePaths(dir)) != 0 {
		t.Error("symlinked reference file must not be listed or appended")
	}
	if fails, _ := collectRefFindings(p); !strings.Contains(strings.Join(fails, "\n"), "must be a regular file") {
		t.Errorf("validator should reject symlinked file, got %v", fails)
	}

	// A symlinked references/ folder is refused as a whole.
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "x.md"), []byte("SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	skill := filepath.Join(t.TempDir(), "apply-y")
	if err := os.MkdirAll(skill, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(skill, referencesDir)); err != nil {
		t.Fatal(err)
	}
	if _, err := readReferenceFile(skill, "x.md"); err == nil {
		t.Error("file under a symlinked references/ folder must not be served")
	}
	if referenceAppendix(skill) != "" {
		t.Error("symlinked references/ folder must not be appended")
	}
}

func TestSkillChecksum_References(t *testing.T) {
	p := writeRefSkill(t, "body", nil)
	dir := filepath.Dir(p)
	base := skillChecksum(dir)
	if want := "sha256:230d8358dc8e8890b4c58deeb62912ee2f20357ae92a5cc861b98e68fe31acb5"; base != want {
		t.Errorf("checksum without references changed: %s (existing locks would mismatch)", base)
	}
	if err := os.WriteFile(filepath.Join(dir, referencesDir, "a.md"), []byte("A"), 0o644); err != nil {
		t.Fatal(err)
	}
	withRef := skillChecksum(dir)
	if withRef == base {
		t.Error("adding a reference file must change the checksum")
	}
	if err := os.WriteFile(filepath.Join(dir, referencesDir, "a.md"), []byte("B"), 0o644); err != nil {
		t.Fatal(err)
	}
	if skillChecksum(dir) == withRef {
		t.Error("editing a reference file must change the checksum")
	}
}

func TestExtHints_IgnoreReferences(t *testing.T) {
	r := []skillRubric{{Name: "a", Body: "applies to all code", Refs: "## Reference: references/python.md\n\n*.py files"}}
	if got := extractExtHints(r); got != nil {
		t.Errorf("reference files must not narrow the checked files, got %v", got)
	}
}

func TestGetSkillTool_FileWithNamesErrors(t *testing.T) {
	setupListSkillsHome(t)
	req := mcp.CallToolRequest{}
	req.Params.Arguments = map[string]any{"names": []any{"write-readme"}, "file": "references/x.md"}
	res, err := toolGrimoireGetSkill(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Error("file with names should be rejected")
	}
}

func TestLinkedReferences_IgnoresCodeFences(t *testing.T) {
	content := "Step 1: load `references/real.md`.\n\n```\nskill/\n  references/example.md\n```\n\n~~~~markdown\nLoad `references/tilde.md`\n~~~~\n\nAfter: [x](references/after.md)\n"
	got := linkedReferences(content)
	for _, want := range []string{"real.md", "after.md"} {
		if !got[want] {
			t.Errorf("missing prose link %s in %v", want, got)
		}
	}
	for _, not := range []string{"example.md", "tilde.md"} {
		if got[not] {
			t.Errorf("%s inside a code fence counted as a link", not)
		}
	}
	// A fence of a different character does not close the block.
	if l := linkedReferences("```\n~~~\nreferences/in.md\n```\nreferences/out.md\n"); l["in.md"] || !l["out.md"] {
		t.Errorf("mismatched fence handling: %v", l)
	}
}

func TestValidateReferences_FencedExampleNeedsNoFile(t *testing.T) {
	p := writeRefSkill(t, "```\nreferences/python.md\n```\nLoad `references/go.md`.", map[string]string{"go.md": "# Go\n"})
	if fails, _ := collectRefFindings(p); len(fails) != 0 {
		t.Errorf("fenced example should not need a file, got %v", fails)
	}
}
