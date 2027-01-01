package main

import (
	"testing"

	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/capability"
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
}
