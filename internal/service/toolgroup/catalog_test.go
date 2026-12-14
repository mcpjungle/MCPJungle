package toolgroup

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/mcpjungle/mcpjungle/internal/model"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
)

func TestGroupCatalogLifecycleAndScope(t *testing.T) {
	db := setupInMemoryDB(t)
	require.NoError(t, db.AutoMigrate(&model.UpstreamOAuthToken{}, &model.UpstreamOAuthPendingSession{}))
	svc := newTestMCPService(t, db)
	t.Cleanup(svc.Shutdown)
	groups, err := NewToolGroupService(db, svc)
	require.NoError(t, err)

	const originalURI = "docs://example/layout"
	const uri = "mcpj://res/docs/ZG9jczovL2V4YW1wbGUvbGF5b3V0"
	upstream := server.NewMCPServer("fixture", "1")
	upstream.AddTool(mcp.NewTool("test"), func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return mcp.NewToolResultText("fixture"), nil
	})
	upstream.AddPrompt(mcp.Prompt{Name: "guide"}, func(context.Context, mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		return mcp.NewGetPromptResult("fixture", []mcp.PromptMessage{mcp.NewPromptMessage(mcp.RoleUser, mcp.NewTextContent("guide text"))}), nil
	})
	upstream.AddResource(mcp.Resource{URI: originalURI, Name: "layout", MIMEType: "text/plain"},
		func(_ context.Context, req mcp.ReadResourceRequest) ([]mcp.ResourceContents, error) {
			return []mcp.ResourceContents{mcp.TextResourceContents{URI: req.Params.URI, Text: "layout text"}}, nil
		})
	httpServer := httptest.NewServer(server.NewStreamableHTTPServer(upstream))
	t.Cleanup(httpServer.Close)
	sseServer := httptest.NewServer(server.NewSSEServer(upstream))
	t.Cleanup(sseServer.Close)
	sseBackend, err := model.NewSSEServer("legacy", "", sseServer.URL+"/sse", "", "")
	require.NoError(t, err)
	require.NoError(t, svc.RegisterMcpServerWithOAuthSupport(context.Background(), nil, sseBackend, false, ""))
	for _, name := range []string{"docs", "other"} {
		backend, err := model.NewStreamableHTTPServer(name, "", httpServer.URL, "", nil, "")
		require.NoError(t, err)
		require.NoError(t, svc.RegisterMcpServerWithOAuthSupport(context.Background(), nil, backend, false, ""))
	}

	group := &model.ToolGroup{Name: "test", IncludedServers: datatypes.JSON(`["docs","legacy"]`)}
	require.NoError(t, groups.CreateToolGroup(group))
	proxy, _ := groups.GetToolGroupMCPServer(group.Name)
	ctx := context.WithValue(context.Background(), "mode", model.ModeEnterprise)
	clientCtx := func(allow string) context.Context {
		return context.WithValue(ctx, "client", &model.McpClient{AllowList: datatypes.JSON(allow)})
	}
	both := clientCtx(`["docs","other"]`)
	onlyOther := clientCtx(`["other"]`)
	call := func(proxy *server.MCPServer, ctx context.Context, method string, params map[string]string) map[string]json.RawMessage {
		t.Helper()
		wire, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		require.NoError(t, err)
		wire, err = json.Marshal(proxy.HandleMessage(ctx, wire))
		require.NoError(t, err)
		var reply map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(wire, &reply))
		return reply
	}
	list := func(proxy *server.MCPServer, ctx context.Context, kind string) int {
		t.Helper()
		reply := call(proxy, ctx, kind+"/list", nil)
		require.Empty(t, reply["error"])
		var result map[string][]json.RawMessage
		require.NoError(t, json.Unmarshal(reply["result"], &result))
		return len(result[kind])
	}
	read := func(ctx context.Context, resourceURI string) map[string]json.RawMessage {
		return call(proxy, ctx, "resources/read", map[string]string{"uri": resourceURI})
	}
	get := func(ctx context.Context, name string) map[string]json.RawMessage {
		return call(proxy, ctx, "prompts/get", map[string]string{"name": name})
	}

	require.Zero(t, list(proxy, both, "resources"))
	require.Zero(t, list(proxy, both, "prompts"))
	group.IncludeResources, group.IncludePrompts = true, true
	_, err = groups.UpdateToolGroup(group.Name, group)
	require.NoError(t, err)
	require.Equal(t, 1, list(proxy, both, "resources"))
	require.Equal(t, 1, list(proxy, both, "prompts"))
	require.Equal(t, 1, list(proxy, both, "tools"))
	require.Contains(t, string(read(both, uri)["result"]), "layout text")
	require.Contains(t, string(get(both, "docs__guide")["result"]), "guide text")

	require.Zero(t, list(proxy, onlyOther, "resources"))
	require.Zero(t, list(proxy, onlyOther, "prompts"))
	require.NotEmpty(t, read(onlyOther, uri)["error"])
	require.NotEmpty(t, get(onlyOther, "docs__guide")["error"])
	require.NotEmpty(t, read(both, "mcpj://res/other/ZG9jczovL2V4YW1wbGUvbGF5b3V0")["error"])
	require.NotEmpty(t, get(both, "other__guide")["error"])
	require.Zero(t, list(proxy, ctx, "resources"))
	require.Zero(t, list(proxy, ctx, "prompts"))
	require.NotEmpty(t, read(ctx, uri)["error"])
	require.NotEmpty(t, get(ctx, "docs__guide")["error"])
	sse, _ := groups.GetToolGroupSseMCPServer(group.Name)
	require.Zero(t, list(sse, both, "resources"))
	require.Zero(t, list(sse, both, "prompts"))
	legacy := clientCtx(`["legacy"]`)
	require.Equal(t, 1, list(sse, legacy, "resources"))
	require.Equal(t, 1, list(sse, legacy, "prompts"))
	require.Zero(t, list(proxy, legacy, "resources"))
	require.Zero(t, list(proxy, legacy, "prompts"))

	_, err = svc.DisableResources(uri)
	require.NoError(t, err)
	_, err = svc.DisablePrompts("docs__guide")
	require.NoError(t, err)
	require.Zero(t, list(proxy, both, "resources"))
	require.Zero(t, list(proxy, both, "prompts"))
	require.NotEmpty(t, read(both, uri)["error"])
	require.NotEmpty(t, get(both, "docs__guide")["error"])
	_, err = svc.EnableResources(uri)
	require.NoError(t, err)
	_, err = svc.EnablePrompts("docs__guide")
	require.NoError(t, err)
	require.Equal(t, 1, list(proxy, both, "resources"))
	require.Equal(t, 1, list(proxy, both, "prompts"))

	require.NoError(t, svc.DeregisterMcpServer("docs"))
	require.Zero(t, list(proxy, both, "resources"))
	require.Zero(t, list(proxy, both, "prompts"))
	backend, err := model.NewStreamableHTTPServer("docs", "", httpServer.URL, "", nil, "")
	require.NoError(t, err)
	require.NoError(t, svc.RegisterMcpServerWithOAuthSupport(context.Background(), nil, backend, false, ""))
	require.Equal(t, 1, list(proxy, both, "resources"))
	require.Equal(t, 1, list(proxy, both, "prompts"))

	restarted, err := NewToolGroupService(db, svc)
	require.NoError(t, err)
	proxy, _ = restarted.GetToolGroupMCPServer(group.Name)
	require.Equal(t, 1, list(proxy, both, "resources"))
	require.Equal(t, 1, list(proxy, both, "prompts"))

	group.IncludeResources, group.IncludePrompts = false, false
	_, err = restarted.UpdateToolGroup(group.Name, group)
	require.NoError(t, err)
	persisted, err := restarted.GetToolGroup(group.Name)
	require.NoError(t, err)
	require.False(t, persisted.IncludeResources)
	require.False(t, persisted.IncludePrompts)
	require.Zero(t, list(proxy, both, "resources"))
	require.Zero(t, list(proxy, both, "prompts"))
}
