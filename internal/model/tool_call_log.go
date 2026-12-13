package model

import "time"

// ToolCallStatus represents the lifecycle state of a proxied MCP tool call.
type ToolCallStatus string

const (
	ToolCallStatusRunning ToolCallStatus = "RUNNING"
	ToolCallStatusSuccess ToolCallStatus = "SUCCESS"
	ToolCallStatusError   ToolCallStatus = "ERROR"
	ToolCallStatusDenied  ToolCallStatus = "DENIED"
)

// ToolCallLog persists hot MCP tool invocation records in the primary database.
// Large payload blobs (headers, raw request, raw response) are zstd-compressed
// and skipped during list queries via column projection.
type ToolCallLog struct {
	ID         int64          `gorm:"primaryKey;autoIncrement:false" json:"id"`
	StartedAt  time.Time      `gorm:"index:idx_tool_call_logs_started_at" json:"started_at"`
	DurationMs int64          `json:"duration_ms"`
	GatewayMs  int64          `json:"gateway_ms"`
	UpstreamMs int64          `json:"upstream_ms"`
	Status     ToolCallStatus `gorm:"type:varchar(16);index:idx_tool_call_logs_status" json:"status"`

	CallKind      string `gorm:"type:varchar(24);default:'tool'" json:"call_kind"`
	GroupName     string `gorm:"type:varchar(128);index:idx_tool_call_logs_group" json:"group_name"`
	ServerName    string `gorm:"type:varchar(128);index:idx_tool_call_logs_server" json:"server_name"`
	ToolName      string `gorm:"type:varchar(256);index:idx_tool_call_logs_tool" json:"tool_name"`
	CanonicalName string `gorm:"type:varchar(384)" json:"canonical_name"`
	Transport     string `gorm:"type:varchar(32)" json:"transport"`

	ClientName    string `gorm:"type:varchar(256);index:idx_tool_call_logs_client" json:"client_name"`
	ClientVersion string `gorm:"type:varchar(64)" json:"client_version"`
	ClientIP      string `gorm:"type:varchar(64);index:idx_tool_call_logs_ip" json:"client_ip"`
	RemoteAddr    string `gorm:"type:varchar(128)" json:"remote_addr"`
	ForwardedFor  string `gorm:"type:varchar(512)" json:"forwarded_for"`
	UserAgent     string `gorm:"type:varchar(256)" json:"user_agent"`
	Endpoint      string `gorm:"type:varchar(256)" json:"endpoint"`
	SessionID     string `gorm:"type:varchar(128);index:idx_tool_call_logs_session" json:"session_id"`
	JSONRPCID     string `gorm:"column:jsonrpc_id;type:varchar(64)" json:"jsonrpc_id"`

	ErrorCode       string `gorm:"type:varchar(64)" json:"error_code"`
	ErrorMessage    string `gorm:"type:text" json:"error_message"`
	RequestPreview  string `gorm:"type:text" json:"request_preview"`
	ResponsePreview string `gorm:"type:text" json:"response_preview"`
	RequestBytes    int64  `json:"request_bytes"`
	ResponseBytes   int64  `json:"response_bytes"`
	Truncated       bool   `json:"truncated"`

	HeadersZstd  []byte `gorm:"type:blob" json:"-"`
	RequestZstd  []byte `gorm:"type:blob" json:"-"`
	ResponseZstd []byte `gorm:"type:blob" json:"-"`
}
