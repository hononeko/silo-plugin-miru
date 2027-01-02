// Command gen-catalog generates a Silo third-party plugin repository catalog
// index JSON matching silo-server's internal/plugins.RepositoryIndex schema.
package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/manifest"
)

const (
	defaultManifestPath   = "cmd/silo-plugin-miru/manifest.json"
	defaultChecksumsAsset = "checksums.txt"
	defaultBundleAsset    = "plugin.sigstore.json"
	maxVersionLength      = 128
)

var (
	// semverPattern matches strict SemVer 2.0.0 without a leading "v" or build
	// metadata, matching Silo's officialVersionPattern and semver.IsValid rules.
	semverPattern = regexp.MustCompile(
		`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)(?:\.(?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*))*)?$`,
	)
	platformPartPattern = regexp.MustCompile(`^[a-z0-9]+$`)
	commitPattern       = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
)

// PlatformBinary mirrors silo-server/internal/plugins.PlatformBinary.
type PlatformBinary struct {
	URL      string `json:"url"`
	Checksum string `json:"checksum"`
}

// CatalogPackage mirrors silo-server/internal/plugins.CatalogPackage and
// Silo-Server/silo-plugins/catalog.CatalogPackage.
type CatalogPackage struct {
	Manifest     *pluginv1.PluginManifest  `json:"manifest"`
	RepoURL      string                    `json:"repo_url,omitempty"`
	ChecksumsURL string                    `json:"checksums_url,omitempty"`
	BundleURL    string                    `json:"bundle_url,omitempty"`
	Binaries     map[string]PlatformBinary `json:"binaries,omitempty"`
	Tag          string                    `json:"tag,omitempty"`
	SourceCommit string                    `json:"source_commit,omitempty"`
}

// RepositoryIndex mirrors silo-server/internal/plugins.RepositoryIndex.
type RepositoryIndex struct {
	Plugins []CatalogPackage `json:"plugins"`
}

// Options configures catalog generation.
type Options struct {
	ManifestPath   string
	Version        string
	RepoURL        string
	ReleaseBaseURL string
	ChecksumsPath  string
	OutputPath     string
	ChecksumsAsset string
	BundleAsset    string
	SourceCommit   string
}

func main() {
	if err := run(os.Args[1:], os.Stderr); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "gen-catalog: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string, stderr io.Writer) error {
	var opts Options
	fs := flag.NewFlagSet("gen-catalog", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&opts.ManifestPath, "manifest", defaultManifestPath, "Path to input plugin manifest.json")
	fs.StringVar(&opts.Version, "version", "", "Release semantic version without leading v (for example 0.1.0)")
	fs.StringVar(&opts.RepoURL, "repo-url", "", "Canonical repository URL (for example https://github.com/hononeko/silo-plugin-miru)")
	fs.StringVar(&opts.ReleaseBaseURL, "release-base-url", "", "Release download base URL (for example https://github.com/hononeko/silo-plugin-miru/releases/download/v0.1.0)")
	fs.StringVar(&opts.ChecksumsPath, "checksums", "", "Path to sha256sum checksums.txt")
	fs.StringVar(&opts.OutputPath, "output", "", "Output path for generated catalog JSON")
	fs.StringVar(&opts.ChecksumsAsset, "checksums-asset", defaultChecksumsAsset, "Filename of the checksums release asset")
	fs.StringVar(&opts.BundleAsset, "bundle-asset", defaultBundleAsset, "Filename of the Sigstore bundle release asset (empty to omit bundle_url)")
	fs.StringVar(&opts.SourceCommit, "source-commit", "", "Optional lowercase Git commit SHA (40-char SHA-1 or 64-char SHA-256)")

	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional arguments: %v", fs.Args())
	}
	if strings.TrimSpace(opts.OutputPath) == "" {
		return errors.New("--output is required")
	}
	if strings.TrimSpace(opts.ManifestPath) == "" {
		return errors.New("--manifest is required")
	}
	if strings.TrimSpace(opts.ChecksumsPath) == "" {
		return errors.New("--checksums is required")
	}

	//nolint:gosec // CLI tool reads user-specified manifest path.
	manifestBytes, err := os.ReadFile(filepath.Clean(opts.ManifestPath))
	if err != nil {
		return fmt.Errorf("read manifest %q: %w", opts.ManifestPath, err)
	}
	//nolint:gosec // CLI tool reads user-specified checksums path.
	checksumsBytes, err := os.ReadFile(filepath.Clean(opts.ChecksumsPath))
	if err != nil {
		return fmt.Errorf("read checksums %q: %w", opts.ChecksumsPath, err)
	}

	data, err := GenerateJSON(manifestBytes, string(checksumsBytes), opts)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Clean(opts.OutputPath), data); err != nil {
		return fmt.Errorf("write catalog %q: %w", opts.OutputPath, err)
	}
	return nil
}

// GenerateJSON builds, validates, and serializes a deterministic Silo catalog
// index JSON document. It marshals with standard encoding/json because
// silo-server decodes RepositoryIndex with encoding/json.Unmarshal.
func GenerateJSON(manifestBytes []byte, checksumsContent string, opts Options) ([]byte, error) {
	index, err := BuildIndex(manifestBytes, checksumsContent, opts)
	if err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal catalog index: %w", err)
	}
	data = append(data, '\n')

	// Self-verify round-trip through encoding/json.Unmarshal just as Silo does.
	var decoded RepositoryIndex
	if err := json.Unmarshal(data, &decoded); err != nil {
		return nil, fmt.Errorf("round-trip decode catalog index: %w", err)
	}
	return data, nil
}

// BuildIndex parses and validates the plugin manifest, checksums, and release
// metadata and returns a Silo-compatible RepositoryIndex.
func BuildIndex(manifestBytes []byte, checksumsContent string, opts Options) (RepositoryIndex, error) {
	version, err := validateVersion(opts.Version)
	if err != nil {
		return RepositoryIndex{}, err
	}
	repoURL, err := validateRepoURL(opts.RepoURL)
	if err != nil {
		return RepositoryIndex{}, err
	}
	releaseBaseURL, err := validateReleaseBaseURL(opts.ReleaseBaseURL)
	if err != nil {
		return RepositoryIndex{}, err
	}
	sourceCommit, err := validateSourceCommit(opts.SourceCommit)
	if err != nil {
		return RepositoryIndex{}, err
	}

	checksumsAsset, err := validateAssetFilename(opts.ChecksumsAsset, "checksums-asset", true)
	if err != nil {
		return RepositoryIndex{}, err
	}
	bundleAsset, err := validateAssetFilename(opts.BundleAsset, "bundle-asset", false)
	if err != nil {
		return RepositoryIndex{}, err
	}

	sourceManifest, err := decodeSourceManifest(manifestBytes)
	if err != nil {
		return RepositoryIndex{}, err
	}

	catalogManifest, ok := proto.Clone(sourceManifest).(*pluginv1.PluginManifest)
	if !ok {
		return RepositoryIndex{}, errors.New("clone plugin manifest: unexpected protobuf type")
	}
	catalogManifest.Version = version
	// Source manifests carry "__CHECKSUM__" as a placeholder for self-checksum
	// substitution at runtime. Catalog entries record per-platform checksums in
	// binaries instead, matching Silo-Server/silo-plugins.
	catalogManifest.Checksum = ""

	if err := validateCatalogManifest(catalogManifest, repoURL); err != nil {
		return RepositoryIndex{}, err
	}

	checksums, err := parseChecksums(checksumsContent)
	if err != nil {
		return RepositoryIndex{}, err
	}

	binaries, err := buildPlatformBinaries(catalogManifest, releaseBaseURL, checksums)
	if err != nil {
		return RepositoryIndex{}, err
	}

	pkg := CatalogPackage{
		Manifest:     catalogManifest,
		RepoURL:      repoURL,
		ChecksumsURL: releaseBaseURL + "/" + url.PathEscape(checksumsAsset),
		Binaries:     binaries,
		Tag:          "v" + version,
		SourceCommit: sourceCommit,
	}
	if bundleAsset != "" {
		pkg.BundleURL = releaseBaseURL + "/" + url.PathEscape(bundleAsset)
	}

	return RepositoryIndex{
		Plugins: []CatalogPackage{pkg},
	}, nil
}

func decodeSourceManifest(data []byte) (*pluginv1.PluginManifest, error) {
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, errors.New("source manifest is empty")
	}
	var m pluginv1.PluginManifest
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("decode source manifest: %w", err)
	}
	return &m, nil
}

func validateCatalogManifest(m *pluginv1.PluginManifest, repoURL string) error {
	if err := manifest.Validate(m); err != nil {
		return fmt.Errorf("validate plugin manifest: %w", err)
	}
	if problems := manifest.SubscriptionProblems(m); len(problems) > 0 {
		return fmt.Errorf("invalid event subscriptions: %s", strings.Join(problems, "; "))
	}
	if strings.TrimSpace(m.GetSiloApiVersion()) == "" {
		return errors.New("plugin manifest silo_api_version is required")
	}
	if len(m.GetCapabilities()) == 0 {
		return errors.New("plugin manifest capabilities are required")
	}
	if len(m.GetSupportedPlatforms()) == 0 {
		return errors.New("plugin manifest supported_platforms is required")
	}
	if m.GetPresentation() != nil {
		if err := manifest.ValidateCatalogPresentation(m, repoURL); err != nil {
			return fmt.Errorf("validate catalog presentation: %w", err)
		}
	}
	return nil
}

func buildPlatformBinaries(
	m *pluginv1.PluginManifest,
	releaseBaseURL string,
	checksums map[string]string,
) (map[string]PlatformBinary, error) {
	binaries := make(map[string]PlatformBinary, len(m.GetSupportedPlatforms()))
	for _, platform := range m.GetSupportedPlatforms() {
		osName := strings.TrimSpace(platform.GetOs())
		arch := strings.TrimSpace(platform.GetArch())
		if !platformPartPattern.MatchString(osName) || !platformPartPattern.MatchString(arch) {
			return nil, fmt.Errorf("invalid supported platform %q/%q", osName, arch)
		}
		platformKey := osName + "/" + arch
		if _, exists := binaries[platformKey]; exists {
			return nil, fmt.Errorf("duplicate supported platform %q in manifest", platformKey)
		}
		assetName := "plugin-" + osName + "-" + arch
		digest, ok := checksums[assetName]
		if !ok {
			return nil, fmt.Errorf("missing SHA-256 checksum for %s (platform %s)", assetName, platformKey)
		}
		binaries[platformKey] = PlatformBinary{
			URL:      releaseBaseURL + "/" + assetName,
			Checksum: digest,
		}
	}
	return binaries, nil
}

func validateVersion(raw string) (string, error) {
	version := strings.TrimSpace(raw)
	if version == "" {
		return "", errors.New("--version is required")
	}
	if len(version) > maxVersionLength || !semverPattern.MatchString(version) {
		return "", fmt.Errorf("invalid semantic version %q (expected major.minor.patch without leading v)", raw)
	}
	return version, nil
}

func validateRepoURL(raw string) (string, error) {
	u, err := parseStrictHTTPURL(raw, "--repo-url")
	if err != nil {
		return "", err
	}
	normalized := strings.TrimSuffix(strings.TrimSuffix(u.String(), "/"), ".git")
	return normalized, nil
}

func validateReleaseBaseURL(raw string) (string, error) {
	u, err := parseStrictHTTPURL(raw, "--release-base-url")
	if err != nil {
		return "", err
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func parseStrictHTTPURL(raw, flagName string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("%s is required", flagName)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("invalid %s %q: %w", flagName, raw, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid %s %q: must be an absolute http or https URL", flagName, raw)
	}
	if u.User != nil {
		return nil, fmt.Errorf("invalid %s %q: must not include embedded credentials", flagName, raw)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("invalid %s %q: must not include query string or fragment", flagName, raw)
	}
	return u, nil
}

func validateSourceCommit(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if !commitPattern.MatchString(trimmed) {
		return "", fmt.Errorf("invalid --source-commit %q: expected 40-char SHA-1 or 64-char SHA-256 lowercase hex", raw)
	}
	return trimmed, nil
}

func validateAssetFilename(raw, flagName string, required bool) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		if required {
			return "", fmt.Errorf("--%s is required", flagName)
		}
		return "", nil
	}
	if strings.ContainsAny(trimmed, "/\\") || trimmed == "." || trimmed == ".." {
		return "", fmt.Errorf("invalid --%s %q: must be a plain filename", flagName, raw)
	}
	return trimmed, nil
}

func parseChecksums(contents string) (map[string]string, error) {
	checksums := make(map[string]string)
	for lineNum, rawLine := range strings.Split(contents, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		digest, filename, err := parseChecksumLine(line)
		if err != nil {
			return nil, fmt.Errorf("checksums line %d: %w", lineNum+1, err)
		}
		base := path.Base(filename)
		if base == "." || base == "/" || base == "" {
			return nil, fmt.Errorf("checksums line %d: invalid filename %q", lineNum+1, filename)
		}
		if existing, exists := checksums[base]; exists {
			return nil, fmt.Errorf("checksums line %d: duplicate entry for %q (existing %s, new %s)", lineNum+1, base, existing, digest)
		}
		checksums[base] = digest
	}
	if len(checksums) == 0 {
		return nil, errors.New("checksums file contains no entries")
	}
	return checksums, nil
}

func parseChecksumLine(line string) (string, string, error) {
	if len(line) < 65 {
		return "", "", fmt.Errorf("invalid checksum line %q", line)
	}
	if line[64] != ' ' && line[64] != '\t' {
		return "", "", fmt.Errorf("invalid checksum separator in line %q", line)
	}
	digest, err := normalizeSHA256(line[:64])
	if err != nil {
		return "", "", err
	}
	rest := strings.TrimLeft(line[64:], " \t")
	rest = strings.TrimPrefix(rest, "*")
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return "", "", fmt.Errorf("missing filename in checksum line %q", line)
	}
	return digest, rest, nil
}

func normalizeSHA256(raw string) (string, error) {
	digest := strings.ToLower(strings.TrimSpace(raw))
	if len(digest) != 64 {
		return "", fmt.Errorf("invalid sha256 checksum %q", raw)
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return "", fmt.Errorf("invalid sha256 checksum %q", raw)
	}
	return digest, nil
}

func writeFileAtomic(dst string, data []byte) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".catalog-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	//nolint:gosec // Generated catalog JSON is intended to be world-readable.
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}
