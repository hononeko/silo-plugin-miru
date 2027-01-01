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
}
