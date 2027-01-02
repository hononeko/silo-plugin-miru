// Package miruclient implements the stateless HTTP client and ADR-006
// credential/HMAC-SHA256 signer used by silo-plugin-miru to talk to Miru.
package miruclient

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/hononeko/silo-plugin-miru/internal/config"
)

const (
	// DefaultTrackerTimeout fits comfortably inside Silo's 30s trackerCallTimeout.
	DefaultTrackerTimeout = 20 * time.Second
	// DefaultEventTimeout fits inside Silo's 10s event consumer delivery timeout.
	DefaultEventTimeout = 7 * time.Second

	dialTimeout      = 5 * time.Second
	perIPDialCap     = 2 * time.Second
	maxResponseBytes = 2 << 20 // 2 MiB
	maxDetailRunes   = 280

	headerMiruTimestamp = "X-Miru-Timestamp"
	headerMiruSignature = "X-Miru-Signature-256"
	headerMiruTest      = "X-Miru-Test"
	headerSiloEvent     = "X-Silo-Event"
)

// Endpoint identifies one Miru ADR-006 inbound webhook endpoint and its credentials.
type Endpoint struct {
	BaseURL          string
	EndpointID       string
	Secret           string
	AuthMode         config.AuthMode
	AllowPrivateURLs bool
}

// HTTPError represents a non-2xx HTTP response returned by Miru without retaining
// raw unredacted response bodies.
type HTTPError struct {
	StatusCode        int
	Detail            string
	Outcome           string
	RetryAfterSeconds int32
}

func (e *HTTPError) Error() string {
	if e.Detail != "" {
		return fmt.Sprintf("Miru returned HTTP %d: %s", e.StatusCode, e.Detail)
	}
	return fmt.Sprintf("Miru returned HTTP %d", e.StatusCode)
}

// Client sends signed, bounded, redirect-free HTTP requests to Miru.
type Client struct {
	pluginVersion string
	now           func() time.Time
	allowPrivate  *http.Client
	publicOnly    *http.Client
	customHTTP    *http.Client
}

// New creates a Miru HTTP client with separate connection pools for private-allowed
// and public-only outbound dialing policies.
func New(pluginVersion string) *Client {
	return &Client{
		pluginVersion: strings.TrimSpace(pluginVersion),
		now:           time.Now,
		allowPrivate:  newHTTPClient(true),
		publicOnly:    newHTTPClient(false),
	}
}

// NewWithHTTPClient creates a Miru HTTP client backed by a caller-supplied http.Client
// (primarily for unit tests). Automatic redirects are still disabled when CheckRedirect is nil.
func NewWithHTTPClient(pluginVersion string, hc *http.Client, now func() time.Time) *Client {
	if now == nil {
		now = time.Now
	}
	if hc != nil && hc.CheckRedirect == nil {
		cloned := *hc
		cloned.CheckRedirect = refuseRedirects
		hc = &cloned
	}
	return &Client{
		pluginVersion: strings.TrimSpace(pluginVersion),
		now:           now,
		customHTTP:    hc,
	}
}

// SignRequest attaches Miru ADR-006 authentication headers to req.
// When bindRequestTarget is true (issue tracker routes), the HMAC signs
// "<ts>.<METHOD> <canonical_api_target>." || rawBody, stripping any reverse-proxy
// subpath prefix before /api/v1/webhooks/inbound/ so path-stripping proxies match
// Miru's Ktor routing. Otherwise it signs "<ts>." || rawBody.
func SignRequest(req *http.Request, ep Endpoint, rawBody []byte, now time.Time, bindRequestTarget bool) error {
	return signRequestWithTarget(req, ep, rawBody, now, bindRequestTarget, canonicalMiruRequestURI(req.URL))
}

func signRequestWithTarget(
	req *http.Request,
	ep Endpoint,
	rawBody []byte,
	now time.Time,
	bindRequestTarget bool,
	canonicalURI string,
) error {
	secret := strings.TrimSpace(ep.Secret)
	if secret == "" {
		return errors.New("webhook secret is empty")
	}
	switch ep.AuthMode {
	case "", config.AuthModeHMACSHA256:
		ts := strconv.FormatInt(now.Unix(), 10)
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write([]byte(ts))
		_, _ = mac.Write([]byte("."))
		if bindRequestTarget {
			target := strings.ToUpper(req.Method) + " " + canonicalURI
			_, _ = mac.Write([]byte(target))
			_, _ = mac.Write([]byte("."))
		}
		_, _ = mac.Write(rawBody)
		sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
		req.Header.Set(headerMiruTimestamp, ts)
		req.Header.Set(headerMiruSignature, sig)
		return nil
	case config.AuthModeBearerToken:
		req.Header.Set("Authorization", "Bearer "+secret)
		return nil
	default:
		return fmt.Errorf("unsupported auth mode %q", ep.AuthMode)
	}
}

func canonicalMiruRequestURI(u *url.URL) string {
	if u == nil {
		return ""
	}
	raw := u.RequestURI()
	const marker = "/api/v1/webhooks/inbound/"
	if idx := strings.Index(raw, marker); idx > 0 {
		return raw[idx:]
	}
	return raw
}

// TestTrackerConnection calls POST /api/v1/webhooks/inbound/{endpointId}/issue-tracker/test.
func (c *Client) TestTrackerConnection(ctx context.Context, ep Endpoint) (TrackerTestResponse, error) {
	var resp TrackerTestResponse
	_, err := c.doJSON(ctx, ep, http.MethodPost, trackerBasePath(ep.EndpointID)+"/test", nil, map[string]any{}, true, DefaultTrackerTimeout, nil, &resp)
	return resp, err
}

// CreateIssue calls POST /api/v1/webhooks/inbound/{endpointId}/issue-tracker/issues.
func (c *Client) CreateIssue(ctx context.Context, ep Endpoint, req CreateTrackerIssueRequest) (CreateTrackerIssueResponse, error) {
	var resp CreateTrackerIssueResponse
	_, err := c.doJSON(ctx, ep, http.MethodPost, trackerBasePath(ep.EndpointID)+"/issues", nil, req, true, DefaultTrackerTimeout, nil, &resp)
	return resp, err
}

// FindIssue calls POST /api/v1/webhooks/inbound/{endpointId}/issue-tracker/issues/find.
func (c *Client) FindIssue(ctx context.Context, ep Endpoint, req CreateTrackerIssueRequest) (FindTrackerIssueResponse, error) {
	var resp FindTrackerIssueResponse
	_, err := c.doJSON(ctx, ep, http.MethodPost, trackerBasePath(ep.EndpointID)+"/issues/find", nil, req, true, DefaultTrackerTimeout, nil, &resp)
	return resp, err
}

// GetIssues calls POST /api/v1/webhooks/inbound/{endpointId}/issue-tracker/issues/batch.
func (c *Client) GetIssues(ctx context.Context, ep Endpoint, externalIDs []string) (GetTrackerIssuesResponse, error) {
	var resp GetTrackerIssuesResponse
	if externalIDs == nil {
		externalIDs = []string{}
	}
	body := GetTrackerIssuesRequest{ExternalIDs: externalIDs}
	_, err := c.doJSON(ctx, ep, http.MethodPost, trackerBasePath(ep.EndpointID)+"/issues/batch", nil, body, true, DefaultTrackerTimeout, nil, &resp)
	return resp, err
}

// SetIssueStatus calls POST /api/v1/webhooks/inbound/{endpointId}/issue-tracker/issues/{externalId}/status.
func (c *Client) SetIssueStatus(ctx context.Context, ep Endpoint, externalID string, req SetTrackerIssueStatusRequest) (SetTrackerIssueStatusResponse, error) {
	var resp SetTrackerIssueStatusResponse
	path := trackerBasePath(ep.EndpointID) + "/issues/" + url.PathEscape(externalID) + "/status"
	_, err := c.doJSON(ctx, ep, http.MethodPost, path, nil, req, true, DefaultTrackerTimeout, nil, &resp)
	return resp, err
}

// PostMessage calls POST /api/v1/webhooks/inbound/{endpointId}/issue-tracker/issues/{externalId}/messages.
func (c *Client) PostMessage(ctx context.Context, ep Endpoint, externalID string, req PostTrackerMessageRequest) (PostTrackerMessageResponse, error) {
	var resp PostTrackerMessageResponse
	path := trackerBasePath(ep.EndpointID) + "/issues/" + url.PathEscape(externalID) + "/messages"
	_, err := c.doJSON(ctx, ep, http.MethodPost, path, nil, req, true, DefaultTrackerTimeout, nil, &resp)
	return resp, err
}

// GetMessages calls GET /api/v1/webhooks/inbound/{endpointId}/issue-tracker/issues/{externalId}/messages.
func (c *Client) GetMessages(ctx context.Context, ep Endpoint, externalID, cursor string, limit int) (GetTrackerMessagesResponse, error) {
	var resp GetTrackerMessagesResponse
	path := trackerBasePath(ep.EndpointID) + "/issues/" + url.PathEscape(externalID) + "/messages"
	query := url.Values{}
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	if limit > 0 {
		query.Set("limit", strconv.Itoa(limit))
	}
	_, err := c.doJSON(ctx, ep, http.MethodGet, path, query, nil, true, DefaultTrackerTimeout, nil, &resp)
	return resp, err
}

// PushEvent posts a signed Silo event nudge to POST /api/v1/webhooks/inbound/{endpointId}.
func (c *Client) PushEvent(ctx context.Context, ep Endpoint, payload InboundEventPayload) error {
	extraHeaders := map[string]string{
		headerSiloEvent: payload.Event,
	}
	if payload.Test {
		extraHeaders[headerMiruTest] = "true"
	}
	path := "/api/v1/webhooks/inbound/" + url.PathEscape(ep.EndpointID)
	_, err := c.doJSON(ctx, ep, http.MethodPost, path, nil, payload, false, DefaultEventTimeout, extraHeaders, nil)
	return err
}

// TestEventPush sends a signed TestPing to POST /api/v1/webhooks/inbound/{endpointId}
// and strictly verifies HTTP 200 OK with Miru's InboundWebhookReceiptResponse
// ("status":"test_ping" and matching endpointId) so arbitrary 2xx web servers fail closed.
func (c *Client) TestEventPush(ctx context.Context, ep Endpoint, payload InboundEventPayload) (InboundWebhookReceiptResponse, error) {
	payload.Test = true
	extraHeaders := map[string]string{
		headerSiloEvent: payload.Event,
		headerMiruTest:  "true",
	}
	path := "/api/v1/webhooks/inbound/" + url.PathEscape(ep.EndpointID)
	var resp InboundWebhookReceiptResponse
	statusCode, err := c.doJSON(ctx, ep, http.MethodPost, path, nil, payload, false, DefaultEventTimeout, extraHeaders, &resp)
	if err != nil {
		return InboundWebhookReceiptResponse{}, err
	}
	if statusCode != http.StatusOK {
		return InboundWebhookReceiptResponse{}, fmt.Errorf("expected HTTP 200 OK from Miru test ping, got HTTP %d", statusCode)
	}
	if !strings.EqualFold(strings.TrimSpace(resp.Status), "test_ping") {
		return InboundWebhookReceiptResponse{}, fmt.Errorf("unexpected Miru test ping status %q (expected test_ping)", resp.Status)
	}
	if !strings.EqualFold(strings.TrimSpace(resp.EndpointID), strings.TrimSpace(ep.EndpointID)) {
		return InboundWebhookReceiptResponse{}, errors.New("miru test ping response did not match the configured endpoint ID")
	}
	return resp, nil
}

func (c *Client) doJSON(
	ctx context.Context,
	ep Endpoint,
	method string,
	apiPath string,
	query url.Values,
	reqBody any,
	bindRequestTarget bool,
	timeout time.Duration,
	extraHeaders map[string]string,
	dest any,
) (int, error) {
	callCtx, cancel := withBoundedTimeout(ctx, timeout)
	defer cancel()

	var rawBody []byte
	if reqBody != nil {
		var err error
		rawBody, err = json.Marshal(reqBody)
		if err != nil {
			return 0, fmt.Errorf("encode request body: %w", err)
		}
	}

	canonicalTarget := apiPath
	fullURL := strings.TrimRight(ep.BaseURL, "/") + apiPath
	if len(query) > 0 {
		encoded := query.Encode()
		canonicalTarget += "?" + encoded
		fullURL += "?" + encoded
	}

	var bodyReader io.Reader
	if len(rawBody) > 0 {
		bodyReader = bytes.NewReader(rawBody)
	}
	req, err := http.NewRequestWithContext(callCtx, method, fullURL, bodyReader)
	if err != nil {
		return 0, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent())
	if len(rawBody) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range extraHeaders {
		if strings.TrimSpace(v) != "" {
			req.Header.Set(k, v)
		}
	}
	if err := signRequestWithTarget(req, ep, rawBody, c.now(), bindRequestTarget, canonicalTarget); err != nil {
		return 0, fmt.Errorf("sign request: %w", err)
	}

	resp, err := c.httpClient(ep.AllowPrivateURLs).Do(req)
	if err != nil {
		return 0, fmt.Errorf("call Miru: %s", config.Redact(err.Error(), ep.Secret))
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, truncated, err := readBounded(resp.Body, maxResponseBytes)
	if err != nil {
		return resp.StatusCode, fmt.Errorf("read Miru response: %s", config.Redact(err.Error(), ep.Secret))
	}
	if truncated {
		return resp.StatusCode, fmt.Errorf("miru response exceeded %d bytes", maxResponseBytes)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, parseHTTPError(resp, respBytes, ep.Secret)
	}
	if dest == nil {
		return resp.StatusCode, nil
	}
	if len(bytes.TrimSpace(respBytes)) == 0 {
		return resp.StatusCode, errors.New("miru returned an empty JSON response body")
	}
	if err := json.Unmarshal(respBytes, dest); err != nil {
		return resp.StatusCode, fmt.Errorf("decode Miru response: %w", err)
	}
	return resp.StatusCode, nil
}

func (c *Client) httpClient(allowPrivate bool) *http.Client {
	if c.customHTTP != nil {
		return c.customHTTP
	}
	if allowPrivate {
		return c.allowPrivate
	}
	return c.publicOnly
}

func (c *Client) userAgent() string {
	if c.pluginVersion != "" {
		return "silo-plugin-miru/" + c.pluginVersion
	}
	return "silo-plugin-miru"
}

func trackerBasePath(endpointID string) string {
	return "/api/v1/webhooks/inbound/" + url.PathEscape(endpointID) + "/issue-tracker"
}

func newHTTPClient(allowPrivate bool) *http.Client {
	dialer := &net.Dialer{
		Timeout:   dialTimeout,
		KeepAlive: 30 * time.Second,
	}
	var proxyFunc func(*http.Request) (*url.URL, error)
	if allowPrivate {
		proxyFunc = http.ProxyFromEnvironment
	}
	transport := &http.Transport{
		Proxy:                 proxyFunc,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: DefaultTrackerTimeout,
		ExpectContinueTimeout: 1 * time.Second,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if allowPrivate {
				return dialer.DialContext(ctx, network, addr)
			}
			return dialPublicOnly(ctx, dialer, network, addr)
		},
	}
	return &http.Client{
		Transport:     transport,
		CheckRedirect: refuseRedirects,
	}
}

func dialPublicOnly(ctx context.Context, dialer *net.Dialer, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no IP addresses resolved for %q", host)
	}
	var v4, v6 []netip.Addr
	for _, ip := range ips {
		if config.IsPrivateAddr(ip) {
			return nil, fmt.Errorf("refusing connection to private address for %q", host)
		}
		clean := ip.Unmap()
		if clean.Is4() {
			v4 = append(v4, clean)
		} else {
			v6 = append(v6, clean)
		}
	}
	ordered := interleaveAddrs(v4, v6)
	perAttemptCap := dialTimeout
	if len(ordered) > 1 {
		perAttemptCap = perIPDialCap
	}

	var lastErr error
	for _, ip := range ordered {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		attemptCtx, cancel := withBoundedTimeout(ctx, perAttemptCap)
		conn, dialErr := dialer.DialContext(attemptCtx, network, net.JoinHostPort(ip.String(), port))
		cancel()
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	return nil, lastErr
}

// interleaveAddrs alternates IPv4 and IPv6 addresses so a blackholed IPv6 path
// cannot consume the entire dial budget before an IPv4 address is attempted.
func interleaveAddrs(v4, v6 []netip.Addr) []netip.Addr {
	out := make([]netip.Addr, 0, len(v4)+len(v6))
	for i := 0; i < len(v4) || i < len(v6); i++ {
		if i < len(v4) {
			out = append(out, v4[i])
		}
		if i < len(v6) {
			out = append(out, v6[i])
		}
	}
	return out
}

func refuseRedirects(_ *http.Request, _ []*http.Request) error {
	return http.ErrUseLastResponse
}

func withBoundedTimeout(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= limit {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, limit)
}

func readBounded(r io.Reader, limit int64) ([]byte, bool, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(data)) > limit {
		return data[:limit], true, nil
	}
	return data, false, nil
}

func parseHTTPError(resp *http.Response, body []byte, secret string) *HTTPError {
	httpErr := &HTTPError{
		StatusCode:        resp.StatusCode,
		RetryAfterSeconds: parseRetryAfterSeconds(resp.Header.Get("Retry-After")),
	}
	var outcomeEnvelope struct {
		Outcome string `json:"outcome"`
	}
	if json.Unmarshal(body, &outcomeEnvelope) == nil {
		httpErr.Outcome = strings.ToLower(strings.TrimSpace(outcomeEnvelope.Outcome))
	}
	var problem ProblemDetails
	if json.Unmarshal(body, &problem) == nil {
		detail := strings.TrimSpace(problem.Detail)
		if detail == "" {
			detail = strings.TrimSpace(problem.Title)
		}
		httpErr.Detail = truncateRunes(config.Redact(detail, secret), maxDetailRunes)
	}
	if httpErr.Detail == "" && len(bytes.TrimSpace(body)) > 0 {
		httpErr.Detail = truncateRunes(config.Redact(strings.TrimSpace(string(body)), secret), maxDetailRunes)
	}
	return httpErr
}

func parseRetryAfterSeconds(raw string) int32 {
	const maxRetryAfterSecs = 86400
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0
	}
	if secs, err := strconv.ParseInt(trimmed, 10, 64); err == nil && secs > 0 {
		if secs > maxRetryAfterSecs {
			return maxRetryAfterSecs
		}
		return int32(secs)
	}
	if when, err := http.ParseTime(trimmed); err == nil {
		delta := int64(time.Until(when).Seconds())
		if delta > 0 {
			if delta > maxRetryAfterSecs {
				return maxRetryAfterSecs
			}
			return int32(delta)
		}
	}
	return 0
}

func truncateRunes(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}
