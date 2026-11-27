package dailybuild

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestGitHubReleasePinnedPaginationMatchDigestAndCaching(t *testing.T) {
	isoPayload := "server-dvd-iso-bytes"
	qcowPayload := "server-cloud-qcow2-bytes"
	assetTime := time.Date(2026, 11, 11, 18, 0, 0, 0, time.UTC)

	var latestCalls int
	var assetPageCalls int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/openRuyi-Project/kiwi-image/releases/latest":
			latestCalls++
			_ = json.NewEncoder(w).Encode(githubRelease{
				ID:         9001,
				TagName:    "v2026.11.12",
				Draft:      false,
				Prerelease: false,
			})
		case "/repos/openRuyi-Project/kiwi-image/releases/9001/assets":
			assetPageCalls++
			if r.URL.Query().Get("page") == "1" {
				// 100 assets on page 1 including .iso.sha256 which must NOT match *.iso.
				assets := make([]githubReleaseAsset, 100)
				for i := range assets {
					assets[i] = githubReleaseAsset{
						ID:    int64(1000 + i),
						Name:  "other-file-" + string(rune('a'+(i%26))) + ".verified",
						State: "uploaded",
						Size:  10,
					}
				}
				assets[0] = githubReleaseAsset{
					ID:        2001,
					Name:      "openRuyi-installiso_rva23.riscv64-1.0.iso.sha256",
					State:     "uploaded",
					Size:      64,
					UpdatedAt: assetTime.Format(time.RFC3339),
				}
				assets[1] = githubReleaseAsset{
					ID:        2002,
					Name:      "openRuyi-installiso_rva23.riscv64-1.0.qcow2",
					State:     "uploaded",
					Size:      int64(len(qcowPayload)),
					UpdatedAt: assetTime.Format(time.RFC3339),
					Digest:    "sha256:" + sha256Hex(qcowPayload),
				}
				_ = json.NewEncoder(w).Encode(assets)
				return
			}
			// Page 2 has the .iso asset without digest (still allowed!).
			_ = json.NewEncoder(w).Encode([]githubReleaseAsset{
				{
					ID:        2003,
					Name:      "openRuyi-installiso_rva23.riscv64-1.0.iso",
					State:     "uploaded",
					Size:      int64(len(isoPayload)),
					UpdatedAt: assetTime.Format(time.RFC3339),
				},
			})
		case "/repos/openRuyi-Project/kiwi-image/releases/assets/2002":
			if r.Header.Get("Accept") != "application/octet-stream" {
				w.WriteHeader(http.StatusNotAcceptable)
				return
			}
			_, _ = w.Write([]byte(qcowPayload))
		case "/repos/openRuyi-Project/kiwi-image/releases/assets/2003":
			if r.Header.Get("Accept") != "application/octet-stream" {
				w.WriteHeader(http.StatusNotAcceptable)
				return
			}
			_, _ = w.Write([]byte(isoPayload))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var logBuf bytes.Buffer
	fetcher := &sourceFetcher{
		cfg: &config.Config{
			Sources: config.SourcesConfig{
				Dailybuild: config.DailybuildSourcesConfig{
					GitHubRelease: config.GitHubReleaseConfig{
						Owner:      "openRuyi-Project",
						Repository: "kiwi-image",
						Token:      "", // Public release allows empty token
					},
				},
			},
		},
		httpClient:       WrapHTTPClient(srv.Client()),
		githubAPIBaseURL: srv.URL,
		cacheDir:         t.TempDir(),
		out:              &logBuf,
	}

	outDir := t.TempDir()
	dstQcow := filepath.Join(outDir, "openRuyi-2026-11-12-Server-cloud.qcow2")
	if err := fetcher.fetchGitHubReleaseArtifact(context.Background(), "openRuyi-installiso_rva23.riscv64-*.qcow2", dstQcow); err != nil {
		t.Fatalf("fetch qcow2 failed: %v", err)
	}
	dstISO := filepath.Join(outDir, "openRuyi-2026-11-12-Server-dvd.iso")
	if err := fetcher.fetchGitHubReleaseArtifact(context.Background(), "openRuyi-installiso_rva23.riscv64-*.iso", dstISO); err != nil {
		t.Fatalf("fetch iso failed: %v", err)
	}

	if latestCalls != 1 || assetPageCalls != 2 {
		t.Fatalf("expected pinned release (latest=1, pages=2), got latest=%d pages=%d", latestCalls, assetPageCalls)
	}

	// Verify log contains repo, tag, release ID, and original asset name.
	for _, want := range []string{"openRuyi-Project/kiwi-image", "v2026.11.12", "9001", "openRuyi-installiso_rva23.riscv64-1.0.iso"} {
		if !strings.Contains(logBuf.String(), want) {
			t.Errorf("log missing %q:\n%s", want, logBuf.String())
		}
	}

	fi, _ := os.Stat(dstISO)
	if !fi.ModTime().UTC().Equal(assetTime) {
		t.Errorf("mtime = %v, want %v", fi.ModTime().UTC(), assetTime)
	}
}

func TestGitHubReleaseAmbiguousDigestErrorAndErrorCaching(t *testing.T) {
	t.Run("ambiguous assets rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/releases/latest") {
				_ = json.NewEncoder(w).Encode(githubRelease{ID: 1, TagName: "v1"})
				return
			}
			_ = json.NewEncoder(w).Encode([]githubReleaseAsset{
				{ID: 10, Name: "openRuyi-installiso_rva23.riscv64-1.0.iso", State: "uploaded", Size: 10},
				{ID: 11, Name: "openRuyi-installiso_rva23.riscv64-1.1.iso", State: "uploaded", Size: 10},
			})
		}))
		defer srv.Close()

		f := &sourceFetcher{
			cfg: &config.Config{Sources: config.SourcesConfig{Dailybuild: config.DailybuildSourcesConfig{
				GitHubRelease: config.GitHubReleaseConfig{Owner: "o", Repository: "r"},
			}}},
			httpClient:       WrapHTTPClient(srv.Client()),
			githubAPIBaseURL: srv.URL,
			out:              &bytes.Buffer{},
		}
		err := f.fetchGitHubReleaseArtifact(context.Background(), "openRuyi-installiso_rva23.riscv64-*.iso", filepath.Join(t.TempDir(), "x.iso"))
		if err == nil || !strings.Contains(err.Error(), "ambiguous") {
			t.Fatalf("expected ambiguous asset error, got: %v", err)
		}
	})

	t.Run("bad sha256 digest rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/releases/latest"):
				_ = json.NewEncoder(w).Encode(githubRelease{ID: 2, TagName: "v2"})
			case strings.HasSuffix(r.URL.Path, "/assets"):
				_ = json.NewEncoder(w).Encode([]githubReleaseAsset{
					{ID: 20, Name: "img.iso", State: "uploaded", Size: 4, Digest: "sha256:" + sha256Hex("wrong")},
				})
			default:
				_, _ = w.Write([]byte("good"))
			}
		}))
		defer srv.Close()

		f := &sourceFetcher{
			cfg: &config.Config{Sources: config.SourcesConfig{Dailybuild: config.DailybuildSourcesConfig{
				GitHubRelease: config.GitHubReleaseConfig{Owner: "o", Repository: "r"},
			}}},
			httpClient:       WrapHTTPClient(srv.Client()),
			githubAPIBaseURL: srv.URL,
			out:              &bytes.Buffer{},
		}
		err := f.fetchGitHubReleaseArtifact(context.Background(), "*.iso", filepath.Join(t.TempDir(), "img.iso"))
		if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
			t.Fatalf("expected sha256 mismatch error, got: %v", err)
		}
	})

	t.Run("discovery failure cached within invocation", func(t *testing.T) {
		var calls int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls++
			_ = json.NewEncoder(w).Encode(githubRelease{ID: 3, TagName: "v3", Draft: true})
		}))
		defer srv.Close()

		f := &sourceFetcher{
			cfg: &config.Config{Sources: config.SourcesConfig{Dailybuild: config.DailybuildSourcesConfig{
				GitHubRelease: config.GitHubReleaseConfig{Owner: "o", Repository: "r"},
			}}},
			httpClient:       WrapHTTPClient(srv.Client()),
			githubAPIBaseURL: srv.URL,
			out:              &bytes.Buffer{},
		}
		_ = f.fetchGitHubReleaseArtifact(context.Background(), "*.iso", filepath.Join(t.TempDir(), "a"))
		_ = f.fetchGitHubReleaseArtifact(context.Background(), "*.qcow2", filepath.Join(t.TempDir(), "b"))
		if calls != 1 {
			t.Fatalf("expected cached failure with 1 API call, got %d", calls)
		}
	})
}
