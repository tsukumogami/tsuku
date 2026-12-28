package version

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Only GitHub's status says that a repository has no releases. A repository
// whose name contains "404" must not get its version from the tags when the
// request fails for another reason.
func TestResolveGitHub_RepoNameContains404(t *testing.T) {
	for _, tt := range []struct {
		name    string
		status  int
		want    string
		wantErr string
	}{
		{name: "not found", status: http.StatusNotFound, want: "2.0.0"},
		{name: "unavailable", status: http.StatusServiceUnavailable, wantErr: "releases/latest: 503"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/tags") {
					_, _ = w.Write([]byte(`[{"name":"v2.0.0"}]`))
					return
				}
				http.Error(w, "{}", tt.status)
			}))
			defer srv.Close()
			resolver := New(WithGitHubBaseURL(srv.URL+"/", srv.URL+"/"))

			info, err := resolver.ResolveGitHub(context.Background(), "owner/http404")
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("got version %s, want an error", info.Version)
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("error = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if info.Version != tt.want {
				t.Errorf("version = %s, want %s", info.Version, tt.want)
			}
		})
	}
}
