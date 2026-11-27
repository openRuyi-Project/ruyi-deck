package dailybuild

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"
	"time"
)

type githubReleaseCache struct {
	fetched bool
	release githubRelease
	assets  []githubReleaseAsset
	err     error
}

type githubRelease struct {
	ID         int64  `json:"id"`
	TagName    string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
}

type githubReleaseAsset struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	State     string `json:"state"`
	Size      int64  `json:"size"`
	UpdatedAt string `json:"updated_at"`
	Digest    string `json:"digest"`
}

// fetchGitHubReleaseArtifact resolves /releases/latest once per invocation,
// pins that release ID and its full paginated asset list, matches a unique
// uploaded asset, and downloads it with size and optional sha256 digest checks.
func (s *sourceFetcher) fetchGitHubReleaseArtifact(ctx context.Context, matchPattern, dstPath string) error {
	rel, assets, err := s.ensureGitHubRelease(ctx)
	if err != nil {
		return err
	}

	var matches []githubReleaseAsset
	for _, a := range assets {
		ok, matchErr := path.Match(matchPattern, a.Name)
		if matchErr != nil {
			return fmt.Errorf("invalid github_release match pattern %q: %w", matchPattern, matchErr)
		}
		if ok {
			matches = append(matches, a)
		}
	}
	if len(matches) == 0 {
		return fmt.Errorf("GitHub Release %s (id=%d) has no asset matching %q", rel.TagName, rel.ID, matchPattern)
	}
	if len(matches) > 1 {
		names := make([]string, len(matches))
		for i, m := range matches {
			names[i] = m.Name
		}
		return fmt.Errorf("ambiguous GitHub Release assets in %s (id=%d) matching %q: %s", rel.TagName, rel.ID, matchPattern, strings.Join(names, ", "))
	}

	asset := matches[0]
	if asset.ID <= 0 {
		return fmt.Errorf("GitHub Release asset %q has invalid ID %d", asset.Name, asset.ID)
	}
	if asset.State != "uploaded" {
		return fmt.Errorf("GitHub Release asset %q has state %q, want \"uploaded\"", asset.Name, asset.State)
	}
	if asset.Size <= 0 {
		return fmt.Errorf("GitHub Release asset %q has non-positive size %d", asset.Name, asset.Size)
	}

	expectedSHA256, err := parseOptionalSHA256Digest(asset.Digest)
	if err != nil {
		return fmt.Errorf("GitHub Release asset %q: %w", asset.Name, err)
	}

	gr := s.cfg.Sources.Dailybuild.GitHubRelease
	fmt.Fprintf(s.out, "Selected GitHub Release %s/%s tag=%s id=%d asset=%q\n",
		gr.Owner, gr.Repository, rel.TagName, rel.ID, asset.Name)

	var mtimePtr *time.Time
	if asset.UpdatedAt != "" {
		if parsed, parseErr := time.Parse(time.RFC3339Nano, asset.UpdatedAt); parseErr == nil && !parsed.IsZero() {
			mtimePtr = &parsed
		}
	}

	assetURL := fmt.Sprintf("%s/repos/%s/%s/releases/assets/%d",
		strings.TrimRight(s.githubAPIBaseURL, "/"),
		url.PathEscape(gr.Owner),
		url.PathEscape(gr.Repository),
		asset.ID,
	)
	headers := githubAPIHeaders(gr.Token, "application/octet-stream")
	_, err = downloadToFile(ctx, s.httpClient, downloadRequest{
		URL:            assetURL,
		Label:          fmt.Sprintf("GitHub Release asset %q (id=%d)", asset.Name, asset.ID),
		Headers:        headers,
		DestPath:       dstPath,
		FilePerm:       0o644,
		ExpectedSize:   asset.Size,
		ExpectedSHA256: expectedSHA256,
		OverrideMtime:  mtimePtr,
	})
	return err
}

func (s *sourceFetcher) ensureGitHubRelease(ctx context.Context) (githubRelease, []githubReleaseAsset, error) {
	if s.release.fetched {
		return s.release.release, s.release.assets, s.release.err
	}

	rel, assets, err := s.discoverGitHubRelease(ctx)
	if errors.Is(err, context.Canceled) || ctx.Err() != nil {
		return githubRelease{}, nil, ctx.Err()
	}
	s.release = githubReleaseCache{
		fetched: true,
		release: rel,
		assets:  assets,
		err:     err,
	}
	return rel, assets, err
}

func (s *sourceFetcher) discoverGitHubRelease(ctx context.Context) (githubRelease, []githubReleaseAsset, error) {
	gr := s.cfg.Sources.Dailybuild.GitHubRelease
	latestURL := fmt.Sprintf("%s/repos/%s/%s/releases/latest",
		strings.TrimRight(s.githubAPIBaseURL, "/"),
		url.PathEscape(gr.Owner),
		url.PathEscape(gr.Repository),
	)
	var rel githubRelease
	if err := s.getGitHubJSON(ctx, latestURL, gr.Token, "GitHub latest release", &rel); err != nil {
		return githubRelease{}, nil, err
	}
	if rel.ID <= 0 {
		return githubRelease{}, nil, errors.New("GitHub latest release response has invalid release ID")
	}
	if strings.TrimSpace(rel.TagName) == "" {
		return githubRelease{}, nil, errors.New("GitHub latest release response has empty tag_name")
	}
	if rel.Draft {
		return githubRelease{}, nil, fmt.Errorf("GitHub Release %s (id=%d) is a draft", rel.TagName, rel.ID)
	}
	if rel.Prerelease {
		return githubRelease{}, nil, fmt.Errorf("GitHub Release %s (id=%d) is a prerelease", rel.TagName, rel.ID)
	}

	var assets []githubReleaseAsset
	for page := 1; ; page++ {
		if page > githubMaxPages {
			return githubRelease{}, nil, fmt.Errorf("GitHub Release assets pagination exceeded maximum of %d pages", githubMaxPages)
		}
		assetsURL := fmt.Sprintf("%s/repos/%s/%s/releases/%d/assets?per_page=%d&page=%d",
			strings.TrimRight(s.githubAPIBaseURL, "/"),
			url.PathEscape(gr.Owner),
			url.PathEscape(gr.Repository),
			rel.ID,
			githubPerPage,
			page,
		)
		var pageAssets []githubReleaseAsset
		if err := s.getGitHubJSON(ctx, assetsURL, gr.Token, "GitHub Release assets", &pageAssets); err != nil {
			return githubRelease{}, nil, err
		}
		assets = append(assets, pageAssets...)
		if len(pageAssets) < githubPerPage {
			break
		}
	}

	return rel, assets, nil
}

func parseOptionalSHA256Digest(digest string) (string, error) {
	if digest == "" {
		return "", nil
	}
	const prefix = "sha256:"
	if !strings.HasPrefix(digest, prefix) {
		return "", fmt.Errorf("unsupported digest format %q (only sha256:<hex> is accepted)", digest)
	}
	hexPart := digest[len(prefix):]
	if len(hexPart) != 64 {
		return "", fmt.Errorf("invalid sha256 digest length %d", len(hexPart))
	}
	if _, err := hex.DecodeString(hexPart); err != nil {
		return "", fmt.Errorf("invalid sha256 digest hex: %w", err)
	}
	return strings.ToLower(hexPart), nil
}
