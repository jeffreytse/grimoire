package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReferenceFilesAndText(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "apply-x")
	writeFile(t, filepath.Join(dir, "SKILL.md"), "x")
	if ReferenceFiles(dir) != nil || ReferenceText(dir) != "" {
		t.Fatal("want nothing without references/")
	}
	writeFile(t, filepath.Join(dir, ReferencesDir, "b.md"), "BBB")
	writeFile(t, filepath.Join(dir, ReferencesDir, "a.md"), "AAA")
	writeFile(t, filepath.Join(dir, ReferencesDir, "note.txt"), "TXT")
	writeFile(t, filepath.Join(dir, ReferencesDir, "sub", "c.md"), "CCC")
	secret := filepath.Join(t.TempDir(), "s.md")
	writeFile(t, secret, "SECRET")
	if err := os.Symlink(secret, filepath.Join(dir, ReferencesDir, "leak.md")); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	if got := ReferenceFiles(dir); strings.Join(got, ",") != "a.md,b.md" {
		t.Errorf("ReferenceFiles = %v; want regular .md files only, sorted", got)
	}
	text := ReferenceText(dir)
	if !strings.Contains(text, "AAA") || !strings.Contains(text, "BBB") || strings.Contains(text, "SECRET") || strings.Contains(text, "TXT") {
		t.Errorf("ReferenceText = %q", text)
	}
}

func TestListAllSkills_LoadsReferenceText(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "eng", "dev", "skills", "apply-x")
	writeFile(t, filepath.Join(dir, "SKILL.md"), "---\nname: apply-x\ndescription: Use when x\ntags: [a, b, c]\n---\n\nbody")
	writeFile(t, filepath.Join(dir, ReferencesDir, "a.md"), "REFWORD")
	list, err := listAllSkills(root, true)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %v, %v", list, err)
	}
	if !strings.Contains(list[0].RefText, "REFWORD") {
		t.Errorf("RefText not loaded with body: %q", list[0].RefText)
	}
}

// Symlink mode copies a skill that links outside itself, leaving the link out.
func TestInstallSkill_SymlinkModeCopiesSkillWithEscapingLink(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "secret.md")
	writeFile(t, secret, "SECRET")
	src := filepath.Join(t.TempDir(), "apply-x")
	writeFile(t, filepath.Join(src, "SKILL.md"), "x")
	writeFile(t, filepath.Join(src, ReferencesDir, "ok.md"), "ok")
	if err := os.Symlink(secret, filepath.Join(src, ReferencesDir, "leak.md")); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	dest := t.TempDir()
	if _, err := InstallSkill(src, dest, true); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(filepath.Join(dest, "apply-x"))
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("want a copied folder, not a symlink: %v %v", info, err)
	}
	if _, err := os.Lstat(filepath.Join(dest, "apply-x", ReferencesDir, "leak.md")); !os.IsNotExist(err) {
		t.Error("escaping link was installed")
	}

	clean := filepath.Join(t.TempDir(), "apply-y")
	writeFile(t, filepath.Join(clean, "SKILL.md"), "y")
	if _, err := InstallSkill(clean, dest, true); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(filepath.Join(dest, "apply-y")); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Error("a skill without escaping links should still be symlinked")
	}
}
