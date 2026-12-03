package cmd

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/jeffreytse/grimoire/internal/compliance"
	"github.com/jeffreytse/grimoire/internal/config"
	grimctx "github.com/jeffreytse/grimoire/internal/context"
	"github.com/jeffreytse/grimoire/internal/detect"
	gitops "github.com/jeffreytse/grimoire/internal/git"
	"github.com/jeffreytse/grimoire/internal/manifest"
	"github.com/jeffreytse/grimoire/internal/profiles"
	"github.com/jeffreytse/grimoire/internal/search"
	"github.com/jeffreytse/grimoire/internal/skills"
)

// ── MCP-only output types ─────────────────────────────────────────────────────

type mcpPackageSetOutput struct {
	Package string `json:"package"`
	IsLocal bool   `json:"is_local"`
}

// ── Output types ──────────────────────────────────────────────────────────────

type mcpVersionOutput struct {
	CLI      string `json:"cli"`
	Grimoire string `json:"grimoire,omitempty"`
	Home     string `json:"home"`
}

type mcpInitOutput struct {
	Dir              string   `json:"dir"`
	Profile          string   `json:"profile,omitempty"`
	Skills           []string `json:"skills,omitempty"`
	SkillCount       int      `json:"skill_count,omitempty"`
	HasReport        bool     `json:"has_report"`
	CoveragePct      float64  `json:"coverage_pct,omitempty"`
	ComplianceStatus string   `json:"compliance_status,omitempty"`
}

type mcpSelfUpdateOutput struct {
	CurrentVersion  string `json:"current_version"`
	LatestVersion   string `json:"latest_version"`
	AlreadyUpToDate bool   `json:"already_up_to_date"`
	UpdateAvailable bool   `json:"update_available"`
	Method          string `json:"method"`
	Updated         bool   `json:"updated"`
}

type mcpPackageRemoveOutput struct {
	Name         string `json:"name"`
	Removed      bool   `json:"removed"`
	CloneDeleted bool   `json:"clone_deleted"`
}

type mcpPackageUpdateResult struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "ok" | "cloned" | "error"
	Error  string `json:"error,omitempty"`
}

// ── Handlers ──────────────────────────────────────────────────────────────────

func toolGrimoireVersion(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) { //nolint:gocritic
	home := skills.GrimoireHome()
	out := mcpVersionOutput{
		CLI:  strings.TrimPrefix(cliVersion, "v"),
		Home: home,
	}
	if _, err := os.Stat(home); err == nil {
		if state, err := gitops.CurrentState(home); err == nil {
			out.Grimoire = state.Version
		} else {
			out.Grimoire = skills.GrimoireVersion()
		}
	}
	return jsonResult(out)
}

func toolGrimoireInit(_ context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) { //nolint:gocritic
	cwd := getProjectDir()
	dir := filepath.Join(cwd, ".grimoire")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("creating .grimoire/: %v", err)), nil
	}
	cfg := loadExistingInitConfig(cwd, detect.Profile(cwd))
	// Explicit parameters override auto-detected values.
	if v := request.GetString("profile", ""); v != "" {
		cfg.Profile = v
	}
	if v := request.GetFloat("threshold", 0); v > 0 {
		cfg.Threshold = int(v)
	}
	if v := request.GetFloat("max_errors", -1); v >= 0 {
		cfg.MaxErrors = int(v)
	}
	if _, err := scaffoldManifest(manifest.ProjectPath(cwd), filepath.Base(cwd), cfg.Profile, cfg.Threshold, cfg.MaxErrors); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	out := mcpInitOutput{Dir: dir, Profile: cfg.Profile}
	if cfg.Profile != "" {
		if refs, err := profiles.ResolveEffectiveSkills([]string{cfg.Profile}, cwd, nil, nil); err == nil {
			out.SkillCount = len(refs)
			names := make([]string, len(refs))
			for i, sk := range refs {
				names[i] = sk.Name
			}
			out.Skills = names
		}
	}
	if r, err := compliance.Load(resolvedReportPath(cwd)); err == nil {
		out.HasReport = true
		out.CoveragePct = r.Coverage.OverallPct
		out.ComplianceStatus = r.Threshold.Status
	}
	return jsonResult(out)
}

func toolGrimoireSelfUpdate(_ context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) { //nolint:gocritic
	apply := request.GetBool("yes", false)
	out, err := performSelfUpdate(apply)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return jsonResult(out)
}

func toolGrimoirePackageList(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) { //nolint:gocritic
	entries, err := collectPackageList()
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return jsonResult(entries)
}

func toolGrimoirePackageUpdate(_ context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) { //nolint:gocritic
	name := request.GetString("name", "")
	force := request.GetBool("force", false)
	results, err := performPackageUpdate(name, force)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return jsonResult(results)
}

// ── Self-update ───────────────────────────────────────────────────────────────

func performSelfUpdate(apply bool) (mcpSelfUpdateOutput, error) {
	exePath, err := resolvedExePath()
	if err != nil {
		return mcpSelfUpdateOutput{}, fmt.Errorf("locating binary: %w", err)
	}
	method := detectInstallMethod(exePath)

	rel, err := fetchLatestRelease()
	if err != nil {
		return mcpSelfUpdateOutput{}, fmt.Errorf("fetching release info: %w", err)
	}

	latestTag := strings.TrimPrefix(rel.TagName, "v")
	currentTag := strings.TrimPrefix(cliVersion, "v")

	out := mcpSelfUpdateOutput{
		CurrentVersion: currentTag,
		LatestVersion:  latestTag,
		Method:         method,
	}

	if currentTag != "dev" && currentTag == latestTag {
		out.AlreadyUpToDate = true
		return out, nil
	}

	out.UpdateAvailable = true

	if !apply {
		return out, nil
	}

	switch method {
	case "go":
		pkg := ghModule + "@" + rel.TagName
		var buf bytes.Buffer
		cmd := exec.Command("go", "install", pkg)
		cmd.Stdout = &buf
		cmd.Stderr = &buf
		if err := cmd.Run(); err != nil {
			return out, fmt.Errorf("go install failed: %w", err)
		}
	default:
		if err := performSelfUpdateBinaryPlatform(exePath, rel); err != nil {
			return out, err
		}
	}

	out.Updated = true
	return out, nil
}

func performSelfUpdateBinaryPlatform(exePath string, rel *ghRelease) error {
	assetName := fmt.Sprintf("grimoire-%s-%s", runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		assetName += ".exe"
	}

	var downloadURL string
	for _, a := range rel.Assets {
		if a.Name == assetName {
			downloadURL = a.BrowserDownloadURL
			break
		}
	}
	if downloadURL == "" {
		return fmt.Errorf("no release asset found for %s/%s (looked for %q)", runtime.GOOS, runtime.GOARCH, assetName)
	}

	if runtime.GOOS == "windows" {
		return downloadFile(downloadURL, exePath+".new")
	}

	tmpPath := exePath + ".tmp"
	if err := downloadFile(downloadURL, tmpPath); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("chmod: %w", err)
	}
	if err := os.Rename(tmpPath, exePath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("replacing binary: %w", err)
	}
	return nil
}

// ── Package ───────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────

func collectPackageList() ([]packageListEntry, error) {
	cfg, err := config.LoadGlobal()
	if err != nil {
		return nil, fmt.Errorf("loading config: %w", err)
	}

	regs := skills.AllPackages()
	entries := make([]packageListEntry, 0, len(regs))
	for _, reg := range regs {
		var url, ver string
		for _, rd := range cfg.Packages {
			if rd.Name == reg.Name {
				url, ver = config.ParseRef(rd.URL)
				if url == "" {
					url = rd.URL
				}
				break
			}
		}
		if url == "" {
			url = skills.GrimoireRepoURL()
		}
		kind := "user"
		if reg.Official {
			kind = "official"
		}
		if filepath.IsAbs(url) {
			kind = "local"
		}
		if ver == "" && reg.Official {
			ver = skills.GrimoireVersion()
		}
		entries = append(entries, packageListEntry{
			Name:        reg.Name,
			URL:         url,
			Version:     ver,
			SkillsCount: countSkills(filepath.Join(reg.Home, "skills")),
			Cloned:      dirExists(reg.Home),
			Kind:        kind,
		})
	}
	return entries, nil
}

// performPackageAdd adds a named package to [[package]] and clones it.
// Mirrors CLI `grimoire package add` behaviour.
// Name is derived from the URL when not explicitly provided.
func performPackageAdd(ref string) (packageListEntry, error) {
	u, _ := config.ParseRef(ref)
	if u == "" {
		u = ref
	}
	if !skills.IsGitURL(u) && !filepath.IsAbs(u) {
		return packageListEntry{}, fmt.Errorf("invalid grimoire-ref %q — expected owner/repo[@version], git URL, or absolute path", ref)
	}

	name := config.DerivePackageName(u)

	gfs, err := config.LoadGlobal()
	if err != nil {
		return packageListEntry{}, fmt.Errorf("loading config: %w", err)
	}

	// Idempotent: if name already exists, just ensure cloned.
	for _, rd := range gfs.Packages {
		if rd.Name != name {
			continue
		}
		home := skills.PackageHome(name)
		if filepath.IsAbs(u) {
			home = u
		}
		if !dirExists(home) && !filepath.IsAbs(u) {
			_ = os.MkdirAll(filepath.Dir(home), 0o755)
			_ = gitops.Clone(u, home)
		}
		kind := "user"
		if filepath.IsAbs(u) {
			kind = "local"
		}
		return packageListEntry{
			Name:        name,
			URL:         u,
			SkillsCount: countSkills(filepath.Join(home, "skills")),
			Cloned:      dirExists(home),
			Kind:        kind,
		}, nil
	}

	rd := config.PackageDef{Name: name, URL: ref, Enabled: true}
	gfs.Packages = append(gfs.Packages, rd)
	if err := config.SaveGlobal(gfs); err != nil {
		return packageListEntry{}, fmt.Errorf("saving config: %w", err)
	}

	home := skills.PackageHome(name)
	if filepath.IsAbs(u) {
		home = u
		kind := "local"
		return packageListEntry{
			Name:        name,
			URL:         u,
			SkillsCount: countSkills(filepath.Join(home, "skills")),
			Cloned:      true,
			Kind:        kind,
		}, nil
	}

	if err := os.MkdirAll(filepath.Dir(home), 0o755); err != nil {
		return packageListEntry{}, fmt.Errorf("creating dir: %w", err)
	}
	if err := gitops.Clone(u, home); err != nil {
		return packageListEntry{}, fmt.Errorf("cloning package: %w", err)
	}

	return packageListEntry{
		Name:        name,
		URL:         u,
		SkillsCount: countSkills(filepath.Join(home, "skills")),
		Cloned:      true,
		Kind:        "user",
	}, nil
}

// performPackageRemove removes a package from [[package]] by name.
// Mirrors CLI `grimoire package remove` behaviour.
func performPackageRemove(name string) (mcpPackageRemoveOutput, error) {
	gfs, err := config.LoadGlobal()
	if err != nil {
		return mcpPackageRemoveOutput{}, fmt.Errorf("loading config: %w", err)
	}

	var kept []config.PackageDef
	removed := false
	for _, rd := range gfs.Packages {
		if rd.Name == name {
			removed = true
			continue
		}
		kept = append(kept, rd)
	}
	if !removed {
		return mcpPackageRemoveOutput{}, fmt.Errorf("package %q not found in [[package]]", name)
	}

	gfs.Packages = kept
	if err := config.SaveGlobal(gfs); err != nil {
		return mcpPackageRemoveOutput{}, fmt.Errorf("saving config: %w", err)
	}
	return mcpPackageRemoveOutput{Name: name, Removed: true}, nil
}

// performPackageSet sets the official package URL via the [[package]] model.
func performPackageSet(ref string) (mcpPackageSetOutput, error) {
	u, _ := config.ParseRef(ref)
	if !skills.IsGitURL(u) && !filepath.IsAbs(u) {
		return mcpPackageSetOutput{}, fmt.Errorf("invalid grimoire-ref %q — expected owner/repo[@version], git URL, or absolute path", ref)
	}
	if filepath.IsAbs(u) {
		if _, err := os.Stat(u); err != nil {
			return mcpPackageSetOutput{}, fmt.Errorf("local path %q not found", u)
		}
	}
	gfs, err := config.LoadGlobal()
	if err != nil {
		return mcpPackageSetOutput{}, fmt.Errorf("loading config: %w", err)
	}
	for i, rd := range gfs.Packages {
		if rd.Official {
			gfs.Packages[i].URL = ref
			if err := config.SaveGlobal(gfs); err != nil {
				return mcpPackageSetOutput{}, fmt.Errorf("saving config: %w", err)
			}
			return mcpPackageSetOutput{Package: ref, IsLocal: filepath.IsAbs(u)}, nil
		}
	}
	gfs.Packages = append(gfs.Packages, config.PackageDef{
		Name:     "official",
		URL:      ref,
		Official: true,
		Priority: 100,
		Enabled:  true,
	})
	if err := config.SaveGlobal(gfs); err != nil {
		return mcpPackageSetOutput{}, fmt.Errorf("saving config: %w", err)
	}
	return mcpPackageSetOutput{Package: ref, IsLocal: filepath.IsAbs(u)}, nil
}

func performPackageUpdate(name string, force bool) ([]mcpPackageUpdateResult, error) {
	cfg, err := config.LoadGlobal()
	if err != nil {
		return nil, fmt.Errorf("loading config: %w", err)
	}

	updateOne := func(n string) mcpPackageUpdateResult {
		status, err := updateOnePackageSilent(n, force, &cfg)
		res := mcpPackageUpdateResult{Name: n, Status: status}
		if err != nil {
			res.Status = "error"
			res.Error = err.Error()
		}
		return res
	}

	if name != "" {
		return []mcpPackageUpdateResult{updateOne(name)}, nil
	}

	if len(cfg.Packages) == 0 {
		return []mcpPackageUpdateResult{updateOne("official")}, nil
	}

	var results []mcpPackageUpdateResult
	for _, rd := range cfg.Packages {
		if rd.Enabled {
			results = append(results, updateOne(rd.Name))
		}
	}
	return results, nil
}

func updateOnePackageSilent(name string, force bool, cfg *config.FileConfig) (string, error) {
	var refURL, ver string
	var dest string

	for _, rd := range cfg.Packages {
		if rd.Name != name {
			continue
		}
		u, v := config.ParseRef(rd.URL)
		if u == "" {
			u = rd.URL
		}
		refURL, ver = u, v
		if filepath.IsAbs(u) {
			dest = u
		} else {
			dest = skills.PackageHome(config.DeriveVersionedName(u, v))
		}
		break
	}

	if refURL == "" {
		if name != skills.OfficialPackageName && name != skills.OfficialPackageDerivedName() {
			return "error", fmt.Errorf("target %q not configured", name)
		}
		refURL = skills.GrimoireRepoURL()
		dest = skills.OfficialPackageHome()
	}
	// Local path: verify it exists, skip git ops
	if filepath.IsAbs(refURL) {
		if _, err := os.Stat(refURL); err != nil {
			return "error", fmt.Errorf("local package %q not found", refURL)
		}
		return "ok", nil
	}

	if !dirExists(dest) {
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return "error", fmt.Errorf("mkdir: %w", err)
		}
		if err := gitops.Clone(refURL, dest); err != nil {
			return "error", fmt.Errorf("cloning: %w", err)
		}
		if ver != "" {
			if err := gitops.CheckoutTag(dest, ver); err != nil {
				return "error", fmt.Errorf("checkout %s: %w", ver, err)
			}
		}
		return "cloned", nil
	}

	if ver != "" {
		// pinned — ensure correct tag, skip pull
		if err := gitops.CheckoutTag(dest, ver); err != nil {
			return "error", fmt.Errorf("checkout %s: %w", ver, err)
		}
		return "ok", nil
	}

	if err := gitops.PullWithForceFallback(dest, force); err != nil {
		return "error", fmt.Errorf("pulling: %w", err)
	}
	return "ok", nil
}

// ── New MCP tool handlers ─────────────────────────────────────────────────────

func toolGrimoirePackageAdd(_ context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) { //nolint:gocritic
	ref := request.GetString("ref", "")
	entry, err := performPackageAdd(ref)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return jsonResult(entry)
}

func toolGrimoirePackageRemove(_ context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) { //nolint:gocritic
	name := request.GetString("name", "")
	out, err := performPackageRemove(name)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return jsonResult(out)
}

func toolGrimoirePackageEnable(_ context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) { //nolint:gocritic
	name := request.GetString("name", "")
	if err := setPackageEnabled(name, true); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return jsonResult(map[string]any{"name": name, "enabled": true})
}

func toolGrimoirePackageDisable(_ context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) { //nolint:gocritic
	name := request.GetString("name", "")
	if err := setPackageEnabled(name, false); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return jsonResult(map[string]any{"name": name, "enabled": false})
}

func toolGrimoirePackageSet(_ context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) { //nolint:gocritic
	ref := request.GetString("ref", "")
	out, err := performPackageSet(ref)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return jsonResult(out)
}

func toolGrimoirePackageReset(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) { //nolint:gocritic
	gfs, err := config.LoadGlobal()
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	var kept []config.PackageDef
	for _, rd := range gfs.Packages {
		if !rd.Official {
			kept = append(kept, rd)
		}
	}
	gfs.Packages = kept
	if err := config.SaveGlobal(gfs); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return jsonResult(map[string]any{"package": skills.GrimoireRepo, "reset": true})
}

func toolGrimoirePackageValidate(_ context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) { //nolint:gocritic
	target := request.GetString("target", "")

	var resolvedTarget string
	switch {
	case target == "":
		resolvedTarget = getProjectDir()
	case filepath.IsAbs(target):
		resolvedTarget = target
	default:
		u, ver := config.ParseRef(target)
		name := config.DeriveVersionedName(u, ver)
		home := skills.PackageHome(name)
		if !dirExists(home) {
			return mcp.NewToolResultError(fmt.Sprintf("package %q not installed", target)), nil
		}
		resolvedTarget = home
	}

	type vcheck struct {
		Name   string `json:"name"`
		Status string `json:"status"`
		Detail string `json:"detail"`
	}
	var checks []vcheck
	allOK := true

	check := func(name, status, detail string) {
		checks = append(checks, vcheck{name, status, detail})
		if status == "error" || status == "warn" {
			allOK = false
		}
	}

	hasMarker := false
	for _, marker := range []string{"skills", "profiles", "grimoire.toml"} {
		if _, err := os.Stat(filepath.Join(resolvedTarget, marker)); err == nil {
			hasMarker = true
			break
		}
	}
	if !hasMarker {
		check("package-markers", "error", "no package markers found")
	} else {
		check("package-markers", "ok", "package structure detected")
	}

	skillsDir := filepath.Join(resolvedTarget, "skills")
	if _, err := os.Stat(skillsDir); err == nil {
		allSkills, _ := skills.ListAllSkills(skillsDir)
		if len(allSkills) == 0 {
			check("skills-structure", "warn", "skills/ found but no skills detected")
		} else {
			missing := 0
			for i := range allSkills {
				sk := allSkills[i]
				if sk.Path == "" {
					missing++
				}
			}
			if missing > 0 {
				check("skills-structure", "warn", fmt.Sprintf("%d skills, %d missing SKILL.md", len(allSkills), missing))
			} else {
				check("skills-structure", "ok", fmt.Sprintf("%d skill(s), all have SKILL.md", len(allSkills)))
			}
		}
	} else {
		check("skills-structure", "skip", "no skills/ directory")
	}

	profilesDir := filepath.Join(resolvedTarget, "profiles")
	if _, err := os.Stat(profilesDir); err == nil {
		entries, _ := os.ReadDir(profilesDir)
		total, invalid := 0, 0
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".toml") {
				continue
			}
			total++
			if _, err := config.ParseFile(filepath.Join(profilesDir, e.Name())); err != nil {
				invalid++
			}
		}
		switch {
		case total == 0:
			check("profiles-structure", "warn", "profiles/ found but empty")
		case invalid > 0:
			check("profiles-structure", "error", fmt.Sprintf("%d/%d profile TOML file(s) failed to parse", invalid, total))
		default:
			check("profiles-structure", "ok", fmt.Sprintf("%d profile(s), all valid TOML", total))
		}
	} else {
		check("profiles-structure", "skip", "no profiles/ directory")
	}

	rootConfig := filepath.Join(resolvedTarget, "grimoire.toml")
	if _, err := os.Stat(rootConfig); err == nil {
		if _, err := config.ParseFile(rootConfig); err != nil {
			check("grimoire-toml", "error", fmt.Sprintf("grimoire.toml parse error: %v", err))
		} else {
			check("grimoire-toml", "ok", "grimoire.toml is valid TOML")
		}
	} else {
		check("grimoire-toml", "skip", "no grimoire.toml")
	}

	return jsonResult(map[string]any{
		"target": resolvedTarget,
		"ok":     allOK,
		"checks": checks,
	})
}

// ── Status / Search / Info ────────────────────────────────────────────────────

type mcpStatusOutput struct {
	ProjectDir      string  `json:"project_dir"`
	Profile         string  `json:"profile"`
	SkillCount      int     `json:"skill_count"`
	PackageCount    int     `json:"package_count"`
	HasReport       bool    `json:"has_report"`
	LastCheckAge    string  `json:"last_check_age,omitempty"`
	LastCheckResult string  `json:"last_check_result,omitempty"`
	LastCheckPct    float64 `json:"last_check_pct,omitempty"`
	Stale           bool    `json:"stale"`
	StalenessDays   int     `json:"staleness_days"`
	ErrorCount      int     `json:"error_count"`
	WarningCount    int     `json:"warning_count"`
}

type mcpSkillMatch struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Domain      string   `json:"domain,omitempty"`
	Subdomain   string   `json:"subdomain,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Package     string   `json:"package,omitempty"`
}

type mcpSkillInfo struct {
	Name          string            `json:"name"`
	Description   string            `json:"description,omitempty"`
	Domain        string            `json:"domain,omitempty"`
	Subdomain     string            `json:"subdomain,omitempty"`
	Package       string            `json:"package,omitempty"`
	Version       string            `json:"version,omitempty"`
	Authors       []string          `json:"authors,omitempty"`
	License       string            `json:"license,omitempty"`
	Tags          []string          `json:"tags,omitempty"`
	Compatibility []string          `json:"compatibility,omitempty"`
	Dependencies  map[string]string `json:"dependencies,omitempty"`
	Path          string            `json:"path,omitempty"`
}

func toolGrimoireStatus(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) { //nolint:gocritic
	cwd := getProjectDir()

	ctx := grimctx.Detect(cwd)

	regs := skills.AllSkillsPackages()
	totalSkills := 0
	for _, reg := range regs {
		if all, err := skills.WalkSkills(reg.Root); err == nil {
			totalSkills += len(all)
		}
	}

	cfg, _ := config.Load(cwd)
	stalenessDays := cfg.StalenessDays
	if stalenessDays == 0 {
		stalenessDays = 7
	}

	out := mcpStatusOutput{
		ProjectDir:    cwd,
		Profile:       ctx.Profile,
		SkillCount:    totalSkills,
		PackageCount:  len(regs),
		StalenessDays: stalenessDays,
	}

	reportPath := resolvedReportPath(cwd)
	if fi, err := os.Stat(reportPath); err == nil {
		out.HasReport = true
		age := time.Since(fi.ModTime())
		out.LastCheckAge = formatAge(age)
		out.Stale = age.Hours()/24 > float64(stalenessDays)

		if report, loadErr := compliance.Load(reportPath); loadErr == nil {
			out.LastCheckResult = report.Threshold.Status
			out.LastCheckPct = report.Coverage.OverallPct
			out.ErrorCount = len(filterBySeverity(report.Diagnostics, 1))
			out.WarningCount = len(filterBySeverity(report.Diagnostics, 2))
		}
	}

	return jsonResult(out)
}

func toolGrimoireSearch(_ context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) { //nolint:gocritic
	query := strings.ToLower(strings.TrimSpace(request.GetString("query", "")))

	regs := skills.AllSkillsPackages()
	if len(regs) == 0 {
		return mcp.NewToolResultError("no packages installed — run grimoire_update first"), nil
	}

	all, _, err := skills.ListAllSkillsFromPackages(regs)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	matches := make([]mcpSkillMatch, 0)
	for i := range all {
		if query == "" || matchesQuery(&all[i], query) {
			matches = append(matches, mcpSkillMatch{
				Name:        all[i].Name,
				Description: all[i].Description,
				Domain:      all[i].Domain,
				Subdomain:   all[i].Subdomain,
				Tags:        all[i].Tags,
				Package:     all[i].Package,
			})
		}
	}
	return jsonResult(matches)
}

func toolGrimoireInfo(_ context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) { //nolint:gocritic
	name := strings.TrimSpace(request.GetString("skill", ""))
	if name == "" {
		return mcp.NewToolResultError("skill name is required"), nil
	}

	regs := skills.AllSkillsPackages()
	if len(regs) == 0 {
		return mcp.NewToolResultError("no packages installed — run grimoire_update first"), nil
	}

	_, src, err := resolveSkillFromPackages(regs, name)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	all, err := skills.WalkSkills(src.Root)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	for i := range all {
		sk := all[i]
		if sk.Name == name {
			return jsonResult(mcpSkillInfo{
				Name:          sk.Name,
				Description:   sk.Description,
				Domain:        sk.Domain,
				Subdomain:     sk.Subdomain,
				Package:       sk.Package,
				Version:       sk.Version,
				Authors:       sk.Authors,
				License:       sk.License,
				Tags:          sk.Tags,
				Compatibility: sk.Compatibility,
				Dependencies:  sk.Dependencies,
				Path:          sk.Path,
			})
		}
	}
	return mcp.NewToolResultError(fmt.Sprintf("skill %q not found", name)), nil
}

// ── grimoire_get_skill ────────────────────────────────────────────────────────

type mcpGetSkillOutput struct {
	Name string `json:"name"`
	// Note tells the agent how this skill's references to other skills map
	// to grimoire tools (see mcpChainRule). It precedes Content so it is read
	// before the steps it applies to.
	Note    string `json:"note"`
	Content string `json:"content"`
	Path    string `json:"path"`
	// Related lists the skills this one points to, so the agent can go on
	// retrieving without another search.
	Related []string `json:"related,omitempty"`
	// References lists the skill's reference files (references/<name>.md),
	// loaded on demand with file when a step links one.
	References []string `json:"references,omitempty"`
}

// mcpGetReferenceOutput is grimoire_get_skill called with file: one
// reference file of a skill, loaded when a step of SKILL.md links it.
type mcpGetReferenceOutput struct {
	Name    string `json:"name"`
	File    string `json:"file"`
	Content string `json:"content"`
}

// mcpGetSkillsMax caps a names batch; workflows chain a handful of skills.
const mcpGetSkillsMax = 20

// mcpGetSkillsOutput is the batch form of grimoire_get_skill: one chain note,
// then each skill (or the error for a name that did not resolve).
type mcpGetSkillsOutput struct {
	Note   string              `json:"note"`
	Skills []mcpGetSkillsEntry `json:"skills"`
}

type mcpGetSkillsEntry struct {
	Name    string   `json:"name"`
	Content string   `json:"content,omitempty"`
	Path    string   `json:"path,omitempty"`
	Related []string `json:"related,omitempty"`
	// References lists reference files, fetched with grimoire_get_skill name+file.
	References []string `json:"references,omitempty"`
	Note       string   `json:"note,omitempty"` // e.g. not in this project's grimoire.toml
	Error      string   `json:"error,omitempty"`
}

// relatedLine matches a front-matter related: list, inline ([a, b]) or as a
// block of "- a" lines.
var (
	relatedInline = regexp.MustCompile(`(?m)^related:\s*\[([^\]]*)\]`)
	relatedBlock  = regexp.MustCompile(`(?m)^related:\s*\n((?:\s+-\s*\S.*\n?)+)`)
)

// relatedSkills reads the related: list from a SKILL.md's front matter.
func relatedSkills(content string) []string {
	fm := content
	if strings.HasPrefix(fm, "---") {
		if end := strings.Index(fm[3:], "\n---"); end >= 0 {
			fm = fm[:end+3] + "\n"
		}
	}
	var items []string
	if m := relatedInline.FindStringSubmatch(fm); m != nil {
		items = strings.Split(m[1], ",")
	} else if m := relatedBlock.FindStringSubmatch(fm); m != nil {
		for _, l := range strings.Split(m[1], "\n") {
			items = append(items, strings.TrimPrefix(strings.TrimSpace(l), "-"))
		}
	}
	var out []string
	for _, it := range items {
		if it = strings.Trim(strings.TrimSpace(it), `"'`); it != "" {
			out = append(out, it)
		}
	}
	return out
}

func toolGrimoireGetSkill(_ context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) { //nolint:gocritic
	if names := request.GetStringSlice("names", nil); len(names) > 0 {
		if strings.TrimSpace(request.GetString("file", "")) != "" {
			return mcp.NewToolResultError("file loads one skill's reference file: pass it with name, not names"), nil
		}
		return getSkillsBatch(names), nil
	}
	name, skillPath, err := resolveSkillOrSuggest(skillNameArg(request))
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	if file := strings.TrimSpace(request.GetString("file", "")); file != "" {
		refContent, refErr := readReferenceFile(skillPath, file)
		if refErr != nil {
			return mcp.NewToolResultError(fmt.Sprintf("%s: %v", name, refErr)), nil
		}
		return jsonResult(mcpGetReferenceOutput{
			Name:    name,
			File:    referencesDir + "/" + strings.TrimPrefix(file, referencesDir+"/"),
			Content: refContent,
		})
	}

	content, err := os.ReadFile(filepath.Join(skillPath, "SKILL.md"))
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("reading SKILL.md for %q: %v", name, err)), nil
	}

	return jsonResult(mcpGetSkillOutput{
		Name:       name,
		Content:    string(content),
		Path:       skillPath,
		Note:       joinNonEmpty(skillNote(), outOfScopeNote(name, skillPath)),
		Related:    relatedSkills(string(content)),
		References: referencePaths(skillPath),
	})
}

// skillNameArg reads the skill name. Some agents guess the argument's name
// before reading the schema (Antigravity tried skill_name first), so common
// spellings are accepted rather than failing a round trip.
func skillNameArg(request mcp.CallToolRequest) string { //nolint:gocritic
	for _, k := range []string{"name", "skill_name", "skill", "skillName"} {
		if v := strings.TrimSpace(request.GetString(k, "")); v != "" {
			return v
		}
	}
	return ""
}

// getSkillsBatch loads several skills in one call, so a workflow that chains
// skills (plan-best-practice-solution, apply-best-practice-tree) does not pay
// one round trip per skill. Duplicate names are loaded once.
func getSkillsBatch(names []string) *mcp.CallToolResult {
	if len(names) > mcpGetSkillsMax {
		return mcp.NewToolResultError(fmt.Sprintf("at most %d names per call (got %d)", mcpGetSkillsMax, len(names)))
	}
	out := mcpGetSkillsOutput{Note: skillNote()}
	seen := map[string]bool{}
	for _, ref := range names {
		name, skillPath, err := resolveSkillOrSuggest(ref)
		if err != nil {
			out.Skills = append(out.Skills, mcpGetSkillsEntry{Name: strings.TrimSpace(ref), Error: err.Error()})
			continue
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		content, err := os.ReadFile(filepath.Join(skillPath, "SKILL.md"))
		if err != nil {
			out.Skills = append(out.Skills, mcpGetSkillsEntry{Name: name, Error: fmt.Sprintf("reading SKILL.md: %v", err)})
			continue
		}
		out.Skills = append(out.Skills, mcpGetSkillsEntry{Name: name, Content: string(content), Path: skillPath, Related: relatedSkills(string(content)), References: referencePaths(skillPath), Note: outOfScopeNote(name, skillPath)})
	}
	res, err := jsonResult(out)
	if err != nil {
		return mcp.NewToolResultError(err.Error())
	}
	return res
}

// ── grimoire_search_skills ────────────────────────────────────────────────────

// mcpSearchQueriesMax caps the phrasings fused in one search.
const mcpSearchQueriesMax = 8

type mcpSearchSkillsResult struct {
	// Rank is the result's position overall (offset + index + 1), so a
	// paged search can be continued with offset = last rank.
	Rank        int      `json:"rank"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Domain      string   `json:"domain"`
	Subdomain   string   `json:"subdomain,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Related     []string `json:"related,omitempty"`
	Package     string   `json:"package,omitempty"`
	// Standard says where a declared practice comes from: "project",
	// "user" or "org" (grimoire.toml layers); empty for the rest.
	Standard string  `json:"standard,omitempty"`
	Score    float64 `json:"score"`
}

// rankSkills is skill search as the agent sees it, shared by the MCP tool
// and `grimoire search`: hybrid BM25F ranking of the scope's skills, with the
// project's declared practices preferred, paged by offset and topN.
func rankSkills(queries []string, all []skills.Skill, scope *skillScope, opts search.Options, offset, topN int) []search.Result {
	all = scope.filter(all)
	// A project's declared practices lead among comparable matches; rank a
	// deeper pool first so one just below the page can still surface.
	depth := offset + topN
	if scope.hasDeclaration() && depth < 50 {
		depth = 50
	}
	hits := search.HybridSearch(queries, all, depth, opts)
	scope.prefer(hits)
	if len(hits) > offset+topN {
		hits = hits[:offset+topN]
	}
	if offset >= len(hits) {
		return nil
	}
	return hits[offset:]
}

func toolGrimoireSearchSkills(_ context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) { //nolint:gocritic
	queries := request.GetStringSlice("queries", nil)
	if q := strings.TrimSpace(request.GetString("query", "")); q != "" {
		queries = append([]string{q}, queries...)
	}
	if len(queries) == 0 {
		return mcp.NewToolResultError("query (or queries) is required"), nil
	}
	if len(queries) > mcpSearchQueriesMax {
		return mcp.NewToolResultError(fmt.Sprintf("at most %d queries per call (got %d)", mcpSearchQueriesMax, len(queries))), nil
	}

	topN := int(request.GetFloat("top_n", 10))
	if topN <= 0 || topN > 100 {
		topN = 10
	}
	offset := int(request.GetFloat("offset", 0))
	if offset < 0 {
		offset = 0
	}
	opts := search.Options{
		Domain:    strings.TrimSpace(request.GetString("domain", "")),
		Subdomain: strings.TrimSpace(request.GetString("subdomain", "")),
		Tags:      request.GetStringSlice("tags", nil),
	}

	regs := skills.AllSkillsPackages()
	if len(regs) == 0 {
		return mcp.NewToolResultError("no packages installed — run grimoire_update first"), nil
	}

	all, _, err := skills.ListAllSkillsFromPackages(regs)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	scope := requestScope(request)
	hits := rankSkills(queries, all, scope, opts, offset, topN)
	out := make([]mcpSearchSkillsResult, len(hits))
	for i := range hits {
		h := &hits[i]
		out[i] = mcpSearchSkillsResult{
			Rank:        offset + i + 1,
			Name:        h.Skill.Name,
			Description: h.Skill.Description,
			Domain:      h.Skill.Domain,
			Subdomain:   h.Skill.Subdomain,
			Tags:        h.Skill.Tags,
			Related:     h.Skill.Related,
			Package:     h.Skill.Package,
			Score:       h.Score,
			Standard:    scope.standard(h.Skill.Name),
		}
	}
	return withScopeNote(jsonResult(out))(scope)
}
