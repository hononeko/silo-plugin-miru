package events

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/structpb"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	sdkevents "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/events"

	"github.com/hononeko/silo-plugin-miru/internal/config"
	"github.com/hononeko/silo-plugin-miru/internal/miruclient"
)

const testEventsEndpoint = "123e4567-e89b-42d3-a456-426614174000"

var testEventsToken = "synthetic-events-fixture-456"

func eventEntries(t *testing.T, baseURL string, enabled, catalog, session bool) []*pluginv1.ConfigEntry {
	t.Helper()
	val, err := structpb.NewStruct(map[string]any{
		"enabled":             enabled,
		"miru_base_url":       baseURL,
		"endpoint_id":         testEventsEndpoint,
		"webhook_secret":      testEventsToken,
		"auth_mode":           string(config.AuthModeHMACSHA256),
		"push_catalog_events": catalog,
		"push_session_events": session,
		"allow_private_urls":  true,
	})
	if err != nil {
		t.Fatalf("NewStruct: %v", err)
	}
	return []*pluginv1.ConfigEntry{{
		Key:   config.EventPushConfigKey,
		Value: val,
	}}
}

func TestConfigurationChecksPingAndValidation(t *testing.T) {
	var hits atomic.Int32
	var lastPayload miruclient.InboundEventPayload

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &lastPayload)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"test_ping","endpointId":"` + testEventsEndpoint + `","topics":[],"relayed":false}`))
	}))
	defer srv.Close()

	s := NewServer(miruclient.NewWithHTTPClient("0.1.0", srv.Client(), time.Now), "0.1.0", nil)
	ctx := context.Background()

	// Disabled config passes with zero network calls.
	disabledResp, err := s.TestConfiguration(ctx, &pluginv1.TestConfigurationRequest{
		EditedKey: config.EventPushConfigKey,
		Config:    eventEntries(t, srv.URL, false, true, true),
	})
	if err != nil || !disabledResp.GetOk() || hits.Load() != 0 {
		t.Fatalf("disabled TestConfiguration unexpected: (%+v, %v, hits=%d)", disabledResp, err, hits.Load())
	}

	// Enabled config sends signed ping with test=true.
	okResp, err := s.TestConfiguration(ctx, &pluginv1.TestConfigurationRequest{
		EditedKey:  config.EventPushConfigKey,
		BeforeSave: true,
		Config:     eventEntries(t, srv.URL, true, true, true),
	})
	if err != nil || !okResp.GetOk() || hits.Load() != 1 {
		t.Fatalf("enabled TestConfiguration failed: (%+v, %v, hits=%d)", okResp, err, hits.Load())
	}
	if lastPayload.Event != "ping" || !lastPayload.Test {
		t.Fatalf("unexpected ping payload: %+v", lastPayload)
	}

	// Invalid staged config fails with concrete message AND field errors without network call.
	badVal, _ := structpb.NewStruct(map[string]any{"enabled": true})
	badResp, err := s.TestConfiguration(ctx, &pluginv1.TestConfigurationRequest{
		EditedKey: config.EventPushConfigKey,
		Config:    []*pluginv1.ConfigEntry{{Key: config.EventPushConfigKey, Value: badVal}},
	})
	if err != nil || badResp.GetOk() || len(badResp.GetFieldErrors()) == 0 || !strings.Contains(strings.ToLower(badResp.GetMessage()), "base url") || hits.Load() != 1 {
		t.Fatalf("expected invalid staged config concrete message + field errors, got (%+v, %v, hits=%d)", badResp, err, hits.Load())
	}
}

func TestHandleEventForwardingFilteringAndRetrySemantics(t *testing.T) {
	var statusCode atomic.Int32
	statusCode.Store(http.StatusAccepted)
	var received []miruclient.InboundEventPayload

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var p miruclient.InboundEventPayload
		_ = json.Unmarshal(body, &p)
		received = append(received, p)
		w.WriteHeader(int(statusCode.Load()))
	}))
	defer srv.Close()

	s := NewServer(miruclient.NewWithHTTPClient("0.1.0", srv.Client(), time.Now), "0.1.0", nil)
	ctx := context.Background()

	// Fresh unconfigured server ignores events cleanly.
	if _, err := s.HandleEvent(ctx, &pluginv1.HandleEventRequest{EventName: sdkevents.CatalogLibraryChanged}); err != nil {
		t.Fatalf("unconfigured HandleEvent should return nil, got %v", err)
	}

	// Configure with catalog enabled, session disabled.
	if err := s.Configure(ctx, eventEntries(t, srv.URL, true, true, false)); err != nil {
		t.Fatalf("Configure failed: %v", err)
	}

	libPayload, _ := structpb.NewStruct(map[string]any{"library_id": "lib-1", "reason": "scan"})
	if _, err := s.HandleEvent(ctx, &pluginv1.HandleEventRequest{
		EventName: sdkevents.CatalogLibraryChanged,
		EventId:   "evt-1",
		Payload:   libPayload,
	}); err != nil {
		t.Fatalf("HandleEvent catalog failed: %v", err)
	}
	if len(received) != 1 || received[0].Event != sdkevents.CatalogLibraryChanged || received[0].EventID != "evt-1" || received[0].Data["library_id"] != "lib-1" {
		t.Fatalf("unexpected catalog event payload: %+v", received)
	}

	// Session event skipped while push_session_events=false.
	if _, err := s.HandleEvent(ctx, &pluginv1.HandleEventRequest{EventName: sdkevents.SessionStopped}); err != nil {
		t.Fatalf("skipped session event should return nil, got %v", err)
	}
	if len(received) != 1 {
		t.Fatalf("expected session event to be skipped, got %d deliveries", len(received))
	}

	// Enable session events and verify minimal session projection.
	_ = s.Configure(ctx, eventEntries(t, srv.URL, true, true, true))
	sessPayload, _ := structpb.NewStruct(map[string]any{
		"session_id": "sess-9",
		"state":      "stopped",
		"seq":        4,
	})
	if _, err := s.HandleEvent(ctx, &pluginv1.HandleEventRequest{
		EventName: sdkevents.SessionStopped,
		EventId:   "evt-2",
		Payload:   sessPayload,
	}); err != nil {
		t.Fatalf("HandleEvent session failed: %v", err)
	}
	if len(received) != 2 || received[1].Data["session_id"] != "sess-9" || received[1].Data["state"] != "stopped" {
		t.Fatalf("unexpected session event payload: %+v", received)
	}

	// Permanent 401, 302 redirect, and 405 drop cleanly (nil error so Silo doesn't burn shared workers).
	for _, permCode := range []int32{http.StatusUnauthorized, http.StatusFound, http.StatusMethodNotAllowed} {
		statusCode.Store(permCode)
		if _, err := s.HandleEvent(ctx, &pluginv1.HandleEventRequest{EventName: sdkevents.ScanCompleted, EventId: "evt-perm"}); err != nil {
			t.Fatalf("permanent HTTP %d should drop cleanly, got %v", permCode, err)
		}
	}

	// Transient 503 returns error so Silo outbox retries with backoff.
	statusCode.Store(http.StatusServiceUnavailable)
	if _, err := s.HandleEvent(ctx, &pluginv1.HandleEventRequest{EventName: sdkevents.ScanCompleted, EventId: "evt-4"}); err == nil {
		t.Fatalf("transient 503 must return error for outbox retry")
	}

	// catalog.item.changed, scan.completed with payload, and unknown events.
	statusCode.Store(http.StatusAccepted)
	itemPayload, _ := structpb.NewStruct(map[string]any{"library_id": "lib-2", "content_id": "c-99", "change": "metadata_updated"})
	if _, err := s.HandleEvent(ctx, &pluginv1.HandleEventRequest{
		EventName: sdkevents.CatalogItemChanged,
		EventId:   "evt-5",
		Payload:   itemPayload,
	}); err != nil {
		t.Fatalf("HandleEvent item changed failed: %v", err)
	}
	scanPayload, _ := structpb.NewStruct(map[string]any{"library_id": "lib-2", "status": "completed"})
	if _, err := s.HandleEvent(ctx, &pluginv1.HandleEventRequest{
		EventName: sdkevents.ScanCompleted,
		EventId:   "evt-6",
		Payload:   scanPayload,
	}); err != nil {
		t.Fatalf("HandleEvent scan completed failed: %v", err)
	}
	// Unknown event is ignored with no delivery.
	countBeforeUnknown := len(received)
	if _, err := s.HandleEvent(ctx, &pluginv1.HandleEventRequest{EventName: "job.created", EventId: "evt-7"}); err != nil {
		t.Fatalf("unknown event should be ignored cleanly, got %v", err)
	}
	if len(received) != countBeforeUnknown {
		t.Fatalf("expected unknown event not to push to Miru")
	}
}

func TestConfigurationCheckErrorMappings(t *testing.T) {
	var code atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(int(code.Load()))
		_, _ = w.Write([]byte(`{"detail":"Error leaking ` + testEventsToken + `"}`))
	}))
	defer srv.Close()

	s := NewServer(miruclient.NewWithHTTPClient("0.1.0", srv.Client(), time.Now), "0.1.0", nil)
	ctx := context.Background()

	// Unrelated edited_key succeeds immediately.
	otherResp, err := s.TestConfiguration(ctx, &pluginv1.TestConfigurationRequest{EditedKey: "other_key"})
	if err != nil || !otherResp.GetOk() {
		t.Fatalf("unrelated edited_key should pass, got (%+v, %v)", otherResp, err)
	}

	for _, status := range []int32{http.StatusFound, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusTooManyRequests, http.StatusInternalServerError} {
		code.Store(status)
		resp, testErr := s.TestConfiguration(ctx, &pluginv1.TestConfigurationRequest{
			EditedKey: config.EventPushConfigKey,
			Config:    eventEntries(t, srv.URL, true, true, true),
		})
		if testErr != nil || resp.GetOk() || resp.GetMessage() == "" {
			t.Fatalf("status %d expected ok=false with message, got (%+v, %v)", status, resp, testErr)
		}
		if strings.Contains(resp.GetMessage(), testEventsToken) {
			t.Fatalf("secret leaked in error message: %q", resp.GetMessage())
		}
	}

	// Unreachable server returns clear failure message.
	srv.Close()
	unreachableResp, err := s.TestConfiguration(ctx, &pluginv1.TestConfigurationRequest{
		EditedKey: config.EventPushConfigKey,
		Config:    eventEntries(t, srv.URL, true, true, true),
	})
	if err != nil || unreachableResp.GetOk() || unreachableResp.GetMessage() == "" {
		t.Fatalf("unreachable server expected ok=false, got (%+v, %v)", unreachableResp, err)
	}

	// Non-Miru 200 OK HTML response fails TestConfiguration cleanly.
	htmlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<html><body>Hello</body></html>`))
	}))
	defer htmlSrv.Close()
	htmlResp, err := s.TestConfiguration(ctx, &pluginv1.TestConfigurationRequest{
		EditedKey: config.EventPushConfigKey,
		Config:    eventEntries(t, htmlSrv.URL, true, true, true),
	})
	if err != nil || htmlResp.GetOk() || !strings.Contains(htmlResp.GetMessage(), "test_ping") {
		t.Fatalf("non-Miru HTML 200 expected ok=false with test_ping hint, got (%+v, %v)", htmlResp, err)
	}

	// Configure with invalid enabled config logs warning without returning error.
	badVal, _ := structpb.NewStruct(map[string]any{"enabled": true})
	if err := s.Configure(ctx, []*pluginv1.ConfigEntry{{Key: config.EventPushConfigKey, Value: badVal}}); err != nil {
		t.Fatalf("Configure invalid enabled config should return nil, got %v", err)
	}
}

func TestConcurrentConfigureAndHandleEvent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	s := NewServer(miruclient.NewWithHTTPClient("0.1.0", srv.Client(), time.Now), "0.1.0", nil)
	ctx := context.Background()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				if (idx+j)%2 == 0 {
					_ = s.Configure(ctx, eventEntries(t, srv.URL, j%3 != 0, true, true))
				} else {
					_, _ = s.HandleEvent(ctx, &pluginv1.HandleEventRequest{
						EventId:   "evt-race",
						EventName: sdkevents.CatalogLibraryChanged,
					})
				}
			}
		}(i)
	}
	wg.Wait()
}
