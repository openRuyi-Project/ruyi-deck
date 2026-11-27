package templates

import (
	"bytes"
	"html/template"
	"strings"
	"testing"
)

func TestIndexHTMLTemplateRendersAndEscapes(t *testing.T) {
	tmpl, err := template.New("index").Parse(IndexHTML)
	if err != nil {
		t.Fatalf("parse IndexHTML template: %v", err)
	}

	type fileRow struct {
		Name         string
		Exists       bool
		LastModified string
		Size         string
		Description  string
	}

	var buf bytes.Buffer
	err = tmpl.Execute(&buf, map[string]any{
		"release":         "2026-11-12",
		"target":          "rva23",
		"target_upper":    "RVA23",
		"channel":         "Creek",
		"copyright_year":  2026,
		"path":            "/creek/2026-11-12/rva23",
		"missing_targets": "rva20",
		"files": []fileRow{
			{
				Name:         "openRuyi-2026-11-12-rootfs.tar",
				Exists:       true,
				LastModified: "2026-11-12 08:00:00 +0800",
				Size:         "1.50 MiB",
				Description:  "Container <script>alert(1)</script>",
			},
			{
				Name:        "RISCV_VIRT_CODE.fd",
				Exists:      false,
				Description: "RISC-V virtual firmware code",
			},
			{
				Name:         "SHA256SUMS",
				Exists:       true,
				LastModified: "2026-11-12 08:01:00 +0800",
				Size:         "96 B",
				Description:  "SHA-256 checksums",
			},
		},
	})
	if err != nil {
		t.Fatalf("execute IndexHTML template: %v", err)
	}

	out := buf.String()
	for _, want := range []string{
		`lang="en-US"`,
		"Creek",
		"2026-11-12",
		"RVA23",
		"/creek/2026-11-12/rva23",
		"Parent Directory",
		"Missing targets: rva20",
		`<a href="openRuyi-2026-11-12-rootfs.tar">openRuyi-2026-11-12-rootfs.tar</a>`,
		`<span class="missing">RISCV_VIRT_CODE.fd</span>`,
		`<a href="SHA256SUMS">SHA256SUMS</a>`,
		"&lt;script&gt;alert(1)&lt;/script&gt;",
		"openRuyi Project Contributors",
		"ISCAS",
		"beian.miit.gov.cn",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered HTML missing %q", want)
		}
	}
	if strings.Contains(out, "<script>alert(1)</script>") {
		t.Fatal("rendered HTML failed to escape raw script tag")
	}
}
