package cmd

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mcpjungle/mcpjungle/client"
	"github.com/mcpjungle/mcpjungle/pkg/types"
	"github.com/spf13/cobra"
)

func TestRunInvokeToolAcceptsToolFromIncludedServer(t *testing.T) {
	t.Parallel()

	const toolName = "host-readonly__host_ollama_health"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v0/tool-groups/read-only":
			_ = json.NewEncoder(w).Encode(types.GetToolGroupResponse{
				ToolGroup: &types.ToolGroup{
					Name:            "read-only",
					IncludedServers: []string{"host-readonly"},
				},
			})
		case "/api/v0/tool-groups/read-only/effective-tools":
			_ = json.NewEncoder(w).Encode(map[string]any{"tools": []string{toolName}})
		case "/api/v0/tools/invoke":
			_ = json.NewEncoder(w).Encode(&types.ToolInvokeResult{
				Content: []map[string]any{{"type": "text", "text": "ok"}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	origClient := apiClient
	origGroup := invokeCmdGroupName
	origInput := invokeCmdInput
	defer func() {
		apiClient = origClient
		invokeCmdGroupName = origGroup
		invokeCmdInput = origInput
	}()

	apiClient = client.NewClient(server.URL, "", http.DefaultClient)
	invokeCmdGroupName = "read-only"
	invokeCmdInput = `{}`

	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if err := runInvokeTool(cmd, []string{toolName}); err != nil {
		t.Fatalf("runInvokeTool returned error: %v", err)
	}
	if !bytes.Contains(out.Bytes(), []byte("ok")) {
		t.Fatalf("expected tool response in output, got %q", out.String())
	}
}

