package dailybuild

import (
	"compress/bzip2"
	"compress/gzip"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/openRuyi-Project/ruyi-deck/internal/config"
	"github.com/openRuyi-Project/ruyi-deck/internal/process"
)

type rpmCacheKey struct {
	baseURL string
	pkg     string
	arch    string
}

type rpmCacheEntry struct {
	cpioPath string
	rpmURL   string
	evr      RPMEVR
	err      error
}

type rpmCandidate struct {
	Href string
	EVR  RPMEVR
}

type cpioMember struct {
	RawName        string
	NormalizedName string
	Mode           uint32
	FileSize       int64
	Mtime          int64
}

// fetchRPMArtifact discovers the highest EVR RPM matching (package, arch) under
// the target's ovmf_base_url, downloads and converts it via rpm2cpio (cached per
// invocation), validates newc CPIO headers, and extracts internal_path via GNU cpio.
func (s *sourceFetcher) fetchRPMArtifact(ctx context.Context, target string, src config.ArtifactSource, dstPath string) error {
	baseURL := s.cfg.Targets[target].Dailybuild.OVMFBaseURL
	entry, err := s.ensureRPMCPIO(ctx, baseURL, src.Package, src.Architecture)
	if err != nil {
		return err
	}

	member, err := inspectCPIOForMember(entry.cpioPath, src.InternalPath)
	if err != nil {
		return fmt.Errorf("inspect CPIO archive from %s: %w", entry.rpmURL, err)
	}

	return extractCPIOMember(ctx, s.runner, entry.cpioPath, member, dstPath)
}

func (s *sourceFetcher) ensureRPMCPIO(ctx context.Context, baseURL, pkg, arch string) (rpmCacheEntry, error) {
	key := rpmCacheKey{baseURL: baseURL, pkg: pkg, arch: arch}
	if cached, ok := s.rpms[key]; ok {
		return cached, cached.err
	}

	entry, err := s.downloadAndConvertRPM(ctx, baseURL, pkg, arch)
	if errors.Is(err, context.Canceled) || ctx.Err() != nil {
		return rpmCacheEntry{}, ctx.Err()
	}
	entry.err = err
	s.rpms[key] = entry
	return entry, err
}

func (s *sourceFetcher) downloadAndConvertRPM(ctx context.Context, baseURL, pkg, arch string) (rpmCacheEntry, error) {
	cand, sourceKind, err := s.discoverLatestRPM(ctx, baseURL, pkg, arch)
	if err != nil {
		return rpmCacheEntry{}, err
	}

	rpmURL, err := config.JoinBaseAndRelativePath(baseURL, cand.Href)
	if err != nil {
		return rpmCacheEntry{}, fmt.Errorf("resolve RPM URL from %q: %w", cand.Href, err)
	}

	fmt.Fprintf(s.out, "Selected RPM (%s) for %s.%s: %s (epoch=%s ver=%s rel=%s)\n",
		sourceKind, pkg, arch, rpmURL, cand.EVR.Epoch, cand.EVR.Version, cand.EVR.Release)

	rpmFile, err := os.CreateTemp(s.cacheDir, "ovmf-*.rpm")
	if err != nil {
		return rpmCacheEntry{}, fmt.Errorf("create temp RPM path: %w", err)
	}
	rpmPath := rpmFile.Name()
	_ = rpmFile.Close()
	_ = os.Remove(rpmPath)

	if _, err := downloadToFile(ctx, s.httpClient, downloadRequest{
		URL:      rpmURL,
		Label:    fmt.Sprintf("RPM %s (%s.%s)", cand.Href, pkg, arch),
		DestPath: rpmPath,
		FilePerm: 0o600,
	}); err != nil {
		return rpmCacheEntry{}, err
	}
	defer func() { _ = os.Remove(rpmPath) }()

	cpioFile, err := os.CreateTemp(s.cacheDir, "ovmf-*.cpio")
	if err != nil {
		return rpmCacheEntry{}, fmt.Errorf("create temp CPIO file: %w", err)
	}
	cpioPath := cpioFile.Name()
	if err := cpioFile.Chmod(0o600); err != nil {
		_ = cpioFile.Close()
		_ = os.Remove(cpioPath)
		return rpmCacheEntry{}, fmt.Errorf("chmod temp CPIO file: %w", err)
	}

	convErr := s.runner.Run(ctx, process.Spec{
		Name:   "rpm2cpio",
		Args:   []string{rpmPath},
		Stdout: cpioFile,
	})
	closeErr := cpioFile.Close()
	if convErr != nil {
		_ = os.Remove(cpioPath)
		return rpmCacheEntry{}, fmt.Errorf("convert RPM with rpm2cpio: %w", convErr)
	}
	if closeErr != nil {
		_ = os.Remove(cpioPath)
		return rpmCacheEntry{}, fmt.Errorf("close converted CPIO file: %w", closeErr)
	}

	return rpmCacheEntry{
		cpioPath: cpioPath,
		rpmURL:   rpmURL,
		evr:      cand.EVR,
	}, nil
}

func (s *sourceFetcher) discoverLatestRPM(ctx context.Context, baseURL, pkg, arch string) (rpmCandidate, string, error) {
	cand, metaErr := s.discoverRPMFromMetadata(ctx, baseURL, pkg, arch)
	if metaErr == nil {
		return cand, "repodata", nil
	}
	if errors.Is(metaErr, context.Canceled) || ctx.Err() != nil {
		return rpmCandidate{}, "", ctx.Err()
	}

	fmt.Fprintf(s.out, "Note: repodata discovery under %s unavailable (%v); falling back to HTML directory index.\n", baseURL, metaErr)
	cand, idxErr := s.discoverRPMFromHTMLIndex(ctx, baseURL, pkg, arch)
	if idxErr != nil {
		if errors.Is(idxErr, context.Canceled) || ctx.Err() != nil {
			return rpmCandidate{}, "", ctx.Err()
		}
		return rpmCandidate{}, "", fmt.Errorf("RPM discovery failed (metadata: %v; HTML index: %w)", metaErr, idxErr)
	}
	return cand, "html-index", nil
}

func (s *sourceFetcher) discoverRPMFromMetadata(ctx context.Context, baseURL, pkg, arch string) (rpmCandidate, error) {
	repomdURL, err := config.JoinBaseAndRelativePath(baseURL, "repodata/repomd.xml")
	if err != nil {
		return rpmCandidate{}, err
	}

	body, err := s.httpGetBody(ctx, repomdURL, "repomd.xml")
	if err != nil {
		return rpmCandidate{}, err
	}
	defer body.Close()

	primaryHref, err := parsePrimaryLocationFromRepomd(io.LimitReader(body, 16*1024*1024))
	if err != nil {
		return rpmCandidate{}, err
	}
	if err := validateRepoRelativePath(primaryHref); err != nil {
		return rpmCandidate{}, fmt.Errorf("invalid primary metadata location %q: %w", primaryHref, err)
	}

	primaryURL, err := config.JoinBaseAndRelativePath(baseURL, primaryHref)
	if err != nil {
		return rpmCandidate{}, err
	}

	primaryBody, err := s.httpGetBody(ctx, primaryURL, "primary metadata")
	if err != nil {
		return rpmCandidate{}, err
	}
	defer primaryBody.Close()

	var xmlReader io.Reader
	lowerHref := strings.ToLower(primaryHref)
	switch {
	case strings.HasSuffix(lowerHref, ".xml"):
		xmlReader = primaryBody
	case strings.HasSuffix(lowerHref, ".gz"):
		gz, gzErr := gzip.NewReader(primaryBody)
		if gzErr != nil {
			return rpmCandidate{}, fmt.Errorf("open gzip primary metadata: %w", gzErr)
		}
		defer gz.Close()
		xmlReader = gz
	case strings.HasSuffix(lowerHref, ".bz2"):
		xmlReader = bzip2.NewReader(primaryBody)
	default:
		return rpmCandidate{}, fmt.Errorf("unsupported primary metadata compression format in %q", primaryHref)
	}

	cands, err := parsePrimaryMetadataPackages(xmlReader, pkg, arch)
	if err != nil {
		return rpmCandidate{}, err
	}
	return pickHighestRPMCandidate(cands, pkg, arch)
}

func parsePrimaryLocationFromRepomd(r io.Reader) (string, error) {
	dec := xml.NewDecoder(r)
	var sawRoot bool
	var inPrimaryData bool
	var primaryCount int
	var primaryHref string

	for {
		tok, err := dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return "", fmt.Errorf("parse repomd.xml: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if !sawRoot {
				if t.Name.Local != "repomd" {
					return "", fmt.Errorf("repomd.xml root element is %q, want \"repomd\"", t.Name.Local)
				}
				sawRoot = true
				continue
			}
			if t.Name.Local == "data" {
				for _, attr := range t.Attr {
					if attr.Name.Local == "type" && attr.Value == "primary" {
						inPrimaryData = true
						primaryCount++
					}
				}
			} else if inPrimaryData && t.Name.Local == "location" {
				for _, attr := range t.Attr {
					if attr.Name.Local == "href" {
						primaryHref = strings.TrimSpace(attr.Value)
					}
				}
			}
		case xml.EndElement:
			if t.Name.Local == "data" {
				inPrimaryData = false
			}
		}
	}

	if !sawRoot {
		return "", errors.New("repomd.xml is empty")
	}
	if primaryCount == 0 {
		return "", errors.New("repomd.xml does not contain a primary metadata entry")
	}
	if primaryCount > 1 {
		return "", fmt.Errorf("repomd.xml contains %d primary metadata entries (expected exactly 1)", primaryCount)
	}
	if primaryHref == "" {
		return "", errors.New("repomd.xml primary metadata entry has empty location href")
	}
	return primaryHref, nil
}

func parsePrimaryMetadataPackages(r io.Reader, wantPkg, wantArch string) ([]rpmCandidate, error) {
	dec := xml.NewDecoder(r)
	var cands []rpmCandidate

	var inPkg bool
	var pkgDepth int
	var pkgName, pkgArch, pkgEpoch, pkgVer, pkgRel, pkgHref string
	var currentElem string

	for {
		tok, err := dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("parse primary metadata XML: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if inPkg {
				pkgDepth++
				if pkgDepth == 1 {
					switch t.Name.Local {
					case "name", "arch":
						currentElem = t.Name.Local
					case "version":
						for _, attr := range t.Attr {
							switch attr.Name.Local {
							case "epoch":
								pkgEpoch = strings.TrimSpace(attr.Value)
							case "ver":
								pkgVer = strings.TrimSpace(attr.Value)
							case "rel":
								pkgRel = strings.TrimSpace(attr.Value)
							}
						}
					case "location":
						for _, attr := range t.Attr {
							if attr.Name.Local == "href" {
								pkgHref = strings.TrimSpace(attr.Value)
							}
						}
					}
				}
				continue
			}
			if t.Name.Local == "package" {
				pkgType := ""
				for _, attr := range t.Attr {
					if attr.Name.Local == "type" {
						pkgType = attr.Value
					}
				}
				if pkgType == "" || pkgType == "rpm" {
					inPkg = true
					pkgDepth = 0
					pkgName, pkgArch, pkgEpoch, pkgVer, pkgRel, pkgHref = "", "", "", "", "", ""
					currentElem = ""
				}
			}
		case xml.CharData:
			if inPkg && pkgDepth == 1 && currentElem != "" {
				switch currentElem {
				case "name":
					pkgName += string(t)
				case "arch":
					pkgArch += string(t)
				}
			}
		case xml.EndElement:
			if !inPkg {
				continue
			}
			if pkgDepth == 1 {
				currentElem = ""
			}
			if pkgDepth == 0 && t.Name.Local == "package" {
				name := strings.TrimSpace(pkgName)
				arch := strings.TrimSpace(pkgArch)
				if name == wantPkg && arch == wantArch {
					if err := ValidateEpoch(pkgEpoch); err != nil {
						return nil, fmt.Errorf("package %s.%s has %w", name, arch, err)
					}
					if pkgVer == "" || pkgRel == "" {
						return nil, fmt.Errorf("package %s.%s metadata is missing version or release", name, arch)
					}
					if err := validateRepoRelativePath(pkgHref); err != nil || !strings.HasSuffix(pkgHref, ".rpm") {
						return nil, fmt.Errorf("package %s.%s metadata has invalid RPM href %q", name, arch, pkgHref)
					}
					epoch := pkgEpoch
					if epoch == "" {
						epoch = "0"
					}
					cands = append(cands, rpmCandidate{
						Href: pkgHref,
						EVR: RPMEVR{
							Epoch:   epoch,
							Version: pkgVer,
							Release: pkgRel,
						},
					})
				}
				inPkg = false
				continue
			}
			if pkgDepth > 0 {
				pkgDepth--
			}
		}
	}

	return cands, nil
}

func (s *sourceFetcher) discoverRPMFromHTMLIndex(ctx context.Context, baseURL, pkg, arch string) (rpmCandidate, error) {
	body, err := s.httpGetBody(ctx, baseURL, "HTML directory index")
	if err != nil {
		return rpmCandidate{}, err
	}
	defer body.Close()

	rawHTML, err := io.ReadAll(io.LimitReader(body, 16*1024*1024))
	if err != nil {
		if ctx.Err() != nil {
			return rpmCandidate{}, ctx.Err()
		}
		return rpmCandidate{}, fmt.Errorf("read HTML directory index: %w", err)
	}

	hrefs := extractHTMLAnchorHrefs(string(rawHTML))
	prefix := pkg + "-"
	suffix := "." + arch + ".rpm"

	seen := make(map[string]struct{})
	var cands []rpmCandidate
	for _, rawHref := range hrefs {
		href := strings.TrimSpace(rawHref)
		if href == "" {
			continue
		}
		// Reject subdirectories, absolute paths, schemes, queries, fragments, backslashes, or traversal.
		if strings.ContainsAny(href, `/\?#:`) || strings.Contains(href, "..") {
			continue
		}
		unescaped, err := url.PathUnescape(href)
		if err != nil || strings.ContainsAny(unescaped, `/\?#:`) || strings.Contains(unescaped, "..") {
			continue
		}
		if !strings.HasPrefix(unescaped, prefix) || !strings.HasSuffix(unescaped, suffix) {
			continue
		}
		verRel := unescaped[len(prefix) : len(unescaped)-len(suffix)]
		// RPM version and release never contain '-'; requiring exactly one '-' excludes
		// sibling packages like "<pkg>-tools-<ver>-<rel>.<arch>.rpm".
		if strings.Count(verRel, "-") != 1 {
			continue
		}
		dash := strings.IndexByte(verRel, '-')
		ver := verRel[:dash]
		rel := verRel[dash+1:]
		if ver == "" || rel == "" {
			continue
		}
		if _, dup := seen[href]; dup {
			continue
		}
		seen[href] = struct{}{}

		cands = append(cands, rpmCandidate{
			Href: href,
			EVR: RPMEVR{
				Epoch:   "0",
				Version: ver,
				Release: rel,
			},
		})
	}

	return pickHighestRPMCandidate(cands, pkg, arch)
}

func pickHighestRPMCandidate(cands []rpmCandidate, pkg, arch string) (rpmCandidate, error) {
	if len(cands) == 0 {
		return rpmCandidate{}, fmt.Errorf("no RPM found for package %q arch %q", pkg, arch)
	}

	best := cands[0]
	ambiguous := false
	for _, c := range cands[1:] {
		cmp := CompareRPMEVR(c.EVR, best.EVR)
		if cmp > 0 {
			best = c
			ambiguous = false
		} else if cmp == 0 && c.Href != best.Href {
			ambiguous = true
		}
	}
	if ambiguous {
		return rpmCandidate{}, fmt.Errorf("ambiguous highest RPM version for package %q arch %q (version=%s release=%s)", pkg, arch, best.EVR.Version, best.EVR.Release)
	}
	return best, nil
}

func (s *sourceFetcher) httpGetBody(ctx context.Context, rawURL, label string) (io.ReadCloser, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build request for %s: %w", label, sanitizeHTTPError(err))
	}
	req.Header.Set("User-Agent", httpUserAgent)

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", label, sanitizeHTTPError(err))
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("fetch %s: unexpected HTTP status %d", label, resp.StatusCode)
	}
	return resp.Body, nil
}

func validateRepoRelativePath(p string) error {
	if p == "" {
		return errors.New("empty relative path")
	}
	if strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") {
		return errors.New("must be relative without leading or trailing '/'")
	}
	if strings.ContainsAny(p, `\?#`) || strings.Contains(p, "://") {
		return errors.New("contains disallowed characters")
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("contains disallowed path segment %q", seg)
		}
	}
	return nil
}

// extractHTMLAnchorHrefs parses <a ... href=...> links from an HTML directory index
// without external dependencies.
func extractHTMLAnchorHrefs(doc string) []string {
	var hrefs []string
	lower := strings.ToLower(doc)
	pos := 0
	for pos < len(doc) {
		idx := strings.Index(lower[pos:], "<a")
		if idx < 0 {
			break
		}
		pos += idx + 2
		if pos >= len(doc) {
			break
		}
		// Require whitespace or '>' after "<a" so tags like "<abbr>" do not match.
		if doc[pos] != ' ' && doc[pos] != '\t' && doc[pos] != '\n' && doc[pos] != '\r' {
			continue
		}
		end := strings.IndexByte(doc[pos:], '>')
		if end < 0 {
			break
		}
		tagAttrs := doc[pos : pos+end]
		pos += end + 1

		if href, ok := extractHrefAttr(tagAttrs); ok {
			hrefs = append(hrefs, html.UnescapeString(href))
		}
	}
	return hrefs
}

func extractHrefAttr(attrs string) (string, bool) {
	lower := strings.ToLower(attrs)
	i := 0
	for i < len(attrs) {
		for i < len(attrs) && isHTMLSpace(attrs[i]) {
			i++
		}
		if i >= len(attrs) {
			break
		}
		nameStart := i
		for i < len(attrs) && !isHTMLSpace(attrs[i]) && attrs[i] != '=' && attrs[i] != '/' {
			i++
		}
		name := lower[nameStart:i]
		for i < len(attrs) && isHTMLSpace(attrs[i]) {
			i++
		}
		if i >= len(attrs) || attrs[i] != '=' {
			continue
		}
		i++ // skip '='
		for i < len(attrs) && isHTMLSpace(attrs[i]) {
			i++
		}
		if i >= len(attrs) {
			break
		}

		var val string
		if attrs[i] == '"' || attrs[i] == '\'' {
			quote := attrs[i]
			i++
			valStart := i
			for i < len(attrs) && attrs[i] != quote {
				i++
			}
			val = attrs[valStart:i]
			if i < len(attrs) {
				i++
			}
		} else {
			valStart := i
			for i < len(attrs) && !isHTMLSpace(attrs[i]) {
				i++
			}
			val = attrs[valStart:i]
		}

		if name == "href" {
			return val, true
		}
	}
	return "", false
}

func isHTMLSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f'
}

// inspectCPIOForMember parses newc CPIO headers in cpioPath, validates member
// path safety across the archive, and returns the unique regular non-empty
// member matching wantInternalPath.
func inspectCPIOForMember(cpioPath, wantInternalPath string) (cpioMember, error) {
	f, err := os.Open(cpioPath)
	if err != nil {
		return cpioMember{}, fmt.Errorf("open CPIO archive: %w", err)
	}
	defer f.Close()

	const (
		headerSize    = 110
		fileTypeMask  = 0o170000
		fileTypeReg   = 0o100000
		maxNameSize   = 64 * 1024
		trailerMarker = "TRAILER!!!"
	)

	var matches []cpioMember
	var sawTrailer bool
	var hdr [headerSize]byte

	for {
		if _, err := io.ReadFull(f, hdr[:]); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return cpioMember{}, fmt.Errorf("read CPIO header: %w", err)
		}
		magic := string(hdr[0:6])
		if magic != "070701" && magic != "070702" {
			return cpioMember{}, fmt.Errorf("unsupported CPIO header magic %q (expected newc 070701 or 070702)", magic)
		}

		mode, err := parseHexUint32(hdr[14:22])
		if err != nil {
			return cpioMember{}, fmt.Errorf("parse CPIO mode: %w", err)
		}
		mtime, err := parseHexInt64(hdr[46:54])
		if err != nil {
			return cpioMember{}, fmt.Errorf("parse CPIO mtime: %w", err)
		}
		fileSize, err := parseHexInt64(hdr[54:62])
		if err != nil || fileSize < 0 {
			return cpioMember{}, fmt.Errorf("parse CPIO filesize: %w", err)
		}
		nameSize, err := parseHexInt64(hdr[94:102])
		if err != nil || nameSize <= 0 || nameSize > maxNameSize {
			return cpioMember{}, fmt.Errorf("invalid CPIO namesize %d", nameSize)
		}

		nameBuf := make([]byte, nameSize)
		if _, err := io.ReadFull(f, nameBuf); err != nil {
			return cpioMember{}, fmt.Errorf("read CPIO member name: %w", err)
		}
		if nameBuf[len(nameBuf)-1] != 0 {
			return cpioMember{}, errors.New("CPIO member name is not NUL-terminated")
		}
		rawName := string(nameBuf[:len(nameBuf)-1])

		// Skip padding after header + name to 4-byte boundary.
		if pad := alignPad4(headerSize + nameSize); pad > 0 {
			if _, err := f.Seek(pad, io.SeekCurrent); err != nil {
				return cpioMember{}, fmt.Errorf("seek CPIO name padding: %w", err)
			}
		}

		if rawName == trailerMarker {
			sawTrailer = true
			break
		}

		normName, err := normalizeAndValidateCPIOMemberPath(rawName)
		if err != nil {
			return cpioMember{}, err
		}

		if normName == wantInternalPath {
			matches = append(matches, cpioMember{
				RawName:        rawName,
				NormalizedName: normName,
				Mode:           mode,
				FileSize:       fileSize,
				Mtime:          mtime,
			})
		}

		// Skip file data + 4-byte padding.
		dataSkip := fileSize + alignPad4(fileSize)
		if dataSkip > 0 {
			if _, err := f.Seek(dataSkip, io.SeekCurrent); err != nil {
				return cpioMember{}, fmt.Errorf("seek CPIO file data for %q: %w", rawName, err)
			}
		}
	}

	if !sawTrailer {
		return cpioMember{}, errors.New("CPIO archive is truncated (missing TRAILER!!!)")
	}
	if len(matches) == 0 {
		return cpioMember{}, fmt.Errorf("CPIO archive does not contain member %q", wantInternalPath)
	}
	if len(matches) > 1 {
		return cpioMember{}, fmt.Errorf("CPIO archive contains %d duplicate entries for %q", len(matches), wantInternalPath)
	}

	m := matches[0]
	if m.Mode&fileTypeMask != fileTypeReg {
		return cpioMember{}, fmt.Errorf("CPIO member %q is not a regular file (mode=0%o)", m.RawName, m.Mode)
	}
	if m.FileSize <= 0 {
		return cpioMember{}, fmt.Errorf("CPIO member %q must not be empty", m.RawName)
	}
	return m, nil
}

func normalizeAndValidateCPIOMemberPath(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("CPIO contains an entry with an empty path")
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return "", fmt.Errorf("CPIO member %q contains control characters", raw)
		}
	}
	if strings.ContainsRune(raw, '\\') {
		return "", fmt.Errorf("CPIO member %q contains backslash", raw)
	}
	if strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("CPIO member %q uses an absolute path", raw)
	}
	if raw == "." || raw == "./" {
		return ".", nil
	}
	trimmed := strings.TrimPrefix(raw, "./")
	trimmed = strings.TrimSuffix(trimmed, "/")
	if trimmed == "" {
		return "", fmt.Errorf("CPIO member %q has invalid path", raw)
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("CPIO member %q contains disallowed path segment %q", raw, seg)
		}
	}
	return trimmed, nil
}

func extractCPIOMember(ctx context.Context, runner process.Runner, cpioPath string, member cpioMember, dstPath string) error {
	inFile, err := os.Open(cpioPath)
	if err != nil {
		return fmt.Errorf("open CPIO archive for extraction: %w", err)
	}
	defer inFile.Close()

	partFile, err := os.CreateTemp(filepath.Dir(dstPath), "."+filepath.Base(dstPath)+".*.part")
	if err != nil {
		return fmt.Errorf("create partial extracted file for %q: %w", member.NormalizedName, err)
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

	err = runner.Run(ctx, process.Spec{
		Name:   "cpio",
		Args:   []string{"-i", "--quiet", "--to-stdout", "--no-absolute-filenames", "--", member.RawName},
		Stdin:  inFile,
		Stdout: partFile,
	})
	if err != nil {
		return fmt.Errorf("extract CPIO member %q with cpio: %w", member.NormalizedName, err)
	}

	fi, err := partFile.Stat()
	if err != nil {
		return fmt.Errorf("stat extracted CPIO member %q: %w", member.NormalizedName, err)
	}
	if fi.Size() != member.FileSize {
		return fmt.Errorf("extracted CPIO member %q size is %d bytes, expected %d", member.NormalizedName, fi.Size(), member.FileSize)
	}
	if err := partFile.Chmod(0o644); err != nil {
		return fmt.Errorf("chmod extracted CPIO member %q: %w", member.NormalizedName, err)
	}
	if err := partFile.Close(); err != nil {
		return fmt.Errorf("close extracted CPIO member %q: %w", member.NormalizedName, err)
	}
	if member.Mtime > 0 {
		t := time.Unix(member.Mtime, 0)
		if err := os.Chtimes(partPath, t, t); err != nil {
			return fmt.Errorf("preserve mtime on extracted CPIO member %q: %w", member.NormalizedName, err)
		}
	}
	if err := os.Rename(partPath, dstPath); err != nil {
		return fmt.Errorf("finalize extracted CPIO member %s: %w", dstPath, err)
	}
	success = true
	return nil
}

func parseHexUint32(b []byte) (uint32, error) {
	v, err := strconv.ParseUint(string(b), 16, 32)
	return uint32(v), err
}

func parseHexInt64(b []byte) (int64, error) {
	v, err := strconv.ParseUint(string(b), 16, 64)
	return int64(v), err
}

func alignPad4(n int64) int64 {
	rem := n % 4
	if rem == 0 {
		return 0
	}
	return 4 - rem
}
