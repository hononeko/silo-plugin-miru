// Package events implements Silo's event_consumer.v1 and ConfigurationChecks
// gRPC services, forwarding compact, signed wakeup nudges to Miru's ADR-006
// inbound webhook receiver.
package events

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/go-hclog"
	"google.golang.org/protobuf/types/known/structpb"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	sdkevents "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/events"

	"github.com/hononeko/silo-plugin-miru/internal/config"
	"github.com/hononeko/silo-plugin-miru/internal/miruclient"
)

const eventSourceName = "silo-plugin-miru"

// Pusher is the narrow subset of *miruclient.Client needed by the event bridge.
type Pusher interface {
	PushEvent(ctx context.Context, ep miruclient.Endpoint, payload miruclient.InboundEventPayload) error
	TestEventPush(ctx context.Context, ep miruclient.Endpoint, payload miruclient.InboundEventPayload) (miruclient.InboundWebhookReceiptResponse, error)
}

// Server serves EventConsumer and ConfigurationChecks for global event_push config.
type Server struct {
	pluginv1.UnimplementedEventConsumerServer
	pluginv1.UnimplementedConfigurationChecksServer

	pusher        Pusher
	pluginVersion string
	logger        hclog.Logger
	now           func() time.Time

	mu       sync.RWMutex
	settings config.EventPushSettings
}

// NewServer creates a stateless event push bridge and configuration checker.
func NewServer(pusher Pusher, pluginVersion string, logger hclog.Logger) *Server {
	if logger == nil {
		logger = hclog.NewNullLogger()
	}
	return &Server{
		pusher:        pusher,
		pluginVersion: strings.TrimSpace(pluginVersion),
		logger:        logger,
		now:           time.Now,
		settings:      config.ParseEventPushConfig(nil),
	}
}

// Configure stores the plugin's saved global event_push settings.
// Always returns nil so fresh installs with empty config start cleanly, while
// logging a redacted warning if an enabled configuration is incomplete/invalid.
func (s *Server) Configure(_ context.Context, entries []*pluginv1.ConfigEntry) error {
	parsed := config.ParseEventPushConfig(entries)
	if parsed.Enabled && !parsed.Valid() {
		s.logger.Warn("saved Miru event_push configuration is invalid; outgoing events will be dropped until fixed",
			"reason", firstEventValidationMessage(parsed),
		)
	}
	s.mu.Lock()
	s.settings = parsed
	s.mu.Unlock()
	return nil
}

// TestConfiguration validates staged event_push settings and, when enabled,
// sends a signed test ping to Miru's ADR-006 inbound webhook endpoint and
// verifies HTTP 200 OK with Miru's test_ping receipt.
func (s *Server) TestConfiguration(ctx context.Context, req *pluginv1.TestConfigurationRequest) (*pluginv1.TestConfigurationResponse, error) {
	if edited := strings.TrimSpace(req.GetEditedKey()); edited != "" && edited != config.EventPushConfigKey {
		return &pluginv1.TestConfigurationResponse{Ok: true}, nil
	}

	staged := config.ParseEventPushConfig(req.GetConfig())
	if !staged.Valid() {
		return &pluginv1.TestConfigurationResponse{
			Ok:          false,
			Message:     firstEventValidationMessage(staged),
			FieldErrors: staged.FieldErrors,
		}, nil
	}
	if !staged.Enabled {
		return &pluginv1.TestConfigurationResponse{Ok: true}, nil
	}

	payload := miruclient.InboundEventPayload{
		Event:         "ping",
		Test:          true,
		Source:        eventSourceName,
		PluginVersion: s.pluginVersion,
		OccurredAt:    s.now().UTC().Format(time.RFC3339),
	}
	if _, err := s.pusher.TestEventPush(ctx, eventEndpointOf(staged), payload); err != nil {
		return &pluginv1.TestConfigurationResponse{
			Ok:      false,
			Message: mapConfigTestError(err, staged.WebhookSecret),
		}, nil
	}
	return &pluginv1.TestConfigurationResponse{Ok: true}, nil
}

// HandleEvent receives projected Silo catalog/scan/session events and pushes
// compact, signed wakeup nudges into Miru.
func (s *Server) HandleEvent(ctx context.Context, req *pluginv1.HandleEventRequest) (*pluginv1.HandleEventResponse, error) {
	s.mu.RLock()
	cfg := s.settings
	s.mu.RUnlock()

	if !cfg.Enabled || !cfg.Valid() {
		return &pluginv1.HandleEventResponse{}, nil
	}

	eventName := strings.TrimSpace(req.GetEventName())
	if !shouldForwardEvent(eventName, cfg) {
		return &pluginv1.HandleEventResponse{}, nil
	}

	payload := miruclient.InboundEventPayload{
		Event:         eventName,
		EventID:       strings.TrimSpace(req.GetEventId()),
		Source:        eventSourceName,
		PluginVersion: s.pluginVersion,
		OccurredAt:    s.now().UTC().Format(time.RFC3339),
		Data:          projectEventData(eventName, req.GetPayload()),
	}

	err := s.pusher.PushEvent(ctx, eventEndpointOf(cfg), payload)
	if err == nil {
		return &pluginv1.HandleEventResponse{}, nil
	}

	var httpErr *miruclient.HTTPError
	if errors.As(err, &httpErr) && isPermanentEventError(httpErr.StatusCode) {
		// Drop permanent configuration errors instead of saturating Silo's shared event workers.
		s.logger.Warn("dropping Silo event push after permanent Miru HTTP response",
			"event", eventName,
			"status", httpErr.StatusCode,
			"detail", config.Redact(httpErr.Detail, cfg.WebhookSecret),
		)
		return &pluginv1.HandleEventResponse{}, nil
	}

	// Transient 429/5xx/network error: return error so Silo's outbox retries with backoff.
	return nil, errors.New(config.Redact(err.Error(), cfg.WebhookSecret))
}

func eventEndpointOf(cfg config.EventPushSettings) miruclient.Endpoint {
	return miruclient.Endpoint{
		BaseURL:          cfg.MiruBaseURL,
		EndpointID:       cfg.EndpointID,
		Secret:           cfg.WebhookSecret,
		AuthMode:         cfg.AuthMode,
		AllowPrivateURLs: cfg.AllowPrivateURLs,
	}
}

func firstEventValidationMessage(s config.EventPushSettings) string {
	if s.FormError != "" {
		return s.FormError
	}
	orderedKeys := []string{
		"miru_base_url",
		"endpoint_id",
		"webhook_secret",
		"auth_mode",
		"allow_private_urls",
		"enabled",
		"push_catalog_events",
		"push_session_events",
	}
	for _, key := range orderedKeys {
		if msg, ok := s.FieldErrors[key]; ok && msg != "" {
			return msg
		}
	}
	return "Miru event push settings are invalid."
}

func shouldForwardEvent(name string, cfg config.EventPushSettings) bool {
	switch name {
	case sdkevents.CatalogLibraryChanged, sdkevents.CatalogItemChanged, sdkevents.ScanCompleted:
		return cfg.PushCatalogEvents
	case sdkevents.SessionStarted, sdkevents.SessionPaused, sdkevents.SessionResumed, sdkevents.SessionStopped:
		return cfg.PushSessionEvents
	default:
		return false
	}
}

// projectEventData extracts only coarse routing metadata so payloads stay small
// and privacy-safe under ADR-006's 16 KiB raw-body limit.
func projectEventData(eventName string, raw *structpb.Struct) map[string]any {
	if raw == nil {
		return nil
	}
	switch eventName {
	case sdkevents.CatalogLibraryChanged:
		var ev sdkevents.LibraryChanged
		if err := sdkevents.Decode(raw, &ev); err != nil {
			return nil
		}
		out := map[string]any{}
		if ev.LibraryID != "" {
			out["library_id"] = ev.LibraryID
		}
		if ev.Reason != "" {
			out["reason"] = ev.Reason
		}
		return nonEmptyMap(out)

	case sdkevents.CatalogItemChanged:
		var ev sdkevents.ItemChanged
		if err := sdkevents.Decode(raw, &ev); err != nil {
			return nil
		}
		out := map[string]any{}
		if ev.LibraryID != "" {
			out["library_id"] = ev.LibraryID
		}
		if ev.ContentID != "" {
			out["content_id"] = ev.ContentID
		}
		if ev.Change != "" {
			out["change"] = ev.Change
		}
		return nonEmptyMap(out)

	case sdkevents.ScanCompleted:
		var ev sdkevents.ScanEvent
		if err := sdkevents.Decode(raw, &ev); err != nil {
			return nil
		}
		out := map[string]any{}
		if ev.LibraryID != "" {
			out["library_id"] = ev.LibraryID
		}
		if ev.Status != "" {
			out["status"] = ev.Status
		}
		return nonEmptyMap(out)

	case sdkevents.SessionStarted, sdkevents.SessionPaused, sdkevents.SessionResumed, sdkevents.SessionStopped:
		var ev sdkevents.SessionEvent
		if err := sdkevents.Decode(raw, &ev); err != nil {
			return nil
		}
		out := map[string]any{}
		if ev.SessionID != "" {
			out["session_id"] = ev.SessionID
		}
		if ev.State != "" {
			out["state"] = ev.State
		}
		if ev.Seq > 0 {
			out["seq"] = ev.Seq
		}
		return nonEmptyMap(out)

	default:
		return nil
	}
}

func nonEmptyMap(m map[string]any) map[string]any {
	if len(m) == 0 {
		return nil
	}
	return m
}

func isPermanentEventError(code int) bool {
	if code >= 300 && code < 400 {
		return true
	}
	return code == http.StatusBadRequest ||
		code == http.StatusUnauthorized ||
		code == http.StatusForbidden ||
		code == http.StatusMethodNotAllowed ||
		code == http.StatusRequestEntityTooLarge ||
		code == http.StatusUnsupportedMediaType
}

func mapConfigTestError(err error, secret string) string {
	var httpErr *miruclient.HTTPError
	if !errors.As(err, &httpErr) {
		msg := config.Redact(strings.TrimSpace(err.Error()), secret)
		if strings.Contains(msg, "test ping") || strings.Contains(msg, "empty JSON") || strings.Contains(msg, "decode Miru response") {
			return "The target URL did not return a valid Miru inbound webhook test_ping response. Verify the Miru Base URL and endpoint ID."
		}
		return "Could not reach Miru. Check the Miru Base URL and network connectivity."
	}
	if httpErr.StatusCode >= 300 && httpErr.StatusCode < 400 {
		return "Miru returned an HTTP redirect, which is not followed for webhook credentials. Update the Miru Base URL to its final scheme and host."
	}
	switch httpErr.StatusCode {
	case http.StatusUnauthorized:
		return "Miru rejected the webhook secret or signature. Verify endpoint ID, secret, and auth mode (silo_v1 endpoints are not compatible; use miru_v1 or bearer_token)."
	case http.StatusForbidden:
		return "Miru denied access to this inbound webhook endpoint."
	case http.StatusNotFound:
		return "Miru inbound webhook endpoint was not found. Verify the Miru Base URL and endpoint ID."
	case http.StatusTooManyRequests:
		return "Miru rate-limited the connection check. Try again in a moment."
	default:
		if httpErr.Detail != "" {
			return config.Redact(httpErr.Detail, secret)
		}
		return "Miru returned an unexpected error during the connection check."
	}
}
