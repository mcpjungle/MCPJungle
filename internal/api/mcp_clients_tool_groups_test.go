package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"
	"github.com/mcpjungle/mcpjungle/internal/model"
	mcpSvc "github.com/mcpjungle/mcpjungle/internal/service/mcp"
	"github.com/mcpjungle/mcpjungle/internal/service/mcpclient"
	"github.com/mcpjungle/mcpjungle/internal/service/toolgroup"
	"github.com/mcpjungle/mcpjungle/internal/telemetry"
	"github.com/mcpjungle/mcpjungle/pkg/testhelpers"
	"github.com/mcpjungle/mcpjungle/pkg/types"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
)

const toolGroupClientToken = "tool-group-client-token"

// setupToolGroupClientEnv registers two upstream MCP servers ("svc-a", "svc-b"),
// creates a tool group over svc-a and an MCP client bound to that group.
func setupToolGroupClientEnv(t *testing.T) (*Server, *toolgroup.ToolGroupService) {
	t.Helper()

	setup := testhelpers.SetupTestDB(t)
	t.Cleanup(setup.Cleanup)

	mcpService, err := mcpSvc.NewMCPService(&mcpSvc.ServiceConfig{
		DB:                      setup.DB,
		McpProxyServer:          mcpserver.NewMCPServer("test-proxy", "0.1.0"),
		SseMcpProxyServer:       mcpserver.NewMCPServer("test-proxy-sse", "0.1.0"),
		Metrics:                 telemetry.NewNoopCustomMetrics(),
		McpServerInitReqTimeout: 10,
	})
	require.NoError(t, err)
	t.Cleanup(mcpService.Shutdown)

	registerTestUpstream(t, mcpService, "svc-a")
	registerTestUpstream(t, mcpService, "svc-b")

	tgSvc, err := toolgroup.NewToolGroupService(setup.DB, mcpService)
	require.NoError(t, err)
	require.NoError(t, tgSvc.CreateToolGroup(&model.ToolGroup{
		Name:            "development",
		IncludedServers: datatypes.JSON(`["svc-a"]`),
	}))

	clientSvc := mcpclient.NewMCPClientService(setup.DB)
	_, err = clientSvc.CreateClient(model.McpClient{
		Name:              "group-client",
		AccessToken:       toolGroupClientToken,
		AllowList:         datatypes.JSON(`[]`),
		AllowedToolGroups: datatypes.JSON(`["development"]`),
	})
	require.NoError(t, err)

	return &Server{mcpClientService: clientSvc, toolGroupService: tgSvc}, tgSvc
}

// registerTestUpstream registers an in-process streamable HTTP MCP server.
func registerTestUpstream(t *testing.T, svc *mcpSvc.MCPService, name string) {
	t.Helper()

	upstream := mcpserver.NewMCPServer(name+"-upstream", "0.1.0")
	upstream.AddTool(
		mcp.NewTool("echo", mcp.WithString("msg", mcp.Required())),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			msg, _ := req.GetArguments()["msg"].(string)
			return mcp.NewToolResultText(msg), nil
		},
	)
	httpServer := httptest.NewServer(mcpserver.NewStreamableHTTPServer(upstream))
	t.Cleanup(httpServer.Close)

	serverModel, err := model.NewStreamableHTTPServer(
		name, "test upstream", httpServer.URL, "", nil, types.SessionModeStateless,
	)
	require.NoError(t, err)
	input := &types.RegisterServerInput{
		Name:      name,
		Transport: string(types.TransportStreamableHTTP),
		URL:       httpServer.URL,
	}
	require.NoError(t, svc.RegisterMcpServerWithOAuthSupport(context.Background(), input, serverModel, false, "tester"))
}

// TestCheckAuthForMcpProxyAccess_ResolvesToolGroupBindings verifies that an MCP
// client bound to a tool group gets access to the group's current servers on
// every request, so group changes apply without re-issuing the client token.
func TestCheckAuthForMcpProxyAccess_ResolvesToolGroupBindings(t *testing.T) {
	gin.SetMode(gin.TestMode)

	s, tgSvc := setupToolGroupClientEnv(t)

	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("mode", model.ModeEnterprise) })
	router.Use(s.checkAuthForMcpProxyAccess())
	router.GET("/mcp", func(c *gin.Context) {
		client, ok := c.Request.Context().Value("client").(*model.McpClient)
		require.True(t, ok)
		c.JSON(http.StatusOK, gin.H{
			"effective_allowed_servers": client.EffectiveAllowedServers,
			"can_access_svc_a":          client.CheckHasServerAccess("svc-a"),
			"can_access_svc_b":          client.CheckHasServerAccess("svc-b"),
		})
	})

	request := func() map[string]any {
		req := httptest.NewRequest(http.MethodGet, "/mcp", nil)
		req.Header.Set("Authorization", "Bearer "+toolGroupClientToken)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		var body map[string]any
		require.NoError(t, json.NewDecoder(w.Body).Decode(&body))
		return body
	}

	body := request()
	require.Equal(t, []any{"svc-a"}, body["effective_allowed_servers"])
	require.Equal(t, true, body["can_access_svc_a"])
	require.Equal(t, false, body["can_access_svc_b"])

	// Adding a server to the group must take effect for the existing client token.
	_, err := tgSvc.UpdateToolGroup("development", &model.ToolGroup{
		Name:            "development",
		IncludedServers: datatypes.JSON(`["svc-a","svc-b"]`),
	})
	require.NoError(t, err)

	body = request()
	require.Equal(t, []any{"svc-a", "svc-b"}, body["effective_allowed_servers"])
	require.Equal(t, true, body["can_access_svc_b"])

	// A deleted group must fail closed instead of leaving stale permissions.
	require.NoError(t, tgSvc.DeleteToolGroup("development"))

	body = request()
	require.Empty(t, body["effective_allowed_servers"])
	require.Equal(t, false, body["can_access_svc_a"])
}

// TestListMcpClients_ExposesToolGroupBindings verifies that operators can see
// both the configured tool group bindings and the effective allowed servers.
func TestListMcpClients_ExposesToolGroupBindings(t *testing.T) {
	gin.SetMode(gin.TestMode)

	s, _ := setupToolGroupClientEnv(t)

	router := gin.New()
	router.GET("/clients", s.listMcpClientsHandler())

	req := httptest.NewRequest(http.MethodGet, "/clients", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var clients []struct {
		Name                    string   `json:"name"`
		AllowedToolGroups       []string `json:"allowed_tool_groups"`
		EffectiveAllowedServers []string `json:"effective_allowed_servers"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&clients))
	require.Len(t, clients, 1)
	require.Equal(t, "group-client", clients[0].Name)
	require.Equal(t, []string{"development"}, clients[0].AllowedToolGroups)
	require.Equal(t, []string{"svc-a"}, clients[0].EffectiveAllowedServers)
}
