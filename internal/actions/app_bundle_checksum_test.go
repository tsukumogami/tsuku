package actions

import (
	"strings"
	"testing"
)

const testSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestAppBundleAction_Preflight_ChecksumAsset(t *testing.T) {
	t.Parallel()
	action := &AppBundleAction{}
	const zipURL = "https://github.com/o/r/releases/download/v{version}/app-{version}-macos-{arch}.zip"

	tests := []struct {
		name       string
		params     map[string]interface{}
		wantErrSub []string // each must appear in some error; empty means no errors
	}{
		{
			name: "checksum_asset alone passes",
			params: map[string]interface{}{
				"url":            zipURL,
				"checksum_asset": "checksums.txt",
				"app_name":       "App.app",
			},
		},
		{
			name: "checksum alone passes",
			params: map[string]interface{}{
				"url":      zipURL,
				"checksum": testSHA,
				"app_name": "App.app",
			},
		},
		{
			name: "neither is an error",
			params: map[string]interface{}{
				"url":      zipURL,
				"app_name": "App.app",
			},
			wantErrSub: []string{"'checksum' or 'checksum_asset'"},
		},
		{
			name: "both is an error naming both fields",
			params: map[string]interface{}{
				"url":            zipURL,
				"checksum":       testSHA,
				"checksum_asset": "checksums.txt",
				"app_name":       "App.app",
			},
			wantErrSub: []string{"checksum and checksum_asset are mutually exclusive on a single step; use one"},
		},
		{
			name: "non-https url with checksum_asset",
			params: map[string]interface{}{
				"url":            "http://example.com/app.zip",
				"checksum_asset": "checksums.txt",
				"app_name":       "App.app",
			},
			wantErrSub: []string{"https://"},
		},
		{
			name: "templated url that is not https",
			params: map[string]interface{}{
				"url":            "{version.url}",
				"checksum_asset": "checksums.txt",
				"app_name":       "App.app",
			},
			wantErrSub: []string{"https://"},
		},
		{
			name: "asset containing a slash",
			params: map[string]interface{}{
				"url":            zipURL,
				"checksum_asset": "../v0.0.1/checksums.txt",
				"app_name":       "App.app",
			},
			wantErrSub: []string{"may not contain '/'"},
		},
		{
			name: "asset that is a parent reference",
			params: map[string]interface{}{
				"url":            zipURL,
				"checksum_asset": "..",
				"app_name":       "App.app",
			},
			wantErrSub: []string{"must be a file name"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := action.Preflight(tt.params)
			if len(tt.wantErrSub) == 0 {
				if len(result.Errors) != 0 {
					t.Fatalf("Preflight() errors = %v, want none", result.Errors)
				}
				return
			}
			all := strings.Join(result.Errors, "\n")
			for _, sub := range tt.wantErrSub {
				if !strings.Contains(all, sub) {
					t.Errorf("Preflight() errors = %v, want one containing %q", result.Errors, sub)
				}
			}
		})
	}
}

func TestAppBundleChecksumAssetURL(t *testing.T) {
	t.Parallel()
	got, name, err := AppBundleChecksumAssetURL(
		"https://github.com/o/r/releases/download/v1.2.3/app-1.2.3-macos-arm64.zip", "checksums.txt")
	if err != nil {
		t.Fatalf("AppBundleChecksumAssetURL() error = %v", err)
	}
	if want := "https://github.com/o/r/releases/download/v1.2.3/checksums.txt"; got != want {
		t.Errorf("checksum URL = %q, want %q", got, want)
	}
	if want := "app-1.2.3-macos-arm64.zip"; name != want {
		t.Errorf("file name = %q, want %q", name, want)
	}
}

func TestAppBundleChecksumAssetURL_Rejects(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, url, asset string
	}{
		{"http url", "http://example.com/v1/app.zip", "checksums.txt"},
		{"asset with slash", "https://example.com/v1/app.zip", "other/checksums.txt"},
		{"asset with backslash", "https://example.com/v1/app.zip", `..\checksums.txt`},
		{"url without file", "https://example.com/v1/", "checksums.txt"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, _, err := AppBundleChecksumAssetURL(tt.url, tt.asset); err == nil {
				t.Errorf("AppBundleChecksumAssetURL(%q, %q) error = nil, want error", tt.url, tt.asset)
			}
		})
	}
}

func TestAppBundleChecksumAssetURL_DropsQuery(t *testing.T) {
	t.Parallel()
	got, name, err := AppBundleChecksumAssetURL("https://example.com/d/v1/app.zip?x=1#f", "SHA256SUMS")
	if err != nil {
		t.Fatalf("error = %v", err)
	}
	if got != "https://example.com/d/v1/SHA256SUMS" || name != "app.zip" {
		t.Errorf("got (%q, %q)", got, name)
	}
}

func TestParseChecksumAssetLine(t *testing.T) {
	t.Parallel()
	other := strings.Repeat("f", 64)
	upper := strings.ToUpper(testSHA)

	tests := []struct {
		name    string
		data    string
		file    string
		want    string
		wantErr string
	}{
		{
			name: "text mode line",
			data: other + "  bunki-1.0.0-linux-x64.tar.gz\n" + testSHA + "  bunki-1.0.0-macos-arm64.zip\n",
			file: "bunki-1.0.0-macos-arm64.zip",
			want: testSHA,
		},
		{
			name: "binary mode line",
			data: testSHA + " *app.zip\n",
			file: "app.zip",
			want: testSHA,
		},
		{
			name: "upper-case hex is normalized",
			data: upper + "  app.zip\n",
			file: "app.zip",
			want: testSHA,
		},
		{
			name:    "suffix match is not a match",
			data:    other + "  my-app.zip\n",
			file:    "app.zip",
			wantErr: `no line for "app.zip"`,
		},
		{
			name:    "no line for the file",
			data:    other + "  other.zip\n",
			file:    "app.zip",
			wantErr: `no line for "app.zip"`,
		},
		{
			name:    "short hex",
			data:    "abc123  app.zip\n",
			file:    "app.zip",
			wantErr: "not a 64-character hex SHA-256",
		},
		{
			name:    "non-hex characters",
			data:    strings.Repeat("g", 64) + "  app.zip\n",
			file:    "app.zip",
			wantErr: "not a 64-character hex SHA-256",
		},
		{
			name:    "empty file",
			data:    "",
			file:    "app.zip",
			wantErr: `no line for "app.zip"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseChecksumAssetLine([]byte(tt.data), tt.file)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ParseChecksumAssetLine() error = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseChecksumAssetLine() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("ParseChecksumAssetLine() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAppBundleAction_Execute_UnresolvedChecksumAsset(t *testing.T) {
	t.Parallel()
	ctx := &ExecutionContext{OS: "darwin", AppsDir: t.TempDir(), WorkDir: t.TempDir()}
	err := (&AppBundleAction{}).Execute(ctx, map[string]interface{}{
		"url":            "https://example.com/app.zip",
		"checksum_asset": "checksums.txt",
		"app_name":       "App.app",
	})
	if err == nil || !strings.Contains(err.Error(), "checksum_asset was not resolved") {
		t.Fatalf("Execute() error = %v, want unresolved checksum_asset error", err)
	}
}
