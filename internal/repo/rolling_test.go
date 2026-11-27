package repo

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openRuyi-Project/ruyi-deck/internal/config"
	"github.com/openRuyi-Project/ruyi-deck/internal/process"
)

const validRepomdXML = `<?xml version="1.0" encoding="UTF-8"?>
<repomd xmlns="http://linux.duke.edu/metadata/repo">
  <data type="primary"><location href="repodata/primary.xml.gz"/></data>
</repomd>
`

type fakeRunner struct {
	missingDNF bool
	calls      []process.Spec
	runFn      func(ctx context.Context, spec process.Spec) error
}

func (f *fakeRunner) LookPath(file string) (string, error) {
	if f.missingDNF && file == "dnf" {
		return "", errors.New("not found")
	}
	return "/usr/bin/" + file, nil
}

func (f *fakeRunner) Run(ctx context.Context, spec process.Spec) error {
	f.calls = append(f.calls, spec)
	if f.runFn != nil {
		return f.runFn(ctx, spec)
	}
	return nil
}

func newTestRepoConfig(t *testing.T) *config.Config {
	t.Helper()
	root := t.TempDir()
	return &config.Config{
		Paths: config.PathsConfig{
			RepoRoot:     filepath.Join(root, "boat"),
			ReleasesRoot: filepath.Join(root, "releases"),
			ArchiveRoot:  filepath.Join(root, "archive"),
			StagingRoot:  filepath.Join(root, "releases", ".staging"),
		},
		Layout: config.LayoutConfig{
			Repo:     config.RepoLayoutConfig{Rolling: "creek"},
			Releases: config.ReleasesLayoutConfig{Rolling: "creek"},
			Archive: config.ArchiveLayoutConfig{
				RepoRoot: "anchorage",
				Repo:     config.RepoLayoutConfig{Rolling: "creek"},
			},
		},
		Targets: map[string]config.TargetConfig{
			config.TargetRVA20:  {Enabled: true, Repo: config.TargetRepoConfig{Enabled: true, SourcePath: "rva20"}},
			config.TargetRVA23:  {Enabled: true, Repo: config.TargetRepoConfig{Enabled: true, SourcePath: "riscv64"}},
			config.TargetX86_64: {Enabled: true, Repo: config.TargetRepoConfig{Enabled: true, SourcePath: "x86_64"}},
		},
		Sources: config.SourcesConfig{
			Repo: config.RepoSourcesConfig{
				RollingBaseURL: "https://repo.build.openruyi.cn/openruyi/",
			},
		},
	}
}

func writeValidRepo(t *testing.T, dir string) {
	t.Helper()
	repodata := filepath.Join(dir, "repodata")
	if err := os.MkdirAll(repodata, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repodata, "repomd.xml"), []byte(validRepomdXML), 0o644); err != nil {
		t.Fatal(err)
	}
}

func extractArgValue(args []string, prefix string) string {
	for _, a := range args {
		if strings.HasPrefix(a, prefix) {
			return strings.TrimPrefix(a, prefix)
		}
	}
	return ""
}

func hasArg(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

func TestSyncRollingInitialAndIncrementalAndURLMapping(t *testing.T) {
	cfg := newTestRepoConfig(t)

	// Pre-populate rva20 as an existing valid repo (incremental), leave rva23 absent (initial),
	// and create x86_64 as an empty directory (also initial).
	writeValidRepo(t, filepath.Join(cfg.RollingRepoDir(), "rva20"))
	if err := os.MkdirAll(filepath.Join(cfg.RollingRepoDir(), "x86_64"), 0o755); err != nil {
		t.Fatal(err)
	}

	runner := &fakeRunner{}
	runner.runFn = func(_ context.Context, spec process.Spec) error {
		if len(spec.Args) == 2 && spec.Args[0] == "reposync" && spec.Args[1] == "--help" {
			return nil
		}
		target := extractArgValue(spec.Args, "--repoid=")
		dlPath := extractArgValue(spec.Args, "--download-path=")
		writeValidRepo(t, filepath.Join(dlPath, target))
		return nil
	}

	var out bytes.Buffer
	err := SyncRolling(context.Background(), SyncOptions{
		Config:  cfg,
		Targets: []string{"x86_64", "rva23", "rva20"}, // unsorted input must be sorted
		Runner:  runner,
		Out:     &out,
	})
	if err != nil {
		t.Fatalf("SyncRolling failed: %v", err)
	}

	// Expected calls: reposync --help, then rva20 (incremental), rva23 (initial), x86_64 (initial).
	if len(runner.calls) != 4 {
		t.Fatalf("dnf call count = %d, want 4", len(runner.calls))
	}

	// rva20: incremental with --delete
	c1 := runner.calls[1].Args
	if extractArgValue(c1, "--repofrompath=") != "rva20,https://repo.build.openruyi.cn/openruyi/rva20" {
		t.Errorf("rva20 repofrompath = %q", extractArgValue(c1, "--repofrompath="))
	}
	if !hasArg(c1, "--delete") || extractArgValue(c1, "--download-path=") != cfg.RollingRepoDir() {
		t.Errorf("rva20 should be incremental with --delete into rolling root, got args: %v", c1)
	}

	// rva23: mapped to riscv64, initial in temp dir without --delete
	c2 := runner.calls[2].Args
	if extractArgValue(c2, "--repofrompath=") != "rva23,https://repo.build.openruyi.cn/openruyi/riscv64" {
		t.Errorf("rva23 repofrompath = %q", extractArgValue(c2, "--repofrompath="))
	}
	if hasArg(c2, "--delete") {
		t.Errorf("rva23 initial sync must not pass --delete: %v", c2)
	}
	if !strings.HasPrefix(filepath.Base(extractArgValue(c2, "--download-path=")), ".reposync-") {
		t.Errorf("rva23 initial download-path = %q, want .reposync-* temp dir", extractArgValue(c2, "--download-path="))
	}

	// x86_64: empty existing dir -> initial in temp dir, published via rename
	c3 := runner.calls[3].Args
	if hasArg(c3, "--delete") {
		t.Errorf("x86_64 empty dir initial sync must not pass --delete: %v", c3)
	}

	// All targets must now have valid metadata and no leftover .reposync-* temp dirs.
	for _, tgt := range []string{"rva20", "rva23", "x86_64"} {
		if err := CheckBasicRepoMetadata(filepath.Join(cfg.RollingRepoDir(), tgt)); err != nil {
			t.Errorf("post-sync metadata check failed for %s: %v", tgt, err)
		}
	}
	entries, err := os.ReadDir(cfg.RollingRepoDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".reposync-") {
			t.Errorf("leftover temp dir %s not cleaned up", e.Name())
		}
	}
}

func TestSyncRollingRejectsInvalidNonEmptyRepo(t *testing.T) {
	cfg := newTestRepoConfig(t)
	badDir := filepath.Join(cfg.RollingRepoDir(), "rva23")
	if err := os.MkdirAll(badDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badDir, "junk.txt"), []byte("not a repo"), 0o644); err != nil {
		t.Fatal(err)
	}

	runner := &fakeRunner{}
	err := SyncRolling(context.Background(), SyncOptions{
		Config:  cfg,
		Targets: []string{"rva23"},
		Runner:  runner,
	})
	if err == nil {
		t.Fatal("expected error for non-empty invalid repo directory")
	}
	if len(runner.calls) != 0 {
		t.Fatalf("expected 0 dnf calls when precheck fails, got %d", len(runner.calls))
	}
}

func TestSyncRollingPluginFailureWritesNothing(t *testing.T) {
	cfg := newTestRepoConfig(t)
	runner := &fakeRunner{
		runFn: func(_ context.Context, spec process.Spec) error {
			return errors.New("No such command: reposync")
		},
	}

	err := SyncRolling(context.Background(), SyncOptions{
		Config:  cfg,
		Targets: []string{"rva23"},
		Runner:  runner,
	})
	if err == nil {
		t.Fatal("expected error when dnf reposync plugin check fails")
	}
	if _, statErr := os.Lstat(cfg.RollingRepoDir()); !os.IsNotExist(statErr) {
		t.Fatalf("rolling repo root %s should not be created when plugin check fails", cfg.RollingRepoDir())
	}
}

func TestSyncRollingDryRunHasNoSideEffects(t *testing.T) {
	cfg := newTestRepoConfig(t)
	runner := &fakeRunner{}
	var out bytes.Buffer

	err := SyncRolling(context.Background(), SyncOptions{
		Config:  cfg,
		Targets: []string{"rva23"},
		DryRun:  true,
		Runner:  runner,
		Out:     &out,
	})
	if err != nil {
		t.Fatalf("SyncRolling dry-run failed: %v", err)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("dry-run must not invoke dnf (including reposync --help), got %d calls", len(runner.calls))
	}
	if _, statErr := os.Lstat(cfg.RollingRepoDir()); !os.IsNotExist(statErr) {
		t.Fatal("dry-run must not create rolling repo directory")
	}
	if !strings.Contains(out.String(), "https://repo.build.openruyi.cn/openruyi/riscv64") {
		t.Errorf("dry-run output missing resolved source URL:\n%s", out.String())
	}
}

func TestArchiveRollingPathFileURLNoDeleteAndConflict(t *testing.T) {
	cfg := newTestRepoConfig(t)
	writeValidRepo(t, filepath.Join(cfg.RollingRepoDir(), "rva20"))
	writeValidRepo(t, filepath.Join(cfg.RollingRepoDir(), "rva23"))

	runner := &fakeRunner{}
	runner.runFn = func(_ context.Context, spec process.Spec) error {
		if len(spec.Args) == 2 && spec.Args[0] == "reposync" && spec.Args[1] == "--help" {
			return nil
		}
		target := extractArgValue(spec.Args, "--repoid=")
		dlPath := extractArgValue(spec.Args, "--download-path=")
		writeValidRepo(t, filepath.Join(dlPath, target))
		return nil
	}

	// First archive rva23 for 2026-11-12.
	var out bytes.Buffer
	err := ArchiveRolling(context.Background(), ArchiveOptions{
		Config:  cfg,
		Targets: []string{"rva23"},
		Date:    "2026-11-12",
		Runner:  runner,
		Out:     &out,
	})
	if err != nil {
		t.Fatalf("ArchiveRolling rva23 failed: %v", err)
	}

	c := runner.calls[1].Args
	if hasArg(c, "--delete") {
		t.Fatalf("archive must never pass --delete: %v", c)
	}
	wantFileURL := "rva23,file://" + filepath.Join(cfg.RollingRepoDir(), "rva23")
	if got := extractArgValue(c, "--repofrompath="); got != wantFileURL {
		t.Errorf("archive --repofrompath = %q, want %q", got, wantFileURL)
	}

	archivedRVA23 := filepath.Join(cfg.RollingArchiveDir(), "2026", "11", "12", "rva23")
	if err := CheckBasicRepoMetadata(archivedRVA23); err != nil {
		t.Fatalf("archived rva23 missing valid metadata: %v", err)
	}

	// Supplementing rva20 on the same date is allowed.
	err = ArchiveRolling(context.Background(), ArchiveOptions{
		Config:  cfg,
		Targets: []string{"rva20"},
		Date:    "2026-11-12",
		Runner:  runner,
		Out:     &out,
	})
	if err != nil {
		t.Fatalf("ArchiveRolling supplement rva20 failed: %v", err)
	}

	// Re-archiving an existing target must fail precheck and not overwrite.
	callsBefore := len(runner.calls)
	err = ArchiveRolling(context.Background(), ArchiveOptions{
		Config:  cfg,
		Targets: []string{"rva23"},
		Date:    "2026-11-12",
		Runner:  runner,
		Out:     &out,
	})
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected conflict error, got: %v", err)
	}
	if len(runner.calls) != callsBefore {
		t.Fatal("conflict precheck must stop before calling dnf")
	}
}
