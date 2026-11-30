// Package config loads, validates, and resolves ruyi-deck main configuration
// and Dailybuild artifact manifest files.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Supported targets and defaults for V1.0.
const (
	SchemaVersion = 1

	TargetRVA20  = "rva20"
	TargetRVA23  = "rva23"
	TargetX86_64 = "x86_64"

	DefaultTimezone        = "UTC+08:00"
	DefaultRollingLayout   = "creek"
	DefaultArchiveRepoRoot = "anchorage"
	DefaultCurrentLink     = "current"
	DefaultChannel         = "Creek"
	DefaultRetentionDays   = 7
	MinRetentionDays       = 1
	MaxRetentionDays       = 36500
	DefaultManifestFile    = "dailybuild-artifacts.yaml"
)

// SourceType enumerates supported Dailybuild artifact source types.
const (
	SourceTypeStatic        = "static"
	SourceTypeGitHub        = "github"
	SourceTypeGitHubRelease = "github_release"
	SourceTypeRPM           = "rpm"
)

// osExecutable is overridden in tests to verify executable-relative config lookup.
var osExecutable = os.Executable

// DefaultConfigPath returns <executable-dir>/config/config.yaml, falling back
// to config/config.yaml relative to the working directory if os.Executable fails.
func DefaultConfigPath() string {
	exe, err := osExecutable()
	if err != nil {
		return DefaultConfigPathForExecutable("")
	}
	return DefaultConfigPathForExecutable(exe)
}

// DefaultConfigPathForExecutable returns <dir(exePath)>/config/config.yaml,
// falling back to config/config.yaml when exePath is empty.
func DefaultConfigPathForExecutable(exePath string) string {
	if strings.TrimSpace(exePath) == "" {
		return filepath.Join("config", "config.yaml")
	}
	return filepath.Join(filepath.Dir(exePath), "config", "config.yaml")
}

// Config is the validated runtime configuration combining main config and manifest.
type Config struct {
	Version          int
	ConfigPath       string
	ManifestPath     string
	Timezone         string
	Location         *time.Location
	Paths            PathsConfig
	Layout           LayoutConfig
	Targets          map[string]TargetConfig
	Sources          SourcesConfig
	Dailybuild       DailybuildConfig
	Retention        RetentionConfig
	ICP              ICPConfig
	ArtifactManifest string
	Manifest         Manifest
}

// PathsConfig stores resolved absolute management root directories.
type PathsConfig struct {
	RepoRoot     string
	ReleasesRoot string
	ArchiveRoot  string
	StagingRoot  string
}

// LayoutConfig stores configured directory names for managed areas.
type LayoutConfig struct {
	Repo     RepoLayoutConfig
	Releases ReleasesLayoutConfig
	Archive  ArchiveLayoutConfig
}

// RepoLayoutConfig stores repo subdirectory names.
type RepoLayoutConfig struct {
	Rolling string
}

// ReleasesLayoutConfig stores release subdirectory names.
type ReleasesLayoutConfig struct {
	Rolling string
}

// ArchiveLayoutConfig stores archive subdirectory names.
type ArchiveLayoutConfig struct {
	RepoRoot string
	Repo     RepoLayoutConfig
}

// TargetConfig stores per-target enablement and source settings.
type TargetConfig struct {
	Enabled    bool
	Repo       TargetRepoConfig
	Dailybuild TargetDailybuildConfig
}

// TargetRepoConfig stores per-target Rolling Repo settings.
type TargetRepoConfig struct {
	Enabled    bool
	SourcePath string
}

// TargetDailybuildConfig stores per-target Dailybuild settings.
type TargetDailybuildConfig struct {
	Enabled     bool
	OVMFBaseURL string
}

// SourcesConfig stores global Repo and Dailybuild upstream source settings.
type SourcesConfig struct {
	Repo       RepoSourcesConfig
	Dailybuild DailybuildSourcesConfig
}

// RepoSourcesConfig stores Rolling Repo upstream base URL.
type RepoSourcesConfig struct {
	RollingBaseURL string
}

// DailybuildSourcesConfig stores Dailybuild upstream source configuration.
type DailybuildSourcesConfig struct {
	BuildBaseURL  string
	GitHub        GitHubActionsConfig
	GitHubRelease GitHubReleaseConfig
}

// GitHubActionsConfig identifies the GitHub Actions workflow artifact source.
type GitHubActionsConfig struct {
	Owner        string
	Repository   string
	Workflow     string
	ArtifactName string
	Token        string
}

// GitHubReleaseConfig identifies the GitHub Releases source repository.
type GitHubReleaseConfig struct {
	Owner      string
	Repository string
	Token      string
}

// DailybuildConfig stores Dailybuild publishing metadata settings.
type DailybuildConfig struct {
	CurrentLink string
	Channel     string
}

// RetentionConfig stores Dailybuild calendar-day retention settings.
type RetentionConfig struct {
	DailybuildDays int
}

// ICPConfig stores optional ICP filing notice settings rendered in generated
// HTML footers. When Enabled is true, Number must be non-empty; the filing
// link target is fixed in the HTML template and is not configurable.
type ICPConfig struct {
	Enabled bool
	Number  string
}

// Manifest is the validated Dailybuild artifact manifest.
type Manifest struct {
	Version   int
	Artifacts []Artifact
}

// Artifact defines a single Dailybuild artifact across applicable targets.
type Artifact struct {
	ID          string
	Filename    string
	Description string
	Required    bool
	Sources     map[string]ArtifactSource
}

// ArtifactSource defines how an artifact is obtained for one target.
type ArtifactSource struct {
	Type         string
	URL          string
	Path         string
	Match        string
	Package      string
	Architecture string
	InternalPath string
}

// Raw YAML structs used for strict schema decoding.
type rawConfig struct {
	Version          *int                       `yaml:"version"`
	Timezone         *string                    `yaml:"timezone"`
	Paths            rawPathsConfig             `yaml:"paths"`
	Layout           rawLayoutConfig            `yaml:"layout"`
	Targets          map[string]rawTargetConfig `yaml:"targets"`
	Sources          rawSourcesConfig           `yaml:"sources"`
	Dailybuild       rawDailybuildConfig        `yaml:"dailybuild"`
	Retention        rawRetentionConfig         `yaml:"retention"`
	ICP              rawICPConfig               `yaml:"icp"`
	ArtifactManifest *string                    `yaml:"artifact_manifest"`
}

type rawPathsConfig struct {
	RepoRoot     string `yaml:"repo_root"`
	ReleasesRoot string `yaml:"releases_root"`
	ArchiveRoot  string `yaml:"archive_root"`
	StagingRoot  string `yaml:"staging_root"`
}

type rawLayoutConfig struct {
	Repo     rawRepoLayoutConfig     `yaml:"repo"`
	Releases rawReleasesLayoutConfig `yaml:"releases"`
	Archive  rawArchiveLayoutConfig  `yaml:"archive"`
}

type rawRepoLayoutConfig struct {
	Rolling *string `yaml:"rolling"`
}

type rawReleasesLayoutConfig struct {
	Rolling *string `yaml:"rolling"`
}

type rawArchiveLayoutConfig struct {
	RepoRoot *string             `yaml:"repo_root"`
	Repo     rawRepoLayoutConfig `yaml:"repo"`
}

type rawTargetConfig struct {
	Enabled    bool                      `yaml:"enabled"`
	Repo       rawTargetRepoConfig       `yaml:"repo"`
	Dailybuild rawTargetDailybuildConfig `yaml:"dailybuild"`
}

type rawTargetRepoConfig struct {
	Enabled    bool   `yaml:"enabled"`
	SourcePath string `yaml:"source_path"`
}

type rawTargetDailybuildConfig struct {
	Enabled     bool   `yaml:"enabled"`
	OVMFBaseURL string `yaml:"ovmf_base_url"`
}

type rawSourcesConfig struct {
	Repo       rawRepoSourcesConfig       `yaml:"repo"`
	Dailybuild rawDailybuildSourcesConfig `yaml:"dailybuild"`
}

type rawRepoSourcesConfig struct {
	RollingBaseURL string `yaml:"rolling_base_url"`
}

type rawDailybuildSourcesConfig struct {
	BuildBaseURL  string                 `yaml:"build_base_url"`
	GitHub        rawGitHubActionsConfig `yaml:"github"`
	GitHubRelease rawGitHubReleaseConfig `yaml:"github_release"`
}

type rawGitHubActionsConfig struct {
	Owner        string `yaml:"owner"`
	Repository   string `yaml:"repository"`
	Workflow     string `yaml:"workflow"`
	ArtifactName string `yaml:"artifact_name"`
	Token        string `yaml:"token"`
}

type rawGitHubReleaseConfig struct {
	Owner      string `yaml:"owner"`
	Repository string `yaml:"repository"`
	Token      string `yaml:"token"`
}

type rawDailybuildConfig struct {
	CurrentLink *string `yaml:"current_link"`
	Channel     *string `yaml:"channel"`
}

type rawRetentionConfig struct {
	DailybuildDays *int `yaml:"dailybuild_days"`
}

type rawICPConfig struct {
	Enabled *bool   `yaml:"enabled"`
	Number  *string `yaml:"number"`
}

type rawManifest struct {
	Version   *int          `yaml:"version"`
	Artifacts []rawArtifact `yaml:"artifacts"`
}

type rawArtifact struct {
	ID          string                       `yaml:"id"`
	Filename    string                       `yaml:"filename"`
	Description string                       `yaml:"description"`
	Required    *bool                        `yaml:"required"`
	Sources     map[string]rawArtifactSource `yaml:"sources"`
}

type rawArtifactSource struct {
	Type         string `yaml:"type"`
	URL          string `yaml:"url"`
	Path         string `yaml:"path"`
	Match        string `yaml:"match"`
	Package      string `yaml:"package"`
	Architecture string `yaml:"architecture"`
	InternalPath string `yaml:"internal_path"`
}

// Load reads and strictly validates both the main configuration file and its
// referenced Dailybuild artifact manifest.
func Load(configPath string) (*Config, error) {
	if strings.TrimSpace(configPath) == "" {
		return nil, errors.New("config path must not be empty")
	}
	absConfigPath, err := filepath.Abs(configPath)
	if err != nil {
		return nil, fmt.Errorf("resolve config path %q: %w", configPath, err)
	}
	absConfigPath = filepath.Clean(absConfigPath)
	configDir := filepath.Dir(absConfigPath)

	data, err := os.ReadFile(absConfigPath)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", absConfigPath, err)
	}

	var raw rawConfig
	rootNode, err := decodeStrictYAML(data, &raw)
	if err != nil {
		return nil, fmt.Errorf("load config %s: %w", absConfigPath, err)
	}

	cfg, err := buildAndValidateConfig(absConfigPath, configDir, rootNode, &raw)
	if err != nil {
		return nil, fmt.Errorf("validate config %s: %w", absConfigPath, err)
	}

	manifestData, err := os.ReadFile(cfg.ManifestPath)
	if err != nil {
		return nil, fmt.Errorf("read artifact manifest %s: %w", cfg.ManifestPath, err)
	}
	var rawMan rawManifest
	manRoot, err := decodeStrictYAML(manifestData, &rawMan)
	if err != nil {
		return nil, fmt.Errorf("load artifact manifest %s: %w", cfg.ManifestPath, err)
	}
	manifest, err := buildAndValidateManifest(manRoot, &rawMan)
	if err != nil {
		return nil, fmt.Errorf("validate artifact manifest %s: %w", cfg.ManifestPath, err)
	}
	cfg.Manifest = manifest

	if err := validateCrossReferences(cfg); err != nil {
		return nil, fmt.Errorf("validate config and manifest consistency: %w", err)
	}

	return cfg, nil
}

func buildAndValidateConfig(absConfigPath, configDir string, root *yaml.Node, raw *rawConfig) (*Config, error) {
	if raw.Version == nil {
		return nil, errors.New("version must be explicitly set to 1")
	}
	if *raw.Version != SchemaVersion {
		return nil, fmt.Errorf("unsupported config version %d (must be %d)", *raw.Version, SchemaVersion)
	}

	tz, err := optionalNonEmptyString(root, raw.Timezone, DefaultTimezone, "timezone")
	if err != nil {
		return nil, err
	}
	loc, err := ParseTimezone(tz)
	if err != nil {
		return nil, err
	}

	manifestRel, err := optionalNonEmptyString(root, raw.ArtifactManifest, DefaultManifestFile, "artifact_manifest")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(manifestRel) == "" {
		return nil, errors.New("artifact_manifest must not be blank")
	}
	if strings.ContainsRune(manifestRel, '\x00') {
		return nil, errors.New("artifact_manifest must not contain NUL bytes")
	}
	manifestPath := resolveConfigPath(configDir, manifestRel)

	repoRolling, err := optionalSafeName(root, raw.Layout.Repo.Rolling, DefaultRollingLayout, "layout", "repo", "rolling")
	if err != nil {
		return nil, err
	}
	releasesRolling, err := optionalSafeName(root, raw.Layout.Releases.Rolling, DefaultRollingLayout, "layout", "releases", "rolling")
	if err != nil {
		return nil, err
	}
	archiveRepoRoot, err := optionalSafeName(root, raw.Layout.Archive.RepoRoot, DefaultArchiveRepoRoot, "layout", "archive", "repo_root")
	if err != nil {
		return nil, err
	}
	archiveRepoRolling, err := optionalSafeName(root, raw.Layout.Archive.Repo.Rolling, DefaultRollingLayout, "layout", "archive", "repo", "rolling")
	if err != nil {
		return nil, err
	}

	currentLink, err := optionalSafeName(root, raw.Dailybuild.CurrentLink, DefaultCurrentLink, "dailybuild", "current_link")
	if err != nil {
		return nil, err
	}
	if _, err := ParseCanonicalDate(currentLink); err == nil {
		return nil, fmt.Errorf("dailybuild.current_link %q must not be a valid calendar date", currentLink)
	}

	channel, err := optionalNonEmptyString(root, raw.Dailybuild.Channel, DefaultChannel, "dailybuild", "channel")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(channel) == "" {
		return nil, errors.New("dailybuild.channel must not be blank")
	}

	retentionDays := DefaultRetentionDays
	if valNode, ok := lookupYAMLKey(root, "retention", "dailybuild_days"); ok {
		if isYAMLNull(valNode) || raw.Retention.DailybuildDays == nil {
			return nil, errors.New("retention.dailybuild_days must not be null")
		}
		retentionDays = *raw.Retention.DailybuildDays
	}
	if retentionDays < MinRetentionDays || retentionDays > MaxRetentionDays {
		return nil, fmt.Errorf("retention.dailybuild_days %d must be between %d and %d", retentionDays, MinRetentionDays, MaxRetentionDays)
	}

	icp, err := validateICPConfig(root, raw.ICP)
	if err != nil {
		return nil, err
	}

	paths, err := validatePaths(configDir, raw.Paths, releasesRolling)
	if err != nil {
		return nil, err
	}

	if len(raw.Targets) == 0 {
		return nil, errors.New("targets must not be empty")
	}
	targets := make(map[string]TargetConfig, len(raw.Targets))
	for name, rt := range raw.Targets {
		if !IsKnownTarget(name) {
			return nil, fmt.Errorf("unknown target %q (allowed: %s, %s, %s)", name, TargetRVA20, TargetRVA23, TargetX86_64)
		}
		if name == TargetX86_64 && rt.Dailybuild.Enabled {
			return nil, fmt.Errorf("target %q does not support dailybuild", TargetX86_64)
		}
		if rt.Repo.SourcePath != "" {
			if err := ValidateRelativeURLPath(rt.Repo.SourcePath); err != nil {
				return nil, fmt.Errorf("targets.%s.repo.source_path: %w", name, err)
			}
		}
		if rt.Dailybuild.OVMFBaseURL != "" {
			if _, err := ValidateBaseURL(rt.Dailybuild.OVMFBaseURL, true); err != nil {
				return nil, fmt.Errorf("targets.%s.dailybuild.ovmf_base_url: %w", name, err)
			}
		}
		targets[name] = TargetConfig{
			Enabled: rt.Enabled,
			Repo: TargetRepoConfig{
				Enabled:    rt.Repo.Enabled,
				SourcePath: rt.Repo.SourcePath,
			},
			Dailybuild: TargetDailybuildConfig{
				Enabled:     rt.Dailybuild.Enabled,
				OVMFBaseURL: rt.Dailybuild.OVMFBaseURL,
			},
		}
	}

	if raw.Sources.Repo.RollingBaseURL != "" {
		if _, err := ValidateBaseURL(raw.Sources.Repo.RollingBaseURL, false); err != nil {
			return nil, fmt.Errorf("sources.repo.rolling_base_url: %w", err)
		}
	}
	if raw.Sources.Dailybuild.BuildBaseURL != "" {
		if _, err := ValidateBaseURL(raw.Sources.Dailybuild.BuildBaseURL, true); err != nil {
			return nil, fmt.Errorf("sources.dailybuild.build_base_url: %w", err)
		}
	}
	if err := ValidateToken(raw.Sources.Dailybuild.GitHub.Token); err != nil {
		return nil, fmt.Errorf("sources.dailybuild.github.token: %w", err)
	}
	if err := ValidateToken(raw.Sources.Dailybuild.GitHubRelease.Token); err != nil {
		return nil, fmt.Errorf("sources.dailybuild.github_release.token: %w", err)
	}

	// Validate enabled Repo target URLs immediately.
	for _, name := range sortedTargetKeys(targets) {
		t := targets[name]
		if !t.Enabled || !t.Repo.Enabled {
			continue
		}
		if raw.Sources.Repo.RollingBaseURL == "" {
			return nil, fmt.Errorf("sources.repo.rolling_base_url is required for enabled repo target %q", name)
		}
		if t.Repo.SourcePath == "" {
			return nil, fmt.Errorf("targets.%s.repo.source_path is required for enabled repo target %q", name, name)
		}
		if _, err := JoinBaseAndRelativePath(raw.Sources.Repo.RollingBaseURL, t.Repo.SourcePath); err != nil {
			return nil, fmt.Errorf("resolve repo URL for target %q: %w", name, err)
		}
	}

	return &Config{
		Version:      *raw.Version,
		ConfigPath:   absConfigPath,
		ManifestPath: manifestPath,
		Timezone:     tz,
		Location:     loc,
		Paths:        paths,
		Layout: LayoutConfig{
			Repo: RepoLayoutConfig{Rolling: repoRolling},
			Releases: ReleasesLayoutConfig{
				Rolling: releasesRolling,
			},
			Archive: ArchiveLayoutConfig{
				RepoRoot: archiveRepoRoot,
				Repo:     RepoLayoutConfig{Rolling: archiveRepoRolling},
			},
		},
		Targets: targets,
		Sources: SourcesConfig{
			Repo: RepoSourcesConfig{
				RollingBaseURL: raw.Sources.Repo.RollingBaseURL,
			},
			Dailybuild: DailybuildSourcesConfig{
				BuildBaseURL: raw.Sources.Dailybuild.BuildBaseURL,
				GitHub: GitHubActionsConfig{
					Owner:        raw.Sources.Dailybuild.GitHub.Owner,
					Repository:   raw.Sources.Dailybuild.GitHub.Repository,
					Workflow:     raw.Sources.Dailybuild.GitHub.Workflow,
					ArtifactName: raw.Sources.Dailybuild.GitHub.ArtifactName,
					Token:        raw.Sources.Dailybuild.GitHub.Token,
				},
				GitHubRelease: GitHubReleaseConfig{
					Owner:      raw.Sources.Dailybuild.GitHubRelease.Owner,
					Repository: raw.Sources.Dailybuild.GitHubRelease.Repository,
					Token:      raw.Sources.Dailybuild.GitHubRelease.Token,
				},
			},
		},
		Dailybuild: DailybuildConfig{
			CurrentLink: currentLink,
			Channel:     channel,
		},
		Retention: RetentionConfig{
			DailybuildDays: retentionDays,
		},
		ICP:              icp,
		ArtifactManifest: manifestRel,
	}, nil
}

// validateICPConfig validates the optional top-level icp section. It defaults
// to disabled when omitted and requires a non-blank filing number without
// control characters whenever icp.enabled is true.
func validateICPConfig(root *yaml.Node, raw rawICPConfig) (ICPConfig, error) {
	if icpNode, ok := lookupYAMLKey(root, "icp"); ok && isYAMLNull(icpNode) {
		return ICPConfig{}, errors.New("icp must not be null")
	}

	enabled := false
	if enabledNode, ok := lookupYAMLKey(root, "icp", "enabled"); ok {
		if isYAMLNull(enabledNode) || raw.Enabled == nil {
			return ICPConfig{}, errors.New("icp.enabled must not be null")
		}
		enabled = *raw.Enabled
	}

	var number string
	if numberNode, ok := lookupYAMLKey(root, "icp", "number"); ok {
		if isYAMLNull(numberNode) || raw.Number == nil {
			return ICPConfig{}, errors.New("icp.number must not be null")
		}
		if hasControlChars(*raw.Number) {
			return ICPConfig{}, errors.New("icp.number must not contain control characters")
		}
		number = strings.TrimSpace(*raw.Number)
	}

	if enabled && number == "" {
		return ICPConfig{}, errors.New("icp.number is required when icp.enabled is true")
	}

	return ICPConfig{
		Enabled: enabled,
		Number:  number,
	}, nil
}

func validatePaths(configDir string, raw rawPathsConfig, releasesRolling string) (PathsConfig, error) {
	check := func(name, val string) (string, error) {
		if strings.TrimSpace(val) == "" {
			return "", fmt.Errorf("paths.%s is required", name)
		}
		if strings.ContainsRune(val, '\x00') {
			return "", fmt.Errorf("paths.%s must not contain NUL bytes", name)
		}
		resolved := resolveConfigPath(configDir, val)
		if resolved == "/" {
			return "", fmt.Errorf("paths.%s must not be '/'", name)
		}
		return resolved, nil
	}

	repoRoot, err := check("repo_root", raw.RepoRoot)
	if err != nil {
		return PathsConfig{}, err
	}
	releasesRoot, err := check("releases_root", raw.ReleasesRoot)
	if err != nil {
		return PathsConfig{}, err
	}
	archiveRoot, err := check("archive_root", raw.ArchiveRoot)
	if err != nil {
		return PathsConfig{}, err
	}
	stagingRoot, err := check("staging_root", raw.StagingRoot)
	if err != nil {
		return PathsConfig{}, err
	}

	roots := []struct {
		name string
		path string
	}{
		{"repo_root", repoRoot},
		{"releases_root", releasesRoot},
		{"archive_root", archiveRoot},
	}
	for i := 0; i < len(roots); i++ {
		for j := i + 1; j < len(roots); j++ {
			if isSameOrSubpath(roots[i].path, roots[j].path) || isSameOrSubpath(roots[j].path, roots[i].path) {
				return PathsConfig{}, fmt.Errorf("paths.%s (%s) and paths.%s (%s) must not overlap", roots[i].name, roots[i].path, roots[j].name, roots[j].path)
			}
		}
	}

	// Staging cannot contain any managed root, cannot be inside repo_root or archive_root,
	// and cannot equal, contain, or be inside the formal rolling releases directory.
	for _, r := range roots {
		if isSameOrSubpath(stagingRoot, r.path) {
			return PathsConfig{}, fmt.Errorf("paths.staging_root (%s) must not equal or contain paths.%s (%s)", stagingRoot, r.name, r.path)
		}
	}
	if isSameOrSubpath(repoRoot, stagingRoot) {
		return PathsConfig{}, fmt.Errorf("paths.staging_root (%s) must not be inside paths.repo_root (%s)", stagingRoot, repoRoot)
	}
	if isSameOrSubpath(archiveRoot, stagingRoot) {
		return PathsConfig{}, fmt.Errorf("paths.staging_root (%s) must not be inside paths.archive_root (%s)", stagingRoot, archiveRoot)
	}
	rollingReleasesDir := filepath.Join(releasesRoot, releasesRolling)
	if isSameOrSubpath(rollingReleasesDir, stagingRoot) || isSameOrSubpath(stagingRoot, rollingReleasesDir) {
		return PathsConfig{}, fmt.Errorf("paths.staging_root (%s) must be outside formal rolling releases directory (%s)", stagingRoot, rollingReleasesDir)
	}

	return PathsConfig{
		RepoRoot:     repoRoot,
		ReleasesRoot: releasesRoot,
		ArchiveRoot:  archiveRoot,
		StagingRoot:  stagingRoot,
	}, nil
}

func buildAndValidateManifest(root *yaml.Node, raw *rawManifest) (Manifest, error) {
	if raw.Version == nil {
		return Manifest{}, errors.New("manifest version must be explicitly set to 1")
	}
	if *raw.Version != SchemaVersion {
		return Manifest{}, fmt.Errorf("unsupported manifest version %d (must be %d)", *raw.Version, SchemaVersion)
	}
	if len(raw.Artifacts) == 0 {
		return Manifest{}, errors.New("manifest artifacts must not be empty")
	}

	artifactsNode, _ := lookupYAMLKey(root, "artifacts")
	seenIDs := make(map[string]struct{}, len(raw.Artifacts))
	seenFilenames := make(map[string]map[string]string) // target -> expandedFilename -> artifactID
	artifacts := make([]Artifact, 0, len(raw.Artifacts))

	for i, ra := range raw.Artifacts {
		if err := ValidateSafeName(ra.ID); err != nil {
			return Manifest{}, fmt.Errorf("artifacts[%d].id: %w", i, err)
		}
		if _, dup := seenIDs[ra.ID]; dup {
			return Manifest{}, fmt.Errorf("duplicate artifact id %q", ra.ID)
		}
		seenIDs[ra.ID] = struct{}{}

		if strings.TrimSpace(ra.Description) == "" {
			return Manifest{}, fmt.Errorf("artifact %q: description must not be blank", ra.ID)
		}

		// Ensure required was explicitly written and not null.
		if ra.Required == nil {
			return Manifest{}, fmt.Errorf("artifact %q: required must be explicitly set to true or false", ra.ID)
		}
		if artifactsNode != nil && artifactsNode.Kind == yaml.SequenceNode && i < len(artifactsNode.Content) {
			if reqNode, ok := lookupYAMLKey(artifactsNode.Content[i], "required"); !ok || isYAMLNull(reqNode) {
				return Manifest{}, fmt.Errorf("artifact %q: required must be explicitly set to true or false", ra.ID)
			}
		}

		if len(ra.Sources) == 0 {
			return Manifest{}, fmt.Errorf("artifact %q: sources must not be empty", ra.ID)
		}

		sources := make(map[string]ArtifactSource, len(ra.Sources))
		for target, rs := range ra.Sources {
			if !IsDailybuildTarget(target) {
				return Manifest{}, fmt.Errorf("artifact %q: unsupported dailybuild target %q", ra.ID, target)
			}
			expanded, err := ExpandFilename(ra.Filename, "2026-11-12", target)
			if err != nil {
				return Manifest{}, fmt.Errorf("artifact %q (target %s): %w", ra.ID, target, err)
			}
			if seenFilenames[target] == nil {
				seenFilenames[target] = make(map[string]string)
			}
			if prevID, dup := seenFilenames[target][expanded]; dup {
				return Manifest{}, fmt.Errorf("artifact %q duplicates filename %q already used by artifact %q for target %s", ra.ID, expanded, prevID, target)
			}
			seenFilenames[target][expanded] = ra.ID

			src, err := validateArtifactSource(ra.ID, target, rs)
			if err != nil {
				return Manifest{}, err
			}
			sources[target] = src
		}

		artifacts = append(artifacts, Artifact{
			ID:          ra.ID,
			Filename:    ra.Filename,
			Description: ra.Description,
			Required:    *ra.Required,
			Sources:     sources,
		})
	}

	return Manifest{
		Version:   *raw.Version,
		Artifacts: artifacts,
	}, nil
}

func validateArtifactSource(artifactID, target string, rs rawArtifactSource) (ArtifactSource, error) {
	prefix := fmt.Sprintf("artifact %q target %s", artifactID, target)
	switch rs.Type {
	case SourceTypeStatic:
		if rs.Match != "" || rs.Package != "" || rs.Architecture != "" || rs.InternalPath != "" {
			return ArtifactSource{}, fmt.Errorf("%s: static source must only set url or path", prefix)
		}
		if (rs.URL == "" && rs.Path == "") || (rs.URL != "" && rs.Path != "") {
			return ArtifactSource{}, fmt.Errorf("%s: static source must set exactly one of url or path", prefix)
		}
		if rs.URL != "" {
			if _, err := ValidateHTTPURL(rs.URL); err != nil {
				return ArtifactSource{}, fmt.Errorf("%s: url: %w", prefix, err)
			}
		}
		if rs.Path != "" {
			if err := ValidateRelativeURLPath(rs.Path); err != nil {
				return ArtifactSource{}, fmt.Errorf("%s: path: %w", prefix, err)
			}
		}
	case SourceTypeGitHub:
		if rs.URL != "" || rs.Path != "" || rs.Package != "" || rs.Architecture != "" || rs.InternalPath != "" {
			return ArtifactSource{}, fmt.Errorf("%s: github source must only set match", prefix)
		}
		if err := ValidateZIPMatchPattern(rs.Match); err != nil {
			return ArtifactSource{}, fmt.Errorf("%s: %w", prefix, err)
		}
	case SourceTypeGitHubRelease:
		if rs.URL != "" || rs.Path != "" || rs.Package != "" || rs.Architecture != "" || rs.InternalPath != "" {
			return ArtifactSource{}, fmt.Errorf("%s: github_release source must only set match", prefix)
		}
		if err := ValidateReleaseMatchPattern(rs.Match); err != nil {
			return ArtifactSource{}, fmt.Errorf("%s: %w", prefix, err)
		}
	case SourceTypeRPM:
		if rs.URL != "" || rs.Path != "" || rs.Match != "" {
			return ArtifactSource{}, fmt.Errorf("%s: rpm source must only set package, architecture, and internal_path", prefix)
		}
		if err := ValidateRPMToken("package", rs.Package); err != nil {
			return ArtifactSource{}, fmt.Errorf("%s: %w", prefix, err)
		}
		if err := ValidateRPMToken("architecture", rs.Architecture); err != nil {
			return ArtifactSource{}, fmt.Errorf("%s: %w", prefix, err)
		}
		if err := ValidateRPMInternalPath(rs.InternalPath); err != nil {
			return ArtifactSource{}, fmt.Errorf("%s: %w", prefix, err)
		}
	default:
		return ArtifactSource{}, fmt.Errorf("%s: unsupported source type %q", prefix, rs.Type)
	}

	return ArtifactSource{
		Type:         rs.Type,
		URL:          rs.URL,
		Path:         rs.Path,
		Match:        rs.Match,
		Package:      rs.Package,
		Architecture: rs.Architecture,
		InternalPath: rs.InternalPath,
	}, nil
}

func validateCrossReferences(cfg *Config) error {
	var usesStaticPath, usesGitHub, usesGitHubRelease bool
	targetArtifactCount := make(map[string]int)
	targetUsesRPM := make(map[string]bool)

	for _, art := range cfg.Manifest.Artifacts {
		for target, src := range art.Sources {
			targetArtifactCount[target]++
			switch src.Type {
			case SourceTypeStatic:
				if src.Path != "" {
					usesStaticPath = true
					if cfg.Sources.Dailybuild.BuildBaseURL == "" {
						return fmt.Errorf("sources.dailybuild.build_base_url is required by static path artifact %q (target %s)", art.ID, target)
					}
					if _, err := JoinBaseAndRelativePath(cfg.Sources.Dailybuild.BuildBaseURL, src.Path); err != nil {
						return fmt.Errorf("artifact %q (target %s): %w", art.ID, target, err)
					}
				}
			case SourceTypeGitHub:
				usesGitHub = true
			case SourceTypeGitHubRelease:
				usesGitHubRelease = true
			case SourceTypeRPM:
				targetUsesRPM[target] = true
			}
		}
	}

	if usesStaticPath && cfg.Sources.Dailybuild.BuildBaseURL == "" {
		return errors.New("sources.dailybuild.build_base_url is required")
	}

	if usesGitHub {
		gh := cfg.Sources.Dailybuild.GitHub
		if err := ValidateGitHubSlug("sources.dailybuild.github.owner", gh.Owner); err != nil {
			return err
		}
		if err := ValidateGitHubSlug("sources.dailybuild.github.repository", gh.Repository); err != nil {
			return err
		}
		if err := ValidateGitHubSlug("sources.dailybuild.github.workflow", gh.Workflow); err != nil {
			return err
		}
		if strings.TrimSpace(gh.ArtifactName) == "" || hasControlChars(gh.ArtifactName) {
			return errors.New("sources.dailybuild.github.artifact_name must be a non-empty string without control characters")
		}
	}

	if usesGitHubRelease {
		gr := cfg.Sources.Dailybuild.GitHubRelease
		if err := ValidateGitHubSlug("sources.dailybuild.github_release.owner", gr.Owner); err != nil {
			return err
		}
		if err := ValidateGitHubSlug("sources.dailybuild.github_release.repository", gr.Repository); err != nil {
			return err
		}
	}

	for _, name := range cfg.EnabledDailybuildTargets() {
		if targetArtifactCount[name] == 0 {
			return fmt.Errorf("enabled dailybuild target %q has no artifacts defined in manifest", name)
		}
		if targetUsesRPM[name] && cfg.Targets[name].Dailybuild.OVMFBaseURL == "" {
			return fmt.Errorf("targets.%s.dailybuild.ovmf_base_url is required by rpm artifact(s) for target %q", name, name)
		}
	}

	return nil
}

func optionalNonEmptyString(root *yaml.Node, val *string, def string, path ...string) (string, error) {
	node, ok := lookupYAMLKey(root, path...)
	if !ok {
		return def, nil
	}
	if isYAMLNull(node) || val == nil || *val == "" {
		return "", fmt.Errorf("%s must not be empty or null", strings.Join(path, "."))
	}
	return *val, nil
}

func optionalSafeName(root *yaml.Node, val *string, def string, path ...string) (string, error) {
	s, err := optionalNonEmptyString(root, val, def, path...)
	if err != nil {
		return "", err
	}
	if err := ValidateSafeName(s); err != nil {
		return "", fmt.Errorf("%s: %w", strings.Join(path, "."), err)
	}
	return s, nil
}

func resolveConfigPath(configDir, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Clean(filepath.Join(configDir, p))
}

// IsKnownTarget reports whether name is one of the V1.0 supported targets.
func IsKnownTarget(name string) bool {
	return name == TargetRVA20 || name == TargetRVA23 || name == TargetX86_64
}

// IsDailybuildTarget reports whether name is supported by Dailybuild in V1.0.
func IsDailybuildTarget(name string) bool {
	return name == TargetRVA20 || name == TargetRVA23
}

// EnabledRepoTargets returns all targets enabled for Rolling Repo workflows, sorted by name.
func (c *Config) EnabledRepoTargets() []string {
	var out []string
	for name, t := range c.Targets {
		if t.Enabled && t.Repo.Enabled {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// EnabledDailybuildTargets returns all targets enabled for Dailybuild workflows, sorted by name.
func (c *Config) EnabledDailybuildTargets() []string {
	var out []string
	for name, t := range c.Targets {
		if IsDailybuildTarget(name) && t.Enabled && t.Dailybuild.Enabled {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// SelectRepoTargets resolves --target for repo commands and returns a sorted list.
func (c *Config) SelectRepoTargets(targetFlag string, flagChanged bool) ([]string, error) {
	return c.selectTargets(targetFlag, flagChanged, false)
}

// SelectDailybuildTargets resolves --target for dailybuild commands and returns a sorted list.
func (c *Config) SelectDailybuildTargets(targetFlag string, flagChanged bool) ([]string, error) {
	return c.selectTargets(targetFlag, flagChanged, true)
}

func (c *Config) selectTargets(targetFlag string, flagChanged bool, dailybuild bool) ([]string, error) {
	workflow := "repo"
	enabled := c.EnabledRepoTargets()
	if dailybuild {
		workflow = "dailybuild"
		enabled = c.EnabledDailybuildTargets()
	}

	if !flagChanged {
		if len(enabled) == 0 {
			return nil, fmt.Errorf("no enabled targets configured for %s workflow", workflow)
		}
		return enabled, nil
	}

	if targetFlag == "" {
		return nil, errors.New("--target must not be empty")
	}

	parts := strings.Split(targetFlag, ",")
	seen := make(map[string]struct{}, len(parts))
	selected := make([]string, 0, len(parts))
	for _, rawName := range parts {
		if rawName == "" || strings.TrimSpace(rawName) != rawName {
			return nil, fmt.Errorf("invalid target entry %q in --target %q", rawName, targetFlag)
		}
		if !IsKnownTarget(rawName) {
			return nil, fmt.Errorf("unknown target %q", rawName)
		}
		if dailybuild && !IsDailybuildTarget(rawName) {
			return nil, fmt.Errorf("target %q is not supported by dailybuild", rawName)
		}
		if _, dup := seen[rawName]; dup {
			return nil, fmt.Errorf("duplicate target %q in --target", rawName)
		}
		seen[rawName] = struct{}{}

		t, ok := c.Targets[rawName]
		if !ok || !t.Enabled {
			return nil, fmt.Errorf("target %q is disabled in configuration", rawName)
		}
		if dailybuild && !t.Dailybuild.Enabled {
			return nil, fmt.Errorf("target %q is disabled for dailybuild in configuration", rawName)
		}
		if !dailybuild && !t.Repo.Enabled {
			return nil, fmt.Errorf("target %q is disabled for repo in configuration", rawName)
		}
		selected = append(selected, rawName)
	}

	if len(selected) == 0 {
		return nil, fmt.Errorf("no targets selected for %s workflow", workflow)
	}
	sort.Strings(selected)
	return selected, nil
}

// RepoTargetURL returns the resolved upstream Rolling Repo URL for target.
func (c *Config) RepoTargetURL(target string) (string, error) {
	t, ok := c.Targets[target]
	if !ok {
		return "", fmt.Errorf("unknown target %q", target)
	}
	return JoinBaseAndRelativePath(c.Sources.Repo.RollingBaseURL, t.Repo.SourcePath)
}

// ResolveStaticArtifactURL returns the resolved HTTP(S) URL for a static artifact source.
func (c *Config) ResolveStaticArtifactURL(src ArtifactSource) (string, error) {
	if src.Type != SourceTypeStatic {
		return "", fmt.Errorf("source type is %q, not static", src.Type)
	}
	if src.URL != "" {
		return src.URL, nil
	}
	return JoinBaseAndRelativePath(c.Sources.Dailybuild.BuildBaseURL, src.Path)
}

// RollingRepoDir returns <repo_root>/<layout.repo.rolling>.
func (c *Config) RollingRepoDir() string {
	return filepath.Join(c.Paths.RepoRoot, c.Layout.Repo.Rolling)
}

// RollingArchiveDir returns <archive_root>/<layout.archive.repo_root>/<layout.archive.repo.rolling>.
func (c *Config) RollingArchiveDir() string {
	return filepath.Join(c.Paths.ArchiveRoot, c.Layout.Archive.RepoRoot, c.Layout.Archive.Repo.Rolling)
}

// RollingReleasesDir returns <releases_root>/<layout.releases.rolling>.
func (c *Config) RollingReleasesDir() string {
	return filepath.Join(c.Paths.ReleasesRoot, c.Layout.Releases.Rolling)
}

// ArtifactsForTarget returns all manifest artifacts applicable to target in manifest order.
func (c *Config) ArtifactsForTarget(target string) []Artifact {
	var list []Artifact
	for _, art := range c.Manifest.Artifacts {
		if _, ok := art.Sources[target]; ok {
			list = append(list, art)
		}
	}
	return list
}

func sortedTargetKeys(m map[string]TargetConfig) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
