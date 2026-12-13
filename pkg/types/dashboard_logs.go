package types

import "time"

// DashboardToolCallSummary is the lean row representation returned in list & SSE responses.
type DashboardToolCallSummary struct {
	ID              int64     `json:"id"`
	StartedAt       time.Time `json:"started_at"`
	DurationMs      int64     `json:"duration_ms"`
	GatewayMs       int64     `json:"gateway_ms"`
	UpstreamMs      int64     `json:"upstream_ms"`
	Status          string    `json:"status"`
	CallKind        string    `json:"call_kind"`
	GroupName       string    `json:"group_name,omitempty"`
	ServerName      string    `json:"server_name"`
	ToolName        string    `json:"tool_name"`
	CanonicalName   string    `json:"canonical_name,omitempty"`
	Transport       string    `json:"transport,omitempty"`
	ClientName      string    `json:"client_name"`
	ClientVersion   string    `json:"client_version,omitempty"`
	ClientIP        string    `json:"client_ip,omitempty"`
	RemoteAddr      string    `json:"remote_addr,omitempty"`
	ForwardedFor    string    `json:"forwarded_for,omitempty"`
	UserAgent       string    `json:"user_agent,omitempty"`
	Endpoint        string    `json:"endpoint,omitempty"`
	SessionID       string    `json:"session_id,omitempty"`
	JSONRPCID       string    `json:"jsonrpc_id,omitempty"`
	ErrorCode       string    `json:"error_code,omitempty"`
	ErrorMessage    string    `json:"error_message,omitempty"`
	RequestPreview  string    `json:"request_preview,omitempty"`
	ResponsePreview string    `json:"response_preview,omitempty"`
	RequestBytes    int64     `json:"request_bytes"`
	ResponseBytes   int64     `json:"response_bytes"`
	Truncated       bool      `json:"truncated"`
	Source          string    `json:"source,omitempty"` // "hot" | "archive"
	ArchiveFile     string    `json:"archive_file,omitempty"`
}

// DashboardToolCallDetail extends the summary with sanitized raw request/response/headers.
type DashboardToolCallDetail struct {
	DashboardToolCallSummary
	Headers     map[string]string `json:"headers,omitempty"`
	RequestRaw  string            `json:"request_raw,omitempty"`
	ResponseRaw string            `json:"response_raw,omitempty"`
}

// DashboardLogListResponse is returned for both hot log pagination and archive row pagination.
type DashboardLogListResponse struct {
	Items       []DashboardToolCallSummary `json:"items"`
	Total       int64                      `json:"total"`
	Page        int                        `json:"page"`
	PageSize    int                        `json:"page_size"`
	TotalPages  int                        `json:"total_pages"`
	HasMore     bool                       `json:"has_more"`
	Source      string                     `json:"source"` // "hot" | "archive"
	ArchiveFile string                     `json:"archive_file,omitempty"`
}

// DashboardLogStreamEvent is sent over SSE (/api/dashboard/logs/stream).
type DashboardLogStreamEvent struct {
	Type string                    `json:"type"` // "call_started" | "call_finished" | "logs_cleared" | "archive_rolled"
	Call *DashboardToolCallSummary `json:"call,omitempty"`
}

// DashboardLogArchiveFile describes one immutable Zstd-compressed Parquet archive file.
type DashboardLogArchiveFile struct {
	FileName      string    `json:"file_name"`
	MinLogID      int64     `json:"min_log_id"`
	MaxLogID      int64     `json:"max_log_id"`
	RowCount      int64     `json:"row_count"`
	RowGroupCount int       `json:"row_group_count"`
	MinStartedAt  time.Time `json:"min_started_at"`
	MaxStartedAt  time.Time `json:"max_started_at"`
	FileSizeBytes int64     `json:"file_size_bytes"`
	RawBytesTotal int64     `json:"raw_bytes_total"`
	Compression   string    `json:"compression"`
	CreatedAt     time.Time `json:"created_at"`
}

// DashboardLogArchivesResponse summarizes archive files and hot table stats.
type DashboardLogArchivesResponse struct {
	ArchiveDir     string                    `json:"archive_dir"`
	HotRowCount    int64                     `json:"hot_row_count"`
	MaxHotRows     int                       `json:"max_hot_rows"`
	TotalArchives  int                       `json:"total_archives"`
	TotalArchived  int64                     `json:"total_archived_rows"`
	TotalSizeBytes int64                     `json:"total_size_bytes"`
	Archives       []DashboardLogArchiveFile `json:"archives"`
}

// DashboardInboundSession represents a downstream AI client session observed by the gateway.
type DashboardInboundSession struct {
	SessionID     string    `json:"session_id"`
	ClientName    string    `json:"client_name"`
	ClientVersion string    `json:"client_version,omitempty"`
	ClientIP      string    `json:"client_ip,omitempty"`
	UserAgent     string    `json:"user_agent,omitempty"`
	Endpoint      string    `json:"endpoint,omitempty"`
	GroupName     string    `json:"group_name,omitempty"`
	Transport     string    `json:"transport,omitempty"`
	CallCount     int64     `json:"call_count"`
	ErrorCount    int64     `json:"error_count"`
	FirstSeenAt   time.Time `json:"first_seen_at"`
	LastActiveAt  time.Time `json:"last_active_at"`
}

// DashboardUpstreamSession represents a managed stateful upstream MCP connection.
type DashboardUpstreamSession struct {
	ServerName     string    `json:"server_name"`
	Transport      string    `json:"transport,omitempty"`
	SessionMode    string    `json:"session_mode"`
	CreatedAt      time.Time `json:"created_at"`
	LastUsedAt     time.Time `json:"last_used_at"`
	IdleTimeoutSec int       `json:"idle_timeout_sec"`
	Status         string    `json:"status"`
}

// DashboardSessionsResponse backs the Session tab in the Logs dashboard view.
type DashboardSessionsResponse struct {
	InboundSessions  []DashboardInboundSession  `json:"inbound_sessions"`
	UpstreamSessions []DashboardUpstreamSession `json:"upstream_sessions"`
}
