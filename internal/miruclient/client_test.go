package miruclient

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/hononeko/silo-plugin-miru/internal/config"
)

const clientTestEndpoint = "123e4567-e89b-42d3-a456-426614174000"

var clientTestToken = "synthetic-client-fixture-xyz"

func computeExpectedSig(secret, ts, requestTarget string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(ts))
	_, _ = mac.Write([]byte("."))
	if requestTarget != "" {
		_, _ = mac.Write([]byte(requestTarget))
		_, _ = mac.Write([]byte("."))
	}
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestTargetBoundAndBodyBoundHMACSigning(t *testing.T) {
	fixedNow := time.Unix(1767312000, 0).UTC()

	var capturedTarget, capturedTS, capturedSig string
	var capturedBody []byte
	var capturedEventHeader, capturedTestHeader string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		capturedTarget = r.Method + " " + r.URL.RequestURI()
		capturedTS = r.Header.Get(headerMiruTimestamp)
		capturedSig = r.Header.Get(headerMiruSignature)
		capturedBody = body
		capturedEventHeader = r.Header.Get(headerSiloEvent)
		capturedTestHeader = r.Header.Get(headerMiruTest)

		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/messages") {
			_, _ = w.Write([]byte(`{"outcome":"ok","messages":[],"nextCursor":"5"}`))
			return
		}
		_, _ = w.Write([]byte(`{"accepted":true}`))
	}))
	defer srv.Close()

	client := NewWithHTTPClient("0.1.0", srv.Client(), func() time.Time { return fixedNow })
	ep := Endpoint{
		BaseURL:          srv.URL,
		EndpointID:       clientTestEndpoint,
		Secret:           clientTestToken,
		AuthMode:         config.AuthModeHMACSHA256,
		AllowPrivateURLs: true,
	}

	// 1. Issue tracker GET /messages binds "GET /api/v1/.../messages?cursor=5&limit=25"
	resp, err := client.GetMessages(context.Background(), ep, "iss-1", "5", 25)
	if err != nil {
		t.Fatalf("GetMessages failed: %v", err)
	}
	if resp.Outcome != "ok" || resp.NextCursor != "5" {
		t.Fatalf("unexpected GetMessages response: %+v", resp)
	}
	wantTarget := "GET /api/v1/webhooks/inbound/" + clientTestEndpoint + "/issue-tracker/issues/iss-1/messages?cursor=5&limit=25"
	if capturedTarget != wantTarget {
		t.Fatalf("target = %q, want %q", capturedTarget, wantTarget)
	}
	wantSig := computeExpectedSig(clientTestToken, "1767312000", wantTarget, nil)
	if capturedTS != "1767312000" || capturedSig != wantSig {
		t.Fatalf("target-bound HMAC mismatch: ts=%q sig=%q want=%q", capturedTS, capturedSig, wantSig)
	}

	// 2. Event push POST /api/v1/webhooks/inbound/{id} uses body-only MIRU_V1 HMAC (no request target)
	err = client.PushEvent(context.Background(), ep, InboundEventPayload{
		Event:  "ping",
		Test:   true,
		Source: "silo-plugin-miru",
	})
	if err != nil {
		t.Fatalf("PushEvent failed: %v", err)
	}
	wantEventSig := computeExpectedSig(clientTestToken, "1767312000", "", capturedBody)
	if capturedSig != wantEventSig {
		t.Fatalf("body-bound HMAC mismatch: sig=%q want=%q", capturedSig, wantEventSig)
	}
	if capturedEventHeader != "ping" || capturedTestHeader != "true" {
		t.Fatalf("unexpected event headers: event=%q test=%q", capturedEventHeader, capturedTestHeader)
	}

	// 3. Subpath BaseURL (e.g. behind a path-stripping reverse proxy) signs canonical /api/v1/... target!
	subpathEP := ep
	subpathEP.BaseURL = srv.URL + "/miru"
	if _, err := client.GetMessages(context.Background(), subpathEP, "iss-1", "5", 25); err != nil {
		t.Fatalf("subpath GetMessages failed: %v", err)
	}
	if capturedTarget != "GET /miru/api/v1/webhooks/inbound/"+clientTestEndpoint+"/issue-tracker/issues/iss-1/messages?cursor=5&limit=25" {
		t.Fatalf("expected subpath HTTP target, got %q", capturedTarget)
	}
	if capturedSig != wantSig {
		t.Fatalf("subpath HMAC must sign canonical Miru path (without /miru prefix): got %q want %q", capturedSig, wantSig)
	}
}

func TestEventPushStrictVerificationEmptyBodyAndNilBatch(t *testing.T) {
	var mode string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "valid-ping":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"test_ping","endpointId":"` + clientTestEndpoint + `","topics":[],"relayed":false}`))
		case "html-200":
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<!doctype html><html><body>Not Miru</body></html>`))
		case "wrong-status-202":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"status":"test_ping","endpointId":"` + clientTestEndpoint + `"}`))
		case "wrong-endpoint":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"test_ping","endpointId":"00000000-0000-0000-0000-000000000000"}`))
		case "empty-200":
			w.WriteHeader(http.StatusOK)
		case "nil-batch":
			body, _ := io.ReadAll(r.Body)
			if string(body) != `{"externalIds":[]}` {
				t.Errorf("expected empty array for nil externalIDs, got %s", string(body))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"states":[]}`))
		}
	}))
	defer srv.Close()

	client := NewWithHTTPClient("0.1.0", srv.Client(), time.Now)
	ep := Endpoint{
		BaseURL:          srv.URL,
		EndpointID:       clientTestEndpoint,
		Secret:           clientTestToken,
		AuthMode:         config.AuthModeHMACSHA256,
		AllowPrivateURLs: true,
	}

	mode = "valid-ping"
	if resp, err := client.TestEventPush(context.Background(), ep, InboundEventPayload{Event: "ping", Source: "silo-plugin-miru"}); err != nil || resp.Status != "test_ping" {
		t.Fatalf("valid TestEventPush failed: (%+v, %v)", resp, err)
	}
	for _, badMode := range []string{"html-200", "wrong-status-202", "wrong-endpoint", "empty-200"} {
		mode = badMode
		if _, err := client.TestEventPush(context.Background(), ep, InboundEventPayload{Event: "ping", Source: "silo-plugin-miru"}); err == nil {
			t.Fatalf("expected TestEventPush mode=%s to fail", badMode)
		}
	}

	// Empty 200 body fails when expecting JSON dest.
	mode = "empty-200"
	if _, err := client.TestTrackerConnection(context.Background(), ep); err == nil {
		t.Fatalf("expected empty 200 body to fail JSON decode")
	}

	// Nil externalIDs slice marshals as [] rather than null.
	mode = "nil-batch"
	if _, err := client.GetIssues(context.Background(), ep, nil); err != nil {
		t.Fatalf("GetIssues(nil) failed: %v", err)
	}

	// Public-only client must disable ProxyFromEnvironment so proxies cannot bypass SSRF checks.
	realClient := New("0.1.0")
	pubTransport := realClient.publicOnly.Transport.(*http.Transport)
	if pubTransport.Proxy != nil {
		t.Fatalf("expected publicOnly transport to disable Proxy")
	}

	// interleaveAddrs alternates IPv4 and IPv6 so unreachable IPv6 never starves IPv4.
	v4 := []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("93.184.216.35")}
	v6 := []netip.Addr{netip.MustParseAddr("2606:2800:220:1:248:1893:25c8:1946")}
	ordered := interleaveAddrs(v4, v6)
	if len(ordered) != 3 || !ordered[0].Is4() || !ordered[1].Is6() || !ordered[2].Is4() {
		t.Fatalf("unexpected interleaved addrs: %v", ordered)
	}

	// canonicalMiruRequestURI handles nil, plain paths, and subpath-mounted URLs.
	if canonicalMiruRequestURI(nil) != "" {
		t.Fatalf("expected empty URI for nil URL")
	}
	subURL, _ := url.Parse("https://example.com/miru/api/v1/webhooks/inbound/" + clientTestEndpoint + "/issue-tracker/test")
	if got := canonicalMiruRequestURI(subURL); got != "/api/v1/webhooks/inbound/"+clientTestEndpoint+"/issue-tracker/test" {
		t.Fatalf("unexpected canonical URI: %q", got)
	}

	// withBoundedTimeout respects a shorter caller deadline.
	shortCtx, shortCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer shortCancel()
	boundedCtx, boundedCancel := withBoundedTimeout(shortCtx, 10*time.Second)
	defer boundedCancel()
	if dl, ok := boundedCtx.Deadline(); !ok || time.Until(dl) > time.Second {
		t.Fatalf("expected shorter caller deadline to be preserved")
	}
}

func TestBearerAuthRedirectRefusalAndErrorParsing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/webhooks/inbound/" + clientTestEndpoint + "/issue-tracker/test":
			if r.Header.Get("Authorization") != "Bearer "+clientTestToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"message":"Connected"}`))
		case "/api/v1/webhooks/inbound/" + clientTestEndpoint + "/issue-tracker/issues":
			w.Header().Set("Retry-After", "45")
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"title":"Unavailable","detail":"Standby follower leaked ` + clientTestToken + `"}`))
		default:
			http.Redirect(w, r, "https://evil.example.com", http.StatusFound)
		}
	}))
	defer srv.Close()

	client := NewWithHTTPClient("0.1.0", srv.Client(), time.Now)
	ep := Endpoint{
		BaseURL:          srv.URL,
		EndpointID:       clientTestEndpoint,
		Secret:           clientTestToken,
		AuthMode:         config.AuthModeBearerToken,
		AllowPrivateURLs: true,
	}

	okResp, err := client.TestTrackerConnection(context.Background(), ep)
	if err != nil || !okResp.OK {
		t.Fatalf("TestTrackerConnection bearer failed: (%+v, %v)", okResp, err)
	}

	_, err = client.CreateIssue(context.Background(), ep, CreateTrackerIssueRequest{SiloIssueID: "s-1"})
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("expected *HTTPError, got %v", err)
	}
	if httpErr.StatusCode != http.StatusServiceUnavailable || httpErr.RetryAfterSeconds != 45 {
		t.Fatalf("unexpected HTTPError: %+v", httpErr)
	}
	if strings.Contains(httpErr.Detail, clientTestToken) {
		t.Fatalf("secret leaked in HTTPError.Detail: %q", httpErr.Detail)
	}

	// Redirects must never be followed automatically.
	_, err = client.GetIssues(context.Background(), ep, []string{"id-1"})
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusFound {
		t.Fatalf("expected 302 HTTPError without following redirect, got %v", err)
	}
}

func TestClientPublicDialGuardEndpointsAndHelpers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		base := "/api/v1/webhooks/inbound/" + clientTestEndpoint + "/issue-tracker"
		switch r.URL.Path {
		case base + "/issues/find":
			_, _ = w.Write([]byte(`{"outcome":"found","externalId":"iss-1","status":"open"}`))
		case base + "/issues/iss-1/status":
			_, _ = w.Write([]byte(`{"outcome":"done","status":"resolved"}`))
		case base + "/issues/iss-1/messages":
			_, _ = w.Write([]byte(`{"outcome":"posted","externalMessageId":"m-1"}`))
		case base + "/issues/oversize/status":
			_, _ = w.Write([]byte(strings.Repeat("a", maxResponseBytes+10)))
		default:
			_, _ = w.Write([]byte(`not-json`))
		}
	}))
	defer srv.Close()

	// Real New() client blocks loopback when AllowPrivateURLs=false and allows when true.
	realClient := New("0.1.0")
	publicEP := Endpoint{
		BaseURL:          srv.URL,
		EndpointID:       clientTestEndpoint,
		Secret:           clientTestToken,
		AuthMode:         config.AuthModeHMACSHA256,
		AllowPrivateURLs: false,
	}
	if _, err := realClient.FindIssue(context.Background(), publicEP, CreateTrackerIssueRequest{SiloIssueID: "s-1"}); err == nil {
		t.Fatalf("expected public-only dialer to refuse loopback server")
	}

	privateEP := publicEP
	privateEP.AllowPrivateURLs = true
	findResp, err := realClient.FindIssue(context.Background(), privateEP, CreateTrackerIssueRequest{SiloIssueID: "s-1"})
	if err != nil || findResp.Outcome != "found" {
		t.Fatalf("FindIssue failed: (%+v, %v)", findResp, err)
	}
	setResp, err := realClient.SetIssueStatus(context.Background(), privateEP, "iss-1", SetTrackerIssueStatusRequest{Status: "resolved", Generation: 2})
	if err != nil || setResp.Outcome != "done" {
		t.Fatalf("SetIssueStatus failed: (%+v, %v)", setResp, err)
	}
	postResp, err := realClient.PostMessage(context.Background(), privateEP, "iss-1", PostTrackerMessageRequest{SiloMessageID: "sm-1", Body: "hi"})
	if err != nil || postResp.Outcome != "posted" {
		t.Fatalf("PostMessage failed: (%+v, %v)", postResp, err)
	}
	if _, err := realClient.SetIssueStatus(context.Background(), privateEP, "oversize", SetTrackerIssueStatusRequest{Status: "open"}); err == nil {
		t.Fatalf("expected oversized response body to fail")
	}
	if _, err := realClient.GetIssues(context.Background(), privateEP, []string{"bad-json"}); err == nil {
		t.Fatalf("expected invalid JSON body to fail decode")
	}

	// SignRequest validation & Retry-After parsing helpers.
	req, _ := http.NewRequest(http.MethodPost, "https://miru.example.com/test", nil)
	if err := SignRequest(req, Endpoint{Secret: ""}, nil, time.Now(), false); err == nil {
		t.Fatalf("expected empty secret to fail SignRequest")
	}
	if err := SignRequest(req, Endpoint{Secret: "s", AuthMode: "unknown"}, nil, time.Now(), false); err == nil {
		t.Fatalf("expected unknown auth mode to fail SignRequest")
	}
	if parseRetryAfterSeconds("999999") != 86400 {
		t.Fatalf("expected Retry-After clamp to 86400")
	}
	futureDate := time.Now().Add(90 * time.Second).UTC().Format(http.TimeFormat)
	if secs := parseRetryAfterSeconds(futureDate); secs < 60 || secs > 120 {
		t.Fatalf("unexpected HTTP-date Retry-After seconds: %d", secs)
	}
	if parseRetryAfterSeconds("invalid") != 0 {
		t.Fatalf("expected invalid Retry-After to return 0")
	}

	// Public-only client must ignore HTTP_PROXY (SSRF guard H-2) and refuse loopback even with proxy set.
	t.Setenv("HTTP_PROXY", srv.URL)
	t.Setenv("HTTPS_PROXY", srv.URL)
	proxiedClient := New("0.1.0")
	if transport, ok := proxiedClient.publicOnly.Transport.(*http.Transport); !ok || transport.Proxy != nil {
		t.Fatalf("expected publicOnly transport to have Proxy == nil")
	}
	if _, err := proxiedClient.FindIssue(context.Background(), publicEP, CreateTrackerIssueRequest{SiloIssueID: "s-proxy"}); err == nil {
		t.Fatalf("expected publicOnly client to ignore HTTP_PROXY and refuse loopback")
	}
}
