// Package tracker implements Silo's issue_tracker.v1 and IssueTrackerMessages
// gRPC services backed by Miru's native /api/v1/webhooks/inbound/{id}/issue-tracker/* API.
package tracker

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf16"

	"google.golang.org/protobuf/types/known/timestamppb"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"

	"github.com/hononeko/silo-plugin-miru/internal/config"
	"github.com/hononeko/silo-plugin-miru/internal/miruclient"
)

const (
	outcomeCreated     = "created"
	outcomeFound       = "found"
	outcomeNotFound    = "not_found"
	outcomeMissing     = "missing"
	outcomeError       = "error"
	outcomeDone        = "done"
	outcomeUnsupported = "unsupported_target"
	outcomeHeld        = "held"
	outcomeRetry       = "retry"
	outcomePosted      = "posted"
	outcomeRejected    = "rejected"
	outcomeOK          = "ok"
	outcomeExpired     = "cursor_expired"

	maxBatchSize      = 100
	defaultMsgLimit   = 50
	maxMsgLimit       = 100
	disabledRetrySecs = 300
	defaultRetrySecs  = 30

	// Miru IssueTrackerReceiverService UTF-16 code unit bounds and Silo ID limits.
	maxExternalIDBytes    = 512
	maxMessageUTF16       = 2000
	maxTitleUTF16         = 300
	maxVersionLabelUTF16  = 200
	maxAuthorLabelUTF16   = 200
	maxEmailUTF16         = 320
	maxExternalIDMapSize  = 20
	maxExternalIDMapUTF16 = 128
	maxSiloIDUTF16        = 128
	truncationEllipsis    = "..."
)

// MiruAPI is the narrow subset of *miruclient.Client needed by the tracker server.
type MiruAPI interface {
	TestTrackerConnection(ctx context.Context, ep miruclient.Endpoint) (miruclient.TrackerTestResponse, error)
	CreateIssue(ctx context.Context, ep miruclient.Endpoint, req miruclient.CreateTrackerIssueRequest) (miruclient.CreateTrackerIssueResponse, error)
	FindIssue(ctx context.Context, ep miruclient.Endpoint, req miruclient.CreateTrackerIssueRequest) (miruclient.FindTrackerIssueResponse, error)
	GetIssues(ctx context.Context, ep miruclient.Endpoint, externalIDs []string) (miruclient.GetTrackerIssuesResponse, error)
	SetIssueStatus(ctx context.Context, ep miruclient.Endpoint, externalID string, req miruclient.SetTrackerIssueStatusRequest) (miruclient.SetTrackerIssueStatusResponse, error)
	PostMessage(ctx context.Context, ep miruclient.Endpoint, externalID string, req miruclient.PostTrackerMessageRequest) (miruclient.PostTrackerMessageResponse, error)
	GetMessages(ctx context.Context, ep miruclient.Endpoint, externalID, cursor string, limit int) (miruclient.GetTrackerMessagesResponse, error)
}

// Server serves both IssueTracker and IssueTrackerMessages gRPC contracts.
type Server struct {
	pluginv1.UnimplementedIssueTrackerServer
	pluginv1.UnimplementedIssueTrackerMessagesServer
	client MiruAPI
}

// NewServer creates a stateless Miru issue tracker server.
func NewServer(client MiruAPI) *Server {
	return &Server{client: client}
}

// Validate checks a TrackerConnection locally without making network calls.
func (s *Server) Validate(_ context.Context, req *pluginv1.ValidateTrackerConnectionRequest) (*pluginv1.ValidateTrackerConnectionResponse, error) {
	if errMsg := validateCapabilityID(req.GetCapabilityId()); errMsg != "" {
		return &pluginv1.ValidateTrackerConnectionResponse{FormError: errMsg}, nil
	}
	settings := config.ParseTrackerConnection(req.GetConnection())
	if !settings.Valid() {
		return &pluginv1.ValidateTrackerConnectionResponse{
			FieldErrors: settings.FieldErrors,
			FormError:   settings.FormError,
		}, nil
	}
	return &pluginv1.ValidateTrackerConnectionResponse{
		TrackerNamespace: settings.Namespace,
	}, nil
}

// TestConnection verifies credentials and topic scope against Miru's /issue-tracker/test route.
func (s *Server) TestConnection(ctx context.Context, req *pluginv1.TestTrackerConnectionRequest) (*pluginv1.TestTrackerConnectionResponse, error) {
	if errMsg := validateCapabilityID(req.GetCapabilityId()); errMsg != "" {
		return &pluginv1.TestTrackerConnectionResponse{Ok: false, Message: errMsg}, nil
	}
	settings := config.ParseTrackerConnection(req.GetConnection())
	if !settings.Valid() {
		return &pluginv1.TestTrackerConnectionResponse{
			Ok:      false,
			Message: firstValidationMessage(settings),
		}, nil
	}

	resp, err := s.client.TestTrackerConnection(ctx, endpointOf(settings))
	if err != nil {
		return &pluginv1.TestTrackerConnectionResponse{
			Ok:      false,
			Message: mapTestError(err, settings.APIKey),
		}, nil
	}
	return &pluginv1.TestTrackerConnectionResponse{
		Ok:      resp.OK,
		Message: config.Redact(strings.TrimSpace(resp.Message), settings.APIKey),
	}, nil
}

// CreateIssue idempotently files a Silo issue in Miru keyed by filing_ref.
func (s *Server) CreateIssue(ctx context.Context, req *pluginv1.CreateTrackerIssueRequest) (*pluginv1.CreateTrackerIssueResponse, error) {
	if errMsg := validateCapabilityID(req.GetCapabilityId()); errMsg != "" {
		return &pluginv1.CreateTrackerIssueResponse{Outcome: outcomeHeld, Message: errMsg, NothingFiled: true}, nil
	}
	settings := config.ParseTrackerConnection(req.GetConnection())
	if !settings.Valid() {
		return &pluginv1.CreateTrackerIssueResponse{
			Outcome:      outcomeRetry,
			Message:      firstValidationMessage(settings),
			NothingFiled: true,
		}, nil
	}

	dto := buildCreateRequest(req.GetIssue())
	resp, err := s.client.CreateIssue(ctx, endpointOf(settings), dto)
	if err != nil {
		return mapCreateError(err, settings.APIKey), nil
	}

	outcome := normalizeCreateOutcome(resp.Outcome)
	extID := sanitizeExternalID(resp.ExternalID, settings.APIKey)
	extURL := sanitizeExternalURL(resp.ExternalURL, settings.APIKey)
	if (outcome == outcomeCreated || outcome == outcomeFound) && extID == "" {
		return &pluginv1.CreateTrackerIssueResponse{
			Outcome: outcomeRetry,
			Message: "Miru returned an empty or unsafe issue ID.",
		}, nil
	}
	return &pluginv1.CreateTrackerIssueResponse{
		Outcome:           outcome,
		ExternalId:        extID,
		ExternalUrl:       extURL,
		Status:            normalizeWireStatus(resp.Status),
		Message:           config.Redact(strings.TrimSpace(resp.Message), settings.APIKey),
		RetryAfterSeconds: derefInt32(resp.RetryAfterSeconds),
		NothingFiled:      resp.NothingFiled,
	}, nil
}

// FindIssue looks up an earlier filing_ref in Miru and fences absent refs as SETTLED.
func (s *Server) FindIssue(ctx context.Context, req *pluginv1.FindTrackerIssueRequest) (*pluginv1.FindTrackerIssueResponse, error) {
	if errMsg := validateCapabilityID(req.GetCapabilityId()); errMsg != "" {
		return &pluginv1.FindTrackerIssueResponse{Outcome: outcomeRetry, Message: errMsg}, nil
	}
	settings := config.ParseTrackerConnection(req.GetConnection())
	if !settings.Valid() {
		return &pluginv1.FindTrackerIssueResponse{
			Outcome: outcomeRetry,
			Message: firstValidationMessage(settings),
		}, nil
	}

	dto := buildCreateRequest(req.GetIssue())
	resp, err := s.client.FindIssue(ctx, endpointOf(settings), dto)
	if err != nil {
		msg, retryAfter := mapTransientError(err, settings.APIKey)
		return &pluginv1.FindTrackerIssueResponse{
			Outcome:           outcomeRetry,
			Message:           msg,
			RetryAfterSeconds: retryAfter,
		}, nil
	}

	outcome := normalizeFindOutcome(resp.Outcome)
	extID := sanitizeExternalID(resp.ExternalID, settings.APIKey)
	extURL := sanitizeExternalURL(resp.ExternalURL, settings.APIKey)
	if outcome == outcomeFound && extID == "" {
		return &pluginv1.FindTrackerIssueResponse{
			Outcome: outcomeRetry,
			Message: "Miru returned an empty or unsafe issue ID.",
		}, nil
	}
	return &pluginv1.FindTrackerIssueResponse{
		Outcome:           outcome,
		ExternalId:        extID,
		ExternalUrl:       extURL,
		Status:            normalizeWireStatus(resp.Status),
		Message:           config.Redact(strings.TrimSpace(resp.Message), settings.APIKey),
		RetryAfterSeconds: derefInt32(resp.RetryAfterSeconds),
	}, nil
}

// GetIssues batch-reads statuses, status_generations, and admin notes from Miru.
func (s *Server) GetIssues(ctx context.Context, req *pluginv1.GetTrackerIssuesRequest) (*pluginv1.GetTrackerIssuesResponse, error) {
	if errMsg := validateCapabilityID(req.GetCapabilityId()); errMsg != "" {
		return errorAllStates(req.GetExternalIds(), errMsg), nil
	}
	settings := config.ParseTrackerConnection(req.GetConnection())
	if !settings.Valid() {
		return errorAllStates(req.GetExternalIds(), firstValidationMessage(settings)), nil
	}

	ids := req.GetExternalIds()
	if len(ids) == 0 {
		return &pluginv1.GetTrackerIssuesResponse{}, nil
	}

	ep := endpointOf(settings)
	out := make([]*pluginv1.TrackerIssueState, 0, len(ids))
	for start := 0; start < len(ids); start += maxBatchSize {
		end := min(start+maxBatchSize, len(ids))
		chunk := ids[start:end]

		if ctx.Err() != nil {
			for _, id := range ids[start:] {
				out = append(out, &pluginv1.TrackerIssueState{
					ExternalId: id,
					Outcome:    outcomeError,
					Message:    "Miru status check was canceled before completing.",
				})
			}
			break
		}

		resp, err := s.client.GetIssues(ctx, ep, chunk)
		if err != nil {
			msg, _ := mapTransientError(err, settings.APIKey)
			for _, id := range chunk {
				out = append(out, &pluginv1.TrackerIssueState{
					ExternalId: id,
					Outcome:    outcomeError,
					Message:    msg,
				})
			}
			continue
		}

		byID := make(map[string]miruclient.TrackerIssueStateDto, len(resp.States))
		for _, st := range resp.States {
			byID[st.ExternalID] = st
		}
		for _, id := range chunk {
			st, ok := byID[id]
			if !ok {
				out = append(out, &pluginv1.TrackerIssueState{
					ExternalId: id,
					Outcome:    outcomeError,
					Message:    "Miru did not return a status for this issue.",
				})
				continue
			}
			outcome := normalizeStateOutcome(st.Outcome)
			wireStatus := normalizeWireStatus(st.Status)
			message := config.Redact(strings.TrimSpace(st.Message), settings.APIKey)
			if outcome == outcomeFound && wireStatus == "" {
				outcome = outcomeError
				if message == "" {
					message = "Miru returned an unrecognized issue status."
				}
			}
			item := &pluginv1.TrackerIssueState{
				ExternalId:       id,
				Outcome:          outcome,
				Status:           wireStatus,
				StatusGeneration: st.StatusGeneration,
				Note:             config.Redact(strings.TrimSpace(st.Note), settings.APIKey),
				Message:          message,
			}
			if st.UpdatedAtMs != nil && *st.UpdatedAtMs > 0 {
				item.UpdatedAt = timestamppb.New(time.UnixMilli(*st.UpdatedAtMs).UTC())
			}
			out = append(out, item)
		}
	}
	return &pluginv1.GetTrackerIssuesResponse{States: out}, nil
}

// SetIssueStatus pushes a generation-ordered status transition from Silo to Miru.
func (s *Server) SetIssueStatus(ctx context.Context, req *pluginv1.SetTrackerIssueStatusRequest) (*pluginv1.SetTrackerIssueStatusResponse, error) {
	if errMsg := validateCapabilityID(req.GetCapabilityId()); errMsg != "" {
		return &pluginv1.SetTrackerIssueStatusResponse{Outcome: outcomeRetry, Message: errMsg}, nil
	}
	settings := config.ParseTrackerConnection(req.GetConnection())
	if !settings.Valid() {
		return &pluginv1.SetTrackerIssueStatusResponse{
			Outcome: outcomeRetry,
			Message: firstValidationMessage(settings),
		}, nil
	}
	extID := sanitizeExternalID(req.GetExternalId(), "")
	if extID == "" {
		return &pluginv1.SetTrackerIssueStatusResponse{Outcome: outcomeMissing}, nil
	}

	resp, err := s.client.SetIssueStatus(ctx, endpointOf(settings), extID, miruclient.SetTrackerIssueStatusRequest{
		Status:      normalizeWireStatus(req.GetStatus()),
		Generation:  req.GetGeneration(),
		OperationID: strings.TrimSpace(req.GetOperationId()),
	})
	if err != nil {
		if isExplicitMissing(err) {
			return &pluginv1.SetTrackerIssueStatusResponse{Outcome: outcomeMissing}, nil
		}
		msg, retryAfter := mapTransientError(err, settings.APIKey)
		return &pluginv1.SetTrackerIssueStatusResponse{
			Outcome:           outcomeRetry,
			Message:           msg,
			RetryAfterSeconds: retryAfter,
		}, nil
	}
	return &pluginv1.SetTrackerIssueStatusResponse{
		Outcome:           normalizeSetStatusOutcome(resp.Outcome),
		Status:            normalizeWireStatus(resp.Status),
		Message:           config.Redact(strings.TrimSpace(resp.Message), settings.APIKey),
		RetryAfterSeconds: derefInt32(resp.RetryAfterSeconds),
	}, nil
}

// PostMessage idempotently relays a Silo comment onto a Miru tracked issue.
func (s *Server) PostMessage(ctx context.Context, req *pluginv1.PostTrackerMessageRequest) (*pluginv1.PostTrackerMessageResponse, error) {
	if errMsg := validateCapabilityID(req.GetCapabilityId()); errMsg != "" {
		return &pluginv1.PostTrackerMessageResponse{Outcome: outcomeRejected, Message: errMsg}, nil
	}
	settings := config.ParseTrackerConnection(req.GetConnection())
	if !settings.Valid() {
		return &pluginv1.PostTrackerMessageResponse{
			Outcome: outcomeRetry,
			Message: firstValidationMessage(settings),
		}, nil
	}
	extID := sanitizeExternalID(req.GetExternalId(), "")
	if extID == "" {
		return &pluginv1.PostTrackerMessageResponse{Outcome: outcomeMissing}, nil
	}

	msg := req.GetMessage()
	dto := miruclient.PostTrackerMessageRequest{
		SiloMessageID:     sanitizeSingleLine(msg.GetSiloMessageId(), maxSiloIDUTF16),
		Seq:               msg.GetSeq(),
		AuthorRole:        sanitizeSingleLine(msg.GetAuthorRole(), 32),
		AuthorDisplayName: sanitizeSingleLine(msg.GetAuthorDisplayName(), maxAuthorLabelUTF16),
		Body:              sanitizeMultiline(msg.GetBody(), maxMessageUTF16),
	}
	if ts := msg.GetCreatedAt(); ts != nil && ts.IsValid() {
		ms := ts.AsTime().UnixMilli()
		dto.CreatedAtMs = &ms
	}

	resp, err := s.client.PostMessage(ctx, endpointOf(settings), extID, dto)
	if err != nil {
		if isExplicitMissing(err) {
			return &pluginv1.PostTrackerMessageResponse{Outcome: outcomeMissing}, nil
		}
		var httpErr *miruclient.HTTPError
		if errors.As(err, &httpErr) && isPermanentRejectStatus(httpErr.StatusCode) {
			detail := httpErr.Detail
			if detail == "" {
				detail = "Miru rejected this comment."
			}
			return &pluginv1.PostTrackerMessageResponse{
				Outcome: outcomeRejected,
				Message: config.Redact(detail, settings.APIKey),
			}, nil
		}
		errText, retryAfter := mapTransientError(err, settings.APIKey)
		return &pluginv1.PostTrackerMessageResponse{
			Outcome:           outcomeRetry,
			Message:           errText,
			RetryAfterSeconds: retryAfter,
		}, nil
	}

	return &pluginv1.PostTrackerMessageResponse{
		Outcome:           normalizePostMessageOutcome(resp.Outcome),
		ExternalMessageId: sanitizeExternalID(resp.ExternalMessageID, settings.APIKey),
		Message:           config.Redact(strings.TrimSpace(resp.Message), settings.APIKey),
		RetryAfterSeconds: derefInt32(resp.RetryAfterSeconds),
	}, nil
}

// GetMessages cursor-paginates Miru admin replies back to Silo without echo loops.
func (s *Server) GetMessages(ctx context.Context, req *pluginv1.GetTrackerMessagesRequest) (*pluginv1.GetTrackerMessagesResponse, error) {
	if errMsg := validateCapabilityID(req.GetCapabilityId()); errMsg != "" {
		return &pluginv1.GetTrackerMessagesResponse{Outcome: outcomeRetry, Message: errMsg}, nil
	}
	settings := config.ParseTrackerConnection(req.GetConnection())
	if !settings.Valid() {
		return &pluginv1.GetTrackerMessagesResponse{
			Outcome: outcomeRetry,
			Message: firstValidationMessage(settings),
		}, nil
	}
	extID := sanitizeExternalID(req.GetExternalId(), "")
	if extID == "" {
		return &pluginv1.GetTrackerMessagesResponse{Outcome: outcomeMissing}, nil
	}

	limit := int(req.GetLimit())
	if limit <= 0 {
		limit = defaultMsgLimit
	} else if limit > maxMsgLimit {
		limit = maxMsgLimit
	}

	resp, err := s.client.GetMessages(ctx, endpointOf(settings), extID, strings.TrimSpace(req.GetCursor()), limit)
	if err != nil {
		if isExplicitMissing(err) {
			return &pluginv1.GetTrackerMessagesResponse{Outcome: outcomeMissing}, nil
		}
		errText, retryAfter := mapTransientError(err, settings.APIKey)
		return &pluginv1.GetTrackerMessagesResponse{
			Outcome:           outcomeRetry,
			Message:           errText,
			RetryAfterSeconds: retryAfter,
		}, nil
	}

	out := &pluginv1.GetTrackerMessagesResponse{
		Outcome:           normalizeGetMessagesOutcome(resp.Outcome),
		NextCursor:        sanitizeCursor(resp.NextCursor, settings.APIKey),
		ResumeCursor:      sanitizeCursor(resp.ResumeCursor, settings.APIKey),
		Message:           config.Redact(strings.TrimSpace(resp.Message), settings.APIKey),
		RetryAfterSeconds: derefInt32(resp.RetryAfterSeconds),
	}
	for _, m := range resp.Messages {
		extMsgID := sanitizeExternalID(m.ExternalMessageID, settings.APIKey)
		if extMsgID == "" {
			continue
		}
		item := &pluginv1.TrackerInboundMessage{
			ExternalMessageId: extMsgID,
			Body:              config.Redact(m.Body, settings.APIKey),
			AuthorLabel:       config.Redact(strings.TrimSpace(m.AuthorLabel), settings.APIKey),
			ReporterVisible:   m.ReporterVisible,
			SiloMessageId:     sanitizeExternalID(m.SiloMessageID, settings.APIKey),
		}
		if m.CreatedAtMs > 0 {
			item.CreatedAt = timestamppb.New(time.UnixMilli(m.CreatedAtMs).UTC())
		}
		out.Messages = append(out.Messages, item)
	}
	return out, nil
}

func endpointOf(s config.TrackerSettings) miruclient.Endpoint {
	return miruclient.Endpoint{
		BaseURL:          s.BaseURL,
		EndpointID:       s.EndpointID,
		Secret:           s.APIKey,
		AuthMode:         s.AuthMode,
		AllowPrivateURLs: s.AllowPrivateURLs,
	}
}

func buildCreateRequest(issue *pluginv1.TrackerIssue) miruclient.CreateTrackerIssueRequest {
	if issue == nil {
		return miruclient.CreateTrackerIssueRequest{Category: "other"}
	}
	siloIssueID := sanitizeSingleLine(issue.GetSiloIssueId(), maxSiloIDUTF16)
	filingRef := sanitizeSingleLine(issue.GetFilingRef(), maxSiloIDUTF16)
	if filingRef == "" {
		filingRef = siloIssueID
	}
	category := sanitizeSingleLine(issue.GetCategory(), 64)
	if category == "" {
		category = "other"
	}

	dto := miruclient.CreateTrackerIssueRequest{
		SiloIssueID:       siloIssueID,
		FilingRef:         filingRef,
		TargetKind:        sanitizeSingleLine(issue.GetTargetKind(), 64),
		Title:             sanitizeSingleLine(issue.GetTitle(), maxTitleUTF16),
		IDs:               copyBoundedIDMap(issue.GetIds()),
		EpisodeTitle:      sanitizeSingleLine(issue.GetEpisodeTitle(), maxTitleUTF16),
		EpisodeIDs:        copyBoundedIDMap(issue.GetEpisodeIds()),
		EpisodeAirDate:    sanitizeSingleLine(issue.GetEpisodeAirDate(), 64),
		Numbering:         sanitizeSingleLine(issue.GetNumbering(), 64),
		Category:          category,
		VersionLabel:      sanitizeSingleLine(issue.GetVersionLabel(), maxVersionLabelUTF16),
		Message:           sanitizeTrackerIssueMessage(issue.GetMessage(), maxMessageUTF16),
		FilingUnconfirmed: issue.GetFilingUnconfirmed(),
	}
	if y := int(issue.GetYear()); y > 0 {
		dto.Year = &y
	}
	if issue.SeasonNumber != nil {
		sn := int(issue.GetSeasonNumber())
		dto.SeasonNumber = &sn
	}
	if issue.EpisodeNumber != nil {
		en := int(issue.GetEpisodeNumber())
		dto.EpisodeNumber = &en
	}
	if v := issue.GetVersion(); v != nil {
		// Privacy invariants: never read or forward library_root, and omit library_id/library_name.
		ver := &miruclient.TrackerVersionDto{
			Resolution:   sanitizeSingleLine(v.GetResolution(), 64),
			DynamicRange: sanitizeSingleLine(v.GetDynamicRange(), 64),
			VideoCodec:   sanitizeSingleLine(v.GetVideoCodec(), 64),
			Edition:      sanitizeSingleLine(v.GetEdition(), 128),
		}
		if w := int(v.GetWidth()); w > 0 {
			ver.Width = &w
		}
		if h := int(v.GetHeight()); h > 0 {
			ver.Height = &h
		}
		dto.Version = ver
	}
	if rep := issue.GetReporter(); rep != nil {
		dn := sanitizeSingleLine(rep.GetDisplayName(), maxAuthorLabelUTF16)
		email := sanitizeSingleLine(rep.GetEmail(), maxEmailUTF16)
		if dn != "" || email != "" {
			dto.Reporter = &miruclient.TrackerReporterDto{
				DisplayName: dn,
				Email:       email,
			}
		}
	}
	if ts := issue.GetCreatedAt(); ts != nil && ts.IsValid() {
		ms := ts.AsTime().UnixMilli()
		dto.CreatedAtMs = &ms
	}
	return dto
}

// sanitizeTrackerIssueMessage strips disallowed control characters and bounds
// Silo's composed message to Miru's UTF-16 limit while preserving the trailing
// "Silo issue <id>" reference footer line whenever present.
func sanitizeTrackerIssueMessage(raw string, maxUTF16 int) string {
	clean := stripDisallowedControls(raw, true)
	clean = strings.TrimSpace(clean)
	if utf16Len(clean) <= maxUTF16 {
		return clean
	}

	const footerMarker = "\nSilo issue "
	if idx := strings.LastIndex(clean, footerMarker); idx > 0 {
		footer := clean[idx:]
		footerUnits := utf16Len(footer)
		ellipsisUnits := utf16Len(truncationEllipsis)
		if footerUnits+ellipsisUnits < maxUTF16 {
			prefixBudget := maxUTF16 - footerUnits - ellipsisUnits
			prefix := strings.TrimRight(truncateUTF16(clean[:idx], prefixBudget), " \t\r\n")
			return prefix + truncationEllipsis + footer
		}
	}

	ellipsisUnits := utf16Len(truncationEllipsis)
	if maxUTF16 > ellipsisUnits {
		return strings.TrimRight(truncateUTF16(clean, maxUTF16-ellipsisUnits), " \t\r\n") + truncationEllipsis
	}
	return truncateUTF16(clean, maxUTF16)
}

func sanitizeMultiline(raw string, maxUTF16 int) string {
	clean := strings.TrimSpace(stripDisallowedControls(raw, true))
	if utf16Len(clean) <= maxUTF16 {
		return clean
	}
	ellipsisUnits := utf16Len(truncationEllipsis)
	if maxUTF16 > ellipsisUnits {
		return strings.TrimRight(truncateUTF16(clean, maxUTF16-ellipsisUnits), " \t\r\n") + truncationEllipsis
	}
	return truncateUTF16(clean, maxUTF16)
}

func sanitizeSingleLine(raw string, maxUTF16 int) string {
	clean := strings.TrimSpace(stripDisallowedControls(raw, false))
	return truncateUTF16(clean, maxUTF16)
}

func stripDisallowedControls(s string, allowMultiline bool) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\n' || r == '\r' || r == '\t' {
			if allowMultiline {
				b.WriteRune(r)
			} else {
				b.WriteByte(' ')
			}
			continue
		}
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

func truncateUTF16(s string, maxUnits int) string {
	if maxUnits <= 0 || s == "" {
		return ""
	}
	units := 0
	for i, r := range s {
		rl := utf16.RuneLen(r)
		if units+rl > maxUnits {
			return s[:i]
		}
		units += rl
	}
	return s
}

func validateCapabilityID(id string) string {
	if id == "" || id == config.CapabilityIssueTracker {
		return ""
	}
	return "Unknown Miru issue tracker capability ID."
}

func firstValidationMessage(s config.TrackerSettings) string {
	if s.FormError != "" {
		return s.FormError
	}
	for _, key := range []string{"endpoint_id", "auth_mode", "allow_private_urls"} {
		if msg, ok := s.FieldErrors[key]; ok && msg != "" {
			return msg
		}
	}
	return "The Miru issue tracker connection settings are invalid."
}

func mapTestError(err error, secret string) string {
	var httpErr *miruclient.HTTPError
	if !errors.As(err, &httpErr) {
		return "Could not reach Miru. Check the base URL and network connectivity."
	}
	if httpErr.StatusCode >= 300 && httpErr.StatusCode < 400 {
		return "Miru returned an HTTP redirect, which is not followed for tracker credentials. Update the Miru base URL to its final scheme and host."
	}
	switch httpErr.StatusCode {
	case http.StatusUnauthorized:
		return "Miru rejected the credentials. Verify the endpoint ID, webhook secret, and auth mode (silo_v1 endpoints are not compatible; use miru_v1 or bearer_token)."
	case http.StatusForbidden:
		return "Miru denied access. Ensure the inbound endpoint is bound to this Silo server and has the reported_issues topic enabled."
	case http.StatusConflict:
		return "Reported issues are disabled on Miru (ENABLE_REPORTED_ISSUES=false)."
	case http.StatusNotFound:
		return "Miru issue tracker endpoint was not found. Verify the Miru base URL, endpoint ID, and that Miru includes MRU-380."
	case http.StatusTooManyRequests:
		return "Miru rate-limited the connection test. Try again in a moment."
	case http.StatusServiceUnavailable:
		return "Miru is temporarily unavailable or routed to a standby follower."
	default:
		if httpErr.Detail != "" {
			return config.Redact(httpErr.Detail, secret)
		}
		return "Miru returned an unexpected error while testing the connection."
	}
}

func mapCreateError(err error, secret string) *pluginv1.CreateTrackerIssueResponse {
	var httpErr *miruclient.HTTPError
	if !errors.As(err, &httpErr) {
		// Network failure or timeout: Miru may have persisted before the response dropped.
		return &pluginv1.CreateTrackerIssueResponse{
			Outcome:      outcomeRetry,
			Message:      "Miru did not respond in time.",
			NothingFiled: false,
		}
	}
	if httpErr.StatusCode >= 300 && httpErr.StatusCode < 400 {
		return &pluginv1.CreateTrackerIssueResponse{
			Outcome:      outcomeRetry,
			Message:      "Miru returned an HTTP redirect, which is not followed. Update the Miru base URL to its final scheme and host.",
			NothingFiled: true,
		}
	}
	switch httpErr.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return &pluginv1.CreateTrackerIssueResponse{
			Outcome:      outcomeRetry,
			Message:      "Miru rejected the credentials or endpoint scope; check tracker settings.",
			NothingFiled: true,
		}
	case http.StatusConflict:
		return &pluginv1.CreateTrackerIssueResponse{
			Outcome:           outcomeRetry,
			Message:           "Reported issues are disabled in Miru.",
			RetryAfterSeconds: disabledRetrySecs,
			NothingFiled:      true,
		}
	case http.StatusTooManyRequests:
		retry := httpErr.RetryAfterSeconds
		if retry <= 0 {
			retry = defaultRetrySecs
		}
		return &pluginv1.CreateTrackerIssueResponse{
			Outcome:           outcomeRetry,
			Message:           "Miru is rate-limiting tracker requests.",
			RetryAfterSeconds: retry,
			NothingFiled:      true,
		}
	case http.StatusServiceUnavailable:
		retry := httpErr.RetryAfterSeconds
		if retry <= 0 {
			retry = defaultRetrySecs
		}
		// Only mark NothingFiled when the 503 is demonstrably Miru's leader-only rejection;
		// a proxy 503 may occur after Miru committed the issue.
		nothingFiled := strings.Contains(strings.ToLower(httpErr.Detail), "leader")
		return &pluginv1.CreateTrackerIssueResponse{
			Outcome:           outcomeRetry,
			Message:           "Miru is temporarily unavailable.",
			RetryAfterSeconds: retry,
			NothingFiled:      nothingFiled,
		}
	case http.StatusNotFound:
		return &pluginv1.CreateTrackerIssueResponse{
			Outcome:      outcomeRetry,
			Message:      "Miru issue tracker endpoint was not found.",
			NothingFiled: true,
		}
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		msg := httpErr.Detail
		if msg == "" {
			msg = "Miru rejected this issue payload."
		}
		return &pluginv1.CreateTrackerIssueResponse{
			Outcome:      outcomeHeld,
			Message:      config.Redact(msg, secret),
			NothingFiled: true,
		}
	default:
		// 5xx: server may have written before failing.
		return &pluginv1.CreateTrackerIssueResponse{
			Outcome:           outcomeRetry,
			Message:           "Miru returned a temporary server error.",
			RetryAfterSeconds: httpErr.RetryAfterSeconds,
			NothingFiled:      false,
		}
	}
}

func mapTransientError(err error, secret string) (string, int32) {
	var httpErr *miruclient.HTTPError
	if !errors.As(err, &httpErr) {
		return "Miru did not respond in time.", 0
	}
	if httpErr.StatusCode >= 300 && httpErr.StatusCode < 400 {
		return "Miru returned an HTTP redirect, which is not followed; check the Miru base URL.", 0
	}
	switch httpErr.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return "Miru rejected the credentials or endpoint scope; check tracker settings.", 0
	case http.StatusConflict:
		return "Reported issues are disabled in Miru.", disabledRetrySecs
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		retry := httpErr.RetryAfterSeconds
		if retry <= 0 {
			retry = defaultRetrySecs
		}
		return "Miru is temporarily unavailable or rate-limited.", retry
	default:
		if httpErr.Detail != "" {
			return config.Redact(httpErr.Detail, secret), httpErr.RetryAfterSeconds
		}
		return "Miru returned a temporary error.", httpErr.RetryAfterSeconds
	}
}

func isExplicitMissing(err error) bool {
	var httpErr *miruclient.HTTPError
	return errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusNotFound && httpErr.Outcome == outcomeMissing
}

func isPermanentRejectStatus(code int) bool {
	return code == http.StatusBadRequest || code == http.StatusRequestEntityTooLarge || code == http.StatusUnprocessableEntity
}

func errorAllStates(ids []string, message string) *pluginv1.GetTrackerIssuesResponse {
	states := make([]*pluginv1.TrackerIssueState, 0, len(ids))
	for _, id := range ids {
		states = append(states, &pluginv1.TrackerIssueState{
			ExternalId: id,
			Outcome:    outcomeError,
			Message:    message,
		})
	}
	return &pluginv1.GetTrackerIssuesResponse{States: states}
}

// sanitizeExternalID validates an opaque issue or message ID against length,
// control characters, path-traversal segments, path separators, and secret leaks.
func sanitizeExternalID(raw, secret string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxExternalIDBytes {
		return ""
	}
	if trimmed == "." || trimmed == ".." || strings.ContainsAny(trimmed, "/\\") {
		return ""
	}
	if hasControlChar(trimmed) {
		return ""
	}
	if secret != "" && config.ContainsSecret(trimmed, secret) {
		return ""
	}
	return trimmed
}

// sanitizeCursor validates an opaque pagination cursor against length,
// control characters, and secret leaks while permitting cursor characters like '/'.
func sanitizeCursor(raw, secret string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxExternalIDBytes || hasControlChar(trimmed) {
		return ""
	}
	if secret != "" && config.ContainsSecret(trimmed, secret) {
		return ""
	}
	return trimmed
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
			return true
		}
	}
	return false
}

func sanitizeExternalURL(raw, secret string) string {
	if !config.IsSafeWebLink(raw, secret) {
		return ""
	}
	return strings.TrimSpace(raw)
}

func normalizeWireStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "open":
		return "open"
	case "resolved", "dismissed", "closed":
		return "resolved"
	default:
		return ""
	}
}

func normalizeCreateOutcome(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case outcomeCreated, outcomeFound, outcomeUnsupported, outcomeHeld, outcomeRetry:
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return outcomeRetry
	}
}

func normalizeFindOutcome(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case outcomeFound, outcomeNotFound, outcomeRetry:
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return outcomeRetry
	}
}

func normalizeStateOutcome(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case outcomeFound, outcomeMissing, outcomeError:
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return outcomeError
	}
}

func normalizeSetStatusOutcome(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case outcomeDone, outcomeMissing, outcomeRetry:
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return outcomeRetry
	}
}

func normalizePostMessageOutcome(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case outcomePosted, outcomeFound, outcomeMissing, outcomeRejected, outcomeRetry:
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return outcomeRetry
	}
}

func normalizeGetMessagesOutcome(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case outcomeOK, outcomeMissing, outcomeExpired, outcomeRetry:
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return outcomeRetry
	}
}

func derefInt32(v *int32) int32 {
	if v == nil || *v < 0 {
		return 0
	}
	return *v
}

func copyBoundedIDMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make(map[string]string, min(len(keys), maxExternalIDMapSize))
	for _, k := range keys {
		if len(out) >= maxExternalIDMapSize {
			break
		}
		tk := sanitizeSingleLine(k, maxExternalIDMapUTF16)
		tv := sanitizeSingleLine(in[k], maxExternalIDMapUTF16)
		if tk != "" && tv != "" {
			out[tk] = tv
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
