package version

import (
	"context"
	"strings"
	"testing"
)

// unreadableReleases is a repository whose v2.0.0 is tagged but not
// installable: its release is a draft. /releases answers 503, so nothing says
// that v2.0.0 has to be left out.
func unreadableReleases() *releaseStub {
	return &releaseStub{
		tags:             [][]string{{"v2.0.0", "v1.9.0"}},
		releases:         [][]stubRelease{{{tag: "v2.0.0", draft: true}, {tag: "v1.9.0", assets: 1}}},
		releasesFailFrom: 1,
	}
}

// When the list of releases can't be read, a lookup that needs it stops with
// GitHub's status. The tags don't say which versions can be installed, so
// they're no replacement for it.
func TestGitHubProvider_UnreadableReleases(t *testing.T) {
	latest := func(p *GitHubProvider) (string, error) {
		info, err := p.ResolveLatest(context.Background())
		if err != nil {
			return "", err
		}
		return info.Version, nil
	}
	pin := func(requested string) func(*GitHubProvider) (string, error) {
		return func(p *GitHubProvider) (string, error) {
			info, err := ResolveWithinBoundary(context.Background(), p, requested)
			if err != nil {
				return "", err
			}
			return info.Version, nil
		}
	}

	// Nothing on the first page is in the range, so the second one is needed.
	secondPage := &releaseStub{
		tags: [][]string{{"v3.0.0", "v2.0.0"}},
		releases: [][]stubRelease{
			{{tag: "v3.0.0", assets: 1}},
			{{tag: "v2.0.0", draft: true}},
		},
		releasesFailFrom: 2,
	}
	withoutFiles := &releaseStub{
		releases:         [][]stubRelease{{{tag: "v2.0.0"}, {tag: "v1.9.0", assets: 1}}},
		latest:           "v2.0.0",
		releasesFailFrom: 1,
	}

	tests := []struct {
		name   string
		stub   *releaseStub
		prefix string
		lookup func(*GitHubProvider) (string, error)
	}{
		{"version list", unreadableReleases(), "", func(p *GitHubProvider) (string, error) {
			versions, err := p.ListVersions(context.Background())
			return strings.Join(versions, " "), err
		}},
		{"latest with a tag prefix", unreadableReleases(), "v", latest},
		{"range pin", unreadableReleases(), "", pin("2")},
		{"range pin with a tag prefix", unreadableReleases(), "v", pin("2")},
		{"range pin, second page unreadable", secondPage, "v", pin("2")},
		{"latest release without files", withoutFiles, "", latest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := NewGitHubProviderWithPrefix(tt.stub.resolver(t), "owner/repo", tt.prefix, nil)

			got, err := tt.lookup(p)
			if err == nil {
				t.Fatalf("the list of releases can't be read, but the lookup returned %q", got)
			}
			if !strings.Contains(err.Error(), "503") {
				t.Errorf("error doesn't name the status 503: %v", err)
			}
			if n := tt.stub.count("tags"); n != 0 {
				t.Errorf("tag listing requests = %d, want 0", n)
			}
		})
	}
}

// An exact version names its own tag, so it doesn't need the list of releases.
func TestGitHubProvider_ExactPinWithUnreadableReleases(t *testing.T) {
	for name, prefix := range map[string]string{"no tag prefix": "", "tag prefix": "v"} {
		t.Run(name, func(t *testing.T) {
			p := NewGitHubProviderWithPrefix(unreadableReleases().resolver(t), "owner/repo", prefix, nil)

			info, err := ResolveWithinBoundary(context.Background(), p, "1.9.0")
			if err != nil {
				t.Fatalf("ResolveWithinBoundary(1.9.0): %v", err)
			}
			if info.Tag != "v1.9.0" {
				t.Errorf("got tag %s, want v1.9.0", info.Tag)
			}
		})
	}
}
