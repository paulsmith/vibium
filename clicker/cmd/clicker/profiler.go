package main

import "github.com/spf13/cobra"

func newProfilerCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "profiler",
		Short: "Capture lightweight page performance profile data",
	}

	startCmd := &cobra.Command{
		Use:   "start",
		Short: "Start page profiling",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			result, err := daemonCall("browser_profiler_start", map[string]interface{}{})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}

	stopCmd := &cobra.Command{
		Use:   "stop",
		Short: "Stop page profiling and print profile data",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			result, err := daemonCall("browser_profiler_stop", map[string]interface{}{})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}

	cmd.AddCommand(startCmd)
	cmd.AddCommand(stopCmd)
	return cmd
}
