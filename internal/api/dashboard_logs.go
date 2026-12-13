package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/mcpjungle/mcpjungle/internal/service/calllog"
	"github.com/mcpjungle/mcpjungle/pkg/types"
)

func parseDashboardLogQuery(c *gin.Context) calllog.LogQuery {
	ua := strings.TrimSpace(c.Query("ua"))
	if ua == "" {
		ua = strings.TrimSpace(c.Query("user_agent"))
	}
	q := calllog.LogQuery{
		Status:    strings.TrimSpace(c.Query("status")),
		Server:    strings.TrimSpace(c.Query("server")),
		Tool:      strings.TrimSpace(c.Query("tool")),
		Group:     strings.TrimSpace(c.Query("group")),
		Client:    strings.TrimSpace(c.Query("client")),
		ClientIP:  strings.TrimSpace(c.Query("ip")),
		UserAgent: ua,
		SessionID: strings.TrimSpace(c.Query("session_id")),
		Sort:      strings.TrimSpace(c.DefaultQuery("sort", "desc")),
	}
	if idStr := strings.TrimSpace(c.Query("id")); idStr != "" {
		if id, err := strconv.ParseInt(idStr, 10, 64); err == nil && id > 0 {
			q.ID = id
		}
	}
	if pageStr := strings.TrimSpace(c.Query("page")); pageStr != "" {
		if p, err := strconv.Atoi(pageStr); err == nil && p > 0 {
			q.Page = p
		}
	}
	if sizeStr := strings.TrimSpace(c.Query("page_size")); sizeStr != "" {
		if ps, err := strconv.Atoi(sizeStr); err == nil && ps > 0 {
			q.PageSize = ps
		}
	}
	calllog.ParseSearchTokens(c.Query("q"), &q)
	return q
}

func (s *Server) dashboardLogsHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		if s.callLogService == nil {
			c.JSON(http.StatusOK, &types.DashboardLogListResponse{
				Items:      []types.DashboardToolCallSummary{},
				Page:       1,
				PageSize:   50,
				TotalPages: 1,
				Source:     "hot",
			})
			return
		}
		q := parseDashboardLogQuery(c)
		resp, err := s.callLogService.QueryHotLogs(q)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, resp)
	}
}

func (s *Server) dashboardLogDetailHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		if s.callLogService == nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "call logging is disabled"})
			return
		}
		id, err := strconv.ParseInt(c.Param("id"), 10, 64)
		if err != nil || id <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid log id"})
			return
		}
		detail, err := s.callLogService.GetLogDetail(id)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				c.JSON(http.StatusNotFound, gin.H{"error": fmt.Sprintf("log #%d not found", id)})
				return
			}
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, detail)
	}
}

func (s *Server) dashboardLogsClearHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		if s.callLogService == nil {
			c.JSON(http.StatusOK, gin.H{"deleted": 0})
			return
		}
		deleted, err := s.callLogService.ClearHotLogs()
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"deleted": deleted})
	}
}

func (s *Server) dashboardLogsStreamHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		if s.callLogService == nil {
			c.Status(http.StatusNoContent)
			return
		}
		c.Writer.Header().Set("Content-Type", "text/event-stream")
		c.Writer.Header().Set("Cache-Control", "no-cache")
		c.Writer.Header().Set("Connection", "keep-alive")
		c.Writer.Header().Set("X-Accel-Buffering", "no")

		ch, cancel := s.callLogService.Subscribe()
		defer cancel()

		keepAlive := time.NewTicker(20 * time.Second)
		defer keepAlive.Stop()

		ctx := c.Request.Context()
		c.Stream(func(w io.Writer) bool {
			select {
			case <-ctx.Done():
				return false
			case <-keepAlive.C:
				_, _ = fmt.Fprint(w, ": ping\n\n")
				return true
			case ev, ok := <-ch:
				if !ok {
					return false
				}
				payload, err := json.Marshal(ev)
				if err != nil {
					return true
				}
				_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, payload)
				return true
			}
		})
	}
}

func (s *Server) dashboardLogsExportHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		if s.callLogService == nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "call logging is disabled"})
			return
		}
		q := parseDashboardLogQuery(c)
		format := strings.ToLower(strings.TrimSpace(c.DefaultQuery("format", "jsonl")))
		archive := strings.TrimSpace(c.Query("archive"))
		ts := time.Now().UTC().Format("20060102_150405")

		if format == "parquet" && archive == "" {
			filename := fmt.Sprintf("mcpjungle_tool_calls_%s.parquet", ts)
			c.Header("Content-Type", "application/vnd.apache.parquet")
			c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
			if err := s.callLogService.ExportHotLogsParquet(c.Writer, q); err != nil {
				if !c.Writer.Written() {
					c.Writer.Header().Del("Content-Disposition")
					c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
					return
				}
				log.Printf("[dashboard] failed streaming parquet export: %v", err)
			}
			return
		}

		filename := fmt.Sprintf("mcpjungle_tool_calls_%s.jsonl", ts)
		c.Header("Content-Type", "application/x-ndjson; charset=utf-8")
		c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))

		var err error
		if archive != "" {
			err = s.callLogService.ExportArchiveJSONL(c.Writer, archive, q)
		} else {
			err = s.callLogService.ExportHotLogsJSONL(c.Writer, q)
		}
		if err != nil {
			if !c.Writer.Written() {
				c.Writer.Header().Del("Content-Disposition")
				if errors.Is(err, os.ErrNotExist) {
					c.JSON(http.StatusNotFound, gin.H{"error": "archive file not found"})
					return
				}
				c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
				return
			}
			log.Printf("[dashboard] failed streaming jsonl export: %v", err)
		}
	}
}

func (s *Server) dashboardLogArchivesHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		if s.callLogService == nil {
			c.JSON(http.StatusOK, &types.DashboardLogArchivesResponse{
				Archives: []types.DashboardLogArchiveFile{},
			})
			return
		}
		resp, err := s.callLogService.ListArchives()
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, resp)
	}
}

func (s *Server) dashboardRollLogArchiveHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		if s.callLogService == nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "call logging is disabled"})
			return
		}
		var req struct {
			Limit int `json:"limit"`
		}
		_ = c.ShouldBindJSON(&req)
		info, err := s.callLogService.RollArchive(req.Limit)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, info)
	}
}

func (s *Server) dashboardArchiveRowsHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		if s.callLogService == nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "call logging is disabled"})
			return
		}
		fileName := c.Param("fileName")
		q := parseDashboardLogQuery(c)
		resp, err := s.callLogService.QueryArchiveRows(fileName, q)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				c.JSON(http.StatusNotFound, gin.H{"error": "archive file not found"})
				return
			}
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, resp)
	}
}

func (s *Server) dashboardArchiveDownloadHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		if s.callLogService == nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "call logging is disabled"})
			return
		}
		fileName := c.Param("fileName")
		path, err := s.callLogService.ResolveArchivePath(fileName)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				c.JSON(http.StatusNotFound, gin.H{"error": "archive file not found"})
				return
			}
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.Header("Content-Type", "application/vnd.apache.parquet")
		c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%q", fileName))
		http.ServeFile(c.Writer, c.Request, path)
	}
}

func (s *Server) dashboardArchiveDeleteHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		if s.callLogService == nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "call logging is disabled"})
			return
		}
		fileName := c.Param("fileName")
		if err := s.callLogService.DeleteArchive(fileName); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				c.JSON(http.StatusNotFound, gin.H{"error": "archive file not found"})
				return
			}
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"deleted": true, "file_name": fileName})
	}
}

func (s *Server) dashboardSessionsHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		resp := &types.DashboardSessionsResponse{
			InboundSessions:  []types.DashboardInboundSession{},
			UpstreamSessions: []types.DashboardUpstreamSession{},
		}
		if s.callLogService != nil {
			resp.InboundSessions = s.callLogService.Sessions().List()
		}
		if s.mcpService != nil {
			transportMap := make(map[string]string)
			if servers, err := s.mcpService.ListMcpServers(); err == nil {
				for _, srv := range servers {
					transportMap[srv.Name] = string(srv.Transport)
				}
			}
			for _, snap := range s.mcpService.ListUpstreamSessions() {
				resp.UpstreamSessions = append(resp.UpstreamSessions, types.DashboardUpstreamSession{
					ServerName:     snap.ServerName,
					Transport:      transportMap[snap.ServerName],
					SessionMode:    "stateful",
					CreatedAt:      snap.CreatedAt.UTC(),
					LastUsedAt:     snap.LastUsedAt.UTC(),
					IdleTimeoutSec: snap.IdleTimeoutSec,
					Status:         "ACTIVE",
				})
			}
		}
		c.JSON(http.StatusOK, resp)
	}
}

func (s *Server) dashboardInvalidateUpstreamSessionHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		name := c.Param("serverName")
		if name == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "serverName is required"})
			return
		}
		if s.mcpService != nil {
			s.mcpService.InvalidateUpstreamSession(name, "manual reset from dashboard")
		}
		c.JSON(http.StatusOK, gin.H{"invalidated": true, "server_name": name})
	}
}
