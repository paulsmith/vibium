package main

import "github.com/spf13/cobra"

func newClipboardCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "clipboard",
		Short: "Read, write, or paste browser clipboard text",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			cmd.Help()
		},
	}

	readCmd := &cobra.Command{
		Use:   "read",
		Short: "Read clipboard text from the page",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			result, err := daemonCall("browser_clipboard_read", map[string]interface{}{})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}

	writeCmd := &cobra.Command{
		Use:   "write [text]",
		Short: "Write text to the page clipboard",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			result, err := daemonCall("browser_clipboard_write", map[string]interface{}{"text": args[0]})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}

	copyCmd := &cobra.Command{
		Use:   "copy",
		Short: "Copy selected page text to the browser clipboard",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			result, err := daemonCall("browser_clipboard_copy", map[string]interface{}{})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}

	pasteCmd := &cobra.Command{
		Use:   "paste [text]",
		Short: "Paste text into the focused element",
		Args:  cobra.MaximumNArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			callArgs := map[string]interface{}{}
			if len(args) == 1 {
				callArgs["text"] = args[0]
			}
			result, err := daemonCall("browser_clipboard_paste", callArgs)
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}

	cmd.AddCommand(readCmd)
	cmd.AddCommand(writeCmd)
	cmd.AddCommand(copyCmd)
	cmd.AddCommand(pasteCmd)
	return cmd
}
