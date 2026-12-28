package telemetry

import (
	"encoding/json"
	"strings"
	"testing"
)

// installCounterpart maps each field llm_generation_started may send to the
// install field that says the same. A field without an entry says more about
// the user's action than an install does, and must not be sent.
var installCounterpart = map[string]string{
	"action":         "action",
	"tool_name":      "recipe",
	"os":             "os",
	"arch":           "arch",
	"tsuku_version":  "tsuku_version",
	"schema_version": "schema_version",
}

func eventFields(t *testing.T, event any) map[string]any {
	t.Helper()
	data, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("Marshal error: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatalf("Unmarshal error: %v", err)
	}
	return fields
}

func TestGenerationStartedSendsNoMoreThanInstall(t *testing.T) {
	install := eventFields(t, NewInstallEvent("repo", "", "1.0.0", false))
	started := eventFields(t, NewLLMGenerationStartedEvent("owner/repo"))

	for field, value := range started {
		counterpart, ok := installCounterpart[field]
		if !ok {
			t.Errorf("llm_generation_started sends %q, which install has no counterpart for", field)
			continue
		}
		want, ok := install[counterpart]
		if !ok {
			t.Errorf("%q: install doesn't send %q", field, counterpart)
			continue
		}
		// The two events may differ in their action and schema version only.
		if field != "action" && field != "schema_version" && value != want {
			t.Errorf("%s = %v, but install sends %s = %v", field, value, counterpart, want)
		}
	}
}

func TestEventToolName(t *testing.T) {
	tests := map[string]string{
		"serve":                 "serve",
		"llama.cpp":             "llama.cpp",
		"hdrhistogram_c":        "hdrhistogram_c",
		"owner/repo":            "repo",
		strings.Repeat("a", 64): strings.Repeat("a", 64),
		"":                      "",

		"owner/":                               removed,
		"/repo":                                removed,
		"github.com/owner":                     removed,
		"owner/repo/":                          removed,
		"owner/repo/part":                      removed,
		"owner/repo:recipe":                    removed,
		"owner/repo@1.2.3":                     removed,
		"openssl@3":                            removed,
		"@scope/package":                       removed,
		"github:owner/repo":                    removed,
		"https://github.com/owner/repo":        removed,
		"https://github.com/owner/repo/?a=b#c": removed,
		"owner/a%20b":                          removed,
		"two words":                            removed,
		"serve\n":                              removed,
		strings.Repeat("a", 65):                removed,
		"owner/" + strings.Repeat("a", 65):     removed,
	}
	for name, want := range tests {
		if got := eventToolName(name); got != want {
			t.Errorf("eventToolName(%q) = %q, want %q", name, got, want)
		}
	}
}

// The longer spellings the backend's tests cover, in every field that a person
// types.
func TestEventsKeepNoPartOfLongerSpellings(t *testing.T) {
	for _, spelling := range []string{
		"https://github.com/owner/repo/",
		"https://github.com/owner/repo?a=b/c#d",
		"https://user:word@github.com",
		"https://user:word@github.com/owner/repo",
		"https://user:word@github.com:443/owner/repo@1.2.3",
		"https://user:w/rd@github.com/owner/repo",
		"https://user:w%2Frd@github.com/owner/repo",
		"https:/user:word@github.com/owner/repo",
		"//user:word@github.com/owner/repo",
		"user:word@github.com/owner/repo",
		"user@github.com",
		"@user@github.com",
		">=user@github.com",
		"user:word",
		"git@github.com:owner/repo",
		"ssh://git@github.com/owner/repo",
	} {
		for field, got := range map[string]string{
			"llm_generation_started tool_name":   NewLLMGenerationStartedEvent(spelling).ToolName,
			"llm_generation_completed tool_name": NewLLMGenerationCompletedEvent("claude", spelling, true, 1, 1).ToolName,
			"binary_name_repair tool_name":       NewBinaryNameRepairEvent(spelling, "npm", true).ToolName,
			"verify_self_repair tool_name":       NewVerifySelfRepairEvent(spelling, "fallback_help", true).ToolName,
		} {
			if got != removed {
				t.Errorf("%s: %q is sent as %q, want %q", field, spelling, got, removed)
			}
		}

		// Events whose names and versions are all this spelling.
		for _, event := range []any{
			NewInstallEvent(spelling, spelling, spelling, false),
			NewUpdateEvent(spelling, spelling, spelling),
			NewRemoveEvent(spelling, spelling),
			NewUpdateOutcomeSuccessEvent(spelling, spelling, spelling, "manual"),
			NewUpdateOutcomeFailureEvent(spelling, spelling, ErrorTypeUnknown, "manual"),
			NewUpdateOutcomeRollbackEvent(spelling, spelling, spelling, "manual"),
			NewLibraryInstallOutcomeSuccessEvent(spelling, spelling, "manual"),
			NewLibraryInstallOutcomeFailureEvent(spelling, spelling, ErrorTypeUnknown, "manual"),
			NewLibraryRemoveOutcomeSuccessEvent(spelling, spelling, "manual"),
			NewLibraryRemoveOutcomeFailureEvent(spelling, spelling, ErrorTypeUnknown, "manual"),
		} {
			fields := eventFields(t, event)
			for _, field := range []string{
				"recipe", "library", "version", "version_constraint",
				"version_previous", "version_resolved", "version_target",
			} {
				if value, ok := fields[field]; ok && value != "" && value != removed {
					t.Errorf("%T: %q is sent as %q in %s, want %q", event, spelling, value, field, removed)
				}
			}
		}
	}
}

func TestInstallEventVersionConstraint(t *testing.T) {
	for _, constraint := range []string{"", "3", "20.x", "@LTS", ">=1.0", "^1.2", "1.2.3+4", "v2.0.0-rc.1"} {
		if got := NewInstallEvent("serve", constraint, "1.0.0", false).VersionConstraint; got != constraint {
			t.Errorf("constraint %q is sent as %q", constraint, got)
		}
	}
	for _, constraint := range []string{"owner/repo", "a@b", "1:2", "1%2E0", "1 2", "1+2+3", strings.Repeat("1", 65)} {
		if got := NewInstallEvent("serve", constraint, "1.0.0", false).VersionConstraint; got != removed {
			t.Errorf("constraint %q is sent as %q, want %q", constraint, got, removed)
		}
	}
}

func TestRecipeCreationEventsSendTheShortName(t *testing.T) {
	names := map[string]string{
		"llm_generation_completed": NewLLMGenerationCompletedEvent("claude", "owner/repo", true, 1, 1).ToolName,
		"binary_name_repair":       NewBinaryNameRepairEvent("owner/repo", "npm", true).ToolName,
		"verify_self_repair":       NewVerifySelfRepairEvent("owner/repo", "fallback_help", true).ToolName,
	}
	for action, name := range names {
		if name != "repo" {
			t.Errorf("%s: tool name = %q, want %q", action, name, "repo")
		}
	}
}
