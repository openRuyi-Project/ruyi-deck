// Package dailybuild implements openRuyi Dailybuild artifact discovery,
// downloading, extraction, verification, metadata generation, atomic publishing,
// current symlink management, and calendar-day retention cleanup.
package dailybuild

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// HTTP client limits per specification Section 10.6.
	httpResponseHeaderTimeout = 30 * time.Second
	httpTotalRequestTimeout   = 6 * time.Hour
	httpMaxRedirects          = 10
	httpUserAgent             = "ruyi-deck"
)

// NewHTTPClient constructs an HTTP client enforcing response header timeouts,
// 6-hour request timeout, redirect safety rules, and cross-host Authorization
// header stripping.
func NewHTTPClient() *http.Client {
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ResponseHeaderTimeout: httpResponseHeaderTimeout,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return WrapHTTPClient(&http.Client{
		Transport: transport,
		Timeout:   httpTotalRequestTimeout,
	})
}

// WrapHTTPClient applies ruyi-deck's redirect security policy and timeout defaults
// to an existing http.Client (useful in tests using httptest.Server).
func WrapHTTPClient(base *http.Client) *http.Client {
	if base == nil {
		return NewHTTPClient()
	}
	cp := *base
	if cp.Timeout == 0 {
		cp.Timeout = httpTotalRequestTimeout
	}
	cp.CheckRedirect = safeCheckRedirect
	return &cp
}

func safeCheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= httpMaxRedirects {
		return fmt.Errorf("stopped after %d redirects", httpMaxRedirects)
	}
	if req.URL == nil {
		return errors.New("redirect target URL is missing")
	}
	if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
		return fmt.Errorf("redirect to disallowed scheme %q", req.URL.Scheme)
	}
	if req.URL.User != nil {
		return errors.New("redirect to URL with embedded credentials is not allowed")
	}

	prev := via[len(via)-1]
	if prev.URL != nil && prev.URL.Scheme == "https" && req.URL.Scheme != "https" {
		return errors.New("HTTPS to HTTP redirect downgrade is not allowed")
	}

	// Strip Authorization whenever the host changes from either the previous hop
	// or the initial request.
	if (prev.URL != nil && !strings.EqualFold(req.URL.Host, prev.URL.Host)) ||
		(via[0].URL != nil && !strings.EqualFold(req.URL.Host, via[0].URL.Host)) {
		req.Header.Del("Authorization")
	}
	return nil
}

// sanitizeHTTPError removes outer *url.Error URLs so signed redirect URLs or
// query parameters are never leaked into logs or error messages.
func sanitizeHTTPError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		inner := sanitizeHTTPError(urlErr.Err)
		if errors.Is(inner, context.Canceled) {
			return context.Canceled
		}
		if urlErr.Op != "" {
			return fmt.Errorf("HTTP %s failed: %w", urlErr.Op, inner)
		}
		return fmt.Errorf("HTTP request failed: %w", inner)
	}
	return err
}

type downloadRequest struct {
	URL            string
	Label          string // safe label for error reporting (must not contain secrets)
	Headers        map[string]string
	DestPath       string
	FilePerm       os.FileMode // defaults to 0644 when zero
	ExpectedSize   int64       // > 0 enforces exact byte count
	ExpectedSHA256 string      // non-empty lowercase 64-hex enforces exact SHA-256
	OverrideMtime  *time.Time  // if non-nil and non-zero, preferred over Last-Modified
}

// downloadToFile streams an HTTP 200 response into a private .part file in the
// destination directory, validates non-empty length, Content-Length, optional
// expected size and SHA-256 digest, applies mtime and permissions, and atomically
// renames it to req.DestPath.
func downloadToFile(ctx context.Context, client *http.Client, req downloadRequest) (int64, error) {
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, req.URL, nil)
	if err != nil {
		return 0, fmt.Errorf("build download request for %s: %w", req.Label, sanitizeHTTPError(err))
	}
	httpReq.Header.Set("User-Agent", httpUserAgent)
	for k, v := range req.Headers {
		httpReq.Header.Set(k, v)
	}

	resp, err := client.Do(httpReq)
	if err != nil {
		return 0, fmt.Errorf("download %s: %w", req.Label, sanitizeHTTPError(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("download %s: unexpected HTTP status %d", req.Label, resp.StatusCode)
	}

	destDir := filepath.Dir(req.DestPath)
	partFile, err := os.CreateTemp(destDir, "."+filepath.Base(req.DestPath)+".*.part")
	if err != nil {
		return 0, fmt.Errorf("create partial download file for %s: %w", req.Label, err)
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
		return 0, fmt.Errorf("chmod partial download file for %s: %w", req.Label, err)
	}

	hasher := sha256.New()
	var dst io.Writer = partFile
	if req.ExpectedSHA256 != "" {
		dst = io.MultiWriter(partFile, hasher)
	}

	written, err := io.Copy(dst, resp.Body)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, fmt.Errorf("read response body for %s: %w", req.Label, sanitizeHTTPError(err))
	}

	if written <= 0 {
		return 0, fmt.Errorf("download %s: downloaded file is empty", req.Label)
	}
	if resp.ContentLength >= 0 && written != resp.ContentLength {
		return 0, fmt.Errorf("download %s: transferred %d bytes, expected Content-Length %d", req.Label, written, resp.ContentLength)
	}
	if req.ExpectedSize > 0 && written != req.ExpectedSize {
		return 0, fmt.Errorf("download %s: transferred %d bytes, expected %d", req.Label, written, req.ExpectedSize)
	}
	if req.ExpectedSHA256 != "" {
		gotHex := hex.EncodeToString(hasher.Sum(nil))
		if gotHex != req.ExpectedSHA256 {
			return 0, fmt.Errorf("download %s: sha256 mismatch (got %s, expected %s)", req.Label, gotHex, req.ExpectedSHA256)
		}
	}

	perm := req.FilePerm
	if perm == 0 {
		perm = 0o644
	}
	if err := partFile.Chmod(perm); err != nil {
		return 0, fmt.Errorf("chmod downloaded file for %s: %w", req.Label, err)
	}
	if err := partFile.Close(); err != nil {
		return 0, fmt.Errorf("close downloaded file for %s: %w", req.Label, err)
	}

	var mtime time.Time
	if req.OverrideMtime != nil && !req.OverrideMtime.IsZero() {
		mtime = *req.OverrideMtime
	} else if lm := strings.TrimSpace(resp.Header.Get("Last-Modified")); lm != "" {
		if parsed, parseErr := http.ParseTime(lm); parseErr == nil && !parsed.IsZero() {
			mtime = parsed
		}
	}
	if !mtime.IsZero() {
		if err := os.Chtimes(partPath, mtime, mtime); err != nil {
			return 0, fmt.Errorf("set mtime on %s: %w", req.Label, err)
		}
	}

	if err := os.Rename(partPath, req.DestPath); err != nil {
		return 0, fmt.Errorf("finalize downloaded file %s: %w", req.DestPath, err)
	}
	success = true
	return written, nil
}
