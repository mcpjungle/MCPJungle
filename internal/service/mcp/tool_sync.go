package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"reflect"
	"sync"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mcpjungle/mcpjungle/internal/model"
	"github.com/mcpjungle/mcpjungle/pkg/types"
	"gorm.io/gorm"
)

// toolSyncChange is an upstream tool definition that the registry has to store.
// definition carries the name the upstream gives the tool; proxy is the same
// definition under its canonical name, ready for the proxies.
type toolSyncChange struct {
	definition model.Tool
	proxy      mcp.Tool
}

// toolSyncUpdate pairs a changed upstream definition with the registered tool it replaces.
type toolSyncUpdate struct {
	toolSyncChange
	existing *model.Tool
}

// toolSyncDiff is the difference between the tools registered for a server
// and the tools its upstream exposes right now.
type toolSyncDiff struct {
	added   []toolSyncChange
	updated []toolSyncUpdate
	removed []model.Tool
}

func (m *MCPService) serverSyncLock(serverName string) *sync.Mutex {
	val, _ := m.serverSyncLocks.LoadOrStore(serverName, &sync.Mutex{})
	return val.(*sync.Mutex)
}

// SyncServerTools reads the current tool list of an MCP server from its upstream
// and brings the registry in line with it: tools new upstream are registered,
// tools whose definition changed are refreshed, and tools gone upstream are removed.
// The enabled state of existing tools is kept. The server record is only touched
// to record when its tools were last read, and its prompts and resources are left alone.
func (m *MCPService) SyncServerTools(ctx context.Context, name string) (*types.ToolSyncResult, error) {
	if err := validateServerName(name); err != nil {
		return nil, err
	}
	server, err := m.GetMcpServer(name)
	if err != nil {
		return nil, fmt.Errorf("failed to get MCP server %s from DB: %w", name, err)
	}

	// Serialize concurrent syncs of the same server while allowing different servers
	// to query their upstreams concurrently.
	srvMu := m.serverSyncLock(server.Name)
	srvMu.Lock()
	defer srvMu.Unlock()

	// Read what the server exposes right now.
	upstreamTools, err := m.listUpstreamTools(ctx, server)
	if err != nil {
		return nil, err
	}

	m.toolSyncMu.Lock()
	defer m.toolSyncMu.Unlock()

	// Load what the registry currently holds for the server.
	var registered []model.Tool
	if err := m.db.Where("server_id = ?", server.ID).Find(&registered).Error; err != nil {
		return nil, fmt.Errorf("failed to get tools for server %s from DB: %w", name, err)
	}

	// Work out the difference between the two and store it.
	diff, err := diffToolSync(registered, upstreamTools, server.Name)
	if err != nil {
		return nil, err
	}
	if err := m.applyToolSync(server, diff); err != nil {
		return nil, err
	}

	if len(diff.added)+len(diff.updated)+len(diff.removed) > 0 {
		log.Printf(
			"[INFO] synced tools of MCP server %s: %d added, %d updated, %d removed",
			server.Name, len(diff.added), len(diff.updated), len(diff.removed),
		)
	}
	return newToolSyncResult(server.Name, diff), nil
}

func (m *MCPService) listUpstreamTools(ctx context.Context, server *model.McpServer) ([]mcp.Tool, error) {
	// A sync holds the sync lock until the server has answered, so the read gets
	// the same time limit as connecting to the server.
	ctx, cancel := context.WithTimeout(ctx, time.Duration(m.mcpServerInitReqTimeoutSec)*time.Second)
	defer cancel()

	session, err := m.getSession(ctx, server)
	if err != nil {
		return nil, err
	}
	defer session.closeIfApplicable()

	resp, err := session.client.ListTools(ctx, mcp.ListToolsRequest{})
	if err != nil {
		session.invalidateOnError(err)
		return nil, fmt.Errorf("failed to fetch tools from MCP server %s: %w", server.Name, err)
	}
	return resp.Tools, nil
}

// diffToolSync compares the registered tools of a server with its upstream tools
// by name. Upstream tools that share a name are kept once, the first time they appear.
func diffToolSync(registered []model.Tool, upstreamTools []mcp.Tool, serverName string) (*toolSyncDiff, error) {
	registeredByName := make(map[string]*model.Tool, len(registered))
	for i := range registered {
		registeredByName[registered[i].Name] = &registered[i]
	}

	diff := &toolSyncDiff{}
	seen := make(map[string]bool, len(upstreamTools))
	for _, upstreamTool := range upstreamTools {
		name := upstreamTool.GetName()
		if seen[name] {
			continue
		}
		seen[name] = true

		schema, err := json.Marshal(upstreamTool.InputSchema)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal input schema of tool %s__%s: %w", serverName, name, err)
		}
		annotations, err := json.Marshal(upstreamTool.Annotations)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal annotations of tool %s__%s: %w", serverName, name, err)
		}
		change := toolSyncChange{
			definition: model.Tool{
				Name:        name,
				Description: upstreamTool.Description,
				InputSchema: schema,
				Annotations: annotations,
			},
		}
		// the proxies identify a tool by its canonical name
		upstreamTool.Name = mergeServerToolNames(serverName, name)
		change.proxy = upstreamTool

		existing, isRegistered := registeredByName[name]
		switch {
		case !isRegistered:
			diff.added = append(diff.added, change)
		case toolDefinitionChanged(existing, change.definition):
			diff.updated = append(diff.updated, toolSyncUpdate{toolSyncChange: change, existing: existing})
		}
	}

	for i := range registered {
		if !seen[registered[i].Name] {
			diff.removed = append(diff.removed, registered[i])
		}
	}
	return diff, nil
}

// toolDefinitionChanged reports whether an upstream definition differs from the
// registered one in description, input schema or annotations.
func toolDefinitionChanged(existing *model.Tool, refreshed model.Tool) bool {
	return existing.Description != refreshed.Description ||
		!jsonEqual(existing.InputSchema, refreshed.InputSchema) ||
		!jsonEqual(existing.Annotations, refreshed.Annotations)
}

// jsonEqual compares two JSON documents by value. A document stored in the
// database can come back with another key order or whitespace, so its bytes
// alone do not tell whether the content changed.
func jsonEqual(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	var aValue, bValue any
	if json.Unmarshal(a, &aValue) != nil || json.Unmarshal(b, &bValue) != nil {
		return false
	}
	return reflect.DeepEqual(aValue, bValue)
}

// applyToolSync stores a sync in the database and, once that has committed,
// mirrors it into the proxies. The database is the source of truth, so a crash
// between the two steps is repaired by the proxy load on the next startup.
func (m *MCPService) applyToolSync(server *model.McpServer, diff *toolSyncDiff) error {
	err := m.db.Transaction(func(tx *gorm.DB) error {
		// Register the tools the server added.
		for _, addition := range diff.added {
			addition.definition.ServerID = server.ID
			if err := tx.Create(&addition.definition).Error; err != nil {
				return fmt.Errorf("failed to register tool %s: %w", addition.proxy.Name, err)
			}
			if !server.Enabled {
				// The enabled column defaults to true, so a tool discovered while
				// its server is disabled has to be disabled explicitly.
				if err := tx.Model(&addition.definition).Update("enabled", false).Error; err != nil {
					return fmt.Errorf("failed to disable tool %s: %w", addition.proxy.Name, err)
				}
			}
		}

		// Refresh the tools whose definition changed.
		for _, update := range diff.updated {
			if err := tx.Model(update.existing).Updates(map[string]any{
				"description":  update.definition.Description,
				"input_schema": update.definition.InputSchema,
				"annotations":  update.definition.Annotations,
			}).Error; err != nil {
				return fmt.Errorf("failed to update tool %s: %w", update.proxy.Name, err)
			}
		}

		// Remove the tools the server no longer provides.
		for i := range diff.removed {
			if err := tx.Unscoped().Delete(&diff.removed[i]).Error; err != nil {
				return fmt.Errorf("failed to remove tool %s__%s: %w", server.Name, diff.removed[i].Name, err)
			}
		}

		// Record when the server's tools were last read; the dashboard reports
		// this time as the moment the server's entities were last discovered.
		return tx.Model(server).Update("updated_at", time.Now()).Error
	})
	if err != nil {
		return err
	}

	// The registry is updated, so bring the proxies in line with it.
	m.publishToolSync(server, diff)
	return nil
}

// publishToolSync mirrors a committed sync into the proxies, the in-memory tool
// instances and the tool groups. Only exposed tools take part; a tool that is
// disabled itself, or belongs to a disabled server, exists in the database alone.
func (m *MCPService) publishToolSync(server *model.McpServer, diff *toolSyncDiff) {
	if !server.Enabled {
		return
	}
	for _, addition := range diff.added {
		m.exposeTool(server, addition.proxy)
	}
	for _, update := range diff.updated {
		if update.existing.Enabled {
			m.exposeTool(server, update.proxy)
		}
	}

	removed := make([]string, 0, len(diff.removed))
	for _, tool := range diff.removed {
		if tool.Enabled {
			removed = append(removed, mergeServerToolNames(server.Name, tool.Name))
		}
	}
	if len(removed) > 0 {
		m.unexposeTools(server, removed...)
	}
}

// exposeTool adds a tool to the proxy serving the server's transport and to the
// in-memory tool instances, then lets the tool groups pick it up.
func (m *MCPService) exposeTool(server *model.McpServer, tool mcp.Tool) {
	if server.Transport == types.TransportSSE {
		m.sseMcpProxyServer.AddTool(tool, m.MCPProxyToolCallHandler)
	} else {
		m.mcpProxyServer.AddTool(tool, m.MCPProxyToolCallHandler)
	}
	m.addToolInstance(tool)
	m.notifyToolAddition(tool.Name)
}

// unexposeTools removes tools from the proxy serving the server's transport, from
// the in-memory tool instances and from the tool groups.
func (m *MCPService) unexposeTools(server *model.McpServer, toolNames ...string) {
	if server.Transport == types.TransportSSE {
		m.sseMcpProxyServer.DeleteTools(toolNames...)
	} else {
		m.mcpProxyServer.DeleteTools(toolNames...)
	}
	m.deleteToolInstances(toolNames...)
	m.notifyToolDeletion(toolNames...)
}

func newToolSyncResult(serverName string, diff *toolSyncDiff) *types.ToolSyncResult {
	result := &types.ToolSyncResult{
		Name:         serverName,
		ToolsAdded:   []string{},
		ToolsUpdated: []string{},
		ToolsRemoved: []string{},
	}
	for _, addition := range diff.added {
		result.ToolsAdded = append(result.ToolsAdded, addition.proxy.Name)
	}
	for _, update := range diff.updated {
		result.ToolsUpdated = append(result.ToolsUpdated, update.proxy.Name)
	}
	for _, tool := range diff.removed {
		result.ToolsRemoved = append(result.ToolsRemoved, mergeServerToolNames(serverName, tool.Name))
	}
	return result
}

const maxConcurrentBulkSyncWorkers = 4

// SyncAllServerTools syncs tools across all enabled registered MCP servers using bounded concurrency.
// Disabled servers are skipped so intentionally disabled or offline upstreams are not dialed.
// Each server is synced independently so one unreachable upstream does not abort the rest.
// The latest sync summary is stored on MCPService for dashboard visibility.
func (m *MCPService) SyncAllServerTools(ctx context.Context, trigger string) (*types.SyncAllServersResult, error) {
	if trigger == "" {
		trigger = "manual"
	}
	m.bulkSyncMu.Lock()
	defer m.bulkSyncMu.Unlock()

	startedAt := time.Now()

	servers, err := m.ListMcpServers()
	if err != nil {
		return nil, fmt.Errorf("failed to list MCP servers for bulk tool sync: %w", err)
	}

	enabledServers := make([]model.McpServer, 0, len(servers))
	for _, srv := range servers {
		if srv.Enabled {
			enabledServers = append(enabledServers, srv)
		}
	}

	outcomes := make([]types.ServerToolSyncOutcome, len(enabledServers))
	sem := make(chan struct{}, maxConcurrentBulkSyncWorkers)
	var wg sync.WaitGroup

	for i, srv := range enabledServers {
		wg.Add(1)
		go func(idx int, s model.McpServer) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			srvStart := time.Now()
			syncRes, syncErr := m.SyncServerTools(ctx, s.Name)
			outcome := types.ServerToolSyncOutcome{
				Name:         s.Name,
				ToolsAdded:   []string{},
				ToolsUpdated: []string{},
				ToolsRemoved: []string{},
				DurationMs:   time.Since(srvStart).Milliseconds(),
			}
			if syncErr != nil {
				outcome.Status = "error"
				outcome.Error = syncErr.Error()
				log.Printf("[WARN] bulk tool sync (%s) failed for server %s: %v", trigger, s.Name, syncErr)
			} else {
				outcome.Status = "synced"
				outcome.ToolsAdded = syncRes.ToolsAdded
				outcome.ToolsUpdated = syncRes.ToolsUpdated
				outcome.ToolsRemoved = syncRes.ToolsRemoved
			}
			outcomes[idx] = outcome
		}(i, srv)
	}
	wg.Wait()

	res := &types.SyncAllServersResult{
		Trigger:      trigger,
		StartedAt:    startedAt,
		TotalServers: len(enabledServers),
		Results:      outcomes,
	}
	for _, outcome := range outcomes {
		if outcome.Status == "error" {
			res.FailedServers++
		} else {
			res.SyncedServers++
			res.TotalAdded += len(outcome.ToolsAdded)
			res.TotalUpdated += len(outcome.ToolsUpdated)
			res.TotalRemoved += len(outcome.ToolsRemoved)
		}
	}

	res.CompletedAt = time.Now()
	res.DurationMs = res.CompletedAt.Sub(startedAt).Milliseconds()
	m.setLastBulkSync(res)

	log.Printf(
		"[INFO] bulk tool sync (%s) finished in %dms: %d/%d synced, %d failed (+%d ~%d -%d)",
		trigger, res.DurationMs, res.SyncedServers, res.TotalServers, res.FailedServers,
		res.TotalAdded, res.TotalUpdated, res.TotalRemoved,
	)
	return res, nil
}
