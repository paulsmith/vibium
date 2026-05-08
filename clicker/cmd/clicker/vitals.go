package main

import "github.com/spf13/cobra"

func newVitalsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "vitals",
		Short: "Report page Web Vitals and navigation timing metrics",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			result, err := daemonCall("browser_vitals", map[string]interface{}{})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}
}
