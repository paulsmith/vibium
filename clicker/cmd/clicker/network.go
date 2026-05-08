package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

func newNetworkCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "network",
		Short: "Inspect captured network activity",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			cmd.Help()
		},
	}

	requestsCmd := &cobra.Command{
		Use:   "requests",
		Short: "List buffered network request and response events",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			filter, _ := cmd.Flags().GetString("filter")
			method, _ := cmd.Flags().GetString("method")
			typ, _ := cmd.Flags().GetString("type")
			status, _ := cmd.Flags().GetInt("status")
			clear, _ := cmd.Flags().GetBool("clear")
			callArgs := map[string]interface{}{
				"filter": filter,
				"method": method,
				"type":   typ,
				"clear":  clear,
			}
			if status != 0 {
				callArgs["status"] = status
			}
			result, err := daemonCall("browser_network_requests", callArgs)
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}
	requestsCmd.Flags().String("filter", "", "Only show events whose URL contains this text")
	requestsCmd.Flags().String("method", "", "Only show events with this HTTP method")
	requestsCmd.Flags().String("type", "", "Only show events with this initiator type")
	requestsCmd.Flags().Int("status", 0, "Only show response events with this HTTP status")
	requestsCmd.Flags().Bool("clear", false, "Clear the buffered events after listing")

	routeCmd := &cobra.Command{
		Use:   "route [pattern]",
		Short: "Add a stateful network route",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			action := "continue"
			abort, _ := cmd.Flags().GetBool("abort")
			body, _ := cmd.Flags().GetString("body")
			bodyFile, _ := cmd.Flags().GetString("body-file")
			status, _ := cmd.Flags().GetInt("status")
			contentType, _ := cmd.Flags().GetString("content-type")
			headersJSON, _ := cmd.Flags().GetString("headers")
			if abort {
				action = "abort"
			}
			if bodyFile != "" {
				data, err := os.ReadFile(bodyFile)
				if err != nil {
					printError(err)
					return
				}
				body = string(data)
			}
			if body != "" {
				action = "fulfill"
			}
			callArgs := map[string]interface{}{
				"pattern":     args[0],
				"action":      action,
				"body":        body,
				"status":      status,
				"contentType": contentType,
			}
			if headersJSON != "" {
				var headers map[string]interface{}
				if err := json.Unmarshal([]byte(headersJSON), &headers); err != nil {
					printError(fmt.Errorf("invalid --headers JSON: %w", err))
					return
				}
				callArgs["headers"] = headers
			}
			result, err := daemonCall("browser_network_route", callArgs)
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}
	routeCmd.Flags().Bool("abort", false, "Abort matching requests")
	routeCmd.Flags().String("body", "", "Fulfill matching requests with this response body")
	routeCmd.Flags().String("body-file", "", "Fulfill matching requests with response body from file")
	routeCmd.Flags().Int("status", 200, "Fulfill response status")
	routeCmd.Flags().String("content-type", "", "Fulfill response Content-Type")
	routeCmd.Flags().String("headers", "", "Fulfill response headers as JSON object")

	unrouteCmd := &cobra.Command{
		Use:   "unroute [pattern]",
		Short: "Remove network routes, or all routes when no pattern is provided",
		Args:  cobra.MaximumNArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			callArgs := map[string]interface{}{}
			if len(args) == 1 {
				callArgs["pattern"] = args[0]
			}
			result, err := daemonCall("browser_network_unroute", callArgs)
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}

	routesCmd := &cobra.Command{
		Use:   "routes",
		Short: "List active network routes",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			result, err := daemonCall("browser_network_routes", map[string]interface{}{})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}

	harCmd := &cobra.Command{
		Use:   "har",
		Short: "Record HAR files from buffered network events",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			cmd.Help()
		},
	}
	harStartCmd := &cobra.Command{
		Use:   "start",
		Short: "Start HAR recording",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			result, err := daemonCall("browser_network_har_start", map[string]interface{}{})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}
	harStopCmd := &cobra.Command{
		Use:   "stop",
		Short: "Stop HAR recording and save a HAR file",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			output, _ := cmd.Flags().GetString("output")
			result, err := daemonCall("browser_network_har_stop", map[string]interface{}{"path": output})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}
	harStopCmd.Flags().StringP("output", "o", "network.har", "Output HAR path")
	harCmd.AddCommand(harStartCmd)
	harCmd.AddCommand(harStopCmd)

	cmd.AddCommand(requestsCmd)
	cmd.AddCommand(routeCmd)
	cmd.AddCommand(unrouteCmd)
	cmd.AddCommand(routesCmd)
	cmd.AddCommand(harCmd)
	return cmd
}
