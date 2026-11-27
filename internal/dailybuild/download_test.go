package dailybuild

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDownloadToFileSuccessAndLastModified(t *testing.T) {
	wantMod := time.Date(2026, 11, 10, 12, 30, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Last-Modified", wantMod.Format(http.TimeFormat))
		_, _ = w.Write([]byte("rootfs-payload"))
	}))
	defer srv.Close()

	dir := t.TempDir()
	dst := filepath.Join(dir, "openRuyi-2026-11-12-rootfs.tar")
	n, err := downloadToFile(context.Background(), WrapHTTPClient(srv.Client()), downloadRequest{
		URL:      srv.URL + "/rootfs.tar",
		Label:    "rootfs",
		DestPath: dst,
	})
	if err != nil {
		t.Fatalf("downloadToFile failed: %v", err)
	}
	if n != int64(len("rootfs-payload")) {
		t.Fatalf("written = %d, want %d", n, len("rootfs-payload"))
	}
	fi, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.ModTime().UTC().Equal(wantMod) {
		t.Errorf("mtime = %v, want %v", fi.ModTime().UTC(), wantMod)
	}
}

func TestDownloadToFileRejectsNon200EmptyTruncatedAndCancel(t *testing.T) {
	t.Run("non-200 status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("secret error body"))
		}))
		defer srv.Close()

		dir := t.TempDir()
		dst := filepath.Join(dir, "file.bin")
		_, err := downloadToFile(context.Background(), WrapHTTPClient(srv.Client()), downloadRequest{
			URL: srv.URL, Label: "test", DestPath: dst,
		})
		if err == nil || !strings.Contains(err.Error(), "404") {
			t.Fatalf("expected 404 error, got: %v", err)
		}
		if strings.Contains(err.Error(), "secret error body") {
			t.Fatal("error must not leak response body")
		}
		assertDirEmpty(t, dir)
	})

	t.Run("empty file rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		dir := t.TempDir()
		_, err := downloadToFile(context.Background(), WrapHTTPClient(srv.Client()), downloadRequest{
			URL: srv.URL, Label: "empty", DestPath: filepath.Join(dir, "empty.bin"),
		})
		if err == nil || !strings.Contains(err.Error(), "empty") {
			t.Fatalf("expected empty file error, got: %v", err)
		}
		assertDirEmpty(t, dir)
	})

	t.Run("truncated body rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("short"))
		}))
		defer srv.Close()

		dir := t.TempDir()
		_, err := downloadToFile(context.Background(), WrapHTTPClient(srv.Client()), downloadRequest{
			URL: srv.URL, Label: "trunc", DestPath: filepath.Join(dir, "trunc.bin"),
		})
		if err == nil {
			t.Fatal("expected error for truncated response")
		}
		assertDirEmpty(t, dir)
	})

	t.Run("context canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		dir := t.TempDir()
		_, err := downloadToFile(ctx, NewHTTPClient(), downloadRequest{
			URL: "http://127.0.0.1:1/x", Label: "cancel", DestPath: filepath.Join(dir, "x"),
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got: %v", err)
		}
	})
}

func TestRedirectPolicyStripsAuthCrossHostAndBlocksUnsafeRedirects(t *testing.T) {
	var sawAuthOnTarget string
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuthOnTarget = r.Header.Get("Authorization")
		_, _ = w.Write([]byte("redirected-ok"))
	}))
	defer targetSrv.Close()

	originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			t.Errorf("origin expected Authorization header, got %q", r.Header.Get("Authorization"))
		}
		http.Redirect(w, r, targetSrv.URL+"/signed?sig=SUPERSECRET", http.StatusFound)
	}))
	defer originSrv.Close()

	dir := t.TempDir()
	dst := filepath.Join(dir, "out.bin")
	_, err := downloadToFile(context.Background(), WrapHTTPClient(originSrv.Client()), downloadRequest{
		URL:      originSrv.URL + "/download",
		Label:    "artifact",
		Headers:  map[string]string{"Authorization": "Bearer secret-token"},
		DestPath: dst,
	})
	if err != nil {
		t.Fatalf("cross-host redirect download failed: %v", err)
	}
	if sawAuthOnTarget != "" {
		t.Fatalf("Authorization header leaked across host redirect: %q", sawAuthOnTarget)
	}

	// Verify HTTPS -> HTTP downgrade is blocked.
	prevHTTPS, _ := http.NewRequest(http.MethodGet, "https://api.example.invalid/item", nil)
	nextHTTP, _ := http.NewRequest(http.MethodGet, "http://cdn.example.invalid/item", nil)
	if err := safeCheckRedirect(nextHTTP, []*http.Request{prevHTTPS}); err == nil {
		t.Fatal("expected HTTPS->HTTP downgrade to be rejected")
	}

	// Verify redirect to URL with credentials is blocked.
	nextCreds, _ := http.NewRequest(http.MethodGet, "https://user:pass@cdn.example.invalid/item", nil)
	if err := safeCheckRedirect(nextCreds, []*http.Request{prevHTTPS}); err == nil {
		t.Fatal("expected redirect with embedded credentials to be rejected")
	}

	// Verify >10 redirects are rejected.
	via10 := make([]*http.Request, 10)
	for i := range via10 {
		via10[i] = prevHTTPS
	}
	nextHTTPS, _ := http.NewRequest(http.MethodGet, "https://api.example.invalid/loop", nil)
	if err := safeCheckRedirect(nextHTTPS, via10); err == nil {
		t.Fatal("expected redirect chain of 10 to be rejected")
	}

	// Verify sanitizeHTTPError strips signed redirect query URLs.
	badOrigin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:1/blob?sig=TOP_SECRET_SIGNATURE", http.StatusFound)
	}))
	defer badOrigin.Close()
	_, err = downloadToFile(context.Background(), WrapHTTPClient(badOrigin.Client()), downloadRequest{
		URL: badOrigin.URL, Label: "signed-artifact", DestPath: filepath.Join(dir, "fail.bin"),
	})
	if err == nil {
		t.Fatal("expected error for broken redirect target")
	}
	if strings.Contains(err.Error(), "TOP_SECRET_SIGNATURE") {
		t.Fatalf("error leaked signed redirect URL: %v", err)
	}
}

func assertDirEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected %s to have no leftover files, found %d", dir, len(entries))
	}
}
