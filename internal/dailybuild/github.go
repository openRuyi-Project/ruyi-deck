package dailybuild

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/openRuyi-Project/ruyi-deck/internal/config"
)

const (
	defaultGitHubAPIBaseURL = "https://api.github.com"
	githubPerPage           = 100
	githubMaxPages          = 100
	maxZIPExtractBytes      = 16 * 1024 * 1024 * 1024 // 16 GiB
)

type githubActionsCache struct {
	fetched bool
	zipPath string
	runID   int64
	artID   int64
	err     error
}

type workflowRunsResponse struct {
	TotalCount   int           `json:"total_count"`
	WorkflowRuns []workflowRun `json:"workflow_runs"`
}

type workflowRun struct {
	ID         int64  `json:"id"`
	RunNumber  int64  `json:"run_number"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	CreatedAt  string `json:"created_at"`
}

type runArtifactsResponse struct {
	TotalCount int           `json:"total_count"`
	Artifacts  []runArtifact `json:"artifacts"`
}

type runArtifact struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Expired bool   `json:"expired"`
}

// fetchGitHubActionsArtifact resolves, downloads (once per invocation), validates,
// and extracts a single matching member from the configured GitHub Actions ZIP.
func (s *sourceFetcher) fetchGitHubActionsArtifact(ctx context.Context, matchPattern, dstPath string) error {
	zipPath, err := s.ensureGitHubActionsZIP(ctx)
	if err != nil {
		return err
	}
	return extractSingleFromZIP(zipPath, matchPattern, dstPath)
}

func (s *sourceFetcher) ensureGitHubActionsZIP(ctx context.Context) (string, error) {
	if s.actions.fetched {
		return s.actions.zipPath, s.actions.err
	}

	zipPath, runID, artID, err := s.downloadGitHubActionsZIP(ctx)
	// Do not cache context cancellation as a normal source error.
	if errors.Is(err, context.Canceled) || ctx.Err() != nil {
		return "", ctx.Err()
	}
	s.actions = githubActionsCache{
		fetched: true,
		zipPath: zipPath,
		runID:   runID,
		artID:   artID,
		err:     err,
	}
	return zipPath, err
}

func (s *sourceFetcher) downloadGitHubActionsZIP(ctx context.Context) (string, int64, int64, error) {
	gh := s.cfg.Sources.Dailybuild.GitHub
	if gh.Token == "" {
		return "", 0, 0, errors.New("GitHub Actions token is not configured in sources.dailybuild.github.token")
	}

	bestRun, err := s.findLatestSuccessfulWorkflowRun(ctx, gh)
	if err != nil {
		return "", 0, 0, err
	}
	art, err := s.findUniqueRunArtifact(ctx, gh, bestRun.ID)
	if err != nil {
		return "", 0, 0, err
	}

	fmt.Fprintf(s.out, "Selected GitHub Actions %s/%s workflow %s run %d artifact %q (id=%d)\n",
		gh.Owner, gh.Repository, gh.Workflow, bestRun.ID, art.Name, art.ID)

	zipURL := fmt.Sprintf("%s/repos/%s/%s/actions/artifacts/%d/zip",
		strings.TrimRight(s.githubAPIBaseURL, "/"),
		url.PathEscape(gh.Owner),
		url.PathEscape(gh.Repository),
		art.ID,
	)
	zipPath := filepath.Join(s.cacheDir, "github-actions-artifact.zip")
	headers := githubAPIHeaders(gh.Token, "application/vnd.github+json")
	if _, err := downloadToFile(ctx, s.httpClient, downloadRequest{
		URL:      zipURL,
		Label:    fmt.Sprintf("GitHub Actions artifact %q (id=%d)", art.Name, art.ID),
		Headers:  headers,
		DestPath: zipPath,
		FilePerm: 0o600,
	}); err != nil {
		return "", 0, 0, err
	}

	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		_ = os.Remove(zipPath)
		return "", 0, 0, fmt.Errorf("open downloaded GitHub Actions ZIP: %w", err)
	}
	validateErr := validateZIPArchive(&zr.Reader)
	_ = zr.Close()
	if validateErr != nil {
		_ = os.Remove(zipPath)
		return "", 0, 0, fmt.Errorf("validate GitHub Actions ZIP: %w", validateErr)
	}

	return zipPath, bestRun.ID, art.ID, nil
}

// findLatestSuccessfulWorkflowRun queries the workflow runs API with status=success
// and returns the newest completed successful run by immutable creation metadata.
//
// GitHub returns workflow runs ordered by created_at descending, so scanning
// stops once a page yields at least one qualifying run; subsequent pages are
// fetched only when earlier pages contain no qualifying completed run.
func (s *sourceFetcher) findLatestSuccessfulWorkflowRun(ctx context.Context, gh config.GitHubActionsConfig) (workflowRun, error) {
	var best workflowRun
	var bestCreated time.Time
	found := false

	for page := 1; ; page++ {
		if page > githubMaxPages {
			return workflowRun{}, fmt.Errorf("GitHub Actions runs pagination exceeded maximum of %d pages", githubMaxPages)
		}
		endpoint := fmt.Sprintf("%s/repos/%s/%s/actions/workflows/%s/runs?status=success&per_page=%d&page=%d",
			strings.TrimRight(s.githubAPIBaseURL, "/"),
			url.PathEscape(gh.Owner),
			url.PathEscape(gh.Repository),
			url.PathEscape(gh.Workflow),
			githubPerPage,
			page,
		)
		var resp workflowRunsResponse
		if err := s.getGitHubJSON(ctx, endpoint, gh.Token, "GitHub Actions workflow runs", &resp); err != nil {
			return workflowRun{}, err
		}

		for _, run := range resp.WorkflowRuns {
			if run.ID <= 0 || run.Status != "completed" || run.Conclusion != "success" || run.CreatedAt == "" {
				continue
			}
			created, err := time.Parse(time.RFC3339Nano, run.CreatedAt)
			if err != nil || created.IsZero() {
				continue
			}
			if !found || isNewerWorkflowRun(run, created, best, bestCreated) {
				best = run
				bestCreated = created
				found = true
			}
		}

		if found {
			break
		}
		if len(resp.WorkflowRuns) < githubPerPage {
			break
		}
		if resp.TotalCount > 0 && page*githubPerPage >= resp.TotalCount {
			break
		}
	}

	if !found {
		return workflowRun{}, fmt.Errorf("no completed successful workflow run found for %s/%s workflow %s", gh.Owner, gh.Repository, gh.Workflow)
	}
	return best, nil
}

// isNewerWorkflowRun compares two completed workflow runs using immutable
// creation metadata (created_at, then run_number, then id). It intentionally
// ignores updated_at because GitHub background retention jobs can bump
// updated_at on old runs whose artifacts have already expired.
func isNewerWorkflowRun(cand workflowRun, candCreated time.Time, best workflowRun, bestCreated time.Time) bool {
	if !candCreated.Equal(bestCreated) {
		return candCreated.After(bestCreated)
	}
	if cand.RunNumber != best.RunNumber {
		return cand.RunNumber > best.RunNumber
	}
	return cand.ID > best.ID
}

func (s *sourceFetcher) findUniqueRunArtifact(ctx context.Context, gh config.GitHubActionsConfig, runID int64) (runArtifact, error) {
	var matches []runArtifact
	for page := 1; ; page++ {
		if page > githubMaxPages {
			return runArtifact{}, fmt.Errorf("GitHub Actions artifacts pagination exceeded maximum of %d pages", githubMaxPages)
		}
		endpoint := fmt.Sprintf("%s/repos/%s/%s/actions/runs/%d/artifacts?per_page=%d&page=%d",
			strings.TrimRight(s.githubAPIBaseURL, "/"),
			url.PathEscape(gh.Owner),
			url.PathEscape(gh.Repository),
			runID,
			githubPerPage,
			page,
		)
		var resp runArtifactsResponse
		if err := s.getGitHubJSON(ctx, endpoint, gh.Token, "GitHub Actions run artifacts", &resp); err != nil {
			return runArtifact{}, err
		}

		for _, art := range resp.Artifacts {
			if art.Name == gh.ArtifactName && !art.Expired && art.ID > 0 {
				matches = append(matches, art)
			}
		}

		if len(resp.Artifacts) < githubPerPage {
			break
		}
		if resp.TotalCount > 0 && page*githubPerPage >= resp.TotalCount {
			break
		}
	}

	if len(matches) == 0 {
		return runArtifact{}, fmt.Errorf("no non-expired artifact named %q found in workflow run %d", gh.ArtifactName, runID)
	}
	if len(matches) > 1 {
		return runArtifact{}, fmt.Errorf("ambiguous GitHub Actions artifacts: found %d non-expired artifacts named %q in run %d", len(matches), gh.ArtifactName, runID)
	}
	return matches[0], nil
}

func (s *sourceFetcher) getGitHubJSON(ctx context.Context, endpoint, token, label string, dst any) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return fmt.Errorf("build request for %s: %w", label, sanitizeHTTPError(err))
	}
	for k, v := range githubAPIHeaders(token, "application/vnd.github+json") {
		req.Header.Set(k, v)
	}

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("request %s: %w", label, sanitizeHTTPError(err))
	}
	defer resp.Body.Close()

	// Never include GitHub error response bodies in logs or errors.
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("%s failed with HTTP status %d", label, resp.StatusCode)
	}

	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024*1024)).Decode(dst); err != nil {
		return fmt.Errorf("decode %s JSON response: %w", label, err)
	}
	return nil
}

func githubAPIHeaders(token, accept string) map[string]string {
	h := map[string]string{
		"User-Agent":           httpUserAgent,
		"Accept":               accept,
		"X-GitHub-Api-Version": "2022-11-28",
	}
	if token != "" {
		h["Authorization"] = "Bearer " + token
	}
	return h
}

// validateZIPArchive verifies path safety and file types of EVERY member in the
// ZIP archive. Any unsafe member causes the entire ZIP to be rejected.
func validateZIPArchive(zr *zip.Reader) error {
	for _, f := range zr.File {
		if err := validateZIPMember(f); err != nil {
			return err
		}
	}
	return nil
}

func validateZIPMember(f *zip.File) error {
	name := f.Name
	if name == "" {
		return errors.New("ZIP contains an entry with an empty name")
	}
	for i := 0; i < len(name); i++ {
		if name[i] < 0x20 || name[i] == 0x7f {
			return fmt.Errorf("ZIP entry %q contains control characters", name)
		}
	}
	if strings.ContainsRune(name, '\\') {
		return fmt.Errorf("ZIP entry %q contains backslash", name)
	}
	if strings.HasPrefix(name, "/") {
		return fmt.Errorf("ZIP entry %q uses an absolute path", name)
	}

	mode := f.Mode()
	if mode&os.ModeSymlink != 0 {
		return fmt.Errorf("ZIP entry %q is a symlink, which is not allowed", name)
	}

	isDir := f.FileInfo().IsDir()
	trimmed := name
	if isDir {
		trimmed = strings.TrimSuffix(name, "/")
		if trimmed == "" {
			return fmt.Errorf("ZIP entry %q is an invalid root directory path", name)
		}
	} else {
		if strings.HasSuffix(name, "/") {
			return fmt.Errorf("ZIP file entry %q ends with '/'", name)
		}
		if !mode.IsRegular() {
			return fmt.Errorf("ZIP entry %q is not a regular file (mode %s)", name, mode)
		}
	}

	for _, seg := range strings.Split(trimmed, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("ZIP entry %q contains disallowed path segment %q", name, seg)
		}
	}
	return nil
}

// extractSingleFromZIP matches matchPattern against validated ZIP regular file
// members (basename when pattern has no '/', full member path otherwise),
// requiring exactly one non-empty match within the 16 GiB safety cap.
func extractSingleFromZIP(zipPath, matchPattern, dstPath string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("open ZIP %s: %w", zipPath, err)
	}
	defer zr.Close()

	if err := validateZIPArchive(&zr.Reader); err != nil {
		return err
	}

	matchFullPath := strings.ContainsRune(matchPattern, '/')
	var matches []*zip.File
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		candidate := path.Base(f.Name)
		if matchFullPath {
			candidate = f.Name
		}
		ok, err := path.Match(matchPattern, candidate)
		if err != nil {
			return fmt.Errorf("invalid ZIP match pattern %q: %w", matchPattern, err)
		}
		if ok {
			matches = append(matches, f)
		}
	}

	if len(matches) == 0 {
		return fmt.Errorf("ZIP archive has no member matching %q", matchPattern)
	}
	if len(matches) > 1 {
		names := make([]string, len(matches))
		for i, m := range matches {
			names[i] = m.Name
		}
		return fmt.Errorf("ZIP archive has %d members matching %q: %s", len(matches), matchPattern, strings.Join(names, ", "))
	}

	member := matches[0]
	if member.UncompressedSize64 == 0 {
		return fmt.Errorf("ZIP member %q is empty", member.Name)
	}
	if member.UncompressedSize64 > uint64(maxZIPExtractBytes) {
		return fmt.Errorf("ZIP member %q uncompressed size %d exceeds maximum %d bytes", member.Name, member.UncompressedSize64, maxZIPExtractBytes)
	}

	rc, err := member.Open()
	if err != nil {
		return fmt.Errorf("open ZIP member %q: %w", member.Name, err)
	}
	defer rc.Close()

	partFile, err := os.CreateTemp(filepath.Dir(dstPath), "."+filepath.Base(dstPath)+".*.part")
	if err != nil {
		return fmt.Errorf("create partial extracted file for %q: %w", member.Name, err)
	}
	partPath := partFile.Name()
	success := false
	defer func() {
		if !success {
			_ = partFile.Close()
			_ = os.Remove(partPath)
		}
	}()

	if err := partFile.Chmod(0o600); err != nil {
		return fmt.Errorf("chmod partial extracted file: %w", err)
	}

	n, err := io.Copy(partFile, io.LimitReader(rc, maxZIPExtractBytes+1))
	if err != nil {
		return fmt.Errorf("extract ZIP member %q: %w", member.Name, err)
	}
	if n == 0 {
		return fmt.Errorf("ZIP member %q extracted zero bytes", member.Name)
	}
	if n > maxZIPExtractBytes {
		return fmt.Errorf("ZIP member %q exceeds maximum extracted size of %d bytes", member.Name, maxZIPExtractBytes)
	}
	if uint64(n) != member.UncompressedSize64 {
		return fmt.Errorf("ZIP member %q extracted %d bytes, header declared %d", member.Name, n, member.UncompressedSize64)
	}
	if err := partFile.Chmod(0o644); err != nil {
		return fmt.Errorf("chmod extracted file for %q: %w", member.Name, err)
	}
	if err := partFile.Close(); err != nil {
		return fmt.Errorf("close extracted file for %q: %w", member.Name, err)
	}
	if !member.Modified.IsZero() {
		if err := os.Chtimes(partPath, member.Modified, member.Modified); err != nil {
			return fmt.Errorf("preserve mtime for ZIP member %q: %w", member.Name, err)
		}
	}
	if err := os.Rename(partPath, dstPath); err != nil {
		return fmt.Errorf("finalize extracted file %s: %w", dstPath, err)
	}
	success = true
	return nil
}
