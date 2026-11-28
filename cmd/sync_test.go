package cmd

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mcpjungle/mcpjungle/client"
	"github.com/mcpjungle/mcpjungle/pkg/testhelpers"
	"github.com/mcpjungle/mcpjungle/pkg/types"
	"github.com/spf13/cobra"
)

func TestSyncCommandStructure(t *testing.T) {
	t.Parallel()

	testhelpers.AssertEqual(t, "sync [name]", syncCmd.Use)
	testhelpers.AssertEqual(t, "Sync an MCP Server's tools with its upstream", syncCmd.Short)
	testhelpers.AssertNotNil(t, syncCmd.Long)
	testhelpers.AssertTrue(t, len(syncCmd.Long) > 0, "Long description should not be empty")

	annotationTests := []testhelpers.CommandAnnotationTest{
		{Key: "group", Expected: string(subCommandGroupBasic)},
		{Key: "order", Expected: "6"},
	}
	testhelpers.TestCommandAnnotations(t, syncCmd.Annotations, annotationTests)

	testhelpers.AssertNotNil(t, syncCmd.RunE)
	testhelpers.AssertNotNil(t, syncCmd.Args)
}

func TestSyncCommandLongDescriptionStatesWhatIsNotSynced(t *testing.T) {
	t.Parallel()

	longDesc := syncCmd.Long
	expectedPhrases := []string{
		"Read the current list of tools from an MCP server",
		"The enabled or disabled state of existing tools is kept",
		"Prompts and resources are not synced",
	}
	for _, phrase := range expectedPhrases {
		testhelpers.AssertTrue(t, testhelpers.Contains(longDesc, phrase),
			"Expected long description to contain: "+phrase)
	}
}

func TestRunSync_ListsTheToolsPerChange(t *testing.T) {
	var requestedPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestedPath = r.URL.Path
		_ = json.NewEncoder(w).Encode(types.ToolSyncResult{
			Name:         "everything",
			ToolsAdded:   []string{"everything__ping"},
			ToolsUpdated: []string{},
			ToolsRemoved: []string{"everything__gone"},
		})
	}))
	defer server.Close()
	origClient := apiClient
	defer func() { apiClient = origClient }()
	apiClient = client.NewClient(server.URL, "", http.DefaultClient)

	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)

	if err := runSync(cmd, []string{"everything"}); err != nil {
		t.Fatalf("runSync returned error: %v", err)
	}

	testhelpers.AssertEqual(t, "/api/v0/servers/everything/sync", requestedPath)

	output := out.String()
	for _, expected := range []string{"everything__ping", "everything__gone"} {
		testhelpers.AssertTrue(t, bytes.Contains([]byte(output), []byte(expected)),
			"expected output to contain "+expected+", got: "+output)
	}
	testhelpers.AssertFalse(t, bytes.Contains([]byte(output), []byte("updated")),
		"did not expect an updated section when no tool was updated, got: "+output)
}

func TestRunSync_ReportsAnUnchangedRegistry(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(types.ToolSyncResult{Name: "everything"})
	}))
	defer server.Close()
	origClient := apiClient
	defer func() { apiClient = origClient }()
	apiClient = client.NewClient(server.URL, "", http.DefaultClient)

	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)

	if err := runSync(cmd, []string{"everything"}); err != nil {
		t.Fatalf("runSync returned error: %v", err)
	}

	testhelpers.AssertTrue(t, bytes.Contains(out.Bytes(), []byte("already in sync")),
		"expected output to say the registry is in sync, got: "+out.String())
}

func TestRunSync_FailsOnAnUnknownServer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"server not found"}`))
	}))
	defer server.Close()
	origClient := apiClient
	defer func() { apiClient = origClient }()
	apiClient = client.NewClient(server.URL, "", http.DefaultClient)

	err := runSync(&cobra.Command{}, []string{"missing"})
	testhelpers.AssertError(t, err)
}
