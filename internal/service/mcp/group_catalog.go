package mcp

import (
	"context"
	"fmt"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/mcpjungle/mcpjungle/internal/model"
)

// CatalogSnapshot is the enabled catalog for one of the proxy transports.
// Entries retain the proxy's handlers and canonical names/URIs.
func (m *MCPService) CatalogSnapshot(sse bool) (map[string]*server.ServerResource, map[string]*server.ServerPrompt) {
	proxy := m.mcpProxyServer
	if sse {
		proxy = m.sseMcpProxyServer
	}
	return proxy.ListResources(), proxy.ListPrompts()
}

// SetCatalogChangeCallback registers a listener during service initialization.
func (m *MCPService) SetCatalogChangeCallback(callback func()) {
	m.catalogChangeCallback = callback
}

func (m *MCPService) notifyCatalogChange() {
	if m.catalogChangeCallback != nil {
		m.catalogChangeCallback()
	}
}

// ResourceServerName returns the upstream server identified by a canonical resource URI.
func ResourceServerName(uri string) string {
	name, _, err := parseResourceURI(uri)
	if err != nil {
		return ""
	}
	return name
}

// PromptServerName returns the upstream server identified by a canonical prompt name.
func PromptServerName(name string) string {
	upstream, _, ok := splitServerPromptName(name)
	if !ok {
		return ""
	}
	return upstream
}

func canDiscover(ctx context.Context, upstream string) bool {
	mode, ok := ctx.Value("mode").(model.ServerMode)
	if !ok || upstream == "" {
		return false
	}
	if !model.IsEnterpriseMode(mode) {
		return true
	}
	client, ok := ctx.Value("client").(*model.McpClient)
	return ok && client != nil && client.CheckHasServerAccess(upstream)
}

// GroupCatalogOptions applies client authorization within the already group-scoped catalog.
// mcp-go has a prompt filter but no equivalent resource filter in this version.
func GroupCatalogOptions() []server.ServerOption {
	hooks := &server.Hooks{}
	hooks.AddAfterListResources(func(ctx context.Context, _ any, _ *mcp.ListResourcesRequest, result *mcp.ListResourcesResult) {
		visible := make([]mcp.Resource, 0, len(result.Resources))
		for _, resource := range result.Resources {
			if canDiscover(ctx, ResourceServerName(resource.URI)) {
				visible = append(visible, resource)
			}
		}
		result.Resources = visible
	})
	return []server.ServerOption{
		server.WithHooks(hooks),
		server.WithResourceHandlerMiddleware(func(next server.ResourceHandlerFunc) server.ResourceHandlerFunc {
			return func(ctx context.Context, req mcp.ReadResourceRequest) ([]mcp.ResourceContents, error) {
				if !canDiscover(ctx, ResourceServerName(req.Params.URI)) {
					return nil, fmt.Errorf("resource not available to this client")
				}
				return next(ctx, req)
			}
		}),
		server.WithPromptFilter(func(ctx context.Context, prompts []mcp.Prompt) []mcp.Prompt {
			visible := make([]mcp.Prompt, 0, len(prompts))
			for _, prompt := range prompts {
				if canDiscover(ctx, PromptServerName(prompt.Name)) {
					visible = append(visible, prompt)
				}
			}
			return visible
		}),
	}
}
