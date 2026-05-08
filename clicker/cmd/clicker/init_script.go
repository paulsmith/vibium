package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

func newInitScriptCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "init-script",
		Short: "Manage scripts that run before page scripts",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			cmd.Help()
		},
	}

	addCmd := &cobra.Command{
		Use:   "add [path]",
		Short: "Add a preload script from a JavaScript file",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			userContext, _ := cmd.Flags().GetString("user-context")
			data, err := os.ReadFile(args[0])
			if err != nil {
				printError(fmt.Errorf("failed to read init script: %w", err))
				return
			}
			result, err := daemonCall("browser_add_init_script", map[string]interface{}{
				"script":      string(data),
				"userContext": userContext,
			})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}
	addCmd.Flags().String("user-context", "default", "Browser user context to scope the script to")

	removeCmd := &cobra.Command{
		Use:   "remove [script-id]",
		Short: "Remove a preload script by ID",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			result, err := daemonCall("browser_remove_init_script", map[string]interface{}{"script": args[0]})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}

	cmd.AddCommand(addCmd)
	cmd.AddCommand(removeCmd)
	return cmd
}
