package tracker

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"

	"github.com/hononeko/silo-plugin-miru/internal/config"
	"github.com/hononeko/silo-plugin-miru/internal/miruclient"
)

const testTrackerEndpoint = "123e4567-e89b-42d3-a456-426614174000"

var testTrackerToken = "synthetic-tracker-fixture-987"

func makeTrackerConn(t *testing.T, baseURL string) *pluginv1.TrackerConnection {
	t.Helper()
	cfg, err := structpb.NewStruct(map[string]any{
		"endpoint_id":        testTrackerEndpoint,
		"auth_mode":          string(config.AuthModeHMACSHA256),
		"allow_private_urls": true,
	})
	if err != nil {
		t.Fatalf("NewStruct: %v", err)
	}
	return &pluginv1.TrackerConnection{
		Id:      "conn-1",
		BaseUrl: baseURL,
		ApiKey:  testTrackerToken,
		Config:  cfg,
	}
}

func TestTrackerEndToEndLifecycleAndPrivacy(t *testing.T) {
	var capturedCreateRaw string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		base := "/api/v1/webhooks/inbound/" + testTrackerEndpoint + "/issue-tracker"
		switch {
		case r.Method == http.MethodPost && r.URL.Path == base+"/test":
			_, _ = w.Write([]byte(`{"ok":true,"message":"Connected to Home Silo","sourceType":"silo","sourceInstanceId":"srv-1"}`))
		case r.Method == http.MethodPost && r.URL.Path == base+"/issues":
			body, _ := io.ReadAll(r.Body)
			capturedCreateRaw = string(body)
			_, _ = w.Write([]byte(`{"outcome":"created","externalId":"miru-iss-1","externalUrl":"https://miru.example.com/issues?issue=miru-iss-1","status":"open"}`))
		case r.Method == http.MethodPost && r.URL.Path == base+"/issues/find":
			_, _ = w.Write([]byte(`{"outcome":"not_found"}`))
		case r.Method == http.MethodPost && r.URL.Path == base+"/issues/batch":
			_, _ = w.Write([]byte(`{"states":[{"externalId":"miru-iss-1","outcome":"found","status":"resolved","updatedAtMs":1767312500000,"statusGeneration":3,"note":"Fixed audio ` + testTrackerToken + `"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == base+"/issues/miru-iss-1/status":
			_, _ = w.Write([]byte(`{"outcome":"done","status":"resolved"}`))
		case r.Method == http.MethodPost && r.URL.Path == base+"/issues/miru-iss-1/messages":
			_, _ = w.Write([]byte(`{"outcome":"posted","externalMessageId":"ext-msg-1"}`))
		case r.Method == http.MethodGet && r.URL.Path == base+"/issues/miru-iss-1/messages":
			_, _ = w.Write([]byte(`{"outcome":"ok","nextCursor":"12","messages":[{"externalMessageId":"m-1","body":"Replaced file","createdAtMs":1767312600000,"authorLabel":"Admin","reporterVisible":true}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	server := NewServer(miruclient.NewWithHTTPClient("0.1.0", srv.Client(), time.Now))
	conn := makeTrackerConn(t, srv.URL)
	ctx := context.Background()

	// Validate
	valResp, err := server.Validate(ctx, &pluginv1.ValidateTrackerConnectionRequest{
		CapabilityId: config.CapabilityIssueTracker,
		Connection:   conn,
	})
	if err != nil || valResp.GetFormError() != "" || len(valResp.GetFieldErrors()) > 0 || valResp.GetTrackerNamespace() == "" {
		t.Fatalf("Validate failed: (%+v, %v)", valResp, err)
	}

	// TestConnection
	testResp, err := server.TestConnection(ctx, &pluginv1.TestTrackerConnectionRequest{
		CapabilityId: config.CapabilityIssueTracker,
		Connection:   conn,
	})
	if err != nil || !testResp.GetOk() {
		t.Fatalf("TestConnection failed: (%+v, %v)", testResp, err)
	}

	// CreateIssue — verify LibraryRoot is NEVER leaked!
	season := int32(1)
	episode := int32(2)
	createResp, err := server.CreateIssue(ctx, &pluginv1.CreateTrackerIssueRequest{
		CapabilityId: config.CapabilityIssueTracker,
		Connection:   conn,
		Issue: &pluginv1.TrackerIssue{
			SiloIssueId:   "silo-42",
			FilingRef:     "ref-42",
			TargetKind:    "episode",
			Title:         "Severance",
			Year:          2022,
			Ids:           map[string]string{"tmdb": "95396"},
			SeasonNumber:  &season,
			EpisodeNumber: &episode,
			Category:      "audio",
			VersionLabel:  "2160p HDR",
			Version: &pluginv1.TrackerVersion{
				Resolution:   "2160p",
				Width:        3840,
				Height:       2160,
				DynamicRange: "hdr10",
				VideoCodec:   "hevc",
				LibraryId:    "lib-tv",
				LibraryName:  "TV Shows",
				LibraryRoot:  "/mnt/secret-nas-path/tv",
			},
			Message:   "Audio out of sync",
			Reporter:  &pluginv1.TrackerReporter{DisplayName: "Alice", Email: "alice@example.com"},
			CreatedAt: timestamppb.New(time.Unix(1767312000, 0)),
		},
	})
	if err != nil || createResp.GetOutcome() != outcomeCreated || createResp.GetExternalId() != "miru-iss-1" {
		t.Fatalf("CreateIssue failed: (%+v, %v)", createResp, err)
	}
	if strings.Contains(capturedCreateRaw, "/mnt/secret-nas-path") ||
		strings.Contains(capturedCreateRaw, "library_root") ||
		strings.Contains(capturedCreateRaw, "libraryRoot") ||
		strings.Contains(capturedCreateRaw, "lib-tv") ||
		strings.Contains(capturedCreateRaw, "TV Shows") {
		t.Fatalf("CreateIssue leaked library_root or library_id/library_name into payload: %s", capturedCreateRaw)
	}

	// FindIssue
	findResp, err := server.FindIssue(ctx, &pluginv1.FindTrackerIssueRequest{
		CapabilityId: config.CapabilityIssueTracker,
		Connection:   conn,
		Issue:        &pluginv1.TrackerIssue{SiloIssueId: "silo-99", FilingRef: "ref-99"},
	})
	if err != nil || findResp.GetOutcome() != outcomeNotFound {
		t.Fatalf("FindIssue failed: (%+v, %v)", findResp, err)
	}

	// GetIssues — includes status_generation, redacts secrets in notes, marks omitted IDs error per proto
	batchResp, err := server.GetIssues(ctx, &pluginv1.GetTrackerIssuesRequest{
		CapabilityId: config.CapabilityIssueTracker,
		Connection:   conn,
		ExternalIds:  []string{"miru-iss-1", "miru-omitted"},
	})
	if err != nil || len(batchResp.GetStates()) != 2 {
		t.Fatalf("GetIssues failed: (%+v, %v)", batchResp, err)
	}
	st0, st1 := batchResp.GetStates()[0], batchResp.GetStates()[1]
	if st0.GetOutcome() != outcomeFound || st0.GetStatus() != "resolved" || st0.GetStatusGeneration() != 3 {
		t.Fatalf("unexpected first state: %+v", st0)
	}
	if strings.Contains(st0.GetNote(), testTrackerToken) {
		t.Fatalf("secret leaked in state note: %q", st0.GetNote())
	}
	if st1.GetOutcome() != outcomeError {
		t.Fatalf("expected omitted ID outcome=error, got %+v", st1)
	}

	// SetIssueStatus
	setResp, err := server.SetIssueStatus(ctx, &pluginv1.SetTrackerIssueStatusRequest{
		CapabilityId: config.CapabilityIssueTracker,
		Connection:   conn,
		ExternalId:   "miru-iss-1",
		Status:       "resolved",
		Generation:   4,
		OperationId:  "silo-42:4",
	})
	if err != nil || setResp.GetOutcome() != outcomeDone || setResp.GetStatus() != "resolved" {
		t.Fatalf("SetIssueStatus failed: (%+v, %v)", setResp, err)
	}

	// PostMessage
	postResp, err := server.PostMessage(ctx, &pluginv1.PostTrackerMessageRequest{
		CapabilityId: config.CapabilityIssueTracker,
		Connection:   conn,
		ExternalId:   "miru-iss-1",
		Message: &pluginv1.TrackerMessage{
			SiloMessageId:     "silo-m-1",
			Seq:               1,
			AuthorRole:        "reporter",
			AuthorDisplayName: "Alice",
			Body:              "Still broken",
			CreatedAt:         timestamppb.New(time.Unix(1767312100, 0)),
		},
	})
	if err != nil || postResp.GetOutcome() != outcomePosted || postResp.GetExternalMessageId() != "ext-msg-1" {
		t.Fatalf("PostMessage failed: (%+v, %v)", postResp, err)
	}

	// GetMessages
	getMsgResp, err := server.GetMessages(ctx, &pluginv1.GetTrackerMessagesRequest{
		CapabilityId: config.CapabilityIssueTracker,
		Connection:   conn,
		ExternalId:   "miru-iss-1",
		Cursor:       "0",
		Limit:        500, // clamped to 100
	})
	if err != nil || getMsgResp.GetOutcome() != outcomeOK || getMsgResp.GetNextCursor() != "12" || len(getMsgResp.GetMessages()) != 1 {
		t.Fatalf("GetMessages failed: (%+v, %v)", getMsgResp, err)
	}
	if !getMsgResp.GetMessages()[0].GetReporterVisible() || getMsgResp.GetMessages()[0].GetAuthorLabel() != "Admin" {
		t.Fatalf("unexpected inbound message: %+v", getMsgResp.GetMessages()[0])
	}
}

func TestTrackerErrorSemanticsAndNothingFiled(t *testing.T) {
	statusCode := http.StatusUnauthorized
	responseBody := `{"detail":"Invalid webhook credentials"}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(statusCode)
		_, _ = w.Write([]byte(responseBody))
	}))
	defer srv.Close()

	server := NewServer(miruclient.NewWithHTTPClient("0.1.0", srv.Client(), time.Now))
	conn := makeTrackerConn(t, srv.URL)
	ctx := context.Background()

	// 401 on CreateIssue -> retry + nothing_filed=true
	r401, _ := server.CreateIssue(ctx, &pluginv1.CreateTrackerIssueRequest{
		Connection: conn,
		Issue:      &pluginv1.TrackerIssue{SiloIssueId: "s-1"},
	})
	if r401.GetOutcome() != outcomeRetry || !r401.GetNothingFiled() {
		t.Fatalf("401 expected retry+nothing_filed=true, got %+v", r401)
	}

	// 409 (feature disabled) -> retry + 300s + nothing_filed=true
	statusCode = http.StatusConflict
	r409, _ := server.CreateIssue(ctx, &pluginv1.CreateTrackerIssueRequest{
		Connection: conn,
		Issue:      &pluginv1.TrackerIssue{SiloIssueId: "s-1"},
	})
	if r409.GetOutcome() != outcomeRetry || r409.GetRetryAfterSeconds() != disabledRetrySecs || !r409.GetNothingFiled() {
		t.Fatalf("409 expected retry+300s+nothing_filed=true, got %+v", r409)
	}

	// 400 on CreateIssue -> held + nothing_filed=true; on PostMessage -> rejected
	statusCode = http.StatusBadRequest
	r400, _ := server.CreateIssue(ctx, &pluginv1.CreateTrackerIssueRequest{
		Connection: conn,
		Issue:      &pluginv1.TrackerIssue{SiloIssueId: "s-1"},
	})
	if r400.GetOutcome() != outcomeHeld || !r400.GetNothingFiled() {
		t.Fatalf("400 CreateIssue expected held+nothing_filed=true, got %+v", r400)
	}
	pm400, _ := server.PostMessage(ctx, &pluginv1.PostTrackerMessageRequest{
		Connection: conn,
		ExternalId: "iss-1",
		Message:    &pluginv1.TrackerMessage{SiloMessageId: "m-1", Body: "x"},
	})
	if pm400.GetOutcome() != outcomeRejected {
		t.Fatalf("400 PostMessage expected rejected, got %+v", pm400)
	}

	// 500 on CreateIssue -> retry + nothing_filed=false (outcome uncertain!)
	statusCode = http.StatusInternalServerError
	r500, _ := server.CreateIssue(ctx, &pluginv1.CreateTrackerIssueRequest{
		Connection: conn,
		Issue:      &pluginv1.TrackerIssue{SiloIssueId: "s-1"},
	})
	if r500.GetOutcome() != outcomeRetry || r500.GetNothingFiled() {
		t.Fatalf("500 CreateIssue expected retry+nothing_filed=false, got %+v", r500)
	}

	// FindIssue on 404 NEVER answers not_found without explicit 200 JSON (prevents false forgetting)
	statusCode = http.StatusNotFound
	responseBody = `{"detail":"Proxy route not found"}`
	find404, _ := server.FindIssue(ctx, &pluginv1.FindTrackerIssueRequest{
		Connection: conn,
		Issue:      &pluginv1.TrackerIssue{SiloIssueId: "s-1"},
	})
	if find404.GetOutcome() != outcomeRetry {
		t.Fatalf("FindIssue on HTTP 404 must return retry, got %+v", find404)
	}

	// SetIssueStatus on plain proxy 404 returns retry, while explicit JSON outcome=missing returns missing
	set404, _ := server.SetIssueStatus(ctx, &pluginv1.SetTrackerIssueStatusRequest{
		Connection: conn,
		ExternalId: "iss-1",
		Status:     "resolved",
	})
	if set404.GetOutcome() != outcomeRetry {
		t.Fatalf("SetIssueStatus on proxy 404 must return retry, got %+v", set404)
	}

	raw, _ := json.Marshal(map[string]string{"outcome": "missing"})
	responseBody = string(raw)
	setMissing, _ := server.SetIssueStatus(ctx, &pluginv1.SetTrackerIssueStatusRequest{
		Connection: conn,
		ExternalId: "iss-1",
		Status:     "resolved",
	})
	if setMissing.GetOutcome() != outcomeMissing {
		t.Fatalf("SetIssueStatus on explicit missing 404 expected missing, got %+v", setMissing)
	}

	// TestConnection maps every HTTP error cleanly without leaking secrets.
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusConflict, http.StatusNotFound, http.StatusTooManyRequests, http.StatusServiceUnavailable, http.StatusBadGateway} {
		statusCode = code
		responseBody = `{"detail":"Error ` + testTrackerToken + `"}`
		tr, _ := server.TestConnection(ctx, &pluginv1.TestTrackerConnectionRequest{Connection: conn})
		if tr.GetOk() || tr.GetMessage() == "" || strings.Contains(tr.GetMessage(), testTrackerToken) {
			t.Fatalf("TestConnection status %d unexpected: %+v", code, tr)
		}
	}

	// 503 on CreateIssue: proxy 503 sets nothing_filed=false; Miru leader-only 503 sets nothing_filed=true.
	statusCode = http.StatusServiceUnavailable
	responseBody = `{"detail":"Upstream gateway timeout"}`
	r503Proxy, _ := server.CreateIssue(ctx, &pluginv1.CreateTrackerIssueRequest{
		Connection: conn,
		Issue:      &pluginv1.TrackerIssue{SiloIssueId: "s-1"},
	})
	if r503Proxy.GetOutcome() != outcomeRetry || r503Proxy.GetRetryAfterSeconds() != defaultRetrySecs || r503Proxy.GetNothingFiled() {
		t.Fatalf("proxy 503 CreateIssue expected nothing_filed=false, got %+v", r503Proxy)
	}

	responseBody = `{"detail":"Native issue tracker writes are only accepted by the active leader instance."}`
	r503Leader, _ := server.CreateIssue(ctx, &pluginv1.CreateTrackerIssueRequest{
		Connection: conn,
		Issue:      &pluginv1.TrackerIssue{SiloIssueId: "s-1"},
	})
	if r503Leader.GetOutcome() != outcomeRetry || !r503Leader.GetNothingFiled() {
		t.Fatalf("leader-only 503 CreateIssue expected nothing_filed=true, got %+v", r503Leader)
	}

	// 302 redirect on CreateIssue -> retry + nothing_filed=true + clear message
	statusCode = http.StatusFound
	responseBody = ``
	r302, _ := server.CreateIssue(ctx, &pluginv1.CreateTrackerIssueRequest{
		Connection: conn,
		Issue:      &pluginv1.TrackerIssue{SiloIssueId: "s-1"},
	})
	if r302.GetOutcome() != outcomeRetry || !r302.GetNothingFiled() || !strings.Contains(strings.ToLower(r302.GetMessage()), "redirect") {
		t.Fatalf("302 CreateIssue unexpected: %+v", r302)
	}

	// Invalid capability_id & invalid connection guards across RPCs.
	if v, _ := server.Validate(ctx, &pluginv1.ValidateTrackerConnectionRequest{CapabilityId: "other"}); v.GetFormError() == "" {
		t.Fatalf("expected unknown capability_id to fail Validate")
	}
	if tr, _ := server.TestConnection(ctx, &pluginv1.TestTrackerConnectionRequest{Connection: nil}); tr.GetOk() {
		t.Fatalf("expected nil connection to fail TestConnection")
	}
	if gs, _ := server.GetIssues(ctx, &pluginv1.GetTrackerIssuesRequest{Connection: nil, ExternalIds: []string{"a", "b"}}); len(gs.GetStates()) != 2 || gs.GetStates()[0].GetOutcome() != outcomeError {
		t.Fatalf("expected invalid connection GetIssues to mark all error, got %+v", gs)
	}
	// Path-traversal external_ids are rejected before reaching HTTP.
	for _, badExt := range []string{"", ".", "..", "a/b", "a\\b", "bad\x00id"} {
		if gm, _ := server.GetMessages(ctx, &pluginv1.GetTrackerMessagesRequest{Connection: conn, ExternalId: badExt}); gm.GetOutcome() != outcomeMissing {
			t.Fatalf("expected bad external_id %q GetMessages -> missing, got %+v", badExt, gm)
		}
		if ss, _ := server.SetIssueStatus(ctx, &pluginv1.SetTrackerIssueStatusRequest{Connection: conn, ExternalId: badExt}); ss.GetOutcome() != outcomeMissing {
			t.Fatalf("expected bad external_id %q SetIssueStatus -> missing, got %+v", badExt, ss)
		}
		if pm, _ := server.PostMessage(ctx, &pluginv1.PostTrackerMessageRequest{Connection: conn, ExternalId: badExt}); pm.GetOutcome() != outcomeMissing {
			t.Fatalf("expected bad external_id %q PostMessage -> missing, got %+v", badExt, pm)
		}
	}

	// Closed server triggers transport error path (nothing_filed=false on CreateIssue).
	srv.Close()
	netResp, _ := server.CreateIssue(ctx, &pluginv1.CreateTrackerIssueRequest{
		Connection: conn,
		Issue:      &pluginv1.TrackerIssue{SiloIssueId: "s-net"},
	})
	if netResp.GetOutcome() != outcomeRetry || netResp.GetNothingFiled() {
		t.Fatalf("network error CreateIssue expected retry+nothing_filed=false, got %+v", netResp)
	}
	if gs, _ := server.GetIssues(ctx, &pluginv1.GetTrackerIssuesRequest{Connection: conn, ExternalIds: []string{"x"}}); len(gs.GetStates()) != 1 || gs.GetStates()[0].GetOutcome() != outcomeError {
		t.Fatalf("network error GetIssues expected error state, got %+v", gs)
	}
}

func TestSanitizeUTF16BoundsAndPreservesSiloFooter(t *testing.T) {
	// Realistic composed Silo message > 2000 UTF-16 units with emoji (surrogate pairs) and control chars.
	longEmoji := strings.Repeat("🎬", 1100) // 2200 UTF-16 code units!
	composed := "Audio problem\x07\n" + longEmoji + "\nSilo issue iss-999"
	bounded := sanitizeTrackerIssueMessage(composed, maxMessageUTF16)

	if utf16Len(bounded) > maxMessageUTF16 {
		t.Fatalf("bounded message UTF-16 length = %d, want <= %d", utf16Len(bounded), maxMessageUTF16)
	}
	if !strings.HasSuffix(bounded, "\nSilo issue iss-999") {
		t.Fatalf("bounded message did not preserve Silo issue footer: %q", bounded[max(0, len(bounded)-40):])
	}
	if strings.ContainsRune(bounded, '\x07') {
		t.Fatalf("control character was not stripped")
	}

	// Single-line field truncation & PostMessage multiline UTF-16 bounding.
	longTitle := strings.Repeat("A", 400)
	if got := sanitizeSingleLine(longTitle, maxTitleUTF16); utf16Len(got) != maxTitleUTF16 {
		t.Fatalf("title UTF-16 len = %d, want %d", utf16Len(got), maxTitleUTF16)
	}
	if got := sanitizeMultiline(longEmoji, maxMessageUTF16); utf16Len(got) > maxMessageUTF16 {
		t.Fatalf("multiline UTF-16 len = %d, want <= %d", utf16Len(got), maxMessageUTF16)
	}
	if got := sanitizeTrackerIssueMessage(longEmoji, maxMessageUTF16); utf16Len(got) > maxMessageUTF16 || !strings.HasSuffix(got, truncationEllipsis) {
		t.Fatalf("footerless long message unexpected: len=%d", utf16Len(got))
	}

	// GetIssues handles canceled context and unrecognized status on outcome=found -> outcome=error.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"states":[{"externalId":"iss-bad-status","outcome":"found","status":"unknown_wire"}]}`))
	}))
	defer srv.Close()
	trackerSrv := NewServer(miruclient.NewWithHTTPClient("0.1.0", srv.Client(), time.Now))
	conn := makeTrackerConn(t, srv.URL)

	badStatusResp, _ := trackerSrv.GetIssues(context.Background(), &pluginv1.GetTrackerIssuesRequest{
		Connection:  conn,
		ExternalIds: []string{"iss-bad-status"},
	})
	if len(badStatusResp.GetStates()) != 1 || badStatusResp.GetStates()[0].GetOutcome() != outcomeError {
		t.Fatalf("expected unrecognized status to map to outcome=error, got %+v", badStatusResp)
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	canceledResp, _ := trackerSrv.GetIssues(canceledCtx, &pluginv1.GetTrackerIssuesRequest{
		Connection:  conn,
		ExternalIds: []string{"iss-1", "iss-2"},
	})
	if len(canceledResp.GetStates()) != 2 || canceledResp.GetStates()[0].GetOutcome() != outcomeError {
		t.Fatalf("expected canceled GetIssues to mark states error, got %+v", canceledResp)
	}
}

func TestTrackerEdgeContracts(t *testing.T) {
	var seenFilingUnconfirmed bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		base := "/api/v1/webhooks/inbound/" + testTrackerEndpoint + "/issue-tracker"
		switch {
		case r.Method == http.MethodPost && r.URL.Path == base+"/issues":
			var body miruclient.CreateTrackerIssueRequest
			_ = json.NewDecoder(r.Body).Decode(&body)
			seenFilingUnconfirmed = body.FilingUnconfirmed
			_, _ = w.Write([]byte(`{"outcome":"created","externalId":"iss-unconfirmed","status":"open"}`))
		case r.Method == http.MethodPost && r.URL.Path == base+"/issues/iss-kept/status":
			_, _ = w.Write([]byte(`{"outcome":"done","status":"open","message":"Kept open by policy"}`))
		case r.Method == http.MethodGet && r.URL.Path == base+"/issues/iss-exp/messages":
			_, _ = w.Write([]byte(`{"outcome":"cursor_expired","resumeCursor":"12","messages":[{"externalMessageId":"m-1","siloMessageId":"sm-echo","authorDisplayName":"Admin","body":"Internal","reporterVisible":false,"createdAtMs":1700000000000}]}`))
		case r.Method == http.MethodPost && r.URL.Path == base+"/issues/iss-dup/messages":
			_, _ = w.Write([]byte(`{"outcome":"found","externalMessageId":"m-dup"}`))
		case r.Method == http.MethodPost && r.URL.Path == base+"/issues/iss-gone/messages":
			_, _ = w.Write([]byte(`{"outcome":"missing","message":"Issue removed"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	s := NewServer(miruclient.NewWithHTTPClient("0.1.0", srv.Client(), time.Now))
	conn := makeTrackerConn(t, srv.URL)
	ctx := context.Background()

	// CreateIssue forwards filing_unconfirmed = true.
	cr, err := s.CreateIssue(ctx, &pluginv1.CreateTrackerIssueRequest{
		Connection: conn,
		Issue: &pluginv1.TrackerIssue{
			SiloIssueId:       "s-u1",
			FilingRef:         "ref-u1",
			FilingUnconfirmed: true,
		},
	})
	if err != nil || cr.GetOutcome() != outcomeCreated || !seenFilingUnconfirmed {
		t.Fatalf("CreateIssue filing_unconfirmed failed: resp=%+v seen=%v err=%v", cr, seenFilingUnconfirmed, err)
	}

	// SetIssueStatus preserves Miru's kept status ("open" when Silo requested "resolved").
	sr, err := s.SetIssueStatus(ctx, &pluginv1.SetTrackerIssueStatusRequest{
		Connection: conn,
		ExternalId: "iss-kept",
		Status:     "resolved",
	})
	if err != nil || sr.GetOutcome() != outcomeDone || sr.GetStatus() != "open" {
		t.Fatalf("SetIssueStatus kept-status failed: resp=%+v err=%v", sr, err)
	}

	// GetMessages maps cursor_expired + resume_cursor + silo_message_id echo + reporter_visible=false.
	gm, err := s.GetMessages(ctx, &pluginv1.GetTrackerMessagesRequest{
		Connection: conn,
		ExternalId: "iss-exp",
		Cursor:     "1",
		Limit:      25,
	})
	if err != nil || gm.GetOutcome() != outcomeExpired || gm.GetResumeCursor() != "12" || len(gm.GetMessages()) != 1 {
		t.Fatalf("GetMessages cursor_expired failed: resp=%+v err=%v", gm, err)
	}
	msg := gm.GetMessages()[0]
	if msg.GetSiloMessageId() != "sm-echo" || msg.GetReporterVisible() {
		t.Fatalf("GetMessages message fields unexpected: %+v", msg)
	}

	// PostMessage handles idempotent "found" and HTTP-200 JSON "missing".
	pmFound, err := s.PostMessage(ctx, &pluginv1.PostTrackerMessageRequest{
		Connection: conn,
		ExternalId: "iss-dup",
		Message:    &pluginv1.TrackerMessage{SiloMessageId: "sm-dup", Body: "hello"},
	})
	if err != nil || pmFound.GetOutcome() != outcomeFound || pmFound.GetExternalMessageId() != "m-dup" {
		t.Fatalf("PostMessage found failed: resp=%+v err=%v", pmFound, err)
	}

	pmMissing, err := s.PostMessage(ctx, &pluginv1.PostTrackerMessageRequest{
		Connection: conn,
		ExternalId: "iss-gone",
		Message:    &pluginv1.TrackerMessage{SiloMessageId: "sm-gone", Body: "hello"},
	})
	if err != nil || pmMissing.GetOutcome() != outcomeMissing {
		t.Fatalf("PostMessage HTTP-200 missing failed: resp=%+v err=%v", pmMissing, err)
	}
}
