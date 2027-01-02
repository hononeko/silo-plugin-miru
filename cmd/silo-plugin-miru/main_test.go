package main

import (
	"testing"

	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/capability"
	sdkconfig "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/config"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/manifest"
)

func TestEmbeddedManifestIsValid(t *testing.T) {
	m, err := manifest.LoadWithChecksum(manifestJSON, "0.1.0")
	if err != nil {
		t.Fatalf("manifest.LoadWithChecksum failed: %v", err)
	}
	if err := manifest.Validate(m); err != nil {
		t.Fatalf("manifest.Validate failed: %v", err)
	}
	if err := manifest.ValidateCatalogPresentation(m, "https://github.com/hononeko/silo-plugin-miru"); err != nil {
		t.Fatalf("manifest.ValidateCatalogPresentation failed: %v", err)
	}
	if problems := manifest.SubscriptionProblems(m); len(problems) > 0 {
		t.Fatalf("manifest.SubscriptionProblems returned unexpected problems: %v", problems)
	}
	if m.GetPluginId() != "hononeko.miru" {
		t.Fatalf("plugin_id = %q, want hononeko.miru", m.GetPluginId())
	}
	if m.GetStayRunning() {
		t.Fatalf("stay_running = true, want false")
	}

	var foundTracker, foundEvents bool
	for _, capDesc := range m.GetCapabilities() {
		switch capDesc.GetType() {
		case capability.IssueTracker:
			foundTracker = true
			it := capDesc.GetIssueTracker()
			if it == nil {
				t.Fatalf("issue_tracker descriptor is nil")
			}
			if !it.GetRelaysMessages() || !it.GetReportsStatusGenerations() || !it.GetMatchesReportersByEmail() {
				t.Fatalf("unexpected issue_tracker flags: relays=%v gens=%v email=%v",
					it.GetRelaysMessages(), it.GetReportsStatusGenerations(), it.GetMatchesReportersByEmail())
			}
			if len(capDesc.GetConfigSchema()) != 1 {
				t.Fatalf("issue_tracker config_schema len = %d, want 1", len(capDesc.GetConfigSchema()))
			}
		case capability.EventConsumer:
			foundEvents = true
			if len(capDesc.GetSubscriptions()) != 7 {
				t.Fatalf("event_consumer subscriptions len = %d, want 7", len(capDesc.GetSubscriptions()))
			}
		}
	}
	if !foundTracker || !foundEvents {
		t.Fatalf("expected both issue_tracker.v1 and event_consumer.v1 capabilities (tracker=%v, events=%v)", foundTracker, foundEvents)
	}
	if len(m.GetGlobalConfigSchema()) != 1 || !m.GetGlobalConfigSchema()[0].GetCheckBeforeSave() {
		t.Fatalf("expected global_config_schema[0] with check_before_save=true")
	}

	if got := effectiveVersion("", manifestJSON); got != "0.1.0" {
		t.Fatalf("effectiveVersion(empty) = %q, want 0.1.0", got)
	}
	if got := effectiveVersion("1.2.3", manifestJSON); got != "1.2.3" {
		t.Fatalf("effectiveVersion(1.2.3) = %q, want 1.2.3", got)
	}

	// Verify event_push JSON Schema with Silo SDK's real validator.
	if err := sdkconfig.ValidateManifestGlobalValue(m, "event_push", map[string]any{"enabled": false}); err != nil {
		t.Fatalf("disabled event_push should pass schema validation: %v", err)
	}
	if err := sdkconfig.ValidateManifestGlobalValue(m, "event_push", map[string]any{"enabled": true}); err == nil {
		t.Fatalf("incomplete enabled event_push must fail schema validation")
	}
	validEventPush := map[string]any{
		"enabled":             true,
		"miru_base_url":       "http://miru:8080",
		"endpoint_id":         "123e4567-e89b-42d3-a456-426614174000",
		"webhook_secret":      "synthetic-schema-fixture",
		"auth_mode":           "hmac_sha256",
		"push_catalog_events": true,
		"push_session_events": false,
		"allow_private_urls":  true,
	}
	if err := sdkconfig.ValidateManifestGlobalValue(m, "event_push", validEventPush); err != nil {
		t.Fatalf("valid enabled event_push failed schema validation: %v", err)
	}
}
