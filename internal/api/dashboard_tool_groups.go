package api

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/mcpjungle/mcpjungle/internal/model"
	"github.com/mcpjungle/mcpjungle/pkg/types"
)

type dashboardToolGroupUpsertRequest struct {
	Name            string   `json:"name"`
	Description     string   `json:"description"`
	IncludedServers []string `json:"included_servers"`
	IncludedTools   []string `json:"included_tools"`
	// Tools is accepted as a backward-compatible alias for IncludedTools.
	Tools         []string `json:"tools"`
	ExcludedTools []string `json:"excluded_tools"`
}

type dashboardToolGroupTool struct {
	Name          string `json:"name"`
	CanonicalName string `json:"canonical_name"`
	Server        string `json:"server"`
	Description   string `json:"description,omitempty"`
}

type dashboardToolGroup struct {
	Name                   string                   `json:"name"`
	Description            string                   `json:"description,omitempty"`
	IncludedServers        []string                 `json:"included_servers"`
	IncludedTools          []string                 `json:"included_tools"`
	ExcludedTools          []string                 `json:"excluded_tools"`
	ToolCount              int                      `json:"tool_count"`
	Tools                  []dashboardToolGroupTool `json:"tools"`
	StreamableHTTPEndpoint string                   `json:"streamable_http_endpoint"`
	SSEEndpoint            string                   `json:"sse_endpoint"`
	SSEMessageEndpoint     string                   `json:"sse_message_endpoint"`
}

type dashboardToolGroupsResponse struct {
	ToolGroups []dashboardToolGroup       `json:"tool_groups"`
	EmptyState *types.DashboardEmptyState `json:"empty_state,omitempty"`
}

func normalizeUniqueStrings(lists ...[]string) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0)
	for _, list := range lists {
		for _, item := range list {
			trimmed := strings.TrimSpace(item)
			if trimmed == "" {
				continue
			}
			if _, dup := seen[trimmed]; dup {
				continue
			}
			seen[trimmed] = struct{}{}
			out = append(out, trimmed)
		}
	}
	return out
}

func buildToolGroupModelFromUpsert(name string, input dashboardToolGroupUpsertRequest) (*model.ToolGroup, error) {
	includedServers := normalizeUniqueStrings(input.IncludedServers)
	includedTools := normalizeUniqueStrings(input.IncludedTools, input.Tools)
	excludedTools := normalizeUniqueStrings(input.ExcludedTools)

	serversJSON, err := json.Marshal(includedServers)
	if err != nil {
		return nil, err
	}
	toolsJSON, err := json.Marshal(includedTools)
	if err != nil {
		return nil, err
	}
	excludedJSON, err := json.Marshal(excludedTools)
	if err != nil {
		return nil, err
	}

	return &model.ToolGroup{
		Name:            strings.TrimSpace(name),
		Description:     strings.TrimSpace(input.Description),
		IncludedServers: serversJSON,
		IncludedTools:   toolsJSON,
		ExcludedTools:   excludedJSON,
	}, nil
}

func (s *Server) dashboardToolGroupsHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		groups, err := s.toolGroupService.ListToolGroups()
		if err != nil {
			handleServiceError(c, err)
			return
		}

		resp := dashboardToolGroupsResponse{
			ToolGroups: make([]dashboardToolGroup, 0, len(groups)),
		}
		for _, group := range groups {
			item, err := s.buildDashboardToolGroup(c, group)
			if err != nil {
				handleServiceError(c, err)
				return
			}
			resp.ToolGroups = append(resp.ToolGroups, item)
		}

		if len(resp.ToolGroups) == 0 {
			resp.EmptyState = &types.DashboardEmptyState{
				Title:       "No tool groups configured yet.",
				Description: "Create a tool group to expose a focused subset of MCP tools.",
				Commands: []string{
					"mcpjungle create group --conf group.json",
					"mcpjungle list groups",
					"mcpjungle get group <group-name>",
				},
			}
		}

		c.JSON(http.StatusOK, resp)
	}
}

func (s *Server) dashboardGetToolGroupHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		group, err := s.toolGroupService.GetToolGroup(c.Param("name"))
		if err != nil {
			handleServiceError(c, err)
			return
		}

		resp, err := s.buildDashboardToolGroup(c, *group)
		if err != nil {
			handleServiceError(c, err)
			return
		}
		c.JSON(http.StatusOK, resp)
	}
}

func (s *Server) dashboardCreateToolGroupHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		var input dashboardToolGroupUpsertRequest
		if err := c.ShouldBindJSON(&input); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}

		group, err := buildToolGroupModelFromUpsert(input.Name, input)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid tool group payload"})
			return
		}
		if err := s.toolGroupService.CreateToolGroup(group); err != nil {
			handleServiceError(c, err)
			return
		}

		resp, err := s.buildDashboardToolGroup(c, *group)
		if err != nil {
			handleServiceError(c, err)
			return
		}
		c.JSON(http.StatusCreated, resp)
	}
}

func (s *Server) dashboardUpdateToolGroupHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		name := strings.TrimSpace(c.Param("name"))
		if name == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "group name is required"})
			return
		}

		var input dashboardToolGroupUpsertRequest
		if err := c.ShouldBindJSON(&input); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}

		group, err := buildToolGroupModelFromUpsert(name, input)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid tool group payload"})
			return
		}
		if _, err := s.toolGroupService.UpdateToolGroup(name, group); err != nil {
			handleServiceError(c, err)
			return
		}

		updated, err := s.toolGroupService.GetToolGroup(name)
		if err != nil {
			handleServiceError(c, err)
			return
		}
		resp, err := s.buildDashboardToolGroup(c, *updated)
		if err != nil {
			handleServiceError(c, err)
			return
		}
		c.JSON(http.StatusOK, resp)
	}
}

func (s *Server) dashboardDeleteToolGroupHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		if err := s.toolGroupService.DeleteToolGroup(c.Param("name")); err != nil {
			handleServiceError(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"deleted": true})
	}
}

func (s *Server) buildDashboardToolGroup(c *gin.Context, group model.ToolGroup) (dashboardToolGroup, error) {
	includedServers, err := group.GetServers()
	if err != nil {
		return dashboardToolGroup{}, err
	}
	includedTools, err := group.GetTools()
	if err != nil {
		return dashboardToolGroup{}, err
	}
	excludedTools, err := group.GetExcludedTools()
	if err != nil {
		return dashboardToolGroup{}, err
	}
	if includedServers == nil {
		includedServers = []string{}
	}
	if includedTools == nil {
		includedTools = []string{}
	}
	if excludedTools == nil {
		excludedTools = []string{}
	}

	toolNames, err := group.ResolveEffectiveTools(s.mcpService)
	if err != nil {
		// Allow degraded groups (e.g. referencing a deleted server) to still render so
		// operators can inspect and repair them via Edit in the Dashboard.
		toolNames = []string{}
	}
	sort.Strings(toolNames)

	tools := make([]dashboardToolGroupTool, 0, len(toolNames))
	for _, toolName := range toolNames {
		item := dashboardToolGroupTool{
			CanonicalName: toolName,
			Name:          toolName,
			Server:        "Unknown",
		}
		if tool, err := s.mcpService.GetTool(toolName); err == nil {
			if !tool.Enabled {
				continue
			}
			item.Name = tool.Name
			if server, serverErr := s.mcpService.GetToolParentServer(toolName); serverErr == nil {
				if !server.Enabled {
					continue
				}
				item.Server = server.Name
			}
			item.CanonicalName = toolName
			item.Description = tool.Description
		}
		respName := item.Name
		parts := strings.SplitN(toolName, "__", 2)
		if len(parts) == 2 {
			respName = parts[1]
		}
		item.Name = respName
		tools = append(tools, item)
	}

	endpoints := getToolGroupEndpoints(c, group.Name)

	return dashboardToolGroup{
		Name:                   group.Name,
		Description:            group.Description,
		IncludedServers:        includedServers,
		IncludedTools:          includedTools,
		ExcludedTools:          excludedTools,
		ToolCount:              len(tools),
		Tools:                  tools,
		StreamableHTTPEndpoint: endpoints.StreamableHTTPEndpoint,
		SSEEndpoint:            endpoints.SSEEndpoint,
		SSEMessageEndpoint:     endpoints.SSEMessageEndpoint,
	}, nil
}
