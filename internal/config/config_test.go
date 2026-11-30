package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLoadSampleConfigAndManifest(t *testing.T) {
	samplePath := filepath.Join("..", "..", "config", "config.sample.yaml")
	cfg, err := Load(samplePath)
	if err != nil {
		t.Fatalf("Load sample config failed: %v", err)
	}

	if cfg.Timezone != "UTC+08:00" {
		t.Errorf("Timezone = %q, want UTC+08:00", cfg.Timezone)
	}
	if cfg.Layout.Repo.Rolling != "creek" || cfg.Layout.Releases.Rolling != "creek" {
		t.Errorf("unexpected rolling layout: %+v", cfg.Layout)
	}
	if cfg.Layout.Archive.RepoRoot != "anchorage" || cfg.Layout.Archive.Repo.Rolling != "creek" {
		t.Errorf("unexpected archive layout: %+v", cfg.Layout.Archive)
	}
	if cfg.Dailybuild.CurrentLink != "current" || cfg.Dailybuild.Channel != "Creek" {
		t.Errorf("unexpected dailybuild config: %+v", cfg.Dailybuild)
	}
	if cfg.Retention.DailybuildDays != 7 {
		t.Errorf("DailybuildDays = %d, want 7", cfg.Retention.DailybuildDays)
	}
	if cfg.ICP.Enabled || cfg.ICP.Number != "" {
		t.Errorf("sample config ICP = %+v, want disabled with empty number", cfg.ICP)
	}
	if cfg.Sources.Dailybuild.GitHub.Token != "" || cfg.Sources.Dailybuild.GitHubRelease.Token != "" {
		t.Fatal("sample config tokens must remain empty")
	}
	if len(cfg.Manifest.Artifacts) != 13 {
		t.Fatalf("sample manifest artifact count = %d, want 13", len(cfg.Manifest.Artifacts))
	}

	// Verify openruyi:/mkosi/... colon path resolves cleanly under build_base_url.
	rootfsSrc := cfg.Manifest.Artifacts[0].Sources[TargetRVA20]
	resolved, err := cfg.ResolveStaticArtifactURL(rootfsSrc)
	if err != nil {
		t.Fatalf("ResolveStaticArtifactURL failed: %v", err)
	}
	wantURL := "https://images.example.org/openruyi:/mkosi/rva20/openruyi-rootfs_riscv64.tar"
	if resolved != wantURL {
		t.Errorf("resolved static URL = %q, want %q", resolved, wantURL)
	}

	// Verify repo target URLs.
	rva23URL, err := cfg.RepoTargetURL(TargetRVA23)
	if err != nil {
		t.Fatalf("RepoTargetURL(rva23) failed: %v", err)
	}
	if rva23URL != "https://repo.example.org/openruyi/riscv64" {
		t.Errorf("rva23 repo URL = %q, want https://repo.example.org/openruyi/riscv64", rva23URL)
	}
}

func TestLoadFixtureAndDefaults(t *testing.T) {
	fixturePath := filepath.Join("..", "testdata", "valid-config.yaml")
	cfg, err := Load(fixturePath)
	if err != nil {
		t.Fatalf("Load fixture failed: %v", err)
	}

	absDir, _ := filepath.Abs(filepath.Join("..", "testdata"))
	if cfg.Paths.RepoRoot != filepath.Join(absDir, "data", "boat") {
		t.Errorf("RepoRoot = %q, want relative to config dir", cfg.Paths.RepoRoot)
	}
	if cfg.Layout.Repo.Rolling != DefaultRollingLayout {
		t.Errorf("default Layout.Repo.Rolling = %q, want %q", cfg.Layout.Repo.Rolling, DefaultRollingLayout)
	}
	if cfg.Layout.Archive.RepoRoot != DefaultArchiveRepoRoot {
		t.Errorf("default Layout.Archive.RepoRoot = %q, want %q", cfg.Layout.Archive.RepoRoot, DefaultArchiveRepoRoot)
	}
	if cfg.Dailybuild.CurrentLink != DefaultCurrentLink || cfg.Dailybuild.Channel != DefaultChannel {
		t.Errorf("default Dailybuild = %+v", cfg.Dailybuild)
	}
	if cfg.Retention.DailybuildDays != DefaultRetentionDays {
		t.Errorf("default Retention = %d, want %d", cfg.Retention.DailybuildDays, DefaultRetentionDays)
	}
	if cfg.ICP.Enabled || cfg.ICP.Number != "" {
		t.Errorf("default ICP = %+v, want disabled with empty number", cfg.ICP)
	}
	if cfg.Location.String() != "Asia/Taipei" {
		t.Errorf("Location = %q, want Asia/Taipei", cfg.Location.String())
	}
}

func TestStrictYAMLRejections(t *testing.T) {
	baseManifest := `version: 1
artifacts:
  - id: rootfs
    filename: "openRuyi-{date}-rootfs.tar"
    description: "rootfs"
    required: true
    sources:
      rva20:
        type: static
        url: "https://example.invalid/rva20.tar"
`
	baseConfig := `version: 1
paths:
  repo_root: /srv/boat
  releases_root: /srv/releases
  archive_root: /srv/archive
  staging_root: /srv/releases/.staging
targets:
  rva20:
    enabled: true
    repo:
      enabled: true
      source_path: rva20
    dailybuild:
      enabled: true
sources:
  repo:
    rolling_base_url: "https://example.invalid/repo/"
`

	cases := []struct {
		name     string
		cfgYAML  string
		manYAML  string
		wantText string
	}{
		{
			name:     "unknown field in config",
			cfgYAML:  baseConfig + "extra_unknown: true\n",
			manYAML:  baseManifest,
			wantText: "extra_unknown",
		},
		{
			name: "token_env rejected by schema",
			cfgYAML: baseConfig + `  dailybuild:
    github:
      token_env: GITHUB_TOKEN
`,
			manYAML:  baseManifest,
			wantText: "token_env",
		},
		{
			name:     "duplicate key in config",
			cfgYAML:  baseConfig + "version: 1\n",
			manYAML:  baseManifest,
			wantText: "duplicate YAML key",
		},
		{
			name:     "multiple YAML documents",
			cfgYAML:  baseConfig + "---\nversion: 1\n",
			manYAML:  baseManifest,
			wantText: "multiple YAML documents",
		},
		{
			name:     "explicit empty timezone",
			cfgYAML:  baseConfig + "timezone: \"\"\n",
			manYAML:  baseManifest,
			wantText: "timezone",
		},
		{
			name:     "Local timezone rejected",
			cfgYAML:  baseConfig + "timezone: Local\n",
			manYAML:  baseManifest,
			wantText: "Local",
		},
		{
			name:     "explicit empty artifact_manifest",
			cfgYAML:  baseConfig + "artifact_manifest: \"\"\n",
			manYAML:  baseManifest,
			wantText: "artifact_manifest",
		},
		{
			name:     "current_link as valid date rejected",
			cfgYAML:  baseConfig + "dailybuild:\n  current_link: \"2026-11-12\"\n",
			manYAML:  baseManifest,
			wantText: "calendar date",
		},
		{
			name:     "blank channel rejected",
			cfgYAML:  baseConfig + "dailybuild:\n  channel: \"   \"\n",
			manYAML:  baseManifest,
			wantText: "channel",
		},
		{
			name:     "retention out of bounds",
			cfgYAML:  baseConfig + "retention:\n  dailybuild_days: 0\n",
			manYAML:  baseManifest,
			wantText: "dailybuild_days",
		},
		{
			name:     "retention exceeds max",
			cfgYAML:  baseConfig + "retention:\n  dailybuild_days: 36501\n",
			manYAML:  baseManifest,
			wantText: "dailybuild_days",
		},
		{
			name:     "icp null rejected",
			cfgYAML:  baseConfig + "icp: null\n",
			manYAML:  baseManifest,
			wantText: "icp must not be null",
		},
		{
			name:     "icp enabled null rejected",
			cfgYAML:  baseConfig + "icp:\n  enabled: null\n",
			manYAML:  baseManifest,
			wantText: "icp.enabled must not be null",
		},
		{
			name:     "icp enabled without number rejected",
			cfgYAML:  baseConfig + "icp:\n  enabled: true\n",
			manYAML:  baseManifest,
			wantText: "icp.number is required",
		},
		{
			name:     "icp enabled with empty number rejected",
			cfgYAML:  baseConfig + "icp:\n  enabled: true\n  number: \"\"\n",
			manYAML:  baseManifest,
			wantText: "icp.number is required",
		},
		{
			name:     "icp enabled with blank number rejected",
			cfgYAML:  baseConfig + "icp:\n  enabled: true\n  number: \"   \"\n",
			manYAML:  baseManifest,
			wantText: "icp.number is required",
		},
		{
			name:     "icp number null rejected",
			cfgYAML:  baseConfig + "icp:\n  enabled: false\n  number: null\n",
			manYAML:  baseManifest,
			wantText: "icp.number must not be null",
		},
		{
			name:     "icp number with control char rejected",
			cfgYAML:  baseConfig + "icp:\n  enabled: true\n  number: \"line1\\nline2\"\n",
			manYAML:  baseManifest,
			wantText: "control characters",
		},
		{
			name:     "icp unknown url field rejected",
			cfgYAML:  baseConfig + "icp:\n  enabled: true\n  number: \"京ICP备00000000号-1\"\n  url: \"https://example.invalid/\"\n",
			manYAML:  baseManifest,
			wantText: "url",
		},
		{
			name:     "overlapping repo and releases roots",
			cfgYAML:  strings.Replace(baseConfig, "releases_root: /srv/releases", "releases_root: /srv/boat/releases", 1),
			manYAML:  baseManifest,
			wantText: "overlap",
		},
		{
			name:     "staging inside rolling releases dir",
			cfgYAML:  strings.Replace(baseConfig, "staging_root: /srv/releases/.staging", "staging_root: /srv/releases/creek/.staging", 1),
			manYAML:  baseManifest,
			wantText: "staging_root",
		},
		{
			name:     "staging contains releases root",
			cfgYAML:  strings.Replace(baseConfig, "staging_root: /srv/releases/.staging", "staging_root: /srv", 1),
			manYAML:  baseManifest,
			wantText: "staging_root",
		},
		{
			name:     "root slash path rejected",
			cfgYAML:  strings.Replace(baseConfig, "archive_root: /srv/archive", "archive_root: /", 1),
			manYAML:  baseManifest,
			wantText: "must not be '/'",
		},
		{
			name: "x86_64 dailybuild enabled rejected",
			cfgYAML: baseConfig + `  x86_64:
    enabled: true
    dailybuild:
      enabled: true
`,
			manYAML:  baseManifest,
			wantText: "x86_64",
		},
		{
			name: "token with space rejected",
			cfgYAML: baseConfig + `  dailybuild:
    github:
      token: "ghp_bad token"
`,
			manYAML:  baseManifest,
			wantText: "token",
		},
		{
			name:     "token with newline rejected",
			cfgYAML:  baseConfig + "  dailybuild:\n    github_release:\n      token: \"ghp_line1\\nline2\"\n",
			manYAML:  baseManifest,
			wantText: "token",
		},
		{
			name:    "manifest missing required bool",
			cfgYAML: baseConfig,
			manYAML: `version: 1
artifacts:
  - id: rootfs
    filename: "openRuyi-{date}-rootfs.tar"
    description: "rootfs"
    sources:
      rva20:
        type: static
        url: "https://example.invalid/rva20.tar"
`,
			wantText: "required",
		},
		{
			name:    "manifest reserved filename SHA256SUMS",
			cfgYAML: baseConfig,
			manYAML: `version: 1
artifacts:
  - id: sums
    filename: "SHA256SUMS"
    description: "bad"
    required: true
    sources:
      rva20:
        type: static
        url: "https://example.invalid/a"
`,
			wantText: "reserved",
		},
		{
			name:    "manifest unknown placeholder",
			cfgYAML: baseConfig,
			manYAML: `version: 1
artifacts:
  - id: bad
    filename: "openRuyi-{arch}.tar"
    description: "bad"
    required: true
    sources:
      rva20:
        type: static
        url: "https://example.invalid/a"
`,
			wantText: "unknown placeholder",
		},
		{
			name:    "manifest duplicate filename for same target",
			cfgYAML: baseConfig,
			manYAML: `version: 1
artifacts:
  - id: a
    filename: "same.tar"
    description: "a"
    required: true
    sources:
      rva20:
        type: static
        url: "https://example.invalid/a"
  - id: b
    filename: "same.tar"
    description: "b"
    required: false
    sources:
      rva20:
        type: static
        url: "https://example.invalid/b"
`,
			wantText: "duplicates filename",
		},
		{
			name:    "manifest github_release match with slash rejected",
			cfgYAML: baseConfig,
			manYAML: `version: 1
artifacts:
  - id: iso
    filename: "server.iso"
    description: "iso"
    required: true
    sources:
      rva20:
        type: github_release
        match: "dir/*.iso"
`,
			wantText: "filename only",
		},
		{
			name:    "manifest static mixed url and path rejected",
			cfgYAML: baseConfig,
			manYAML: `version: 1
artifacts:
  - id: a
    filename: "a.tar"
    description: "a"
    required: true
    sources:
      rva20:
        type: static
        url: "https://example.invalid/a"
        path: "rel/a"
`,
			wantText: "exactly one of url or path",
		},
		{
			name:    "manifest static embedded credentials rejected",
			cfgYAML: baseConfig,
			manYAML: `version: 1
artifacts:
  - id: a
    filename: "a.tar"
    description: "a"
    required: true
    sources:
      rva20:
        type: static
        url: "https://user:pass@example.invalid/a"
`,
			wantText: "credentials",
		},
		{
			name:    "manifest rpm path traversal rejected",
			cfgYAML: baseConfig,
			manYAML: `version: 1
artifacts:
  - id: fw
    filename: "fw.fd"
    description: "fw"
    required: false
    sources:
      rva20:
        type: rpm
        package: ovmf
        architecture: riscv64
        internal_path: "../etc/passwd"
`,
			wantText: "internal_path",
		},
		{
			name:     "manifest duplicate key rejected",
			cfgYAML:  baseConfig,
			manYAML:  baseManifest + "version: 1\n",
			wantText: "duplicate YAML key",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfgPath := filepath.Join(dir, "config.yaml")
			manPath := filepath.Join(dir, DefaultManifestFile)
			if err := os.WriteFile(cfgPath, []byte(tc.cfgYAML), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(manPath, []byte(tc.manYAML), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(cfgPath)
			if err == nil {
				t.Fatalf("expected Load error containing %q, got nil", tc.wantText)
			}
			if !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("Load error = %q, want substring %q", err.Error(), tc.wantText)
			}
		})
	}
}

func TestParseTimezoneAndCanonicalDate(t *testing.T) {
	for _, tz := range []string{"UTC+08:00", "UTC-05:30", "Asia/Taipei", "UTC"} {
		if _, err := ParseTimezone(tz); err != nil {
			t.Errorf("ParseTimezone(%q) unexpected error: %v", tz, err)
		}
	}
	for _, tz := range []string{"", "Local", "UTC+8:00", "UTC+24:00", "UTC+08:60", "Invalid/Zone", " UTC+08:00"} {
		if _, err := ParseTimezone(tz); err == nil {
			t.Errorf("ParseTimezone(%q) expected error, got nil", tz)
		}
	}

	for _, d := range []string{"2026-11-12", "2024-02-29", "0001-01-01"} {
		if _, err := ParseCanonicalDate(d); err != nil {
			t.Errorf("ParseCanonicalDate(%q) unexpected error: %v", d, err)
		}
	}
	for _, d := range []string{"", "2026-2-3", "2026-02-29", "0000-01-01", "2026-13-01", "2026-11-12 "} {
		if _, err := ParseCanonicalDate(d); err == nil {
			t.Errorf("ParseCanonicalDate(%q) expected error, got nil", d)
		}
	}
}

func TestTargetSelectionAndSorting(t *testing.T) {
	cfg := &Config{
		Targets: map[string]TargetConfig{
			TargetRVA23:  {Enabled: true, Repo: TargetRepoConfig{Enabled: true}, Dailybuild: TargetDailybuildConfig{Enabled: true}},
			TargetRVA20:  {Enabled: true, Repo: TargetRepoConfig{Enabled: true}, Dailybuild: TargetDailybuildConfig{Enabled: true}},
			TargetX86_64: {Enabled: true, Repo: TargetRepoConfig{Enabled: true}, Dailybuild: TargetDailybuildConfig{Enabled: false}},
		},
	}

	// Default repo targets are sorted.
	got, err := cfg.SelectRepoTargets("", false)
	if err != nil {
		t.Fatalf("SelectRepoTargets default: %v", err)
	}
	if !reflect.DeepEqual(got, []string{TargetRVA20, TargetRVA23, TargetX86_64}) {
		t.Fatalf("default repo targets = %v", got)
	}

	// Explicit target order is normalized to alphabetical order.
	got, err = cfg.SelectDailybuildTargets("rva23,rva20", true)
	if err != nil {
		t.Fatalf("SelectDailybuildTargets: %v", err)
	}
	if !reflect.DeepEqual(got, []string{TargetRVA20, TargetRVA23}) {
		t.Fatalf("selected dailybuild targets = %v, want [rva20 rva23]", got)
	}

	for _, bad := range []string{"", "x86_64", "unknown", "rva20,rva20", "rva20,", ",rva23", " rva20"} {
		if _, err := cfg.SelectDailybuildTargets(bad, true); err == nil {
			t.Errorf("SelectDailybuildTargets(%q) expected error, got nil", bad)
		}
	}
}

func TestLoadICPConfig(t *testing.T) {
	baseManifest := `version: 1
artifacts:
  - id: rootfs
    filename: "openRuyi-{date}-rootfs.tar"
    description: "rootfs"
    required: true
    sources:
      rva20:
        type: static
        url: "https://example.invalid/rva20.tar"
`
	baseConfig := `version: 1
paths:
  repo_root: /srv/boat
  releases_root: /srv/releases
  archive_root: /srv/archive
  staging_root: /srv/releases/.staging
targets:
  rva20:
    enabled: true
    repo:
      enabled: true
      source_path: rva20
    dailybuild:
      enabled: true
sources:
  repo:
    rolling_base_url: "https://example.invalid/repo/"
`

	cases := []struct {
		name        string
		icpYAML     string
		wantEnabled bool
		wantNumber  string
	}{
		{
			name:        "empty icp mapping defaults to disabled",
			icpYAML:     "icp: {}\n",
			wantEnabled: false,
			wantNumber:  "",
		},
		{
			name:        "disabled without number",
			icpYAML:     "icp:\n  enabled: false\n",
			wantEnabled: false,
			wantNumber:  "",
		},
		{
			name:        "disabled preserves configured number",
			icpYAML:     "icp:\n  enabled: false\n  number: \"京ICP备00000000号-1\"\n",
			wantEnabled: false,
			wantNumber:  "京ICP备00000000号-1",
		},
		{
			name:        "enabled trims surrounding spaces",
			icpYAML:     "icp:\n  enabled: true\n  number: \"  京ICP备00000000号-1  \"\n",
			wantEnabled: true,
			wantNumber:  "京ICP备00000000号-1",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfgPath := filepath.Join(dir, "config.yaml")
			manPath := filepath.Join(dir, DefaultManifestFile)
			if err := os.WriteFile(cfgPath, []byte(baseConfig+tc.icpYAML), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(manPath, []byte(baseManifest), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(cfgPath)
			if err != nil {
				t.Fatalf("Load failed: %v", err)
			}
			if cfg.ICP.Enabled != tc.wantEnabled || cfg.ICP.Number != tc.wantNumber {
				t.Errorf("cfg.ICP = %+v, want {Enabled:%v Number:%q}", cfg.ICP, tc.wantEnabled, tc.wantNumber)
			}
		})
	}
}
