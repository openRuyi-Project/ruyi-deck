package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openRuyi-Project/ruyi-deck/internal/apperror"
	"github.com/openRuyi-Project/ruyi-deck/internal/process"
)

type stubRunner struct {
	lookPath map[string]error
	runFn    func(ctx context.Context, spec process.Spec) error
}

func (s *stubRunner) LookPath(file string) (string, error) {
	if s.lookPath != nil {
		if err, ok := s.lookPath[file]; ok {
			if err != nil {
				return "", err
			}
			return "/usr/bin/" + file, nil
		}
	}
	return "/usr/bin/" + file, nil
}

func (s *stubRunner) Run(ctx context.Context, spec process.Spec) error {
	if s.runFn != nil {
		return s.runFn(ctx, spec)
	}
	return nil
}

func TestHelpAndVersionRequireNoConfig(t *testing.T) {
	origVer, origCommit, origDate := Version, GitCommit, BuildDate
	t.Cleanup(func() {
		Version, GitCommit, BuildDate = origVer, origCommit, origDate
	})

	Version = "1.0.0"
	GitCommit = "fc1d687"
	BuildDate = "2026-11-27T00:00:00Z"

	// Point executable to a non-existent config path to prove help/version ignore config.
	badExe := func() (string, error) {
		return filepath.Join(t.TempDir(), "ruyi-deck"), nil
	}

	var out1, err1 bytes.Buffer
	code := ExecuteWithDeps(context.Background(), []string{"version"}, Deps{
		Out: &out1, ErrOut: &err1, Executable: badExe,
	})
	if code != apperror.ExitOK {
		t.Fatalf("version exit = %d, stderr=%s", code, err1.String())
	}

	var out2, err2 bytes.Buffer
	code = ExecuteWithDeps(context.Background(), []string{"--version"}, Deps{
		Out: &out2, ErrOut: &err2, Executable: badExe,
	})
	if code != apperror.ExitOK {
		t.Fatalf("--version exit = %d, stderr=%s", code, err2.String())
	}

	if out1.String() != out2.String() {
		t.Fatalf("version (%q) != --version (%q)", out1.String(), out2.String())
	}
	wantVer := "Application Version: 1.0.0\nGit Commit: fc1d687\nBuild Date: 2026-11-27T00:00:00Z\n"
	if out1.String() != wantVer {
		t.Fatalf("version output = %q, want %q", out1.String(), wantVer)
	}

	// Optional build metadata fields omitted when empty.
	Version = ""
	GitCommit = ""
	BuildDate = ""
	var out3, err3 bytes.Buffer
	code = ExecuteWithDeps(context.Background(), []string{"version"}, Deps{
		Out: &out3, ErrOut: &err3, Executable: badExe,
	})
	if code != apperror.ExitOK || out3.String() != "Application Version: dev\n" {
		t.Fatalf("dev version output = %q (code=%d)", out3.String(), code)
	}

	// Help commands at every level succeed without config and include incremental warning on repo sync rolling.
	for _, args := range [][]string{
		{"--help"},
		{"help", "repo", "sync", "rolling"},
		{"repo", "sync", "rolling", "--help"},
		{"repo", "archive", "rolling", "--help"},
		{"releases", "create", "dailybuild", "--help"},
	} {
		var out, errBuf bytes.Buffer
		code = ExecuteWithDeps(context.Background(), args, Deps{
			Out: &out, ErrOut: &errBuf, Executable: badExe,
		})
		if code != apperror.ExitOK {
			t.Errorf("help %v exit = %d, stderr=%s", args, code, errBuf.String())
		}
		if len(args) >= 3 && args[len(args)-2] == "rolling" && strings.Contains(strings.Join(args, " "), "sync") {
			if !strings.Contains(out.String(), "--delete") || !strings.Contains(out.String(), "rollback") {
				t.Errorf("repo sync rolling help missing incremental rollback notice: %s", out.String())
			}
		}
	}
}

func TestDefaultConfigFollowsExecutable(t *testing.T) {
	deployDir := t.TempDir()
	cfgDir := filepath.Join(deployDir, "config")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}

	cfgContent := `version: 1
paths:
  repo_root: ./boat
  releases_root: ./releases
  archive_root: ./archive
  staging_root: ./releases/.staging
targets:
  rva23:
    enabled: true
    repo:
      enabled: true
      source_path: riscv64
    dailybuild:
      enabled: true
sources:
  repo:
    rolling_base_url: "https://example.invalid/openruyi/"
`
	manContent := `version: 1
artifacts:
  - id: rootfs
    filename: "openRuyi-{date}-rootfs.tar"
    description: "rootfs"
    required: true
    sources:
      rva23:
        type: static
        url: "https://example.invalid/rva23.tar"
`
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(cfgContent), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "dailybuild-artifacts.yaml"), []byte(manContent), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	code := ExecuteWithDeps(context.Background(), []string{"repo", "sync", "rolling", "--dry-run"}, Deps{
		Out:    &out,
		ErrOut: &errBuf,
		Runner: &stubRunner{},
		Executable: func() (string, error) {
			return filepath.Join(deployDir, "ruyi-deck"), nil
		},
	})
	if code != apperror.ExitOK {
		t.Fatalf("dry-run with executable-relative config exit=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "https://example.invalid/openruyi/riscv64") {
		t.Fatalf("expected repo URL in dry-run output, got:\n%s", out.String())
	}
}

func TestCLIUsageAndEmptyFlagErrors(t *testing.T) {
	badExe := func() (string, error) {
		return "", errors.New("no exe")
	}

	cases := [][]string{
		{},
		{"repo"},
		{"repo", "sync"},
		{"repo", "archive"},
		{"releases"},
		{"releases", "create"},
		{"completion"},
		{"unknown-cmd"},
		{"repo", "sync", "rolling", "extra-arg"},
		{"repo", "sync", "rolling", "--unknown-flag"},
		{"repo", "sync", "rolling", "--date", "2026-11-12"},
		{"repo", "sync", "rolling", "--target="},
		{"repo", "sync", "rolling", "--config="},
		{"repo", "archive", "rolling", "--date="},
		{"releases", "create", "dailybuild", "--target="},
		{"releases", "create", "dailybuild", "--date="},
		{"version", "extra"},
	}

	for _, args := range cases {
		var out, errBuf bytes.Buffer
		code := ExecuteWithDeps(context.Background(), args, Deps{
			Out: &out, ErrOut: &errBuf, Executable: badExe, Runner: &stubRunner{},
		})
		if code != apperror.ExitUsage {
			t.Errorf("args %v: exit = %d, want %d (stderr=%q)", args, code, apperror.ExitUsage, errBuf.String())
		}
		// Ensure error is printed cleanly once to stderr (no Cobra double printing).
		if strings.Count(errBuf.String(), "Error:") != 1 {
			t.Errorf("args %v: expected exactly one Error: line, got %q", args, errBuf.String())
		}
	}
}
