package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	"github.com/mcpjungle/mcpjungle/pkg/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func setupDashboardSyncTestServer(t *testing.T, mode model.ServerMode) *Server {
	t.Helper()
	gin.SetMode(gin.TestMode)

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, migrations.Migrate(db))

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

	cfgSvc := configSvc.NewServerConfigService(db)
	_, err = cfgSvc.Init(mode)
	require.NoError(t, err)

	tgSvc, err := toolgroup.NewToolGroupService(db, mcpService)
	require.NoError(t, err)

	srv, err := NewServer(&ServerOptions{
		MCPProxyServer:    mcpProxy,
		SseMcpProxyServer: sseProxy,
		MCPService:        mcpService,
		MCPClientService:  mcpclient.NewMCPClientService(db),
		ConfigService:     cfgSvc,
		UserService:       userSvc.NewUserService(db),
		ToolGroupService:  tgSvc,
		DashboardService:  dashboard.NewService(db, false),
		Metrics:           telemetry.NewNoopCustomMetrics(),
	})
	require.NoError(t, err)
	return srv
}

func TestDashboardBulkSyncEndpoints(t *testing.T) {
	srv := setupDashboardSyncTestServer(t, model.ModeDev)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/dashboard/servers/sync-all", nil)
	srv.Router().ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var syncRes types.SyncAllServersResult
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &syncRes))
	assert.Equal(t, "manual", syncRes.Trigger)
	assert.Equal(t, 0, syncRes.TotalServers)

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/dashboard/servers/sync-status", nil)
	srv.Router().ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"trigger":"manual"`)
}

func TestDashboardBulkSyncHiddenInEnterpriseMode(t *testing.T) {
	srv := setupDashboardSyncTestServer(t, model.ModeEnterprise)

	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/dashboard/servers/sync-all"},
		{http.MethodGet, "/api/dashboard/servers/sync-status"},
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, tc.path, nil)
		srv.Router().ServeHTTP(w, req)
		assert.Equal(t, http.StatusNotFound, w.Code, tc.path)
	}
}
