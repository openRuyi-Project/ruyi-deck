package dailybuild

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/openRuyi-Project/ruyi-deck/internal/config"
	"github.com/openRuyi-Project/ruyi-deck/internal/fsutil"
)

// RetentionPlan lists the cutoff date, protected dates, and expired candidate
// directories under the Rolling Release root.
type RetentionPlan struct {
	TodayDate      string
	CutoffDate     string
	RetentionDays  int
	ProtectedDates []string
	Candidates     []string
}

// PlanRetention computes expired canonical date directories in rollingDir using
// calendar-day arithmetic in cfg.Location based on invocationTime (not --date).
func PlanRetention(cfg *config.Config, rollingDir string, invocationTime time.Time, currentDate, createdDate string) (RetentionPlan, error) {
	nowLocal := invocationTime.In(cfg.Location)
	today := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, cfg.Location)
	cutoff := today.AddDate(0, 0, -(cfg.Retention.DailybuildDays - 1))

	todayStr := today.Format("2006-01-02")
	cutoffStr := cutoff.Format("2006-01-02")

	protectedSet := make(map[string]struct{})
	if currentDate != "" {
		protectedSet[currentDate] = struct{}{}
	}
	if createdDate != "" {
		protectedSet[createdDate] = struct{}{}
	}
	protected := make([]string, 0, len(protectedSet))
	for d := range protectedSet {
		protected = append(protected, d)
	}
	sort.Strings(protected)

	plan := RetentionPlan{
		TodayDate:      todayStr,
		CutoffDate:     cutoffStr,
		RetentionDays:  cfg.Retention.DailybuildDays,
		ProtectedDates: protected,
	}

	fi, err := os.Lstat(rollingDir)
	if err != nil {
		if os.IsNotExist(err) {
			return plan, nil
		}
		return RetentionPlan{}, fmt.Errorf("inspect rolling releases dir %s for retention: %w", rollingDir, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return RetentionPlan{}, fmt.Errorf("rolling releases path %s must be a real directory", rollingDir)
	}

	entries, err := os.ReadDir(rollingDir)
	if err != nil {
		return RetentionPlan{}, fmt.Errorf("read rolling releases dir %s for retention: %w", rollingDir, err)
	}

	for _, entry := range entries {
		name := entry.Name()
		if _, err := config.ParseCanonicalDate(name); err != nil {
			continue
		}
		childPath := filepath.Join(rollingDir, name)
		cfi, err := os.Lstat(childPath)
		if err != nil {
			return RetentionPlan{}, fmt.Errorf("inspect release candidate %s: %w", childPath, err)
		}
		// Only remove real directories; skip symlinks and regular files.
		if cfi.Mode()&os.ModeSymlink != 0 || !cfi.IsDir() {
			continue
		}
		if name >= cutoffStr {
			continue
		}
		if _, isProtected := protectedSet[name]; isProtected {
			continue
		}
		plan.Candidates = append(plan.Candidates, name)
	}

	sort.Strings(plan.Candidates)
	return plan, nil
}

// ApplyRetention deletes each expired candidate directory safely without
// following symlinks, stopping immediately on the first deletion error.
func ApplyRetention(rollingDir string, plan RetentionPlan) ([]string, error) {
	var deleted []string
	for _, dateName := range plan.Candidates {
		if err := fsutil.RemoveDirSafe(rollingDir, dateName); err != nil {
			return deleted, fmt.Errorf("remove expired dailybuild %s: %w", filepath.Join(rollingDir, dateName), err)
		}
		deleted = append(deleted, dateName)
	}
	return deleted, nil
}
