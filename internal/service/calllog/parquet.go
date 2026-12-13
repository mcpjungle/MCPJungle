package calllog

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mcpjungle/mcpjungle/internal/model"
	"github.com/mcpjungle/mcpjungle/pkg/types"
	"github.com/parquet-go/parquet-go"
)

const archiveRowGroupSize = 2000

// ArchiveCallRow is the full Parquet schema for archived & exported tool calls.
// ID is column 0 and strictly ascending, enabling RowGroup-level min/max skipping.
type ArchiveCallRow struct {
	ID              int64  `parquet:"id"`
	StartedAtMs     int64  `parquet:"started_at_ms,timestamp(millisecond)"`
	DurationMs      int64  `parquet:"duration_ms"`
	GatewayMs       int64  `parquet:"gateway_ms"`
	UpstreamMs      int64  `parquet:"upstream_ms"`
	Status          string `parquet:"status,dict"`
	CallKind        string `parquet:"call_kind,dict"`
	GroupName       string `parquet:"group_name,dict,optional"`
	ServerName      string `parquet:"server_name,dict"`
	ToolName        string `parquet:"tool_name,dict"`
	CanonicalName   string `parquet:"canonical_name,optional"`
	Transport       string `parquet:"transport,dict,optional"`
	ClientName      string `parquet:"client_name,dict"`
	ClientVersion   string `parquet:"client_version,dict,optional"`
	ClientIP        string `parquet:"client_ip,dict,optional"`
	RemoteAddr      string `parquet:"remote_addr,optional"`
	ForwardedFor    string `parquet:"forwarded_for,optional"`
	UserAgent       string `parquet:"user_agent,dict,optional"`
	Endpoint        string `parquet:"endpoint,dict,optional"`
	SessionID       string `parquet:"session_id,optional"`
	JSONRPCID       string `parquet:"jsonrpc_id,optional"`
	ErrorCode       string `parquet:"error_code,dict,optional"`
	ErrorMessage    string `parquet:"error_message,optional"`
	RequestPreview  string `parquet:"request_preview,optional"`
	ResponsePreview string `parquet:"response_preview,optional"`
	RequestBytes    int64  `parquet:"request_bytes"`
	ResponseBytes   int64  `parquet:"response_bytes"`
	Truncated       bool   `parquet:"truncated"`

	// Large fields: skipped during list/pagination via ArchiveSummaryRow projection.
	HeadersJSON string `parquet:"headers_json,optional"`
	RequestRaw  string `parquet:"request_raw,optional"`
	ResponseRaw string `parquet:"response_raw,optional"`
}

// ArchiveSummaryRow projects only summary columns when paginating inside a Parquet archive,
// avoiding decompression of HeadersJSON, RequestRaw, and ResponseRaw.
type ArchiveSummaryRow struct {
	ID              int64  `parquet:"id"`
	StartedAtMs     int64  `parquet:"started_at_ms,timestamp(millisecond)"`
	DurationMs      int64  `parquet:"duration_ms"`
	GatewayMs       int64  `parquet:"gateway_ms"`
	UpstreamMs      int64  `parquet:"upstream_ms"`
	Status          string `parquet:"status,dict"`
	CallKind        string `parquet:"call_kind,dict"`
	GroupName       string `parquet:"group_name,dict,optional"`
	ServerName      string `parquet:"server_name,dict"`
	ToolName        string `parquet:"tool_name,dict"`
	CanonicalName   string `parquet:"canonical_name,optional"`
	Transport       string `parquet:"transport,dict,optional"`
	ClientName      string `parquet:"client_name,dict"`
	ClientVersion   string `parquet:"client_version,dict,optional"`
	ClientIP        string `parquet:"client_ip,dict,optional"`
	RemoteAddr      string `parquet:"remote_addr,optional"`
	ForwardedFor    string `parquet:"forwarded_for,optional"`
	UserAgent       string `parquet:"user_agent,dict,optional"`
	Endpoint        string `parquet:"endpoint,dict,optional"`
	SessionID       string `parquet:"session_id,optional"`
	JSONRPCID       string `parquet:"jsonrpc_id,optional"`
	ErrorCode       string `parquet:"error_code,dict,optional"`
	ErrorMessage    string `parquet:"error_message,optional"`
	RequestPreview  string `parquet:"request_preview,optional"`
	ResponsePreview string `parquet:"response_preview,optional"`
	RequestBytes    int64  `parquet:"request_bytes"`
	ResponseBytes   int64  `parquet:"response_bytes"`
	Truncated       bool   `parquet:"truncated"`
}

type idOnlyRow struct {
	ID int64 `parquet:"id"`
}

var archiveFilenameRegex = regexp.MustCompile(`^calls_(\d{8})_(\d+)_(\d+)(?:_\d+)?\.parquet$`)

// ValidateArchiveFileName ensures the requested filename is a safe base name without path traversal.
func ValidateArchiveFileName(name string) error {
	if name == "" || filepath.Base(name) != name || strings.Contains(name, "..") || !strings.HasSuffix(name, ".parquet") {
		return fmt.Errorf("invalid archive filename %q", name)
	}
	return nil
}

func archiveRowFromModel(m *model.ToolCallLog) ArchiveCallRow {
	return ArchiveCallRow{
		ID:              m.ID,
		StartedAtMs:     m.StartedAt.UTC().UnixMilli(),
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
		HeadersJSON:     DecompressZstd(m.HeadersZstd),
		RequestRaw:      DecompressZstd(m.RequestZstd),
		ResponseRaw:     DecompressZstd(m.ResponseZstd),
	}
}

func summaryFromArchiveSummary(r ArchiveSummaryRow, fileName string) types.DashboardToolCallSummary {
	return types.DashboardToolCallSummary{
		ID:              r.ID,
		StartedAt:       time.UnixMilli(r.StartedAtMs).UTC(),
		DurationMs:      r.DurationMs,
		GatewayMs:       r.GatewayMs,
		UpstreamMs:      r.UpstreamMs,
		Status:          r.Status,
		CallKind:        r.CallKind,
		GroupName:       r.GroupName,
		ServerName:      r.ServerName,
		ToolName:        r.ToolName,
		CanonicalName:   r.CanonicalName,
		Transport:       r.Transport,
		ClientName:      r.ClientName,
		ClientVersion:   r.ClientVersion,
		ClientIP:        r.ClientIP,
		RemoteAddr:      r.RemoteAddr,
		ForwardedFor:    r.ForwardedFor,
		UserAgent:       r.UserAgent,
		Endpoint:        r.Endpoint,
		SessionID:       r.SessionID,
		JSONRPCID:       r.JSONRPCID,
		ErrorCode:       r.ErrorCode,
		ErrorMessage:    r.ErrorMessage,
		RequestPreview:  r.RequestPreview,
		ResponsePreview: r.ResponsePreview,
		RequestBytes:    r.RequestBytes,
		ResponseBytes:   r.ResponseBytes,
		Truncated:       r.Truncated,
		Source:          "archive",
		ArchiveFile:     fileName,
	}
}

func detailFromArchiveRow(r ArchiveCallRow, fileName string) *types.DashboardToolCallDetail {
	var headers map[string]string
	if r.HeadersJSON != "" {
		_ = json.Unmarshal([]byte(r.HeadersJSON), &headers)
	}
	reqPreview := r.RequestPreview
	if reqPreview == "" && r.RequestRaw != "" {
		reqPreview = extractRequestPreview(r.RequestRaw)
	}
	respPreview := r.ResponsePreview
	if respPreview == "" && (r.ResponseRaw != "" || r.ErrorMessage != "") {
		respPreview = extractResponsePreview(r.ResponseRaw, r.ErrorMessage)
	}
	return &types.DashboardToolCallDetail{
		DashboardToolCallSummary: types.DashboardToolCallSummary{
			ID:              r.ID,
			StartedAt:       time.UnixMilli(r.StartedAtMs).UTC(),
			DurationMs:      r.DurationMs,
			GatewayMs:       r.GatewayMs,
			UpstreamMs:      r.UpstreamMs,
			Status:          r.Status,
			CallKind:        r.CallKind,
			GroupName:       r.GroupName,
			ServerName:      r.ServerName,
			ToolName:        r.ToolName,
			CanonicalName:   r.CanonicalName,
			Transport:       r.Transport,
			ClientName:      r.ClientName,
			ClientVersion:   r.ClientVersion,
			ClientIP:        r.ClientIP,
			RemoteAddr:      r.RemoteAddr,
			ForwardedFor:    r.ForwardedFor,
			UserAgent:       r.UserAgent,
			Endpoint:        r.Endpoint,
			SessionID:       r.SessionID,
			JSONRPCID:       r.JSONRPCID,
			ErrorCode:       r.ErrorCode,
			ErrorMessage:    r.ErrorMessage,
			RequestPreview:  reqPreview,
			ResponsePreview: respPreview,
			RequestBytes:    r.RequestBytes,
			ResponseBytes:   r.ResponseBytes,
			Truncated:       r.Truncated,
			Source:          "archive",
			ArchiveFile:     fileName,
		},
		Headers:     headers,
		RequestRaw:  r.RequestRaw,
		ResponseRaw: r.ResponseRaw,
	}
}

// WriteParquetArchive atomically writes rows (must be sorted by ID ASC) into a Zstd-compressed Parquet file.
func WriteParquetArchive(dir string, rows []model.ToolCallLog) (*types.DashboardLogArchiveFile, error) {
	if len(rows) == 0 {
		return nil, fmt.Errorf("no rows to archive")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create archive directory: %w", err)
	}

	minID := rows[0].ID
	maxID := rows[len(rows)-1].ID
	minTime := rows[0].StartedAt.UTC()
	maxTime := rows[0].StartedAt.UTC()
	var rawTotal int64

	dateTag := rows[len(rows)-1].StartedAt.UTC().Format("20060102")
	fileName := fmt.Sprintf("calls_%s_%08d_%08d.parquet", dateTag, minID, maxID)
	finalPath := filepath.Join(dir, fileName)
	if _, err := os.Stat(finalPath); err == nil {
		// Disambiguate if an identical range file already exists.
		fileName = fmt.Sprintf("calls_%s_%08d_%08d_%d.parquet", dateTag, minID, maxID, time.Now().Unix())
		finalPath = filepath.Join(dir, fileName)
	}
	tmpPath := finalPath + ".tmp"

	f, err := os.Create(tmpPath)
	if err != nil {
		return nil, fmt.Errorf("failed to create temp archive file: %w", err)
	}

	pw := parquet.NewGenericWriter[ArchiveCallRow](
		f,
		parquet.Compression(&parquet.Zstd),
		parquet.MaxRowsPerRowGroup(archiveRowGroupSize),
	)

	batch := make([]ArchiveCallRow, 0, 512)
	for i := range rows {
		if rows[i].StartedAt.Before(minTime) {
			minTime = rows[i].StartedAt.UTC()
		}
		if rows[i].StartedAt.After(maxTime) {
			maxTime = rows[i].StartedAt.UTC()
		}
		ar := archiveRowFromModel(&rows[i])
		rawTotal += int64(len(ar.RequestRaw) + len(ar.ResponseRaw) + len(ar.HeadersJSON) + len(ar.ToolName) + len(ar.ServerName) + 128)
		batch = append(batch, ar)
		if len(batch) >= 512 {
			if _, err := pw.Write(batch); err != nil {
				_ = pw.Close()
				_ = f.Close()
				_ = os.Remove(tmpPath)
				return nil, fmt.Errorf("failed writing parquet batch: %w", err)
			}
			batch = batch[:0]
		}
	}
	if len(batch) > 0 {
		if _, err := pw.Write(batch); err != nil {
			_ = pw.Close()
			_ = f.Close()
			_ = os.Remove(tmpPath)
			return nil, fmt.Errorf("failed writing final parquet batch: %w", err)
		}
	}

	pw.SetKeyValueMetadata("mcpjungle.min_id", strconv.FormatInt(minID, 10))
	pw.SetKeyValueMetadata("mcpjungle.max_id", strconv.FormatInt(maxID, 10))
	pw.SetKeyValueMetadata("mcpjungle.min_started_at_ms", strconv.FormatInt(minTime.UnixMilli(), 10))
	pw.SetKeyValueMetadata("mcpjungle.max_started_at_ms", strconv.FormatInt(maxTime.UnixMilli(), 10))
	pw.SetKeyValueMetadata("mcpjungle.raw_bytes_total", strconv.FormatInt(rawTotal, 10))

	if err := pw.Close(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("failed closing parquet writer: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("failed closing temp archive file: %w", err)
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("failed finalizing archive file: %w", err)
	}

	return InspectParquetArchive(finalPath)
}

// InspectParquetArchive reads only the Parquet footer metadata to build an in-memory L1 index entry.
func InspectParquetArchive(path string) (*types.DashboardLogArchiveFile, error) {
	stat, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	pf, err := parquet.OpenFile(f, stat.Size())
	if err != nil {
		return nil, fmt.Errorf("failed opening parquet footer for %s: %w", filepath.Base(path), err)
	}

	fileName := filepath.Base(path)
	info := &types.DashboardLogArchiveFile{
		FileName:      fileName,
		RowCount:      pf.NumRows(),
		RowGroupCount: len(pf.RowGroups()),
		FileSizeBytes: stat.Size(),
		Compression:   "zstd",
		CreatedAt:     stat.ModTime().UTC(),
	}

	if v, ok := pf.Lookup("mcpjungle.min_id"); ok {
		info.MinLogID, _ = strconv.ParseInt(v, 10, 64)
	}
	if v, ok := pf.Lookup("mcpjungle.max_id"); ok {
		info.MaxLogID, _ = strconv.ParseInt(v, 10, 64)
	}
	if v, ok := pf.Lookup("mcpjungle.min_started_at_ms"); ok {
		if ms, err := strconv.ParseInt(v, 10, 64); err == nil {
			info.MinStartedAt = time.UnixMilli(ms).UTC()
		}
	}
	if v, ok := pf.Lookup("mcpjungle.max_started_at_ms"); ok {
		if ms, err := strconv.ParseInt(v, 10, 64); err == nil {
			info.MaxStartedAt = time.UnixMilli(ms).UTC()
		}
	}
	if v, ok := pf.Lookup("mcpjungle.raw_bytes_total"); ok {
		info.RawBytesTotal, _ = strconv.ParseInt(v, 10, 64)
	}

	// Fallback to filename pattern & row-group statistics if KV metadata is absent.
	if info.MinLogID == 0 && info.MaxLogID == 0 {
		if m := archiveFilenameRegex.FindStringSubmatch(fileName); len(m) == 4 {
			info.MinLogID, _ = strconv.ParseInt(m[2], 10, 64)
			info.MaxLogID, _ = strconv.ParseInt(m[3], 10, 64)
		}
	}
	if info.MinLogID == 0 && info.MaxLogID == 0 {
		if rgMin, rgMax, ok := fileInt64ColumnBounds(pf, 0); ok {
			info.MinLogID = rgMin
			info.MaxLogID = rgMax
		}
	}
	if info.MinStartedAt.IsZero() {
		if rgMin, rgMax, ok := fileInt64ColumnBounds(pf, 1); ok {
			info.MinStartedAt = time.UnixMilli(rgMin).UTC()
			info.MaxStartedAt = time.UnixMilli(rgMax).UTC()
		}
	}
	return info, nil
}

func rowGroupInt64Bounds(pf *parquet.File, rgIdx int, colIdx int) (int64, int64, bool) {
	meta := pf.Metadata()
	if meta == nil || rgIdx < 0 || rgIdx >= len(meta.RowGroups) {
		return 0, 0, false
	}
	cols := meta.RowGroups[rgIdx].Columns
	if colIdx < 0 || colIdx >= len(cols) {
		return 0, 0, false
	}
	stats := cols[colIdx].MetaData.Statistics
	minBytes := stats.MinValue
	if len(minBytes) == 0 {
		minBytes = stats.Min
	}
	maxBytes := stats.MaxValue
	if len(maxBytes) == 0 {
		maxBytes = stats.Max
	}
	if len(minBytes) != 8 || len(maxBytes) != 8 {
		return 0, 0, false
	}
	minVal := int64(binary.LittleEndian.Uint64(minBytes))
	maxVal := int64(binary.LittleEndian.Uint64(maxBytes))
	return minVal, maxVal, true
}

func fileInt64ColumnBounds(pf *parquet.File, colIdx int) (int64, int64, bool) {
	n := len(pf.RowGroups())
	if n == 0 {
		return 0, 0, false
	}
	var overallMin, overallMax int64
	found := false
	for i := 0; i < n; i++ {
		lo, hi, ok := rowGroupInt64Bounds(pf, i, colIdx)
		if !ok {
			continue
		}
		if !found {
			overallMin, overallMax, found = lo, hi, true
		} else {
			if lo < overallMin {
				overallMin = lo
			}
			if hi > overallMax {
				overallMax = hi
			}
		}
	}
	return overallMin, overallMax, found
}

// FindRowByIDInParquet performs an L2 RowGroup min/max indexed lookup for a single log ID.
func FindRowByIDInParquet(path string, targetID int64) (*types.DashboardToolCallDetail, error) {
	stat, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	pf, err := parquet.OpenFile(f, stat.Size())
	if err != nil {
		return nil, err
	}
	rgs := pf.RowGroups()
	fileName := filepath.Base(path)

	for rgIdx, rg := range rgs {
		if lo, hi, ok := rowGroupInt64Bounds(pf, rgIdx, 0); ok {
			if targetID < lo || targetID > hi {
				continue
			}
		}

		// Scan only the 8-byte ID column in this RowGroup to locate the exact row offset.
		idReader := parquet.NewGenericRowGroupReader[idOnlyRow](rg)
		idBuf := make([]idOnlyRow, 256)
		var localIdx int64
		foundOffset := int64(-1)
		for {
			n, rerr := idReader.Read(idBuf)
			for i := 0; i < n; i++ {
				if idBuf[i].ID == targetID {
					foundOffset = localIdx + int64(i)
					break
				}
			}
			localIdx += int64(n)
			if foundOffset >= 0 || errors.Is(rerr, io.EOF) {
				break
			}
			if rerr != nil {
				_ = idReader.Close()
				return nil, rerr
			}
		}
		_ = idReader.Close()

		if foundOffset >= 0 {
			fullReader := parquet.NewGenericRowGroupReader[ArchiveCallRow](rg)
			defer fullReader.Close()
			if err := fullReader.SeekToRow(foundOffset); err != nil {
				return nil, err
			}
			var one [1]ArchiveCallRow
			n, rerr := fullReader.Read(one[:])
			if n == 1 && (rerr == nil || errors.Is(rerr, io.EOF)) {
				return detailFromArchiveRow(one[0], fileName), nil
			}
			if rerr != nil && !errors.Is(rerr, io.EOF) {
				return nil, rerr
			}
		}
	}
	return nil, os.ErrNotExist
}

// QueryParquetArchiveRows paginates inside a single Parquet archive using column projection
// (skipping raw request/response/header blobs). When no search filters are active, it seeks
// directly to the target RowGroup(s) by row count without scanning earlier RowGroups.
func QueryParquetArchiveRows(path string, q LogQuery) (*types.DashboardLogListResponse, error) {
	stat, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	pf, err := parquet.OpenFile(f, stat.Size())
	if err != nil {
		return nil, err
	}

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
	sortAsc := strings.EqualFold(q.Sort, "asc")
	fileName := filepath.Base(path)
	rgs := pf.RowGroups()
	totalRows := pf.NumRows()

	// Fast path: no filters -> direct row-offset seek across RowGroups.
	if !q.hasFilters() {
		totalPages := int((totalRows + int64(pageSize) - 1) / int64(pageSize))
		if totalPages < 1 {
			totalPages = 1
		}
		startRank := int64(page-1) * int64(pageSize)
		if startRank >= totalRows {
			return &types.DashboardLogListResponse{
				Items:       []types.DashboardToolCallSummary{},
				Total:       totalRows,
				Page:        page,
				PageSize:    pageSize,
				TotalPages:  totalPages,
				HasMore:     false,
				Source:      "archive",
				ArchiveFile: fileName,
			}, nil
		}
		endRank := startRank + int64(pageSize)
		if endRank > totalRows {
			endRank = totalRows
		}

		// Convert display rank [startRank, endRank) into ascending file row range [fileStart, fileEnd).
		var fileStart, fileEnd int64
		if sortAsc {
			fileStart, fileEnd = startRank, endRank
		} else {
			fileStart = totalRows - endRank
			fileEnd = totalRows - startRank
		}

		items, err := readSummaryRange(rgs, fileStart, fileEnd, fileName)
		if err != nil {
			return nil, err
		}
		if !sortAsc {
			// Reverse to descending order (newest/highest ID first).
			for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
				items[i], items[j] = items[j], items[i]
			}
		}
		return &types.DashboardLogListResponse{
			Items:       items,
			Total:       totalRows,
			Page:        page,
			PageSize:    pageSize,
			TotalPages:  totalPages,
			HasMore:     endRank < totalRows,
			Source:      "archive",
			ArchiveFile: fileName,
		}, nil
	}

	// Filtered path: scan summary columns only (still skips all large payload columns)
	// and apply L2 RowGroup ID pruning when filtering by exact ID.
	matched := make([]types.DashboardToolCallSummary, 0, pageSize)
	buf := make([]ArchiveSummaryRow, 256)
	for rgIdx, rg := range rgs {
		if q.ID > 0 {
			if lo, hi, ok := rowGroupInt64Bounds(pf, rgIdx, 0); ok {
				if q.ID < lo || q.ID > hi {
					continue
				}
			}
		}
		reader := parquet.NewGenericRowGroupReader[ArchiveSummaryRow](rg)
		for {
			n, rerr := reader.Read(buf)
			for i := 0; i < n; i++ {
				s := summaryFromArchiveSummary(buf[i], fileName)
				if q.matchesSummary(s) {
					matched = append(matched, s)
				}
			}
			if errors.Is(rerr, io.EOF) {
				break
			}
			if rerr != nil {
				_ = reader.Close()
				return nil, rerr
			}
		}
		_ = reader.Close()
	}

	if !sortAsc {
		sort.Slice(matched, func(i, j int) bool { return matched[i].ID > matched[j].ID })
	}

	totalMatched := int64(len(matched))
	totalPages := int((totalMatched + int64(pageSize) - 1) / int64(pageSize))
	if totalPages < 1 {
		totalPages = 1
	}
	start := (page - 1) * pageSize
	if start >= len(matched) {
		return &types.DashboardLogListResponse{
			Items:       []types.DashboardToolCallSummary{},
			Total:       totalMatched,
			Page:        page,
			PageSize:    pageSize,
			TotalPages:  totalPages,
			HasMore:     false,
			Source:      "archive",
			ArchiveFile: fileName,
		}, nil
	}
	end := start + pageSize
	if end > len(matched) {
		end = len(matched)
	}
	return &types.DashboardLogListResponse{
		Items:       matched[start:end],
		Total:       totalMatched,
		Page:        page,
		PageSize:    pageSize,
		TotalPages:  totalPages,
		HasMore:     end < len(matched),
		Source:      "archive",
		ArchiveFile: fileName,
	}, nil
}

func readSummaryRange(rgs []parquet.RowGroup, fileStart, fileEnd int64, fileName string) ([]types.DashboardToolCallSummary, error) {
	items := make([]types.DashboardToolCallSummary, 0, fileEnd-fileStart)
	var cursor int64
	buf := make([]ArchiveSummaryRow, 256)

	for _, rg := range rgs {
		rgRows := rg.NumRows()
		rgStart := cursor
		rgEnd := cursor + rgRows
		cursor = rgEnd

		if rgEnd <= fileStart {
			continue
		}
		if rgStart >= fileEnd {
			break
		}

		localStart := fileStart - rgStart
		if localStart < 0 {
			localStart = 0
		}
		localEnd := fileEnd - rgStart
		if localEnd > rgRows {
			localEnd = rgRows
		}
		want := int(localEnd - localStart)

		reader := parquet.NewGenericRowGroupReader[ArchiveSummaryRow](rg)
		if localStart > 0 {
			if err := reader.SeekToRow(localStart); err != nil {
				_ = reader.Close()
				return nil, err
			}
		}
		for want > 0 {
			chunk := buf
			if want < len(chunk) {
				chunk = buf[:want]
			}
			n, rerr := reader.Read(chunk)
			for i := 0; i < n; i++ {
				items = append(items, summaryFromArchiveSummary(chunk[i], fileName))
			}
			want -= n
			if errors.Is(rerr, io.EOF) || n == 0 {
				break
			}
			if rerr != nil {
				_ = reader.Close()
				return nil, rerr
			}
		}
		_ = reader.Close()
	}
	return items, nil
}

// StreamParquetBatches writes batches of rows as a Zstd-compressed Parquet stream directly to dst.
func StreamParquetBatches(dst io.Writer, scan func(writeBatch func([]model.ToolCallLog) error) error) error {
	pw := parquet.NewGenericWriter[ArchiveCallRow](
		dst,
		parquet.Compression(&parquet.Zstd),
		parquet.MaxRowsPerRowGroup(archiveRowGroupSize),
	)
	err := scan(func(rows []model.ToolCallLog) error {
		if len(rows) == 0 {
			return nil
		}
		batch := make([]ArchiveCallRow, len(rows))
		for i := range rows {
			batch[i] = archiveRowFromModel(&rows[i])
		}
		_, werr := pw.Write(batch)
		return werr
	})
	if err != nil {
		_ = pw.Close()
		return err
	}
	return pw.Close()
}

// ExportParquetArchiveJSONL streams rows from a Parquet archive matching q as JSONL.
func ExportParquetArchiveJSONL(dst io.Writer, path string, q LogQuery) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	stat, err := f.Stat()
	if err != nil {
		return err
	}
	pf, err := parquet.OpenFile(f, stat.Size())
	if err != nil {
		return err
	}

	fileName := filepath.Base(path)
	rgs := pf.RowGroups()
	sortAsc := strings.EqualFold(q.Sort, "asc")
	bw := bufio.NewWriterSize(dst, 64*1024)
	buf := make([]ArchiveCallRow, 256)

	writeDetail := func(detail *types.DashboardToolCallDetail) error {
		line, merr := json.Marshal(detail)
		if merr != nil {
			return merr
		}
		if _, werr := bw.Write(line); werr != nil {
			return werr
		}
		return bw.WriteByte('\n')
	}

	if sortAsc {
		for rgIdx, rg := range rgs {
			if q.ID > 0 {
				minID, maxID, ok := rowGroupInt64Bounds(pf, rgIdx, 0)
				if ok && (q.ID < minID || q.ID > maxID) {
					continue
				}
			}
			reader := parquet.NewGenericRowGroupReader[ArchiveCallRow](rg)
			for {
				n, rerr := reader.Read(buf)
				for i := 0; i < n; i++ {
					detail := detailFromArchiveRow(buf[i], fileName)
					if q.matchesSummary(detail.DashboardToolCallSummary) {
						if werr := writeDetail(detail); werr != nil {
							_ = reader.Close()
							return werr
						}
					}
				}
				if errors.Is(rerr, io.EOF) || n == 0 {
					break
				}
				if rerr != nil {
					_ = reader.Close()
					return rerr
				}
			}
			_ = reader.Close()
		}
		return bw.Flush()
	}

	// Descending order: iterate row groups in reverse and reverse matches within each row group.
	for rgIdx := len(rgs) - 1; rgIdx >= 0; rgIdx-- {
		rg := rgs[rgIdx]
		if q.ID > 0 {
			minID, maxID, ok := rowGroupInt64Bounds(pf, rgIdx, 0)
			if ok && (q.ID < minID || q.ID > maxID) {
				continue
			}
		}
		var rgMatched []*types.DashboardToolCallDetail
		reader := parquet.NewGenericRowGroupReader[ArchiveCallRow](rg)
		for {
			n, rerr := reader.Read(buf)
			for i := 0; i < n; i++ {
				detail := detailFromArchiveRow(buf[i], fileName)
				if q.matchesSummary(detail.DashboardToolCallSummary) {
					rgMatched = append(rgMatched, detail)
				}
			}
			if errors.Is(rerr, io.EOF) || n == 0 {
				break
			}
			if rerr != nil {
				_ = reader.Close()
				return rerr
			}
		}
		_ = reader.Close()

		for i := len(rgMatched) - 1; i >= 0; i-- {
			if werr := writeDetail(rgMatched[i]); werr != nil {
				return werr
			}
		}
	}
	return bw.Flush()
}
