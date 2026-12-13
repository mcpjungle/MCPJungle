package calllog

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mcpjungle/mcpjungle/internal/model"
	"github.com/mcpjungle/mcpjungle/pkg/types"
	"gorm.io/gorm"
)

const (
	DefaultMaxHotRows      = 20000
	DefaultArchiveBatch    = 10000
	DefaultMaxPayloadBytes = 16 * 1024 * 1024
	defaultWriteQueueSize  = 2048
	defaultFlushInterval   = 200 * time.Millisecond
	defaultFlushBatchSize  = 50
)

// Config controls call logging, zstd payload truncation, and Parquet auto-archiving.
type Config struct {
	DB              *gorm.DB
	ArchiveDir      string
	MaxHotRows      int
	ArchiveBatch    int
	MaxPayloadBytes int
}

// StartInput describes a newly started MCP tool invocation.
type StartInput struct {
	CallKind      string
	ServerName    string
	ToolName      string
	CanonicalName string
	Transport     string
	Request       any
}

// FinishInput describes the completion outcome of an MCP tool invocation.
type FinishInput struct {
	Status           model.ToolCallStatus
	Transport        string
	UpstreamDuration time.Duration
	Response         any
	ErrorCode        string
	ErrorMessage     string
}

// LogQuery holds search, filter, and pagination options for hot & archived logs.
type LogQuery struct {
	ID        int64
	Query     string
	Status    string
	Server    string
	Tool      string
	Group     string
	Client    string
	ClientIP  string
	UserAgent string
	SessionID string
	Page      int
	PageSize  int
	Sort      string // "desc" (default) | "asc"
}

func (q LogQuery) hasFilters() bool {
	return q.ID > 0 || q.Query != "" || q.Status != "" || q.Server != "" || q.Tool != "" ||
		q.Group != "" || q.Client != "" || q.ClientIP != "" || q.UserAgent != "" || q.SessionID != ""
}

func (q LogQuery) matchesSummary(s types.DashboardToolCallSummary) bool {
	if q.ID > 0 && s.ID != q.ID {
		return false
	}
	if q.Status != "" && !strings.EqualFold(s.Status, q.Status) {
		return false
	}
	if q.Server != "" && !strings.Contains(strings.ToLower(s.ServerName), strings.ToLower(q.Server)) {
		return false
	}
	if q.Tool != "" &&
		!strings.Contains(strings.ToLower(s.ToolName), strings.ToLower(q.Tool)) &&
		!strings.Contains(strings.ToLower(s.CanonicalName), strings.ToLower(q.Tool)) {
		return false
	}
	if q.Group != "" && !strings.Contains(strings.ToLower(s.GroupName), strings.ToLower(q.Group)) {
		return false
	}
	if q.Client != "" && !strings.Contains(strings.ToLower(s.ClientName), strings.ToLower(q.Client)) {
		return false
	}
	if q.ClientIP != "" && !strings.Contains(strings.ToLower(s.ClientIP), strings.ToLower(q.ClientIP)) {
		return false
	}
	if q.UserAgent != "" && !strings.Contains(strings.ToLower(s.UserAgent), strings.ToLower(q.UserAgent)) {
		return false
	}
	if q.SessionID != "" && !strings.Contains(strings.ToLower(s.SessionID), strings.ToLower(q.SessionID)) {
		return false
	}
	if q.Query != "" {
		needle := strings.ToLower(q.Query)
		if !strings.Contains(strings.ToLower(s.ToolName), needle) &&
			!strings.Contains(strings.ToLower(s.CanonicalName), needle) &&
			!strings.Contains(strings.ToLower(s.ServerName), needle) &&
			!strings.Contains(strings.ToLower(s.GroupName), needle) &&
			!strings.Contains(strings.ToLower(s.ClientName), needle) &&
			!strings.Contains(strings.ToLower(s.ClientIP), needle) &&
			!strings.Contains(strings.ToLower(s.UserAgent), needle) &&
			!strings.Contains(strings.ToLower(s.SessionID), needle) &&
			!strings.Contains(strings.ToLower(s.ErrorMessage), needle) &&
			!strings.Contains(strconv.FormatInt(s.ID, 10), needle) {
			return false
		}
	}
	return true
}

// splitSearchTokens splits a search query on whitespace while keeping quoted
// segments intact (e.g. `client:"gemini web" ip:127.0.0.1`).
func splitSearchTokens(raw string) []string {
	var tokens []string
	var buf strings.Builder
	var quote rune
	escaped := false

	flush := func() {
		if buf.Len() > 0 {
			tokens = append(tokens, buf.String())
			buf.Reset()
		}
	}

	for _, r := range raw {
		if escaped {
			buf.WriteRune(r)
			escaped = false
			continue
		}
		if quote != 0 {
			if r == '\\' {
				escaped = true
				buf.WriteRune(r)
				continue
			}
			buf.WriteRune(r)
			if r == quote {
				quote = 0
			}
			continue
		}
		if r == '"' || r == '\'' {
			quote = r
			buf.WriteRune(r)
			continue
		}
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			flush()
			continue
		}
		buf.WriteRune(r)
	}
	flush()
	return tokens
}

func unquoteSearchValue(val string) string {
	val = strings.TrimSpace(val)
	if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
		val = val[1 : len(val)-1]
	} else if len(val) >= 1 && (val[0] == '"' || val[0] == '\'') {
		val = val[1:]
	}
	val = strings.ReplaceAll(val, `\"`, `"`)
	val = strings.ReplaceAll(val, `\'`, `'`)
	return strings.TrimSpace(val)
}

// ParseSearchTokens extracts inline structured prefixes (server:, group:, client:, ip:, ua:, id:, session:)
// from a free-text search query into LogQuery fields. Supports quoted values containing spaces.
func ParseSearchTokens(raw string, q *LogQuery) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	var freeTerms []string
	for _, tok := range splitSearchTokens(raw) {
		if strings.HasPrefix(tok, "#") && len(tok) > 1 {
			if id, err := strconv.ParseInt(tok[1:], 10, 64); err == nil && id > 0 {
				q.ID = id
				continue
			}
		}
		if idx := strings.IndexByte(tok, ':'); idx > 0 && idx < len(tok)-1 {
			prefix := strings.ToLower(tok[:idx])
			val := unquoteSearchValue(tok[idx+1:])
			if val == "" {
				continue
			}
			switch prefix {
			case "server":
				q.Server = val
				continue
			case "tool":
				q.Tool = val
				continue
			case "group":
				q.Group = val
				continue
			case "client":
				q.Client = val
				continue
			case "ip":
				q.ClientIP = val
				continue
			case "ua", "user_agent", "user-agent":
				q.UserAgent = val
				continue
			case "session":
				q.SessionID = val
				continue
			case "status":
				q.Status = strings.ToUpper(val)
				continue
			case "id":
				if id, err := strconv.ParseInt(val, 10, 64); err == nil && id > 0 {
					q.ID = id
					continue
				}
			}
		}
		freeTerms = append(freeTerms, unquoteSearchValue(tok))
	}
	q.Query = strings.Join(freeTerms, " ")
}

// Service manages hot DB persistence, async batch writes, SSE live streaming,
// inbound session tracking, and Parquet+Zstd archive management.
type Service struct {
	db              *gorm.DB
	archiveDir      string
	maxHotRows      int
	archiveBatch    int
	maxPayloadBytes int

	nextID atomic.Int64

	sessions *InboundSessionTracker

	writeCh chan model.ToolCallLog
	flushCh chan chan struct{}
	rollCh  chan struct{}
	stopCh  chan struct{}
	doneCh  chan struct{}
	wg      sync.WaitGroup
	stopped atomic.Bool

	subMu       sync.RWMutex
	subscribers map[chan types.DashboardLogStreamEvent]struct{}

	inflightMu sync.RWMutex
	inflight   map[int64]inflightCall

	archiveMu    sync.RWMutex
	archiveCache []types.DashboardLogArchiveFile
	rollingMu    sync.Mutex
}

type inflightCall struct {
	summary    types.DashboardToolCallSummary
	headers    map[string]string
	requestRaw string
}

// NewService constructs a CallLog Service, initializes the monotonic ID generator
// across both the hot table and existing Parquet archives, and starts background workers.
func NewService(cfg Config) (*Service, error) {
	if cfg.DB == nil {
		return nil, fmt.Errorf("calllog service requires a non-nil DB")
	}
	if cfg.ArchiveDir == "" {
		cfg.ArchiveDir = filepath.Join(".", "log_archives")
	}
	if cfg.MaxHotRows <= 0 {
		cfg.MaxHotRows = DefaultMaxHotRows
	}
	if cfg.ArchiveBatch <= 0 {
		cfg.ArchiveBatch = DefaultArchiveBatch
	}
	if cfg.MaxPayloadBytes <= 0 {
		cfg.MaxPayloadBytes = DefaultMaxPayloadBytes
	}

	s := &Service{
		db:              cfg.DB,
		archiveDir:      cfg.ArchiveDir,
		maxHotRows:      cfg.MaxHotRows,
		archiveBatch:    cfg.ArchiveBatch,
		maxPayloadBytes: cfg.MaxPayloadBytes,
		sessions:        NewInboundSessionTracker(),
		writeCh:         make(chan model.ToolCallLog, defaultWriteQueueSize),
		flushCh:         make(chan chan struct{}),
		rollCh:          make(chan struct{}, 1),
		stopCh:          make(chan struct{}),
		doneCh:          make(chan struct{}),
		subscribers:     make(map[chan types.DashboardLogStreamEvent]struct{}),
		inflight:        make(map[int64]inflightCall),
	}

	s.refreshArchiveCache()
	s.initNextID()

	s.wg.Add(2)
	go s.writerLoop()
	go s.archiverLoop()

	return s, nil
}

func (s *Service) initNextID() {
	var maxHot int64
	_ = s.db.Model(&model.ToolCallLog{}).Select("COALESCE(MAX(id), 0)").Scan(&maxHot).Error

	var maxArchive int64
	s.archiveMu.RLock()
	for _, af := range s.archiveCache {
		if af.MaxLogID > maxArchive {
			maxArchive = af.MaxLogID
		}
	}
	s.archiveMu.RUnlock()

	if maxArchive > maxHot {
		s.nextID.Store(maxArchive)
	} else {
		s.nextID.Store(maxHot)
	}
}

// Sessions returns the inbound client session tracker.
func (s *Service) Sessions() *InboundSessionTracker {
	return s.sessions
}

// ArchiveDir returns the configured directory for Parquet archive files.
func (s *Service) ArchiveDir() string {
	return s.archiveDir
}

// Shutdown flushes all pending log writes cleanly before server exit.
func (s *Service) Shutdown() {
	if s.stopped.Swap(true) {
		return
	}
	close(s.stopCh)
	s.wg.Wait()
}

// CallHandle tracks an in-progress MCP tool call until Finish is called.
type CallHandle struct {
	svc            *Service
	id             int64
	startedAt      time.Time
	meta           RequestMeta
	callKind       string
	serverName     string
	toolName       string
	canonicalName  string
	transport      string
	headersZstd    []byte
	requestZstd    []byte
	requestPreview string
	requestBytes   int64
	reqTruncated   bool
	finished       atomic.Bool
}

// RecordStart allocates a monotonic ID, records an in-flight call, notifies SSE clients,
// and returns a CallHandle to be finalized when the call completes.
func (s *Service) RecordStart(ctx context.Context, in StartInput) *CallHandle {
	now := time.Now().UTC()
	meta := RequestMetaFromContext(ctx)

	if meta.ClientName == "" && meta.SessionID != "" {
		if name, ver := s.sessions.LookupClientInfo(meta.SessionID); name != "" {
			meta.ClientName = name
			if meta.ClientVersion == "" {
				meta.ClientVersion = ver
			}
		}
	}
	if meta.ClientName == "" {
		if clientVal := ctx.Value("client"); clientVal != nil {
			if c, ok := clientVal.(*model.McpClient); ok && c != nil {
				meta.ClientName = c.Name
			}
		}
	}
	if meta.ClientName == "" {
		meta.ClientName = fallbackClientName(meta)
	}

	callKind := in.CallKind
	if callKind == "" {
		callKind = "tool"
	}

	reqRaw, reqBytes, reqTrunc := SanitizePayload(in.Request, s.maxPayloadBytes)
	reqPreview := extractRequestPreview(reqRaw)
	var headersZstd []byte
	if len(meta.Headers) > 0 {
		if hb, err := json.Marshal(meta.Headers); err == nil {
			headersZstd = CompressZstd(string(hb))
		}
	}

	h := &CallHandle{
		svc:            s,
		startedAt:      now,
		meta:           meta,
		callKind:       callKind,
		serverName:     in.ServerName,
		toolName:       in.ToolName,
		canonicalName:  in.CanonicalName,
		transport:      in.Transport,
		headersZstd:    headersZstd,
		requestZstd:    CompressZstd(reqRaw),
		requestPreview: reqPreview,
		requestBytes:   reqBytes,
		reqTruncated:   reqTrunc,
	}

	s.sessions.RecordCall(meta, true, false)

	summary := types.DashboardToolCallSummary{
		StartedAt:      now,
		Status:         string(model.ToolCallStatusRunning),
		CallKind:       callKind,
		GroupName:      meta.GroupName,
		ServerName:     in.ServerName,
		ToolName:       in.ToolName,
		CanonicalName:  in.CanonicalName,
		Transport:      in.Transport,
		ClientName:     meta.ClientName,
		ClientVersion:  meta.ClientVersion,
		ClientIP:       meta.ClientIP,
		RemoteAddr:     meta.RemoteAddr,
		ForwardedFor:   meta.ForwardedFor,
		UserAgent:      meta.UserAgent,
		Endpoint:       meta.Endpoint,
		SessionID:      meta.SessionID,
		JSONRPCID:      meta.JSONRPCID,
		RequestPreview: reqPreview,
		RequestBytes:   reqBytes,
		Truncated:      reqTrunc,
		Source:         "hot",
	}

	s.inflightMu.Lock()
	id := s.nextID.Add(1)
	h.id = id
	summary.ID = id
	s.inflight[id] = inflightCall{
		summary:    summary,
		headers:    meta.Headers,
		requestRaw: reqRaw,
	}
	s.inflightMu.Unlock()

	s.broadcast(types.DashboardLogStreamEvent{
		Type: "call_started",
		Call: &summary,
	})
	return h
}

// Finish finalizes a tool call, enqueues async DB persistence, and broadcasts the completed summary.
func (h *CallHandle) Finish(in FinishInput) {
	if h == nil || !h.finished.CompareAndSwap(false, true) {
		return
	}
	s := h.svc
	totalDur := time.Since(h.startedAt)
	totalMs := totalDur.Milliseconds()
	upstreamMs := in.UpstreamDuration.Milliseconds()
	if upstreamMs > totalMs {
		upstreamMs = totalMs
	}
	gatewayMs := totalMs - upstreamMs
	if gatewayMs < 0 {
		gatewayMs = 0
	}

	transport := in.Transport
	if transport == "" {
		transport = h.transport
	}
	if transport == "" {
		transport = h.meta.Transport
	}

	respRaw, respBytes, respTrunc := SanitizePayload(in.Response, s.maxPayloadBytes)
	respPreview := extractResponsePreview(respRaw, in.ErrorMessage)
	status := in.Status
	if status == "" {
		status = model.ToolCallStatusSuccess
	}

	if status == model.ToolCallStatusError || status == model.ToolCallStatusDenied {
		s.sessions.RecordCall(h.meta, false, true)
	}

	rec := model.ToolCallLog{
		ID:              h.id,
		StartedAt:       h.startedAt,
		DurationMs:      totalMs,
		GatewayMs:       gatewayMs,
		UpstreamMs:      upstreamMs,
		Status:          status,
		CallKind:        h.callKind,
		GroupName:       h.meta.GroupName,
		ServerName:      h.serverName,
		ToolName:        h.toolName,
		CanonicalName:   h.canonicalName,
		Transport:       transport,
		ClientName:      h.meta.ClientName,
		ClientVersion:   h.meta.ClientVersion,
		ClientIP:        h.meta.ClientIP,
		RemoteAddr:      h.meta.RemoteAddr,
		ForwardedFor:    h.meta.ForwardedFor,
		UserAgent:       h.meta.UserAgent,
		Endpoint:        h.meta.Endpoint,
		SessionID:       h.meta.SessionID,
		JSONRPCID:       h.meta.JSONRPCID,
		ErrorCode:       in.ErrorCode,
		ErrorMessage:    in.ErrorMessage,
		RequestPreview:  h.requestPreview,
		ResponsePreview: respPreview,
		RequestBytes:    h.requestBytes,
		ResponseBytes:   respBytes,
		Truncated:       h.reqTruncated || respTrunc,
		HeadersZstd:     h.headersZstd,
		RequestZstd:     h.requestZstd,
		ResponseZstd:    CompressZstd(respRaw),
	}

	if !s.stopped.Load() {
		select {
		case s.writeCh <- rec:
		default:
			log.Printf("[calllog] write queue full, dropping log id=%d", rec.ID)
		}
	}

	s.inflightMu.Lock()
	delete(s.inflight, h.id)
	s.inflightMu.Unlock()

	summary := summaryFromModel(&rec)
	s.broadcast(types.DashboardLogStreamEvent{
		Type: "call_finished",
		Call: &summary,
	})
}

func (s *Service) writerLoop() {
	defer s.wg.Done()
	defer close(s.doneCh)

	ticker := time.NewTicker(defaultFlushInterval)
	defer ticker.Stop()

	archiveTicker := time.NewTicker(2 * time.Minute)
	defer archiveTicker.Stop()

	batch := make([]model.ToolCallLog, 0, defaultFlushBatchSize)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		if err := s.db.CreateInBatches(batch, defaultFlushBatchSize).Error; err != nil {
			log.Printf("[calllog] failed to persist %d tool call logs: %v", len(batch), err)
		}
		batch = batch[:0]
	}
	drainPending := func() {
		for {
			select {
			case rec := <-s.writeCh:
				batch = append(batch, rec)
				if len(batch) >= defaultFlushBatchSize {
					flush()
				}
			default:
				flush()
				return
			}
		}
	}

	for {
		select {
		case rec := <-s.writeCh:
			batch = append(batch, rec)
			if len(batch) >= defaultFlushBatchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		case ack := <-s.flushCh:
			drainPending()
			close(ack)
		case <-archiveTicker.C:
			flush()
			select {
			case s.rollCh <- struct{}{}:
			default:
			}
		case <-s.stopCh:
			drainPending()
			return
		}
	}
}

func (s *Service) archiverLoop() {
	defer s.wg.Done()
	for {
		select {
		case <-s.rollCh:
			s.autoArchiveIfNeeded()
		case <-s.stopCh:
			return
		}
	}
}

// FlushSync blocks until all currently queued log records have been committed to the DB.
func (s *Service) FlushSync() {
	ack := make(chan struct{})
	select {
	case s.flushCh <- ack:
		<-ack
	case <-s.doneCh:
	}
}

func (s *Service) autoArchiveIfNeeded() {
	var count int64
	if err := s.db.Model(&model.ToolCallLog{}).Count(&count).Error; err != nil {
		return
	}
	if int(count) <= s.maxHotRows {
		return
	}
	if _, err := s.RollArchive(s.archiveBatch); err != nil {
		log.Printf("[calllog] auto-archive failed: %v", err)
	}
}

// Subscribe registers a listener channel for real-time SSE log events.
func (s *Service) Subscribe() (<-chan types.DashboardLogStreamEvent, func()) {
	ch := make(chan types.DashboardLogStreamEvent, 128)
	s.subMu.Lock()
	s.subscribers[ch] = struct{}{}
	s.subMu.Unlock()

	cancel := func() {
		s.subMu.Lock()
		if _, ok := s.subscribers[ch]; ok {
			delete(s.subscribers, ch)
			close(ch)
		}
		s.subMu.Unlock()
	}
	return ch, cancel
}

func (s *Service) broadcast(ev types.DashboardLogStreamEvent) {
	s.subMu.RLock()
	defer s.subMu.RUnlock()
	for ch := range s.subscribers {
		select {
		case ch <- ev:
		default:
			// Slow consumer: drop event rather than blocking proxy traffic.
		}
	}
}

var hotSummaryColumns = []string{
	"id", "started_at", "duration_ms", "gateway_ms", "upstream_ms", "status",
	"call_kind", "group_name", "server_name", "tool_name", "canonical_name", "transport",
	"client_name", "client_version", "client_ip", "remote_addr", "forwarded_for",
	"user_agent", "endpoint", "session_id", "jsonrpc_id",
	"error_code", "error_message", "request_preview", "response_preview", "request_bytes", "response_bytes", "truncated",
}

var likeReplacer = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func containsLikePattern(s string) string {
	return "%" + likeReplacer.Replace(strings.ToLower(s)) + "%"
}

func (s *Service) buildHotQuery(q LogQuery) *gorm.DB {
	tx := s.db.Model(&model.ToolCallLog{})
	if q.ID > 0 {
		tx = tx.Where("id = ?", q.ID)
	}
	if q.Status != "" {
		tx = tx.Where("status = ?", strings.ToUpper(q.Status))
	}
	if q.Server != "" {
		tx = tx.Where(`LOWER(server_name) LIKE ? ESCAPE '\'`, containsLikePattern(q.Server))
	}
	if q.Tool != "" {
		pat := containsLikePattern(q.Tool)
		tx = tx.Where(`(LOWER(tool_name) LIKE ? ESCAPE '\' OR LOWER(canonical_name) LIKE ? ESCAPE '\')`, pat, pat)
	}
	if q.Group != "" {
		tx = tx.Where(`LOWER(group_name) LIKE ? ESCAPE '\'`, containsLikePattern(q.Group))
	}
	if q.Client != "" {
		tx = tx.Where(`LOWER(client_name) LIKE ? ESCAPE '\'`, containsLikePattern(q.Client))
	}
	if q.ClientIP != "" {
		tx = tx.Where(`LOWER(client_ip) LIKE ? ESCAPE '\'`, containsLikePattern(q.ClientIP))
	}
	if q.UserAgent != "" {
		tx = tx.Where(`LOWER(user_agent) LIKE ? ESCAPE '\'`, containsLikePattern(q.UserAgent))
	}
	if q.SessionID != "" {
		tx = tx.Where(`LOWER(session_id) LIKE ? ESCAPE '\'`, containsLikePattern(q.SessionID))
	}
	if q.Query != "" {
		like := containsLikePattern(q.Query)
		if idVal, err := strconv.ParseInt(q.Query, 10, 64); err == nil && idVal > 0 {
			tx = tx.Where(
				`id = ? OR LOWER(tool_name) LIKE ? ESCAPE '\' OR LOWER(server_name) LIKE ? ESCAPE '\' OR LOWER(group_name) LIKE ? ESCAPE '\' OR LOWER(client_name) LIKE ? ESCAPE '\' OR LOWER(client_ip) LIKE ? ESCAPE '\' OR LOWER(user_agent) LIKE ? ESCAPE '\' OR LOWER(error_message) LIKE ? ESCAPE '\'`,
				idVal, like, like, like, like, like, like, like,
			)
		} else {
			tx = tx.Where(
				`LOWER(tool_name) LIKE ? ESCAPE '\' OR LOWER(canonical_name) LIKE ? ESCAPE '\' OR LOWER(server_name) LIKE ? ESCAPE '\' OR LOWER(group_name) LIKE ? ESCAPE '\' OR LOWER(client_name) LIKE ? ESCAPE '\' OR LOWER(client_ip) LIKE ? ESCAPE '\' OR LOWER(user_agent) LIKE ? ESCAPE '\' OR LOWER(session_id) LIKE ? ESCAPE '\' OR LOWER(error_message) LIKE ? ESCAPE '\'`,
				like, like, like, like, like, like, like, like, like,
			)
		}
	}
	return tx
}

// QueryHotLogs returns paginated hot call summaries, skipping large compressed blobs.
func (s *Service) QueryHotLogs(q LogQuery) (*types.DashboardLogListResponse, error) {
	// Flush recently finished calls so UI refreshes immediately after SSE never miss rows.
	s.FlushSync()

	page := q.Page
	if page < 1 {
		page = 1
	}
	pageSize := q.PageSize
	if pageSize <= 0 {
		pageSize = 50
	}
	if pageSize > 500 {
		pageSize = 500
	}

	baseTx := s.buildHotQuery(q)
	var dbTotal int64
	if err := baseTx.Count(&dbTotal).Error; err != nil {
		return nil, err
	}

	orderExpr := "id DESC"
	if strings.EqualFold(q.Sort, "asc") {
		orderExpr = "id ASC"
	}

	var running []types.DashboardToolCallSummary
	if !strings.EqualFold(q.Sort, "asc") {
		s.inflightMu.RLock()
		for _, item := range s.inflight {
			if q.matchesSummary(item.summary) {
				running = append(running, item.summary)
			}
		}
		s.inflightMu.RUnlock()
		sort.Slice(running, func(i, j int) bool { return running[i].ID > running[j].ID })
	}

	total := dbTotal + int64(len(running))
	items := make([]types.DashboardToolCallSummary, 0, pageSize)

	startIdx := (page - 1) * pageSize
	if startIdx < len(running) {
		endIdx := startIdx + pageSize
		if endIdx > len(running) {
			endIdx = len(running)
		}
		items = append(items, running[startIdx:endIdx]...)
	}

	needFromDB := pageSize - len(items)
	if needFromDB > 0 {
		offset := (page-1)*pageSize - len(running)
		if offset < 0 {
			offset = 0
		}
		var rows []model.ToolCallLog
		if err := baseTx.Select(hotSummaryColumns).Order(orderExpr).Limit(needFromDB).Offset(offset).Find(&rows).Error; err != nil {
			return nil, err
		}
		for i := range rows {
			items = append(items, summaryFromModel(&rows[i]))
		}
	}

	totalPages := int((total + int64(pageSize) - 1) / int64(pageSize))
	if totalPages < 1 {
		totalPages = 1
	}
	displayedEnd := int64((page-1)*pageSize + len(items))

	return &types.DashboardLogListResponse{
		Items:      items,
		Total:      total,
		Page:       page,
		PageSize:   pageSize,
		TotalPages: totalPages,
		HasMore:    displayedEnd < total,
		Source:     "hot",
	}, nil
}

// GetLogDetail transparently retrieves a single call's full raw request/response/headers
// from the hot DB first, falling back to L1+L2 ID-indexed lookup in Parquet archives.
func (s *Service) GetLogDetail(id int64) (*types.DashboardToolCallDetail, error) {
	if id <= 0 {
		return nil, fmt.Errorf("invalid log id")
	}

	var rec model.ToolCallLog
	err := s.db.Where("id = ?", id).First(&rec).Error
	if err == nil {
		return detailFromModel(&rec), nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}

	// Check in-flight calls (including request payload and sanitized headers while RUNNING).
	s.inflightMu.RLock()
	if running, ok := s.inflight[id]; ok {
		s.inflightMu.RUnlock()
		var headersCopy map[string]string
		if len(running.headers) > 0 {
			headersCopy = make(map[string]string, len(running.headers))
			for k, v := range running.headers {
				headersCopy[k] = v
			}
		}
		return &types.DashboardToolCallDetail{
			DashboardToolCallSummary: running.summary,
			Headers:                  headersCopy,
			RequestRaw:               running.requestRaw,
		}, nil
	}
	s.inflightMu.RUnlock()

	// A just-finished call may still sit in writeCh for up to 200ms; flush and retry hot DB once.
	s.FlushSync()
	if retryErr := s.db.Where("id = ?", id).First(&rec).Error; retryErr == nil {
		return detailFromModel(&rec), nil
	} else if !errors.Is(retryErr, gorm.ErrRecordNotFound) {
		return nil, retryErr
	}

	// L1 index lookup across Parquet archives (filename/footer min_id..max_id).
	s.archiveMu.RLock()
	candidates := make([]types.DashboardLogArchiveFile, 0, 2)
	for _, af := range s.archiveCache {
		if id >= af.MinLogID && id <= af.MaxLogID {
			candidates = append(candidates, af)
		}
	}
	s.archiveMu.RUnlock()

	for _, af := range candidates {
		path := filepath.Join(s.archiveDir, af.FileName)
		detail, ferr := FindRowByIDInParquet(path, id)
		if ferr == nil && detail != nil {
			return detail, nil
		}
	}
	return nil, os.ErrNotExist
}

// ClearHotLogs deletes all rows in the hot tool_call_logs table (preserving Parquet archives).
func (s *Service) ClearHotLogs() (int64, error) {
	s.FlushSync()
	res := s.db.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&model.ToolCallLog{})
	if res.Error != nil {
		return 0, res.Error
	}
	s.broadcast(types.DashboardLogStreamEvent{Type: "logs_cleared"})
	return res.RowsAffected, nil
}

// ExportHotLogsParquet streams matching hot logs in batches as a Zstd-compressed Parquet file.
func (s *Service) ExportHotLogsParquet(dst io.Writer, q LogQuery) error {
	return StreamParquetBatches(dst, func(writeBatch func([]model.ToolCallLog) error) error {
		var batch []model.ToolCallLog
		return s.buildHotQuery(q).Order("id ASC").FindInBatches(&batch, 500, func(_ *gorm.DB, _ int) error {
			return writeBatch(batch)
		}).Error
	})
}

// ExportHotLogsJSONL streams matching hot logs as newline-delimited JSON (JSONL).
func (s *Service) ExportHotLogsJSONL(dst io.Writer, q LogQuery) error {
	s.FlushSync()
	bw := bufio.NewWriterSize(dst, 64*1024)
	order := "id DESC"
	if strings.EqualFold(q.Sort, "asc") {
		order = "id ASC"
	}

	var batch []model.ToolCallLog
	err := s.buildHotQuery(q).Order(order).FindInBatches(&batch, 250, func(_ *gorm.DB, _ int) error {
		for i := range batch {
			line, merr := json.Marshal(detailFromModel(&batch[i]))
			if merr != nil {
				return merr
			}
			if _, werr := bw.Write(line); werr != nil {
				return werr
			}
			if werr := bw.WriteByte('\n'); werr != nil {
				return werr
			}
		}
		return nil
	}).Error
	if err != nil {
		return err
	}
	return bw.Flush()
}

// ExportArchiveJSONL streams matching rows from a Parquet archive as JSONL.
func (s *Service) ExportArchiveJSONL(dst io.Writer, fileName string, q LogQuery) error {
	path, err := s.ResolveArchivePath(fileName)
	if err != nil {
		return err
	}
	return ExportParquetArchiveJSONL(dst, path, q)
}

func (s *Service) archiveCutoffID() int64 {
	s.inflightMu.RLock()
	defer s.inflightMu.RUnlock()
	cutoff := s.nextID.Load() + 1
	for id := range s.inflight {
		if id < cutoff {
			cutoff = id
		}
	}
	return cutoff
}

// RollArchive packs up to limit oldest contiguous completed hot rows (or all completed hot rows
// below any in-flight call ID when limit <= 0) into an immutable Zstd-compressed Parquet file
// and deletes those rows from the hot table.
func (s *Service) RollArchive(limit int) (*types.DashboardLogArchiveFile, error) {
	s.rollingMu.Lock()
	defer s.rollingMu.Unlock()

	cutoffID := s.archiveCutoffID()
	s.FlushSync()

	tx := s.db.Model(&model.ToolCallLog{}).Where("id < ?", cutoffID).Order("id ASC")
	if limit > 0 {
		tx = tx.Limit(limit)
	}
	var rows []model.ToolCallLog
	if err := tx.Find(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("no hot logs available to archive")
	}

	info, err := WriteParquetArchive(s.archiveDir, rows)
	if err != nil {
		return nil, err
	}

	minID := rows[0].ID
	maxID := rows[len(rows)-1].ID
	if err := s.db.Where("id >= ? AND id <= ?", minID, maxID).Delete(&model.ToolCallLog{}).Error; err != nil {
		return info, fmt.Errorf("archive written (%s) but failed to prune hot rows: %w", info.FileName, err)
	}

	s.refreshArchiveCache()
	s.broadcast(types.DashboardLogStreamEvent{Type: "archive_rolled"})
	log.Printf("[calllog] rolled parquet archive %s (%d rows, %d bytes)", info.FileName, info.RowCount, info.FileSizeBytes)
	return info, nil
}

// ListArchives refreshes and returns metadata for all Parquet archive files on disk.
func (s *Service) ListArchives() (*types.DashboardLogArchivesResponse, error) {
	s.refreshArchiveCache()

	var hotCount int64
	if err := s.db.Model(&model.ToolCallLog{}).Count(&hotCount).Error; err != nil {
		return nil, err
	}

	s.archiveMu.RLock()
	archives := make([]types.DashboardLogArchiveFile, len(s.archiveCache))
	copy(archives, s.archiveCache)
	s.archiveMu.RUnlock()

	var totalRows, totalSize int64
	for _, a := range archives {
		totalRows += a.RowCount
		totalSize += a.FileSizeBytes
	}

	return &types.DashboardLogArchivesResponse{
		ArchiveDir:     s.archiveDir,
		HotRowCount:    hotCount,
		MaxHotRows:     s.maxHotRows,
		TotalArchives:  len(archives),
		TotalArchived:  totalRows,
		TotalSizeBytes: totalSize,
		Archives:       archives,
	}, nil
}

// QueryArchiveRows paginates rows inside a specific Parquet archive file.
func (s *Service) QueryArchiveRows(fileName string, q LogQuery) (*types.DashboardLogListResponse, error) {
	path, err := s.ResolveArchivePath(fileName)
	if err != nil {
		return nil, err
	}
	return QueryParquetArchiveRows(path, q)
}

// ResolveArchivePath validates fileName and returns its absolute path if it exists.
func (s *Service) ResolveArchivePath(fileName string) (string, error) {
	if err := ValidateArchiveFileName(fileName); err != nil {
		return "", err
	}
	path := filepath.Join(s.archiveDir, fileName)
	if _, err := os.Stat(path); err != nil {
		return "", err
	}
	return path, nil
}

// DeleteArchive removes an archive file from disk and refreshes the in-memory L1 cache.
func (s *Service) DeleteArchive(fileName string) error {
	path, err := s.ResolveArchivePath(fileName)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	s.refreshArchiveCache()
	return nil
}

func (s *Service) refreshArchiveCache() {
	entries, err := os.ReadDir(s.archiveDir)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("[calllog] failed reading archive dir %s: %v", s.archiveDir, err)
		}
		s.archiveMu.Lock()
		s.archiveCache = []types.DashboardLogArchiveFile{}
		s.archiveMu.Unlock()
		return
	}

	s.archiveMu.RLock()
	prev := make(map[string]types.DashboardLogArchiveFile, len(s.archiveCache))
	for _, af := range s.archiveCache {
		prev[af.FileName] = af
	}
	s.archiveMu.RUnlock()

	list := make([]types.DashboardLogArchiveFile, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".parquet") {
			continue
		}
		if fi, ierr := e.Info(); ierr == nil {
			if cached, ok := prev[e.Name()]; ok && cached.FileSizeBytes == fi.Size() && cached.CreatedAt.Equal(fi.ModTime().UTC()) {
				list = append(list, cached)
				continue
			}
		}
		info, err := InspectParquetArchive(filepath.Join(s.archiveDir, e.Name()))
		if err != nil {
			log.Printf("[calllog] skipping unreadable parquet archive %s: %v", e.Name(), err)
			continue
		}
		list = append(list, *info)
	}
	// Sort newest archives first by MaxLogID descending.
	sort.Slice(list, func(i, j int) bool {
		if list[i].MaxLogID != list[j].MaxLogID {
			return list[i].MaxLogID > list[j].MaxLogID
		}
		return list[i].FileName > list[j].FileName
	})

	s.archiveMu.Lock()
	s.archiveCache = list
	s.archiveMu.Unlock()
}

func summaryFromModel(m *model.ToolCallLog) types.DashboardToolCallSummary {
	return types.DashboardToolCallSummary{
		ID:              m.ID,
		StartedAt:       m.StartedAt.UTC(),
		DurationMs:      m.DurationMs,
		GatewayMs:       m.GatewayMs,
		UpstreamMs:      m.UpstreamMs,
		Status:          string(m.Status),
		CallKind:        m.CallKind,
		GroupName:       m.GroupName,
		ServerName:      m.ServerName,
		ToolName:        m.ToolName,
		CanonicalName:   m.CanonicalName,
		Transport:       m.Transport,
		ClientName:      m.ClientName,
		ClientVersion:   m.ClientVersion,
		ClientIP:        m.ClientIP,
		RemoteAddr:      m.RemoteAddr,
		ForwardedFor:    m.ForwardedFor,
		UserAgent:       m.UserAgent,
		Endpoint:        m.Endpoint,
		SessionID:       m.SessionID,
		JSONRPCID:       m.JSONRPCID,
		ErrorCode:       m.ErrorCode,
		ErrorMessage:    m.ErrorMessage,
		RequestPreview:  m.RequestPreview,
		ResponsePreview: m.ResponsePreview,
		RequestBytes:    m.RequestBytes,
		ResponseBytes:   m.ResponseBytes,
		Truncated:       m.Truncated,
		Source:          "hot",
	}
}

func detailFromModel(m *model.ToolCallLog) *types.DashboardToolCallDetail {
	var headers map[string]string
	if len(m.HeadersZstd) > 0 {
		_ = json.Unmarshal([]byte(DecompressZstd(m.HeadersZstd)), &headers)
	}
	reqRaw := DecompressZstd(m.RequestZstd)
	respRaw := DecompressZstd(m.ResponseZstd)
	summary := summaryFromModel(m)
	if summary.RequestPreview == "" && reqRaw != "" {
		summary.RequestPreview = extractRequestPreview(reqRaw)
	}
	if summary.ResponsePreview == "" && (respRaw != "" || m.ErrorMessage != "") {
		summary.ResponsePreview = extractResponsePreview(respRaw, m.ErrorMessage)
	}
	return &types.DashboardToolCallDetail{
		DashboardToolCallSummary: summary,
		Headers:                  headers,
		RequestRaw:               reqRaw,
		ResponseRaw:              respRaw,
	}
}

const maxPreviewRunes = 400

func compactPreviewText(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	// Preserve meaningful spacing while collapsing runs of whitespace/newlines into single spaces for table cells.
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "..."
}

func extractRequestPreview(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return compactPreviewText(raw, maxPreviewRunes)
	}

	var args any
	if params, ok := parsed["params"].(map[string]any); ok {
		if a, exists := params["arguments"]; exists {
			args = a
		}
	}
	if args == nil {
		if a, exists := parsed["arguments"]; exists {
			args = a
		}
	}
	if argsMap, ok := args.(map[string]any); ok {
		if len(argsMap) == 0 {
			return "{}"
		}
		keys := make([]string, 0, len(argsMap))
		for k := range argsMap {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			v := argsMap[k]
			switch val := v.(type) {
			case string:
				parts = append(parts, fmt.Sprintf("%s=%s", k, compactPreviewText(val, 140)))
			default:
				if b, err := json.Marshal(val); err == nil {
					parts = append(parts, fmt.Sprintf("%s=%s", k, compactPreviewText(string(b), 140)))
				}
			}
		}
		return compactPreviewText(strings.Join(parts, ", "), maxPreviewRunes)
	}
	if args != nil {
		if b, err := json.Marshal(args); err == nil {
			return compactPreviewText(string(b), maxPreviewRunes)
		}
	}
	return compactPreviewText(raw, maxPreviewRunes)
}

func extractResponsePreview(raw, errMsg string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return compactPreviewText(errMsg, maxPreviewRunes)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return compactPreviewText(raw, maxPreviewRunes)
	}
	if content, ok := parsed["content"].([]any); ok && len(content) > 0 {
		parts := make([]string, 0, len(content))
		for _, item := range content {
			m, ok := item.(map[string]any)
			if !ok {
				if b, err := json.Marshal(item); err == nil {
					parts = append(parts, string(b))
				}
				continue
			}
			typ, _ := m["type"].(string)
			switch typ {
			case "text":
				if txt, ok := m["text"].(string); ok && txt != "" {
					parts = append(parts, txt)
				}
			case "image", "audio":
				mime, _ := m["mimeType"].(string)
				data, _ := m["data"].(string)
				approxBytes := (len(data) * 3) / 4
				if mime != "" {
					parts = append(parts, fmt.Sprintf("[%s · %s · %d B]", typ, mime, approxBytes))
				} else {
					parts = append(parts, fmt.Sprintf("[%s · %d B]", typ, approxBytes))
				}
			case "resource":
				if res, ok := m["resource"].(map[string]any); ok {
					uri, _ := res["uri"].(string)
					if txt, ok := res["text"].(string); ok && txt != "" {
						parts = append(parts, txt)
					} else if uri != "" {
						parts = append(parts, fmt.Sprintf("[resource · %s]", uri))
					}
				}
			default:
				if txt, ok := m["text"].(string); ok && txt != "" {
					parts = append(parts, txt)
				} else if b, err := json.Marshal(m); err == nil {
					parts = append(parts, string(b))
				}
			}
		}
		if len(parts) > 0 {
			return compactPreviewText(strings.Join(parts, " | "), maxPreviewRunes)
		}
	}
	if sc, ok := parsed["structuredContent"]; ok && sc != nil {
		if b, err := json.Marshal(sc); err == nil {
			return compactPreviewText(string(b), maxPreviewRunes)
		}
	}
	return compactPreviewText(raw, maxPreviewRunes)
}
