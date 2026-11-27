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

func TestGitHubActionsCrossPageSelectionAndCaching(t *testing.T) {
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
			if page == "1" {
				// 100 entries on page 1 so pagination continues to page 2.
				runs := make([]workflowRun, 100)
				for i := range runs {
					runs[i] = workflowRun{
						ID:         int64(100 + i),
						Status:     "completed",
						Conclusion: "success",
						UpdatedAt:  "2026-11-10T01:00:00Z",
					}
				}
				// Add a newer timestamp run with smaller ID to test tie-breaking against page 2.
				runs[0] = workflowRun{ID: 500, Status: "completed", Conclusion: "success", UpdatedAt: "2026-11-11T10:00:00Z"}
				// Add an incomplete run with an even newer timestamp that must be ignored.
				runs[1] = workflowRun{ID: 999, Status: "in_progress", Conclusion: "", UpdatedAt: "2026-11-12T00:00:00Z"}
				_ = json.NewEncoder(w).Encode(workflowRunsResponse{TotalCount: 102, WorkflowRuns: runs})
				return
			}
			// Page 2 has run 600 with same updated_at as run 500 -> higher ID 600 must win!
			_ = json.NewEncoder(w).Encode(workflowRunsResponse{
				TotalCount: 102,
				WorkflowRuns: []workflowRun{
					{ID: 600, Status: "completed", Conclusion: "success", UpdatedAt: "2026-11-11T10:00:00Z"},
					{ID: 601, Status: "completed", Conclusion: "failure", UpdatedAt: "2026-11-12T10:00:00Z"},
				},
			})
		case r.URL.Path == "/repos/openRuyi-Project/openRuyi-zero/actions/runs/600/artifacts":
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

	if zipDownloads != 1 || runsRequests != 2 {
		t.Fatalf("expected 1 ZIP download and 2 paginated runs calls, got zip=%d runs=%d", zipDownloads, runsRequests)
	}
	if strings.Contains(logBuf.String(), testToken) {
		t.Fatal("token leaked into logs")
	}

	body, err := os.ReadFile(dst2)
	if err != nil || string(body) != "kernel-data" {
		t.Fatalf("extracted kernel = %q, err=%v", string(body), err)
	}
	fi, _ := os.Stat(dst2)
	if !fi.ModTime().UTC().Equal(zipTime) {
		t.Errorf("extracted mtime = %v, want %v", fi.ModTime().UTC(), zipTime)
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
