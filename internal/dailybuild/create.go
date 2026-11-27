package dailybuild

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/openRuyi-Project/ruyi-deck/internal/config"
	"github.com/openRuyi-Project/ruyi-deck/internal/fsutil"
	"github.com/openRuyi-Project/ruyi-deck/internal/process"
)

// Options configures a Dailybuild release creation invocation.
type Options struct {
	Config           *config.Config
	Targets          []string
	Date             string // optional; defaults to invocation time in cfg.Location
	DryRun           bool
	Runner           process.Runner
	HTTPClient       *http.Client
	GitHubAPIBaseURL string // optional override for testing
	Now              func() time.Time
	Out              io.Writer
}

type sourceFetcher struct {
	cfg              *config.Config
	httpClient       *http.Client
	runner           process.Runner
	githubAPIBaseURL string
	cacheDir         string
	out              io.Writer

	actions githubActionsCache
	release githubReleaseCache
	rpms    map[rpmCacheKey]rpmCacheEntry
}

type targetPlan struct {
	Target string
	Specs  []targetArtifactSpec
}

type precheckPlan struct {
	Date            string
	InvocationTime  time.Time
	RollingDir      string
	DateDir         string
	DateDirExists   bool
	ExistingTargets []string
	SelectedTargets []targetPlan
	NeedsRPMTools   bool
	CurrentPlan     CurrentPlan
	RetentionPlan   RetentionPlan
	MissingAfter    []string
}

type targetFailure struct {
	Target string
	Err    error
}

// Create executes (or previews when DryRun is true) the V1.0 Dailybuild creation
// workflow for the selected targets.
func Create(ctx context.Context, opts Options) (retErr error) {
	if opts.Config == nil {
		return errors.New("config is required")
	}
	cfg := opts.Config

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	// Capture invocation timestamp once so default date, retention window, and
	// copyright year remain consistent even if downloads span midnight.
	invocationTime := nowFn().In(cfg.Location)

	dateStr := opts.Date
	if dateStr == "" {
		dateStr = invocationTime.Format("2006-01-02")
	} else {
		if _, err := config.ParseCanonicalDate(dateStr); err != nil {
			return err
		}
	}

	runner := opts.Runner
	if runner == nil {
		runner = process.OSRunner{}
	}
	httpClient := WrapHTTPClient(opts.HTTPClient)
	apiBase := opts.GitHubAPIBaseURL
	if apiBase == "" {
		apiBase = defaultGitHubAPIBaseURL
	}
	out := opts.Out
	if out == nil {
		out = io.Discard
	}

	targets := append([]string(nil), opts.Targets...)
	sort.Strings(targets)
	if len(targets) == 0 {
		return errors.New("at least one dailybuild target is required")
	}

	plan, err := buildPrecheckPlan(cfg, targets, dateStr, invocationTime, runner)
	if err != nil {
		return err
	}

	if opts.DryRun {
		printDryRunPlan(out, cfg, plan, apiBase)
		return nil
	}

	// Prepare rolling releases root and acquire local flock before modifying anything.
	if err := fsutil.EnsureDir(plan.RollingDir, 0o755); err != nil {
		return fmt.Errorf("prepare rolling releases directory %s: %w", plan.RollingDir, err)
	}
	lock, err := fsutil.AcquireLock(plan.RollingDir)
	if err != nil {
		return fmt.Errorf("acquire dailybuild lock in %s: %w", plan.RollingDir, err)
	}
	defer func() {
		if relErr := lock.Release(); relErr != nil {
			retErr = joinErr(retErr, relErr)
		}
	}()

	// Re-run precheck inside the lock to avoid stale filesystem assumptions.
	plan, err = buildPrecheckPlan(cfg, targets, dateStr, invocationTime, runner)
	if err != nil {
		return err
	}

	if err := fsutil.EnsureDir(cfg.Paths.StagingRoot, 0o700); err != nil {
		return fmt.Errorf("prepare staging root %s: %w", cfg.Paths.StagingRoot, err)
	}
	workDir, err := fsutil.CreateTempDir(cfg.Paths.StagingRoot, ".dailybuild-")
	if err != nil {
		return fmt.Errorf("create dailybuild staging workdir: %w", err)
	}
	defer func() {
		if rmErr := fsutil.RemoveTempDir(workDir); rmErr != nil {
			retErr = joinErr(retErr, fmt.Errorf("clean up staging directory %s: %w", workDir, rmErr))
		}
	}()

	// Re-confirm staging workdir and release directory share the same filesystem.
	if err := fsutil.CheckSameFilesystem(workDir, plan.RollingDir); err != nil {
		return err
	}

	cacheDir := filepath.Join(workDir, "cache")
	if err := os.Mkdir(cacheDir, 0o700); err != nil {
		return fmt.Errorf("create staging cache dir: %w", err)
	}
	publishRoot := filepath.Join(workDir, "publish")
	if err := os.Mkdir(publishRoot, 0o700); err != nil {
		return fmt.Errorf("create staging publish dir: %w", err)
	}

	fetcher := &sourceFetcher{
		cfg:              cfg,
		httpClient:       httpClient,
		runner:           runner,
		githubAPIBaseURL: apiBase,
		cacheDir:         cacheDir,
		out:              out,
		rpms:             make(map[rpmCacheKey]rpmCacheEntry),
	}

	publishedSet := make(map[string]struct{}, len(plan.ExistingTargets)+len(plan.SelectedTargets))
	for _, t := range plan.ExistingTargets {
		publishedSet[t] = struct{}{}
	}
	dateDirExists := plan.DateDirExists
	copyrightYear := invocationTime.Year()

	var newlyPublished []string
	var failures []targetFailure
	var fatalErr error

	for _, tp := range plan.SelectedTargets {
		if ctx.Err() != nil {
			fatalErr = ctx.Err()
			break
		}

		fmt.Fprintf(out, "Preparing dailybuild %s for target %s...\n", dateStr, tp.Target)

		var stagedDateDir string
		var stagedTargetDir string
		if !dateDirExists {
			stagedDateDir = filepath.Join(publishRoot, fmt.Sprintf("date-%s", tp.Target))
			stagedTargetDir = filepath.Join(stagedDateDir, tp.Target)
			if err := os.MkdirAll(stagedTargetDir, 0o755); err != nil {
				fatalErr = fmt.Errorf("create staged date directory for %s: %w", tp.Target, err)
				break
			}
		} else {
			stagedTargetDir = filepath.Join(publishRoot, fmt.Sprintf("target-%s", tp.Target))
			if err := os.Mkdir(stagedTargetDir, 0o755); err != nil {
				fatalErr = fmt.Errorf("create staged target directory for %s: %w", tp.Target, err)
				break
			}
		}

		targetErr := fetcher.prepareTargetArtifacts(ctx, tp, stagedTargetDir)
		if targetErr != nil {
			if errors.Is(targetErr, context.Canceled) || ctx.Err() != nil {
				fatalErr = ctx.Err()
				break
			}
			fmt.Fprintf(out, "Target %s failed: %v\n", tp.Target, targetErr)
			failures = append(failures, targetFailure{Target: tp.Target, Err: targetErr})
			continue
		}

		if err := validateStagedTargetArtifacts(stagedTargetDir, tp.Specs); err != nil {
			fmt.Fprintf(out, "Target %s failed validation: %v\n", tp.Target, err)
			failures = append(failures, targetFailure{Target: tp.Target, Err: err})
			continue
		}

		if err := generateSHA256SUMS(stagedTargetDir, tp.Specs); err != nil {
			fmt.Fprintf(out, "Target %s failed SHA256SUMS generation: %v\n", tp.Target, err)
			failures = append(failures, targetFailure{Target: tp.Target, Err: err})
			continue
		}

		// Compute missing targets including this target so its initial index.html is accurate.
		prospectivePublished := copySetWith(publishedSet, tp.Target)
		missingNow := computeMissingDailybuildTargets(cfg, prospectivePublished)
		if err := renderTargetIndexHTML(cfg, stagedTargetDir, dateStr, tp.Target, tp.Specs, copyrightYear, missingNow); err != nil {
			fmt.Fprintf(out, "Target %s failed index.html generation: %v\n", tp.Target, err)
			failures = append(failures, targetFailure{Target: tp.Target, Err: err})
			continue
		}

		if err := validateStagedTargetMetadata(stagedTargetDir); err != nil {
			fmt.Fprintf(out, "Target %s failed metadata check: %v\n", tp.Target, err)
			failures = append(failures, targetFailure{Target: tp.Target, Err: err})
			continue
		}

		// Publish atomically via rename.
		if !dateDirExists {
			if err := fsutil.RenameDirIfNotExists(stagedDateDir, plan.DateDir); err != nil {
				fatalErr = fmt.Errorf("publish date directory %s with initial target %s: %w", plan.DateDir, tp.Target, err)
				break
			}
			dateDirExists = true
		} else {
			dstTargetDir := filepath.Join(plan.DateDir, tp.Target)
			if err := fsutil.RenameDirIfNotExists(stagedTargetDir, dstTargetDir); err != nil {
				fatalErr = fmt.Errorf("publish target %s to %s: %w", tp.Target, dstTargetDir, err)
				break
			}
		}

		publishedSet[tp.Target] = struct{}{}
		newlyPublished = append(newlyPublished, tp.Target)
		fmt.Fprintf(out, "Published dailybuild %s target %s -> %s\n", dateStr, tp.Target, filepath.Join(plan.DateDir, tp.Target))

		// Refresh index.html for all previously published targets of this date so
		// their missing-target notice reflects the newly published target.
		if err := refreshExistingTargetIndexes(cfg, plan.DateDir, dateStr, publishedSet, tp.Target, copyrightYear); err != nil {
			fatalErr = fmt.Errorf("refresh index.html for existing targets in %s: %w", plan.DateDir, err)
			break
		}
	}

	printTargetRunSummary(out, newlyPublished, failures)

	if fatalErr != nil {
		return fatalErr
	}

	if len(newlyPublished) == 0 {
		if len(failures) > 0 {
			return formatTargetFailures(failures)
		}
		return errors.New("no dailybuild targets were published")
	}

	// Emit incomplete release warning if any enabled dailybuild target is still absent.
	missingFinal := computeMissingDailybuildTargets(cfg, publishedSet)
	if len(missingFinal) > 0 {
		fmt.Fprintf(out, "Warning: Dailybuild %s is incomplete.\nMissing targets: %s\n",
			dateStr, strings.Join(missingFinal, ", "))
	}

	// Step 14: Update or preserve current symlink.
	currentPlan, err := ApplyCurrentUpdate(plan.RollingDir, cfg.Dailybuild.CurrentLink, dateStr)
	if err != nil {
		return err
	}
	switch currentPlan.Action {
	case CurrentActionCreate:
		fmt.Fprintf(out, "Created %s -> %s\n", currentPlan.LinkPath, dateStr)
	case CurrentActionAdvance:
		fmt.Fprintf(out, "Updated %s -> %s (previous: %s)\n", currentPlan.LinkPath, dateStr, currentPlan.ExistingDate)
	case CurrentActionKeepSame:
		fmt.Fprintf(out, "Kept %s -> %s\n", currentPlan.LinkPath, currentPlan.ExistingDate)
	case CurrentActionKeepNewer:
		fmt.Fprintf(out, "Preserved newer %s -> %s (did not downgrade to %s)\n", currentPlan.LinkPath, currentPlan.ExistingDate, dateStr)
	}

	// Step 15: Re-read current symlink and clean up expired release directories.
	activeCurrent, _, err := InspectCurrent(plan.RollingDir, cfg.Dailybuild.CurrentLink)
	if err != nil {
		return err
	}
	retPlan, err := PlanRetention(cfg, plan.RollingDir, invocationTime, activeCurrent, dateStr)
	if err != nil {
		return err
	}
	deleted, err := ApplyRetention(plan.RollingDir, retPlan)
	if err != nil {
		if len(deleted) > 0 {
			fmt.Fprintf(out, "Removed expired dailybuilds before error: %s\n", strings.Join(deleted, ", "))
		}
		return err
	}
	if len(deleted) > 0 {
		fmt.Fprintf(out, "Removed expired dailybuilds: %s\n", strings.Join(deleted, ", "))
	}

	if len(failures) > 0 {
		return formatTargetFailures(failures)
	}
	return nil
}

func (s *sourceFetcher) prepareTargetArtifacts(ctx context.Context, tp targetPlan, stagedTargetDir string) error {
	for _, spec := range tp.Specs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		dstPath := filepath.Join(stagedTargetDir, spec.Filename)
		var err error
		switch spec.Source.Type {
		case config.SourceTypeStatic:
			var resolvedURL string
			resolvedURL, err = s.cfg.ResolveStaticArtifactURL(spec.Source)
			if err == nil {
				fmt.Fprintf(s.out, "Downloading [%s/%s] %s -> %s\n", tp.Target, spec.Artifact.ID, resolvedURL, spec.Filename)
				_, err = downloadToFile(ctx, s.httpClient, downloadRequest{
					URL:      resolvedURL,
					Label:    fmt.Sprintf("%s (%s)", spec.Artifact.ID, resolvedURL),
					DestPath: dstPath,
					FilePerm: 0o644,
				})
			}
		case config.SourceTypeGitHub:
			fmt.Fprintf(s.out, "Extracting [%s/%s] from GitHub Actions ZIP (match %q) -> %s\n", tp.Target, spec.Artifact.ID, spec.Source.Match, spec.Filename)
			err = s.fetchGitHubActionsArtifact(ctx, spec.Source.Match, dstPath)
		case config.SourceTypeGitHubRelease:
			fmt.Fprintf(s.out, "Downloading [%s/%s] from GitHub Release (match %q) -> %s\n", tp.Target, spec.Artifact.ID, spec.Source.Match, spec.Filename)
			err = s.fetchGitHubReleaseArtifact(ctx, spec.Source.Match, dstPath)
		case config.SourceTypeRPM:
			fmt.Fprintf(s.out, "Extracting [%s/%s] from RPM %s.%s (%s) -> %s\n", tp.Target, spec.Artifact.ID, spec.Source.Package, spec.Source.Architecture, spec.Source.InternalPath, spec.Filename)
			err = s.fetchRPMArtifact(ctx, tp.Target, spec.Source, dstPath)
		default:
			err = fmt.Errorf("unsupported source type %q", spec.Source.Type)
		}

		if err == nil {
			if _, checkErr := fsutil.CheckRegularNonEmptyFile(dstPath); checkErr != nil {
				err = checkErr
			}
		}

		if err != nil {
			if errors.Is(err, context.Canceled) || ctx.Err() != nil {
				_ = os.Remove(dstPath)
				return ctx.Err()
			}
			_ = os.Remove(dstPath)
			if spec.Artifact.Required {
				return fmt.Errorf("required artifact %q (%s): %w", spec.Artifact.ID, spec.Filename, err)
			}
			fmt.Fprintf(s.out, "Warning: optional artifact %q (%s) for target %s unavailable: %v\n",
				spec.Artifact.ID, spec.Filename, tp.Target, err)
		}
	}
	return nil
}

func buildPrecheckPlan(cfg *config.Config, targets []string, dateStr string, invocationTime time.Time, runner process.Runner) (precheckPlan, error) {
	rollingDir := cfg.RollingReleasesDir()
	dateDir := filepath.Join(rollingDir, dateStr)

	selectedPlans := make([]targetPlan, 0, len(targets))
	needsRPMTools := false
	for _, target := range targets {
		specs, err := resolveTargetArtifactSpecs(cfg, target, dateStr)
		if err != nil {
			return precheckPlan{}, err
		}
		if len(specs) == 0 {
			return precheckPlan{}, fmt.Errorf("no manifest artifacts defined for target %q", target)
		}
		for _, spec := range specs {
			if spec.Source.Type == config.SourceTypeRPM {
				needsRPMTools = true
			}
			if spec.Source.Type == config.SourceTypeStatic {
				if _, err := cfg.ResolveStaticArtifactURL(spec.Source); err != nil {
					return precheckPlan{}, fmt.Errorf("resolve static URL for %s/%s: %w", target, spec.Artifact.ID, err)
				}
			}
		}
		selectedPlans = append(selectedPlans, targetPlan{Target: target, Specs: specs})
	}

	// Dependency checks must occur before creating directories, locks, or staging.
	if needsRPMTools {
		if _, err := runner.LookPath("rpm2cpio"); err != nil {
			return precheckPlan{}, fmt.Errorf("required dependency rpm2cpio not found in PATH: %w", err)
		}
		if _, err := runner.LookPath("cpio"); err != nil {
			return precheckPlan{}, fmt.Errorf("required dependency cpio not found in PATH: %w", err)
		}
	}

	if err := fsutil.CheckNoSymlinkDirs(rollingDir); err != nil {
		return precheckPlan{}, fmt.Errorf("validate rolling releases root %s: %w", rollingDir, err)
	}
	if err := fsutil.CheckNoSymlinkDirs(cfg.Paths.StagingRoot); err != nil {
		return precheckPlan{}, fmt.Errorf("validate staging root %s: %w", cfg.Paths.StagingRoot, err)
	}
	if err := fsutil.CheckSameFilesystem(cfg.Paths.StagingRoot, rollingDir); err != nil {
		return precheckPlan{}, err
	}

	currentPlan, err := PlanCurrentUpdate(rollingDir, cfg.Dailybuild.CurrentLink, dateStr)
	if err != nil {
		return precheckPlan{}, err
	}

	dateDirExists, existingTargets, err := inspectAndAuditDateDir(cfg, dateDir, dateStr, targets)
	if err != nil {
		return precheckPlan{}, err
	}

	// Predict current target and retention candidates for dry-run preview.
	expectedCurrent := currentPlan.ExistingDate
	if currentPlan.Action == CurrentActionCreate || currentPlan.Action == CurrentActionAdvance {
		expectedCurrent = dateStr
	}
	retPlan, err := PlanRetention(cfg, rollingDir, invocationTime, expectedCurrent, dateStr)
	if err != nil {
		return precheckPlan{}, err
	}

	expectedPublished := make(map[string]struct{}, len(existingTargets)+len(targets))
	for _, t := range existingTargets {
		expectedPublished[t] = struct{}{}
	}
	for _, t := range targets {
		expectedPublished[t] = struct{}{}
	}
	missingAfter := computeMissingDailybuildTargets(cfg, expectedPublished)

	return precheckPlan{
		Date:            dateStr,
		InvocationTime:  invocationTime,
		RollingDir:      rollingDir,
		DateDir:         dateDir,
		DateDirExists:   dateDirExists,
		ExistingTargets: existingTargets,
		SelectedTargets: selectedPlans,
		NeedsRPMTools:   needsRPMTools,
		CurrentPlan:     currentPlan,
		RetentionPlan:   retPlan,
		MissingAfter:    missingAfter,
	}, nil
}

func resolveTargetArtifactSpecs(cfg *config.Config, target, dateStr string) ([]targetArtifactSpec, error) {
	arts := cfg.ArtifactsForTarget(target)
	specs := make([]targetArtifactSpec, 0, len(arts))
	for _, art := range arts {
		filename, err := config.ExpandFilename(art.Filename, dateStr, target)
		if err != nil {
			return nil, fmt.Errorf("expand filename for artifact %q target %s: %w", art.ID, target, err)
		}
		specs = append(specs, targetArtifactSpec{
			Artifact: art,
			Source:   art.Sources[target],
			Filename: filename,
		})
	}
	return specs, nil
}

func inspectAndAuditDateDir(cfg *config.Config, dateDir, dateStr string, selectedTargets []string) (bool, []string, error) {
	fi, err := os.Lstat(dateDir)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil, nil
		}
		return false, nil, fmt.Errorf("inspect date directory %s: %w", dateDir, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return false, nil, fmt.Errorf("date directory %s must not be a symlink", dateDir)
	}
	if !fi.IsDir() {
		return false, nil, fmt.Errorf("date path %s must be a directory", dateDir)
	}

	selectedSet := make(map[string]struct{}, len(selectedTargets))
	for _, t := range selectedTargets {
		selectedSet[t] = struct{}{}
	}

	entries, err := os.ReadDir(dateDir)
	if err != nil {
		return false, nil, fmt.Errorf("read date directory %s: %w", dateDir, err)
	}

	var existingTargets []string
	for _, entry := range entries {
		name := entry.Name()
		if !config.IsDailybuildTarget(name) {
			return false, nil, fmt.Errorf("date directory %s contains unknown or disallowed entry %q", dateDir, name)
		}
		childPath := filepath.Join(dateDir, name)
		cfi, err := os.Lstat(childPath)
		if err != nil {
			return false, nil, fmt.Errorf("inspect existing target directory %s: %w", childPath, err)
		}
		if cfi.Mode()&os.ModeSymlink != 0 || !cfi.IsDir() {
			return false, nil, fmt.Errorf("existing target entry %s must be a real directory", childPath)
		}
		if _, conflict := selectedSet[name]; conflict {
			return false, nil, fmt.Errorf("target %q is already published in %s", name, dateDir)
		}
		if err := auditExistingTargetDir(cfg, childPath, name, dateStr); err != nil {
			return false, nil, fmt.Errorf("existing published target %s failed validation: %w", childPath, err)
		}
		existingTargets = append(existingTargets, name)
	}

	sort.Strings(existingTargets)
	return true, existingTargets, nil
}

// auditExistingTargetDir validates an already-published target directory against
// the current manifest (allowed filenames, required artifacts, non-empty regular
// files, SHA256SUMS, and index.html) without recomputing existing SHA256SUMS.
func auditExistingTargetDir(cfg *config.Config, targetDir, target, dateStr string) error {
	specs, err := resolveTargetArtifactSpecs(cfg, target, dateStr)
	if err != nil {
		return err
	}
	allowed := make(map[string]bool, len(specs))
	required := make(map[string]bool)
	for _, spec := range specs {
		allowed[spec.Filename] = true
		if spec.Artifact.Required {
			required[spec.Filename] = true
		}
	}

	entries, err := os.ReadDir(targetDir)
	if err != nil {
		return fmt.Errorf("read directory %s: %w", targetDir, err)
	}

	present := make(map[string]bool, len(entries))
	artifactCount := 0
	for _, entry := range entries {
		name := entry.Name()
		p := filepath.Join(targetDir, name)
		if _, err := fsutil.CheckRegularNonEmptyFile(p); err != nil {
			return err
		}
		present[name] = true
		if name == checksumFileName || name == indexFileName {
			continue
		}
		if !allowed[name] {
			return fmt.Errorf("unexpected file %q in existing target directory %s", name, targetDir)
		}
		artifactCount++
	}

	if !present[checksumFileName] {
		return fmt.Errorf("missing %s in %s", checksumFileName, targetDir)
	}
	if !present[indexFileName] {
		return fmt.Errorf("missing %s in %s", indexFileName, targetDir)
	}
	if artifactCount == 0 {
		return fmt.Errorf("existing target directory %s contains no artifact files", targetDir)
	}
	for reqName := range required {
		if !present[reqName] {
			return fmt.Errorf("missing required artifact %q in %s", reqName, targetDir)
		}
	}
	return nil
}

func validateStagedTargetArtifacts(stagedTargetDir string, specs []targetArtifactSpec) error {
	presentCount := 0
	for _, spec := range specs {
		p := filepath.Join(stagedTargetDir, spec.Filename)
		_, err := os.Lstat(p)
		if err != nil {
			if os.IsNotExist(err) {
				if spec.Artifact.Required {
					return fmt.Errorf("required artifact %q (%s) is missing", spec.Artifact.ID, spec.Filename)
				}
				continue
			}
			return fmt.Errorf("inspect staged artifact %s: %w", spec.Filename, err)
		}
		if _, err := fsutil.CheckRegularNonEmptyFile(p); err != nil {
			return fmt.Errorf("invalid staged artifact %s: %w", spec.Filename, err)
		}
		presentCount++
	}
	if presentCount == 0 {
		return errors.New("refusing to publish target with zero artifacts")
	}
	return nil
}

func validateStagedTargetMetadata(stagedTargetDir string) error {
	if _, err := fsutil.CheckRegularNonEmptyFile(filepath.Join(stagedTargetDir, checksumFileName)); err != nil {
		return fmt.Errorf("invalid %s: %w", checksumFileName, err)
	}
	if _, err := fsutil.CheckRegularNonEmptyFile(filepath.Join(stagedTargetDir, indexFileName)); err != nil {
		return fmt.Errorf("invalid %s: %w", indexFileName, err)
	}
	return nil
}

func refreshExistingTargetIndexes(cfg *config.Config, dateDir, dateStr string, publishedSet map[string]struct{}, justPublished string, copyrightYear int) error {
	missingTargets := computeMissingDailybuildTargets(cfg, publishedSet)

	targets := make([]string, 0, len(publishedSet))
	for t := range publishedSet {
		if t == justPublished {
			continue
		}
		targets = append(targets, t)
	}
	sort.Strings(targets)

	for _, t := range targets {
		specs, err := resolveTargetArtifactSpecs(cfg, t, dateStr)
		if err != nil {
			return err
		}
		targetDir := filepath.Join(dateDir, t)
		if err := renderTargetIndexHTML(cfg, targetDir, dateStr, t, specs, copyrightYear, missingTargets); err != nil {
			return fmt.Errorf("refresh index.html for target %s: %w", t, err)
		}
	}
	return nil
}

func computeMissingDailybuildTargets(cfg *config.Config, publishedSet map[string]struct{}) []string {
	var missing []string
	for _, enabled := range cfg.EnabledDailybuildTargets() {
		if _, ok := publishedSet[enabled]; !ok {
			missing = append(missing, enabled)
		}
	}
	sort.Strings(missing)
	return missing
}

func copySetWith(src map[string]struct{}, add string) map[string]struct{} {
	cp := make(map[string]struct{}, len(src)+1)
	for k := range src {
		cp[k] = struct{}{}
	}
	cp[add] = struct{}{}
	return cp
}

func printDryRunPlan(out io.Writer, cfg *config.Config, plan precheckPlan, apiBase string) {
	fmt.Fprintf(out, "[DRY-RUN] Dailybuild Release Creation\n")
	fmt.Fprintf(out, "Date: %s (timezone: %s)\n", plan.Date, cfg.Timezone)
	fmt.Fprintf(out, "Rolling releases directory: %s\n", plan.RollingDir)
	fmt.Fprintf(out, "Target date directory: %s (exists: %v)\n", plan.DateDir, plan.DateDirExists)
	fmt.Fprintf(out, "Staging root: %s\n", cfg.Paths.StagingRoot)
	if len(plan.ExistingTargets) > 0 {
		fmt.Fprintf(out, "Existing published targets for %s: %s (index.html will be refreshed)\n",
			plan.Date, strings.Join(plan.ExistingTargets, ", "))
	}

	ghTokenStatus := tokenStatusLabel(cfg.Sources.Dailybuild.GitHub.Token)
	grTokenStatus := tokenStatusLabel(cfg.Sources.Dailybuild.GitHubRelease.Token)
	gh := cfg.Sources.Dailybuild.GitHub
	gr := cfg.Sources.Dailybuild.GitHubRelease

	for _, tp := range plan.SelectedTargets {
		fmt.Fprintf(out, "\nTarget: %s -> %s\n", tp.Target, filepath.Join(plan.DateDir, tp.Target))
		for _, spec := range tp.Specs {
			reqLabel := "optional"
			if spec.Artifact.Required {
				reqLabel = "required"
			}
			switch spec.Source.Type {
			case config.SourceTypeStatic:
				resolvedURL, _ := cfg.ResolveStaticArtifactURL(spec.Source)
				fmt.Fprintf(out, "  - [%s] %s (%s): static URL %s\n", spec.Artifact.ID, spec.Filename, reqLabel, resolvedURL)
			case config.SourceTypeGitHub:
				runsAPI := fmt.Sprintf("%s/repos/%s/%s/actions/workflows/%s/runs?status=success",
					strings.TrimRight(apiBase, "/"), url.PathEscape(gh.Owner), url.PathEscape(gh.Repository), url.PathEscape(gh.Workflow))
				fmt.Fprintf(out, "  - [%s] %s (%s): GitHub Actions API %s, artifact=%q, match=%q, token=%s\n",
					spec.Artifact.ID, spec.Filename, reqLabel, runsAPI, gh.ArtifactName, spec.Source.Match, ghTokenStatus)
			case config.SourceTypeGitHubRelease:
				relAPI := fmt.Sprintf("%s/repos/%s/%s/releases/latest",
					strings.TrimRight(apiBase, "/"), url.PathEscape(gr.Owner), url.PathEscape(gr.Repository))
				fmt.Fprintf(out, "  - [%s] %s (%s): GitHub Release API %s, match=%q, token=%s\n",
					spec.Artifact.ID, spec.Filename, reqLabel, relAPI, spec.Source.Match, grTokenStatus)
			case config.SourceTypeRPM:
				ovmfBase := cfg.Targets[tp.Target].Dailybuild.OVMFBaseURL
				fmt.Fprintf(out, "  - [%s] %s (%s): RPM discovery (repodata/repomd.xml -> HTML index fallback) at %s, package=%s, arch=%s, internal_path=%s, tools=rpm2cpio+cpio\n",
					spec.Artifact.ID, spec.Filename, reqLabel, ovmfBase, spec.Source.Package, spec.Source.Architecture, spec.Source.InternalPath)
			}
		}
		fmt.Fprintf(out, "  Metadata: generate SHA256SUMS and index.html (channel=%s)\n", cfg.Dailybuild.Channel)
	}

	fmt.Fprintf(out, "\nPublish management (conditional on at least one published target):\n")
	fmt.Fprintf(out, "  Current link (%s): %s (current=%q -> target=%q)\n",
		plan.CurrentPlan.LinkPath, plan.CurrentPlan.Action, plan.CurrentPlan.ExistingDate, plan.CurrentPlan.TargetDate)
	if len(plan.MissingAfter) > 0 {
		fmt.Fprintf(out, "  Expected missing targets notice: %s\n", strings.Join(plan.MissingAfter, ", "))
	}
	fmt.Fprintf(out, "  Retention: keep %d calendar days (cutoff=%s, today=%s, protected=%s)\n",
		plan.RetentionPlan.RetentionDays, plan.RetentionPlan.CutoffDate, plan.RetentionPlan.TodayDate,
		strings.Join(plan.RetentionPlan.ProtectedDates, ", "))
	if len(plan.RetentionPlan.Candidates) > 0 {
		fmt.Fprintf(out, "  Expected expired directories to remove: %s\n", strings.Join(plan.RetentionPlan.Candidates, ", "))
	} else {
		fmt.Fprintf(out, "  Expected expired directories to remove: none\n")
	}
	fmt.Fprintf(out, "Note: remote sources are not queried in --dry-run.\n")
}

func tokenStatusLabel(token string) string {
	if token != "" {
		return "configured"
	}
	return "not configured"
}

func printTargetRunSummary(out io.Writer, succeeded []string, failures []targetFailure) {
	if len(succeeded) > 0 {
		fmt.Fprintf(out, "Published targets: %s\n", strings.Join(succeeded, ", "))
	} else {
		fmt.Fprintf(out, "Published targets: none\n")
	}
	if len(failures) > 0 {
		names := make([]string, len(failures))
		for i, f := range failures {
			names[i] = f.Target
		}
		fmt.Fprintf(out, "Failed targets: %s\n", strings.Join(names, ", "))
	}
}

func formatTargetFailures(failures []targetFailure) error {
	parts := make([]string, len(failures))
	for i, f := range failures {
		parts[i] = fmt.Sprintf("%s (%v)", f.Target, f.Err)
	}
	return fmt.Errorf("dailybuild failed for target(s): %s", strings.Join(parts, "; "))
}

func joinErr(base, extra error) error {
	if base == nil {
		return extra
	}
	if extra == nil {
		return base
	}
	return fmt.Errorf("%w; additionally: %v", base, extra)
}
