package cmd

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mcpjungle/mcpjungle/client"
	"github.com/mcpjungle/mcpjungle/pkg/types"
	"github.com/spf13/cobra"
)

func TestRunInvokeToolGroupMembership(t *testing.T) {
	const toolName = "host-readonly__host_ollama_health"
	const membershipError = "tool '" + toolName + "' is not available in group 'read-only'"
	tests := []struct {
		name             string
		includedTools    []string
		includedServers  []string
		excludedTools    []string
		effectiveTools   []string
		resolutionStatus int
		malformedJSON    bool
		wantError        string
	}{
		{
			name:            "tool from included server",
			includedServers: []string{"host-readonly"},
			effectiveTools:  []string{toolName},
		},
		{
			name:           "explicitly included tool",
			includedTools:  []string{toolName},
			effectiveTools: []string{toolName},
		},
		{
			name:            "excluded tool from included server",
			includedServers: []string{"host-readonly"},
			excludedTools:   []string{toolName},
			effectiveTools:  []string{"host-readonly__other"},
			wantError:       membershipError,
		},
		{
			name:           "explicitly included and excluded tool",
			includedTools:  []string{toolName, "other__tool"},
			excludedTools:  []string{toolName},
			effectiveTools: []string{"other__tool"},
			wantError:      membershipError,
		},
		{
			name:           "tool outside group",
			includedTools:  []string{"other__tool"},
			effectiveTools: []string{"other__tool"},
			wantError:      membershipError,
		},
		{
			name:             "effective tools API failure",
			includedTools:    []string{toolName},
			resolutionStatus: http.StatusInternalServerError,
			wantError:        "failed to resolve effective tools for group 'read-only'",
		},
		{
			name:          "invalid effective tools response",
			includedTools: []string{toolName},
			malformedJSON: true,
			wantError:     "failed to resolve effective tools for group 'read-only'",
		},
	}

	// These tests mutate CLI globals and must run sequentially.
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var resolutionCalls, invokeCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v0/tool-groups/read-only":
					_ = json.NewEncoder(w).Encode(types.GetToolGroupResponse{
						ToolGroup: &types.ToolGroup{
							Name:            "read-only",
							IncludedTools:   tt.includedTools,
							IncludedServers: tt.includedServers,
							ExcludedTools:   tt.excludedTools,
						},
					})
				case "/api/v0/tool-groups/read-only/effective-tools":
					resolutionCalls.Add(1)
					if tt.resolutionStatus != 0 {
						w.WriteHeader(tt.resolutionStatus)
						_, _ = w.Write([]byte(`{"error":"resolution failed"}`))
						return
					}
					if tt.malformedJSON {
						_, _ = w.Write([]byte(`{"tools":`))
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"tools": tt.effectiveTools})
				case "/api/v0/tools/invoke":
					invokeCalls.Add(1)
					_ = json.NewEncoder(w).Encode(&types.ToolInvokeResult{
						Content: []map[string]any{{"type": "text", "text": "ok"}},
					})
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			origClient := apiClient
			origGroup := invokeCmdGroupName
			origInput := invokeCmdInput
			t.Cleanup(func() {
				apiClient = origClient
				invokeCmdGroupName = origGroup
				invokeCmdInput = origInput
			})

			apiClient = client.NewClient(server.URL, "", server.Client())
			invokeCmdGroupName = "read-only"
			invokeCmdInput = `{}`

			cmd := &cobra.Command{}
			var out bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			err := runInvokeTool(cmd, []string{toolName})
			if got := resolutionCalls.Load(); got != 1 {
				t.Errorf("expected one effective-tools request, got %d", got)
			}
			if tt.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantError) {
					t.Errorf("expected error containing %q, got %v", tt.wantError, err)
				}
				if got := invokeCalls.Load(); got != 0 {
					t.Errorf("expected no invocation after rejection or resolution failure, got %d", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("runInvokeTool returned error: %v", err)
			}
			if got := invokeCalls.Load(); got != 1 {
				t.Errorf("expected one invocation, got %d", got)
			}
			if !bytes.Contains(out.Bytes(), []byte("ok")) {
				t.Fatalf("expected tool response in output, got %q", out.String())
			}
		})
	}
}
