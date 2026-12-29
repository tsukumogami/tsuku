package version

import (
	"context"
	"testing"
)

// TestResolveLatest_TagFallbackSkipsPreviews covers repositories GitHub has no
// "latest release" for, where the version comes from the tags. aws/aws-cli is
// the real case: its only releases are prereleases, and it tagged
// 2.45.0-credsd-preview, which has no download, while 2.44.9 was current.
func TestResolveLatest_TagFallbackSkipsPreviews(t *testing.T) {
	tests := []struct {
		name string
		tags []string
		want string
	}{
		{"preview above the newest release", []string{"2.45.0-credsd-preview", "2.44.9", "2.44.8", "2.44.0-credsd-preview"}, "2.44.9"},
		{"any letter case", []string{"v3.0.0-Preview.1", "v2.9.0"}, "2.9.0"},
		{"nothing but previews", []string{"1.0.0-preview.1", "1.1.0-preview.1"}, "1.1.0-preview.1"},
		{"other hyphenated tags count as before", []string{"1.2.0-3", "1.1.0"}, "1.2.0-3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := &releaseStub{
				tags:     [][]string{tt.tags},
				releases: [][]stubRelease{{{tag: tt.tags[0], prerelease: true}}},
			}
			info, err := NewGitHubProvider(stub.resolver(t), "owner/repo", nil).ResolveLatest(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if info.Version != tt.want {
				t.Errorf("version = %q, want %q", info.Version, tt.want)
			}
		})
	}
}
