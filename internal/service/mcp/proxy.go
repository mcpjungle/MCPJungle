package mcp

import (
	"context"
	"fmt"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mcpjungle/mcpjungle/internal/model"
	"github.com/mcpjungle/mcpjungle/internal/service/calllog"
	"github.com/mcpjungle/mcpjungle/internal/telemetry"
	"github.com/mcpjungle/mcpjungle/pkg/apierrors"
	"github.com/mcpjungle/mcpjungle/pkg/types"
)

func authorizeProxyServerAccess(ctx context.Context, serverName string) error {
	serverMode := ctx.Value("mode").(model.ServerMode)
	if !model.IsEnterpriseMode(serverMode) {
		return nil
	}

	c := ctx.Value("client").(*model.McpClient)
	if !c.CheckHasServerAccess(serverName) {
		return fmt.Errorf("client %s is not authorized to access MCP server %s", c.Name, serverName)
	}

	return nil
}

// MCPProxyToolCallHandler handles tool calls for the MCP proxy server
// by forwarding the request to the appropriate upstream MCP server and
// relaying the response back.
func (m *MCPService) MCPProxyToolCallHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	started := time.Now()
	outcome := telemetry.ToolCallOutcomeSuccess

	name := request.Params.Name
	serverName, toolName, ok := splitServerToolName(name)
	if !ok {
		err := fmt.Errorf("tool name does not contain a %s separator: %w", serverToolNameSep, apierrors.ErrInvalidInput)
		if m.callLogService != nil {
			h := m.callLogService.RecordStart(ctx, calllog.StartInput{
				CallKind:      calllog.CallKindFromContext(ctx),
				ServerName:    "gateway",
				ToolName:      name,
				CanonicalName: name,
				Request:       request,
			})
			h.Finish(calllog.FinishInput{
				Status:       model.ToolCallStatusError,
				ErrorCode:    "invalid_input",
				ErrorMessage: err.Error(),
			})
		}
		return nil, err
	}

	var logHandle *calllog.CallHandle
	if m.callLogService != nil {
		logHandle = m.callLogService.RecordStart(ctx, calllog.StartInput{
			CallKind:      calllog.CallKindFromContext(ctx),
			ServerName:    serverName,
			ToolName:      toolName,
			CanonicalName: name,
			Request:       request,
		})
	}

	if err := authorizeProxyServerAccess(ctx, serverName); err != nil {
		if logHandle != nil {
			logHandle.Finish(calllog.FinishInput{
				Status:       model.ToolCallStatusDenied,
				ErrorCode:    "forbidden",
				ErrorMessage: err.Error(),
			})
		}
		return nil, err
	}

	// Record the tool call metrics at the end of the function
	defer func() {
		m.metrics.RecordToolCall(ctx, serverName, toolName, outcome, time.Since(started))
	}()

	// get the MCP server details from the database
	server, err := m.GetMcpServer(serverName)
	if err != nil {
		// TODO: differentiate between "server not found" and other errors.
		// server not found is not an internal error, so outcome should be success.
		outcome = telemetry.ToolCallOutcomeError
		retErr := fmt.Errorf(
			"failed to get details about MCP server %s from DB: %w", serverName, err,
		)
		if logHandle != nil {
			logHandle.Finish(calllog.FinishInput{
				Status:       model.ToolCallStatusError,
				ErrorCode:    "server_not_found",
				ErrorMessage: retErr.Error(),
			})
		}
		return nil, retErr
	}

	session, err := m.getSession(ctx, server)
	if err != nil {
		outcome = telemetry.ToolCallOutcomeError
		if logHandle != nil {
			logHandle.Finish(calllog.FinishInput{
				Status:       model.ToolCallStatusError,
				Transport:    string(server.Transport),
				ErrorCode:    "upstream_session_error",
				ErrorMessage: err.Error(),
			})
		}
		return nil, err
	}
	defer session.closeIfApplicable()

	// Ensure the tool name is set correctly, ie, without the server name prefix
	request.Params.Name = toolName
	// Do not let any client-sent headers get forwarded to the upstream MCP server.
	// See https://github.com/mcpjungle/MCPJungle/issues/252
	request.Header = nil

	upstreamStart := time.Now()
	res, err := session.client.CallTool(ctx, request)
	upstreamDur := time.Since(upstreamStart)
	if err != nil {
		outcome = telemetry.ToolCallOutcomeError
		session.invalidateOnError(err) // Invalidate unhealthy stateful sessions
		if logHandle != nil {
			logHandle.Finish(calllog.FinishInput{
				Status:           model.ToolCallStatusError,
				Transport:        string(server.Transport),
				UpstreamDuration: upstreamDur,
				ErrorCode:        "upstream_error",
				ErrorMessage:     err.Error(),
			})
		}
		return res, err
	}

	if logHandle != nil {
		status := model.ToolCallStatusSuccess
		errCode := ""
		errMsg := ""
		if res != nil && res.IsError {
			status = model.ToolCallStatusError
			errCode = "tool_error"
			errMsg = extractToolResultErrorText(res)
		}
		logHandle.Finish(calllog.FinishInput{
			Status:           status,
			Transport:        string(server.Transport),
			UpstreamDuration: upstreamDur,
			Response:         res,
			ErrorCode:        errCode,
			ErrorMessage:     errMsg,
		})
	}

	// forward the request to the upstream MCP server and relay the response back
	return res, err
}

func extractToolResultErrorText(res *mcp.CallToolResult) string {
	if res == nil {
		return ""
	}
	for _, c := range res.Content {
		if tc, ok := c.(mcp.TextContent); ok && tc.Text != "" {
			if len(tc.Text) > 512 {
				return tc.Text[:512]
			}
			return tc.Text
		}
	}
	return "tool returned isError=true"
}

// mcpProxyResourceHandler handles resource reads for the MCP proxy server
// by forwarding the request to the appropriate upstream MCP server and
// relaying the response back.
func (m *MCPService) mcpProxyResourceHandler(ctx context.Context, request mcp.ReadResourceRequest) ([]mcp.ResourceContents, error) {
	// get the upstream mcp server and original resource uri for the requested resource uri
	resource, err := m.GetResource(request.Params.URI)
	if err != nil {
		return nil, fmt.Errorf("failed to get resource %s from DB: %w", request.Params.URI, err)
	}

	if err := authorizeProxyServerAccess(ctx, resource.Server.Name); err != nil {
		return nil, err
	}

	session, err := m.getSession(ctx, &resource.Server)
	if err != nil {
		return nil, err
	}
	defer session.closeIfApplicable()

	request.Params.URI = resource.OriginalURI

	// Do not let any client-sent headers get forwarded to the upstream MCP server.
	request.Header = nil

	res, err := session.client.ReadResource(ctx, request)
	if err != nil {
		session.invalidateOnError(err)
		return nil, err
	}

	return rewriteResourceContentsURI(res.Contents, resource.URI), nil
}

// mcpProxyPromptHandler handles prompt requests for the MCP proxy server
// by forwarding the request to the appropriate upstream MCP server and
// relaying the response back.
func (m *MCPService) mcpProxyPromptHandler(ctx context.Context, request mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
	started := time.Now()
	outcome := telemetry.PromptCallOutcomeSuccess

	name := request.Params.Name
	serverName, promptName, ok := splitServerPromptName(name)
	if !ok {
		return nil, fmt.Errorf("prompt name does not contain a %s separator: %w", serverPromptNameSep, apierrors.ErrInvalidInput)
	}

	if err := authorizeProxyServerAccess(ctx, serverName); err != nil {
		return nil, err
	}

	// Record the prompt call metrics at the end of the function
	defer func() {
		m.metrics.RecordPromptCall(ctx, serverName, promptName, outcome, time.Since(started))
	}()

	// get the MCP server details from the database
	server, err := m.GetMcpServer(serverName)
	if err != nil {
		// TODO: differentiate between "server not found" and other errors.
		// server not found is not an internal error, so outcome should be success.
		outcome = telemetry.PromptCallOutcomeError

		return nil, fmt.Errorf(
			"failed to get details about MCP server %s from DB: %w", serverName, err,
		)
	}

	session, err := m.getSession(ctx, server)
	if err != nil {
		outcome = telemetry.PromptCallOutcomeError
		return nil, err
	}
	defer session.closeIfApplicable()

	// Ensure the prompt name is set correctly, ie, without the server name prefix
	request.Params.Name = promptName
	// Do not let any client-sent headers get forwarded to the upstream MCP server.
	request.Header = nil

	// forward the request to the upstream MCP server and relay the response back
	res, err := session.client.GetPrompt(ctx, request)
	if err != nil {
		outcome = telemetry.PromptCallOutcomeError
		session.invalidateOnError(err) // Invalidate unhealthy stateful sessions
	}

	return res, err
}

// initMCPProxyServer initializes the MCP proxy server.
// It loads all the registered MCP tools, prompts and resources from the database into the proxy server.
func (m *MCPService) initMCPProxyServer() error {
	mcpServerModelsCache := make(map[string]*model.McpServer)
	// Load Tools
	tools, err := m.ListTools()
	if err != nil {
		return fmt.Errorf("failed to list tools from DB: %w", err)
	}

	for _, tm := range tools {
		if !tm.Enabled {
			// do not add disabled tools to the proxy
			continue
		}

		// Add tool to the MCP proxy server
		tool, err := convertToolModelToMcpObject(&tm)
		if err != nil {
			return fmt.Errorf("failed to convert tool model to MCP object for tool %s: %w", tm.Name, err)
		}

		// get the tool's MCP server so we can determine the transport type
		// use a cache to avoid querying the DB multiple times for the same server
		// since multiple tools can belong to the same server
		var server *model.McpServer
		serverName, _, _ := splitServerToolName(tool.Name)

		server, exists := mcpServerModelsCache[serverName]
		if !exists {
			server, err = m.GetMcpServer(serverName)
			if err != nil {
				return fmt.Errorf(
					"init mcp proxy server: failed to get MCP server %s for tool %s from DB: %w", serverName, tool.Name, err,
				)
			}
			// store the server model in cache so we don't have to query the DB again for the same server
			mcpServerModelsCache[serverName] = server
		}

		if server.Transport == types.TransportSSE {
			m.sseMcpProxyServer.AddTool(tool, m.MCPProxyToolCallHandler)
		} else {
			m.mcpProxyServer.AddTool(tool, m.MCPProxyToolCallHandler)
		}

		m.addToolInstance(tool)
	}

	// Load prompts
	prompts, err := m.ListPrompts()
	if err != nil {
		return fmt.Errorf("failed to list prompts from DB: %w", err)
	}

	for _, pm := range prompts {
		if !pm.Enabled {
			// do not add disabled prompts to the proxy
			continue
		}

		// Add prompt to the MCP proxy server
		prompt, err := convertPromptModelToMcpObject(&pm)
		if err != nil {
			return fmt.Errorf("failed to convert prompt model to MCP object for prompt %s: %w", pm.Name, err)
		}

		// get the prompt's MCP server from cache so we can determine the transport type
		var server *model.McpServer
		serverName, _, _ := splitServerPromptName(prompt.Name)

		server, exists := mcpServerModelsCache[serverName]
		if !exists {
			server, err = m.GetMcpServer(serverName)
			if err != nil {
				return fmt.Errorf(
					"init mcp proxy server: failed to get MCP server %s for tool %s from DB: %w", serverName, prompt.Name, err,
				)
			}
			mcpServerModelsCache[serverName] = server
		}

		if server.Transport == types.TransportSSE {
			m.sseMcpProxyServer.AddPrompt(prompt, m.mcpProxyPromptHandler)
		} else {
			m.mcpProxyServer.AddPrompt(prompt, m.mcpProxyPromptHandler)
		}
	}

	// Load resources
	resources, err := m.ListResources()
	if err != nil {
		return fmt.Errorf("failed to list resources from DB: %w", err)
	}

	for _, rm := range resources {
		if !rm.Enabled {
			continue
		}

		// no need to use mcp servers model cache because resources come pre-loaded with server, ie, rm.Server

		resource, err := convertResourceModelToMcpObject(&rm)
		if err != nil {
			return fmt.Errorf("failed to convert resource model to MCP object for resource %s: %w", rm.URI, err)
		}
		resource.Name = rm.Name

		if rm.Server.Transport == types.TransportSSE {
			m.sseMcpProxyServer.AddResource(resource, m.mcpProxyResourceHandler)
		} else {
			m.mcpProxyServer.AddResource(resource, m.mcpProxyResourceHandler)
		}
	}

	return nil
}
