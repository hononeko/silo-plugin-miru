package miruclient

// ProblemDetails decodes RFC 7807 error payloads returned by Miru.
type ProblemDetails struct {
	Type   string `json:"type,omitempty"`
	Title  string `json:"title,omitempty"`
	Status int    `json:"status,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// TrackerReporterDto mirrors Miru's IssueTrackerReporterDto.
type TrackerReporterDto struct {
	DisplayName string `json:"displayName,omitempty"`
	Email       string `json:"email,omitempty"`
}

// TrackerVersionDto mirrors Miru's IssueTrackerVersionDto.
// Intentionally omits Silo's server-local library_root filesystem path as well
// as library_id/library_name unless explicitly opted in.
type TrackerVersionDto struct {
	Resolution   string `json:"resolution,omitempty"`
	Width        *int   `json:"width,omitempty"`
	Height       *int   `json:"height,omitempty"`
	DynamicRange string `json:"dynamicRange,omitempty"`
	VideoCodec   string `json:"videoCodec,omitempty"`
	Edition      string `json:"edition,omitempty"`
}

// CreateTrackerIssueRequest mirrors Miru's CreateTrackerIssueRequestDto.
type CreateTrackerIssueRequest struct {
	SiloIssueID       string              `json:"siloIssueId"`
	FilingRef         string              `json:"filingRef,omitempty"`
	TargetKind        string              `json:"targetKind"`
	Title             string              `json:"title,omitempty"`
	Year              *int                `json:"year,omitempty"`
	IDs               map[string]string   `json:"ids,omitempty"`
	SeasonNumber      *int                `json:"seasonNumber,omitempty"`
	EpisodeNumber     *int                `json:"episodeNumber,omitempty"`
	EpisodeTitle      string              `json:"episodeTitle,omitempty"`
	EpisodeIDs        map[string]string   `json:"episodeIds,omitempty"`
	EpisodeAirDate    string              `json:"episodeAirDate,omitempty"`
	Numbering         string              `json:"numbering,omitempty"`
	Category          string              `json:"category"`
	VersionLabel      string              `json:"versionLabel,omitempty"`
	Version           *TrackerVersionDto  `json:"version,omitempty"`
	Message           string              `json:"message"`
	Reporter          *TrackerReporterDto `json:"reporter,omitempty"`
	CreatedAtMs       *int64              `json:"createdAtMs,omitempty"`
	FilingUnconfirmed bool                `json:"filingUnconfirmed"`
}

// CreateTrackerIssueResponse mirrors Miru's CreateTrackerIssueResponseDto.
type CreateTrackerIssueResponse struct {
	Outcome           string `json:"outcome"`
	ExternalID        string `json:"externalId,omitempty"`
	ExternalURL       string `json:"externalUrl,omitempty"`
	Status            string `json:"status,omitempty"`
	Message           string `json:"message,omitempty"`
	RetryAfterSeconds *int32 `json:"retryAfterSeconds,omitempty"`
	NothingFiled      bool   `json:"nothingFiled"`
}

// FindTrackerIssueResponse mirrors Miru's FindTrackerIssueResponseDto.
type FindTrackerIssueResponse struct {
	Outcome           string `json:"outcome"`
	ExternalID        string `json:"externalId,omitempty"`
	ExternalURL       string `json:"externalUrl,omitempty"`
	Status            string `json:"status,omitempty"`
	Message           string `json:"message,omitempty"`
	RetryAfterSeconds *int32 `json:"retryAfterSeconds,omitempty"`
}

// GetTrackerIssuesRequest mirrors Miru's GetTrackerIssuesRequestDto.
type GetTrackerIssuesRequest struct {
	ExternalIDs []string `json:"externalIds"`
}

// TrackerIssueStateDto mirrors Miru's TrackerIssueStateDto.
type TrackerIssueStateDto struct {
	ExternalID       string `json:"externalId"`
	Outcome          string `json:"outcome"`
	Status           string `json:"status,omitempty"`
	UpdatedAtMs      *int64 `json:"updatedAtMs,omitempty"`
	Message          string `json:"message,omitempty"`
	StatusGeneration int64  `json:"statusGeneration"`
	Note             string `json:"note,omitempty"`
}

// GetTrackerIssuesResponse mirrors Miru's GetTrackerIssuesResponseDto.
type GetTrackerIssuesResponse struct {
	States []TrackerIssueStateDto `json:"states"`
}

// SetTrackerIssueStatusRequest mirrors Miru's SetTrackerIssueStatusRequestDto.
type SetTrackerIssueStatusRequest struct {
	Status      string `json:"status"`
	Generation  int64  `json:"generation"`
	OperationID string `json:"operationId,omitempty"`
}

// SetTrackerIssueStatusResponse mirrors Miru's SetTrackerIssueStatusResponseDto.
type SetTrackerIssueStatusResponse struct {
	Outcome           string `json:"outcome"`
	Status            string `json:"status,omitempty"`
	Message           string `json:"message,omitempty"`
	RetryAfterSeconds *int32 `json:"retryAfterSeconds,omitempty"`
}

// PostTrackerMessageRequest mirrors Miru's PostTrackerMessageRequestDto.
type PostTrackerMessageRequest struct {
	SiloMessageID     string `json:"siloMessageId"`
	Seq               int64  `json:"seq"`
	AuthorRole        string `json:"authorRole"`
	AuthorDisplayName string `json:"authorDisplayName,omitempty"`
	Body              string `json:"body"`
	CreatedAtMs       *int64 `json:"createdAtMs,omitempty"`
}

// PostTrackerMessageResponse mirrors Miru's PostTrackerMessageResponseDto.
type PostTrackerMessageResponse struct {
	Outcome           string `json:"outcome"`
	ExternalMessageID string `json:"externalMessageId,omitempty"`
	Message           string `json:"message,omitempty"`
	RetryAfterSeconds *int32 `json:"retryAfterSeconds,omitempty"`
}

// TrackerInboundMessageDto mirrors Miru's TrackerInboundMessageDto.
type TrackerInboundMessageDto struct {
	ExternalMessageID string `json:"externalMessageId"`
	Body              string `json:"body"`
	CreatedAtMs       int64  `json:"createdAtMs"`
	AuthorLabel       string `json:"authorLabel,omitempty"`
	ReporterVisible   bool   `json:"reporterVisible"`
	SiloMessageID     string `json:"siloMessageId,omitempty"`
}

// GetTrackerMessagesResponse mirrors Miru's GetTrackerMessagesResponseDto.
type GetTrackerMessagesResponse struct {
	Outcome           string                     `json:"outcome"`
	Messages          []TrackerInboundMessageDto `json:"messages"`
	NextCursor        string                     `json:"nextCursor,omitempty"`
	ResumeCursor      string                     `json:"resumeCursor,omitempty"`
	Message           string                     `json:"message,omitempty"`
	RetryAfterSeconds *int32                     `json:"retryAfterSeconds,omitempty"`
}

// TrackerTestResponse mirrors Miru's IssueTrackerTestResponseDto.
type TrackerTestResponse struct {
	OK               bool   `json:"ok"`
	Message          string `json:"message"`
	SourceType       string `json:"sourceType"`
	SourceInstanceID string `json:"sourceInstanceId"`
}

// InboundWebhookReceiptResponse mirrors Miru's InboundWebhookReceiptResponse
// returned by POST /api/v1/webhooks/inbound/{endpointId}.
type InboundWebhookReceiptResponse struct {
	Status     string   `json:"status"`
	EndpointID string   `json:"endpointId"`
	Topics     []string `json:"topics"`
	Relayed    bool     `json:"relayed"`
}

// InboundEventPayload is sent to Miru's POST /api/v1/webhooks/inbound/{endpointId}
// and matches Miru's SiloInboundWebhookClassifier ("silo") wire format.
type InboundEventPayload struct {
	Event         string         `json:"event"`
	Test          bool           `json:"test,omitempty"`
	EventID       string         `json:"event_id,omitempty"`
	Source        string         `json:"source"`
	PluginVersion string         `json:"plugin_version,omitempty"`
	OccurredAt    string         `json:"occurred_at,omitempty"`
	Data          map[string]any `json:"data,omitempty"`
}
