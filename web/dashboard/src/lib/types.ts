export type AppSection =
  | "servers"
  | "tools"
  | "tool_groups"
  | "prompts"
  | "resources"
  | "logs"
  | "diagnostics";

export interface DashboardEmptyState {
  title: string;
  description: string;
  commands?: string[];
}

export interface DashboardEndpoint {
  label: string;
  url: string;
}

export interface DashboardOverviewResponse {
  status: "running" | "degraded" | "unknown";
  mode: string;
  version: string;
  endpoints: DashboardEndpoint[];
  server_count: number;
  tool_count: number;
  prompt_count: number;
  resource_count: number;
  empty_state?: DashboardEmptyState;
  troubleshooting?: string[];
}

export interface DashboardServerConfigSummary {
  kind: string;
  target?: string;
  command?: string;
  argument_count?: number;
  env_keys?: string[];
  header_keys?: string[];
  session_mode?: string;
  description?: string;
  sanitized_summary: string;
}

export interface DashboardServer {
  name: string;
  transport: string;
  enabled: boolean;
  status: "connected" | "reachable" | "failed" | "unknown";
  tool_count: number;
  prompt_count: number;
  resource_count: number;
  last_discovered_at?: string;
  updated_at?: string;
  connection_summary: string;
  config_summary: DashboardServerConfigSummary;
}

export interface DashboardServersResponse {
  servers: DashboardServer[];
  empty_state?: DashboardEmptyState;
}

export interface DashboardTool {
  name: string;
  canonical_name: string;
  server: string;
  description: string;
  enabled: boolean;
  server_enabled: boolean;
  input_schema?: Record<string, unknown>;
  input_preview?: string;
  transport?: string;
  server_status?: string;
  annotation_keys?: string[];
}

export interface DashboardToolsResponse {
  tools: DashboardTool[];
  empty_state?: DashboardEmptyState;
}

export interface DashboardToolGroupTool {
  name: string;
  canonical_name: string;
  server: string;
  description?: string;
}

export interface DashboardToolGroup {
  name: string;
  description?: string;
  tool_count: number;
  tools: DashboardToolGroupTool[];
  streamable_http_endpoint: string;
  sse_endpoint: string;
  sse_message_endpoint: string;
}

export interface DashboardToolGroupsResponse {
  tool_groups: DashboardToolGroup[];
  empty_state?: DashboardEmptyState;
}

export interface DashboardPrompt {
  name: string;
  canonical_name: string;
  server: string;
  description: string;
  enabled: boolean;
  server_enabled: boolean;
  arguments?: Array<Record<string, unknown>>;
  arguments_preview?: string;
  transport?: string;
  server_status?: string;
}

export interface DashboardPromptsResponse {
  prompts: DashboardPrompt[];
  empty_state?: DashboardEmptyState;
}

export interface DashboardResource {
  uri: string;
  name: string;
  server: string;
  description: string;
  mime_type?: string;
  enabled: boolean;
  transport?: string;
  server_status?: string;
}

export interface DashboardResourcesResponse {
  resources: DashboardResource[];
  empty_state?: DashboardEmptyState;
}

export interface DashboardDiagnosticsResponse {
  version: string;
  mode: string;
  config_source?: string;
  config_path?: string;
  database: string;
  enabled_transports: string[];
  metrics_endpoint?: string;
  primary_endpoint: string;
  troubleshooting_hints: string[];
  server_count: number;
  tool_count: number;
  prompt_count: number;
  resource_count: number;
  empty_state?: DashboardEmptyState;
}

export interface DashboardRegisterServerInput {
  name: string;
  transport: "stdio" | "streamable_http" | "sse";
  description?: string;
  url?: string;
  bearer_token?: string;
  headers?: Record<string, string>;
  command?: string;
  args?: string[];
  env?: Record<string, string>;
  session_mode?: "stateless" | "stateful";
}

export interface DashboardCreateToolGroupInput {
  name: string;
  description?: string;
  tools: string[];
}

export interface DashboardOAuthAuthorizationRequired {
  session_id: string;
  authorization_url: string;
  expires_at: string;
}

export interface DashboardRegisterServerResponse {
  name?: string;
  transport?: string;
  enabled?: boolean;
  description?: string;
  authorization_required?: DashboardOAuthAuthorizationRequired;
}

export interface DashboardOAuthSessionResponse {
  session_id: string;
  status: "pending" | "completed" | "failed" | "expired";
  server_name?: string;
  expires_at?: string;
  error?: string;
}

export interface DashboardToolCallSummary {
  id: number;
  started_at: string;
  duration_ms: number;
  gateway_ms: number;
  upstream_ms: number;
  status: "RUNNING" | "SUCCESS" | "ERROR" | "DENIED" | string;
  call_kind: string;
  group_name?: string;
  server_name: string;
  tool_name: string;
  canonical_name?: string;
  transport?: string;
  client_name: string;
  client_version?: string;
  client_ip?: string;
  remote_addr?: string;
  forwarded_for?: string;
  user_agent?: string;
  endpoint?: string;
  session_id?: string;
  jsonrpc_id?: string;
  error_code?: string;
  error_message?: string;
  request_preview?: string;
  response_preview?: string;
  request_bytes: number;
  response_bytes: number;
  truncated: boolean;
  source?: "hot" | "archive" | string;
  archive_file?: string;
}

export interface DashboardToolCallDetail extends DashboardToolCallSummary {
  headers?: Record<string, string>;
  request_raw?: string;
  response_raw?: string;
}

export interface DashboardLogListResponse {
  items: DashboardToolCallSummary[];
  total: number;
  page: number;
  page_size: number;
  total_pages: number;
  has_more: boolean;
  source: "hot" | "archive" | string;
  archive_file?: string;
}

export interface DashboardLogStreamEvent {
  type: "call_started" | "call_finished" | "logs_cleared" | "archive_rolled";
  call?: DashboardToolCallSummary;
}

export interface DashboardLogArchiveFile {
  file_name: string;
  min_log_id: number;
  max_log_id: number;
  row_count: number;
  row_group_count: number;
  min_started_at: string;
  max_started_at: string;
  file_size_bytes: number;
  raw_bytes_total: number;
  compression: string;
  created_at: string;
}

export interface DashboardLogArchivesResponse {
  archive_dir: string;
  hot_row_count: number;
  max_hot_rows: number;
  total_archives: number;
  total_archived_rows: number;
  total_size_bytes: number;
  archives: DashboardLogArchiveFile[];
}

export interface DashboardInboundSession {
  session_id: string;
  client_name: string;
  client_version?: string;
  client_ip?: string;
  user_agent?: string;
  endpoint?: string;
  group_name?: string;
  transport?: string;
  call_count: number;
  error_count: number;
  first_seen_at: string;
  last_active_at: string;
}

export interface DashboardUpstreamSession {
  server_name: string;
  transport?: string;
  session_mode: string;
  created_at: string;
  last_used_at: string;
  idle_timeout_sec: number;
  status: string;
}

export interface DashboardSessionsResponse {
  inbound_sessions: DashboardInboundSession[];
  upstream_sessions: DashboardUpstreamSession[];
}
