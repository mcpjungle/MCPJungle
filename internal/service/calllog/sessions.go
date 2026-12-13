package calllog

import (
	"sort"
	"sync"
	"time"

	"github.com/mcpjungle/mcpjungle/pkg/types"
)

const maxTrackedInboundSessions = 500

type cachedClientIdentity struct {
	ClientName    string
	ClientVersion string
	UpdatedAt     time.Time
}

// InboundSessionTracker keeps a bounded in-memory view of downstream AI client sessions
// and caches MCP initialize clientInfo keyed by session ID.
type InboundSessionTracker struct {
	mu          sync.RWMutex
	sessions    map[string]*types.DashboardInboundSession
	clientIdent map[string]cachedClientIdentity
}

func NewInboundSessionTracker() *InboundSessionTracker {
	return &InboundSessionTracker{
		sessions:    make(map[string]*types.DashboardInboundSession),
		clientIdent: make(map[string]cachedClientIdentity),
	}
}

// RememberClientInfo associates clientInfo from an MCP initialize handshake with a session ID.
func (t *InboundSessionTracker) RememberClientInfo(sessionID, name, version string) {
	if sessionID == "" || name == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.clientIdent[sessionID] = cachedClientIdentity{
		ClientName:    name,
		ClientVersion: version,
		UpdatedAt:     time.Now(),
	}
	if sess, ok := t.sessions[sessionID]; ok {
		sess.ClientName = name
		if version != "" {
			sess.ClientVersion = version
		}
		sess.LastActiveAt = time.Now()
	}
	if len(t.clientIdent) > maxTrackedInboundSessions*2 {
		t.evictOldClientIdentLocked()
	}
}

// LookupClientInfo retrieves cached clientInfo for a session ID.
func (t *InboundSessionTracker) LookupClientInfo(sessionID string) (string, string) {
	if sessionID == "" {
		return "", ""
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	if ident, ok := t.clientIdent[sessionID]; ok {
		return ident.ClientName, ident.ClientVersion
	}
	return "", ""
}

// TouchSession records initialize or non-tool traffic so active sessions appear immediately.
func (t *InboundSessionTracker) TouchSession(meta RequestMeta) {
	key := sessionTrackingKey(meta)
	if key == "" {
		return
	}
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	sess, ok := t.sessions[key]
	if !ok {
		sess = &types.DashboardInboundSession{
			SessionID:     meta.SessionID,
			ClientName:    fallbackClientName(meta),
			ClientVersion: meta.ClientVersion,
			ClientIP:      meta.ClientIP,
			UserAgent:     meta.UserAgent,
			Endpoint:      meta.Endpoint,
			GroupName:     meta.GroupName,
			Transport:     meta.Transport,
			FirstSeenAt:   now,
			LastActiveAt:  now,
		}
		if sess.SessionID == "" {
			sess.SessionID = key
		}
		t.sessions[key] = sess
		t.evictIfFullLocked()
		return
	}
	updateSessionFields(sess, meta, now)
}

// RecordCall increments call/error counters for the matching inbound session.
func (t *InboundSessionTracker) RecordCall(meta RequestMeta, isStart bool, isErr bool) {
	key := sessionTrackingKey(meta)
	if key == "" {
		return
	}
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()

	sess, ok := t.sessions[key]
	if !ok {
		sess = &types.DashboardInboundSession{
			SessionID:     meta.SessionID,
			ClientName:    fallbackClientName(meta),
			ClientVersion: meta.ClientVersion,
			ClientIP:      meta.ClientIP,
			UserAgent:     meta.UserAgent,
			Endpoint:      meta.Endpoint,
			GroupName:     meta.GroupName,
			Transport:     meta.Transport,
			FirstSeenAt:   now,
			LastActiveAt:  now,
		}
		if sess.SessionID == "" {
			sess.SessionID = key
		}
		t.sessions[key] = sess
		t.evictIfFullLocked()
	} else {
		updateSessionFields(sess, meta, now)
	}

	if isStart {
		sess.CallCount++
	}
	if isErr {
		sess.ErrorCount++
	}
}

// List returns tracked inbound sessions ordered by most recently active first.
func (t *InboundSessionTracker) List() []types.DashboardInboundSession {
	t.mu.RLock()
	defer t.mu.RUnlock()

	out := make([]types.DashboardInboundSession, 0, len(t.sessions))
	for _, s := range t.sessions {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].LastActiveAt.After(out[j].LastActiveAt)
	})
	return out
}

func sessionTrackingKey(meta RequestMeta) string {
	if meta.SessionID != "" {
		return meta.SessionID
	}
	if meta.ClientIP != "" || meta.Endpoint != "" || meta.ClientName != "" {
		return meta.ClientIP + "|" + meta.Endpoint + "|" + fallbackClientName(meta)
	}
	return ""
}

func fallbackClientName(meta RequestMeta) string {
	if meta.ClientName != "" {
		return meta.ClientName
	}
	if meta.GroupName != "" {
		return "group:" + meta.GroupName
	}
	if meta.Endpoint != "" {
		return meta.Endpoint
	}
	return "mcp-client"
}

func updateSessionFields(sess *types.DashboardInboundSession, meta RequestMeta, now time.Time) {
	sess.LastActiveAt = now
	if meta.ClientName != "" {
		sess.ClientName = meta.ClientName
	}
	if meta.ClientVersion != "" {
		sess.ClientVersion = meta.ClientVersion
	}
	if meta.ClientIP != "" {
		sess.ClientIP = meta.ClientIP
	}
	if meta.UserAgent != "" {
		sess.UserAgent = meta.UserAgent
	}
	if meta.Endpoint != "" {
		sess.Endpoint = meta.Endpoint
	}
	if meta.GroupName != "" {
		sess.GroupName = meta.GroupName
	}
	if meta.Transport != "" {
		sess.Transport = meta.Transport
	}
}

func (t *InboundSessionTracker) evictIfFullLocked() {
	if len(t.sessions) <= maxTrackedInboundSessions {
		return
	}
	var oldestKey string
	var oldestTime time.Time
	first := true
	for k, s := range t.sessions {
		if first || s.LastActiveAt.Before(oldestTime) {
			first = false
			oldestKey = k
			oldestTime = s.LastActiveAt
		}
	}
	if oldestKey != "" {
		delete(t.sessions, oldestKey)
	}
}

func (t *InboundSessionTracker) evictOldClientIdentLocked() {
	cutoff := time.Now().Add(-24 * time.Hour)
	for k, v := range t.clientIdent {
		if v.UpdatedAt.Before(cutoff) {
			delete(t.clientIdent, k)
		}
	}
}
