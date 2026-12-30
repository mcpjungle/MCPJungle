package model

import (
	"encoding/json"

	"github.com/mcpjungle/mcpjungle/pkg/types"
	"gorm.io/datatypes"
	"gorm.io/gorm"
)

// McpClient represents MCP clients and their access to the MCP Servers provided MCPJungle MCP server
type McpClient struct {
	gorm.Model

	Name        string `json:"name" gorm:"uniqueIndex;not null"`
	Description string `json:"description"`

	AccessToken string `json:"access_token" gorm:"unique; not null"`

	// AllowList contains a list of MCP Server names that this client is allowed to view and call
	// storing the list of server names as a JSON array is a convenient way for now.
	// In the future, this will be removed in favor of a separate table for ACLs.
	AllowList datatypes.JSON `json:"allow_list" gorm:"type:jsonb; not null"`

	// AllowedToolGroups contains the names of tool groups this client is bound to.
	// A group grants access to every MCP server that currently contributes at least
	// one effective tool to it, so group changes apply to the client without
	// re-issuing its credentials.
	AllowedToolGroups datatypes.JSON `json:"allowed_tool_groups" gorm:"type:jsonb"`

	// EffectiveAllowedServers is the set of servers the client can currently access,
	// derived from AllowList and AllowedToolGroups. It is computed per request and is
	// never persisted; it exists so operators can inspect the effective permissions.
	EffectiveAllowedServers []string `json:"effective_allowed_servers,omitempty" gorm:"-"`
}

// GetAllowedToolGroups unmarshals the AllowedToolGroups JSON array into a slice of strings.
func (c *McpClient) GetAllowedToolGroups() ([]string, error) {
	if len(c.AllowedToolGroups) == 0 {
		return []string{}, nil
	}
	var groups []string
	if err := json.Unmarshal(c.AllowedToolGroups, &groups); err != nil {
		return nil, err
	}
	return groups, nil
}

// CheckHasServerAccess returns true if this client has access to the specified MCP server.
// If not, it returns false.
func (c *McpClient) CheckHasServerAccess(serverName string) bool {
	for _, allowed := range c.EffectiveAllowedServers {
		if allowed == types.AllowAllMcpServers || allowed == serverName {
			return true
		}
	}

	if c.AllowList == nil {
		return false
	}
	var allowedServers []string
	if err := json.Unmarshal(c.AllowList, &allowedServers); err != nil {
		return false
	}
	for _, allowed := range allowedServers {
		// If the client's allow list contains wildcard, then it is allowed to access all mcp servers
		if allowed == types.AllowAllMcpServers || allowed == serverName {
			return true
		}
	}
	return false
}
