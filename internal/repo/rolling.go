// Package repo implements Rolling Repo synchronization and local Rolling Repo
// archiving using DNF 4 reposync.
package repo

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/openRuyi-Project/ruyi-deck/internal/config"
	"github.com/openRuyi-Project/ruyi-deck/internal/fsutil"
	"github.com/openRuyi-Project/ruyi-deck/internal/process"
)

// SyncMode indicates whether a target repo will be initialized via staging
// directory or updated incrementally in place.
type SyncMode string

const (
	SyncModeInitial     SyncMode = "initial"
	SyncModeIncremental SyncMode = "incremental"
)

const (
	tempPlaceholderDirName = ".reposync-EXAMPLE"

	// dnfReleaseverArg disables DNF 4 host rpmdb releasever auto-detection so
	// non-root users can run reposync on hosts without a readable /var/lib/rpm.
	// ruyi-deck always passes explicit repo URLs via --repofrompath and does
	// not depend on the host $releasever variable.
	dnfReleaseverArg = "--releasever=0"
)

// SyncOptions configures a Rolling Repo sync invocation.
type SyncOptions struct {
	Config  *config.Config
	Targets []string
	DryRun  bool
	Runner  process.Runner
	Out     io.Writer
}

// ArchiveOptions configures a Rolling Repo archive invocation.
type ArchiveOptions struct {
	Config  *config.Config
	Targets []string
	Date    string
	DryRun  bool
	Runner  process.Runner
	Out     io.Writer
}

type syncTargetPlan struct {
	Target      string
	SourceURL   string
	DestDir     string
	Mode        SyncMode
	HadEmptyDir bool
}

type archiveTargetPlan struct {
	Target    string
	SourceDir string
	SourceURL string
	DestDir   string
}

// CheckBasicRepoMetadata verifies that repoDir contains a readable non-empty
// regular file repodata/repomd.xml with no symlink components and whose first
// XML element has local name "repomd".
func CheckBasicRepoMetadata(repoDir string) error {
	if err := fsutil.CheckExistingDirNoSymlinks(repoDir); err != nil {
		return fmt.Errorf("invalid repo directory %s: %w", repoDir, err)
	}
	repodataDir := filepath.Join(repoDir, "repodata")
	if err := fsutil.CheckExistingDirNoSymlinks(repodataDir); err != nil {
		return fmt.Errorf("invalid repodata directory %s: %w", repodataDir, err)
	}
	repomdPath := filepath.Join(repodataDir, "repomd.xml")
	if _, err := fsutil.CheckRegularNonEmptyFile(repomdPath); err != nil {
		return fmt.Errorf("invalid repo metadata %s: %w", repomdPath, err)
	}

	f, err := os.Open(repomdPath)
	if err != nil {
		return fmt.Errorf("open %s: %w", repomdPath, err)
	}
	defer f.Close()

	dec := xml.NewDecoder(f)
	for {
		tok, err := dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return fmt.Errorf("repo metadata %s has no root XML element", repomdPath)
			}
			return fmt.Errorf("parse repo metadata %s: %w", repomdPath, err)
		}
		if start, ok := tok.(xml.StartElement); ok {
			if start.Name.Local != "repomd" {
				return fmt.Errorf("repo metadata %s root element is %q, want \"repomd\"", repomdPath, start.Name.Local)
			}
			return nil
		}
	}
}

// SyncRolling executes (or previews when DryRun is true) Rolling Repo sync for
// the selected targets using DNF 4 reposync.
func SyncRolling(ctx context.Context, opts SyncOptions) (retErr error) {
	if opts.Config == nil {
		return errors.New("config is required")
	}
	runner := opts.Runner
	if runner == nil {
		runner = process.OSRunner{}
	}
	out := opts.Out
	if out == nil {
		out = io.Discard
	}

	targets := sortedCopy(opts.Targets)
	if len(targets) == 0 {
		return errors.New("at least one target is required")
	}

	rollingRoot := opts.Config.RollingRepoDir()
	plans, err := planSyncRolling(opts.Config, rollingRoot, targets)
	if err != nil {
		return err
	}
	if _, err := runner.LookPath("dnf"); err != nil {
		return fmt.Errorf("required dependency dnf not found in PATH: %w", err)
	}

	if opts.DryRun {
		printSyncDryRun(out, rollingRoot, plans)
		return nil
	}

	// Verify reposync plugin BEFORE creating managed directories or lock files.
	if err := checkReposyncPlugin(ctx, runner); err != nil {
		return err
	}

	if err := fsutil.EnsureDir(rollingRoot, 0o755); err != nil {
		return fmt.Errorf("prepare rolling repo root %s: %w", rollingRoot, err)
	}

	lock, err := fsutil.AcquireLock(rollingRoot)
	if err != nil {
		return fmt.Errorf("acquire rolling repo lock in %s: %w", rollingRoot, err)
	}
	defer func() {
		if relErr := lock.Release(); relErr != nil {
			retErr = joinErrors(retErr, relErr)
		}
	}()

	// Re-plan inside the lock so state inspected before locking cannot be stale.
	plans, err = planSyncRolling(opts.Config, rollingRoot, targets)
	if err != nil {
		return err
	}

	var succeeded []string
	for _, p := range plans {
		if ctx.Err() != nil {
			printSyncSummary(out, succeeded, p.Target)
			return ctx.Err()
		}

		fmt.Fprintf(out, "Syncing rolling repo target %s (%s): %s -> %s\n", p.Target, p.Mode, p.SourceURL, p.DestDir)
		if p.Mode == SyncModeIncremental {
			fmt.Fprintf(out, "Note: incremental sync for %s runs with --delete directly in place; V1.0 does not support transactional rollback if interrupted or failed.\n", p.Target)
			err = runIncrementalSync(ctx, runner, out, rollingRoot, p)
		} else {
			err = runInitialSync(ctx, runner, out, rollingRoot, p)
		}
		if err != nil {
			printSyncSummary(out, succeeded, p.Target)
			return fmt.Errorf("sync rolling repo target %s (%s -> %s): %w", p.Target, p.SourceURL, p.DestDir, err)
		}
		succeeded = append(succeeded, p.Target)
	}

	fmt.Fprintf(out, "Rolling repo sync completed successfully. Targets: %s\n", strings.Join(succeeded, ", "))
	return nil
}

// ArchiveRolling executes (or previews when DryRun is true) local Rolling Repo
// archiving to <archive_root>/<archive.repo_root>/<archive.repo.rolling>/YYYY/MM/DD/<target>.
func ArchiveRolling(ctx context.Context, opts ArchiveOptions) (retErr error) {
	if opts.Config == nil {
		return errors.New("config is required")
	}
	if _, err := config.ParseCanonicalDate(opts.Date); err != nil {
		return err
	}
	runner := opts.Runner
	if runner == nil {
		runner = process.OSRunner{}
	}
	out := opts.Out
	if out == nil {
		out = io.Discard
	}

	targets := sortedCopy(opts.Targets)
	if len(targets) == 0 {
		return errors.New("at least one target is required")
	}

	rollingRoot := opts.Config.RollingRepoDir()
	archiveRoot := opts.Config.RollingArchiveDir()
	dateDir := archiveDateDir(archiveRoot, opts.Date)

	plans, err := planArchiveRolling(rollingRoot, dateDir, targets)
	if err != nil {
		return err
	}
	if _, err := runner.LookPath("dnf"); err != nil {
		return fmt.Errorf("required dependency dnf not found in PATH: %w", err)
	}

	if opts.DryRun {
		printArchiveDryRun(out, opts.Date, rollingRoot, dateDir, plans)
		return nil
	}

	// Verify reposync plugin BEFORE creating archive directories or lock files.
	if err := checkReposyncPlugin(ctx, runner); err != nil {
		return err
	}

	// Lock order is strictly Rolling Repo first, then Rolling Archive.
	repoLock, err := fsutil.AcquireLock(rollingRoot)
	if err != nil {
		return fmt.Errorf("acquire rolling repo lock in %s: %w", rollingRoot, err)
	}
	defer func() {
		if relErr := repoLock.Release(); relErr != nil {
			retErr = joinErrors(retErr, relErr)
		}
	}()

	if err := fsutil.EnsureDir(archiveRoot, 0o755); err != nil {
		return fmt.Errorf("prepare rolling archive root %s: %w", archiveRoot, err)
	}
	archiveLock, err := fsutil.AcquireLock(archiveRoot)
	if err != nil {
		return fmt.Errorf("acquire rolling archive lock in %s: %w", archiveRoot, err)
	}
	defer func() {
		if relErr := archiveLock.Release(); relErr != nil {
			retErr = joinErrors(retErr, relErr)
		}
	}()

	// Re-plan inside both locks.
	plans, err = planArchiveRolling(rollingRoot, dateDir, targets)
	if err != nil {
		return err
	}

	if err := fsutil.EnsureDir(dateDir, 0o755); err != nil {
		return fmt.Errorf("prepare archive date directory %s: %w", dateDir, err)
	}

	var succeeded []string
	for _, p := range plans {
		if ctx.Err() != nil {
			printArchiveSummary(out, succeeded, p.Target)
			return ctx.Err()
		}

		fmt.Fprintf(out, "Archiving rolling repo target %s: %s -> %s\n", p.Target, p.SourceDir, p.DestDir)
		if err := runArchiveTarget(ctx, runner, out, dateDir, p); err != nil {
			printArchiveSummary(out, succeeded, p.Target)
			return fmt.Errorf("archive rolling repo target %s (%s -> %s): %w", p.Target, p.SourceDir, p.DestDir, err)
		}
		succeeded = append(succeeded, p.Target)
	}

	fmt.Fprintf(out, "Rolling repo archive (%s) completed successfully. Targets: %s\n", opts.Date, strings.Join(succeeded, ", "))
	return nil
}

func planSyncRolling(cfg *config.Config, rollingRoot string, targets []string) ([]syncTargetPlan, error) {
	if err := fsutil.CheckNoSymlinkDirs(rollingRoot); err != nil {
		return nil, fmt.Errorf("validate rolling repo root %s: %w", rollingRoot, err)
	}

	plans := make([]syncTargetPlan, 0, len(targets))
	for _, target := range targets {
		srcURL, err := cfg.RepoTargetURL(target)
		if err != nil {
			return nil, fmt.Errorf("resolve upstream URL for target %s: %w", target, err)
		}
		dstDir := filepath.Join(rollingRoot, target)
		fi, err := os.Lstat(dstDir)
		if err != nil {
			if os.IsNotExist(err) {
				plans = append(plans, syncTargetPlan{
					Target:    target,
					SourceURL: srcURL,
					DestDir:   dstDir,
					Mode:      SyncModeInitial,
				})
				continue
			}
			return nil, fmt.Errorf("inspect destination %s for target %s: %w", dstDir, target, err)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("destination %s for target %s must not be a symlink", dstDir, target)
		}
		if !fi.IsDir() {
			return nil, fmt.Errorf("destination %s for target %s must be a directory", dstDir, target)
		}

		empty, err := fsutil.IsDirEmpty(dstDir)
		if err != nil {
			return nil, fmt.Errorf("inspect destination %s for target %s: %w", dstDir, target, err)
		}
		if empty {
			plans = append(plans, syncTargetPlan{
				Target:      target,
				SourceURL:   srcURL,
				DestDir:     dstDir,
				Mode:        SyncModeInitial,
				HadEmptyDir: true,
			})
			continue
		}

		if err := CheckBasicRepoMetadata(dstDir); err != nil {
			return nil, fmt.Errorf("destination %s for target %s is non-empty and failed metadata validation: %w", dstDir, target, err)
		}
		plans = append(plans, syncTargetPlan{
			Target:    target,
			SourceURL: srcURL,
			DestDir:   dstDir,
			Mode:      SyncModeIncremental,
		})
	}
	return plans, nil
}

func planArchiveRolling(rollingRoot, dateDir string, targets []string) ([]archiveTargetPlan, error) {
	if err := fsutil.CheckExistingDirNoSymlinks(rollingRoot); err != nil {
		return nil, fmt.Errorf("validate rolling repo source root %s: %w", rollingRoot, err)
	}
	if err := fsutil.CheckNoSymlinkDirs(dateDir); err != nil {
		return nil, fmt.Errorf("validate archive date directory %s: %w", dateDir, err)
	}

	plans := make([]archiveTargetPlan, 0, len(targets))
	for _, target := range targets {
		srcDir := filepath.Join(rollingRoot, target)
		if err := CheckBasicRepoMetadata(srcDir); err != nil {
			return nil, fmt.Errorf("source rolling repo for target %s (%s) is invalid: %w", target, srcDir, err)
		}
		dstDir := filepath.Join(dateDir, target)
		if _, err := os.Lstat(dstDir); err == nil {
			return nil, fmt.Errorf("archive destination %s for target %s already exists", dstDir, target)
		} else if !os.IsNotExist(err) {
			return nil, fmt.Errorf("inspect archive destination %s for target %s: %w", dstDir, target, err)
		}

		fileURL := (&url.URL{Scheme: "file", Path: srcDir}).String()
		plans = append(plans, archiveTargetPlan{
			Target:    target,
			SourceDir: srcDir,
			SourceURL: fileURL,
			DestDir:   dstDir,
		})
	}
	return plans, nil
}

func runInitialSync(ctx context.Context, runner process.Runner, out io.Writer, rollingRoot string, p syncTargetPlan) (retErr error) {
	tmpDir, err := fsutil.CreateTempDir(rollingRoot, ".reposync-")
	if err != nil {
		return err
	}
	defer func() {
		if rmErr := fsutil.RemoveTempDir(tmpDir); rmErr != nil {
			retErr = joinErrors(retErr, fmt.Errorf("clean up temporary repo directory %s: %w", tmpDir, rmErr))
		}
	}()

	args := buildReposyncArgs(p.Target, p.SourceURL, tmpDir, false)
	if err := runner.Run(ctx, process.Spec{
		Name:   "dnf",
		Args:   args,
		Stdout: out,
		Stderr: out,
	}); err != nil {
		return err
	}

	stagedTargetDir := filepath.Join(tmpDir, p.Target)
	if err := CheckBasicRepoMetadata(stagedTargetDir); err != nil {
		return fmt.Errorf("staged repo metadata validation failed in %s: %w", stagedTargetDir, err)
	}

	// If an empty destination directory existed, re-verify it is still an empty real directory before removal.
	if fi, err := os.Lstat(p.DestDir); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return fmt.Errorf("destination %s changed to non-directory or symlink before publish", p.DestDir)
		}
		empty, emptyErr := fsutil.IsDirEmpty(p.DestDir)
		if emptyErr != nil {
			return fmt.Errorf("re-check empty destination %s: %w", p.DestDir, emptyErr)
		}
		if !empty {
			return fmt.Errorf("destination %s became non-empty before publish", p.DestDir)
		}
		if err := os.Remove(p.DestDir); err != nil {
			return fmt.Errorf("remove empty destination %s before publish: %w", p.DestDir, err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect destination %s before publish: %w", p.DestDir, err)
	}

	if err := fsutil.RenameDirIfNotExists(stagedTargetDir, p.DestDir); err != nil {
		return fmt.Errorf("publish staged repo to %s: %w", p.DestDir, err)
	}
	return nil
}

func runIncrementalSync(ctx context.Context, runner process.Runner, out io.Writer, rollingRoot string, p syncTargetPlan) error {
	args := buildReposyncArgs(p.Target, p.SourceURL, rollingRoot, true)
	if err := runner.Run(ctx, process.Spec{
		Name:   "dnf",
		Args:   args,
		Stdout: out,
		Stderr: out,
	}); err != nil {
		return err
	}
	if err := CheckBasicRepoMetadata(p.DestDir); err != nil {
		return fmt.Errorf("post-sync repo metadata validation failed in %s: %w", p.DestDir, err)
	}
	return nil
}

func runArchiveTarget(ctx context.Context, runner process.Runner, out io.Writer, dateDir string, p archiveTargetPlan) (retErr error) {
	tmpDir, err := fsutil.CreateTempDir(dateDir, ".reposync-")
	if err != nil {
		return err
	}
	defer func() {
		if rmErr := fsutil.RemoveTempDir(tmpDir); rmErr != nil {
			retErr = joinErrors(retErr, fmt.Errorf("clean up temporary archive directory %s: %w", tmpDir, rmErr))
		}
	}()

	args := buildReposyncArgs(p.Target, p.SourceURL, tmpDir, false)
	if err := runner.Run(ctx, process.Spec{
		Name:   "dnf",
		Args:   args,
		Stdout: out,
		Stderr: out,
	}); err != nil {
		return err
	}

	stagedTargetDir := filepath.Join(tmpDir, p.Target)
	if err := CheckBasicRepoMetadata(stagedTargetDir); err != nil {
		return fmt.Errorf("staged archive metadata validation failed in %s: %w", stagedTargetDir, err)
	}

	if err := fsutil.RenameDirIfNotExists(stagedTargetDir, p.DestDir); err != nil {
		return fmt.Errorf("publish staged archive to %s: %w", p.DestDir, err)
	}
	return nil
}

// buildReposyncArgs builds DNF 4 reposync arguments for a single target.
// It places dnfReleaseverArg before the reposync subcommand to skip host rpmdb
// detection, and limits syncing to target using --repofrompath and --repoid.
func buildReposyncArgs(target, sourceURL, downloadPath string, deleteFlag bool) []string {
	args := []string{
		dnfReleaseverArg,
		fmt.Sprintf("--repofrompath=%s,%s", target, sourceURL),
		fmt.Sprintf("--setopt=%s.skip_if_unavailable=False", target),
		"reposync",
		fmt.Sprintf("--repoid=%s", target),
		fmt.Sprintf("--download-path=%s", downloadPath),
		"--download-metadata",
	}
	if deleteFlag {
		args = append(args, "--delete")
	}
	return args
}

// checkReposyncPlugin verifies that the DNF 4 reposync plugin is available
// without reading the host rpmdb.
func checkReposyncPlugin(ctx context.Context, runner process.Runner) error {
	args := []string{dnfReleaseverArg, "reposync", "--help"}
	if err := runner.Run(ctx, process.Spec{
		Name:   "dnf",
		Args:   args,
		Stdout: io.Discard,
	}); err != nil {
		return fmt.Errorf("DNF reposync plugin check failed (dnf %s): %w", strings.Join(args, " "), err)
	}
	return nil
}

func archiveDateDir(archiveRoot, dateStr string) string {
	parts := strings.Split(dateStr, "-")
	return filepath.Join(archiveRoot, parts[0], parts[1], parts[2])
}

func printSyncDryRun(out io.Writer, rollingRoot string, plans []syncTargetPlan) {
	fmt.Fprintf(out, "[DRY-RUN] Rolling Repo Sync\n")
	fmt.Fprintf(out, "Rolling repo root: %s\n", rollingRoot)
	fmt.Fprintf(out, "Note: DNF reposync plugin check (dnf %s reposync --help) is skipped in --dry-run and runs during real execution.\n", dnfReleaseverArg)
	for _, p := range plans {
		fmt.Fprintf(out, "\nTarget: %s\n", p.Target)
		fmt.Fprintf(out, "  Mode: %s\n", p.Mode)
		fmt.Fprintf(out, "  Source URL: %s\n", p.SourceURL)
		fmt.Fprintf(out, "  Destination: %s\n", p.DestDir)
		if p.Mode == SyncModeInitial {
			tmpPlaceholder := filepath.Join(rollingRoot, tempPlaceholderDirName)
			args := buildReposyncArgs(p.Target, p.SourceURL, tmpPlaceholder, false)
			fmt.Fprintf(out, "  Staging temp dir: %s (placeholder)\n", tmpPlaceholder)
			fmt.Fprintf(out, "  Command: dnf %s\n", strings.Join(args, " "))
			if p.HadEmptyDir {
				fmt.Fprintf(out, "  Publish: verify empty destination, remove empty dir, rename staged target into place\n")
			} else {
				fmt.Fprintf(out, "  Publish: verify metadata, rename staged target into place\n")
			}
		} else {
			args := buildReposyncArgs(p.Target, p.SourceURL, rollingRoot, true)
			fmt.Fprintf(out, "  Command: dnf %s\n", strings.Join(args, " "))
			fmt.Fprintf(out, "  Warning: incremental sync uses --delete directly against the live repo directory; V1.0 provides no transactional rollback on failure.\n")
		}
	}
}

func printArchiveDryRun(out io.Writer, dateStr, rollingRoot, dateDir string, plans []archiveTargetPlan) {
	fmt.Fprintf(out, "[DRY-RUN] Rolling Repo Archive\n")
	fmt.Fprintf(out, "Archive date: %s\n", dateStr)
	fmt.Fprintf(out, "Source repo root: %s\n", rollingRoot)
	fmt.Fprintf(out, "Archive date directory: %s\n", dateDir)
	fmt.Fprintf(out, "Note: Archive never passes --delete and locks Rolling Repo before Rolling Archive during real execution.\n")
	tmpPlaceholder := filepath.Join(dateDir, tempPlaceholderDirName)
	for _, p := range plans {
		args := buildReposyncArgs(p.Target, p.SourceURL, tmpPlaceholder, false)
		fmt.Fprintf(out, "\nTarget: %s\n", p.Target)
		fmt.Fprintf(out, "  Source dir: %s\n", p.SourceDir)
		fmt.Fprintf(out, "  Source URL: %s\n", p.SourceURL)
		fmt.Fprintf(out, "  Destination: %s\n", p.DestDir)
		fmt.Fprintf(out, "  Staging temp dir: %s (placeholder)\n", tmpPlaceholder)
		fmt.Fprintf(out, "  Command: dnf %s\n", strings.Join(args, " "))
	}
}

func printSyncSummary(out io.Writer, succeeded []string, failedTarget string) {
	if len(succeeded) > 0 {
		fmt.Fprintf(out, "Succeeded targets (preserved): %s\n", strings.Join(succeeded, ", "))
	} else {
		fmt.Fprintf(out, "Succeeded targets: none\n")
	}
	fmt.Fprintf(out, "Failed target: %s\n", failedTarget)
}

func printArchiveSummary(out io.Writer, succeeded []string, failedTarget string) {
	if len(succeeded) > 0 {
		fmt.Fprintf(out, "Archived targets (preserved): %s\n", strings.Join(succeeded, ", "))
	} else {
		fmt.Fprintf(out, "Archived targets: none\n")
	}
	fmt.Fprintf(out, "Failed target: %s\n", failedTarget)
}

func sortedCopy(in []string) []string {
	cp := append([]string(nil), in...)
	sort.Strings(cp)
	return cp
}

func joinErrors(base, extra error) error {
	if base == nil {
		return extra
	}
	if extra == nil {
		return base
	}
	return fmt.Errorf("%w; additionally: %v", base, extra)
}
