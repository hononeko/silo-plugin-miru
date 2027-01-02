package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/manifest"
)

const (
	testRepoURL        = "https://github.com/hononeko/silo-plugin-miru"
	testReleaseBaseURL = "https://github.com/hononeko/silo-plugin-miru/releases/download/v0.1.0"
	testLinuxAMD64SHA  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testLinuxARM64SHA  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	testDarwinARM64SHA = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
)

func loadRepoManifest(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "silo-plugin-miru", "manifest.json"))
	if err != nil {
		t.Fatalf("read repo manifest.json: %v", err)
	}
	return data
}

func sampleChecksums() string {
	return strings.Join([]string{
		testLinuxAMD64SHA + "  plugin-linux-amd64",
		strings.ToUpper(testLinuxARM64SHA) + " *./plugin-linux-arm64",
		testDarwinARM64SHA + "  plugin-darwin-arm64",
	}, "\n") + "\n"
}

func defaultTestOptions() Options {
	return Options{
		Version:        "0.1.0",
		RepoURL:        testRepoURL,
		ReleaseBaseURL: testReleaseBaseURL,
		ChecksumsAsset: defaultChecksumsAsset,
		BundleAsset:    defaultBundleAsset,
	}
}

func TestGenerateJSON_RepoManifestParityAndRoundTrip(t *testing.T) {
	manifestBytes := loadRepoManifest(t)
	opts := defaultTestOptions()
	opts.RepoURL = testRepoURL + ".git/"
	opts.ReleaseBaseURL = testReleaseBaseURL + "/"
	opts.SourceCommit = strings.Repeat("d", 64)

	raw, err := GenerateJSON(manifestBytes, sampleChecksums(), opts)
	if err != nil {
		t.Fatalf("GenerateJSON failed: %v", err)
	}

	// Verify exact top-level JSON keys match Silo's RepositoryIndex contract.
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatalf("unmarshal top-level JSON: %v", err)
	}
	if len(top) != 1 || top["plugins"] == nil {
		t.Fatalf("unexpected top-level keys: %v", top)
	}

	// Unmarshal with standard encoding/json just as silo-server's CatalogService does.
	var decoded RepositoryIndex
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("encoding/json.Unmarshal into RepositoryIndex failed: %v", err)
	}
	if len(decoded.Plugins) != 1 {
		t.Fatalf("len(decoded.Plugins) = %d, want 1", len(decoded.Plugins))
	}

	pkg := decoded.Plugins[0]
	if pkg.RepoURL != testRepoURL {
		t.Fatalf("repo_url = %q, want %q", pkg.RepoURL, testRepoURL)
	}
	if pkg.ChecksumsURL != testReleaseBaseURL+"/checksums.txt" {
		t.Fatalf("checksums_url = %q, want %q", pkg.ChecksumsURL, testReleaseBaseURL+"/checksums.txt")
	}
	if pkg.BundleURL != testReleaseBaseURL+"/plugin.sigstore.json" {
		t.Fatalf("bundle_url = %q, want %q", pkg.BundleURL, testReleaseBaseURL+"/plugin.sigstore.json")
	}
	if pkg.Tag != "v0.1.0" {
		t.Fatalf("tag = %q, want v0.1.0", pkg.Tag)
	}
	if pkg.SourceCommit != strings.Repeat("d", 64) {
		t.Fatalf("source_commit = %q, want 64-char sha256", pkg.SourceCommit)
	}

	if pkg.Manifest == nil {
		t.Fatalf("manifest is nil")
	}
	if err := manifest.Validate(pkg.Manifest); err != nil {
		t.Fatalf("round-tripped manifest.Validate failed: %v", err)
	}
	if err := manifest.ValidateCatalogPresentation(pkg.Manifest, testRepoURL); err != nil {
		t.Fatalf("round-tripped manifest.ValidateCatalogPresentation failed: %v", err)
	}
	if problems := manifest.SubscriptionProblems(pkg.Manifest); len(problems) > 0 {
		t.Fatalf("round-tripped manifest.SubscriptionProblems = %v", problems)
	}
	if pkg.Manifest.GetPluginId() != "hononeko.miru" {
		t.Fatalf("plugin_id = %q, want hononeko.miru", pkg.Manifest.GetPluginId())
	}
	if pkg.Manifest.GetVersion() != "0.1.0" {
		t.Fatalf("manifest.version = %q, want 0.1.0", pkg.Manifest.GetVersion())
	}
	if pkg.Manifest.GetChecksum() != "" {
		t.Fatalf("manifest.checksum = %q, want empty in catalog entry", pkg.Manifest.GetChecksum())
	}
	if !manifest.SupportsConfigurationCheck(pkg.Manifest) {
		t.Fatalf("expected metadata.configuration_check=true to round-trip")
	}
	// Verify protobuf enum field (AdminFormControl) round-tripped cleanly through encoding/json.
	fields := pkg.Manifest.GetGlobalConfigSchema()[0].GetAdminForm().GetFields()
	if len(fields) == 0 || fields[0].GetControl() != pluginv1.AdminFormControl_ADMIN_FORM_CONTROL_SWITCH {
		t.Fatalf("global_config_schema[0].admin_form.fields[0].control = %v, want SWITCH", fields[0].GetControl())
	}

	wantBinaries := map[string]PlatformBinary{
		"linux/amd64":  {URL: testReleaseBaseURL + "/plugin-linux-amd64", Checksum: testLinuxAMD64SHA},
		"linux/arm64":  {URL: testReleaseBaseURL + "/plugin-linux-arm64", Checksum: testLinuxARM64SHA},
		"darwin/arm64": {URL: testReleaseBaseURL + "/plugin-darwin-arm64", Checksum: testDarwinARM64SHA},
	}
	if len(pkg.Binaries) != len(wantBinaries) {
		t.Fatalf("len(binaries) = %d, want %d", len(pkg.Binaries), len(wantBinaries))
	}
	for platform, want := range wantBinaries {
		got, ok := pkg.Binaries[platform]
		if !ok {
			t.Fatalf("missing platform %s in binaries", platform)
		}
		if got != want {
			t.Fatalf("binaries[%s] = %+v, want %+v", platform, got, want)
		}
	}
}

func TestGenerateJSON_DeterministicOutput(t *testing.T) {
	manifestBytes := loadRepoManifest(t)
	checksums := sampleChecksums()
	opts := defaultTestOptions()

	first, err := GenerateJSON(manifestBytes, checksums, opts)
	if err != nil {
		t.Fatalf("initial GenerateJSON failed: %v", err)
	}
	for i := 0; i < 20; i++ {
		got, err := GenerateJSON(manifestBytes, checksums, opts)
		if err != nil {
			t.Fatalf("iteration %d GenerateJSON failed: %v", i, err)
		}
		if !bytes.Equal(first, got) {
			t.Fatalf("iteration %d output differed from first run", i)
		}
	}
	// Verify lexicographical ordering of binary platform keys.
	idxDarwin := bytes.Index(first, []byte(`"darwin/arm64"`))
	idxLinuxAMD := bytes.Index(first, []byte(`"linux/amd64"`))
	idxLinuxARM := bytes.Index(first, []byte(`"linux/arm64"`))
	if idxDarwin <= 0 || idxDarwin >= idxLinuxAMD || idxLinuxAMD >= idxLinuxARM {
		t.Fatalf("expected deterministic sorted platform keys: darwin=%d linux/amd64=%d linux/arm64=%d",
			idxDarwin, idxLinuxAMD, idxLinuxARM)
	}
}

func TestBuildIndex_MissingPlatformChecksumRejected(t *testing.T) {
	manifestBytes := loadRepoManifest(t)
	incomplete := strings.Join([]string{
		testLinuxAMD64SHA + "  plugin-linux-amd64",
		testLinuxARM64SHA + "  plugin-linux-arm64",
	}, "\n") + "\n"

	_, err := BuildIndex(manifestBytes, incomplete, defaultTestOptions())
	if err == nil {
		t.Fatalf("expected error when darwin/arm64 checksum is missing")
	}
	if !strings.Contains(err.Error(), "plugin-darwin-arm64") {
		t.Fatalf("error = %q, want mention of plugin-darwin-arm64", err.Error())
	}
}

func TestBuildIndex_InvalidSemverRejected(t *testing.T) {
	manifestBytes := loadRepoManifest(t)
	checksums := sampleChecksums()

	invalid := []string{
		"",
		"v0.1.0",
		"0.1",
		"01.2.3",
		"1.02.3",
		"1.2.3+build.1",
		"1.2.3-01",
		"1.2.3-",
		"../evil",
		strings.Repeat("1", 129) + ".0.0",
	}
	for _, ver := range invalid {
		opts := defaultTestOptions()
		opts.Version = ver
		if _, err := BuildIndex(manifestBytes, checksums, opts); err == nil {
			t.Errorf("version %q accepted, want error", ver)
		}
	}

	valid := []string{"0.1.0", "1.2.3", "2.0.0-rc.1", "0.10.0-alpha.1.beta-2"}
	for _, ver := range valid {
		opts := defaultTestOptions()
		opts.Version = ver
		idx, err := BuildIndex(manifestBytes, checksums, opts)
		if err != nil {
			t.Errorf("valid version %q rejected: %v", ver, err)
			continue
		}
		if idx.Plugins[0].Manifest.GetVersion() != ver || idx.Plugins[0].Tag != "v"+ver {
			t.Errorf("version %q produced version=%q tag=%q", ver, idx.Plugins[0].Manifest.GetVersion(), idx.Plugins[0].Tag)
		}
	}
}

func TestBuildIndex_InvalidChecksumsRejected(t *testing.T) {
	manifestBytes := loadRepoManifest(t)
	opts := defaultTestOptions()

	cases := []struct {
		name     string
		contents string
	}{
		{name: "empty", contents: "   \n\n"},
		{name: "short line", contents: "abcd  plugin-linux-amd64\n"},
		{name: "bad separator", contents: testLinuxAMD64SHA + "Xplugin-linux-amd64\n"},
		{name: "non-hex", contents: strings.Repeat("z", 64) + "  plugin-linux-amd64\n"},
		{name: "missing filename", contents: testLinuxAMD64SHA + "   \n"},
		{name: "duplicate filename", contents: testLinuxAMD64SHA + "  plugin-linux-amd64\n" + testLinuxARM64SHA + "  plugin-linux-amd64\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := BuildIndex(manifestBytes, tc.contents, opts); err == nil {
				t.Fatalf("case %q accepted, want error", tc.name)
			}
		})
	}
}

func TestBuildIndex_URLAndOptionValidation(t *testing.T) {
	manifestBytes := loadRepoManifest(t)
	checksums := sampleChecksums()

	cases := []struct {
		name   string
		mutate func(*Options)
	}{
		{name: "empty repo url", mutate: func(o *Options) { o.RepoURL = "" }},
		{name: "ftp repo url", mutate: func(o *Options) { o.RepoURL = "ftp://example.com/repo" }},
		{name: "repo url userinfo", mutate: func(o *Options) { o.RepoURL = "https://user:pass@github.com/a/b" }},
		{name: "repo url query", mutate: func(o *Options) { o.RepoURL = "https://github.com/a/b?x=1" }},
		{name: "empty release url", mutate: func(o *Options) { o.ReleaseBaseURL = "" }},
		{name: "release url fragment", mutate: func(o *Options) { o.ReleaseBaseURL = testReleaseBaseURL + "#frag" }},
		{name: "bad source commit", mutate: func(o *Options) { o.SourceCommit = "not-a-sha" }},
		{name: "empty checksums asset", mutate: func(o *Options) { o.ChecksumsAsset = "" }},
		{name: "path in checksums asset", mutate: func(o *Options) { o.ChecksumsAsset = "../checksums.txt" }},
		{name: "path in bundle asset", mutate: func(o *Options) { o.BundleAsset = "sub/plugin.sigstore.json" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := defaultTestOptions()
			tc.mutate(&opts)
			if _, err := BuildIndex(manifestBytes, checksums, opts); err == nil {
				t.Fatalf("case %q accepted, want error", tc.name)
			}
		})
	}

	// Empty bundle asset is allowed and omits bundle_url.
	opts := defaultTestOptions()
	opts.BundleAsset = ""
	idx, err := BuildIndex(manifestBytes, checksums, opts)
	if err != nil {
		t.Fatalf("empty bundle asset failed: %v", err)
	}
	if idx.Plugins[0].BundleURL != "" {
		t.Fatalf("bundle_url = %q, want empty", idx.Plugins[0].BundleURL)
	}

	// 40-char SHA-1 source commit is accepted.
	opts = defaultTestOptions()
	opts.SourceCommit = strings.Repeat("a", 40)
	idx, err = BuildIndex(manifestBytes, checksums, opts)
	if err != nil {
		t.Fatalf("40-char source commit failed: %v", err)
	}
	if idx.Plugins[0].SourceCommit != strings.Repeat("a", 40) {
		t.Fatalf("source_commit mismatch")
	}
}

func TestBuildIndex_ManifestValidationErrors(t *testing.T) {
	checksums := sampleChecksums()
	opts := defaultTestOptions()

	cases := []struct {
		name     string
		manifest string
	}{
		{name: "empty", manifest: "   "},
		{name: "bad json", manifest: "{not json"},
		{
			name: "missing supported platforms",
			manifest: `{"plugin_id":"hononeko.test","version":"0.1.0","silo_api_version":"v1",` +
				`"capabilities":[{"type":"event_consumer.v1","id":"ev","display_name":"Ev","subscriptions":["scan.completed"]}]}`,
		},
		{
			name: "duplicate platform",
			manifest: `{"plugin_id":"hononeko.test","version":"0.1.0","silo_api_version":"v1",` +
				`"supported_platforms":[{"os":"linux","arch":"amd64"},{"os":"linux","arch":"amd64"}],` +
				`"capabilities":[{"type":"event_consumer.v1","id":"ev","display_name":"Ev","subscriptions":["scan.completed"]}]}`,
		},
		{
			name: "invalid platform chars",
			manifest: `{"plugin_id":"hononeko.test","version":"0.1.0","silo_api_version":"v1",` +
				`"supported_platforms":[{"os":"linux-bad","arch":"amd64"}],` +
				`"capabilities":[{"type":"event_consumer.v1","id":"ev","display_name":"Ev","subscriptions":["scan.completed"]}]}`,
		},
		{
			name: "invalid subscription",
			manifest: `{"plugin_id":"hononeko.test","version":"0.1.0","silo_api_version":"v1",` +
				`"supported_platforms":[{"os":"linux","arch":"amd64"}],` +
				`"capabilities":[{"type":"event_consumer.v1","id":"ev","display_name":"Ev","subscriptions":["nonexistent.event"]}]}`,
		},
		{
			name: "mismatched presentation source_url",
			manifest: `{"plugin_id":"hononeko.test","version":"0.1.0","silo_api_version":"v1",` +
				`"supported_platforms":[{"os":"linux","arch":"amd64"}],` +
				`"presentation":{"display_name":"T","summary":"S","description_markdown":"D","setup_markdown":"U",` +
				`"homepage_url":"https://example.com","source_url":"https://github.com/other/repo",` +
				`"support_url":"https://example.com","changelog_url":"https://example.com",` +
				`"publisher_name":"P","publisher_url":"https://example.com","license_spdx":"Apache-2.0"},` +
				`"capabilities":[{"type":"event_consumer.v1","id":"ev","display_name":"Ev","subscriptions":["scan.completed"]}]}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := BuildIndex([]byte(tc.manifest), checksums, opts); err == nil {
				t.Fatalf("case %q accepted, want error", tc.name)
			}
		})
	}
}

func TestRunCLI_EndToEndAndErrors(t *testing.T) {
	dir := t.TempDir()
	checksumsPath := filepath.Join(dir, "checksums.txt")
	if err := os.WriteFile(checksumsPath, []byte(sampleChecksums()), 0o600); err != nil {
		t.Fatalf("write checksums: %v", err)
	}
	outputPath := filepath.Join(dir, "nested", "catalog.json")
	manifestPath := filepath.Join("..", "silo-plugin-miru", "manifest.json")

	var stderr bytes.Buffer
	err := run([]string{
		"--manifest", manifestPath,
		"--version", "0.1.0",
		"--repo-url", testRepoURL,
		"--release-base-url", testReleaseBaseURL,
		"--checksums", checksumsPath,
		"--output", outputPath,
	}, &stderr)
	if err != nil {
		t.Fatalf("run() failed: %v (stderr: %s)", err, stderr.String())
	}

	//nolint:gosec // Test reads file created inside t.TempDir().
	written, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("read output catalog: %v", err)
	}
	var decoded RepositoryIndex
	if err := json.Unmarshal(written, &decoded); err != nil {
		t.Fatalf("decode written catalog: %v", err)
	}
	if len(decoded.Plugins) != 1 || decoded.Plugins[0].Manifest.GetPluginId() != "hononeko.miru" {
		t.Fatalf("unexpected written catalog: %+v", decoded)
	}

	// Error cases for CLI argument handling.
	cliErrors := [][]string{
		{"--unknown-flag"},
		{"positional-arg"},
		{"--version", "0.1.0", "--repo-url", testRepoURL, "--release-base-url", testReleaseBaseURL, "--checksums", checksumsPath},
		{"--manifest", "", "--version", "0.1.0", "--repo-url", testRepoURL, "--release-base-url", testReleaseBaseURL, "--checksums", checksumsPath, "--output", outputPath},
		{"--manifest", manifestPath, "--version", "0.1.0", "--repo-url", testRepoURL, "--release-base-url", testReleaseBaseURL, "--output", outputPath},
		{"--manifest", filepath.Join(dir, "missing.json"), "--version", "0.1.0", "--repo-url", testRepoURL, "--release-base-url", testReleaseBaseURL, "--checksums", checksumsPath, "--output", outputPath},
		{"--manifest", manifestPath, "--version", "0.1.0", "--repo-url", testRepoURL, "--release-base-url", testReleaseBaseURL, "--checksums", filepath.Join(dir, "missing.txt"), "--output", outputPath},
	}
	for i, args := range cliErrors {
		stderr.Reset()
		if err := run(args, &stderr); err == nil {
			t.Errorf("cli error case %d (%v) succeeded, want error", i, args)
		}
	}
}
