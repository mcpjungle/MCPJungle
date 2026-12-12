package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	mcpserver "github.com/mark3labs/mcp-go/server"
	"github.com/mcpjungle/mcpjungle/internal/migrations"
	"github.com/mcpjungle/mcpjungle/internal/model"
	configSvc "github.com/mcpjungle/mcpjungle/internal/service/config"
	"github.com/mcpjungle/mcpjungle/internal/service/dashboard"
	mcpSvc "github.com/mcpjungle/mcpjungle/internal/service/mcp"
	"github.com/mcpjungle/mcpjungle/internal/service/mcpclient"
	"github.com/mcpjungle/mcpjungle/internal/service/toolgroup"
	userSvc "github.com/mcpjungle/mcpjungle/internal/service/user"
	"github.com/mcpjungle/mcpjungle/internal/telemetry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
	"gorm.io/gorm"
)

func TestDashboardToolGroups_ServerBindingExclusionsAndEdit(t *testing.T) {
	gin.SetMode(gin.TestMode)

	dbPath := filepath.Join(t.TempDir(), "dash_tool_groups.db")
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, migrations.Migrate(db))

	alphaSrv, err := model.NewStdioServer("alpha", "Alpha", "echo", nil, nil, "")
	require.NoError(t, err)
	require.NoError(t, db.Create(alphaSrv).Error)
	betaSrv, err := model.NewStdioServer("beta", "Beta", "echo", nil, nil, "")
	require.NoError(t, err)
	require.NoError(t, db.Create(betaSrv).Error)

	require.NoError(t, db.Create(&model.Tool{
		ServerID: alphaSrv.ID, Name: "read", Description: "read", InputSchema: datatypes.JSON(`{"type":"object"}`), Enabled: true,
	}).Error)
	require.NoError(t, db.Create(&model.Tool{
		ServerID: alphaSrv.ID, Name: "write", Description: "write", InputSchema: datatypes.JSON(`{"type":"object"}`), Enabled: true,
	}).Error)
	disabledTool := model.Tool{
		ServerID: alphaSrv.ID, Name: "off", Description: "disabled", InputSchema: datatypes.JSON(`{"type":"object"}`), Enabled: true,
	}
	require.NoError(t, db.Create(&disabledTool).Error)
	require.NoError(t, db.Model(&disabledTool).Update("enabled", false).Error)

	require.NoError(t, db.Create(&model.Tool{
		ServerID: betaSrv.ID, Name: "ping", Description: "ping", InputSchema: datatypes.JSON(`{"type":"object"}`), Enabled: true,
	}).Error)

	mcpProxy := mcpserver.NewMCPServer("test-proxy", "0.1.0")
	sseProxy := mcpserver.NewMCPServer("test-sse-proxy", "0.1.0")
	mcpService, err := mcpSvc.NewMCPService(&mcpSvc.ServiceConfig{
		DB:                      db,
		McpProxyServer:          mcpProxy,
		SseMcpProxyServer:       sseProxy,
		Metrics:                 telemetry.NewNoopCustomMetrics(),
		McpServerInitReqTimeout: 5,
	})
	require.NoError(t, err)
	t.Cleanup(mcpService.Shutdown)

	tgSvc, err := toolgroup.NewToolGroupService(db, mcpService)
	require.NoError(t, err)

	srv, err := NewServer(&ServerOptions{
		MCPProxyServer:    mcpProxy,
		SseMcpProxyServer: sseProxy,
		MCPService:        mcpService,
		MCPClientService:  mcpclient.NewMCPClientService(db),
		ConfigService:     configSvc.NewServerConfigService(db),
		UserService:       userSvc.NewUserService(db),
		ToolGroupService:  tgSvc,
		DashboardService:  dashboard.NewService(db, false),
		Metrics:           telemetry.NewNoopCustomMetrics(),
	})
	require.NoError(t, err)
	require.NoError(t, srv.InitDev())

	// 1. Create group bound to server "alpha" (which has a disabled tool) while excluding alpha__write.
	w := httptest.NewRecorder()
	createReq := httptest.NewRequest(
		http.MethodPost,
		"/api/dashboard/tool-groups",
		bytes.NewBufferString(`{"name":"dev-safe","description":"Safe dev","included_servers":["alpha"],"excluded_tools":["alpha__write"]}`),
	)
	createReq.Header.Set("Content-Type", "application/json")
	srv.Router().ServeHTTP(w, createReq)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	var created dashboardToolGroup
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	assert.Equal(t, "dev-safe", created.Name)
	assert.Equal(t, []string{"alpha"}, created.IncludedServers)
	assert.Empty(t, created.IncludedTools)
	assert.Equal(t, []string{"alpha__write"}, created.ExcludedTools)
	assert.Equal(t, 1, created.ToolCount) // only alpha__read is enabled & not excluded
	assert.Contains(t, created.StreamableHTTPEndpoint, "/v0/groups/dev-safe/mcp")

	// 2. Edit in-place via PUT /api/dashboard/tool-groups/:name: add beta__ping, clear exclusions & description.
	w = httptest.NewRecorder()
	editReq := httptest.NewRequest(
		http.MethodPut,
		"/api/dashboard/tool-groups/dev-safe",
		bytes.NewBufferString(`{"description":"","included_servers":["alpha"],"included_tools":["beta__ping"],"excluded_tools":[]}`),
	)
	editReq.Header.Set("Content-Type", "application/json")
	srv.Router().ServeHTTP(w, editReq)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var updated dashboardToolGroup
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &updated))
	assert.Equal(t, "", updated.Description)
	assert.Equal(t, []string{"alpha"}, updated.IncludedServers)
	assert.Equal(t, []string{"beta__ping"}, updated.IncludedTools)
	assert.Empty(t, updated.ExcludedTools)
	assert.Equal(t, 3, updated.ToolCount) // alpha__read, alpha__write, beta__ping
}
