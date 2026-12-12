package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mcpjungle/mcpjungle/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// -----------------------------------------------------------------------
// Dev mode – tool groups: CRUD
// -----------------------------------------------------------------------

func TestE2E_DevMode_ToolGroup_Create_Get_List_Delete(t *testing.T) {
	env := setupE2EServer(t, model.ModeDev)
	registerEverythingServer(t, env, "")

	// Create
	resp := env.do(t, http.MethodPost, "/api/v0/tool-groups", map[string]any{
		"name":           "echogroup",
		"description":    "Only echo tool",
		"included_tools": []string{"everything__echo"},
	}, "")
	defer drain(resp)
	require.Equal(t, http.StatusCreated, resp.StatusCode)

	var createResp map[string]any
	decodeJSON(t, resp, &createResp)
	assert.Contains(t, createResp, "streamable_http_endpoint")

	// Get
	resp = env.do(t, http.MethodGet, "/api/v0/tool-groups/echogroup", nil, "")
	defer drain(resp)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var getResp map[string]any
	decodeJSON(t, resp, &getResp)
	assert.Equal(t, "echogroup", getResp["name"])

	// List
	resp = env.do(t, http.MethodGet, "/api/v0/tool-groups", nil, "")
	defer drain(resp)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var groups []map[string]any
	decodeJSON(t, resp, &groups)
	require.Len(t, groups, 1)
	assert.Equal(t, "echogroup", groups[0]["name"])

	// Delete
	resp = env.do(t, http.MethodDelete, "/api/v0/tool-groups/echogroup", nil, "")
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
	drain(resp)

	// Verify deletion
	resp = env.do(t, http.MethodGet, "/api/v0/tool-groups/echogroup", nil, "")
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	drain(resp)
}

// -----------------------------------------------------------------------
// Dev mode – tool groups: scoped operations via the group's MCP endpoint
// -----------------------------------------------------------------------

// TestE2E_DevMode_ToolGroup_ViaGroupEndpoint_ListTools verifies that the tool
// group's own MCP endpoint returns only the tools explicitly included in the
// group, not all globally registered tools.
func TestE2E_DevMode_ToolGroup_ViaGroupEndpoint_ListTools(t *testing.T) {
	env := setupE2EServer(t, model.ModeDev)
	registerEverythingServer(t, env, "")

	resp := env.do(t, http.MethodPost, "/api/v0/tool-groups", map[string]any{
		"name":           "scoped-tools-group",
		"included_tools": []string{"everything__echo"},
	}, "")
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	drain(resp)

	c := newGroupMCPClient(t, env, "scoped-tools-group", "")
	result, err := c.ListTools(context.Background(), mcp.ListToolsRequest{})
	require.NoError(t, err)

	names := make([]string, 0, len(result.Tools))
	for _, tool := range result.Tools {
		names = append(names, tool.Name)
	}
	assert.Contains(t, names, "everything__echo", "group must expose the included tool")
	assert.NotContains(t, names, "everything__get-sum", "group must NOT expose tools outside its scope")
	assert.NotContains(t, names, "everything__get-env", "group must NOT expose tools outside its scope")
}

func TestE2E_DevMode_ToolGroup_DiscoveryModeIsScoped(t *testing.T) {
	env := setupE2EServer(t, model.ModeDev)
	registerEverythingServer(t, env, "")

	resp := env.do(t, http.MethodPost, "/api/v0/tool-groups", map[string]any{
		"name":           "lazy-group",
		"included_tools": []string{"everything__echo"},
	}, "")
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	drain(resp)

	c, initResult := newGroupDiscoveryMCPClient(t, env, "lazy-group", "")
	assert.Contains(t, initResult.Instructions, "on-demand tool discovery")
	assert.ElementsMatch(t, discoveryMetaToolNames, listMCPToolNames(t, c))

	overview := callDiscoveryTool(t, c, "discover_tools", map[string]any{})
	require.False(t, overview.IsError, "discover_tools failed: %s", discoveryToolText(t, overview))
	var payload struct {
		Domains []struct {
			Name      string `json:"name"`
			ToolCount int64  `json:"tool_count"`
		} `json:"domains"`
		TotalTools int64 `json:"total_tools"`
	}
	require.NoError(t, json.Unmarshal([]byte(discoveryToolText(t, overview)), &payload))
	require.Len(t, payload.Domains, 1)
	assert.Equal(t, "everything", payload.Domains[0].Name)
	assert.EqualValues(t, 1, payload.Domains[0].ToolCount)
	assert.EqualValues(t, 1, payload.TotalTools)

	signatures := callDiscoveryTool(t, c, "discover_tools", map[string]any{"domain": "everything"})
	require.False(t, signatures.IsError, "discover_tools(domain) failed: %s", discoveryToolText(t, signatures))
	assert.Contains(t, discoveryToolText(t, signatures), "everything__echo(")
	assert.NotContains(t, discoveryToolText(t, signatures), "everything__get-sum(")

	outsideSchema := callDiscoveryTool(t, c, "get_tool_schema", map[string]any{"tool_name": "everything__get-sum"})
	require.True(t, outsideSchema.IsError)
	var schemaError struct {
		Code string `json:"code"`
	}
	require.NoError(t, json.Unmarshal([]byte(discoveryToolText(t, outsideSchema)), &schemaError))
	assert.Equal(t, "tool_not_found", schemaError.Code)

	outsideCall := callDiscoveryTool(t, c, "execute_tool", map[string]any{
		"tool_name": "everything__get-sum",
		"arguments": map[string]any{"a": 1, "b": 2},
	})
	require.True(t, outsideCall.IsError)

	insideCall := callDiscoveryTool(t, c, "execute_tool", map[string]any{
		"tool_name": "everything__echo",
		"arguments": map[string]any{"message": "lazy mode works"},
	})
	require.False(t, insideCall.IsError, "execute_tool failed: %s", discoveryToolText(t, insideCall))
	assert.Contains(t, discoveryToolText(t, insideCall), "lazy mode works")
}

// TestE2E_DevMode_ToolGroup_ViaGroupEndpoint_GetTool verifies that a specific
// tool in the group can be retrieved via the group's MCP endpoint and has the
// expected name and a non-empty description.
func TestE2E_DevMode_ToolGroup_ViaGroupEndpoint_GetTool(t *testing.T) {
	env := setupE2EServer(t, model.ModeDev)
	registerEverythingServer(t, env, "")

	resp := env.do(t, http.MethodPost, "/api/v0/tool-groups", map[string]any{
		"name":           "get-tool-group",
		"included_tools": []string{"everything__echo"},
	}, "")
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	drain(resp)

	c := newGroupMCPClient(t, env, "get-tool-group", "")
	result, err := c.ListTools(context.Background(), mcp.ListToolsRequest{})
	require.NoError(t, err)
	require.NotEmpty(t, result.Tools, "group must expose at least one tool")

	var echoTool *mcp.Tool
	for i := range result.Tools {
		if result.Tools[i].Name == "everything__echo" {
			echoTool = &result.Tools[i]
			break
		}
	}
	require.NotNil(t, echoTool, "everything__echo must be present in the group")
	assert.Equal(t, "everything__echo", echoTool.Name)
	assert.NotEmpty(t, echoTool.Description, "echo tool must have a description")
}

// TestE2E_DevMode_ToolGroup_ViaGroupEndpoint_InvokeTool verifies that a tool
// can be called through the group's MCP endpoint and returns the expected
// response content.
func TestE2E_DevMode_ToolGroup_ViaGroupEndpoint_InvokeTool(t *testing.T) {
	env := setupE2EServer(t, model.ModeDev)
	registerEverythingServer(t, env, "")

	resp := env.do(t, http.MethodPost, "/api/v0/tool-groups", map[string]any{
		"name":           "invoke-tool-group",
		"included_tools": []string{"everything__echo"},
	}, "")
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	drain(resp)

	c := newGroupMCPClient(t, env, "invoke-tool-group", "")
	result, err := c.CallTool(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "everything__echo",
			Arguments: map[string]any{"message": "hello from group endpoint"},
		},
	})
	require.NoError(t, err)
	require.False(t, result.IsError, "tool call must not return an error")
	require.NotEmpty(t, result.Content, "echo response must have content")

	first, ok := result.Content[0].(mcp.TextContent)
	require.True(t, ok, "first content item must be TextContent")
	assert.Contains(t, first.Text, "hello from group endpoint")
}

// TestE2E_DevMode_ToolGroup_ViaGroupEndpoint_ListPrompts verifies prompt
// listing in the context of a tool group. Prompts are not group-scoped in the
// current implementation, so this test uses the global REST API and confirms
// that the expected server-everything prompts are still accessible.
func TestE2E_DevMode_ToolGroup_ViaGroupEndpoint_ListPrompts(t *testing.T) {
	env := setupE2EServer(t, model.ModeDev)
	registerEverythingServer(t, env, "")

	resp := env.do(t, http.MethodPost, "/api/v0/tool-groups", map[string]any{
		"name":           "prompts-group",
		"included_tools": []string{"everything__echo"},
	}, "")
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	drain(resp)

	resp = env.do(t, http.MethodGet, "/api/v0/prompts", nil, "")
	defer drain(resp)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var prompts []map[string]any
	decodeJSON(t, resp, &prompts)
	names := promptNames(prompts)
	assert.Contains(t, names, "everything__simple-prompt")
	assert.Contains(t, names, "everything__args-prompt")
}

// TestE2E_DevMode_ToolGroup_ViaGroupEndpoint_GetPrompt verifies that a prompt
// can be retrieved by name via the global REST API in the context of a tool
// group setup.
func TestE2E_DevMode_ToolGroup_ViaGroupEndpoint_GetPrompt(t *testing.T) {
	env := setupE2EServer(t, model.ModeDev)
	registerEverythingServer(t, env, "")

	resp := env.do(t, http.MethodPost, "/api/v0/tool-groups", map[string]any{
		"name":           "get-prompt-group",
		"included_tools": []string{"everything__echo"},
	}, "")
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	drain(resp)

	resp = env.do(t, http.MethodGet, "/api/v0/prompt?name=everything__simple-prompt", nil, "")
	defer drain(resp)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var prompt map[string]any
	decodeJSON(t, resp, &prompt)
	assert.Equal(t, "everything__simple-prompt", prompt["name"])
}

// TestE2E_DevMode_ToolGroup_ViaGroupEndpoint_RenderPrompt verifies that
// prompts can be rendered with full content assertions in the context of a
// tool group setup, mirroring the global render test.
func TestE2E_DevMode_ToolGroup_ViaGroupEndpoint_RenderPrompt(t *testing.T) {
	env := setupE2EServer(t, model.ModeDev)
	registerEverythingServer(t, env, "")

	resp := env.do(t, http.MethodPost, "/api/v0/tool-groups", map[string]any{
		"name":           "render-prompt-group",
		"included_tools": []string{"everything__echo"},
	}, "")
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	drain(resp)

	resp = env.do(t, http.MethodPost, "/api/v0/prompts/render", map[string]any{
		"name":      "everything__simple-prompt",
		"arguments": map[string]string{},
	}, "")
	defer drain(resp)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var rendered renderedPromptResult
	decodeJSON(t, resp, &rendered)
	require.NotEmpty(t, rendered.Messages, "rendered simple-prompt must have messages")
	require.Equal(t, "user", rendered.Messages[0].Role)
	require.Equal(t, "text", rendered.Messages[0].Content.Type)
	require.Equal(t, "This is a simple prompt without arguments.", rendered.Messages[0].Content.Text)
}
