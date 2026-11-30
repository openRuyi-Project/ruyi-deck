package dailybuild

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html/template"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/openRuyi-Project/ruyi-deck/internal/config"
	"github.com/openRuyi-Project/ruyi-deck/internal/fsutil"
	"github.com/openRuyi-Project/ruyi-deck/templates"
)

const (
	checksumFileName = "SHA256SUMS"
	indexFileName    = "index.html"
)

var indexTemplate = template.Must(template.New("index.html").Parse(templates.IndexHTML))

// indexFileRow is passed to templates/index.html.tmpl for each file entry.
type indexFileRow struct {
	Name         string
	Exists       bool
	LastModified string
	Size         string
	Description  string
}

// targetArtifactSpec represents one resolved manifest entry for a specific target and date.
type targetArtifactSpec struct {
	Artifact config.Artifact
	Source   config.ArtifactSource
	Filename string
}

// generateSHA256SUMS computes streaming SHA-256 checksums for all existing,
// verified artifact files in targetDir (sorted lexicographically by filename)
// and writes SHA256SUMS atomically with mode 0644.
func generateSHA256SUMS(targetDir string, specs []targetArtifactSpec) error {
	var present []string
	for _, spec := range specs {
		p := filepath.Join(targetDir, spec.Filename)
		if _, err := os.Lstat(p); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return fmt.Errorf("inspect artifact %s for checksum: %w", spec.Filename, err)
		}
		if _, err := fsutil.CheckRegularNonEmptyFile(p); err != nil {
			return fmt.Errorf("validate artifact %s for checksum: %w", spec.Filename, err)
		}
		present = append(present, spec.Filename)
	}
	if len(present) == 0 {
		return fmt.Errorf("no artifact files present in %s to checksum", targetDir)
	}

	sort.Strings(present)

	var buf bytes.Buffer
	for _, name := range present {
		sum, err := sha256File(filepath.Join(targetDir, name))
		if err != nil {
			return fmt.Errorf("hash %s: %w", name, err)
		}
		fmt.Fprintf(&buf, "%s  %s\n", sum, name)
	}

	outPath := filepath.Join(targetDir, checksumFileName)
	if err := fsutil.WriteFileAtomic(outPath, buf.Bytes(), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", outPath, err)
	}
	return nil
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// renderTargetIndexHTML generates and atomically writes index.html in targetDir
// using actual filesystem metadata for present artifacts and SHA256SUMS.
func renderTargetIndexHTML(cfg *config.Config, targetDir, dateStr, target string, specs []targetArtifactSpec, copyrightYear int, missingTargets []string) error {
	rows := make([]indexFileRow, 0, len(specs)+1)

	for _, spec := range specs {
		p := filepath.Join(targetDir, spec.Filename)
		_, lstatErr := os.Lstat(p)
		if lstatErr != nil {
			if os.IsNotExist(lstatErr) {
				rows = append(rows, indexFileRow{
					Name:        spec.Filename,
					Exists:      false,
					Description: spec.Artifact.Description,
				})
				continue
			}
			return fmt.Errorf("inspect artifact %s for index.html: %w", spec.Filename, lstatErr)
		}

		fi, err := fsutil.CheckRegularNonEmptyFile(p)
		if err != nil {
			return fmt.Errorf("validate artifact %s for index.html: %w", spec.Filename, err)
		}
		rows = append(rows, indexFileRow{
			Name:         spec.Filename,
			Exists:       true,
			LastModified: fi.ModTime().In(cfg.Location).Format("2006-01-02 15:04:05 -0700"),
			Size:         formatBinarySize(fi.Size()),
			Description:  spec.Artifact.Description,
		})
	}

	sumPath := filepath.Join(targetDir, checksumFileName)
	sumFI, err := fsutil.CheckRegularNonEmptyFile(sumPath)
	if err != nil {
		return fmt.Errorf("validate %s for index.html: %w", checksumFileName, err)
	}
	rows = append(rows, indexFileRow{
		Name:         checksumFileName,
		Exists:       true,
		LastModified: sumFI.ModTime().In(cfg.Location).Format("2006-01-02 15:04:05 -0700"),
		Size:         formatBinarySize(sumFI.Size()),
		Description:  "SHA-256 checksums",
	})

	icpNumber := ""
	if cfg.ICP.Enabled {
		icpNumber = cfg.ICP.Number
	}

	data := map[string]any{
		"release":         dateStr,
		"target":          target,
		"target_upper":    strings.ToUpper(target),
		"channel":         cfg.Dailybuild.Channel,
		"copyright_year":  copyrightYear,
		"icp_number":      icpNumber,
		"files":           rows,
		"missing_targets": strings.Join(missingTargets, ", "),
	}

	var buf bytes.Buffer
	if err := indexTemplate.Execute(&buf, data); err != nil {
		return fmt.Errorf("render index.html template: %w", err)
	}

	outPath := filepath.Join(targetDir, indexFileName)
	if err := fsutil.WriteFileAtomic(outPath, buf.Bytes(), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", outPath, err)
	}
	return nil
}

func formatBinarySize(bytesCount int64) string {
	const unit = 1024
	if bytesCount < unit {
		return fmt.Sprintf("%d B", bytesCount)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB", "PiB"}
	val := float64(bytesCount)
	for _, u := range units {
		val /= unit
		if val < unit || u == units[len(units)-1] {
			return fmt.Sprintf("%.2f %s", val, u)
		}
	}
	return fmt.Sprintf("%d B", bytesCount)
}
