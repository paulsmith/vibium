package main

import (
	"github.com/spf13/cobra"
)

func newKeysCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "keys [keys]",
		Short: "Press a key or key combination",
		Example: `  vibium keys Enter
  # Press Enter

  vibium keys "Control+a"
  # Select all

  vibium keys "Shift+Tab"
  # Shift+Tab to previous field

  vibium keys down Shift
  vibium keys type hello
  vibium keys insert hello
  vibium keys up Shift`,
		Args: cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			keys := args[0]

			result, err := daemonCall("browser_keys", map[string]interface{}{"keys": keys})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}

	downCmd := &cobra.Command{
		Use:   "down [key]",
		Short: "Hold a key down",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			result, err := daemonCall("browser_key_down", map[string]interface{}{"key": args[0]})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}

	upCmd := &cobra.Command{
		Use:   "up [key]",
		Short: "Release a held key",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			result, err := daemonCall("browser_key_up", map[string]interface{}{"key": args[0]})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}

	typeCmd := &cobra.Command{
		Use:   "type [text]",
		Short: "Type text into the focused element",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			result, err := daemonCall("browser_keyboard_type", map[string]interface{}{"text": args[0]})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}

	insertCmd := &cobra.Command{
		Use:   "insert [text]",
		Short: "Insert text into the focused element without key events",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			result, err := daemonCall("browser_insert_text", map[string]interface{}{"text": args[0]})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}

	cmd.AddCommand(downCmd)
	cmd.AddCommand(upCmd)
	cmd.AddCommand(typeCmd)
	cmd.AddCommand(insertCmd)
	return cmd
}
