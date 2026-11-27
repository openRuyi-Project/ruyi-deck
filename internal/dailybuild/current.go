package dailybuild

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/openRuyi-Project/ruyi-deck/internal/config"
	"github.com/openRuyi-Project/ruyi-deck/internal/fsutil"
)

// CurrentAction describes how the current symlink will be handled.
type CurrentAction string

const (
	CurrentActionCreate    CurrentAction = "create"
	CurrentActionAdvance   CurrentAction = "advance"
	CurrentActionKeepSame  CurrentAction = "keep-same"
	CurrentActionKeepNewer CurrentAction = "keep-newer"
)

// CurrentPlan summarizes the current symlink state and planned transition.
type CurrentPlan struct {
	LinkPath     string
	ExistingDate string
	TargetDate   string
	Action       CurrentAction
}

// InspectCurrent validates an existing current symlink inside rollingDir.
// If the symlink does not exist, it returns ("", false, nil).
// An existing entry must be a relative symlink pointing to a canonical date
// directory inside rollingDir (optional single trailing '/'), whose target
// exists as a real non-symlink directory.
func InspectCurrent(rollingDir, linkName string) (string, bool, error) {
	if err := fsutil.CheckNoSymlinkDirs(rollingDir); err != nil {
		return "", false, fmt.Errorf("validate rolling releases directory %s: %w", rollingDir, err)
	}

	linkPath := filepath.Join(rollingDir, linkName)
	fi, err := os.Lstat(linkPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("inspect current link %s: %w", linkPath, err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		return "", false, fmt.Errorf("current link %s exists but is not a symlink", linkPath)
	}

	rawTarget, err := os.Readlink(linkPath)
	if err != nil {
		return "", false, fmt.Errorf("read current symlink %s: %w", linkPath, err)
	}
	if rawTarget == "" {
		return "", false, fmt.Errorf("current symlink %s has an empty target", linkPath)
	}
	if filepath.IsAbs(rawTarget) {
		return "", false, fmt.Errorf("current symlink %s must be relative (got %q)", linkPath, rawTarget)
	}

	// Allow at most a single trailing '/'.
	normalized := rawTarget
	if strings.HasSuffix(normalized, "/") {
		normalized = strings.TrimSuffix(normalized, "/")
	}
	if strings.Contains(normalized, "/") || strings.Contains(normalized, `\`) {
		return "", false, fmt.Errorf("current symlink %s target %q must point directly to a canonical date directory", linkPath, rawTarget)
	}
	if _, err := config.ParseCanonicalDate(normalized); err != nil {
		return "", false, fmt.Errorf("current symlink %s target %q is not a canonical date: %w", linkPath, rawTarget, err)
	}

	targetDir := filepath.Join(rollingDir, normalized)
	tfi, err := os.Lstat(targetDir)
	if err != nil {
		return "", false, fmt.Errorf("current symlink %s target directory %s is missing or unreadable: %w", linkPath, targetDir, err)
	}
	if tfi.Mode()&os.ModeSymlink != 0 {
		return "", false, fmt.Errorf("current symlink %s target %s must not be a symlink", linkPath, targetDir)
	}
	if !tfi.IsDir() {
		return "", false, fmt.Errorf("current symlink %s target %s must be a directory", linkPath, targetDir)
	}

	return normalized, true, nil
}

// PlanCurrentUpdate determines whether current should be created, advanced, or preserved.
func PlanCurrentUpdate(rollingDir, linkName, releaseDate string) (CurrentPlan, error) {
	existing, exists, err := InspectCurrent(rollingDir, linkName)
	if err != nil {
		return CurrentPlan{}, err
	}

	plan := CurrentPlan{
		LinkPath:     filepath.Join(rollingDir, linkName),
		ExistingDate: existing,
		TargetDate:   releaseDate,
	}
	switch {
	case !exists:
		plan.Action = CurrentActionCreate
	case releaseDate > existing:
		plan.Action = CurrentActionAdvance
	case releaseDate == existing:
		plan.Action = CurrentActionKeepSame
	default:
		plan.Action = CurrentActionKeepNewer
	}
	return plan, nil
}

// ApplyCurrentUpdate re-evaluates current inside the lock and updates it
// atomically only when creating or advancing to a newer release date.
func ApplyCurrentUpdate(rollingDir, linkName, releaseDate string) (CurrentPlan, error) {
	plan, err := PlanCurrentUpdate(rollingDir, linkName, releaseDate)
	if err != nil {
		return CurrentPlan{}, err
	}
	if plan.Action != CurrentActionCreate && plan.Action != CurrentActionAdvance {
		return plan, nil
	}

	targetDir := filepath.Join(rollingDir, releaseDate)
	if err := fsutil.CheckExistingDirNoSymlinks(targetDir); err != nil {
		return CurrentPlan{}, fmt.Errorf("cannot point %s to non-existent or invalid release directory %s: %w", linkName, targetDir, err)
	}

	if err := fsutil.ReplaceSymlinkAtomic(rollingDir, linkName, releaseDate); err != nil {
		return CurrentPlan{}, fmt.Errorf("update %s symlink to %s: %w", plan.LinkPath, releaseDate, err)
	}
	return plan, nil
}
