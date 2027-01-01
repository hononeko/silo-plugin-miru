// Package config parses, validates, and normalizes connection settings for
// silo-plugin-miru without making network calls or persisting secrets.
package config

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strings"

	"google.golang.org/protobuf/types/known/structpb"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
)

// AuthMode selects how requests to Miru's ADR-006 inbound endpoints are signed.
type AuthMode string

const (
	// AuthModeHMACSHA256 signs requests with Miru's MIRU_V1 HMAC-SHA256 headers.
	AuthModeHMACSHA256 AuthMode = "hmac_sha256"
	// AuthModeBearerToken authenticates requests with Authorization: Bearer <secret>.
	AuthModeBearerToken AuthMode = "bearer_token"

	// CapabilityIssueTracker is the manifest capability ID for Miru issue tracking.
	CapabilityIssueTracker = "miru"
	// EventPushConfigKey is the manifest global_config_schema key for event push.
	EventPushConfigKey = "event_push"

	maxURLBytes = 2048
)

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// TrackerSettings holds parsed and validated issue_tracker.v1 connection fields.
type TrackerSettings struct {
	BaseURL          string
	APIKey           string
	EndpointID       string
	AuthMode         AuthMode
	AllowPrivateURLs bool
	Namespace        string
	FieldErrors      map[string]string
	FormError        string
}

// Valid reports whether TrackerSettings passed all local validation checks.
func (s TrackerSettings) Valid() bool {
	return len(s.FieldErrors) == 0 && s.FormError == ""
}

// EventPushSettings holds parsed global_config_schema["event_push"] fields.
type EventPushSettings struct {
	Enabled           bool
	MiruBaseURL       string
	EndpointID        string
	WebhookSecret     string
	AuthMode          AuthMode
	PushCatalogEvents bool
	PushSessionEvents bool
	AllowPrivateURLs  bool
	FieldErrors       map[string]string
	FormError         string
}

// Valid reports whether EventPushSettings passed all local validation checks.
func (s EventPushSettings) Valid() bool {
	return len(s.FieldErrors) == 0 && s.FormError == ""
}

// ParseTrackerConnection validates a Silo TrackerConnection without network I/O
// and derives a deterministic, secret-free tracker_namespace when valid.
func ParseTrackerConnection(conn *pluginv1.TrackerConnection) TrackerSettings {
	out := TrackerSettings{
		AuthMode:         AuthModeHMACSHA256,
		AllowPrivateURLs: true,
		FieldErrors:      map[string]string{},
	}
	if conn == nil {
		out.FormError = "Connection settings are missing."
		return out
	}

	cfg := structMap(conn.GetConfig())
	if v, ok := boolField(cfg, "allow_private_urls"); ok {
		out.AllowPrivateURLs = v
	}

	if rawMode, ok := stringField(cfg, "auth_mode"); ok && rawMode != "" {
		mode, err := parseAuthMode(rawMode)
		if err != nil {
			out.FieldErrors["auth_mode"] = err.Error()
		} else {
			out.AuthMode = mode
		}
	}

	rawEndpoint, _ := stringField(cfg, "endpoint_id")
	endpointID := strings.ToLower(strings.TrimSpace(rawEndpoint))
	if endpointID == "" {
		out.FieldErrors["endpoint_id"] = "Miru inbound endpoint ID is required."
	} else if !uuidPattern.MatchString(endpointID) {
		out.FieldErrors["endpoint_id"] = "Must be a valid UUID (for example 00000000-0000-4000-8000-000000000000)."
	} else {
		out.EndpointID = endpointID
	}

	baseURL, urlErr := NormalizeMiruBaseURL(conn.GetBaseUrl(), out.AllowPrivateURLs)
	if urlErr != nil {
		out.FormError = urlErr.Error()
	} else {
		out.BaseURL = baseURL
	}

	apiKey := strings.TrimSpace(conn.GetApiKey())
	if apiKey == "" {
		if out.FormError == "" {
			out.FormError = "Miru webhook secret (API key) is required."
		}
	} else if containsControlChar(apiKey) {
		if out.FormError == "" {
			out.FormError = "Miru webhook secret must not contain control characters."
		}
	} else {
		out.APIKey = apiKey
	}

	if out.Valid() {
		out.Namespace = CanonicalNamespace(out.BaseURL, out.EndpointID)
	}
	return out
}

// ParseEventPushConfig extracts and validates the "event_push" global config entry.
// Missing or disabled entries are valid so fresh installs and disabled plugins start cleanly.
func ParseEventPushConfig(entries []*pluginv1.ConfigEntry) EventPushSettings {
	out := EventPushSettings{
		AuthMode:          AuthModeHMACSHA256,
		PushCatalogEvents: true,
		PushSessionEvents: true,
		AllowPrivateURLs:  true,
		FieldErrors:       map[string]string{},
	}

	var rawCfg map[string]any
	for _, entry := range entries {
		if entry != nil && entry.GetKey() == EventPushConfigKey {
			rawCfg = structMap(entry.GetValue())
			break
		}
	}
	if len(rawCfg) == 0 {
		return out
	}

	if v, ok := boolField(rawCfg, "enabled"); ok {
		out.Enabled = v
	}
	if v, ok := boolField(rawCfg, "push_catalog_events"); ok {
		out.PushCatalogEvents = v
	}
	if v, ok := boolField(rawCfg, "push_session_events"); ok {
		out.PushSessionEvents = v
	}
	if v, ok := boolField(rawCfg, "allow_private_urls"); ok {
		out.AllowPrivateURLs = v
	}

	if rawMode, ok := stringField(rawCfg, "auth_mode"); ok && rawMode != "" {
		mode, err := parseAuthMode(rawMode)
		if err != nil {
			out.FieldErrors["auth_mode"] = err.Error()
		} else {
			out.AuthMode = mode
		}
	}

	rawURL, _ := stringField(rawCfg, "miru_base_url")
	rawEndpoint, _ := stringField(rawCfg, "endpoint_id")
	rawSecret, _ := stringField(rawCfg, "webhook_secret")

	if !out.Enabled {
		// Still store normalized non-empty fields without failing validation so admins can disable cleanly.
		if normalized, err := NormalizeMiruBaseURL(rawURL, out.AllowPrivateURLs); err == nil {
			out.MiruBaseURL = normalized
		}
		if ep := strings.ToLower(strings.TrimSpace(rawEndpoint)); uuidPattern.MatchString(ep) {
			out.EndpointID = ep
		}
		out.WebhookSecret = strings.TrimSpace(rawSecret)
		return out
	}

	normalizedURL, urlErr := NormalizeMiruBaseURL(rawURL, out.AllowPrivateURLs)
	if urlErr != nil {
		out.FieldErrors["miru_base_url"] = urlErr.Error()
	} else {
		out.MiruBaseURL = normalizedURL
	}

	endpointID := strings.ToLower(strings.TrimSpace(rawEndpoint))
	if endpointID == "" {
		out.FieldErrors["endpoint_id"] = "Miru inbound endpoint ID is required when event push is enabled."
	} else if !uuidPattern.MatchString(endpointID) {
		out.FieldErrors["endpoint_id"] = "Must be a valid UUID."
	} else {
		out.EndpointID = endpointID
	}

	secret := strings.TrimSpace(rawSecret)
	if secret == "" {
		out.FieldErrors["webhook_secret"] = "Miru webhook secret is required when event push is enabled."
	} else if containsControlChar(secret) {
		out.FieldErrors["webhook_secret"] = "Webhook secret must not contain control characters."
	} else {
		out.WebhookSecret = secret
	}

	return out
}

// NormalizeMiruBaseURL validates and normalizes a Miru base URL:
//   - Requires http or https scheme and non-empty host.
//   - Rejects embedded userinfo, query strings, fragments, and control characters.
//   - Lowercases scheme and host, strips default ports (:80, :443), trims trailing slashes.
//   - Rejects private/loopback/link-local literal IPs and localhost when allowPrivate is false.
func NormalizeMiruBaseURL(raw string, allowPrivate bool) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("miru base URL is required")
	}
	if len(trimmed) > maxURLBytes {
		return "", fmt.Errorf("miru base URL exceeds maximum length (%d characters)", maxURLBytes)
	}
	if containsControlChar(trimmed) {
		return "", fmt.Errorf("miru base URL must not contain control characters")
	}

	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("miru base URL is not a valid URL")
	}

	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("miru base URL must start with http:// or https://")
	}
	if u.User != nil {
		return "", fmt.Errorf("miru base URL must not include embedded credentials")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("miru base URL must not include a query string or fragment")
	}

	hostname := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if hostname == "" {
		return "", fmt.Errorf("miru base URL must include a hostname")
	}
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}

	if !allowPrivate && isPrivateHostLiteral(hostname) {
		return "", fmt.Errorf("private or loopback Miru URLs are disabled in connection settings")
	}

	host := hostname
	if port != "" {
		host = net.JoinHostPort(hostname, port)
	} else if strings.Contains(hostname, ":") {
		host = "[" + hostname + "]"
	}

	cleanPath := strings.TrimRight(u.EscapedPath(), "/")
	return scheme + "://" + host + cleanPath, nil
}

// CanonicalNamespace builds a stable, secret-free tracker_namespace from a
// normalized Miru base URL and endpoint UUID.
func CanonicalNamespace(normalizedBaseURL, endpointID string) string {
	return strings.TrimRight(normalizedBaseURL, "/") + "#" + strings.ToLower(strings.TrimSpace(endpointID))
}

// IsSafeWebLink reports whether raw is an absolute http/https URL that carries
// none of the provided secret strings.
func IsSafeWebLink(raw string, secrets ...string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || containsControlChar(trimmed) {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return false
	}
	for _, secret := range secrets {
		if s := strings.TrimSpace(secret); s != "" && strings.Contains(trimmed, s) {
			return false
		}
	}
	return true
}

// Redact replaces every occurrence of any non-empty secret in text with "[REDACTED]".
func Redact(text string, secrets ...string) string {
	out := text
	for _, secret := range secrets {
		if s := strings.TrimSpace(secret); s != "" {
			out = strings.ReplaceAll(out, s, "[REDACTED]")
		}
	}
	return out
}

// IsPrivateAddr reports whether an IP address is loopback, private, link-local,
// multicast, unspecified, or CGNAT (100.64.0.0/10).
func IsPrivateAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() {
		return true
	}
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	if addr.Is4() {
		b := addr.As4()
		// RFC 6598 Shared Address Space (100.64.0.0/10) and benchmark (198.18.0.0/15).
		if (b[0] == 100 && b[1]&0xc0 == 64) || (b[0] == 198 && b[1]&0xfe == 18) {
			return true
		}
	}
	return false
}

func isPrivateHostLiteral(hostname string) bool {
	lower := strings.TrimSuffix(strings.ToLower(hostname), ".")
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") {
		return true
	}
	if addr, err := netip.ParseAddr(lower); err == nil {
		return IsPrivateAddr(addr)
	}
	return false
}

func parseAuthMode(raw string) (AuthMode, error) {
	switch AuthMode(strings.ToLower(strings.TrimSpace(raw))) {
	case AuthModeHMACSHA256:
		return AuthModeHMACSHA256, nil
	case AuthModeBearerToken:
		return AuthModeBearerToken, nil
	default:
		return "", fmt.Errorf("unsupported auth_mode; use hmac_sha256 or bearer_token")
	}
}

func structMap(s *structpb.Struct) map[string]any {
	if s == nil {
		return nil
	}
	return s.AsMap()
}

func stringField(m map[string]any, key string) (string, bool) {
	if m == nil {
		return "", false
	}
	v, ok := m[key]
	if !ok || v == nil {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func boolField(m map[string]any, key string) (bool, bool) {
	if m == nil {
		return false, false
	}
	v, ok := m[key]
	if !ok || v == nil {
		return false, false
	}
	b, ok := v.(bool)
	return b, ok
}

func containsControlChar(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}
