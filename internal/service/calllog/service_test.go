package calllog

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/mcpjungle/mcpjungle/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func setupTestCallLogService(t *testing.T) *Service {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.ToolCallLog{}))

	archiveDir := filepath.Join(t.TempDir(), "archives")
	svc, err := NewService(Config{
		DB:              db,
		ArchiveDir:      archiveDir,
		MaxHotRows:      100,
		ArchiveBatch:    50,
		MaxPayloadBytes: 4096,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		svc.Shutdown()
		if sqlDB, serr := db.DB(); serr == nil {
			_ = sqlDB.Close()
		}
	})
	return svc
}

func TestCallLogHotParquetArchiveAndIndexedLookup(t *testing.T) {
	svc := setupTestCallLogService(t)

	meta := &RequestMeta{
		ClientName:    "gemini-cli",
		ClientVersion: "1.4.2",
		ClientIP:      "10.0.0.42",
		RemoteAddr:    "10.0.0.42:54321",
		ForwardedFor:  "203.0.113.5, 10.0.0.42",
		UserAgent:     "gemini-cli/1.4.2",
		Endpoint:      "/v0/groups/Development/mcp?mode=discovery",
		GroupName:     "Development",
		Transport:     "streamable_http",
		SessionID:     "sess-abc-123",
		JSONRPCID:     "42",
		Headers: SanitizeHeaders(http.Header{
			"Authorization": []string{"Bearer super-secret-token"},
			"User-Agent":    []string{"gemini-cli/1.4.2"},
		}),
	}
	ctx := WithRequestMeta(context.Background(), meta)

	// Record 15 tool calls including sensitive args and an error call.
	for i := 1; i <= 15; i++ {
		h := svc.RecordStart(ctx, StartInput{
			CallKind:      "discovery",
			ServerName:    "idea",
			ToolName:      "git_status",
			CanonicalName: "idea__git_status",
			Transport:     "streamable_http",
			Request: map[string]any{
				"index":     i,
				"api_key":   "sk-should-be-redacted",
				"directory": "F:/IdeaProjects/MCPJungle",
			},
		})
		status := model.ToolCallStatusSuccess
		errCode := ""
		errMsg := ""
		if i == 7 {
			status = model.ToolCallStatusError
			errCode = "upstream_error"
			errMsg = "simulated failure"
		}
		h.Finish(FinishInput{
			Status:           status,
			Transport:        "streamable_http",
			UpstreamDuration: 15 * time.Millisecond,
			Response: map[string]any{
				"ok":    status == model.ToolCallStatusSuccess,
				"index": i,
			},
			ErrorCode:    errCode,
			ErrorMessage: errMsg,
		})
	}
	svc.FlushSync()

	// Verify hot query + pagination + filtering.
	hotPage, err := svc.QueryHotLogs(LogQuery{Page: 1, PageSize: 5, Sort: "desc"})
	require.NoError(t, err)
	assert.Equal(t, int64(15), hotPage.Total)
	assert.Len(t, hotPage.Items, 5)
	assert.Equal(t, int64(15), hotPage.Items[0].ID)
	assert.Equal(t, "10.0.0.42", hotPage.Items[0].ClientIP)

	// Verify detail sanitization (Authorization & api_key redacted).
	detail, err := svc.GetLogDetail(7)
	require.NoError(t, err)
	assert.Equal(t, "ERROR", detail.Status)
	assert.Equal(t, "[REDACTED]", detail.Headers["Authorization"])
	assert.Contains(t, detail.RequestRaw, `"api_key":"[REDACTED]"`)
	assert.NotContains(t, detail.RequestRaw, "sk-should-be-redacted")

	// Verify streaming Parquet+Zstd export works.
	var exportBuf bytes.Buffer
	require.NoError(t, svc.ExportHotLogsParquet(&exportBuf, LogQuery{}))
	assert.Greater(t, exportBuf.Len(), 100)

	// Roll first 10 rows into an immutable Parquet+Zstd archive.
	archiveInfo, err := svc.RollArchive(10)
	require.NoError(t, err)
	assert.Equal(t, int64(1), archiveInfo.MinLogID)
	assert.Equal(t, int64(10), archiveInfo.MaxLogID)
	assert.Equal(t, int64(10), archiveInfo.RowCount)
	assert.Equal(t, "zstd", archiveInfo.Compression)

	// Hot table should now have 5 rows (#11..#15).
	hotAfter, err := svc.QueryHotLogs(LogQuery{Page: 1, PageSize: 20})
	require.NoError(t, err)
	assert.Equal(t, int64(5), hotAfter.Total)

	// Transparent GetLogDetail(#7) should now resolve from the Parquet archive via L1+L2 ID index!
	archivedDetail, err := svc.GetLogDetail(7)
	require.NoError(t, err)
	assert.Equal(t, "archive", archivedDetail.Source)
	assert.Equal(t, archiveInfo.FileName, archivedDetail.ArchiveFile)
	assert.Equal(t, "ERROR", archivedDetail.Status)
	assert.Equal(t, "simulated failure", archivedDetail.ErrorMessage)
	assert.Equal(t, "[REDACTED]", archivedDetail.Headers["Authorization"])
	assert.Contains(t, archivedDetail.RequestRaw, `"api_key":"[REDACTED]"`)

	// Paginate inside the Parquet archive (column-projected fast path).
	archPage1, err := svc.QueryArchiveRows(archiveInfo.FileName, LogQuery{Page: 1, PageSize: 4, Sort: "desc"})
	require.NoError(t, err)
	assert.Equal(t, int64(10), archPage1.Total)
	assert.Equal(t, 3, archPage1.TotalPages)
	assert.Len(t, archPage1.Items, 4)
	assert.Equal(t, int64(10), archPage1.Items[0].ID)
	assert.Equal(t, int64(7), archPage1.Items[3].ID)

	// Filtered query inside the Parquet archive.
	archFiltered, err := svc.QueryArchiveRows(archiveInfo.FileName, LogQuery{Status: "ERROR"})
	require.NoError(t, err)
	assert.Equal(t, int64(1), archFiltered.Total)
	assert.Equal(t, int64(7), archFiltered.Items[0].ID)

	// Verify inbound session tracker captured calls & errors.
	sessions := svc.Sessions().List()
	require.Len(t, sessions, 1)
	assert.Equal(t, "gemini-cli", sessions[0].ClientName)
	assert.Equal(t, int64(15), sessions[0].CallCount)
	assert.Equal(t, int64(1), sessions[0].ErrorCount)
}

func TestSanitizePayload_StructuredTruncationPreservesValidJSON(t *testing.T) {
	hugeText := strings.Repeat("line of output\n", 8000)
	payload := map[string]any{
		"content": []any{
			map[string]any{"type": "text", "text": hugeText},
		},
		"isError": false,
	}
	sanitized, origBytes, truncated := SanitizePayload(payload, 4096)
	assert.True(t, truncated)
	assert.Greater(t, origBytes, int64(4096))
	assert.LessOrEqual(t, len(sanitized), 4096)
	assert.True(t, json.Valid([]byte(sanitized)), "truncated MCP envelope should remain valid JSON")
	assert.Contains(t, sanitized, "(truncated)")
}

func TestGetLogDetail_ImmediateAfterFinishAndInflightPagination(t *testing.T) {
	svc := setupTestCallLogService(t)
	ctx := WithRequestMeta(context.Background(), &RequestMeta{
		ClientName: "test-client",
		SessionID:  "sess-1",
	})

	// Finish a call without calling FlushSync manually; GetLogDetail must not 404.
	h1 := svc.RecordStart(ctx, StartInput{
		ServerName: "demo",
		ToolName:   "fast_tool",
		Request:    map[string]any{"arguments": map[string]any{"a": 1}},
	})
	h1.Finish(FinishInput{
		Status:   model.ToolCallStatusSuccess,
		Response: map[string]any{"content": []any{map[string]any{"type": "text", "text": "done"}}},
	})
	detail, err := svc.GetLogDetail(h1.id)
	require.NoError(t, err)
	assert.Equal(t, "SUCCESS", detail.Status)
	assert.Equal(t, "done", detail.ResponsePreview)

	// Start two in-flight RUNNING calls and verify detail payload + pageSize cap + total consistency.
	runningCtx := WithRequestMeta(context.Background(), &RequestMeta{
		ClientName: "test-client",
		SessionID:  "sess-1",
		Headers:    map[string]string{"X-Trace": "running-1"},
	})
	h2 := svc.RecordStart(runningCtx, StartInput{
		ServerName: "demo",
		ToolName:   "slow_1",
		Request:    map[string]any{"arguments": map[string]any{"cmd": "echo hi"}},
	})
	h3 := svc.RecordStart(runningCtx, StartInput{ServerName: "demo", ToolName: "slow_2"})
	defer h2.Finish(FinishInput{Status: model.ToolCallStatusSuccess})
	defer h3.Finish(FinishInput{Status: model.ToolCallStatusSuccess})

	runningDetail, err := svc.GetLogDetail(h2.id)
	require.NoError(t, err)
	assert.Equal(t, "RUNNING", runningDetail.Status)
	assert.Contains(t, runningDetail.RequestRaw, `"cmd":"echo hi"`)
	assert.Equal(t, "running-1", runningDetail.Headers["X-Trace"])

	page1, err := svc.QueryHotLogs(LogQuery{Page: 1, PageSize: 2, Sort: "desc"})
	require.NoError(t, err)
	assert.Equal(t, int64(3), page1.Total)
	assert.Len(t, page1.Items, 2)
	assert.True(t, page1.HasMore)
	assert.Equal(t, "RUNNING", page1.Items[0].Status)
	assert.Equal(t, "RUNNING", page1.Items[1].Status)

	page2, err := svc.QueryHotLogs(LogQuery{Page: 2, PageSize: 2, Sort: "desc"})
	require.NoError(t, err)
	assert.Equal(t, int64(3), page2.Total)
	assert.Len(t, page2.Items, 1)
	assert.False(t, page2.HasMore)
	assert.Equal(t, "SUCCESS", page2.Items[0].Status)
}

func TestParseSearchTokensAndQuotedFilters(t *testing.T) {
	var q LogQuery
	ParseSearchTokens(`client:"gemini web" ua:"Google Agent" ip:108.177.68.6 status:success freeword`, &q)
	assert.Equal(t, "gemini web", q.Client)
	assert.Equal(t, "Google Agent", q.UserAgent)
	assert.Equal(t, "108.177.68.6", q.ClientIP)
	assert.Equal(t, "SUCCESS", q.Status)
	assert.Equal(t, "freeword", q.Query)

	svc := setupTestCallLogService(t)
	ctxA := WithRequestMeta(context.Background(), &RequestMeta{
		ClientName: "gemini web",
		ClientIP:   "108.177.68.6",
		UserAgent:  "Google",
	})
	hA := svc.RecordStart(ctxA, StartInput{ServerName: "desktop-commander", ToolName: "edit_block"})
	hA.Finish(FinishInput{Status: model.ToolCallStatusSuccess})

	ctxB := WithRequestMeta(context.Background(), &RequestMeta{
		ClientName: "local",
		ClientIP:   "127.0.0.1",
		UserAgent:  "curl/8.0",
	})
	hB := svc.RecordStart(ctxB, StartInput{ServerName: "desktop-commander", ToolName: "read_file"})
	hB.Finish(FinishInput{Status: model.ToolCallStatusSuccess})

	var qHot LogQuery
	ParseSearchTokens(`client:"gemini web" ua:Google`, &qHot)
	resp, err := svc.QueryHotLogs(qHot)
	require.NoError(t, err)
	require.Equal(t, int64(1), resp.Total)
	assert.Equal(t, "gemini web", resp.Items[0].ClientName)
	assert.Equal(t, "Google", resp.Items[0].UserAgent)
	assert.True(t, qHot.matchesSummary(resp.Items[0]))
}

func TestSanitizePayload_PreservesBase64ImageDataUntouched(t *testing.T) {
	imgBase64 := strings.Repeat("QUJDREVGR0hJSktMTU5PUA==", 8000) // ~192 KB base64 payload
	payload := map[string]any{
		"content": []any{
			map[string]any{
				"type":     "image",
				"mimeType": "image/jpeg",
				"data":     imgBase64,
			},
			map[string]any{
				"type": "text",
				"text": "screenshot captured",
			},
		},
	}

	raw, origBytes, truncated := SanitizePayload(payload, 0)
	assert.False(t, truncated)
	assert.Greater(t, origBytes, int64(len(imgBase64)))
	assert.NotContains(t, raw, "OMITTED_BINARY_BASE64")
	assert.NotContains(t, raw, "omitted_bytes")

	var decoded struct {
		Content []map[string]any `json:"content"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &decoded))
	require.Len(t, decoded.Content, 2)
	assert.Equal(t, imgBase64, decoded.Content[0]["data"])
	assert.Equal(t, "image/jpeg", decoded.Content[0]["mimeType"])

	// Summary preview stays compact and never dumps raw base64 into table cells.
	preview := extractResponsePreview(raw, "")
	assert.Contains(t, preview, "[image · image/jpeg ·")
	assert.Contains(t, preview, "screenshot captured")
	assert.Less(t, len(preview), 500)
}
