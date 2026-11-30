package dailybuild

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openRuyi-Project/ruyi-deck/internal/config"
	"github.com/openRuyi-Project/ruyi-deck/internal/process"
)

type depRunner struct {
	missing map[string]bool
}

func (d *depRunner) LookPath(file string) (string, error) {
	if d.missing[file] {
		return "", errors.New("not found")
	}
	return "/usr/bin/" + file, nil
}

func (d *depRunner) Run(_ context.Context, _ process.Spec) error {
	return nil
}

func newDailybuildTestConfig(t *testing.T, baseURL string, opts ...func(*config.Config)) *config.Config {
	t.Helper()
	root := t.TempDir()
	loc, err := config.ParseTimezone("UTC+08:00")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Version:  1,
		Timezone: "UTC+08:00",
		Location: loc,
		Paths: config.PathsConfig{
			RepoRoot:     filepath.Join(root, "boat"),
			ReleasesRoot: filepath.Join(root, "releases"),
			ArchiveRoot:  filepath.Join(root, "archive"),
			StagingRoot:  filepath.Join(root, "releases", ".staging"),
		},
		Layout: config.LayoutConfig{
			Repo:     config.RepoLayoutConfig{Rolling: "creek"},
			Releases: config.ReleasesLayoutConfig{Rolling: "creek"},
			Archive:  config.ArchiveLayoutConfig{RepoRoot: "anchorage", Repo: config.RepoLayoutConfig{Rolling: "creek"}},
		},
		Targets: map[string]config.TargetConfig{
			config.TargetRVA20: {
				Enabled:    true,
				Dailybuild: config.TargetDailybuildConfig{Enabled: true},
			},
			config.TargetRVA23: {
				Enabled:    true,
				Dailybuild: config.TargetDailybuildConfig{Enabled: true},
			},
			config.TargetX86_64: {
				Enabled:    true,
				Repo:       config.TargetRepoConfig{Enabled: true},
				Dailybuild: config.TargetDailybuildConfig{Enabled: false},
			},
		},
		Sources: config.SourcesConfig{
			Dailybuild: config.DailybuildSourcesConfig{
				BuildBaseURL: baseURL + "/",
			},
		},
		Dailybuild: config.DailybuildConfig{
			CurrentLink: "current",
			Channel:     "Creek",
		},
		Retention: config.RetentionConfig{
			DailybuildDays: 7,
		},
		Manifest: config.Manifest{
			Version: 1,
			Artifacts: []config.Artifact{
				{
					ID:          "rootfs",
					Filename:    "openRuyi-{date}-rootfs.tar",
					Description: "Container Edition (rootfs)",
					Required:    true,
					Sources: map[string]config.ArtifactSource{
						config.TargetRVA20: {Type: config.SourceTypeStatic, Path: "rva20/rootfs.tar"},
						config.TargetRVA23: {Type: config.SourceTypeStatic, Path: "rva23/rootfs.tar"},
					},
				},
				{
					ID:          "optional-extra",
					Filename:    "openRuyi-{date}-extra.bin",
					Description: "Optional Extra Artifact",
					Required:    false,
					Sources: map[string]config.ArtifactSource{
						config.TargetRVA20: {Type: config.SourceTypeStatic, Path: "rva20/extra.bin"},
						config.TargetRVA23: {Type: config.SourceTypeStatic, Path: "rva23/extra.bin"},
					},
				},
			},
		},
	}
	for _, fn := range opts {
		fn(cfg)
	}
	return cfg
}

func TestDailybuildPartialPublishSupplementIndexRefreshAndChecksums(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rva23/rootfs.tar":
			_, _ = w.Write([]byte("rva23-rootfs"))
		case "/rva20/rootfs.tar":
			_, _ = w.Write([]byte("rva20-rootfs"))
		case "/rva20/extra.bin":
			_, _ = w.Write([]byte("rva20-extra"))
		default:
			// rva23/extra.bin intentionally returns 404 to verify optional missing behavior.
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := newDailybuildTestConfig(t, srv.URL)
	fixedNow := func() time.Time { return time.Date(2026, 11, 12, 10, 0, 0, 0, cfg.Location) }

	// Step 1: Publish only rva23.
	var out1 bytes.Buffer
	err := Create(context.Background(), Options{
		Config:     cfg,
		Targets:    []string{config.TargetRVA23},
		Date:       "2026-11-12",
		HTTPClient: srv.Client(),
		Now:        fixedNow,
		Out:        &out1,
	})
	if err != nil {
		t.Fatalf("Create rva23 failed: %v", err)
	}

	if !strings.Contains(out1.String(), "Warning: Dailybuild 2026-11-12 is incomplete.\nMissing targets: rva20") {
		t.Errorf("expected incomplete release warning for rva20, got:\n%s", out1.String())
	}

	rva23Dir := filepath.Join(cfg.RollingReleasesDir(), "2026-11-12", "rva23")
	sums23Before, err := os.ReadFile(filepath.Join(rva23Dir, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	wantSums23 := sha256Hex("rva23-rootfs") + "  openRuyi-2026-11-12-rootfs.tar\n"
	if string(sums23Before) != wantSums23 {
		t.Fatalf("rva23 SHA256SUMS = %q, want %q", string(sums23Before), wantSums23)
	}

	idx23Before, err := os.ReadFile(filepath.Join(rva23Dir, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(idx23Before), "Missing targets: rva20") {
		t.Errorf("rva23 index.html should warn about missing rva20")
	}
	if !strings.Contains(string(idx23Before), `<span class="missing">openRuyi-2026-11-12-extra.bin</span>`) {
		t.Errorf("rva23 index.html should show missing optional artifact in gray span")
	}
	for _, unwanted := range []string{"Index of", "path-bar", "ISCAS", "beian.miit.gov.cn"} {
		if strings.Contains(string(idx23Before), unwanted) {
			t.Errorf("rva23 index.html must not contain %q", unwanted)
		}
	}

	// Verify current -> 2026-11-12.
	linkTarget, err := os.Readlink(filepath.Join(cfg.RollingReleasesDir(), "current"))
	if err != nil || linkTarget != "2026-11-12" {
		t.Fatalf("current symlink = %q (err=%v), want 2026-11-12", linkTarget, err)
	}

	// Step 2: Supplement rva20 on the same date.
	var out2 bytes.Buffer
	err = Create(context.Background(), Options{
		Config:     cfg,
		Targets:    []string{config.TargetRVA20},
		Date:       "2026-11-12",
		HTTPClient: srv.Client(),
		Now:        fixedNow,
		Out:        &out2,
	})
	if err != nil {
		t.Fatalf("Create supplement rva20 failed: %v", err)
	}

	if strings.Contains(out2.String(), "is incomplete") {
		t.Errorf("supplement completed all targets; should not emit incomplete warning:\n%s", out2.String())
	}

	// Existing rva23 index.html must be refreshed to remove missing target warning,
	// while rva23 SHA256SUMS must remain untouched.
	idx23After, err := os.ReadFile(filepath.Join(rva23Dir, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(idx23After), "Missing targets:") {
		t.Errorf("rva23 index.html was not refreshed after supplementing rva20")
	}
	sums23After, err := os.ReadFile(filepath.Join(rva23Dir, "SHA256SUMS"))
	if err != nil || string(sums23After) != string(sums23Before) {
		t.Fatalf("rva23 SHA256SUMS changed during supplement")
	}

	// Verify rva20 SHA256SUMS is sorted alphabetically (extra.bin before rootfs.tar).
	rva20Sums, err := os.ReadFile(filepath.Join(cfg.RollingReleasesDir(), "2026-11-12", "rva20", "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	wantSums20 := sha256Hex("rva20-extra") + "  openRuyi-2026-11-12-extra.bin\n" +
		sha256Hex("rva20-rootfs") + "  openRuyi-2026-11-12-rootfs.tar\n"
	if string(rva20Sums) != wantSums20 {
		t.Fatalf("rva20 SHA256SUMS = %q, want %q", string(rva20Sums), wantSums20)
	}

	// Step 3: Attempting to republish rva23 for the same date must fail precheck.
	err = Create(context.Background(), Options{
		Config:     cfg,
		Targets:    []string{config.TargetRVA23},
		Date:       "2026-11-12",
		HTTPClient: srv.Client(),
		Now:        fixedNow,
	})
	if err == nil || !strings.Contains(err.Error(), "already published") {
		t.Fatalf("expected already-published conflict error, got: %v", err)
	}
}

func TestDailybuildCurrentNoDowngradeRetentionAndAllFailed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rva23/rootfs.tar" {
			_, _ = w.Write([]byte("payload"))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	cfg := newDailybuildTestConfig(t, srv.URL)
	rollingDir := cfg.RollingReleasesDir()
	if err := os.MkdirAll(rollingDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Create historical release dirs relative to today=2026-11-12 with 7-day window (cutoff=2026-11-06):
	// - 2026-11-01: expired, protected ONLY if current points to it (not here) -> should be removed
	// - 2026-11-03: expired, created in this older-date call -> MUST be protected!
	// - 2026-11-06: boundary (kept)
	// - 2026-11-10: newer than 2026-11-03 and current points here -> MUST NOT downgrade!
	// - 2026-11-20: future date -> MUST NOT be removed!
	// - notes.txt & symlink-date: non-dir/symlink -> MUST NOT be removed!
	for _, d := range []string{"2026-11-01", "2026-11-06", "2026-11-10", "2026-11-20"} {
		if err := os.MkdirAll(filepath.Join(rollingDir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(rollingDir, "2026-11-02"), []byte("file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("2026-11-10", filepath.Join(rollingDir, "2026-11-04")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("2026-11-10", filepath.Join(rollingDir, "current")); err != nil {
		t.Fatal(err)
	}

	fixedNow := func() time.Time { return time.Date(2026, 11, 12, 9, 0, 0, 0, cfg.Location) }

	// Case A: All selected targets fail -> current and expired directories MUST remain untouched.
	err := Create(context.Background(), Options{
		Config:     cfg,
		Targets:    []string{config.TargetRVA20}, // 404 on required rootfs
		Date:       "2026-11-12",
		HTTPClient: srv.Client(),
		Now:        fixedNow,
	})
	if err == nil {
		t.Fatal("expected error when all targets fail")
	}
	if _, statErr := os.Stat(filepath.Join(rollingDir, "2026-11-01")); statErr != nil {
		t.Fatal("expired dir should NOT be removed when all targets fail")
	}

	// Case B: Create historical date 2026-11-03 for rva23 (older than current=2026-11-10 and older than cutoff=2026-11-06).
	err = Create(context.Background(), Options{
		Config:     cfg,
		Targets:    []string{config.TargetRVA23},
		Date:       "2026-11-03",
		HTTPClient: srv.Client(),
		Now:        fixedNow,
	})
	if err != nil {
		t.Fatalf("Create historical date failed: %v", err)
	}

	// current must remain 2026-11-10 (never downgraded to 2026-11-03).
	gotCurrent, _ := os.Readlink(filepath.Join(rollingDir, "current"))
	if gotCurrent != "2026-11-10" {
		t.Fatalf("current downgraded to %q, want 2026-11-10", gotCurrent)
	}
	// 2026-11-01 must be removed; 2026-11-03 (created date), 2026-11-06, 2026-11-10, 2026-11-20, 2026-11-02 (file), 2026-11-04 (symlink) must survive.
	if _, err := os.Lstat(filepath.Join(rollingDir, "2026-11-01")); !os.IsNotExist(err) {
		t.Errorf("expected expired dir 2026-11-01 to be removed")
	}
	for _, keep := range []string{"2026-11-02", "2026-11-03", "2026-11-04", "2026-11-06", "2026-11-10", "2026-11-20"} {
		if _, err := os.Lstat(filepath.Join(rollingDir, keep)); err != nil {
			t.Errorf("expected %s to be preserved, got err=%v", keep, err)
		}
	}
}

func TestDailybuildRPMDependencyCheckAndDryRunNoSideEffects(t *testing.T) {
	cfg := newDailybuildTestConfig(t, "https://example.invalid", func(c *config.Config) {
		t23 := c.Targets[config.TargetRVA23]
		t23.Dailybuild.OVMFBaseURL = "https://example.invalid/ovmf/"
		c.Targets[config.TargetRVA23] = t23
		c.Manifest.Artifacts = append(c.Manifest.Artifacts, config.Artifact{
			ID:          "ovmf-code",
			Filename:    "RISCV_VIRT_CODE.fd",
			Description: "OVMF",
			Required:    false, // Optional artifact still requires global RPM tool check!
			Sources: map[string]config.ArtifactSource{
				config.TargetRVA23: {
					Type:         config.SourceTypeRPM,
					Package:      "ovmf",
					Architecture: "riscv64",
					InternalPath: "usr/share/ovmf/virt_code.fd",
				},
			},
		})
	})

	// Missing rpm2cpio must fail even for optional artifact and even in dry-run.
	err := Create(context.Background(), Options{
		Config:  cfg,
		Targets: []string{config.TargetRVA23},
		Date:    "2026-11-12",
		DryRun:  true,
		Runner:  &depRunner{missing: map[string]bool{"rpm2cpio": true}},
	})
	if err == nil || !strings.Contains(err.Error(), "rpm2cpio") {
		t.Fatalf("expected missing rpm2cpio error in dry-run, got: %v", err)
	}

	// With tools present, dry-run succeeds with zero filesystem side effects and never leaks tokens.
	cfg.Sources.Dailybuild.GitHub.Token = "ghp_super_secret_should_not_appear"
	var out bytes.Buffer
	err = Create(context.Background(), Options{
		Config:  cfg,
		Targets: []string{config.TargetRVA23},
		Date:    "2026-11-12",
		DryRun:  true,
		Runner:  &depRunner{},
		Out:     &out,
	})
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if strings.Contains(out.String(), "ghp_super_secret_should_not_appear") {
		t.Fatal("dry-run output leaked secret token")
	}
	if _, statErr := os.Lstat(cfg.RollingReleasesDir()); !os.IsNotExist(statErr) {
		t.Fatal("dry-run must not create rolling releases directory")
	}
	if _, statErr := os.Lstat(cfg.Paths.StagingRoot); !os.IsNotExist(statErr) {
		t.Fatal("dry-run must not create staging directory")
	}
}

func TestDailybuildAllOptionalZeroArtifactsRefusedAndPartialFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rva23/extra.bin" {
			_, _ = w.Write([]byte("rva23-only-optional"))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	cfg := newDailybuildTestConfig(t, srv.URL, func(c *config.Config) {
		// Make every artifact optional so rva20 ends up with 0 artifacts while rva23 has 1.
		c.Manifest.Artifacts = []config.Artifact{
			{
				ID:          "optional-extra",
				Filename:    "openRuyi-{date}-extra.bin",
				Description: "Optional Only",
				Required:    false,
				Sources: map[string]config.ArtifactSource{
					config.TargetRVA20: {Type: config.SourceTypeStatic, Path: "rva20/extra.bin"},
					config.TargetRVA23: {Type: config.SourceTypeStatic, Path: "rva23/extra.bin"},
				},
			},
		}
	})

	fixedNow := func() time.Time { return time.Date(2026, 11, 12, 10, 0, 0, 0, cfg.Location) }
	var out bytes.Buffer
	err := Create(context.Background(), Options{
		Config:     cfg,
		Targets:    []string{config.TargetRVA20, config.TargetRVA23},
		Date:       "2026-11-12",
		HTTPClient: srv.Client(),
		Now:        fixedNow,
		Out:        &out,
	})
	if err == nil {
		t.Fatal("expected partial failure error because rva20 had zero artifacts")
	}
	if _, statErr := os.Lstat(filepath.Join(cfg.RollingReleasesDir(), "2026-11-12", "rva20")); !os.IsNotExist(statErr) {
		t.Fatal("rva20 with zero artifacts must not be published")
	}
	if _, statErr := os.Stat(filepath.Join(cfg.RollingReleasesDir(), "2026-11-12", "rva23", "SHA256SUMS")); statErr != nil {
		t.Fatalf("rva23 should still be published despite rva20 failure: %v", statErr)
	}
	// current should still update when at least one target succeeded.
	gotCurrent, err := os.Readlink(filepath.Join(cfg.RollingReleasesDir(), "current"))
	if err != nil || gotCurrent != "2026-11-12" {
		t.Fatalf("current = %q (err=%v), want 2026-11-12", gotCurrent, err)
	}
}

func TestDailybuildIndexHTMLICPFooter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rva23/rootfs.tar" {
			_, _ = w.Write([]byte("rva23-rootfs"))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	cases := []struct {
		name        string
		icp         config.ICPConfig
		wantContain string
		wantAbsent  []string
	}{
		{
			name: "icp enabled renders filing link",
			icp: config.ICPConfig{
				Enabled: true,
				Number:  "京ICP备00000000号-1",
			},
			wantContain: `<a href="https://beian.miit.gov.cn/">京ICP备00000000号-1</a>`,
			wantAbsent:  []string{"Index of", "path-bar", "ISCAS", "iscas.ac.cn"},
		},
		{
			name: "icp disabled omits filing link even when number is set",
			icp: config.ICPConfig{
				Enabled: false,
				Number:  "京ICP备00000000号-1",
			},
			wantContain: "&copy; 2026 openRuyi Project Contributors.",
			wantAbsent:  []string{"beian.miit.gov.cn", "京ICP备00000000号-1", "Index of", "ISCAS"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := newDailybuildTestConfig(t, srv.URL, func(c *config.Config) {
				c.ICP = tc.icp
			})
			fixedNow := func() time.Time { return time.Date(2026, 11, 12, 10, 0, 0, 0, cfg.Location) }
			err := Create(context.Background(), Options{
				Config:     cfg,
				Targets:    []string{config.TargetRVA23},
				Date:       "2026-11-12",
				HTTPClient: srv.Client(),
				Now:        fixedNow,
			})
			if err != nil {
				t.Fatalf("Create failed: %v", err)
			}

			idxBytes, err := os.ReadFile(filepath.Join(cfg.RollingReleasesDir(), "2026-11-12", "rva23", "index.html"))
			if err != nil {
				t.Fatalf("read index.html: %v", err)
			}
			html := string(idxBytes)
			if !strings.Contains(html, tc.wantContain) {
				t.Errorf("index.html missing %q", tc.wantContain)
			}
			for _, unwanted := range tc.wantAbsent {
				if strings.Contains(html, unwanted) {
					t.Errorf("index.html must not contain %q", unwanted)
				}
			}
		})
	}
}
