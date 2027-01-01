package config

import (
	"net/netip"
	"strings"
	"testing"

	"google.golang.org/protobuf/types/known/structpb"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
)

const testEndpointID = "123e4567-e89b-42d3-a456-426614174000"

func mustStruct(t *testing.T, m map[string]any) *structpb.Struct {
	t.Helper()
	s, err := structpb.NewStruct(m)
	if err != nil {
		t.Fatalf("NewStruct: %v", err)
	}
	return s
}

func syntheticCredential(tag string) string {
	return "synthetic-" + tag
}

func TestParseTrackerConnectionValidAndNamespaceNormalization(t *testing.T) {
	connA := &pluginv1.TrackerConnection{
		BaseUrl: "HTTPS://Miru.Example.COM:443/subpath/",
		ApiKey:  syntheticCredential("a"),
		Config: mustStruct(t, map[string]any{
			"endpoint_id": strings.ToUpper(testEndpointID),
		}),
	}
	connB := &pluginv1.TrackerConnection{
		BaseUrl: "https://miru.example.com/subpath",
		ApiKey:  syntheticCredential("b"),
		Config: mustStruct(t, map[string]any{
			"endpoint_id":        testEndpointID,
			"auth_mode":          "bearer_token",
			"allow_private_urls": false,
		}),
	}

	a := ParseTrackerConnection(connA)
	b := ParseTrackerConnection(connB)
	if !a.Valid() {
		t.Fatalf("expected connA valid, got form=%q fields=%v", a.FormError, a.FieldErrors)
	}
	if !b.Valid() {
		t.Fatalf("expected connB valid, got form=%q fields=%v", b.FormError, b.FieldErrors)
	}
	if a.Namespace != b.Namespace {
		t.Fatalf("namespaces differ across formatting: %q vs %q", a.Namespace, b.Namespace)
	}
	wantNS := "https://miru.example.com/subpath#" + testEndpointID
	if a.Namespace != wantNS {
		t.Fatalf("namespace = %q, want %q", a.Namespace, wantNS)
	}
	if strings.Contains(a.Namespace, a.APIKey) {
		t.Fatalf("namespace leaked API key")
	}
	if a.AuthMode != AuthModeHMACSHA256 {
		t.Fatalf("default auth_mode = %q, want hmac_sha256", a.AuthMode)
	}
	if b.AuthMode != AuthModeBearerToken {
		t.Fatalf("connB auth_mode = %q, want bearer_token", b.AuthMode)
	}
}

func TestParseTrackerConnectionValidationErrors(t *testing.T) {
	if s := ParseTrackerConnection(nil); s.Valid() || s.FormError == "" {
		t.Fatalf("expected nil connection to fail with FormError")
	}

	cases := []struct {
		name      string
		conn      *pluginv1.TrackerConnection
		wantField string
		wantForm  bool
	}{
		{
			name:      "missing endpoint_id",
			conn:      &pluginv1.TrackerConnection{BaseUrl: "https://miru.example.com", ApiKey: "sec"},
			wantField: "endpoint_id",
		},
		{
			name: "invalid endpoint_id",
			conn: &pluginv1.TrackerConnection{
				BaseUrl: "https://miru.example.com",
				ApiKey:  "sec",
				Config:  mustStruct(t, map[string]any{"endpoint_id": "not-a-uuid"}),
			},
			wantField: "endpoint_id",
		},
		{
			name: "invalid auth_mode",
			conn: &pluginv1.TrackerConnection{
				BaseUrl: "https://miru.example.com",
				ApiKey:  "sec",
				Config:  mustStruct(t, map[string]any{"endpoint_id": testEndpointID, "auth_mode": "basic"}),
			},
			wantField: "auth_mode",
		},
		{
			name: "missing api_key",
			conn: &pluginv1.TrackerConnection{
				BaseUrl: "https://miru.example.com",
				Config:  mustStruct(t, map[string]any{"endpoint_id": testEndpointID}),
			},
			wantForm: true,
		},
		{
			name: "url with embedded userinfo",
			conn: &pluginv1.TrackerConnection{
				BaseUrl: "https://" + "alice:example@" + "miru.example.com",
				ApiKey:  syntheticCredential("u"),
				Config:  mustStruct(t, map[string]any{"endpoint_id": testEndpointID}),
			},
			wantForm: true,
		},
		{
			name: "url with query string",
			conn: &pluginv1.TrackerConnection{
				BaseUrl: "https://miru.example.com?foo=bar",
				ApiKey:  syntheticCredential("q"),
				Config:  mustStruct(t, map[string]any{"endpoint_id": testEndpointID}),
			},
			wantForm: true,
		},
		{
			name: "private IP rejected when allow_private_urls is false",
			conn: &pluginv1.TrackerConnection{
				BaseUrl: "http://127.0.0.1:8080",
				ApiKey:  syntheticCredential("p"),
				Config:  mustStruct(t, map[string]any{"endpoint_id": testEndpointID, "allow_private_urls": false}),
			},
			wantForm: true,
		},
		{
			name: "control char in api_key",
			conn: &pluginv1.TrackerConnection{
				BaseUrl: "https://miru.example.com",
				ApiKey:  syntheticCredential("ctrl") + "\r\nX-Injected: 1",
				Config:  mustStruct(t, map[string]any{"endpoint_id": testEndpointID}),
			},
			wantForm: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseTrackerConnection(tc.conn)
			if got.Valid() {
				t.Fatalf("expected invalid settings")
			}
			if tc.wantField != "" && got.FieldErrors[tc.wantField] == "" {
				t.Fatalf("expected field error on %q, got %v", tc.wantField, got.FieldErrors)
			}
			if tc.wantForm && got.FormError == "" {
				t.Fatalf("expected non-empty FormError")
			}
			if got.Namespace != "" {
				t.Fatalf("expected empty Namespace when invalid, got %q", got.Namespace)
			}
		})
	}
}

func TestParseEventPushConfig(t *testing.T) {
	// Empty fresh install config is valid and disabled.
	empty := ParseEventPushConfig(nil)
	if !empty.Valid() || empty.Enabled {
		t.Fatalf("expected empty config valid & disabled, got %+v", empty)
	}

	// Enabled without required fields yields field errors.
	missing := ParseEventPushConfig([]*pluginv1.ConfigEntry{{
		Key:   EventPushConfigKey,
		Value: mustStruct(t, map[string]any{"enabled": true}),
	}})
	if missing.Valid() {
		t.Fatalf("expected missing enabled config to fail")
	}
	for _, field := range []string{"miru_base_url", "endpoint_id", "webhook_secret"} {
		if missing.FieldErrors[field] == "" {
			t.Fatalf("expected field error on %q, got %v", field, missing.FieldErrors)
		}
	}

	// Valid enabled config parses cleanly.
	valid := ParseEventPushConfig([]*pluginv1.ConfigEntry{{
		Key: EventPushConfigKey,
		Value: mustStruct(t, map[string]any{
			"enabled":             true,
			"miru_base_url":       "http://miru:8080/",
			"endpoint_id":         testEndpointID,
			"webhook_secret":      syntheticCredential("events"),
			"auth_mode":           "hmac_sha256",
			"push_catalog_events": true,
			"push_session_events": false,
			"allow_private_urls":  true,
		}),
	}})
	if !valid.Valid() || !valid.Enabled || valid.MiruBaseURL != "http://miru:8080" || valid.PushSessionEvents {
		t.Fatalf("unexpected valid event push config: %+v", valid)
	}
}

func TestURLAndRedactionHelpers(t *testing.T) {
	got, err := NormalizeMiruBaseURL("http://[::1]:8080/", true)
	if err != nil || got != "http://[::1]:8080" {
		t.Fatalf("IPv6 normalize = (%q, %v)", got, err)
	}

	if !IsSafeWebLink("https://miru.example.com/issues?issue=1", "secret123") {
		t.Fatalf("expected clean https link safe")
	}
	if IsSafeWebLink("https://miru.example.com/?key=secret123", "secret123") {
		t.Fatalf("expected link carrying secret to be rejected")
	}
	if IsSafeWebLink("javascript:alert(1)") {
		t.Fatalf("expected javascript: URI to be rejected")
	}
	if Redact("failed with secret123 in header", "secret123") != "failed with [REDACTED] in header" {
		t.Fatalf("Redact did not mask secret")
	}

	if !IsPrivateAddr(netip.MustParseAddr("127.0.0.1")) ||
		!IsPrivateAddr(netip.MustParseAddr("10.0.0.5")) ||
		!IsPrivateAddr(netip.MustParseAddr("100.64.1.2")) ||
		!IsPrivateAddr(netip.MustParseAddr("::1")) {
		t.Fatalf("expected private/loopback/CGNAT addresses to be classified private")
	}
	if IsPrivateAddr(netip.MustParseAddr("93.184.216.34")) {
		t.Fatalf("expected public IPv4 not to be classified private")
	}
}
