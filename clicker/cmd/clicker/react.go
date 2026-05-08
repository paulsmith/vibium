package main

import "github.com/spf13/cobra"

func newReactCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "react",
		Short: "Inspect React apps through the React DevTools hook",
	}

	treeCmd := &cobra.Command{
		Use:   "tree",
		Short: "Print the React fiber tree",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			result, err := daemonCall("browser_react_tree", map[string]interface{}{})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}

	inspectCmd := &cobra.Command{
		Use:   "inspect [fiber-id]",
		Short: "Inspect a React fiber from the last tree scan",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			result, err := daemonCall("browser_react_inspect", map[string]interface{}{"fiberId": args[0]})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}

	rendersCmd := &cobra.Command{
		Use:   "renders",
		Short: "Track React commit activity",
	}
	rendersStartCmd := &cobra.Command{
		Use:   "start",
		Short: "Start tracking React commits",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			result, err := daemonCall("browser_react_renders_start", map[string]interface{}{})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}
	rendersStopCmd := &cobra.Command{
		Use:   "stop",
		Short: "Stop tracking React commits",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			result, err := daemonCall("browser_react_renders_stop", map[string]interface{}{})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}
	rendersCmd.AddCommand(rendersStartCmd)
	rendersCmd.AddCommand(rendersStopCmd)

	suspenseCmd := &cobra.Command{
		Use:   "suspense",
		Short: "List React Suspense boundaries",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			result, err := daemonCall("browser_react_suspense", map[string]interface{}{})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}

	cmd.AddCommand(treeCmd)
	cmd.AddCommand(inspectCmd)
	cmd.AddCommand(rendersCmd)
	cmd.AddCommand(suspenseCmd)
	return cmd
}
