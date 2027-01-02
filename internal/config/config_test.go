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
			name: "non-boolean allow_private_urls fails closed",
			conn: &pluginv1.TrackerConnection{
				BaseUrl: "http://127.0.0.1:8080",
				ApiKey:  syntheticCredential("nonbool"),
				Config:  mustStruct(t, map[string]any{"endpoint_id": testEndpointID, "allow_private_urls": "false"}),
			},
			wantField: "allow_private_urls",
			wantForm:  true,
		},
		{
			name: "non-canonical short IPv4 literal rejected",
			conn: &pluginv1.TrackerConnection{
				BaseUrl: "http://127.1:8080",
				ApiKey:  syntheticCredential("shortip"),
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
	// Empty fresh install config is valid, disabled, and defaults push_session_events=false.
	empty := ParseEventPushConfig(nil)
	if !empty.Valid() || empty.Enabled || !empty.PushCatalogEvents || empty.PushSessionEvents {
		t.Fatalf("expected empty config valid, disabled, catalog=true, session=false; got %+v", empty)
	}

	// Non-boolean allow_private_urls fails closed on event_push too.
	badType := ParseEventPushConfig([]*pluginv1.ConfigEntry{{
		Key: EventPushConfigKey,
		Value: mustStruct(t, map[string]any{
			"enabled":            true,
			"miru_base_url":      "http://127.0.0.1:8080",
			"endpoint_id":        testEndpointID,
			"webhook_secret":     syntheticCredential("events-bad"),
			"allow_private_urls": "false",
		}),
	}})
	if badType.Valid() || badType.AllowPrivateURLs || badType.FieldErrors["allow_private_urls"] == "" {
		t.Fatalf("expected invalid allow_private_urls to fail closed, got %+v", badType)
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

	// Disabled config preserves normalized values cleanly.
	disabled := ParseEventPushConfig([]*pluginv1.ConfigEntry{{
		Key: EventPushConfigKey,
		Value: mustStruct(t, map[string]any{
			"enabled":        false,
			"miru_base_url":  "http://miru:8080/",
			"endpoint_id":    strings.ToUpper(testEndpointID),
			"webhook_secret": "  " + syntheticCredential("disabled") + "  ",
		}),
	}})
	if !disabled.Valid() || disabled.Enabled || disabled.MiruBaseURL != "http://miru:8080" || disabled.EndpointID != testEndpointID {
		t.Fatalf("unexpected disabled config: %+v", disabled)
	}

	// Wrong JSON types on booleans & strings emit explicit FieldErrors.
	wrongTypes := ParseEventPushConfig([]*pluginv1.ConfigEntry{{
		Key: EventPushConfigKey,
		Value: mustStruct(t, map[string]any{
			"enabled":             true,
			"push_catalog_events": "yes",
			"push_session_events": 1,
			"auth_mode":           123,
			"miru_base_url":       456,
			"endpoint_id":         789,
			"webhook_secret":      true,
		}),
	}})
	if wrongTypes.Valid() {
		t.Fatalf("expected wrong types to fail")
	}
	for _, field := range []string{"push_catalog_events", "push_session_events", "auth_mode", "miru_base_url", "endpoint_id", "webhook_secret"} {
		if wrongTypes.FieldErrors[field] == "" {
			t.Fatalf("expected type error on %q, got %v", field, wrongTypes.FieldErrors)
		}
	}
	badEnabled := ParseEventPushConfig([]*pluginv1.ConfigEntry{{
		Key:   EventPushConfigKey,
		Value: mustStruct(t, map[string]any{"enabled": "true"}),
	}})
	if badEnabled.Valid() || badEnabled.FieldErrors["enabled"] == "" {
		t.Fatalf("expected non-bool enabled to fail, got %+v", badEnabled)
	}
}

func TestURLAndRedactionHelpers(t *testing.T) {
	got, err := NormalizeMiruBaseURL("http://[::1]:8080/", true)
	if err != nil || got != "http://[::1]:8080" {
		t.Fatalf("IPv6 normalize = (%q, %v)", got, err)
	}
	// Trailing DNS dot is stripped so namespaces stay canonical.
	dotNorm, err := NormalizeMiruBaseURL("https://Miru.Example.COM./", false)
	if err != nil || dotNorm != "https://miru.example.com" {
		t.Fatalf("trailing dot normalize = (%q, %v)", dotNorm, err)
	}
	for _, badIP := range []string{"http://127.1", "http://0x7f000001", "http://2130706433", "http://0177.0.0.1"} {
		if _, err := NormalizeMiruBaseURL(badIP, false); err == nil {
			t.Fatalf("expected non-canonical IPv4 %q to be rejected", badIP)
		}
	}

	if !IsSafeWebLink("https://miru.example.com/issues?issue=1", "secret+123/abc") {
		t.Fatalf("expected clean https link safe")
	}
	if IsSafeWebLink("https://miru.example.com/?key=secret%2B123%2Fabc", "secret+123/abc") {
		t.Fatalf("expected link carrying URL-escaped secret to be rejected")
	}
	if IsSafeWebLink("javascript:alert(1)") {
		t.Fatalf("expected javascript: URI to be rejected")
	}
	if Redact("failed with secret123 in header", "secret123") != "failed with [REDACTED] in header" {
		t.Fatalf("Redact did not mask secret")
	}

	for _, priv := range []string{
		"127.0.0.1", "10.0.0.5", "100.64.1.2", "::1",
		"0.0.0.1", "240.0.0.1", "192.0.2.10", "64:ff9b::127.0.0.1", "2002:7f00:0001::1", "2001:db8::1",
	} {
		if !IsPrivateAddr(netip.MustParseAddr(priv)) {
			t.Fatalf("expected %s to be classified private/reserved", priv)
		}
	}
	if IsPrivateAddr(netip.MustParseAddr("93.184.216.34")) {
		t.Fatalf("expected public IPv4 not to be classified private")
	}
}
