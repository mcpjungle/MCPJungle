package types

import (
	"fmt"
	"time"
)

// McpServerTransport represents the transport protocol used by an MCP server.
// All transport types supported by mcpjungle are defined in this file with this type.
type McpServerTransport string

const (
	TransportStdio          McpServerTransport = "stdio"
	TransportStreamableHTTP McpServerTransport = "streamable_http"
	TransportSSE            McpServerTransport = "sse"
)

// SessionMode represents the session management mode for an MCP server.
// Stateless mode creates a new connection for each tool call (default).
// Stateful mode maintains a persistent connection across tool calls.
type SessionMode string

const (
	// SessionModeStateless creates a new connection for each tool call.
	// This is the default and safest mode.
	SessionModeStateless SessionMode = "stateless"

	// SessionModeStateful maintains a persistent connection across tool calls.
	// Useful for MCP servers that require session persistence (e.g., after login)
	// or for servers with slow cold start times.
	SessionModeStateful SessionMode = "stateful"
)

// McpServer represents an MCP server registered in the MCPJungle registry.
type McpServer struct {
	Name        string `json:"name"`
	Transport   string `json:"transport"`
	Enabled     bool   `json:"enabled"`
	Description string `json:"description"`

	URL string `json:"url"`

	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`

	SessionMode string `json:"session_mode"`
}

// RegisterServerInput is the input structure for registering a new MCP server with mcpjungle.
// It is also the basis for the JSON configuration file used to register a new MCP server.
type RegisterServerInput struct {
	// Name (mandatory) is the unique name of an MCP server registered in mcpjungle
	Name string `json:"name"`

	// Transport (mandatory) is the transport protocol used by the MCP server.
	// valid values are "stdio", "streamable_http", and "sse".
	Transport string `json:"transport"`

	Description string `json:"description"`

	// URL is the URL of the remote mcp server
	// It is mandatory when transport is streamable_http and must be a valid
	//  http/https URL (e.g., https://example.com/mcp).
	URL string `json:"url,omitempty"`

	// BearerToken is an optional token used for authenticating requests to the remote MCP server.
	// It is useful when the upstream MCP server requires static tokens (e.g., API tokens) for authentication.
	// If the transport is "stdio", this field is ignored.
	BearerToken string `json:"bearer_token,omitempty"`

	// Headers is an optional set of HTTP headers to forward to upstream streamable_http MCP servers.
	// If both BearerToken and Headers["Authorization"] are provided, the custom Authorization header takes precedence.
	Headers map[string]string `json:"headers,omitempty"`

	// Command is the command to run the mcp server.
	// It is mandatory when the transport is "stdio".
	Command string `json:"command,omitempty"`

	// Args is the list of arguments to pass to the command when the transport is "stdio".
	Args []string `json:"args,omitempty"`

	// Env is the set of environment variables to pass to the mcp server when the transport is "stdio".
	// Both the key and value must be of type string.
	Env map[string]string `json:"env,omitempty"`

	// SessionMode controls how mcpjungle manages connections to this MCP server.
	SessionMode string `json:"session_mode,omitempty"`

	// OAuthRedirectURI is the redirect URI used if the upstream server requires OAuth.
	// This is usually provided by the registering client, e.g. a localhost callback
	// owned by the CLI or a public callback owned by the gateway.
	OAuthRedirectURI string `json:"oauth_redirect_uri,omitempty"`

	// OAuthClientID is an optional pre-registered OAuth client ID for the upstream server.
	OAuthClientID string `json:"oauth_client_id,omitempty"`

	// OAuthClientSecret is an optional pre-registered OAuth client secret.
	OAuthClientSecret string `json:"oauth_client_secret,omitempty"`

	// OAuthScopes is an optional list of OAuth scopes to request during authorization.
	OAuthScopes []string `json:"oauth_scopes,omitempty"`
}

// ServerMetadata represents the server metadata response
type ServerMetadata struct {
	Version string `json:"version"`
}

// EnableDisableServerResult represents the result of enabling or disabling an MCP server
type EnableDisableServerResult struct {
	// Name is the name of the server that was enabled/disabled
	Name string `json:"name"`
	// ToolsAffected is the number of tools that were enabled/disabled as a result of this operation
	ToolsAffected []string `json:"tools_affected"`
	// PromptsAffected is the number of prompts that were enabled/disabled as a result of this operation
	PromptsAffected []string `json:"prompts_affected"`
}

// ToolSyncResult represents the result of reading an MCP server's tool list from
// its upstream and bringing the registry in line with it.
type ToolSyncResult struct {
	// Name is the name of the server whose tools were synced
	Name string `json:"name"`
	// ToolsAdded lists the tools that were found upstream but were not registered yet
	ToolsAdded []string `json:"tools_added"`
	// ToolsUpdated lists the registered tools whose upstream definition changed
	ToolsUpdated []string `json:"tools_updated"`
	// ToolsRemoved lists the registered tools that no longer exist upstream
	ToolsRemoved []string `json:"tools_removed"`
}

// ServerToolSyncOutcome reports the sync result for a single MCP server during a batch sync.
type ServerToolSyncOutcome struct {
	Name         string   `json:"name"`
	Status       string   `json:"status"` // "synced" | "error"
	ToolsAdded   []string `json:"tools_added"`
	ToolsUpdated []string `json:"tools_updated"`
	ToolsRemoved []string `json:"tools_removed"`
	Error        string   `json:"error,omitempty"`
	DurationMs   int64    `json:"duration_ms"`
}

// SyncAllServersResult aggregates the result of syncing tools across all registered MCP servers.
type SyncAllServersResult struct {
	Trigger       string                  `json:"trigger"` // "startup" | "manual"
	StartedAt     time.Time               `json:"started_at"`
	CompletedAt   time.Time               `json:"completed_at"`
	DurationMs    int64                   `json:"duration_ms"`
	TotalServers  int                     `json:"total_servers"`
	SyncedServers int                     `json:"synced_servers"`
	FailedServers int                     `json:"failed_servers"`
	TotalAdded    int                     `json:"total_added"`
	TotalUpdated  int                     `json:"total_updated"`
	TotalRemoved  int                     `json:"total_removed"`
	Results       []ServerToolSyncOutcome `json:"results"`
}

// ValidateTransport validates the input string and returns the corresponding model.McpServerTransport.
// It returns an error if the input is invalid or empty.
func ValidateTransport(input string) (McpServerTransport, error) {
	errMsgExt := fmt.Sprintf(
		"(acceptable values: '%s', '%s', '%s')", TransportStreamableHTTP, TransportStdio, TransportSSE,
	)

	switch input {
	case string(TransportStreamableHTTP):
		return TransportStreamableHTTP, nil
	case string(TransportStdio):
		return TransportStdio, nil
	case string(TransportSSE):
		return TransportSSE, nil
	case "":
		return "", fmt.Errorf("transport is required %s", errMsgExt)
	default:
		return "", fmt.Errorf("unsupported transport type: %s %s", input, errMsgExt)
	}
}

// ValidateSessionMode validates the input string and returns the corresponding SessionMode.
// If the input is empty, it returns the default SessionModeStateless.
func ValidateSessionMode(input string) (SessionMode, error) {
	switch input {
	case string(SessionModeStateful):
		return SessionModeStateful, nil
	case string(SessionModeStateless), "":
		return SessionModeStateless, nil
	default:
		return "", fmt.Errorf(
			"unsupported session mode: %s (acceptable values: '%s', '%s')",
			input, SessionModeStateless, SessionModeStateful,
		)
	}
}
