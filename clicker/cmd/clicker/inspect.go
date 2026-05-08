package main

import (
	"fmt"
	"os/exec"
	"runtime"

	"github.com/spf13/cobra"
)

func newInspectCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "inspect",
		Short: "Print or open the current page DevTools URL",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			open, _ := cmd.Flags().GetBool("open")
			result, err := daemonCall("browser_inspect", map[string]interface{}{})
			if err != nil {
				printError(err)
				return
			}
			if open {
				url := extractText(result)
				if err := openExternalURL(url); err != nil {
					printError(err)
					return
				}
			}
			printResult(result)
		},
	}
	cmd.Flags().Bool("open", false, "Open the DevTools URL in the default browser")
	return cmd
}

func openExternalURL(url string) error {
	var command string
	var args []string
	switch runtime.GOOS {
	case "darwin":
		command = "open"
		args = []string{url}
	case "windows":
		command = "rundll32"
		args = []string{"url.dll,FileProtocolHandler", url}
	default:
		command = "xdg-open"
		args = []string{url}
	}
	if err := exec.Command(command, args...).Start(); err != nil {
		return fmt.Errorf("open DevTools URL: %w", err)
	}
	return nil
}
