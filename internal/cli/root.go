// Package cli defines the ruyi-deck Cobra command tree, global flags, version
// reporting, and exit-code error handling.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/openRuyi-Project/ruyi-deck/internal/apperror"
	"github.com/openRuyi-Project/ruyi-deck/internal/config"
	"github.com/openRuyi-Project/ruyi-deck/internal/dailybuild"
	"github.com/openRuyi-Project/ruyi-deck/internal/process"
	"github.com/openRuyi-Project/ruyi-deck/internal/repo"
)

// Build-time metadata injected via Makefile -ldflags -X.
var (
	Version   = "dev"
	GitCommit = ""
	BuildDate = ""
)

// Deps allows tests to inject IO streams, clock, runner, HTTP client, and
// executable path lookup without mutating process globals.
type Deps struct {
	Out              io.Writer
	ErrOut           io.Writer
	Runner           process.Runner
	HTTPClient       *http.Client
	GitHubAPIBaseURL string
	Now              func() time.Time
	Executable       func() (string, error)
}

// FormatVersion formats the CLI version output shared by `version` and `--version`.
func FormatVersion() string {
	ver := strings.TrimSpace(Version)
	if ver == "" {
		ver = "dev"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Application Version: %s\n", ver)
	if commit := strings.TrimSpace(GitCommit); commit != "" {
		fmt.Fprintf(&b, "Git Commit: %s\n", commit)
	}
	if buildDate := strings.TrimSpace(BuildDate); buildDate != "" {
		fmt.Fprintf(&b, "Build Date: %s\n", buildDate)
	}
	return b.String()
}

// Execute runs the ruyi-deck CLI with args, writes any final error once to
// stderr, and returns the process exit code.
func Execute(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return ExecuteWithDeps(ctx, args, Deps{
		Out:    stdout,
		ErrOut: stderr,
	})
}

// ExecuteWithDeps runs the CLI using custom dependencies and returns the exit code.
func ExecuteWithDeps(ctx context.Context, args []string, deps Deps) int {
	if deps.Out == nil {
		deps.Out = os.Stdout
	}
	if deps.ErrOut == nil {
		deps.ErrOut = os.Stderr
	}

	if args == nil {
		args = []string{}
	}
	cmd := NewRootCommand(deps)
	cmd.SetArgs(args)

	err := cmd.ExecuteContext(ctx)
	if err == nil {
		return apperror.ExitOK
	}

	// Any error not already categorized by RunE originates from Cobra's CLI
	// flag/command/argument parsing and must return exit code 2.
	var appErr *apperror.Error
	if !errors.As(err, &appErr) && !errors.Is(err, context.Canceled) {
		err = apperror.Usage(err)
	}

	fmt.Fprintf(deps.ErrOut, "Error: %v\n", err)
	return apperror.ExitCode(err)
}

// NewRootCommand constructs the V1.0 ruyi-deck Cobra command tree.
func NewRootCommand(deps Deps) *cobra.Command {
	if deps.Out == nil {
		deps.Out = os.Stdout
	}
	if deps.ErrOut == nil {
		deps.ErrOut = os.Stderr
	}
	if deps.Runner == nil {
		deps.Runner = process.OSRunner{}
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Executable == nil {
		deps.Executable = os.Executable
	}

	var configFlag string

	rootCmd := &cobra.Command{
		Use:   "ruyi-deck",
		Short: "openRuyi Release Engineering CLI for repositories, releases, and archives",
		Long: "ruyi-deck manages openRuyi Rolling Repositories, Rolling Repo Archives, and Dailybuild Releases.\n\n" +
			"Exit codes:\n" +
			"  0   Success (optional Dailybuild artifact failures emit warnings only)\n" +
			"  1   Runtime error (dependencies, network, locks, conflicts, external tools, publish/cleanup)\n" +
			"  2   CLI argument error or configuration/manifest schema error\n" +
			"  130 Canceled by SIGINT or SIGTERM",
		Version:       FormatVersion(),
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          cobra.NoArgs,
		RunE:          requireSubcommand,
	}
	rootCmd.SetOut(deps.Out)
	rootCmd.SetErr(deps.ErrOut)
	rootCmd.SetVersionTemplate("{{.Version}}")
	rootCmd.CompletionOptions.DisableDefaultCmd = true
	rootCmd.PersistentFlags().StringVar(&configFlag, "config", "", "Path to main configuration YAML (default: <executable-dir>/config/config.yaml)")

	loadConfig := func(cmd *cobra.Command) (*config.Config, error) {
		cfgPath := configFlag
		if cmd.Flags().Changed("config") {
			if strings.TrimSpace(cfgPath) == "" {
				return nil, apperror.Usagef("--config must not be empty")
			}
		} else {
			exe, err := deps.Executable()
			if err != nil {
				cfgPath = config.DefaultConfigPathForExecutable("")
			} else {
				cfgPath = config.DefaultConfigPathForExecutable(exe)
			}
		}

		cfg, err := config.Load(cfgPath)
		if err != nil {
			return nil, apperror.Usage(err)
		}
		return cfg, nil
	}

	// version command
	versionCmd := &cobra.Command{
		Use:   "version",
		Short: "Print version and build metadata",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := io.WriteString(cmd.OutOrStdout(), FormatVersion())
			return err
		},
	}

	// repo command tree
	repoCmd := &cobra.Command{
		Use:   "repo",
		Short: "Manage openRuyi package repositories",
		Args:  cobra.NoArgs,
		RunE:  requireSubcommand,
	}
	repoSyncCmd := &cobra.Command{
		Use:   "sync",
		Short: "Synchronize package repositories from upstream",
		Args:  cobra.NoArgs,
		RunE:  requireSubcommand,
	}
	repoSyncRollingCmd := newRepoSyncRollingCmd(deps, loadConfig)
	repoSyncCmd.AddCommand(repoSyncRollingCmd)

	repoArchiveCmd := &cobra.Command{
		Use:   "archive",
		Short: "Archive local package repositories",
		Args:  cobra.NoArgs,
		RunE:  requireSubcommand,
	}
	repoArchiveRollingCmd := newRepoArchiveRollingCmd(deps, loadConfig)
	repoArchiveCmd.AddCommand(repoArchiveRollingCmd)

	repoCmd.AddCommand(repoSyncCmd, repoArchiveCmd)

	// releases command tree
	releasesCmd := &cobra.Command{
		Use:   "releases",
		Short: "Manage openRuyi distribution releases",
		Args:  cobra.NoArgs,
		RunE:  requireSubcommand,
	}
	releasesCreateCmd := &cobra.Command{
		Use:   "create",
		Short: "Create distribution releases",
		Args:  cobra.NoArgs,
		RunE:  requireSubcommand,
	}
	releasesCreateDailybuildCmd := newReleasesCreateDailybuildCmd(deps, loadConfig)
	releasesCreateCmd.AddCommand(releasesCreateDailybuildCmd)
	releasesCmd.AddCommand(releasesCreateCmd)

	rootCmd.AddCommand(repoCmd, releasesCmd, versionCmd)
	return rootCmd
}

func newRepoSyncRollingCmd(deps Deps, loadConfig func(*cobra.Command) (*config.Config, error)) *cobra.Command {
	var targetFlag string
	var dryRun bool

	cmd := &cobra.Command{
		Use:   "rolling",
		Short: "Synchronize Rolling Repo targets using DNF 4 reposync",
		Long: "Synchronize Rolling Repo targets from configured upstream URLs using DNF 4 reposync.\n\n" +
			"New or empty target directories are initialized in a temporary directory and published via rename.\n" +
			"Existing valid repos are updated incrementally in place with --delete.\n" +
			"Warning: incremental sync modifies the live repository directory directly and V1.0 does not provide transactional rollback on failure or interruption.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			targetChanged := cmd.Flags().Changed("target")
			if targetChanged && targetFlag == "" {
				return apperror.Usagef("--target must not be empty")
			}

			cfg, err := loadConfig(cmd)
			if err != nil {
				return err
			}
			targets, err := cfg.SelectRepoTargets(targetFlag, targetChanged)
			if err != nil {
				return apperror.Usage(err)
			}

			err = repo.SyncRolling(cmd.Context(), repo.SyncOptions{
				Config:  cfg,
				Targets: targets,
				DryRun:  dryRun,
				Runner:  deps.Runner,
				Out:     cmd.OutOrStdout(),
			})
			return classifyWorkflowErr(err)
		},
	}

	cmd.Flags().StringVar(&targetFlag, "target", "", "Comma-separated list of repo targets to sync (default: all enabled repo targets)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview sync plan without modifying files or invoking DNF")
	return cmd
}

func newRepoArchiveRollingCmd(deps Deps, loadConfig func(*cobra.Command) (*config.Config, error)) *cobra.Command {
	var targetFlag string
	var dateFlag string
	var dryRun bool

	cmd := &cobra.Command{
		Use:   "rolling",
		Short: "Archive local Rolling Repo targets into YYYY/MM/DD directories",
		Long: "Archive local Rolling Repo targets into <archive_root>/<archive.repo_root>/<archive.repo.rolling>/YYYY/MM/DD/<target>.\n\n" +
			"Archives always read from the local Rolling Repo via file:// URLs and never pass --delete.\n" +
			"The --date flag only sets the archive date label and does not reconstruct historical repository state.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			targetChanged := cmd.Flags().Changed("target")
			if targetChanged && targetFlag == "" {
				return apperror.Usagef("--target must not be empty")
			}
			dateChanged := cmd.Flags().Changed("date")
			if dateChanged && dateFlag == "" {
				return apperror.Usagef("--date must not be empty")
			}

			cfg, err := loadConfig(cmd)
			if err != nil {
				return err
			}
			targets, err := cfg.SelectRepoTargets(targetFlag, targetChanged)
			if err != nil {
				return apperror.Usage(err)
			}

			dateStr := dateFlag
			if !dateChanged {
				dateStr = deps.Now().In(cfg.Location).Format("2006-01-02")
			} else if _, err := config.ParseCanonicalDate(dateStr); err != nil {
				return apperror.Usage(err)
			}

			err = repo.ArchiveRolling(cmd.Context(), repo.ArchiveOptions{
				Config:  cfg,
				Targets: targets,
				Date:    dateStr,
				DryRun:  dryRun,
				Runner:  deps.Runner,
				Out:     cmd.OutOrStdout(),
			})
			return classifyWorkflowErr(err)
		},
	}

	cmd.Flags().StringVar(&targetFlag, "target", "", "Comma-separated list of repo targets to archive (default: all enabled repo targets)")
	cmd.Flags().StringVar(&dateFlag, "date", "", "Archive date label in canonical YYYY-MM-DD (default: today in configured timezone)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview archive plan without modifying files or invoking DNF")
	return cmd
}

func newReleasesCreateDailybuildCmd(deps Deps, loadConfig func(*cobra.Command) (*config.Config, error)) *cobra.Command {
	var targetFlag string
	var dateFlag string
	var dryRun bool

	cmd := &cobra.Command{
		Use:   "dailybuild",
		Short: "Create a Dailybuild release for rva20 and/or rva23",
		Long: "Create a Dailybuild release by fetching artifacts from Static URL, GitHub Actions, GitHub Releases, and RPM repositories.\n\n" +
			"Each target is staged privately, verified, given SHA256SUMS and index.html, and published via directory rename.\n" +
			"The --date flag only sets the release directory and filename date label; upstream sources always select their latest available build.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			targetChanged := cmd.Flags().Changed("target")
			if targetChanged && targetFlag == "" {
				return apperror.Usagef("--target must not be empty")
			}
			dateChanged := cmd.Flags().Changed("date")
			if dateChanged && dateFlag == "" {
				return apperror.Usagef("--date must not be empty")
			}

			cfg, err := loadConfig(cmd)
			if err != nil {
				return err
			}
			targets, err := cfg.SelectDailybuildTargets(targetFlag, targetChanged)
			if err != nil {
				return apperror.Usage(err)
			}

			dateStr := ""
			if dateChanged {
				if _, err := config.ParseCanonicalDate(dateFlag); err != nil {
					return apperror.Usage(err)
				}
				dateStr = dateFlag
			}

			err = dailybuild.Create(cmd.Context(), dailybuild.Options{
				Config:           cfg,
				Targets:          targets,
				Date:             dateStr,
				DryRun:           dryRun,
				Runner:           deps.Runner,
				HTTPClient:       deps.HTTPClient,
				GitHubAPIBaseURL: deps.GitHubAPIBaseURL,
				Now:              deps.Now,
				Out:              cmd.OutOrStdout(),
			})
			return classifyWorkflowErr(err)
		},
	}

	cmd.Flags().StringVar(&targetFlag, "target", "", "Comma-separated list of dailybuild targets (default: all enabled dailybuild targets)")
	cmd.Flags().StringVar(&dateFlag, "date", "", "Release date label in canonical YYYY-MM-DD (default: today in configured timezone)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview dailybuild plan without writing files or contacting remote sources")
	return cmd
}

func requireSubcommand(cmd *cobra.Command, _ []string) error {
	return apperror.Usagef("subcommand required for %q; run %q with --help for usage", cmd.CommandPath(), cmd.CommandPath())
}

func classifyWorkflowErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return apperror.Canceled(err)
	}
	var appErr *apperror.Error
	if errors.As(err, &appErr) {
		return err
	}
	return apperror.Runtime(err)
}
