package toolgroup

import (
	"log"
	"reflect"

	"github.com/mark3labs/mcp-go/server"
	"github.com/mcpjungle/mcpjungle/internal/model"
	"github.com/mcpjungle/mcpjungle/internal/service/mcp"
)

type catalog struct {
	resources map[string]*server.ServerResource
	prompts   map[string]*server.ServerPrompt
}

func (s *ToolGroupService) snapshotCatalog(sse bool) catalog {
	resources, prompts := s.mcpService.CatalogSnapshot(sse)
	return catalog{resources, prompts}
}

func (s *ToolGroupService) projectCurrentCatalog(group *model.ToolGroup, normal, sse *server.MCPServer) {
	if !group.IncludePrompts && !group.IncludeResources {
		projectCatalog(group, normal, catalog{})
		projectCatalog(group, sse, catalog{})
		return
	}
	projectCatalog(group, normal, s.snapshotCatalog(false))
	projectCatalog(group, sse, s.snapshotCatalog(true))
}

func (s *ToolGroupService) refreshCatalogs() {
	s.catalogMu.Lock()
	defer s.catalogMu.Unlock()

	groups, err := s.ListToolGroups()
	if err != nil {
		log.Printf("[ERROR] could not refresh group catalogs: %v", err)
		return
	}
	normalCatalog, sseCatalog := s.snapshotCatalog(false), s.snapshotCatalog(true)
	for i := range groups {
		group := &groups[i]
		if !group.IncludeResources && !group.IncludePrompts {
			continue
		}
		normal, _ := s.GetToolGroupMCPServer(group.Name)
		sse, _ := s.GetToolGroupSseMCPServer(group.Name)
		projectCatalog(group, normal, normalCatalog)
		projectCatalog(group, sse, sseCatalog)
	}
}

func projectCatalog(group *model.ToolGroup, proxy *server.MCPServer, from catalog) {
	if proxy == nil {
		return
	}
	included := make(map[string]bool)
	if names, err := group.GetServers(); err == nil {
		for _, name := range names {
			included[name] = true
		}
	}

	oldResources, oldPrompts := proxy.ListResources(), proxy.ListPrompts()
	var addResources []server.ServerResource
	var addPrompts []server.ServerPrompt
	if group.IncludeResources {
		for uri, entry := range from.resources {
			if !included[mcp.ResourceServerName(uri)] {
				continue
			}
			if old, ok := oldResources[uri]; !ok || !reflect.DeepEqual(old.Resource, entry.Resource) {
				addResources = append(addResources, *entry)
			}
			delete(oldResources, uri)
		}
	}
	if group.IncludePrompts {
		for name, entry := range from.prompts {
			if !included[mcp.PromptServerName(name)] {
				continue
			}
			if old, ok := oldPrompts[name]; !ok || !reflect.DeepEqual(old.Prompt, entry.Prompt) {
				addPrompts = append(addPrompts, *entry)
			}
			delete(oldPrompts, name)
		}
	}

	for uri := range oldResources {
		proxy.DeleteResources(uri)
	}
	for name := range oldPrompts {
		proxy.DeletePrompts(name)
	}
	if len(addResources) > 0 {
		proxy.AddResources(addResources...)
	}
	if len(addPrompts) > 0 {
		proxy.AddPrompts(addPrompts...)
	}
}
