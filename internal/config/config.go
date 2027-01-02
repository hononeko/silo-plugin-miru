// Package config parses, validates, and normalizes connection settings for
// silo-plugin-miru without making network calls or persisting secrets.
package config

import (
	"encoding/base64"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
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

var (
	uuidPattern           = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	nonCanonicalIPv4Label = regexp.MustCompile(`^(?:0[xX][0-9a-fA-F]+|0[0-7]+|[0-9]+)$`)

	extraReservedPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),       // RFC 1122 "This host on this network" (routes to loopback on Linux)
		netip.MustParsePrefix("100.64.0.0/10"),   // RFC 6598 CGNAT / Shared Address Space
		netip.MustParsePrefix("192.0.0.0/24"),    // RFC 6890 IETF Protocol Assignments
		netip.MustParsePrefix("192.0.2.0/24"),    // RFC 5737 TEST-NET-1
		netip.MustParsePrefix("198.18.0.0/15"),   // RFC 2544 Benchmarking
		netip.MustParsePrefix("198.51.100.0/24"), // RFC 5737 TEST-NET-2
		netip.MustParsePrefix("203.0.113.0/24"),  // RFC 5737 TEST-NET-3
		netip.MustParsePrefix("240.0.0.0/4"),     // RFC 1112 Reserved / Broadcast
		netip.MustParsePrefix("64:ff9b::/96"),    // RFC 6052 Well-Known NAT64 Prefix
		netip.MustParsePrefix("64:ff9b:1::/48"),  // RFC 8215 Local-Use NAT64 Prefix
		netip.MustParsePrefix("100::/64"),        // RFC 6666 Discard-Only Address Block
		netip.MustParsePrefix("2001::/32"),       // RFC 4380 Teredo Tunneling
		netip.MustParsePrefix("2001:db8::/32"),   // RFC 3849 Documentation
		netip.MustParsePrefix("2002::/16"),       // RFC 3056 6to4
	}
)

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
	if v, present, err := strictBoolField(cfg, "allow_private_urls"); err != nil {
		out.AllowPrivateURLs = false // Fail closed when an invalid type is provided.
		out.FieldErrors["allow_private_urls"] = err.Error()
	} else if present {
		out.AllowPrivateURLs = v
	}

	if rawMode, present, err := strictStringField(cfg, "auth_mode"); err != nil {
		out.FieldErrors["auth_mode"] = err.Error()
	} else if present && strings.TrimSpace(rawMode) != "" {
		mode, parseErr := parseAuthMode(rawMode)
		if parseErr != nil {
			out.FieldErrors["auth_mode"] = parseErr.Error()
		} else {
			out.AuthMode = mode
		}
	}

	if rawEndpoint, _, err := strictStringField(cfg, "endpoint_id"); err != nil {
		out.FieldErrors["endpoint_id"] = err.Error()
	} else {
		endpointID := strings.ToLower(strings.TrimSpace(rawEndpoint))
		if endpointID == "" {
			out.FieldErrors["endpoint_id"] = "Miru inbound endpoint ID is required."
		} else if !uuidPattern.MatchString(endpointID) {
			out.FieldErrors["endpoint_id"] = "Must be a valid UUID (for example 00000000-0000-4000-8000-000000000000)."
		} else {
			out.EndpointID = endpointID
		}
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
		PushSessionEvents: false,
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

	if v, present, err := strictBoolField(rawCfg, "enabled"); err != nil {
		out.FieldErrors["enabled"] = err.Error()
	} else if present {
		out.Enabled = v
	}
	if v, present, err := strictBoolField(rawCfg, "push_catalog_events"); err != nil {
		out.FieldErrors["push_catalog_events"] = err.Error()
	} else if present {
		out.PushCatalogEvents = v
	}
	if v, present, err := strictBoolField(rawCfg, "push_session_events"); err != nil {
		out.FieldErrors["push_session_events"] = err.Error()
	} else if present {
		out.PushSessionEvents = v
	}
	if v, present, err := strictBoolField(rawCfg, "allow_private_urls"); err != nil {
		out.AllowPrivateURLs = false // Fail closed on invalid type.
		out.FieldErrors["allow_private_urls"] = err.Error()
	} else if present {
		out.AllowPrivateURLs = v
	}

	if rawMode, present, err := strictStringField(rawCfg, "auth_mode"); err != nil {
		out.FieldErrors["auth_mode"] = err.Error()
	} else if present && strings.TrimSpace(rawMode) != "" {
		mode, parseErr := parseAuthMode(rawMode)
		if parseErr != nil {
			out.FieldErrors["auth_mode"] = parseErr.Error()
		} else {
			out.AuthMode = mode
		}
	}

	rawURL, _, urlTypeErr := strictStringField(rawCfg, "miru_base_url")
	rawEndpoint, _, epTypeErr := strictStringField(rawCfg, "endpoint_id")
	rawSecret, _, secTypeErr := strictStringField(rawCfg, "webhook_secret")

	if !out.Enabled {
		// Still store normalized non-empty fields without failing validation so admins can disable cleanly.
		if urlTypeErr == nil {
			if normalized, err := NormalizeMiruBaseURL(rawURL, out.AllowPrivateURLs); err == nil {
				out.MiruBaseURL = normalized
			}
		}
		if epTypeErr == nil {
			if ep := strings.ToLower(strings.TrimSpace(rawEndpoint)); uuidPattern.MatchString(ep) {
				out.EndpointID = ep
			}
		}
		if secTypeErr == nil {
			out.WebhookSecret = strings.TrimSpace(rawSecret)
		}
		return out
	}

	if urlTypeErr != nil {
		out.FieldErrors["miru_base_url"] = urlTypeErr.Error()
	} else if normalizedURL, urlErr := NormalizeMiruBaseURL(rawURL, out.AllowPrivateURLs); urlErr != nil {
		out.FieldErrors["miru_base_url"] = urlErr.Error()
	} else {
		out.MiruBaseURL = normalizedURL
	}

	if epTypeErr != nil {
		out.FieldErrors["endpoint_id"] = epTypeErr.Error()
	} else {
		endpointID := strings.ToLower(strings.TrimSpace(rawEndpoint))
		if endpointID == "" {
			out.FieldErrors["endpoint_id"] = "Miru inbound endpoint ID is required when event push is enabled."
		} else if !uuidPattern.MatchString(endpointID) {
			out.FieldErrors["endpoint_id"] = "Must be a valid UUID."
		} else {
			out.EndpointID = endpointID
		}
	}

	if secTypeErr != nil {
		out.FieldErrors["webhook_secret"] = secTypeErr.Error()
	} else {
		secret := strings.TrimSpace(rawSecret)
		if secret == "" {
			out.FieldErrors["webhook_secret"] = "Miru webhook secret is required when event push is enabled."
		} else if containsControlChar(secret) {
			out.FieldErrors["webhook_secret"] = "Webhook secret must not contain control characters."
		} else {
			out.WebhookSecret = secret
		}
	}

	return out
}

// NormalizeMiruBaseURL validates and normalizes a Miru base URL:
//   - Requires http or https scheme and non-empty host.
//   - Rejects embedded userinfo, query strings, fragments, and control characters.
//   - Lowercases scheme and host, strips trailing DNS dot, strips default ports (:80, :443), trims trailing slashes.
//   - Rejects non-canonical IPv4 literals (octal, hex, short integer) and private/loopback/reserved literals when allowPrivate is false.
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

	hostname := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	if hostname == "" {
		return "", fmt.Errorf("miru base URL must include a hostname")
	}
	if isNonCanonicalIPv4Host(hostname) {
		return "", fmt.Errorf("miru base URL must use a standard hostname or dotted-quad IPv4 address")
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

// ContainsSecret reports whether text contains any non-empty secret verbatim or
// in common URL-escaped or base64-encoded variants.
func ContainsSecret(text string, secrets ...string) bool {
	if text == "" {
		return false
	}
	for _, secret := range secrets {
		for _, variant := range secretVariants(secret) {
			if strings.Contains(text, variant) {
				return true
			}
		}
	}
	return false
}

// IsSafeWebLink reports whether raw is an absolute http/https URL that carries
// none of the provided secret strings (verbatim or encoded).
func IsSafeWebLink(raw string, secrets ...string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || containsControlChar(trimmed) {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return false
	}
	return !ContainsSecret(trimmed, secrets...)
}

// Redact replaces every occurrence of any non-empty secret (and its URL-escaped
// or base64-encoded forms) in text with "[REDACTED]".
func Redact(text string, secrets ...string) string {
	out := text
	for _, secret := range secrets {
		for _, variant := range secretVariants(secret) {
			out = strings.ReplaceAll(out, variant, "[REDACTED]")
		}
	}
	return out
}

// IsPrivateAddr reports whether an IP address is loopback, private, link-local,
// multicast, unspecified, CGNAT, NAT64, or another reserved/special-use block.
func IsPrivateAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() {
		return true
	}
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	for _, prefix := range extraReservedPrefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func secretVariants(secret string) []string {
	s := strings.TrimSpace(secret)
	if s == "" {
		return nil
	}
	variants := []string{s}
	if qe := url.QueryEscape(s); qe != "" && qe != s {
		variants = append(variants, qe)
	}
	if pe := url.PathEscape(s); pe != "" && pe != s {
		variants = append(variants, pe)
	}
	if len(s) >= 8 {
		b64 := base64.StdEncoding.EncodeToString([]byte(s))
		variants = append(variants, b64)
		if raw := base64.RawStdEncoding.EncodeToString([]byte(s)); raw != b64 {
			variants = append(variants, raw)
		}
		if rawURL := base64.RawURLEncoding.EncodeToString([]byte(s)); rawURL != b64 {
			variants = append(variants, rawURL)
		}
	}
	return variants
}

func isNonCanonicalIPv4Host(hostname string) bool {
	if _, err := netip.ParseAddr(hostname); err == nil {
		return false
	}
	if strings.Contains(hostname, ":") {
		return false
	}
	labels := strings.Split(hostname, ".")
	if len(labels) == 0 || len(labels) > 4 {
		return false
	}
	allNumeric := true
	hasNonCanonical := false
	for _, label := range labels {
		if !nonCanonicalIPv4Label.MatchString(label) {
			allNumeric = false
			break
		}
		if strings.HasPrefix(strings.ToLower(label), "0x") || (len(label) > 1 && label[0] == '0') {
			hasNonCanonical = true
		}
		if n, err := strconv.ParseUint(label, 0, 64); err != nil || n > 255 {
			hasNonCanonical = true
		}
	}
	if !allNumeric {
		return false
	}
	return len(labels) < 4 || hasNonCanonical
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

func strictStringField(m map[string]any, key string) (string, bool, error) {
	if m == nil {
		return "", false, nil
	}
	v, exists := m[key]
	if !exists || v == nil {
		return "", false, nil
	}
	s, ok := v.(string)
	if !ok {
		return "", true, fmt.Errorf("%s must be a string", key)
	}
	return s, true, nil
}

func strictBoolField(m map[string]any, key string) (bool, bool, error) {
	if m == nil {
		return false, false, nil
	}
	v, exists := m[key]
	if !exists || v == nil {
		return false, false, nil
	}
	b, ok := v.(bool)
	if !ok {
		return false, true, fmt.Errorf("%s must be a boolean", key)
	}
	return b, true, nil
}

func containsControlChar(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}
