package builders

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/telemetry"
)

// generationEventKeys are the only fields llm_generation_started may carry.
// Each has a counterpart in the install event; see
// TestGenerationStartedSendsNoMoreThanInstall in internal/telemetry.
var generationEventKeys = []string{"action", "arch", "os", "schema_version", "tool_name", "tsuku_version"}

// captureEvents returns a telemetry client and the raw events it sends.
func captureEvents(t *testing.T) (*telemetry.Client, <-chan string) {
	t.Helper()
	events := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		events <- string(body)
	}))
	t.Cleanup(server.Close)
	return telemetry.NewClientWithOptions(server.URL, 5*time.Second, false, false), events
}

// checkGenerationEvent fails when the event has a field beyond
// generationEventKeys, or contains one of the forbidden texts anywhere.
func checkGenerationEvent(t *testing.T, events <-chan string, wantTool string, forbidden ...string) {
	t.Helper()
	var raw string
	select {
	case raw = <-events:
	case <-time.After(5 * time.Second):
		t.Fatal("no event arrived")
	}

	var event map[string]any
	if err := json.Unmarshal([]byte(raw), &event); err != nil {
		t.Fatalf("event is not JSON: %v", err)
	}
	if event["action"] != "llm_generation_started" {
		t.Fatalf("action = %v, want llm_generation_started", event["action"])
	}
	if event["tool_name"] != wantTool {
		t.Errorf("tool_name = %v, want %q", event["tool_name"], wantTool)
	}
	var keys []string
	for key := range event {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, generationEventKeys) {
		t.Errorf("event fields = %v, want %v", keys, generationEventKeys)
	}
	for _, text := range forbidden {
		if strings.Contains(raw, text) {
			t.Errorf("event contains %q: %s", text, raw)
		}
	}
}

func TestGenerationEvent_GitHubSource(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/owner/repo/releases":
			_ = json.NewEncoder(w).Encode([]githubRelease{{
				TagName: "v1.0.0",
				Assets:  []githubAsset{{Name: "repo_linux_amd64.tar.gz"}},
			}})
		case "/repos/owner/repo":
			_ = json.NewEncoder(w).Encode(githubRepo{Description: "a tool"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	for _, tt := range []struct{ name, tool, want string }{
		{"short name", "mytool", "mytool"},
		{"repository as the name", "owner/repo", "repo"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client, events := captureEvents(t)
			b := NewGitHubReleaseBuilder(
				WithFactory(createMockFactory(&mockProvider{name: "mockprovider"})),
				WithGitHubBaseURL(server.URL),
				WithTelemetryClient(client),
			)
			session, err := b.NewSession(context.Background(), BuildRequest{Package: tt.tool, SourceArg: "owner/repo"}, nil)
			if err != nil {
				t.Fatalf("NewSession error: %v", err)
			}
			defer func() { _ = session.Close() }()

			checkGenerationEvent(t, events, tt.want, "owner/repo", "owner", "mockprovider")
		})
	}
}

func TestGenerationEvent_HomebrewSource(t *testing.T) {
	client, events := captureEvents(t)
	session := &HomebrewSession{
		builder: NewHomebrewBuilder(WithHomebrewTelemetryClient(client)),
		req:     BuildRequest{Package: "mytool", SourceArg: "someformula"},
		factory: createMockFactory(&mockProvider{name: "mockprovider"}),
		formula: "someformula",
	}
	if err := session.ensureLLMProvider(context.Background()); err != nil {
		t.Fatalf("ensureLLMProvider error: %v", err)
	}

	checkGenerationEvent(t, events, "mytool", "homebrew", "someformula", "mockprovider")
}
