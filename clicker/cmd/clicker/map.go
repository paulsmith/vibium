package main

import (
	"github.com/spf13/cobra"
)

func newMapCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "map",
		Short: "Map interactive page elements with @refs",
		Example: `  vibium map
  # Lists interactive elements with refs like @e1, @e2
  # Use refs with other commands: vibium click @e1

  vibium map --selector "nav"
  # Only map elements inside the <nav> element

  vibium map --urls --compact
  # Print compact URL targets`,
		Args: cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			toolArgs := map[string]interface{}{}
			if sel, _ := cmd.Flags().GetString("selector"); sel != "" {
				toolArgs["selector"] = sel
			}
			if scope, _ := cmd.Flags().GetString("scope"); scope != "" {
				toolArgs["selector"] = scope
			}
			if urls, _ := cmd.Flags().GetBool("urls"); urls {
				toolArgs["urls"] = true
			}
			if compact, _ := cmd.Flags().GetBool("compact"); compact {
				toolArgs["compact"] = true
			}
			if depth, _ := cmd.Flags().GetInt("depth"); depth > 0 {
				toolArgs["depth"] = depth
			}
			if format, _ := cmd.Flags().GetString("format"); format != "" {
				toolArgs["format"] = format
			}
			result, err := daemonCall("browser_map", toolArgs)
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}

	cmd.Flags().String("selector", "", "Scope to elements within this CSS selector")
	cmd.Flags().StringP("scope", "s", "", "Alias for --selector")
	cmd.Flags().BoolP("urls", "u", false, "Show element target URLs")
	cmd.Flags().BoolP("compact", "c", false, "Use compact output")
	cmd.Flags().BoolP("interactive", "i", true, "Only include interactive elements")
	cmd.Flags().IntP("depth", "d", 0, "Maximum DOM ancestor depth to include in compact labels")
	cmd.Flags().String("format", "", "Output format: text or json")

	return cmd
}
