package dailybuild

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openRuyi-Project/ruyi-deck/internal/config"
)

type zipEntrySpec struct {
	Name    string
	Body    string
	Mode    os.FileMode
	ModTime time.Time
}

func buildTestZIP(t *testing.T, entries []zipEntrySpec) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		hdr := &zip.FileHeader{
			Name:     e.Name,
			Method:   zip.Deflate,
			Modified: e.ModTime,
		}
		if e.Mode != 0 {
			hdr.SetMode(e.Mode)
		} else {
			hdr.SetMode(0o644)
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(e.Name, "/") {
			if _, err := w.Write([]byte(e.Body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type testWorkflowRunsPayload struct {
	TotalCount   int                   `json:"total_count"`
	WorkflowRuns []testWorkflowRunItem `json:"workflow_runs"`
}

type testWorkflowRunItem struct {
	ID         int64  `json:"id"`
	RunNumber  int64  `json:"run_number"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
}

func TestGitHubActionsSelectionIgnoresUpdatedAtAndCachesZIP(t *testing.T) {
	const testToken = "ghp_secret_actions_token_12345"
	zipTime := time.Date(2026, 11, 11, 6, 0, 0, 0, time.UTC)
	zipPayload := buildTestZIP(t, []zipEntrySpec{
		{Name: "nested/openruyi-base.cpio.gz", Body: "cpio-data", ModTime: zipTime},
		{Name: "nested/openruyi-linux-core-vmlinuz-6.12.5", Body: "kernel-data", ModTime: zipTime},
	})

	var zipDownloads int
	var runsRequests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("do-not-leak-body"))
			return
		}
		switch {
		case r.URL.Path == "/repos/openRuyi-Project/openRuyi-zero/actions/workflows/build.yml/runs":
			runsRequests++
			page := r.URL.Query().Get("page")
			if page != "1" {
				t.Errorf("unexpected pagination request for page %q after page 1 already had qualifying runs", page)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			// Fill a full page with TotalCount > 100 to confirm scanning stops
			// once page 1 yields a qualifying completed successful run.
			runs := make([]testWorkflowRunItem, 100)
			for i := range runs {
				runs[i] = testWorkflowRunItem{
					ID:         int64(100 + i),
					RunNumber:  int64(1 + i),
					Status:     "completed",
					Conclusion: "success",
					CreatedAt:  "2026-05-01T01:00:00Z",
					UpdatedAt:  "2026-05-01T01:05:00Z",
				}
			}
			// Stale run whose updated_at was bumped by GitHub background cleanup must not win.
			runs[0] = testWorkflowRunItem{
				ID:         25154418831,
				RunNumber:  20,
				Status:     "completed",
				Conclusion: "success",
				CreatedAt:  "2026-04-30T08:03:12Z",
				UpdatedAt:  "2026-12-01T02:07:36Z",
			}
			// Non-completed and non-success runs with newer created_at must be ignored.
			runs[1] = testWorkflowRunItem{
				ID:         99999999998,
				RunNumber:  40,
				Status:     "in_progress",
				Conclusion: "",
				CreatedAt:  "2026-12-01T00:00:00Z",
				UpdatedAt:  "2026-12-01T00:01:00Z",
			}
			runs[2] = testWorkflowRunItem{
				ID:         99999999999,
				RunNumber:  41,
				Status:     "completed",
				Conclusion: "failure",
				CreatedAt:  "2026-12-01T01:00:00Z",
				UpdatedAt:  "2026-12-01T01:05:00Z",
			}
			// Tie on created_at: run_number beats ID, and ID breaks ties on equal run_number.
			runs[3] = testWorkflowRunItem{
				ID:         36552878999,
				RunNumber:  35,
				Status:     "completed",
				Conclusion: "success",
				CreatedAt:  "2026-09-29T10:00:56Z",
				UpdatedAt:  "2026-09-29T10:04:18Z",
			}
			runs[4] = testWorkflowRunItem{
				ID:         36552878831,
				RunNumber:  36,
				Status:     "completed",
				Conclusion: "success",
				CreatedAt:  "2026-09-29T10:00:56Z",
				UpdatedAt:  "2026-09-29T10:04:18Z",
			}
			runs[5] = testWorkflowRunItem{
				ID:         36552878832,
				RunNumber:  36,
				Status:     "completed",
				Conclusion: "success",
				CreatedAt:  "2026-09-29T10:00:56Z",
				UpdatedAt:  "2026-09-29T10:04:18Z",
			}
			_ = json.NewEncoder(w).Encode(testWorkflowRunsPayload{TotalCount: 150, WorkflowRuns: runs})
		case r.URL.Path == "/repos/openRuyi-Project/openRuyi-zero/actions/runs/36552878832/artifacts":
			_ = json.NewEncoder(w).Encode(runArtifactsResponse{
				TotalCount: 2,
				Artifacts: []runArtifact{
					{ID: 10, Name: "output", Expired: true},
					{ID: 77, Name: "output", Expired: false},
				},
			})
		case r.URL.Path == "/repos/openRuyi-Project/openRuyi-zero/actions/artifacts/77/zip":
			zipDownloads++
			_, _ = w.Write(zipPayload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	outDir := t.TempDir()
	var logBuf bytes.Buffer
	fetcher := &sourceFetcher{
		cfg: &config.Config{
			Sources: config.SourcesConfig{
				Dailybuild: config.DailybuildSourcesConfig{
					GitHub: config.GitHubActionsConfig{
						Owner:        "openRuyi-Project",
						Repository:   "openRuyi-zero",
						Workflow:     "build.yml",
						ArtifactName: "output",
						Token:        testToken,
					},
				},
			},
		},
		httpClient:       WrapHTTPClient(srv.Client()),
		githubAPIBaseURL: srv.URL,
		cacheDir:         cacheDir,
		out:              &logBuf,
	}

	dst1 := filepath.Join(outDir, "openRuyi-2026-11-12-zero.cpio.gz")
	if err := fetcher.fetchGitHubActionsArtifact(context.Background(), "openruyi-base.cpio.gz", dst1); err != nil {
		t.Fatalf("fetch 1 failed: %v", err)
	}
	dst2 := filepath.Join(outDir, "openRuyi-2026-11-12-zero.kernel")
	if err := fetcher.fetchGitHubActionsArtifact(context.Background(), "openruyi-linux-core-vmlinuz-*", dst2); err != nil {
		t.Fatalf("fetch 2 failed: %v", err)
	}

	if zipDownloads != 1 || runsRequests != 1 {
		t.Fatalf("got zipDownloads=%d runsRequests=%d, want 1 and 1", zipDownloads, runsRequests)
	}
	if strings.Contains(logBuf.String(), testToken) {
		t.Fatal("token leaked into logs")
	}

	body, err := os.ReadFile(dst2)
	if err != nil || string(body) != "kernel-data" {
		t.Fatalf("extracted kernel = %q, err=%v, want %q", string(body), err, "kernel-data")
	}
	fi, _ := os.Stat(dst2)
	if !fi.ModTime().UTC().Equal(zipTime) {
		t.Errorf("extracted mtime = %v, want %v", fi.ModTime().UTC(), zipTime)
	}
}

func TestGitHubActionsPaginationFallbackWhenPageHasNoQualifyingRun(t *testing.T) {
	const testToken = "ghp_secret_actions_token_67890"
	var runsRequests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/openRuyi-Project/openRuyi-zero/actions/workflows/build.yml/runs" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		runsRequests++
		switch r.URL.Query().Get("page") {
		case "1":
			runs := make([]testWorkflowRunItem, 100)
			for i := range runs {
				runs[i] = testWorkflowRunItem{
					ID:         int64(1000 + i),
					RunNumber:  int64(100 + i),
					Status:     "in_progress",
					Conclusion: "",
					CreatedAt:  "2026-11-12T00:00:00Z",
					UpdatedAt:  "2026-11-12T00:01:00Z",
				}
			}
			runs[0].Status = "completed"
			runs[0].Conclusion = "failure"
			runs[1].Status = "completed"
			runs[1].Conclusion = "success"
			runs[1].CreatedAt = ""
			runs[2].Status = "completed"
			runs[2].Conclusion = "success"
			runs[2].CreatedAt = "not-a-timestamp"
			_ = json.NewEncoder(w).Encode(testWorkflowRunsPayload{TotalCount: 250, WorkflowRuns: runs})
		case "2":
			runs := make([]testWorkflowRunItem, 100)
			for i := range runs {
				runs[i] = testWorkflowRunItem{
					ID:         int64(200 + i),
					RunNumber:  int64(10 + i),
					Status:     "completed",
					Conclusion: "success",
					CreatedAt:  "2026-04-30T08:03:12Z",
					UpdatedAt:  "2026-12-01T02:07:36Z",
				}
			}
			runs[0] = testWorkflowRunItem{
				ID:         600,
				RunNumber:  36,
				Status:     "completed",
				Conclusion: "success",
				CreatedAt:  "2026-09-29T10:00:56Z",
				UpdatedAt:  "2026-09-29T10:04:18Z",
			}
			_ = json.NewEncoder(w).Encode(testWorkflowRunsPayload{TotalCount: 250, WorkflowRuns: runs})
		default:
			t.Errorf("unexpected pagination request for page %q after page 2 yielded a qualifying run", r.URL.Query().Get("page"))
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	gh := config.GitHubActionsConfig{
		Owner:        "openRuyi-Project",
		Repository:   "openRuyi-zero",
		Workflow:     "build.yml",
		ArtifactName: "output",
		Token:        testToken,
	}
	fetcher := &sourceFetcher{
		cfg: &config.Config{
			Sources: config.SourcesConfig{
				Dailybuild: config.DailybuildSourcesConfig{GitHub: gh},
			},
		},
		httpClient:       WrapHTTPClient(srv.Client()),
		githubAPIBaseURL: srv.URL,
		cacheDir:         t.TempDir(),
		out:              &bytes.Buffer{},
	}

	got, err := fetcher.findLatestSuccessfulWorkflowRun(context.Background(), gh)
	if err != nil {
		t.Fatalf("findLatestSuccessfulWorkflowRun() unexpected error: %v", err)
	}
	if got.ID != 600 {
		t.Errorf("findLatestSuccessfulWorkflowRun() ID = %d, want 600", got.ID)
	}
	if runsRequests != 2 {
		t.Errorf("runsRequests = %d, want 2", runsRequests)
	}
}

func TestGitHubActionsMissingTokenAndErrorCaching(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	fetcher := &sourceFetcher{
		cfg: &config.Config{
			Sources: config.SourcesConfig{
				Dailybuild: config.DailybuildSourcesConfig{
					GitHub: config.GitHubActionsConfig{
						Owner: "org", Repository: "repo", Workflow: "build.yml", ArtifactName: "output",
						Token: "",
					},
				},
			},
		},
		httpClient:       WrapHTTPClient(srv.Client()),
		githubAPIBaseURL: srv.URL,
		cacheDir:         t.TempDir(),
		out:              &bytes.Buffer{},
	}

	outDir := t.TempDir()
	err1 := fetcher.fetchGitHubActionsArtifact(context.Background(), "a*", filepath.Join(outDir, "a"))
	err2 := fetcher.fetchGitHubActionsArtifact(context.Background(), "b*", filepath.Join(outDir, "b"))
	if err1 == nil || err2 == nil {
		t.Fatalf("expected missing token errors, got %v, %v", err1, err2)
	}
	if hits != 0 {
		t.Fatalf("expected 0 HTTP hits without token, got %d", hits)
	}
}

func TestZIPSecurityAndUniqueness(t *testing.T) {
	cases := []struct {
		name    string
		entries []zipEntrySpec
		pattern string
	}{
		{
			name: "path traversal member rejects entire ZIP",
			entries: []zipEntrySpec{
				{Name: "openruyi-base.cpio.gz", Body: "ok"},
				{Name: "../evil.txt", Body: "bad"},
			},
			pattern: "openruyi-base.cpio.gz",
		},
		{
			name: "symlink member rejects entire ZIP",
			entries: []zipEntrySpec{
				{Name: "openruyi-base.cpio.gz", Body: "ok"},
				{Name: "link", Body: "/etc/passwd", Mode: os.ModeSymlink | 0o777},
			},
			pattern: "openruyi-base.cpio.gz",
		},
		{
			name: "absolute path member rejected",
			entries: []zipEntrySpec{
				{Name: "/etc/passwd", Body: "bad"},
			},
			pattern: "passwd",
		},
		{
			name: "backslash member rejected",
			entries: []zipEntrySpec{
				{Name: `dir\file`, Body: "bad"},
			},
			pattern: "*",
		},
		{
			name: "ambiguous multiple matches rejected",
			entries: []zipEntrySpec{
				{Name: "a/openruyi-linux-core-vmlinuz-1", Body: "1"},
				{Name: "b/openruyi-linux-core-vmlinuz-2", Body: "2"},
			},
			pattern: "openruyi-linux-core-vmlinuz-*",
		},
		{
			name: "empty member rejected",
			entries: []zipEntrySpec{
				{Name: "openruyi-base.cpio.gz", Body: ""},
			},
			pattern: "openruyi-base.cpio.gz",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			zipPath := filepath.Join(dir, "test.zip")
			if err := os.WriteFile(zipPath, buildTestZIP(t, tc.entries), 0o600); err != nil {
				t.Fatal(err)
			}
			dst := filepath.Join(dir, "out")
			if err := extractSingleFromZIP(zipPath, tc.pattern, dst); err == nil {
				t.Fatalf("expected extractSingleFromZIP error for case %q", tc.name)
			}
		})
	}
}
