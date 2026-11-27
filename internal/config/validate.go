package config

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
)

const (
	// MaxSafeNameBytes is the maximum byte length for layout names, IDs, and generated filenames.
	MaxSafeNameBytes = 240
)

// ValidateSafeName checks the spec's safe-name rule:
// starts with an ASCII letter or digit, contains only [A-Za-z0-9._-], and is at most 240 bytes.
func ValidateSafeName(s string) error {
	if len(s) == 0 {
		return errors.New("must not be empty")
	}
	if len(s) > MaxSafeNameBytes {
		return fmt.Errorf("length %d exceeds maximum %d bytes", len(s), MaxSafeNameBytes)
	}
	if !isASCIIAlphaNum(s[0]) {
		return fmt.Errorf("%q must start with an ASCII letter or digit", s)
	}
	for i := 1; i < len(s); i++ {
		b := s[i]
		if !isASCIIAlphaNum(b) && b != '.' && b != '_' && b != '-' {
			return fmt.Errorf("%q contains disallowed character %q", s, b)
		}
	}
	return nil
}

func isASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// ParseTimezone parses an IANA timezone name or fixed offset UTC+HH:MM / UTC-HH:MM.
// Empty values, whitespace, and "Local" are rejected.
func ParseTimezone(tz string) (*time.Location, error) {
	if tz == "" {
		return nil, errors.New("timezone must not be empty")
	}
	if strings.TrimSpace(tz) != tz {
		return nil, fmt.Errorf("timezone %q must not have leading or trailing whitespace", tz)
	}
	if tz == "Local" {
		return nil, errors.New("timezone \"Local\" is not allowed")
	}

	if strings.HasPrefix(tz, "UTC+") || strings.HasPrefix(tz, "UTC-") {
		if len(tz) != 9 || tz[6] != ':' {
			return nil, fmt.Errorf("invalid UTC offset timezone %q (expected UTC+HH:MM or UTC-HH:MM)", tz)
		}
		if !isASCIIDigit(tz[4]) || !isASCIIDigit(tz[5]) || !isASCIIDigit(tz[7]) || !isASCIIDigit(tz[8]) {
			return nil, fmt.Errorf("invalid UTC offset timezone %q", tz)
		}
		hours, errH := strconv.Atoi(tz[4:6])
		mins, errM := strconv.Atoi(tz[7:9])
		if errH != nil || errM != nil || hours < 0 || hours > 23 || mins < 0 || mins > 59 {
			return nil, fmt.Errorf("invalid UTC offset range in %q", tz)
		}
		offsetSeconds := hours*3600 + mins*60
		if tz[3] == '-' {
			offsetSeconds = -offsetSeconds
		}
		return time.FixedZone(tz, offsetSeconds), nil
	}

	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, fmt.Errorf("invalid timezone %q: %w", tz, err)
	}
	return loc, nil
}

// ParseCanonicalDate parses a real, zero-padded YYYY-MM-DD date and rejects year 0000.
func ParseCanonicalDate(s string) (time.Time, error) {
	if len(s) != 10 || s[4] != '-' || s[7] != '-' {
		return time.Time{}, fmt.Errorf("invalid date %q: expected canonical YYYY-MM-DD", s)
	}
	for i := 0; i < len(s); i++ {
		if i == 4 || i == 7 {
			continue
		}
		if !isASCIIDigit(s[i]) {
			return time.Time{}, fmt.Errorf("invalid date %q: expected canonical YYYY-MM-DD", s)
		}
	}
	if s[:4] == "0000" {
		return time.Time{}, fmt.Errorf("invalid date %q: year 0000 is not allowed", s)
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil || t.Format("2006-01-02") != s || t.Year() < 1 {
		return time.Time{}, fmt.Errorf("invalid date %q: not a real calendar date", s)
	}
	return t, nil
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

// ValidateToken verifies that an optional GitHub token contains only visible ASCII
// characters (0x21..0x7e) with no spaces, tabs, or newlines.
func ValidateToken(token string) error {
	for i := 0; i < len(token); i++ {
		b := token[i]
		if b < 0x21 || b > 0x7e {
			return errors.New("token must contain only visible ASCII characters without spaces or newlines")
		}
	}
	return nil
}

// ValidateHTTPURL validates a full HTTP(S) URL with no embedded userinfo,
// fragment, control characters, or whitespace.
func ValidateHTTPURL(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, errors.New("URL must not be empty")
	}
	if hasControlOrSpace(raw) {
		return nil, fmt.Errorf("URL %q must not contain whitespace or control characters", raw)
	}
	if strings.ContainsRune(raw, '#') {
		return nil, fmt.Errorf("URL %q must not contain a fragment", raw)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse URL %q: %w", raw, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("URL %q must use http or https scheme", raw)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("URL %q must have a host", raw)
	}
	if u.User != nil {
		return nil, fmt.Errorf("URL %q must not contain embedded credentials", raw)
	}
	if u.Fragment != "" {
		return nil, fmt.Errorf("URL %q must not contain a fragment", raw)
	}
	return u, nil
}

// ValidateBaseURL validates an HTTP(S) base URL without query string, fragment,
// or credentials. When requireTrailingSlash is true, the URL must end with "/".
func ValidateBaseURL(raw string, requireTrailingSlash bool) (*url.URL, error) {
	u, err := ValidateHTTPURL(raw)
	if err != nil {
		return nil, err
	}
	if u.RawQuery != "" || strings.ContainsRune(raw, '?') {
		return nil, fmt.Errorf("base URL %q must not contain a query string", raw)
	}
	if requireTrailingSlash && !strings.HasSuffix(raw, "/") {
		return nil, fmt.Errorf("base URL %q must end with '/'", raw)
	}
	return u, nil
}

// ValidateRelativeURLPath validates a relative source path (such as
// "openruyi:/mkosi/rva20/openruyi-rootfs_riscv64.tar" or "riscv64") without
// mistaking colons inside path segments for a URL scheme.
func ValidateRelativeURLPath(rel string) error {
	if rel == "" {
		return errors.New("relative path must not be empty")
	}
	if hasControlOrSpace(rel) {
		return fmt.Errorf("relative path %q must not contain whitespace or control characters", rel)
	}
	if strings.ContainsAny(rel, `\#?`) {
		return fmt.Errorf("relative path %q must not contain '\\', '?', or '#'", rel)
	}
	if strings.HasPrefix(rel, "/") || strings.HasSuffix(rel, "/") {
		return fmt.Errorf("relative path %q must not start or end with '/'", rel)
	}
	if strings.Contains(rel, "://") {
		return fmt.Errorf("relative path %q must not contain a URL scheme", rel)
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("relative path %q contains invalid path segment %q", rel, seg)
		}
	}
	return nil
}

// JoinBaseAndRelativePath appends a validated relative path onto an HTTP(S) base URL
// while preserving colons in path segments (e.g. "openruyi:/mkosi/...") instead of
// interpreting them as URL schemes.
func JoinBaseAndRelativePath(baseRaw, rel string) (string, error) {
	baseU, err := ValidateBaseURL(baseRaw, false)
	if err != nil {
		return "", err
	}
	if err := ValidateRelativeURLPath(rel); err != nil {
		return "", err
	}
	joined := strings.TrimRight(baseRaw, "/") + "/" + rel
	parsed, err := ValidateHTTPURL(joined)
	if err != nil {
		return "", err
	}
	if parsed.Scheme != baseU.Scheme || !strings.EqualFold(parsed.Host, baseU.Host) {
		return "", fmt.Errorf("joined URL %q changed scheme or host from base %q", joined, baseRaw)
	}
	return joined, nil
}

// ValidateZIPMatchPattern validates a path.Match pattern for GitHub Actions ZIP members.
func ValidateZIPMatchPattern(pattern string) error {
	if pattern == "" {
		return errors.New("match pattern must not be empty")
	}
	if hasControlChars(pattern) {
		return fmt.Errorf("match pattern %q must not contain control characters", pattern)
	}
	if strings.ContainsRune(pattern, '\\') {
		return fmt.Errorf("match pattern %q must not contain backslashes", pattern)
	}
	if strings.HasPrefix(pattern, "/") || strings.HasSuffix(pattern, "/") {
		return fmt.Errorf("match pattern %q must not start or end with '/'", pattern)
	}
	for _, seg := range strings.Split(pattern, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("match pattern %q contains invalid segment %q", pattern, seg)
		}
	}
	if _, err := path.Match(pattern, "sample"); err != nil {
		return fmt.Errorf("invalid match pattern %q: %w", pattern, err)
	}
	return nil
}

// ValidateReleaseMatchPattern validates a path.Match pattern for GitHub Release asset filenames.
// Asset match patterns match filenames only and must not include '/'.
func ValidateReleaseMatchPattern(pattern string) error {
	if strings.ContainsRune(pattern, '/') {
		return fmt.Errorf("github_release match pattern %q must match filename only (no '/')", pattern)
	}
	return ValidateZIPMatchPattern(pattern)
}

// ValidateRPMInternalPath validates a relative POSIX path inside an RPM CPIO archive.
func ValidateRPMInternalPath(p string) error {
	if p == "" {
		return errors.New("internal_path must not be empty")
	}
	if hasControlChars(p) {
		return fmt.Errorf("internal_path %q must not contain control characters", p)
	}
	if strings.ContainsRune(p, '\\') {
		return fmt.Errorf("internal_path %q must not contain backslashes", p)
	}
	if strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") {
		return fmt.Errorf("internal_path %q must be a relative file path without leading or trailing '/'", p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("internal_path %q contains invalid segment %q", p, seg)
		}
	}
	return nil
}

// ValidateRPMToken validates an RPM package name or architecture field.
func ValidateRPMToken(field, val string) error {
	if val == "" {
		return fmt.Errorf("%s must not be empty", field)
	}
	if hasControlOrSpace(val) {
		return fmt.Errorf("%s %q must not contain whitespace or control characters", field, val)
	}
	if strings.ContainsAny(val, `/\?#`) || val == "." || val == ".." {
		return fmt.Errorf("%s %q contains invalid characters", field, val)
	}
	return nil
}

// ValidateGitHubSlug validates a GitHub owner, repository, or workflow identifier.
func ValidateGitHubSlug(field, val string) error {
	if val == "" {
		return fmt.Errorf("%s must not be empty", field)
	}
	if hasControlOrSpace(val) {
		return fmt.Errorf("%s %q must not contain whitespace or control characters", field, val)
	}
	if strings.ContainsAny(val, `/\?#`) || val == "." || val == ".." || strings.Contains(val, "..") {
		return fmt.Errorf("%s %q contains disallowed path characters", field, val)
	}
	return nil
}

// ExpandFilename expands {date} and {target} placeholders in tmpl and verifies
// that the result is a safe non-reserved filename.
func ExpandFilename(tmpl, dateStr, target string) (string, error) {
	if tmpl == "" {
		return "", errors.New("filename must not be empty")
	}
	var b strings.Builder
	b.Grow(len(tmpl) + 16)
	for i := 0; i < len(tmpl); i++ {
		switch tmpl[i] {
		case '{':
			end := strings.IndexByte(tmpl[i+1:], '}')
			if end < 0 {
				return "", fmt.Errorf("filename %q has unclosed '{'", tmpl)
			}
			key := tmpl[i+1 : i+1+end]
			switch key {
			case "date":
				b.WriteString(dateStr)
			case "target":
				b.WriteString(target)
			default:
				return "", fmt.Errorf("filename %q contains unknown placeholder {%s}", tmpl, key)
			}
			i = i + 1 + end
		case '}':
			return "", fmt.Errorf("filename %q has unmatched '}'", tmpl)
		default:
			b.WriteByte(tmpl[i])
		}
	}
	out := b.String()
	if err := ValidateSafeName(out); err != nil {
		return "", fmt.Errorf("expanded filename %q is invalid: %w", out, err)
	}
	if out == "SHA256SUMS" || out == "index.html" {
		return "", fmt.Errorf("expanded filename %q uses a reserved metadata filename", out)
	}
	return out, nil
}

// isSameOrSubpath reports whether child equals parent or is located inside parent.
func isSameOrSubpath(parent, child string) bool {
	rel, err := filepath.Rel(filepath.Clean(parent), filepath.Clean(child))
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func hasControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func hasControlOrSpace(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] <= 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}
