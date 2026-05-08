package main

import "github.com/spf13/cobra"

func newConsoleCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "console",
		Short: "Show buffered page console messages",
		Example: `  vibium console
  # Print console messages emitted since the last read

  vibium console --clear
  # Clear buffered console messages without printing them`,
		Args: cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			clear, _ := cmd.Flags().GetBool("clear")
			result, err := daemonCall("browser_console", map[string]interface{}{"clear": clear})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}
	cmd.Flags().Bool("clear", false, "Clear buffered messages without printing")
	return cmd
}

func newErrorsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "errors",
		Short: "Show buffered uncaught page errors",
		Example: `  vibium errors
  # Print uncaught JavaScript errors emitted since the last read

  vibium errors --clear
  # Clear buffered page errors without printing them`,
		Args: cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			clear, _ := cmd.Flags().GetBool("clear")
			result, err := daemonCall("browser_errors", map[string]interface{}{"clear": clear})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}
	cmd.Flags().Bool("clear", false, "Clear buffered errors without printing")
	return cmd
}
