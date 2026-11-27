package dailybuild

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openRuyi-Project/ruyi-deck/internal/config"
	"github.com/openRuyi-Project/ruyi-deck/internal/process"
)

func TestCompareRPMEVR(t *testing.T) {
	tests := []struct {
		name string
		a, b RPMEVR
		want int
	}{
		{
			name: "epoch beats version",
			a:    RPMEVR{Epoch: "1", Version: "1.0", Release: "1"},
			b:    RPMEVR{Epoch: "0", Version: "9.9", Release: "9"},
			want: 1,
		},
		{
			name: "numeric beats lexicographical",
			a:    RPMEVR{Epoch: "0", Version: "1.10", Release: "1"},
			b:    RPMEVR{Epoch: "0", Version: "1.2", Release: "1"},
			want: 1,
		},
		{
			name: "leading zeros equal",
			a:    RPMEVR{Epoch: "0", Version: "2026.02", Release: "01"},
			b:    RPMEVR{Epoch: "0", Version: "2026.2", Release: "1"},
			want: 0,
		},
		{
			name: "tilde sorts before release",
			a:    RPMEVR{Epoch: "0", Version: "1.0~rc1", Release: "1"},
			b:    RPMEVR{Epoch: "0", Version: "1.0", Release: "1"},
			want: -1,
		},
		{
			name: "caret sorts after release",
			a:    RPMEVR{Epoch: "0", Version: "1.0^git1", Release: "1"},
			b:    RPMEVR{Epoch: "0", Version: "1.0", Release: "1"},
			want: 1,
		},
		{
			name: "caret sorts before next dot release",
			a:    RPMEVR{Epoch: "0", Version: "1.0^git1", Release: "1"},
			b:    RPMEVR{Epoch: "0", Version: "1.0.1", Release: "1"},
			want: -1,
		},
		{
			name: "numeric beats alpha",
			a:    RPMEVR{Epoch: "0", Version: "1.0.1", Release: "1"},
			b:    RPMEVR{Epoch: "0", Version: "1.0a", Release: "1"},
			want: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := CompareRPMEVR(tc.a, tc.b); got != tc.want {
				t.Fatalf("CompareRPMEVR(%+v, %+v) = %d, want %d", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

type cpioTestEntry struct {
	Name  string
	Mode  uint32
	Mtime int64
	Data  []byte
}

func buildNewcCPIO(t *testing.T, entries []cpioTestEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	writeEntry := func(ino int, e cpioTestEntry) {
		nameBytes := append([]byte(e.Name), 0)
		hdr := fmt.Sprintf("070701%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X",
			ino, e.Mode, 0, 0, 1, e.Mtime, len(e.Data), 0, 0, 0, 0, len(nameBytes), 0)
		buf.WriteString(hdr)
		buf.Write(nameBytes)
		if pad := alignPad4(int64(len(hdr) + len(nameBytes))); pad > 0 {
			buf.Write(make([]byte, pad))
		}
		buf.Write(e.Data)
		if pad := alignPad4(int64(len(e.Data))); pad > 0 {
			buf.Write(make([]byte, pad))
		}
	}

	for i, e := range entries {
		writeEntry(i+1, e)
	}
	writeEntry(0, cpioTestEntry{Name: "TRAILER!!!", Mode: 0})
	return buf.Bytes()
}

type mockRPMRunner struct {
	cpioPayload []byte
	extracted   map[string][]byte
	rpm2cpioCnt int
	cpioCnt     int
}

func (m *mockRPMRunner) LookPath(file string) (string, error) {
	return "/usr/bin/" + file, nil
}

func (m *mockRPMRunner) Run(_ context.Context, spec process.Spec) error {
	switch spec.Name {
	case "rpm2cpio":
		m.rpm2cpioCnt++
		_, err := spec.Stdout.Write(m.cpioPayload)
		return err
	case "cpio":
		m.cpioCnt++
		// Verify exact argument contract: -i --quiet --to-stdout --no-absolute-filenames -- <member>
		if len(spec.Args) != 6 || spec.Args[4] != "--" || spec.Args[3] != "--no-absolute-filenames" {
			return fmt.Errorf("unexpected cpio args: %v", spec.Args)
		}
		memberName := spec.Args[5]
		data, ok := m.extracted[memberName]
		if !ok {
			return fmt.Errorf("member %q not found in mock cpio", memberName)
		}
		_, err := spec.Stdout.Write(data)
		return err
	default:
		return fmt.Errorf("unexpected command %q", spec.Name)
	}
}

func TestOVMFDiscoveryMetadataAndHTMLFallbackAndCaching(t *testing.T) {
	codeBytes := []byte("FIRMWARE-CODE-BYTES")
	varsBytes := []byte("FIRMWARE-VARS-BYTES")
	cpioArchive := buildNewcCPIO(t, []cpioTestEntry{
		{Name: "./usr/share/ovmf/virt_code.fd", Mode: 0o100644, Mtime: 1700000000, Data: codeBytes},
		{Name: "./usr/share/ovmf/virt_vars.fd", Mode: 0o100644, Mtime: 1700000000, Data: varsBytes},
	})

	t.Run("repomd gzip primary metadata + single-call RPM cache", func(t *testing.T) {
		var primaryGZ bytes.Buffer
		gzw := gzip.NewWriter(&primaryGZ)
		_, _ = io.WriteString(gzw, `<?xml version="1.0" encoding="UTF-8"?>
<metadata xmlns="http://linux.duke.edu/metadata/common">
  <package type="rpm">
    <name>ovmf</name><arch>riscv64</arch>
    <version epoch="0" ver="2026.2" rel="1"/>
    <location href="ovmf-2026.2-1.riscv64.rpm"/>
  </package>
  <package type="rpm">
    <name>ovmf</name><arch>riscv64</arch>
    <version epoch="0" ver="2026.10" rel="1"/>
    <location href="ovmf-2026.10-1.riscv64.rpm"/>
  </package>
  <package type="rpm">
    <name>ovmf</name><arch>x86_64</arch>
    <version epoch="1" ver="2099.1" rel="1"/>
    <location href="ovmf-2099.1-1.x86_64.rpm"/>
  </package>
</metadata>`)
		_ = gzw.Close()

		var downloadedPath string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repo/repodata/repomd.xml":
				_, _ = io.WriteString(w, `<repomd><data type="primary"><location href="repodata/primary.xml.gz"/></data></repomd>`)
			case "/repo/repodata/primary.xml.gz":
				_, _ = w.Write(primaryGZ.Bytes())
			case "/repo/ovmf-2026.10-1.riscv64.rpm":
				downloadedPath = r.URL.Path
				_, _ = w.Write([]byte("fake-rpm-payload"))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		runner := &mockRPMRunner{
			cpioPayload: cpioArchive,
			extracted: map[string][]byte{
				"./usr/share/ovmf/virt_code.fd": codeBytes,
				"./usr/share/ovmf/virt_vars.fd": varsBytes,
			},
		}

		fetcher := &sourceFetcher{
			cfg: &config.Config{
				Targets: map[string]config.TargetConfig{
					config.TargetRVA23: {Dailybuild: config.TargetDailybuildConfig{OVMFBaseURL: srv.URL + "/repo/"}},
				},
			},
			httpClient: WrapHTTPClient(srv.Client()),
			runner:     runner,
			cacheDir:   t.TempDir(),
			out:        &bytes.Buffer{},
			rpms:       make(map[rpmCacheKey]rpmCacheEntry),
		}

		outDir := t.TempDir()
		err := fetcher.fetchRPMArtifact(context.Background(), config.TargetRVA23, config.ArtifactSource{
			Type: config.SourceTypeRPM, Package: "ovmf", Architecture: "riscv64", InternalPath: "usr/share/ovmf/virt_code.fd",
		}, filepath.Join(outDir, "RISCV_VIRT_CODE.fd"))
		if err != nil {
			t.Fatalf("fetch virt_code failed: %v", err)
		}
		err = fetcher.fetchRPMArtifact(context.Background(), config.TargetRVA23, config.ArtifactSource{
			Type: config.SourceTypeRPM, Package: "ovmf", Architecture: "riscv64", InternalPath: "usr/share/ovmf/virt_vars.fd",
		}, filepath.Join(outDir, "RISCV_VIRT_VARS.fd"))
		if err != nil {
			t.Fatalf("fetch virt_vars failed: %v", err)
		}

		if downloadedPath != "/repo/ovmf-2026.10-1.riscv64.rpm" {
			t.Errorf("downloaded %q, want highest EVR 2026.10-1", downloadedPath)
		}
		if runner.rpm2cpioCnt != 1 || runner.cpioCnt != 2 {
			t.Errorf("expected cached rpm2cpio=1 and cpio=2, got rpm2cpio=%d cpio=%d", runner.rpm2cpioCnt, runner.cpioCnt)
		}
	})

	t.Run("unsupported metadata compression falls back to HTML index and excludes sibling packages", func(t *testing.T) {
		var downloadedPath string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repo/repodata/repomd.xml":
				_, _ = io.WriteString(w, `<repomd><data type="primary"><location href="repodata/primary.xml.zst"/></data></repomd>`)
			case "/repo/repodata/primary.xml.zst":
				_, _ = w.Write([]byte("zstd-unsupported"))
			case "/repo/":
				_, _ = io.WriteString(w, `<html><body>
					<a href="../ovmf-9999.1-1.riscv64.rpm">parent</a>
					<a href="sub/ovmf-9999.1-1.riscv64.rpm">subdir</a>
					<a href="ovmf-tools-9999.1-1.riscv64.rpm">sibling pkg</a>
					<a href="ovmf-2026.2-1.riscv64.rpm">older</a>
					<a href="ovmf-2026.11-2.riscv64.rpm">newest</a>
					<a href="ovmf-2027.1-1.x86_64.rpm">wrong arch</a>
				</body></html>`)
			case "/repo/ovmf-2026.11-2.riscv64.rpm":
				downloadedPath = r.URL.Path
				_, _ = w.Write([]byte("rpm-bytes"))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		runner := &mockRPMRunner{
			cpioPayload: cpioArchive,
			extracted:   map[string][]byte{"./usr/share/ovmf/virt_code.fd": codeBytes},
		}
		fetcher := &sourceFetcher{
			cfg: &config.Config{
				Targets: map[string]config.TargetConfig{
					config.TargetRVA20: {Dailybuild: config.TargetDailybuildConfig{OVMFBaseURL: srv.URL + "/repo/"}},
				},
			},
			httpClient: WrapHTTPClient(srv.Client()),
			runner:     runner,
			cacheDir:   t.TempDir(),
			out:        &bytes.Buffer{},
			rpms:       make(map[rpmCacheKey]rpmCacheEntry),
		}

		err := fetcher.fetchRPMArtifact(context.Background(), config.TargetRVA20, config.ArtifactSource{
			Type: config.SourceTypeRPM, Package: "ovmf", Architecture: "riscv64", InternalPath: "usr/share/ovmf/virt_code.fd",
		}, filepath.Join(t.TempDir(), "RISCV_VIRT_CODE.fd"))
		if err != nil {
			t.Fatalf("HTML fallback failed: %v", err)
		}
		if downloadedPath != "/repo/ovmf-2026.11-2.riscv64.rpm" {
			t.Fatalf("downloaded %q, want ovmf-2026.11-2.riscv64.rpm", downloadedPath)
		}
	})

	t.Run("cancellation during metadata discovery does not fall back to HTML index", func(t *testing.T) {
		var indexHits int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/repo/" {
				indexHits++
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		fetcher := &sourceFetcher{
			cfg: &config.Config{
				Targets: map[string]config.TargetConfig{
					config.TargetRVA20: {Dailybuild: config.TargetDailybuildConfig{OVMFBaseURL: srv.URL + "/repo/"}},
				},
			},
			httpClient: WrapHTTPClient(srv.Client()),
			out:        &bytes.Buffer{},
			rpms:       make(map[rpmCacheKey]rpmCacheEntry),
		}
		_, _, err := fetcher.discoverLatestRPM(ctx, srv.URL+"/repo/", "ovmf", "riscv64")
		if err == nil {
			t.Fatal("expected cancellation error")
		}
		if indexHits != 0 {
			t.Fatalf("HTML index fallback should not run on cancellation, got %d hits", indexHits)
		}
	})
}

func TestInspectCPIODangerousPathsAndNonRegularMembers(t *testing.T) {
	cases := []struct {
		name    string
		entries []cpioTestEntry
		wantErr string
	}{
		{
			name: "dangerous traversal path in archive rejected",
			entries: []cpioTestEntry{
				{Name: "./usr/share/ovmf/virt_code.fd", Mode: 0o100644, Data: []byte("ok")},
				{Name: "../evil", Mode: 0o100644, Data: []byte("bad")},
			},
			wantErr: "disallowed path segment",
		},
		{
			name: "absolute path in archive rejected",
			entries: []cpioTestEntry{
				{Name: "/etc/passwd", Mode: 0o100644, Data: []byte("bad")},
			},
			wantErr: "absolute path",
		},
		{
			name: "symlink target member rejected",
			entries: []cpioTestEntry{
				{Name: "./usr/share/ovmf/virt_code.fd", Mode: 0o120777, Data: []byte("/etc/passwd")},
			},
			wantErr: "not a regular file",
		},
		{
			name: "duplicate target member rejected",
			entries: []cpioTestEntry{
				{Name: "./usr/share/ovmf/virt_code.fd", Mode: 0o100644, Data: []byte("a")},
				{Name: "usr/share/ovmf/virt_code.fd", Mode: 0o100644, Data: []byte("b")},
			},
			wantErr: "duplicate entries",
		},
		{
			name: "empty target member rejected",
			entries: []cpioTestEntry{
				{Name: "./usr/share/ovmf/virt_code.fd", Mode: 0o100644, Data: nil},
			},
			wantErr: "must not be empty",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cpioPath := filepath.Join(t.TempDir(), "bad.cpio")
			if err := os.WriteFile(cpioPath, buildNewcCPIO(t, tc.entries), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := inspectCPIOForMember(cpioPath, "usr/share/ovmf/virt_code.fd")
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("inspectCPIOForMember err = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}
