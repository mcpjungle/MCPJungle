package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	mcpserver "github.com/mark3labs/mcp-go/server"
	"github.com/mcpjungle/mcpjungle/internal/migrations"
	"github.com/mcpjungle/mcpjungle/internal/model"
	"github.com/mcpjungle/mcpjungle/internal/service/calllog"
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

func setupDashboardLogTestServer(t *testing.T, mode model.ServerMode) (*Server, *calllog.Service) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	dbPath := filepath.Join(t.TempDir(), "api_test.db")
	dbConn, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, migrations.Migrate(dbConn))

	callLogSvc, err := calllog.NewService(calllog.Config{
		DB:         dbConn,
		ArchiveDir: filepath.Join(t.TempDir(), "archives"),
	})
	require.NoError(t, err)

	t.Cleanup(func() {
		callLogSvc.Shutdown()
		if sqlDB, serr := dbConn.DB(); serr == nil {
			_ = sqlDB.Close()
		}
	})

	proxy := mcpserver.NewMCPServer("proxy", "0.1.0")
	sseProxy := mcpserver.NewMCPServer("sse-proxy", "0.1.0")

	mcpService, err := mcpSvc.NewMCPService(&mcpSvc.ServiceConfig{
		DB:                      dbConn,
		McpProxyServer:          proxy,
		SseMcpProxyServer:       sseProxy,
		Metrics:                 telemetry.NewNoopCustomMetrics(),
		McpServerInitReqTimeout: 5,
		CallLogService:          callLogSvc,
	})
	require.NoError(t, err)
	t.Cleanup(mcpService.Shutdown)

	cfgSvc := configSvc.NewServerConfigService(dbConn)
	_, err = cfgSvc.Init(mode)
	require.NoError(t, err)

	tgSvc, err := toolgroup.NewToolGroupService(dbConn, mcpService)
	require.NoError(t, err)

	srv, err := NewServer(&ServerOptions{
		MCPProxyServer:    proxy,
		SseMcpProxyServer: sseProxy,
		MCPService:        mcpService,
		MCPClientService:  mcpclient.NewMCPClientService(dbConn),
		ConfigService:     cfgSvc,
		UserService:       userSvc.NewUserService(dbConn),
		ToolGroupService:  tgSvc,
		DashboardService:  dashboard.NewService(dbConn, false),
		CallLogService:    callLogSvc,
		Metrics:           telemetry.NewNoopCustomMetrics(),
	})
	require.NoError(t, err)

	return srv, callLogSvc
}

func TestDashboardLogsArchivesSessionsAndSyncEndpoints(t *testing.T) {
	srv, callLogSvc := setupDashboardLogTestServer(t, model.ModeDev)

	// Seed 6 calls via CallLogService.
	meta := &calllog.RequestMeta{
		ClientName: "test-client",
		ClientIP:   "127.0.0.1",
		RemoteAddr: "127.0.0.1:50000",
		UserAgent:  "test-client/1.0",
		Endpoint:   "/mcp?mode=discovery",
		GroupName:  "Development",
		Transport:  "streamable_http",
		SessionID:  "sess-1",
		JSONRPCID:  "req-1",
		Headers:    map[string]string{"Authorization": "[REDACTED]", "User-Agent": "test-client/1.0"},
	}
	ctx := calllog.WithRequestMeta(context.Background(), meta)
	for i := 1; i <= 6; i++ {
		h := callLogSvc.RecordStart(ctx, calllog.StartInput{
			CallKind:      "discovery",
			ServerName:    "idea",
			ToolName:      "git_status",
			CanonicalName: "idea__git_status",
			Transport:     "streamable_http",
			Request:       map[string]any{"n": i},
		})
		h.Finish(calllog.FinishInput{
			Status:           model.ToolCallStatusSuccess,
			Transport:        "streamable_http",
			UpstreamDuration: 5 * time.Millisecond,
			Response:         map[string]any{"ok": true, "n": i},
		})
	}
	callLogSvc.FlushSync()

	// 1. GET /api/dashboard/logs
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/dashboard/logs?page=1&page_size=4&q=ip:127.0.0.1", nil)
	srv.Router().ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var listResp types.DashboardLogListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &listResp))
	assert.Equal(t, int64(6), listResp.Total)
	assert.Len(t, listResp.Items, 4)
	assert.Equal(t, int64(6), listResp.Items[0].ID)
	assert.NotEmpty(t, listResp.Items[0].RequestPreview)
	assert.NotEmpty(t, listResp.Items[0].ResponsePreview)

	// 1b. Filtered JSONL export from hot logs
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/dashboard/logs/export?format=jsonl&q=ip:127.0.0.1&sort=asc", nil)
	srv.Router().ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "application/x-ndjson")
	lines := strings.Split(strings.TrimSpace(w.Body.String()), "\n")
	require.Len(t, lines, 6)
	var firstExported types.DashboardToolCallDetail
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &firstExported))
	assert.Equal(t, int64(1), firstExported.ID)
	assert.Contains(t, firstExported.RequestRaw, `"n":1`)

	// 2. POST /api/dashboard/logs/archives/roll
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/dashboard/logs/archives/roll", nil)
	srv.Router().ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var rolled types.DashboardLogArchiveFile
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &rolled))
	assert.Equal(t, int64(1), rolled.MinLogID)
	assert.Equal(t, int64(6), rolled.MaxLogID)
	assert.Equal(t, int64(6), rolled.RowCount)

	// 3. GET /api/dashboard/logs/archives
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/dashboard/logs/archives", nil)
	srv.Router().ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var archivesResp types.DashboardLogArchivesResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &archivesResp))
	assert.Equal(t, 1, archivesResp.TotalArchives)
	assert.Equal(t, int64(0), archivesResp.HotRowCount)

	// 4. GET /api/dashboard/logs/archives/:fileName/rows (paginate inside Parquet)
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/dashboard/logs/archives/"+rolled.FileName+"/rows?page=2&page_size=2&sort=desc", nil)
	srv.Router().ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var archRows types.DashboardLogListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &archRows))
	assert.Equal(t, "archive", archRows.Source)
	assert.Equal(t, int64(6), archRows.Total)
	require.Len(t, archRows.Items, 2)
	assert.Equal(t, int64(4), archRows.Items[0].ID)
	assert.Equal(t, int64(3), archRows.Items[1].ID)

	// 5. Transparent ID detail lookup from Parquet archive via GET /api/dashboard/logs/3
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/dashboard/logs/3", nil)
	srv.Router().ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var detail types.DashboardToolCallDetail
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &detail))
	assert.Equal(t, "archive", detail.Source)
	assert.Equal(t, "[REDACTED]", detail.Headers["Authorization"])
	assert.Contains(t, detail.RequestRaw, `"n":3`)

	// 6. Download Parquet file via GET /api/dashboard/logs/archives/:fileName/download
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/dashboard/logs/archives/"+rolled.FileName+"/download", nil)
	srv.Router().ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.True(t, len(w.Body.Bytes()) > 100)
	assert.Equal(t, "PAR1", string(w.Body.Bytes()[:4]))

	// 7. GET /api/dashboard/sessions
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/dashboard/sessions", nil)
	srv.Router().ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var sessResp types.DashboardSessionsResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &sessResp))
	require.Len(t, sessResp.InboundSessions, 1)
	assert.Equal(t, "test-client", sessResp.InboundSessions[0].ClientName)
}

func TestDashboardLogsHiddenInEnterpriseMode(t *testing.T) {
	srv, _ := setupDashboardLogTestServer(t, model.ModeEnterprise)

	for _, path := range []string{
		"/api/dashboard/logs",
		"/api/dashboard/logs/archives",
		"/api/dashboard/sessions",
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		srv.Router().ServeHTTP(w, req)
		assert.Equal(t, http.StatusNotFound, w.Code, path)
	}
}
