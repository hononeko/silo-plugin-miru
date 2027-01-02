// Command silo-plugin-miru is the optional Silo companion plugin for Miru,
// providing bidirectional issue tracking (issue_tracker.v1 + IssueTrackerMessages)
// and real-time catalog/session event push (event_consumer.v1 + ConfigurationChecks).
package main

import (
	_ "embed"
	"encoding/json"
	"os"
	"strings"

	"github.com/hashicorp/go-hclog"

	sdkruntime "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtime"

	"github.com/hononeko/silo-plugin-miru/internal/events"
	"github.com/hononeko/silo-plugin-miru/internal/miruclient"
	"github.com/hononeko/silo-plugin-miru/internal/tracker"
)

//go:embed manifest.json
var manifestJSON []byte

// version replaces the embedded manifest version when set via -ldflags "-X main.version=...".
var version string

func effectiveVersion(buildVersion string, rawManifest []byte) string {
	if v := strings.TrimSpace(buildVersion); v != "" {
		return v
	}
	var meta struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(rawManifest, &meta) == nil {
		return strings.TrimSpace(meta.Version)
	}
	return ""
}

func main() {
	resolvedVersion := effectiveVersion(version, manifestJSON)
	logger := hclog.New(&hclog.LoggerOptions{
		Name:   "silo-plugin-miru",
		Output: os.Stderr,
		Level:  hclog.Info,
	})
	client := miruclient.New(resolvedVersion)
	trackerSrv := tracker.NewServer(client)
	eventsSrv := events.NewServer(client, resolvedVersion, logger)

	sdkruntime.ServeManifestWithOptions(
		manifestJSON,
		resolvedVersion,
		sdkruntime.CapabilityServers{
			EventConsumer: eventsSrv,
		},
		sdkruntime.WithConfigure(eventsSrv.Configure),
		sdkruntime.WithConfigurationChecks(eventsSrv),
		sdkruntime.WithIssueTracker(trackerSrv),
		sdkruntime.WithIssueTrackerMessages(trackerSrv),
	)
}
