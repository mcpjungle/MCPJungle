package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"sync/atomic"
	"testing"
	"time"

	mcpclient "github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"
	"github.com/mcpjungle/mcpjungle/internal/model"
	"github.com/mcpjungle/mcpjungle/internal/telemetry"
	"github.com/mcpjungle/mcpjungle/pkg/apierrors"
	"github.com/mcpjungle/mcpjungle/pkg/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
)

func upstreamEchoHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	return mcp.NewToolResultText("ok"), nil
}

// newSyncTestUpstream creates an upstream server that exposes the given tools.
func newSyncTestUpstream(tools ...mcp.Tool) *mcpserver.MCPServer {
	upstream := mcpserver.NewMCPServer("Upstream", "0.1.0", mcpserver.WithToolCapabilities(true))
	for _, tool := range tools {
		upstream.AddTool(tool, upstreamEchoHandler)
	}
	return upstream
}

// newSyncTestSSEUpstream serves an upstream over the legacy SSE transport.
func newSyncTestSSEUpstream(upstream *mcpserver.MCPServer) *httptest.Server {
	sse := mcpserver.NewSSEServer(upstream)
	mux := http.NewServeMux()
	mux.Handle("/sse", sse.SSEHandler())
	mux.Handle("/message", sse.MessageHandler())
	return httptest.NewServer(mux)
}

// registerSyncTestServer registers an upstream HTTP server under the given name and transport.
func registerSyncTestServer(
	t *testing.T, service *MCPService, name, url string, transport types.McpServerTransport,
) {
	t.Helper()

	var server *model.McpServer
	var err error
	if transport == types.TransportSSE {
		server, err = model.NewSSEServer(name, "Upstream under test", url, "", types.SessionModeStateless)
	} else {
		server, err = model.NewStreamableHTTPServer(
			name, "Upstream under test", url, "", nil, types.SessionModeStateless,
		)
	}
	require.NoError(t, err)
	require.NoError(t, service.RegisterMcpServerWithOAuthSupport(
		context.Background(), &types.RegisterServerInput{}, server, false, "test",
	))
}

var exposedToolsClientSeq atomic.Int64

// listExposedTools lists the tools a proxy serves to clients. Each call connects
// as a new client, so a test can list the same proxy more than once.
func listExposedTools(t *testing.T, proxy *mcpserver.MCPServer) []mcp.Tool {
	t.Helper()

	client, err := mcpclient.NewInProcessClient(proxy)
	require.NoError(t, err)
	require.NoError(t, client.Start(context.Background()))
	defer client.Close()

	initReq := mcp.InitializeRequest{}
	initReq.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	initReq.Params.ClientInfo = mcp.Implementation{
		Name:    fmt.Sprintf("sync-test-client-%d", exposedToolsClientSeq.Add(1)),
		Version: "1.0.0",
	}
	_, err = client.Initialize(context.Background(), initReq)
	require.NoError(t, err)

	toolList, err := client.ListTools(context.Background(), mcp.ListToolsRequest{})
	require.NoError(t, err)
	return toolList.Tools
}

// exposedToolNames lists, in a stable order, the names of the tools a proxy serves.
func exposedToolNames(t *testing.T, proxy *mcpserver.MCPServer) []string {
	t.Helper()

	tools := listExposedTools(t, proxy)
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	sort.Strings(names)
	return names
}

// exposedToolDescription returns the description a proxy serves for one tool.
func exposedToolDescription(t *testing.T, proxy *mcpserver.MCPServer, name string) string {
	t.Helper()

	for _, tool := range listExposedTools(t, proxy) {
		if tool.Name == name {
			return tool.Description
		}
	}
	t.Fatalf("tool %s is not served by the proxy", name)
	return ""
}

func mustJSON(t *testing.T, value any) datatypes.JSON {
	t.Helper()

	encoded, err := json.Marshal(value)
	require.NoError(t, err)
	return encoded
}

func TestSyncServerTools_RegistersRefreshesAndRemovesTools(t *testing.T) {
	db := setupTestDBForServerLifecycle(t)
	service := newTestLifecycleService(t, db)

	upstream := newSyncTestUpstream(
		mcp.NewTool("echo", mcp.WithDescription("Echo a message"), mcp.WithString("msg")),
		mcp.NewTool("gone", mcp.WithDescription("Going away")),
		mcp.NewTool("keep", mcp.WithDescription("Unchanged")),
	)
	httpServer := newUpstreamStreamableHTTPServer(t, upstream)
	defer httpServer.Close()
	registerSyncTestServer(t, service, "catalog", httpServer.URL, types.TransportStreamableHTTP)

	upstream.DeleteTools("gone", "echo")
	upstream.AddTool(
		mcp.NewTool("echo", mcp.WithDescription("Echo a message back"), mcp.WithString("msg")),
		upstreamEchoHandler,
	)
	upstream.AddTool(mcp.NewTool("ping"), upstreamEchoHandler)

	result, err := service.SyncServerTools(context.Background(), "catalog")
	require.NoError(t, err)
	assert.Equal(t, "catalog", result.Name)
	assert.Equal(t, []string{"catalog__ping"}, result.ToolsAdded)
	assert.Equal(t, []string{"catalog__echo"}, result.ToolsUpdated)
	assert.Equal(t, []string{"catalog__gone"}, result.ToolsRemoved)

	echo, err := service.GetTool("catalog__echo")
	require.NoError(t, err)
	assert.Equal(t, "Echo a message back", echo.Description)
	assert.True(t, echo.Enabled)

	_, err = service.GetTool("catalog__gone")
	assert.ErrorIs(t, err, apierrors.ErrNotFound)

	assert.Equal(t, []string{"catalog__echo", "catalog__keep", "catalog__ping"}, exposedToolNames(t, service.mcpProxyServer))
	_, isExposed := service.GetToolInstance("catalog__ping")
	assert.True(t, isExposed)
	_, isExposed = service.GetToolInstance("catalog__gone")
	assert.False(t, isExposed)

	// Clients are served the refreshed definition; it replaced the old one in place.
	assert.Equal(t, "Echo a message back", exposedToolDescription(t, service.mcpProxyServer, "catalog__echo"))

	// A second sync finds the registry already in step with the upstream.
	result, err = service.SyncServerTools(context.Background(), "catalog")
	require.NoError(t, err)
	assert.Empty(t, result.ToolsAdded)
	assert.Empty(t, result.ToolsUpdated)
	assert.Empty(t, result.ToolsRemoved)
}

func TestSyncServerTools_KeepsTheEnabledStateOfExistingTools(t *testing.T) {
	db := setupTestDBForServerLifecycle(t)
	service := newTestLifecycleService(t, db)

	upstream := newSyncTestUpstream(mcp.NewTool("echo", mcp.WithDescription("Echo"), mcp.WithString("msg")))
	httpServer := newUpstreamStreamableHTTPServer(t, upstream)
	defer httpServer.Close()
	registerSyncTestServer(t, service, "catalog", httpServer.URL, types.TransportStreamableHTTP)

	_, err := service.DisableTools("catalog__echo")
	require.NoError(t, err)

	upstream.DeleteTools("echo")
	upstream.AddTool(
		mcp.NewTool("echo", mcp.WithDescription("Echo"), mcp.WithString("msg"), mcp.WithString("reply")),
		upstreamEchoHandler,
	)

	result, err := service.SyncServerTools(context.Background(), "catalog")
	require.NoError(t, err)
	assert.Equal(t, []string{"catalog__echo"}, result.ToolsUpdated)

	echo, err := service.GetTool("catalog__echo")
	require.NoError(t, err)
	assert.False(t, echo.Enabled)
	assert.Contains(t, string(echo.InputSchema), `"reply"`)
	assert.Empty(t, exposedToolNames(t, service.mcpProxyServer))
	_, isExposed := service.GetToolInstance("catalog__echo")
	assert.False(t, isExposed)

	// Enabling the tool afterwards exposes the refreshed definition.
	_, err = service.EnableTools("catalog__echo")
	require.NoError(t, err)
	assert.Equal(t, []string{"catalog__echo"}, exposedToolNames(t, service.mcpProxyServer))
	exposed, isExposed := service.GetToolInstance("catalog__echo")
	require.True(t, isExposed)
	assert.Contains(t, exposed.InputSchema.Properties, "reply")
}

func TestSyncServerTools_RegistersToolsOfADisabledServerAsDisabled(t *testing.T) {
	db := setupTestDBForServerLifecycle(t)
	service := newTestLifecycleService(t, db)

	upstream := newSyncTestUpstream(mcp.NewTool("echo"))
	httpServer := newUpstreamStreamableHTTPServer(t, upstream)
	defer httpServer.Close()
	registerSyncTestServer(t, service, "catalog", httpServer.URL, types.TransportStreamableHTTP)

	_, _, err := service.DisableMcpServer("catalog")
	require.NoError(t, err)
	upstream.AddTool(mcp.NewTool("ping"), upstreamEchoHandler)

	result, err := service.SyncServerTools(context.Background(), "catalog")
	require.NoError(t, err)
	assert.Equal(t, []string{"catalog__ping"}, result.ToolsAdded)

	var ping model.Tool
	require.NoError(t, db.Where("name = ?", "ping").First(&ping).Error)
	assert.False(t, ping.Enabled)
	assert.Empty(t, exposedToolNames(t, service.mcpProxyServer))

	// Enabling the server exposes the tool that was discovered while it was disabled.
	_, _, err = service.EnableMcpServer("catalog")
	require.NoError(t, err)
	assert.Equal(t, []string{"catalog__echo", "catalog__ping"}, exposedToolNames(t, service.mcpProxyServer))
}

func TestSyncServerTools_LeavesPromptsAndResourcesAlone(t *testing.T) {
	db := setupTestDBForServerLifecycle(t)
	service := newTestLifecycleService(t, db)

	upstream := mcpserver.NewMCPServer(
		"Upstream",
		"0.1.0",
		mcpserver.WithToolCapabilities(true),
		mcpserver.WithPromptCapabilities(true),
		mcpserver.WithResourceCapabilities(true, true),
	)
	upstream.AddTool(mcp.NewTool("echo"), upstreamEchoHandler)
	upstream.AddPrompt(
		mcp.NewPrompt("review", mcp.WithArgument("topic")),
		func(ctx context.Context, request mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			return &mcp.GetPromptResult{Description: "Review prompt"}, nil
		},
	)
	upstream.AddResource(
		mcp.NewResource("resource://catalog/spec", "spec"),
		func(ctx context.Context, request mcp.ReadResourceRequest) ([]mcp.ResourceContents, error) {
			return []mcp.ResourceContents{
				mcp.TextResourceContents{URI: request.Params.URI, MIMEType: "text/plain", Text: "spec body"},
			}, nil
		},
	)
	httpServer := newUpstreamStreamableHTTPServer(t, upstream)
	defer httpServer.Close()
	registerSyncTestServer(t, service, "catalog", httpServer.URL, types.TransportStreamableHTTP)

	upstream.AddTool(mcp.NewTool("ping"), upstreamEchoHandler)
	_, err := service.SyncServerTools(context.Background(), "catalog")
	require.NoError(t, err)

	prompts, err := service.ListPromptsByServer("catalog")
	require.NoError(t, err)
	assert.Len(t, prompts, 1)
	resources, err := service.ListResourcesByServer("catalog")
	require.NoError(t, err)
	assert.Len(t, resources, 1)

	server, err := service.GetMcpServer("catalog")
	require.NoError(t, err)
	assert.True(t, server.Enabled)
	conf, err := server.GetStreamableHTTPConfig()
	require.NoError(t, err)
	assert.Equal(t, httpServer.URL, conf.URL)
}

func TestSyncServerTools_RecordsWhenTheToolsWereLastRead(t *testing.T) {
	db := setupTestDBForServerLifecycle(t)
	service := newTestLifecycleService(t, db)

	upstream := newSyncTestUpstream(mcp.NewTool("echo"))
	httpServer := newUpstreamStreamableHTTPServer(t, upstream)
	defer httpServer.Close()
	registerSyncTestServer(t, service, "catalog", httpServer.URL, types.TransportStreamableHTTP)

	stale := time.Now().Add(-time.Hour)
	require.NoError(t, db.Model(&model.McpServer{}).Where("name = ?", "catalog").
		Update("updated_at", stale).Error)

	_, err := service.SyncServerTools(context.Background(), "catalog")
	require.NoError(t, err)

	server, err := service.GetMcpServer("catalog")
	require.NoError(t, err)
	assert.True(t, server.UpdatedAt.After(stale.Add(30*time.Minute)))
}

func TestSyncServerTools_NotifiesToolGroupsOnlyAboutExposedTools(t *testing.T) {
	db := setupTestDBForServerLifecycle(t)
	service := newTestLifecycleService(t, db)

	upstream := newSyncTestUpstream(mcp.NewTool("echo"), mcp.NewTool("gone"))
	httpServer := newUpstreamStreamableHTTPServer(t, upstream)
	defer httpServer.Close()
	registerSyncTestServer(t, service, "catalog", httpServer.URL, types.TransportStreamableHTTP)

	_, err := service.DisableTools("catalog__echo")
	require.NoError(t, err)

	// Disabling a tool already notifies the tool groups, so only listen from here on.
	var added []string
	var removed []string
	service.SetToolAdditionCallback(func(toolName string) error {
		added = append(added, toolName)
		return nil
	})
	service.SetToolDeletionCallback(func(toolNames ...string) {
		removed = append(removed, toolNames...)
	})

	upstream.DeleteTools("gone", "echo")
	upstream.AddTool(mcp.NewTool("echo", mcp.WithDescription("Echo")), upstreamEchoHandler)
	upstream.AddTool(mcp.NewTool("ping"), upstreamEchoHandler)

	_, err = service.SyncServerTools(context.Background(), "catalog")
	require.NoError(t, err)

	// The refreshed echo tool is disabled, so no tool group has to hear about it.
	assert.Equal(t, []string{"catalog__ping"}, added)
	assert.Equal(t, []string{"catalog__gone"}, removed)
}

func TestSyncServerTools_ExposesToolsOfAnSSEServerThroughTheSSEProxy(t *testing.T) {
	db := setupTestDBForServerLifecycle(t)
	service := newTestLifecycleService(t, db)

	upstream := newSyncTestUpstream(mcp.NewTool("echo"))
	httpServer := newSyncTestSSEUpstream(upstream)
	defer httpServer.Close()
	registerSyncTestServer(
		t, service, "catalog", httpServer.URL+"/sse", types.TransportSSE,
	)

	upstream.AddTool(mcp.NewTool("ping"), upstreamEchoHandler)
	result, err := service.SyncServerTools(context.Background(), "catalog")
	require.NoError(t, err)
	assert.Equal(t, []string{"catalog__ping"}, result.ToolsAdded)

	assert.Equal(t, []string{"catalog__echo", "catalog__ping"}, exposedToolNames(t, service.sseMcpProxyServer))
	assert.Empty(t, exposedToolNames(t, service.mcpProxyServer))
}

func TestSyncServerTools_RejectsUnknownAndInvalidServers(t *testing.T) {
	service := newTestLifecycleService(t, setupTestDBForServerLifecycle(t))

	_, err := service.SyncServerTools(context.Background(), "missing")
	assert.ErrorIs(t, err, apierrors.ErrNotFound)

	_, err = service.SyncServerTools(context.Background(), "not/allowed")
	assert.ErrorIs(t, err, apierrors.ErrInvalidInput)
}

func TestSyncServerTools_LeavesTheRegistryIntactWhenTheUpstreamIsUnreachable(t *testing.T) {
	service := newTestLifecycleService(t, setupTestDBForServerLifecycle(t))

	upstream := newSyncTestUpstream(mcp.NewTool("echo"))
	httpServer := newUpstreamStreamableHTTPServer(t, upstream)
	registerSyncTestServer(t, service, "catalog", httpServer.URL, types.TransportStreamableHTTP)
	httpServer.Close()

	_, err := service.SyncServerTools(context.Background(), "catalog")
	require.Error(t, err)

	tools, err := service.ListToolsByServer("catalog")
	require.NoError(t, err)
	assert.Len(t, tools, 1)
	assert.Equal(t, []string{"catalog__echo"}, exposedToolNames(t, service.mcpProxyServer))
}

func TestSyncServerTools_GivesUpWhenTheUpstreamStopsAnswering(t *testing.T) {
	db := setupTestDBForServerLifecycle(t)

	// One second is the time limit for connecting to a server, and so for reading its tools.
	service, err := NewMCPService(&ServiceConfig{
		DB:                      db,
		McpProxyServer:          mcpserver.NewMCPServer("Test Proxy", "0.1.0"),
		SseMcpProxyServer:       mcpserver.NewMCPServer("Test Proxy SSE", "0.1.0"),
		Metrics:                 telemetry.NewNoopCustomMetrics(),
		McpServerInitReqTimeout: 1,
	})
	require.NoError(t, err)
	t.Cleanup(service.Shutdown)

	// The upstream completes the handshake but never answers a request for its tools.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&request)

		switch request.Method {
		case "initialize":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Mcp-Session-Id", "hanging-session")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      request.ID,
				"result": map[string]any{
					"protocolVersion": "2025-06-18",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "hanging", "version": "0.0.1"},
				},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		default:
			<-r.Context().Done()
		}
	}))
	defer upstream.Close()

	server, err := model.NewStreamableHTTPServer(
		"catalog", "Hanging upstream", upstream.URL, "", nil, types.SessionModeStateless,
	)
	require.NoError(t, err)
	require.NoError(t, db.Create(server).Error)
	createTestToolRecord(t, db, server, "echo", true)

	started := time.Now()
	_, err = service.SyncServerTools(context.Background(), "catalog")
	require.Error(t, err)
	assert.ErrorContains(t, err, "context deadline exceeded")
	assert.Less(t, time.Since(started), 10*time.Second)

	// The registry is left as it was, and the next sync is not blocked by the failed one.
	tools, err := service.ListToolsByServer("catalog")
	require.NoError(t, err)
	assert.Len(t, tools, 1)
	_, err = service.SyncServerTools(context.Background(), "catalog")
	require.Error(t, err)
}

func TestDiffToolSync_KeepsOneOfTwoUpstreamToolsWithTheSameName(t *testing.T) {
	upstream := []mcp.Tool{mcp.NewTool("echo"), mcp.NewTool("echo")}

	diff, err := diffToolSync(nil, upstream, "catalog")
	require.NoError(t, err)
	assert.Len(t, diff.added, 1)
}

func TestJsonEqual(t *testing.T) {
	tests := []struct {
		name string
		a    string
		b    string
		want bool
	}{
		{"the same bytes", `{"a":1}`, `{"a":1}`, true},
		{"another key order and whitespace", `{"a":1,"b":2}`, " { \"b\" : 2, \"a\" : 1 } ", true},
		{"another value", `{"a":1}`, `{"a":2}`, false},
		{"a document that is not JSON", ``, `{}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, jsonEqual([]byte(tt.a), []byte(tt.b)))
		})
	}
}

func TestToolDefinitionChanged(t *testing.T) {
	echo := model.Tool{
		Description: "Echo",
		InputSchema: mustJSON(t, map[string]any{"type": "object"}),
		Annotations: mustJSON(t, map[string]any{}),
	}

	tests := []struct {
		name      string
		refreshed model.Tool
		want      bool
	}{
		{"the same definition", echo, false},
		{
			"the same schema in another key order",
			model.Tool{
				Description: "Echo",
				InputSchema: datatypes.JSON(`{ "type" : "object" }`),
				Annotations: mustJSON(t, map[string]any{}),
			},
			false,
		},
		{
			"another description",
			model.Tool{
				Description: "Reply",
				InputSchema: mustJSON(t, map[string]any{"type": "object"}),
				Annotations: mustJSON(t, map[string]any{}),
			},
			true,
		},
		{
			"another schema",
			model.Tool{
				Description: "Echo",
				InputSchema: mustJSON(t, map[string]any{"type": "string"}),
				Annotations: mustJSON(t, map[string]any{}),
			},
			true,
		},
		{
			"another annotations",
			model.Tool{
				Description: "Echo",
				InputSchema: mustJSON(t, map[string]any{"type": "object"}),
				Annotations: mustJSON(t, map[string]any{"readOnlyHint": true}),
			},
			true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, toolDefinitionChanged(&echo, tt.refreshed))
		})
	}
}

func TestNewToolSyncResult_RendersEmptyListsAsArrays(t *testing.T) {
	encoded, err := json.Marshal(newToolSyncResult("catalog", &toolSyncDiff{}))
	require.NoError(t, err)
	assert.JSONEq(
		t,
		`{"name":"catalog","tools_added":[],"tools_updated":[],"tools_removed":[]}`,
		string(encoded),
	)
}

func TestSyncAllServerTools_SkipsDisabledAndIsolatesFailures(t *testing.T) {
	db := setupTestDBForServerLifecycle(t)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1) // Share the single in-memory SQLite DB across worker goroutines
	service := newTestLifecycleService(t, db)

	okUpstream := newSyncTestUpstream(mcp.NewTool("alpha"))
	okServer := newUpstreamStreamableHTTPServer(t, okUpstream)
	defer okServer.Close()
	registerSyncTestServer(t, service, "healthy", okServer.URL, types.TransportStreamableHTTP)

	brokenUpstream := newSyncTestUpstream(mcp.NewTool("beta"))
	brokenServer := newUpstreamStreamableHTTPServer(t, brokenUpstream)
	registerSyncTestServer(t, service, "broken", brokenServer.URL, types.TransportStreamableHTTP)
	brokenServer.Close() // Now unreachable

	disabledUpstream := newSyncTestUpstream(mcp.NewTool("gamma"))
	disabledServer := newUpstreamStreamableHTTPServer(t, disabledUpstream)
	registerSyncTestServer(t, service, "disabled_srv", disabledServer.URL, types.TransportStreamableHTTP)
	disabledServer.Close() // Also unreachable, but disabled so it must be skipped
	_, _, err = service.DisableMcpServer("disabled_srv")
	require.NoError(t, err)

	okUpstream.AddTool(mcp.NewTool("added_tool"), upstreamEchoHandler)

	res, err := service.SyncAllServerTools(context.Background(), "startup")
	require.NoError(t, err)
	assert.Equal(t, "startup", res.Trigger)
	assert.Equal(t, 2, res.TotalServers)
	assert.Equal(t, 1, res.SyncedServers)
	assert.Equal(t, 1, res.FailedServers)
	assert.Equal(t, 1, res.TotalAdded)

	outcomesByName := make(map[string]types.ServerToolSyncOutcome, len(res.Results))
	for _, o := range res.Results {
		outcomesByName[o.Name] = o
	}
	assert.Equal(t, "synced", outcomesByName["healthy"].Status)
	assert.Equal(t, []string{"healthy__added_tool"}, outcomesByName["healthy"].ToolsAdded)
	assert.Equal(t, "error", outcomesByName["broken"].Status)
	_, hasDisabled := outcomesByName["disabled_srv"]
	assert.False(t, hasDisabled, "disabled servers must be skipped during bulk sync")

	last := service.LastBulkSync()
	require.NotNil(t, last)
	assert.Equal(t, "startup", last.Trigger)
	assert.Equal(t, 1, last.SyncedServers)
}
