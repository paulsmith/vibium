package main

import (
	"github.com/spf13/cobra"
	"github.com/vibium/clicker/internal/daemon"
)

func newStopCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "stop",
		Short: "Stop the browser session",
		Example: `  vibium stop
  # Stop the browser and daemon`,
		Args: cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			stopBrowserAndDaemon()
		},
	}
}

func newQuitCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "quit",
		Short: "Stop the browser session",
		Example: `  vibium quit
  # Stop the browser and daemon`,
		Args: cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			stopBrowserAndDaemon()
		},
	}
}

func stopBrowserAndDaemon() {
	result, err := daemonCall("browser_stop", map[string]interface{}{})
	if err != nil {
		printError(err)
		return
	}
	printResult(result)
	_ = daemon.Shutdown()
}
