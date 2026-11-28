package cmd

import (
	"fmt"

	"github.com/spf13/cobra"
)

var syncCmd = &cobra.Command{
	Use:   "sync [name]",
	Short: "Sync an MCP Server's tools with its upstream",
	Long: "Read the current list of tools from an MCP server and bring the registry in line with it.\n" +
		"Tools that the server added are registered, tools it changed are refreshed and tools it removed are deregistered.\n" +
		"The enabled or disabled state of existing tools is kept.\n\n" +
		"Prompts and resources are not synced. To pick up their changes, register the server again with the --force option.",
	Args: cobra.ExactArgs(1),
	RunE: runSync,
	Annotations: map[string]string{
		"group": string(subCommandGroupBasic),
		"order": "6",
	},
}

func init() {
	rootCmd.AddCommand(syncCmd)
}

func runSync(cmd *cobra.Command, args []string) error {
	name := args[0]
	resp, err := apiClient.SyncServerTools(name)
	if err != nil {
		return fmt.Errorf("failed to sync MCP server %s: %w", name, err)
	}

	if len(resp.ToolsAdded)+len(resp.ToolsUpdated)+len(resp.ToolsRemoved) == 0 {
		cmd.Printf("MCP server '%s' is already in sync with its upstream.\n", resp.Name)
		return nil
	}

	cmd.Printf("MCP server '%s' synced with its upstream.\n", resp.Name)
	printToolSyncSection(cmd, "added", resp.ToolsAdded)
	printToolSyncSection(cmd, "updated", resp.ToolsUpdated)
	printToolSyncSection(cmd, "removed", resp.ToolsRemoved)
	return nil
}

func printToolSyncSection(cmd *cobra.Command, action string, tools []string) {
	if len(tools) == 0 {
		return
	}
	cmd.Println()
	cmd.Printf("Following MCP tools have been %s:\n", action)
	for _, tool := range tools {
		cmd.Printf("    - %s\n", tool)
	}
}
