import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { api, type DashboardLogQueryParams } from "@/lib/api";
import type {
  DashboardLogArchiveFile,
  DashboardLogArchivesResponse,
  DashboardLogListResponse,
  DashboardLogStreamEvent,
  DashboardSessionsResponse,
  DashboardToolCallDetail,
  DashboardToolCallSummary,
} from "@/lib/types";
import { CopyButton } from "./CopyButton";

type LogsTab = "session" | "calls" | "archives";
type DrawerTab = "overview" | "request" | "response";
type PayloadViewMode = "model" | "raw";

interface FilterSpec {
  key: string;
  syntax: string;
  desc: string;
  example: string;
}

const FILTER_SPECS: FilterSpec[] = [
  { key: "server", syntax: "server:", desc: "MCP server name", example: "server:desktop-commander" },
  { key: "tool", syntax: "tool:", desc: "Tool name or canonical name", example: "tool:read_file" },
  { key: "group", syntax: "group:", desc: "Tool group name", example: "group:development" },
  { key: "client", syntax: "client:", desc: "Client name", example: 'client:"gemini web"' },
  { key: "ip", syntax: "ip:", desc: "Client IP address", example: "ip:108.177.68.100" },
  { key: "ua", syntax: "ua:", desc: "HTTP User-Agent", example: "ua:Google" },
  { key: "session", syntax: "session:", desc: "MCP session ID (full or partial)", example: "session:c0d8de1e" },
  { key: "status", syntax: "status:", desc: "Call status", example: "status:ERROR" },
  { key: "id", syntax: "#", desc: "Exact call log ID", example: "#42" },
];

function splitSearchTokens(raw: string): string[] {
  const tokens: string[] = [];
  let buf = "";
  let quote = "";
  let escaped = false;

  for (const ch of raw) {
    if (escaped) {
      buf += ch;
      escaped = false;
      continue;
    }
    if (quote) {
      if (ch === "\\") {
        escaped = true;
        buf += ch;
        continue;
      }
      buf += ch;
      if (ch === quote) {
        quote = "";
      }
      continue;
    }
    if (ch === '"' || ch === "'") {
      quote = ch;
      buf += ch;
      continue;
    }
    if (/\s/.test(ch)) {
      if (buf) {
        tokens.push(buf);
        buf = "";
      }
      continue;
    }
    buf += ch;
  }
  if (buf) {
    tokens.push(buf);
  }
  return tokens;
}

function unquoteTokenValue(val: string): string {
  let s = val.trim();
  if (s.length >= 2 && ((s.startsWith('"') && s.endsWith('"')) || (s.startsWith("'") && s.endsWith("'")))) {
    s = s.slice(1, -1);
  } else if (s.startsWith('"') || s.startsWith("'")) {
    s = s.slice(1);
  }
  return s.replace(/\\"/g, '"').replace(/\\'/g, "'").trim();
}

function formatFilterToken(key: string, value: string): string {
  const trimmed = value.trim();
  if (!trimmed) return "";
  if (/[\s"']/.test(trimmed)) {
    return `${key}:"${trimmed.replace(/"/g, '\\"')}"`;
  }
  return `${key}:${trimmed}`;
}

function tokenMatchesKey(tok: string, key: string): boolean {
  const idx = tok.indexOf(":");
  if (idx <= 0) return false;
  const prefix = tok.slice(0, idx).toLowerCase();
  const target = key.toLowerCase();
  if (prefix === target) return true;
  if (target === "ua" && (prefix === "user_agent" || prefix === "user-agent")) return true;
  return false;
}

function getActiveSearchToken(raw: string): string {
  if (!raw) return "";
  let quote = "";
  let escaped = false;
  let tokenStart = 0;
  let inToken = false;

  for (let i = 0; i < raw.length; i += 1) {
    const ch = raw[i];
    if (escaped) {
      escaped = false;
      continue;
    }
    if (quote) {
      if (ch === "\\") {
        escaped = true;
      } else if (ch === quote) {
        quote = "";
      }
      continue;
    }
    if (ch === '"' || ch === "'") {
      if (!inToken) {
        tokenStart = i;
        inToken = true;
      }
      quote = ch;
      continue;
    }
    if (/\s/.test(ch)) {
      inToken = false;
      tokenStart = i + 1;
      continue;
    }
    if (!inToken) {
      tokenStart = i;
      inToken = true;
    }
  }
  return inToken ? raw.slice(tokenStart) : "";
}

function upsertSearchToken(raw: string, key: string, value: string): string {
  const tokens = splitSearchTokens(raw);
  const nextTok = value.trim() ? formatFilterToken(key, value) : "";
  const out: string[] = [];
  let replaced = false;

  for (const tok of tokens) {
    if (tokenMatchesKey(tok, key)) {
      if (nextTok && !replaced) {
        out.push(nextTok);
        replaced = true;
      }
      continue;
    }
    out.push(tok);
  }
  if (nextTok && !replaced) {
    out.push(nextTok);
  }
  return out.join(" ");
}

type ModelResponseBlock =
  | { kind: "text"; label: string; text: string }
  | {
      kind: "media";
      label: string;
      mediaType: string;
      mimeType: string;
      approxBytes: number;
      dataUrl?: string;
      omitted?: boolean;
    }
  | { kind: "resource"; label: string; uri: string; mimeType?: string; text?: string; approxBytes?: number }
  | { kind: "json"; label: string; text: string };

interface LightboxImageState {
  src: string;
  mimeType: string;
  label: string;
  approxBytes: number;
  naturalWidth?: number;
  naturalHeight?: number;
  zoomed: boolean;
}

interface ParsedModelResponse {
  isEnvelope: boolean;
  isError: boolean;
  blocks: ModelResponseBlock[];
  structuredContent?: string;
  fallbackText?: string;
}

interface ParsedModelRequest {
  isEnvelope: boolean;
  args: Array<{ key: string; valueType: string; text: string; isMultiline: boolean }>;
  fallbackText?: string;
}

function formatShortSession(sessionId?: string): string {
  if (!sessionId) return "-";
  const trimmed = sessionId.replace(/^mcp-session-/i, "");
  if (trimmed.length <= 10) return trimmed;
  return `${trimmed.slice(0, 8)}...`;
}

function parseModelRequest(raw?: string): ParsedModelRequest {
  if (!raw || !raw.trim()) {
    return { isEnvelope: false, args: [], fallbackText: "(empty)" };
  }
  try {
    const parsed = JSON.parse(raw) as Record<string, unknown>;
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
      return { isEnvelope: false, args: [], fallbackText: raw };
    }
    const params = parsed.params as Record<string, unknown> | undefined;
    const rawArgs =
      params && typeof params === "object" && !Array.isArray(params) && "arguments" in params
        ? params.arguments
        : "arguments" in parsed
          ? parsed.arguments
          : undefined;

    if (rawArgs && typeof rawArgs === "object" && !Array.isArray(rawArgs)) {
      const entries = Object.entries(rawArgs as Record<string, unknown>).map(([key, val]) => {
        if (typeof val === "string") {
          return { key, valueType: "string", text: val, isMultiline: val.includes("\n") || val.length > 100 };
        }
        if (val === null) {
          return { key, valueType: "null", text: "null", isMultiline: false };
        }
        const valueType = Array.isArray(val) ? "array" : typeof val;
        const text = typeof val === "object" ? JSON.stringify(val, null, 2) : String(val);
        return { key, valueType, text, isMultiline: text.includes("\n") || text.length > 100 };
      });
      return { isEnvelope: true, args: entries };
    }
    if (rawArgs !== undefined) {
      const text = typeof rawArgs === "string" ? rawArgs : JSON.stringify(rawArgs, null, 2);
      return { isEnvelope: true, args: [{ key: "arguments", valueType: typeof rawArgs, text, isMultiline: true }] };
    }
    return { isEnvelope: false, args: [], fallbackText: JSON.stringify(parsed, null, 2) };
  } catch {
    return { isEnvelope: false, args: [], fallbackText: raw };
  }
}

function parseModelResponse(raw?: string): ParsedModelResponse {
  if (!raw || !raw.trim()) {
    return { isEnvelope: false, isError: false, blocks: [], fallbackText: "(empty)" };
  }
  try {
    const parsed = JSON.parse(raw) as Record<string, unknown>;
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
      return { isEnvelope: false, isError: false, blocks: [], fallbackText: raw };
    }
    const isError = Boolean(parsed.isError);
    const hasContent = Array.isArray(parsed.content);
    const hasStructured = parsed.structuredContent !== undefined && parsed.structuredContent !== null;
    if (!hasContent && !hasStructured) {
      return { isEnvelope: false, isError, blocks: [], fallbackText: JSON.stringify(parsed, null, 2) };
    }

    const blocks: ModelResponseBlock[] = [];
    if (hasContent) {
      (parsed.content as unknown[]).forEach((item, idx) => {
        const prefix = `#${idx + 1}`;
        if (!item || typeof item !== "object" || Array.isArray(item)) {
          blocks.push({ kind: "json", label: `${prefix} · value`, text: JSON.stringify(item, null, 2) });
          return;
        }
        const rec = item as Record<string, unknown>;
        const typ = typeof rec.type === "string" ? rec.type : "";
        if (typ === "text" && typeof rec.text === "string") {
          blocks.push({ kind: "text", label: `${prefix} · text`, text: rec.text });
          return;
        }
        if (typ === "image" || typ === "audio") {
          const mimeType = typeof rec.mimeType === "string" && rec.mimeType.trim() ? rec.mimeType.trim() : "application/octet-stream";
          const dataStr = typeof rec.data === "string" ? rec.data.trim() : "";
          const isOmitted = !dataStr || dataStr === "[OMITTED_BINARY_BASE64]";
          const omittedBytes = typeof rec.omitted_bytes === "number" ? rec.omitted_bytes : 0;
          const approxBytes = isOmitted
            ? Math.floor((omittedBytes * 3) / 4)
            : Math.floor((dataStr.length * 3) / 4);
          const dataUrl = isOmitted
            ? undefined
            : dataStr.startsWith("data:")
              ? dataStr
              : `data:${mimeType};base64,${dataStr}`;
          blocks.push({
            kind: "media",
            label: `${prefix} · ${typ}`,
            mediaType: typ,
            mimeType,
            approxBytes,
            dataUrl,
            omitted: isOmitted,
          });
          return;
        }
        if (typ === "resource" && rec.resource && typeof rec.resource === "object") {
          const res = rec.resource as Record<string, unknown>;
          const uri = typeof res.uri === "string" ? res.uri : "(resource)";
          const mimeType = typeof res.mimeType === "string" ? res.mimeType : undefined;
          const text = typeof res.text === "string" ? res.text : undefined;
          const blob = typeof res.blob === "string" ? res.blob : undefined;
          blocks.push({
            kind: "resource",
            label: `${prefix} · resource`,
            uri,
            mimeType,
            text,
            approxBytes: blob ? Math.floor((blob.length * 3) / 4) : undefined,
          });
          return;
        }
        if (typeof rec.text === "string") {
          blocks.push({ kind: "text", label: `${prefix} · ${typ || "text"}`, text: rec.text });
          return;
        }
        blocks.push({ kind: "json", label: `${prefix} · ${typ || "block"}`, text: JSON.stringify(rec, null, 2) });
      });
    }

    const structuredContent = hasStructured
      ? typeof parsed.structuredContent === "string"
        ? parsed.structuredContent
        : JSON.stringify(parsed.structuredContent, null, 2)
      : undefined;

    return { isEnvelope: true, isError, blocks, structuredContent };
  } catch {
    return { isEnvelope: false, isError: false, blocks: [], fallbackText: raw };
  }
}

function formatClock(iso?: string) {
  if (!iso) return "--:--:--";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleTimeString([], { hour12: false, hour: "2-digit", minute: "2-digit", second: "2-digit" });
}

function formatFullTime(iso?: string) {
  if (!iso) return "-";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString([], { hour12: false });
}

function formatDuration(ms?: number, status?: string) {
  if (status === "RUNNING") return "running...";
  if (ms === undefined || ms === null) return "-";
  if (ms < 1000) return `${ms} ms`;
  return `${(ms / 1000).toFixed(2)} s`;
}

function formatBytes(n?: number) {
  if (!n || n <= 0) return "0 B";
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / (1024 * 1024)).toFixed(2)} MB`;
}

function formatRelative(iso?: string) {
  if (!iso) return "-";
  const diffSec = Math.max(0, Math.floor((Date.now() - new Date(iso).getTime()) / 1000));
  if (diffSec < 60) return `${diffSec}s ago`;
  if (diffSec < 3600) return `${Math.floor(diffSec / 60)}m ago`;
  if (diffSec < 86400) return `${Math.floor(diffSec / 3600)}h ago`;
  return `${Math.floor(diffSec / 86400)}d ago`;
}

function prettyRawText(raw?: string): { text: string; isLarge: boolean } {
  if (!raw) return { text: "(empty)", isLarge: false };
  const isLarge = raw.length > 32 * 1024;
  if (isLarge) {
    return { text: raw, isLarge: true };
  }
  try {
    return { text: JSON.stringify(JSON.parse(raw), null, 2), isLarge: false };
  } catch {
    return { text: raw, isLarge: false };
  }
}

function statusClassName(status: string) {
  switch (status.toUpperCase()) {
    case "SUCCESS":
      return "log-status-success";
    case "ERROR":
      return "log-status-error";
    case "DENIED":
      return "log-status-denied";
    case "RUNNING":
      return "log-status-running";
    default:
      return "log-status-muted";
  }
}

function downloadTextFile(filename: string, content: string) {
  const blob = new Blob([content], { type: "application/json;charset=utf-8" });
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = filename;
  a.click();
  URL.revokeObjectURL(url);
}

function mimeToExtension(mimeType: string): string {
  const sub = (mimeType.split("/")[1] || "bin").split(";")[0].trim().toLowerCase();
  if (sub === "jpeg") return "jpg";
  if (sub === "svg+xml") return "svg";
  return sub || "bin";
}

function downloadDataUrl(filename: string, dataUrl: string) {
  const a = document.createElement("a");
  a.href = dataUrl;
  a.download = filename;
  a.click();
}

export function LogsSection({
  onFeedback,
  extraClients = [],
}: {
  onFeedback: (tone: "success" | "error", message: string) => void;
  extraClients?: string[];
}) {
  const [activeTab, setActiveTab] = useState<LogsTab>("calls");

  // Active archive browsing state (null = Live hot table mode)
  const [activeArchive, setActiveArchive] = useState<string | null>(null);

  // Query & pagination controls (searchInput is the single source of truth for all filters)
  const [searchInput, setSearchInput] = useState("");
  const [debouncedQuery, setDebouncedQuery] = useState("");
  const [knownClients, setKnownClients] = useState<string[]>([]);
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(50);
  const [sortOrder, setSortOrder] = useState<"desc" | "asc">("desc");

  // Live SSE & auto-follow controls
  const [livePaused, setLivePaused] = useState(false);
  const [sseConnected, setSseConnected] = useState(false);
  const [autoScroll, setAutoScroll] = useState(true);
  const [showClearConfirm, setShowClearConfirm] = useState(false);

  // Data state
  const [logData, setLogData] = useState<DashboardLogListResponse | null>(null);
  const [logsLoading, setLogsLoading] = useState(false);
  const [archivesData, setArchivesData] = useState<DashboardLogArchivesResponse | null>(null);
  const [archivesLoading, setArchivesLoading] = useState(false);
  const [sessionsData, setSessionsData] = useState<DashboardSessionsResponse | null>(null);
  const [sessionsLoading, setSessionsLoading] = useState(false);
  const [rollingArchive, setRollingArchive] = useState(false);

  // Detail drawer state
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [drawerTab, setDrawerTab] = useState<DrawerTab>("overview");
  const [payloadViewMode, setPayloadViewMode] = useState<PayloadViewMode>("model");
  const [selectedId, setSelectedId] = useState<number | null>(null);
  const [detail, setDetail] = useState<DashboardToolCallDetail | null>(null);
  const [detailLoading, setDetailLoading] = useState(false);
  const [detailError, setDetailError] = useState("");
  const [showFullLargePayload, setShowFullLargePayload] = useState(false);
  const [lightboxImage, setLightboxImage] = useState<LightboxImageState | null>(null);

  // Interactive search filter hints & cell hover preview
  const [searchFocused, setSearchFocused] = useState(false);
  const [hoverPreview, setHoverPreview] = useState<{
    label: string;
    text: string;
    top: number;
    left: number;
  } | null>(null);

  const tableScrollRef = useRef<HTMLDivElement | null>(null);
  const searchInputRef = useRef<HTMLInputElement | null>(null);
  const detailReqSeqRef = useRef(0);

  // Debounce search input
  useEffect(() => {
    const timer = window.setTimeout(() => {
      setDebouncedQuery(searchInput.trim());
      setPage(1);
    }, 220);
    return () => window.clearTimeout(timer);
  }, [searchInput]);

  // Escape closes image lightbox first, then detail drawer
  useEffect(() => {
    function onKeyDown(ev: KeyboardEvent) {
      if (ev.key !== "Escape") return;
      if (lightboxImage) {
        setLightboxImage(null);
      } else if (drawerOpen) {
        setDrawerOpen(false);
      }
    }
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [lightboxImage, drawerOpen]);

  const queryParams = useMemo<DashboardLogQueryParams>(
    () => ({
      q: debouncedQuery || undefined,
      page,
      page_size: pageSize,
      sort: sortOrder,
    }),
    [debouncedQuery, page, pageSize, sortOrder],
  );

  const fetchLogs = useCallback(async () => {
    setLogsLoading(true);
    try {
      const resp = activeArchive
        ? await api.archiveRows(activeArchive, queryParams)
        : await api.logs(queryParams);
      setLogData(resp);
    } catch (err) {
      onFeedback("error", err instanceof Error ? err.message : "Failed to load tool call logs");
    } finally {
      setLogsLoading(false);
    }
  }, [activeArchive, queryParams, onFeedback]);

  const fetchArchives = useCallback(async () => {
    setArchivesLoading(true);
    try {
      const resp = await api.logArchives();
      setArchivesData(resp);
    } catch (err) {
      onFeedback("error", err instanceof Error ? err.message : "Failed to load log archives");
    } finally {
      setArchivesLoading(false);
    }
  }, [onFeedback]);

  const fetchSessions = useCallback(async () => {
    setSessionsLoading(true);
    try {
      const resp = await api.sessions();
      setSessionsData(resp);
    } catch (err) {
      onFeedback("error", err instanceof Error ? err.message : "Failed to load sessions");
    } finally {
      setSessionsLoading(false);
    }
  }, [onFeedback]);

  useEffect(() => {
    if (activeTab === "calls") {
      void fetchLogs();
    } else if (activeTab === "archives") {
      void fetchArchives();
    } else if (activeTab === "session") {
      void fetchSessions();
    }
  }, [activeTab, fetchLogs, fetchArchives, fetchSessions]);

  // Also load archive counts and active sessions once on mount so badges and client options are ready
  useEffect(() => {
    void fetchArchives();
    void fetchSessions();
  }, [fetchArchives, fetchSessions]);

  // Accumulate observed client names so selecting one client filter does not hide other options
  useEffect(() => {
    const discovered: string[] = [];
    for (const c of extraClients) {
      if (c && c.trim()) discovered.push(c.trim());
    }
    for (const item of logData?.items ?? []) {
      if (item.client_name && item.client_name.trim()) {
        discovered.push(item.client_name.trim());
      }
    }
    for (const sess of sessionsData?.inbound_sessions ?? []) {
      if (sess.client_name && sess.client_name.trim()) {
        discovered.push(sess.client_name.trim());
      }
    }
    if (discovered.length === 0) return;
    setKnownClients((prev) => {
      const merged = new Set(prev);
      let changed = false;
      for (const name of discovered) {
        if (!merged.has(name)) {
          merged.add(name);
          changed = true;
        }
      }
      return changed ? Array.from(merged).sort((a, b) => a.localeCompare(b)) : prev;
    });
  }, [extraClients, logData?.items, sessionsData?.inbound_sessions]);

  const openDetailById = useCallback(async (id: number, initialTab?: DrawerTab) => {
    const seq = ++detailReqSeqRef.current;
    setSelectedId(id);
    setDrawerOpen(true);
    if (initialTab) {
      setDrawerTab(initialTab);
    }
    setShowFullLargePayload(false);
    setDetail((prev) => (prev?.id === id ? prev : null));
    setDetailLoading(true);
    setDetailError("");
    try {
      const resp = await api.logDetail(id);
      if (seq !== detailReqSeqRef.current) return;
      setDetail(resp);
    } catch (err) {
      if (seq !== detailReqSeqRef.current) return;
      setDetail(null);
      setDetailError(err instanceof Error ? err.message : "Failed to load call detail");
    } finally {
      if (seq === detailReqSeqRef.current) {
        setDetailLoading(false);
      }
    }
  }, []);

  const sseContextRef = useRef({
    activeArchive,
    page,
    pageSize,
    sortOrder,
    debouncedQuery,
    autoScroll,
    drawerOpen,
    selectedId,
    fetchLogs,
    fetchArchives,
  });
  sseContextRef.current = {
    activeArchive,
    page,
    pageSize,
    sortOrder,
    debouncedQuery,
    autoScroll,
    drawerOpen,
    selectedId,
    fetchLogs,
    fetchArchives,
  };

  // Subscribe to SSE stream without reconnecting on pagination/filter changes
  useEffect(() => {
    if (livePaused) {
      setSseConnected(false);
      return;
    }
    const es = new EventSource("/api/dashboard/logs/stream");
    let refreshTimer: number | null = null;

    const scheduleFilteredRefresh = () => {
      if (refreshTimer !== null) return;
      refreshTimer = window.setTimeout(() => {
        refreshTimer = null;
        void sseContextRef.current.fetchLogs();
      }, 350);
    };

    es.onopen = () => setSseConnected(true);
    es.onerror = () => setSseConnected(false);

    const handleEvent = (ev: MessageEvent) => {
      try {
        const payload = JSON.parse(ev.data) as DashboardLogStreamEvent;
        const st = sseContextRef.current;

        if (payload.type === "logs_cleared") {
          if (!st.activeArchive) {
            setLogData((prev) =>
              prev ? { ...prev, items: [], total: 0, total_pages: 1, has_more: false } : prev,
            );
          }
          return;
        }
        if (payload.type === "archive_rolled") {
          void st.fetchArchives();
          if (!st.activeArchive) {
            void st.fetchLogs();
          }
          return;
        }
        if (!payload.call) {
          return;
        }
        const incoming = payload.call;
        if (payload.type === "call_finished" && st.drawerOpen && st.selectedId === incoming.id) {
          void openDetailById(incoming.id);
        }
        if (st.activeArchive || st.page !== 1) {
          return;
        }
        if (st.debouncedQuery) {
          scheduleFilteredRefresh();
          return;
        }

        setLogData((prev) => {
          if (!prev) return prev;
          const existingIdx = prev.items.findIndex((item) => item.id === incoming.id);
          let nextItems: DashboardToolCallSummary[];
          let nextTotal = prev.total;
          if (existingIdx >= 0) {
            nextItems = [...prev.items];
            nextItems[existingIdx] = incoming;
          } else {
            nextItems =
              st.sortOrder === "desc" ? [incoming, ...prev.items] : [...prev.items, incoming];
            if (nextItems.length > st.pageSize) {
              nextItems =
                st.sortOrder === "desc"
                  ? nextItems.slice(0, st.pageSize)
                  : nextItems.slice(-st.pageSize);
            }
            if (payload.type === "call_finished") {
              nextTotal += 1;
            }
          }
          return {
            ...prev,
            items: nextItems,
            total: nextTotal,
            total_pages: Math.max(1, Math.ceil(nextTotal / st.pageSize)),
          };
        });

        if (st.autoScroll && tableScrollRef.current) {
          tableScrollRef.current.scrollTop =
            st.sortOrder === "desc" ? 0 : tableScrollRef.current.scrollHeight;
        }
      } catch {
        // Ignore malformed ping/frames
      }
    };

    es.addEventListener("call_started", handleEvent);
    es.addEventListener("call_finished", handleEvent);
    es.addEventListener("logs_cleared", handleEvent);
    es.addEventListener("archive_rolled", handleEvent);

    return () => {
      if (refreshTimer !== null) {
        window.clearTimeout(refreshTimer);
      }
      es.close();
      setSseConnected(false);
    };
  }, [livePaused, openDetailById]);

  const directLookupId = useMemo(() => {
    const trimmed = searchInput.trim();
    const match = trimmed.match(/^(?:#|id:)(\d+)$/i);
    if (!match) return null;
    const num = Number.parseInt(match[1], 10);
    return Number.isFinite(num) && num > 0 ? num : null;
  }, [searchInput]);

  async function handleClearHotLogs() {
    setShowClearConfirm(false);
    try {
      const res = await api.clearLogs();
      onFeedback("success", `Cleared ${res.deleted} hot tool call logs (archives preserved).`);
      void fetchLogs();
      void fetchArchives();
    } catch (err) {
      onFeedback("error", err instanceof Error ? err.message : "Failed to clear logs");
    }
  }

  async function handleRollArchive() {
    setRollingArchive(true);
    try {
      const info = await api.rollLogArchive();
      onFeedback(
        "success",
        `Archived ${info.row_count} rows (#${info.min_log_id}–#${info.max_log_id}) to ${info.file_name} (${formatBytes(info.file_size_bytes)} Zstd).`,
      );
      await fetchArchives();
      if (!activeArchive) {
        await fetchLogs();
      }
    } catch (err) {
      onFeedback("error", err instanceof Error ? err.message : "Failed to roll archive");
    } finally {
      setRollingArchive(false);
    }
  }

  async function handleDeleteArchive(file: DashboardLogArchiveFile) {
    if (!window.confirm(`Delete archive "${file.file_name}" (${file.row_count} rows)? This cannot be undone.`)) {
      return;
    }
    try {
      await api.deleteArchive(file.file_name);
      if (activeArchive === file.file_name) {
        setActiveArchive(null);
      }
      onFeedback("success", `Deleted archive ${file.file_name}.`);
      await fetchArchives();
    } catch (err) {
      onFeedback("error", err instanceof Error ? err.message : "Failed to delete archive");
    }
  }

  async function handleInvalidateUpstream(serverName: string) {
    try {
      await api.invalidateUpstreamSession(serverName);
      onFeedback("success", `Invalidated stateful upstream session for ${serverName}.`);
      await fetchSessions();
    } catch (err) {
      onFeedback("error", err instanceof Error ? err.message : "Failed to invalidate session");
    }
  }

  function setFilterToken(key: string, value?: string) {
    if (!value || !value.trim()) return;
    setSearchInput((prev) => upsertSearchToken(prev, key, value));
    setActiveTab("calls");
  }

  function applyFilterPrefix(syntax: string) {
    setSearchInput((prev) => {
      const active = getActiveSearchToken(prev);
      if (!active) {
        const base = prev.trim();
        return base ? `${base} ${syntax}` : syntax;
      }
      if (active.includes(":") || active.startsWith("#")) {
        return `${prev.trim()} ${syntax}`;
      }
      const prefixBase = prev.slice(0, prev.length - active.length).trim();
      return prefixBase ? `${prefixBase} ${syntax}` : syntax;
    });
    window.requestAnimationFrame(() => searchInputRef.current?.focus());
  }

  function applyFilterValue(token: string) {
    setSearchInput((prev) => {
      const active = getActiveSearchToken(prev);
      const colonIdx = token.indexOf(":");
      if (active) {
        const before = prev.slice(0, prev.length - active.length).trim();
        return before ? `${before} ${token} ` : `${token} `;
      }
      if (colonIdx > 0) {
        const key = token.slice(0, colonIdx);
        const val = unquoteTokenValue(token.slice(colonIdx + 1));
        const updated = upsertSearchToken(prev, key, val);
        return updated ? `${updated} ` : "";
      }
      const base = prev.trim();
      return base ? `${base} ${token} ` : `${token} `;
    });
    window.requestAnimationFrame(() => searchInputRef.current?.focus());
  }

  const filterValuePools = useMemo(() => {
    const servers = new Set<string>();
    const tools = new Set<string>();
    const groups = new Set<string>();
    const clients = new Set<string>(knownClients);
    const ips = new Set<string>();
    const uas = new Set<string>();
    const sessions = new Set<string>();

    for (const item of logData?.items ?? []) {
      if (item.server_name) servers.add(item.server_name);
      if (item.tool_name) tools.add(item.tool_name);
      if (item.group_name) groups.add(item.group_name);
      if (item.client_name) clients.add(item.client_name);
      if (item.client_ip) ips.add(item.client_ip);
      if (item.user_agent) uas.add(item.user_agent);
      if (item.session_id) sessions.add(item.session_id);
    }
    for (const sess of sessionsData?.inbound_sessions ?? []) {
      if (sess.client_name) clients.add(sess.client_name);
      if (sess.client_ip) ips.add(sess.client_ip);
      if (sess.user_agent) uas.add(sess.user_agent);
      if (sess.group_name) groups.add(sess.group_name);
      if (sess.session_id) sessions.add(sess.session_id);
    }

    return {
      server: Array.from(servers).slice(0, 8),
      tool: Array.from(tools).slice(0, 8),
      group: Array.from(groups).slice(0, 8),
      client: Array.from(clients).slice(0, 12),
      ip: Array.from(ips).slice(0, 8),
      ua: Array.from(uas).slice(0, 8),
      session: Array.from(sessions).slice(0, 8),
      status: ["SUCCESS", "ERROR", "DENIED", "RUNNING"],
    } as Record<string, string[]>;
  }, [knownClients, logData?.items, sessionsData?.inbound_sessions]);

  const activeSearchToken = useMemo(() => getActiveSearchToken(searchInput), [searchInput]);

  const activePrefixSuggestions = useMemo(() => {
    const colonIdx = activeSearchToken.indexOf(":");
    if (colonIdx > 0) {
      const rawKey = activeSearchToken.slice(0, colonIdx).toLowerCase();
      const key = rawKey === "user_agent" || rawKey === "user-agent" ? "ua" : rawKey;
      const valNeedle = unquoteTokenValue(activeSearchToken.slice(colonIdx + 1)).toLowerCase();
      const pool = filterValuePools[key];
      if (pool) {
        const matchedValues = pool
          .filter((v) => !valNeedle || v.toLowerCase().includes(valNeedle))
          .slice(0, 10)
          .map((v) => ({ token: formatFilterToken(key, v), label: v }));
        return { mode: "values" as const, key, values: matchedValues };
      }
    }
    const needle = activeSearchToken.toLowerCase();
    const specs = FILTER_SPECS.filter(
      (s) =>
        !needle ||
        s.syntax.toLowerCase().startsWith(needle) ||
        s.key.toLowerCase().includes(needle) ||
        s.desc.toLowerCase().includes(needle),
    );
    return { mode: "keys" as const, specs };
  }, [activeSearchToken, filterValuePools]);

  function showCellPreview(e: React.MouseEvent<HTMLElement>, label: string, text?: string) {
    if (!text || !text.trim()) return;
    const rect = e.currentTarget.getBoundingClientRect();
    const maxW = 460;
    const left = Math.min(Math.max(12, rect.left), Math.max(12, window.innerWidth - maxW - 16));
    const preferBelow = rect.bottom + 180 < window.innerHeight;
    const top = preferBelow ? rect.bottom + 6 : Math.max(12, rect.top - 160);
    setHoverPreview({ label, text, top, left });
  }

  const reqFormatted = useMemo(() => prettyRawText(detail?.request_raw), [detail?.request_raw]);
  const respFormatted = useMemo(() => prettyRawText(detail?.response_raw), [detail?.response_raw]);
  const reqModel = useMemo(() => parseModelRequest(detail?.request_raw), [detail?.request_raw]);
  const respModel = useMemo(() => parseModelResponse(detail?.response_raw), [detail?.response_raw]);

  function renderModelRequestBlocks(compact = false) {
    if (!reqModel.isEnvelope) {
      return (
        <pre className={`logs-model-pre ${compact ? "is-compact" : ""}`}>
          {reqModel.fallbackText || "(empty)"}
        </pre>
      );
    }
    if (reqModel.args.length === 0) {
      return <p className="table-secondary logs-model-empty">(no arguments)</p>;
    }
    return (
      <div className={`logs-model-blocks ${compact ? "is-compact" : ""}`}>
        {reqModel.args.map((arg) => (
          <div className="logs-model-block" key={arg.key}>
            <div className="logs-model-block-head">
              <code>{arg.key}</code>
              <span className="logs-kind-pill">{arg.valueType}</span>
            </div>
            <pre className={`logs-model-pre ${compact ? "is-compact" : ""}`}>{arg.text}</pre>
          </div>
        ))}
      </div>
    );
  }

  function renderModelResponseBlocks(compact = false) {
    if (!respModel.isEnvelope) {
      return (
        <pre className={`logs-model-pre ${compact ? "is-compact" : ""}`}>
          {respModel.fallbackText || "(empty)"}
        </pre>
      );
    }
    return (
      <div className={`logs-model-blocks ${compact ? "is-compact" : ""}`}>
        {respModel.isError ? (
          <div className="logs-model-error-pill">MCP tool returned isError = true</div>
        ) : null}
        {respModel.blocks.length === 0 && !respModel.structuredContent ? (
          <p className="table-secondary logs-model-empty">(empty content)</p>
        ) : null}
        {respModel.blocks.map((block, idx) => (
          <div className="logs-model-block" key={`${block.kind}-${idx}`}>
            <div className="logs-model-block-head">
              <span className="logs-model-block-label">{block.label}</span>
              {block.kind === "media" ? (
                <span className="logs-kind-pill">{block.mimeType}</span>
              ) : block.kind === "resource" && block.mimeType ? (
                <span className="logs-kind-pill">{block.mimeType}</span>
              ) : null}
            </div>
            {block.kind === "text" || block.kind === "json" ? (
              <pre className={`logs-model-pre ${compact ? "is-compact" : ""}`}>{block.text}</pre>
            ) : block.kind === "media" ? (
              block.mediaType === "image" && block.dataUrl ? (
                <div className="logs-model-image-wrap">
                  <button
                    className="logs-model-image-btn"
                    onClick={() =>
                      setLightboxImage({
                        src: block.dataUrl!,
                        mimeType: block.mimeType,
                        label: detail ? `Call #${detail.id} · ${block.label}` : block.label,
                        approxBytes: block.approxBytes,
                        zoomed: false,
                      })
                    }
                    title="Click to inspect full image"
                    type="button"
                  >
                    <img
                      alt={block.label}
                      className={`logs-model-image-thumb ${compact ? "is-compact" : ""}`}
                      loading="lazy"
                      src={block.dataUrl}
                    />
                  </button>
                  <div className="logs-model-image-bar">
                    <span className="table-secondary">
                      {block.mimeType} · ~{formatBytes(block.approxBytes)} · Click image to zoom
                    </span>
                    <div className="toolbar-cluster">
                      <button
                        className="secondary-action logs-compact-btn"
                        onClick={() =>
                          setLightboxImage({
                            src: block.dataUrl!,
                            mimeType: block.mimeType,
                            label: detail ? `Call #${detail.id} · ${block.label}` : block.label,
                            approxBytes: block.approxBytes,
                            zoomed: false,
                          })
                        }
                        type="button"
                      >
                        Zoom
                      </button>
                      <button
                        className="secondary-action logs-compact-btn"
                        onClick={() =>
                          downloadDataUrl(
                            `call_${detail?.id ?? "log"}_${idx + 1}.${mimeToExtension(block.mimeType)}`,
                            block.dataUrl!,
                          )
                        }
                        type="button"
                      >
                        Download
                      </button>
                    </div>
                  </div>
                </div>
              ) : block.mediaType === "audio" && block.dataUrl ? (
                <div className="logs-model-media-meta">
                  <audio className="logs-model-audio" controls src={block.dataUrl} />
                  <code>
                    [{block.mediaType} · {block.mimeType} · ~{formatBytes(block.approxBytes)}]
                  </code>
                </div>
              ) : (
                <div className="logs-model-media-meta">
                  <code>
                    [{block.mediaType} · {block.mimeType} · ~{formatBytes(block.approxBytes)}]
                  </code>
                  <span className="table-secondary">
                    {block.omitted
                      ? "Binary payload was omitted in this historical log record."
                      : "Unsupported media payload. Switch to Raw JSON to inspect."}
                  </span>
                </div>
              )
            ) : (
              <div className="logs-model-resource">
                <div className="logs-model-resource-uri">
                  <code>{block.uri}</code>
                  {block.approxBytes !== undefined ? (
                    <span className="table-secondary"> (~{formatBytes(block.approxBytes)})</span>
                  ) : null}
                </div>
                {block.text ? (
                  <pre className={`logs-model-pre ${compact ? "is-compact" : ""}`}>{block.text}</pre>
                ) : null}
              </div>
            )}
          </div>
        ))}
        {respModel.structuredContent ? (
          <div className="logs-model-block">
            <div className="logs-model-block-head">
              <span className="logs-model-block-label">structuredContent</span>
              <span className="logs-kind-pill">json</span>
            </div>
            <pre className={`logs-model-pre ${compact ? "is-compact" : ""}`}>
              {respModel.structuredContent}
            </pre>
          </div>
        ) : null}
      </div>
    );
  }

  return (
    <section className="panel logs-workspace">
      {/* Top IDE-style Tab Bar */}
      <div className="logs-tabbar">
        <div className="logs-tabs" role="tablist" aria-label="Logs views">
          <button
            className={`logs-tab ${activeTab === "session" ? "is-active" : ""}`}
            onClick={() => setActiveTab("session")}
            role="tab"
            aria-selected={activeTab === "session"}
            type="button"
          >
            Session
          </button>
          <button
            className={`logs-tab ${activeTab === "calls" ? "is-active" : ""}`}
            onClick={() => setActiveTab("calls")}
            role="tab"
            aria-selected={activeTab === "calls"}
            type="button"
          >
            Tool Calls
          </button>
          <button
            className={`logs-tab ${activeTab === "archives" ? "is-active" : ""}`}
            onClick={() => setActiveTab("archives")}
            role="tab"
            aria-selected={activeTab === "archives"}
            type="button"
          >
            Archives
            {archivesData ? <span className="logs-tab-count">{archivesData.total_archives}</span> : null}
          </button>
        </div>

        <div className="logs-tabbar-right">
          <button
            className={`logs-live-pill ${livePaused ? "is-paused" : sseConnected ? "is-live" : "is-reconnecting"}`}
            onClick={() => setLivePaused((v) => !v)}
            title={livePaused ? "Resume live log updates" : "Pause live log updates"}
            type="button"
          >
            <span className="logs-live-dot" />
            <span>{livePaused ? "Paused" : sseConnected ? "Live" : "Connecting"}</span>
          </button>
        </div>
      </div>

      {/* TAB 1: TOOL CALLS */}
      {activeTab === "calls" ? (
        <div className="logs-calls-pane">
          {activeArchive ? (
            <div className="logs-archive-banner">
              <div className="logs-archive-banner-info">
                <strong>Archive View</strong>
                <code>{activeArchive}</code>
                <span>
                  {logData ? `${logData.total.toLocaleString()} rows · Zstd Parquet` : "Loading..."}
                </span>
              </div>
              <div className="logs-archive-banner-actions">
                <a
                  className="secondary-action logs-compact-btn"
                  href={api.archiveDownloadUrl(activeArchive)}
                  download={activeArchive}
                >
                  Download .parquet
                </a>
                <button
                  className="primary-action logs-compact-btn"
                  onClick={() => {
                    setActiveArchive(null);
                    setPage(1);
                  }}
                  type="button"
                >
                  Back to Live Logs
                </button>
              </div>
            </div>
          ) : null}

          {/* 1:1 Toolbar matching Services Tool Calls bar */}
          <div className="logs-toolbar">
            <div className="logs-toolbar-icons">
              {!activeArchive ? (
                <div className="logs-popover-anchor">
                  <button
                    aria-label="Clear hot logs"
                    className="secondary-action logs-icon-btn"
                    onClick={() => setShowClearConfirm((v) => !v)}
                    title="Clear hot logs"
                    type="button"
                  >
                    <svg aria-hidden="true" fill="none" height="16" viewBox="0 0 16 16" width="16">
                      <path
                        d="M2.75 4.25h10.5M6.25 2.75h3.5m-5.75 1.5.44 7.04A1.5 1.5 0 0 0 5.94 12.75h4.12a1.5 1.5 0 0 0 1.5-1.46L12 4.25"
                        stroke="currentColor"
                        strokeLinecap="round"
                        strokeLinejoin="round"
                        strokeWidth="1.4"
                      />
                    </svg>
                  </button>
                  {showClearConfirm ? (
                    <div className="logs-confirm-popover">
                      <p>Clear hot logs in DB? Parquet archives remain untouched.</p>
                      <div className="logs-confirm-actions">
                        <button
                          className="secondary-action logs-compact-btn"
                          onClick={() => setShowClearConfirm(false)}
                          type="button"
                        >
                          Cancel
                        </button>
                        <button
                          className="danger-action logs-compact-btn"
                          onClick={() => void handleClearHotLogs()}
                          type="button"
                        >
                          Clear Hot Logs
                        </button>
                      </div>
                    </div>
                  ) : null}
                </div>
              ) : null}

              <button
                aria-label="Toggle detail inspector"
                aria-pressed={drawerOpen}
                className={`secondary-action logs-icon-btn ${drawerOpen ? "is-toggled" : ""}`}
                onClick={() => {
                  if (drawerOpen) {
                    setDrawerOpen(false);
                    return;
                  }
                  const targetId = selectedId ?? logData?.items[0]?.id;
                  if (!targetId) {
                    return;
                  }
                  if (detail?.id === targetId && !detailError) {
                    setDrawerOpen(true);
                  } else {
                    void openDetailById(targetId, "overview");
                  }
                }}
                title="Toggle raw request/response inspector"
                type="button"
              >
                <svg aria-hidden="true" fill="none" height="16" viewBox="0 0 16 16" width="16">
                  <rect x="2" y="2.5" width="12" height="11" rx="1.8" stroke="currentColor" strokeWidth="1.4" />
                  <path d="M9.5 2.5v11" stroke="currentColor" strokeWidth="1.4" />
                </svg>
              </button>

              <button
                aria-label="Auto-follow newest logs"
                aria-pressed={autoScroll}
                className={`secondary-action logs-icon-btn ${autoScroll ? "is-toggled" : ""}`}
                onClick={() => setAutoScroll((v) => !v)}
                title="Auto-scroll to latest call"
                type="button"
              >
                <svg aria-hidden="true" fill="none" height="16" viewBox="0 0 16 16" width="16">
                  <path
                    d="M8 2.5v8m0 0-3-3m3 3 3-3M3.5 13h9"
                    stroke="currentColor"
                    strokeLinecap="round"
                    strokeLinejoin="round"
                    strokeWidth="1.4"
                  />
                </svg>
              </button>
            </div>

            <div className="logs-search-wrap">
              <input
                aria-label="Search tool calls"
                className="table-filter logs-search-input"
                onBlur={() => window.setTimeout(() => setSearchFocused(false), 140)}
                onChange={(e) => setSearchInput(e.target.value)}
                onFocus={() => setSearchFocused(true)}
                onKeyDown={(e) => {
                  if (e.key === "Escape") {
                    setSearchFocused(false);
                    e.currentTarget.blur();
                  } else if (e.key === "Enter" && directLookupId) {
                    e.preventDefault();
                    setSearchFocused(false);
                    void openDetailById(directLookupId, "overview");
                  }
                }}
                placeholder="Filter by server:, tool:, group:, client:, ip:, ua:, session:, status:, #id..."
                ref={searchInputRef}
                value={searchInput}
              />
              {searchInput ? (
                <button
                  aria-label="Clear search"
                  className="logs-search-clear"
                  onClick={() => setSearchInput("")}
                  type="button"
                >
                  ×
                </button>
              ) : null}

              {searchFocused ? (
                <div
                  className="logs-filter-hints"
                  onMouseDown={(e) => e.preventDefault()}
                  role="listbox"
                  aria-label="Filter suggestions"
                >
                  {directLookupId ? (
                    <button
                      className="logs-filter-direct-inspect"
                      onClick={() => {
                        setSearchFocused(false);
                        void openDetailById(directLookupId, "overview");
                      }}
                      type="button"
                    >
                      <span>
                        Inspect <strong>#{directLookupId}</strong> directly (hot DB + archives)
                      </span>
                      <code>Enter ↵</code>
                    </button>
                  ) : null}

                  {activePrefixSuggestions.mode === "values" ? (
                    <>
                      <div className="logs-filter-hints-head">
                        <span>Suggestions for <code>{activePrefixSuggestions.key}:</code></span>
                        <span>Click to insert</span>
                      </div>
                      {activePrefixSuggestions.values.length > 0 ? (
                        <div className="logs-filter-hints-list">
                          {activePrefixSuggestions.values.map((item) => (
                            <button
                              className="logs-filter-hint-chip"
                              key={item.token}
                              onClick={() => applyFilterValue(item.token)}
                              type="button"
                            >
                              <code>{item.token}</code>
                            </button>
                          ))}
                        </div>
                      ) : (
                        <div className="logs-filter-hints-head">
                          <span>Type a value after <code>{activePrefixSuggestions.key}:</code> to filter</span>
                        </div>
                      )}
                    </>
                  ) : (
                    <>
                      <div className="logs-filter-hints-head">
                        <span>Filter syntax (combine with spaces)</span>
                        <span>Click any prefix to insert</span>
                      </div>
                      <div className="logs-filter-hints-list">
                        {activePrefixSuggestions.specs.map((spec) => (
                          <button
                            className="logs-filter-hint-chip"
                            key={spec.key}
                            onClick={() => applyFilterPrefix(spec.syntax)}
                            title={`Example: ${spec.example}`}
                            type="button"
                          >
                            <code>{spec.syntax}</code>
                            <span className="logs-filter-hint-desc">{spec.desc}</span>
                          </button>
                        ))}
                      </div>
                    </>
                  )}
                </div>
              ) : null}
            </div>

            <button
              className="secondary-action logs-compact-btn"
              onClick={() => setSortOrder((prev) => (prev === "desc" ? "asc" : "desc"))}
              title="Toggle time sort order"
              type="button"
            >
              {sortOrder === "desc" ? "Newest ↓" : "Oldest ↑"}
            </button>

            <a
              className="secondary-action logs-compact-btn"
              href={api.logsExportUrl({
                ...queryParams,
                page: undefined,
                page_size: undefined,
                format: "jsonl",
                archive: activeArchive ?? undefined,
              })}
              title="Export filtered logs as newline-delimited JSON (.jsonl)"
            >
              Export .jsonl
            </a>
          </div>

          {/* High-density Tool Calls Table */}
          <div
            className="logs-table-scroll"
            onScroll={() => setHoverPreview(null)}
            ref={tableScrollRef}
          >
            <table className="data-table compact-table logs-table">
              <thead>
                <tr>
                  <th style={{ width: 64 }}>ID</th>
                  <th style={{ width: 82 }}>Time</th>
                  <th>Tool</th>
                  <th style={{ width: 118 }}>Session</th>
                  <th>Client &amp; IP</th>
                  <th style={{ width: 168 }}>User-Agent</th>
                  <th style={{ width: 205 }}>Request</th>
                  <th style={{ width: 205 }}>Response</th>
                  <th style={{ width: 88 }}>Status</th>
                  <th style={{ width: 84 }}>Duration</th>
                  <th>Target</th>
                  <th style={{ width: 84 }}>Action</th>
                </tr>
              </thead>
              <tbody>
                {logsLoading && (!logData || logData.items.length === 0) ? (
                  <tr>
                    <td colSpan={12} className="logs-empty-cell">
                      Loading tool calls...
                    </td>
                  </tr>
                ) : !logData || logData.items.length === 0 ? (
                  <tr>
                    <td colSpan={12} className="logs-empty-cell">
                      No tool calls recorded yet. Invoke any MCP tool through MCPJungle to see real-time traffic here.
                    </td>
                  </tr>
                ) : (
                  logData.items.map((row) => {
                    const isSelected = selectedId === row.id;
                    const targetLabel = row.group_name
                      ? `${row.group_name} / ${row.server_name}`
                      : row.server_name;
                    const reqSummary = row.request_preview?.trim() || "";
                    const respSummary = row.response_preview?.trim() || row.error_message?.trim() || "";
                    return (
                      <tr
                        className={`logs-row ${isSelected ? "is-selected" : ""}`}
                        key={`${row.source ?? "hot"}-${row.id}`}
                        onClick={() => {
                          if (drawerOpen) {
                            void openDetailById(row.id);
                          } else {
                            setSelectedId(row.id);
                          }
                        }}
                        onDoubleClick={() => void openDetailById(row.id, drawerOpen ? undefined : "overview")}
                      >
                        <td className="mono-num">
                          <span className="logs-id-tag">#{row.id}</span>
                        </td>
                        <td className="mono-num" title={formatFullTime(row.started_at)}>
                          {formatClock(row.started_at)}
                        </td>
                        <td>
                          <div className="logs-tool-cell">
                            <button
                              className="logs-target-link"
                              onClick={(e) => {
                                e.stopPropagation();
                                setFilterToken("tool", row.tool_name);
                              }}
                              title="Filter by this tool"
                              type="button"
                            >
                              <code className="logs-tool-name">{row.tool_name}</code>
                            </button>
                            {row.call_kind === "discovery" || row.call_kind === "api" ? (
                              <span className="logs-kind-pill">{row.call_kind}</span>
                            ) : null}
                          </div>
                        </td>
                        <td>
                          {row.session_id ? (
                            <button
                              className="logs-session-chip"
                              onClick={(e) => {
                                e.stopPropagation();
                                setFilterToken("session", row.session_id);
                              }}
                              title={`${row.session_id} (click to filter)`}
                              type="button"
                            >
                              {formatShortSession(row.session_id)}
                            </button>
                          ) : (
                            <span className="logs-preview-empty">-</span>
                          )}
                        </td>
                        <td>
                          <div className="logs-client-cell">
                            {row.client_name ? (
                              <button
                                className="logs-target-link logs-client-name"
                                onClick={(e) => {
                                  e.stopPropagation();
                                  setFilterToken("client", row.client_name);
                                }}
                                title={`${row.client_name}${row.client_version ? ` ${row.client_version}` : ""} (click to filter by client)`}
                                type="button"
                              >
                                {row.client_name}
                                {row.client_version ? ` ${row.client_version}` : ""}
                              </button>
                            ) : (
                              <span className="logs-preview-empty">-</span>
                            )}
                            {row.client_ip ? (
                              <button
                                className="logs-ip-chip"
                                onClick={(e) => {
                                  e.stopPropagation();
                                  setFilterToken("ip", row.client_ip);
                                }}
                                title="Filter by this IP"
                                type="button"
                              >
                                {row.client_ip}
                              </button>
                            ) : null}
                          </div>
                        </td>
                        <td className="logs-ua-cell">
                          {row.user_agent ? (
                            <button
                              className="logs-target-link logs-ua-text"
                              onClick={(e) => {
                                e.stopPropagation();
                                setHoverPreview(null);
                                setFilterToken("ua", row.user_agent);
                              }}
                              onMouseEnter={(e) => showCellPreview(e, `User-Agent #${row.id}`, row.user_agent)}
                              onMouseLeave={() => setHoverPreview(null)}
                              title={`${row.user_agent} (click to filter by User-Agent)`}
                              type="button"
                            >
                              {row.user_agent}
                            </button>
                          ) : (
                            <span className="logs-preview-empty">-</span>
                          )}
                        </td>
                        <td className="logs-preview-cell">
                          {reqSummary ? (
                            <button
                              className="logs-preview-btn"
                              onClick={(e) => {
                                e.stopPropagation();
                                setHoverPreview(null);
                                void openDetailById(row.id, "request");
                              }}
                              onMouseEnter={(e) => showCellPreview(e, `Request #${row.id}`, reqSummary)}
                              onMouseLeave={() => setHoverPreview(null)}
                              type="button"
                            >
                              {reqSummary}
                            </button>
                          ) : (
                            <span className="logs-preview-empty">-</span>
                          )}
                        </td>
                        <td className="logs-preview-cell">
                          {respSummary ? (
                            <button
                              className="logs-preview-btn"
                              onClick={(e) => {
                                e.stopPropagation();
                                setHoverPreview(null);
                                void openDetailById(row.id, "response");
                              }}
                              onMouseEnter={(e) => showCellPreview(e, `Response #${row.id}`, respSummary)}
                              onMouseLeave={() => setHoverPreview(null)}
                              type="button"
                            >
                              {respSummary}
                            </button>
                          ) : (
                            <span className="logs-preview-empty">-</span>
                          )}
                        </td>
                        <td>
                          <button
                            className="logs-target-link"
                            onClick={(e) => {
                              e.stopPropagation();
                              setFilterToken("status", row.status);
                            }}
                            title="Filter by this status"
                            type="button"
                          >
                            <span className={`logs-status-text ${statusClassName(row.status)}`}>
                              {row.status}
                            </span>
                          </button>
                        </td>
                        <td className="mono-num">{formatDuration(row.duration_ms, row.status)}</td>
                        <td>
                          <button
                            className="logs-target-link"
                            onClick={(e) => {
                              e.stopPropagation();
                              setFilterToken("server", row.server_name);
                            }}
                            title="Filter by this server"
                            type="button"
                          >
                            {targetLabel}
                          </button>
                        </td>
                        <td>
                          <button
                            className="secondary-action logs-more-btn"
                            onClick={(e) => {
                              e.stopPropagation();
                              setHoverPreview(null);
                              void openDetailById(row.id);
                            }}
                            type="button"
                          >
                            Details
                          </button>
                        </td>
                      </tr>
                    );
                  })
                )}
              </tbody>
            </table>
          </div>

          {/* Pagination Footer */}
          <div className="logs-pagination">
            <div className="logs-pagination-meta">
              <span>
                {logData
                  ? `Showing ${logData.items.length} of ${logData.total.toLocaleString()} records`
                  : "0 records"}
              </span>
              <select
                aria-label="Rows per page"
                className="table-filter compact-select logs-pagesize-select"
                onChange={(e) => {
                  setPageSize(Number(e.target.value));
                  setPage(1);
                }}
                value={pageSize}
              >
                <option value={25}>25 / page</option>
                <option value={50}>50 / page</option>
                <option value={100}>100 / page</option>
                <option value={200}>200 / page</option>
              </select>
            </div>
            <div className="logs-pagination-controls">
              <button
                className="secondary-action logs-compact-btn"
                disabled={page <= 1 || logsLoading}
                onClick={() => setPage(1)}
                type="button"
              >
                First
              </button>
              <button
                className="secondary-action logs-compact-btn"
                disabled={page <= 1 || logsLoading}
                onClick={() => setPage((p) => Math.max(1, p - 1))}
                type="button"
              >
                Prev
              </button>
              <span className="mono-num logs-page-indicator">
                Page {logData?.page ?? page} / {logData?.total_pages ?? 1}
              </span>
              <button
                className="secondary-action logs-compact-btn"
                disabled={!logData || page >= logData.total_pages || logsLoading}
                onClick={() => setPage((p) => p + 1)}
                type="button"
              >
                Next
              </button>
              <button
                className="secondary-action logs-compact-btn"
                disabled={!logData || page >= logData.total_pages || logsLoading}
                onClick={() => logData && setPage(logData.total_pages)}
                type="button"
              >
                Last
              </button>
            </div>
          </div>
        </div>
      ) : null}

      {/* TAB 2: SESSION */}
      {activeTab === "session" ? (
        <div className="logs-sessions-pane">
          <div className="logs-section-head">
            <div>
              <h3>Inbound Client Sessions</h3>
              <p className="table-secondary">
                Downstream AI clients observed via Streamable HTTP and SSE endpoints.
              </p>
            </div>
            <button
              className="secondary-action logs-compact-btn"
              disabled={sessionsLoading}
              onClick={() => void fetchSessions()}
              type="button"
            >
              {sessionsLoading ? "Refreshing..." : "Refresh"}
            </button>
          </div>

          <div className="logs-subtable-wrap">
            <table className="data-table compact-table">
              <thead>
                <tr>
                  <th>Client</th>
                  <th>IP &amp; User-Agent</th>
                  <th>Endpoint</th>
                  <th>Transport</th>
                  <th>Calls / Errors</th>
                  <th>Last Active</th>
                  <th>Actions</th>
                </tr>
              </thead>
              <tbody>
                {!sessionsData || sessionsData.inbound_sessions.length === 0 ? (
                  <tr>
                    <td colSpan={7} className="logs-empty-cell">
                      No inbound MCP client sessions tracked since startup.
                    </td>
                  </tr>
                ) : (
                  sessionsData.inbound_sessions.map((sess) => (
                    <tr key={sess.session_id}>
                      <td>
                        <div className="table-primary">
                          {sess.client_name}
                          {sess.client_version ? ` ${sess.client_version}` : ""}
                        </div>
                        <code className="table-secondary">{sess.session_id.slice(0, 24)}</code>
                      </td>
                      <td>
                        <div>
                          <code>{sess.client_ip || "-"}</code>
                        </div>
                        <div className="table-secondary" title={sess.user_agent}>
                          {sess.user_agent ? sess.user_agent.slice(0, 42) : "-"}
                        </div>
                      </td>
                      <td>
                        <code>{sess.endpoint || "/mcp"}</code>
                      </td>
                      <td>
                        <code>{sess.transport || "streamable_http"}</code>
                      </td>
                      <td className="mono-num">
                        <strong>{sess.call_count}</strong>
                        {sess.error_count > 0 ? (
                          <span className="log-status-error"> / {sess.error_count} err</span>
                        ) : (
                          <span className="table-secondary"> / 0 err</span>
                        )}
                      </td>
                      <td className="mono-num" title={formatFullTime(sess.last_active_at)}>
                        {formatRelative(sess.last_active_at)}
                      </td>
                      <td>
                        <button
                          className="secondary-action logs-compact-btn"
                          onClick={() => {
                            setActiveArchive(null);
                            setSearchInput(
                              sess.session_id && !sess.session_id.includes("|")
                                ? formatFilterToken("session", sess.session_id)
                                : formatFilterToken("client", sess.client_name),
                            );
                            setActiveTab("calls");
                          }}
                          type="button"
                        >
                          View Calls
                        </button>
                      </td>
                    </tr>
                  ))
                )}
              </tbody>
            </table>
          </div>

          <div className="logs-section-head" style={{ marginTop: 18 }}>
            <div>
              <h3>Upstream Stateful Sessions</h3>
              <p className="table-secondary">
                Active persistent connections managed by SessionManager. Invalidate to force a clean reconnect.
              </p>
            </div>
          </div>

          <div className="logs-subtable-wrap">
            <table className="data-table compact-table">
              <thead>
                <tr>
                  <th>Server</th>
                  <th>Transport</th>
                  <th>Created At</th>
                  <th>Last Used</th>
                  <th>Status</th>
                  <th>Action</th>
                </tr>
              </thead>
              <tbody>
                {!sessionsData || sessionsData.upstream_sessions.length === 0 ? (
                  <tr>
                    <td colSpan={6} className="logs-empty-cell">
                      No active stateful upstream sessions right now.
                    </td>
                  </tr>
                ) : (
                  sessionsData.upstream_sessions.map((up) => (
                    <tr key={up.server_name}>
                      <td className="table-primary">{up.server_name}</td>
                      <td>
                        <code>{up.transport || "unknown"}</code>
                      </td>
                      <td className="mono-num">{formatFullTime(up.created_at)}</td>
                      <td className="mono-num" title={formatFullTime(up.last_used_at)}>
                        {formatRelative(up.last_used_at)}
                      </td>
                      <td>
                        <span className="logs-status-text log-status-success">{up.status}</span>
                      </td>
                      <td>
                        <button
                          className="danger-action logs-compact-btn"
                          onClick={() => void handleInvalidateUpstream(up.server_name)}
                          type="button"
                        >
                          Invalidate
                        </button>
                      </td>
                    </tr>
                  ))
                )}
              </tbody>
            </table>
          </div>
        </div>
      ) : null}

      {/* TAB 3: ARCHIVES (Parquet + Zstd) */}
      {activeTab === "archives" ? (
        <div className="logs-archives-pane">
          <div className="logs-section-head">
            <div>
              <h3>Parquet + Zstd Cold Archives</h3>
              <p className="table-secondary">
                {archivesData
                  ? `Hot DB: ${archivesData.hot_row_count.toLocaleString()} / ${archivesData.max_hot_rows.toLocaleString()} rows · ${archivesData.total_archives} archive files (${archivesData.total_archived_rows.toLocaleString()} rows, ${formatBytes(archivesData.total_size_bytes)})`
                  : "Loading archive summary..."}
              </p>
            </div>
            <div className="toolbar-cluster">
              <button
                className="secondary-action logs-compact-btn"
                disabled={archivesLoading}
                onClick={() => void fetchArchives()}
                type="button"
              >
                Refresh
              </button>
              <button
                className="primary-action logs-compact-btn"
                disabled={rollingArchive || (archivesData?.hot_row_count ?? 0) === 0}
                onClick={() => void handleRollArchive()}
                type="button"
              >
                {rollingArchive ? "Archiving..." : "Archive Hot Logs Now"}
              </button>
            </div>
          </div>

          <div className="logs-subtable-wrap">
            <table className="data-table compact-table">
              <thead>
                <tr>
                  <th>Archive File</th>
                  <th>ID Range (L1 Index)</th>
                  <th>Time Range</th>
                  <th>Rows / Groups</th>
                  <th>Size (Zstd)</th>
                  <th>Actions</th>
                </tr>
              </thead>
              <tbody>
                {!archivesData || archivesData.archives.length === 0 ? (
                  <tr>
                    <td colSpan={6} className="logs-empty-cell">
                      No Parquet archives yet. Hot logs automatically roll to Parquet + Zstd when exceeding{" "}
                      {archivesData?.max_hot_rows.toLocaleString() ?? "20,000"} rows, or click &quot;Archive Hot
                      Logs Now&quot;.
                    </td>
                  </tr>
                ) : (
                  archivesData.archives.map((file) => {
                    const ratio =
                      file.raw_bytes_total > 0 && file.file_size_bytes > 0
                        ? `${(file.raw_bytes_total / file.file_size_bytes).toFixed(1)}x`
                        : "";
                    return (
                      <tr key={file.file_name}>
                        <td>
                          <code className="table-primary">{file.file_name}</code>
                        </td>
                        <td className="mono-num">
                          #{file.min_log_id} – #{file.max_log_id}
                        </td>
                        <td className="mono-num">
                          <div>{formatFullTime(file.min_started_at)}</div>
                          <div className="table-secondary">→ {formatFullTime(file.max_started_at)}</div>
                        </td>
                        <td className="mono-num">
                          <strong>{file.row_count.toLocaleString()}</strong>
                          <span className="table-secondary"> ({file.row_group_count} RG)</span>
                        </td>
                        <td className="mono-num">
                          <strong>{formatBytes(file.file_size_bytes)}</strong>
                          {ratio ? <span className="table-secondary"> ({ratio})</span> : null}
                        </td>
                        <td>
                          <div className="row-actions">
                            <button
                              className="secondary-action logs-compact-btn"
                              onClick={() => {
                                setActiveArchive(file.file_name);
                                setPage(1);
                                setActiveTab("calls");
                              }}
                              type="button"
                            >
                              Browse Pages
                            </button>
                            <a
                              className="secondary-action logs-compact-btn"
                              href={api.archiveDownloadUrl(file.file_name)}
                              download={file.file_name}
                            >
                              Download
                            </a>
                            <button
                              className="danger-action logs-compact-btn"
                              onClick={() => void handleDeleteArchive(file)}
                              type="button"
                            >
                              Delete
                            </button>
                          </div>
                        </td>
                      </tr>
                    );
                  })
                )}
              </tbody>
            </table>
          </div>
        </div>
      ) : null}

      {/* SLIDE-OVER DETAIL INSPECTOR DRAWER */}
      {drawerOpen ? (
        <div className="logs-drawer-backdrop" onClick={() => setDrawerOpen(false)}>
          <aside
            aria-label="Tool call detail inspector"
            className="logs-drawer"
            onClick={(e) => e.stopPropagation()}
          >
            <div className="logs-drawer-head">
              <div>
                <div className="logs-drawer-title-row">
                  <span className="logs-id-tag">#{selectedId}</span>
                  <h3>{detail?.tool_name ?? "Loading..."}</h3>
                  {detail ? (
                    <span className={`logs-status-text ${statusClassName(detail.status)}`}>
                      {detail.status}
                    </span>
                  ) : null}
                </div>
                {detail ? (
                  <p className="table-secondary">
                    {detail.group_name ? `${detail.group_name} / ` : ""}
                    {detail.server_name} · {formatFullTime(detail.started_at)} ·{" "}
                    {detail.source === "archive" ? `Archive (${detail.archive_file})` : "Hot DB"}
                  </p>
                ) : null}
              </div>
              <button
                aria-label="Close detail drawer"
                className="secondary-action logs-compact-btn"
                onClick={() => setDrawerOpen(false)}
                type="button"
              >
                Close (Esc)
              </button>
            </div>

            <div className="logs-drawer-tabs">
              <button
                className={`logs-tab ${drawerTab === "overview" ? "is-active" : ""}`}
                onClick={() => setDrawerTab("overview")}
                type="button"
              >
                Overview &amp; Network
              </button>
              <button
                className={`logs-tab ${drawerTab === "request" ? "is-active" : ""}`}
                onClick={() => setDrawerTab("request")}
                type="button"
              >
                Request ({formatBytes(detail?.request_bytes)})
              </button>
              <button
                className={`logs-tab ${drawerTab === "response" ? "is-active" : ""}`}
                onClick={() => setDrawerTab("response")}
                type="button"
              >
                Response ({formatBytes(detail?.response_bytes)})
              </button>
            </div>

            <div className="logs-drawer-body">
              {detailLoading ? (
                <p className="table-secondary">Loading full call record...</p>
              ) : detailError ? (
                <div className="feedback-banner feedback-error">
                  <strong>Lookup failed</strong>
                  <span>{detailError}</span>
                </div>
              ) : detail ? (
                <>
                  {drawerTab === "overview" ? (
                    <div className="logs-drawer-overview">
                      {detail.error_message ? (
                        <div className="feedback-banner feedback-error">
                          <strong>{detail.error_code || "Error"}</strong>
                          <span>{detail.error_message}</span>
                        </div>
                      ) : null}

                      <div className="logs-timing-box">
                        <div className="logs-timing-row">
                          <span>Total Duration</span>
                          <strong className="mono-num">{formatDuration(detail.duration_ms, detail.status)}</strong>
                        </div>
                        <div className="logs-timing-bar">
                          <div
                            className="logs-timing-gateway"
                            style={{
                              width: `${
                                detail.duration_ms > 0
                                  ? Math.min(100, Math.round((detail.gateway_ms / detail.duration_ms) * 100))
                                  : 100
                              }%`,
                            }}
                            title={`Gateway overhead: ${detail.gateway_ms} ms`}
                          />
                          <div
                            className="logs-timing-upstream"
                            style={{
                              width: `${
                                detail.duration_ms > 0
                                  ? Math.min(100, Math.round((detail.upstream_ms / detail.duration_ms) * 100))
                                  : 0
                              }%`,
                            }}
                            title={`Upstream execution: ${detail.upstream_ms} ms`}
                          />
                        </div>
                        <div className="logs-timing-legend mono-num">
                          <span>Gateway: {detail.gateway_ms} ms</span>
                          <span>Upstream: {detail.upstream_ms} ms</span>
                        </div>
                      </div>

                      <dl className="logs-meta-grid">
                        <div>
                          <dt>Client IP</dt>
                          <dd>
                            <code>{detail.client_ip || "-"}</code>
                          </dd>
                        </div>
                        <div>
                          <dt>Remote Addr</dt>
                          <dd>
                            <code>{detail.remote_addr || "-"}</code>
                          </dd>
                        </div>
                        <div>
                          <dt>X-Forwarded-For</dt>
                          <dd>
                            <code>{detail.forwarded_for || "-"}</code>
                          </dd>
                        </div>
                        <div>
                          <dt>Client</dt>
                          <dd>
                            {detail.client_name} {detail.client_version}
                          </dd>
                        </div>
                        <div>
                          <dt>User-Agent</dt>
                          <dd>
                            <code>{detail.user_agent || "-"}</code>
                          </dd>
                        </div>
                        <div>
                          <dt>Endpoint</dt>
                          <dd>
                            <code>{detail.endpoint || "-"}</code>
                          </dd>
                        </div>
                        <div>
                          <dt>Session ID</dt>
                          <dd className="detail-copy-row">
                            <code>{detail.session_id || "-"}</code>
                            {detail.session_id ? (
                              <CopyButton ariaLabel="Copy session id" value={detail.session_id} />
                            ) : null}
                          </dd>
                        </div>
                        <div>
                          <dt>JSON-RPC ID / Kind</dt>
                          <dd>
                            <code>
                              {detail.jsonrpc_id || "-"} · {detail.call_kind} ({detail.transport || "-"})
                            </code>
                          </dd>
                        </div>
                        <div>
                          <dt>Canonical Tool</dt>
                          <dd>
                            <code>{detail.canonical_name || detail.tool_name}</code>
                          </dd>
                        </div>
                        <div>
                          <dt>Payload Truncated</dt>
                          <dd>{detail.truncated ? "Yes (capped at max payload limit)" : "No"}</dd>
                        </div>
                      </dl>

                      <div className="logs-overview-payloads">
                        <div className="logs-overview-card">
                          <div className="logs-overview-card-head">
                            <strong>Request Preview ({formatBytes(detail.request_bytes)})</strong>
                            <button
                              className="secondary-action logs-compact-btn"
                              onClick={() => setDrawerTab("request")}
                              type="button"
                            >
                              Full Request
                            </button>
                          </div>
                          {renderModelRequestBlocks(true)}
                        </div>

                        <div className="logs-overview-card">
                          <div className="logs-overview-card-head">
                            <strong>Response Preview ({formatBytes(detail.response_bytes)})</strong>
                            <button
                              className="secondary-action logs-compact-btn"
                              onClick={() => setDrawerTab("response")}
                              type="button"
                            >
                              Full Response
                            </button>
                          </div>
                          {renderModelResponseBlocks(true)}
                        </div>
                      </div>

                      {detail.headers && Object.keys(detail.headers).length > 0 ? (
                        <details className="logs-headers-details">
                          <summary>Inbound HTTP Headers (Sanitized, {Object.keys(detail.headers).length})</summary>
                          <dl className="logs-headers-list">
                            {Object.entries(detail.headers).map(([k, v]) => (
                              <div key={k}>
                                <dt>{k}</dt>
                                <dd>
                                  <code>{v}</code>
                                </dd>
                              </div>
                            ))}
                          </dl>
                        </details>
                      ) : null}
                    </div>
                  ) : null}

                  {drawerTab === "request" ? (
                    <div className="logs-raw-pane">
                      <div className="logs-raw-actions">
                        <div className="toolbar-cluster">
                          <div className="logs-view-toggle" role="group" aria-label="Request view mode">
                            <button
                              aria-pressed={payloadViewMode === "model"}
                              className={`logs-view-toggle-btn ${payloadViewMode === "model" ? "is-active" : ""}`}
                              onClick={() => setPayloadViewMode("model")}
                              type="button"
                            >
                              Model View
                            </button>
                            <button
                              aria-pressed={payloadViewMode === "raw"}
                              className={`logs-view-toggle-btn ${payloadViewMode === "raw" ? "is-active" : ""}`}
                              onClick={() => setPayloadViewMode("raw")}
                              type="button"
                            >
                              Raw JSON
                            </button>
                          </div>
                          <span className="table-secondary">
                            Raw size: {formatBytes(detail.request_bytes)}
                            {detail.truncated ? " · truncated" : ""}
                          </span>
                        </div>
                        <div className="toolbar-cluster">
                          <CopyButton ariaLabel="Copy raw request" value={detail.request_raw ?? ""} />
                          <button
                            className="secondary-action logs-compact-btn"
                            onClick={() =>
                              downloadTextFile(`call_${detail.id}_request.json`, reqFormatted.text)
                            }
                            type="button"
                          >
                            Download JSON
                          </button>
                        </div>
                      </div>
                      {payloadViewMode === "model" ? (
                        renderModelRequestBlocks(false)
                      ) : (
                        <>
                          <pre className="logs-raw-code">
                            {reqFormatted.isLarge && !showFullLargePayload
                              ? `${reqFormatted.text.slice(0, 16000)}\n\n... (preview truncated for browser performance; click Expand All or Download JSON)`
                              : reqFormatted.text}
                          </pre>
                          {reqFormatted.isLarge && !showFullLargePayload ? (
                            <button
                              className="secondary-action logs-compact-btn"
                              onClick={() => setShowFullLargePayload(true)}
                              type="button"
                            >
                              Expand Full Payload
                            </button>
                          ) : null}
                        </>
                      )}
                    </div>
                  ) : null}

                  {drawerTab === "response" ? (
                    <div className="logs-raw-pane">
                      <div className="logs-raw-actions">
                        <div className="toolbar-cluster">
                          <div className="logs-view-toggle" role="group" aria-label="Response view mode">
                            <button
                              aria-pressed={payloadViewMode === "model"}
                              className={`logs-view-toggle-btn ${payloadViewMode === "model" ? "is-active" : ""}`}
                              onClick={() => setPayloadViewMode("model")}
                              type="button"
                            >
                              Model View
                            </button>
                            <button
                              aria-pressed={payloadViewMode === "raw"}
                              className={`logs-view-toggle-btn ${payloadViewMode === "raw" ? "is-active" : ""}`}
                              onClick={() => setPayloadViewMode("raw")}
                              type="button"
                            >
                              Raw JSON
                            </button>
                          </div>
                          <span className="table-secondary">
                            Raw size: {formatBytes(detail.response_bytes)}
                            {detail.truncated ? " · truncated" : ""}
                          </span>
                        </div>
                        <div className="toolbar-cluster">
                          <CopyButton ariaLabel="Copy raw response" value={detail.response_raw ?? ""} />
                          <button
                            className="secondary-action logs-compact-btn"
                            onClick={() =>
                              downloadTextFile(`call_${detail.id}_response.json`, respFormatted.text)
                            }
                            type="button"
                          >
                            Download JSON
                          </button>
                        </div>
                      </div>
                      {payloadViewMode === "model" ? (
                        renderModelResponseBlocks(false)
                      ) : (
                        <>
                          <pre className="logs-raw-code">
                            {respFormatted.isLarge && !showFullLargePayload
                              ? `${respFormatted.text.slice(0, 16000)}\n\n... (preview truncated for browser performance; click Expand All or Download JSON)`
                              : respFormatted.text}
                          </pre>
                          {respFormatted.isLarge && !showFullLargePayload ? (
                            <button
                              className="secondary-action logs-compact-btn"
                              onClick={() => setShowFullLargePayload(true)}
                              type="button"
                            >
                              Expand Full Payload
                            </button>
                          ) : null}
                        </>
                      )}
                    </div>
                  ) : null}
                </>
              ) : null}
            </div>
          </aside>
        </div>
      ) : null}

      {hoverPreview ? (
        <div
          className="logs-hover-preview"
          style={{ top: hoverPreview.top, left: hoverPreview.left }}
        >
          <div className="logs-hover-preview-head">{hoverPreview.label}</div>
          <pre>{hoverPreview.text}</pre>
        </div>
      ) : null}

      {lightboxImage ? (
        <div
          aria-label={lightboxImage.label}
          aria-modal="true"
          className="logs-lightbox-backdrop"
          onClick={() => setLightboxImage(null)}
          role="dialog"
        >
          <div className="logs-lightbox-dialog" onClick={(e) => e.stopPropagation()}>
            <div className="logs-lightbox-header">
              <div className="logs-lightbox-title">
                <span>{lightboxImage.label}</span>
                <span className="logs-lightbox-meta">
                  {lightboxImage.mimeType}
                  {lightboxImage.naturalWidth && lightboxImage.naturalHeight
                    ? ` · ${lightboxImage.naturalWidth}×${lightboxImage.naturalHeight}`
                    : ""}
                  {` · ~${formatBytes(lightboxImage.approxBytes)}`}
                </span>
              </div>
              <div className="logs-lightbox-actions">
                <button
                  className="logs-lightbox-btn"
                  onClick={() =>
                    setLightboxImage((prev) => (prev ? { ...prev, zoomed: !prev.zoomed } : null))
                  }
                  type="button"
                >
                  {lightboxImage.zoomed ? "Fit to Screen" : "100% Original"}
                </button>
                <button
                  className="logs-lightbox-btn"
                  onClick={() => {
                    void fetch(lightboxImage.src)
                      .then((res) => res.blob())
                      .then((blob) => {
                        const blobUrl = URL.createObjectURL(blob);
                        window.open(blobUrl, "_blank", "noopener,noreferrer");
                        window.setTimeout(() => URL.revokeObjectURL(blobUrl), 60_000);
                      });
                  }}
                  type="button"
                >
                  Open in Tab
                </button>
                <button
                  className="logs-lightbox-btn"
                  onClick={() =>
                    downloadDataUrl(
                      `call_${detail?.id ?? "image"}.${mimeToExtension(lightboxImage.mimeType)}`,
                      lightboxImage.src,
                    )
                  }
                  type="button"
                >
                  Download
                </button>
                <button
                  className="logs-lightbox-btn"
                  onClick={() => setLightboxImage(null)}
                  type="button"
                >
                  Close (Esc)
                </button>
              </div>
            </div>
            <div
              className={`logs-lightbox-stage ${lightboxImage.zoomed ? "is-zoomed" : ""}`}
              onClick={() => setLightboxImage(null)}
            >
              <img
                alt={lightboxImage.label}
                className={`logs-lightbox-img ${lightboxImage.zoomed ? "is-zoomed" : ""}`}
                onClick={(e) => {
                  e.stopPropagation();
                  setLightboxImage((prev) => (prev ? { ...prev, zoomed: !prev.zoomed } : null));
                }}
                onLoad={(e) => {
                  const img = e.currentTarget;
                  setLightboxImage((prev) =>
                    prev && prev.src === lightboxImage.src
                      ? { ...prev, naturalWidth: img.naturalWidth, naturalHeight: img.naturalHeight }
                      : prev,
                  );
                }}
                src={lightboxImage.src}
                title={lightboxImage.zoomed ? "Click to fit to screen" : "Click to zoom to 100%"}
              />
            </div>
          </div>
        </div>
      ) : null}
    </section>
  );
}
