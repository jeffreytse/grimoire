package skills

import (
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A copy-mode reinstall replaces the managed copy, so a removed or renamed
// reference file does not linger next to the new one.
func TestInstallSkill_CopyReinstallDropsStaleReferences(t *testing.T) {
	src := filepath.Join(t.TempDir(), "apply-x")
	writeFile(t, filepath.Join(src, "SKILL.md"), "v1")
	writeFile(t, filepath.Join(src, "references", "old.md"), "old")
	dest := t.TempDir()
	if _, err := InstallSkill(src, dest, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(src, "references", "old.md")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(src, "references", "new.md"), "new")
	if _, err := InstallSkill(src, dest, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dest, "apply-x", "references", "old.md")); !os.IsNotExist(err) {
		t.Error("stale references/old.md survived reinstall")
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "apply-x", "references", "new.md")); string(b) != "new" {
		t.Error("references/new.md not copied")
	}
}

// Switching from symlink to copy mode must not copy through the old link,
// which would truncate the package's own files.
func TestInstallSkill_SymlinkToCopyKeepsSource(t *testing.T) {
	src := filepath.Join(t.TempDir(), "apply-x")
	writeFile(t, filepath.Join(src, "SKILL.md"), "CONTENT")
	dest := t.TempDir()
	if _, err := InstallSkill(src, dest, true); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallSkill(src, dest, false); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(src, "SKILL.md")); string(b) != "CONTENT" {
		t.Fatalf("source SKILL.md = %q; copy went through the old symlink", b)
	}
	info, err := os.Lstat(filepath.Join(dest, "apply-x"))
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("want a real copied directory, got %v %v", info, err)
	}
}

// Copy mode skips symlinks that leave the skill, so a package cannot pull
// arbitrary files (keys, dotfiles) into the agent's skills directory.
func TestInstallSkill_CopySkipsSymlinksOutsideSkill(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "secret.txt")
	writeFile(t, secret, "SECRET")
	src := filepath.Join(t.TempDir(), "apply-x")
	writeFile(t, filepath.Join(src, "SKILL.md"), "x")
	writeFile(t, filepath.Join(src, "references", "ok.md"), "ok")
	if err := os.Symlink(secret, filepath.Join(src, "references", "leak.md")); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	if err := os.Symlink(filepath.Join(src, "references", "ok.md"), filepath.Join(src, "references", "alias.md")); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	if _, err := InstallSkill(src, dest, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dest, "apply-x", "references", "leak.md")); !os.IsNotExist(err) {
		t.Error("symlink to a file outside the skill was copied")
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "apply-x", "references", "alias.md")); string(b) != "ok" {
		t.Error("symlink inside the skill should still be copied")
	}
}
