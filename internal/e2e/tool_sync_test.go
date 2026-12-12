package e2e_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mcpjungle/mcpjungle/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
)

// -----------------------------------------------------------------------
// Tool sync – bring a server's registered tools in line with its upstream
// -----------------------------------------------------------------------

type toolSyncResult struct {
	Name         string   `json:"name"`
	ToolsAdded   []string `json:"tools_added"`
	ToolsUpdated []string `json:"tools_updated"`
	ToolsRemoved []string `json:"tools_removed"`
}

func syncServerTools(t *testing.T, env *e2eEnv, name, token string) *http.Response {
	t.Helper()
	return env.do(t, http.MethodPost, "/api/v0/servers/"+name+"/sync", nil, token)
}

func mcpToolNames(t *testing.T, c *client.Client) []string {
	t.Helper()

	toolList, err := c.ListTools(context.Background(), mcp.ListToolsRequest{})
	require.NoError(t, err)

	names := make([]string, 0, len(toolList.Tools))
	for _, tool := range toolList.Tools {
		names = append(names, tool.Name)
	}
	return names
}

func getToolDescription(t *testing.T, env *e2eEnv, name string) string {
	t.Helper()

	resp := env.do(t, http.MethodGet, "/api/v0/tool?name="+name, nil, "")
	defer drain(resp)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var tool struct {
		Description string `json:"description"`
	}
	decodeJSON(t, resp, &tool)
	return tool.Description
}

func TestE2E_DevMode_SyncServerTools(t *testing.T) {
	env := setupE2EServer(t, model.ModeDev)
	registerEverythingServer(t, env, "")

	var server model.McpServer
	require.NoError(t, env.db.Where("name = ?", "everything").First(&server).Error)
	upstreamDescription := getToolDescription(t, env, "everything__get-env")

	// A tool group that follows the server should see the synced tools as well.
	resp := env.do(t, http.MethodPost, "/api/v0/tool-groups", map[string]any{
		"name":             "alltools",
		"included_servers": []string{"everything"},
	}, "")
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	drain(resp)

	// The registry drifts away from the upstream in all three ways a sync repairs:
	// a tool that no longer exists upstream, a tool whose definition changed, and
	// a tool that was lost from the registry.
	require.NoError(t, env.db.Create(&model.Tool{
		ServerID:    server.ID,
		Name:        "ghost",
		Description: "A tool that no longer exists upstream",
		InputSchema: datatypes.JSON(`{"type":"object"}`),
		Annotations: datatypes.JSON(`{}`),
	}).Error)

	resp = env.do(t, http.MethodPost, "/api/v0/tools/disable?entity=everything__get-env", nil, "")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	drain(resp)
	require.NoError(t, env.db.Model(&model.Tool{}).
		Where("server_id = ? AND name = ?", server.ID, "get-env").
		Update("description", "A description from before the upstream changed").Error)

	require.NoError(t, env.db.Unscoped().
		Where("server_id = ? AND name = ?", server.ID, "get-sum").
		Delete(&model.Tool{}).Error)

	resp = syncServerTools(t, env, "everything", "")
	defer drain(resp)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var result toolSyncResult
	decodeJSON(t, resp, &result)
	assert.Equal(t, "everything", result.Name)
	assert.Equal(t, []string{"everything__get-sum"}, result.ToolsAdded)
	assert.Equal(t, []string{"everything__get-env"}, result.ToolsUpdated)
	assert.Equal(t, []string{"everything__ghost"}, result.ToolsRemoved)

	// The tool the operator disabled kept its state while its definition was refreshed.
	resp = env.do(t, http.MethodGet, "/api/v0/tool?name=everything__get-env", nil, "")
	defer drain(resp)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var disabledTool struct {
		Enabled     bool   `json:"enabled"`
		Description string `json:"description"`
	}
	decodeJSON(t, resp, &disabledTool)
	assert.False(t, disabledTool.Enabled)
	assert.Equal(t, upstreamDescription, disabledTool.Description)

	// The gateway serves the restored tool and no longer knows the removed one.
	gatewayNames := mcpToolNames(t, newMCPProxyClient(t, env, ""))
	assert.Contains(t, gatewayNames, "everything__get-sum")
	assert.NotContains(t, gatewayNames, "everything__ghost")
	assert.NotContains(t, gatewayNames, "everything__get-env")

	groupNames := mcpToolNames(t, newGroupMCPClient(t, env, "alltools", ""))
	assert.Contains(t, groupNames, "everything__get-sum")
	assert.NotContains(t, groupNames, "everything__ghost")

	// With the registry back in step, another sync has nothing left to do.
	resp = syncServerTools(t, env, "everything", "")
	defer drain(resp)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	decodeJSON(t, resp, &result)
	assert.Empty(t, result.ToolsAdded)
	assert.Empty(t, result.ToolsUpdated)
	assert.Empty(t, result.ToolsRemoved)
}

func TestE2E_DevMode_SyncServerTools_UnknownServer(t *testing.T) {
	env := setupE2EServer(t, model.ModeDev)

	resp := syncServerTools(t, env, "missing", "")
	defer drain(resp)
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
}

func TestE2E_Dashboard_SyncServerTools(t *testing.T) {
	env := setupE2EServer(t, model.ModeDev)
	registerEverythingServer(t, env, "")

	resp := env.do(t, http.MethodPost, "/api/dashboard/servers/everything/sync", nil, "")
	defer drain(resp)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var result toolSyncResult
	decodeJSON(t, resp, &result)
	assert.Equal(t, "everything", result.Name)
	assert.Empty(t, result.ToolsAdded)
	assert.Empty(t, result.ToolsUpdated)
	assert.Empty(t, result.ToolsRemoved)
}

func TestE2E_EnterpriseMode_SyncServerToolsRequiresAdmin(t *testing.T) {
	env := setupE2EServer(t, model.ModeEnterprise)
	registerEverythingServer(t, env, env.adminToken)

	resp := syncServerTools(t, env, "everything", "")
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	drain(resp)

	resp = syncServerTools(t, env, "everything", env.userToken)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)
	drain(resp)

	// The dashboard route only exists in development mode.
	resp = env.do(t, http.MethodPost, "/api/dashboard/servers/everything/sync", nil, env.adminToken)
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	drain(resp)

	resp = syncServerTools(t, env, "everything", env.adminToken)
	defer drain(resp)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var result toolSyncResult
	decodeJSON(t, resp, &result)
	assert.Equal(t, "everything", result.Name)
}
