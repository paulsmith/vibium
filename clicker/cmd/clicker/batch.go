package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/vibium/clicker/internal/agent"
)

func newBatchCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "batch [command...]",
		Short: "Run multiple browser commands in one CLI invocation",
		Example: `  vibium batch "go https://example.com" "map" "click @e1"
  echo '["go https://example.com","title"]' | vibium batch --json-input`,
		Run: func(cmd *cobra.Command, args []string) {
			jsonInput, _ := cmd.Flags().GetBool("json-input")
			bail, _ := cmd.Flags().GetBool("bail")
			commands := args
			if jsonInput {
				readCommands, err := readBatchCommands()
				if err != nil {
					printError(err)
					return
				}
				commands = readCommands
			}
			for _, line := range commands {
				result, err := runBatchCommand(line)
				if err != nil {
					if bail {
						printError(err)
						return
					}
					fmt.Fprintf(os.Stderr, "Error: %v\n", err)
					continue
				}
				printResult(result)
			}
		},
	}
	cmd.Flags().Bool("json-input", false, "Read a JSON array of command strings from stdin")
	cmd.Flags().Bool("bail", true, "Stop on the first failed command")
	return cmd
}

func readBatchCommands() ([]string, error) {
	var data []byte
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		data = append(data, scanner.Bytes()...)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	var commands []string
	if err := json.Unmarshal(data, &commands); err != nil {
		return nil, err
	}
	return commands, nil
}

func runBatchCommand(line string) (*agent.ToolsCallResult, error) {
	fields, err := splitCommandLine(line)
	if err != nil {
		return nil, err
	}
	if len(fields) == 0 {
		return &agent.ToolsCallResult{Content: []agent.Content{{Type: "text", Text: ""}}}, nil
	}
	switch fields[0] {
	case "go", "open", "navigate":
		if len(fields) != 2 {
			return nil, fmt.Errorf("%s requires url", fields[0])
		}
		return daemonCall("browser_navigate", map[string]interface{}{"url": fields[1]})
	case "map", "snapshot":
		return daemonCall("browser_map", map[string]interface{}{})
	case "click":
		if len(fields) != 2 {
			return nil, fmt.Errorf("click requires selector")
		}
		return daemonCall("browser_click", map[string]interface{}{"selector": fields[1]})
	case "fill":
		if len(fields) != 3 {
			return nil, fmt.Errorf("fill requires selector and text")
		}
		return daemonCall("browser_fill", map[string]interface{}{"selector": fields[1], "text": fields[2]})
	case "type":
		if len(fields) != 3 {
			return nil, fmt.Errorf("type requires selector and text")
		}
		return daemonCall("browser_type", map[string]interface{}{"selector": fields[1], "text": fields[2]})
	case "press", "keys":
		if len(fields) != 2 {
			return nil, fmt.Errorf("%s requires key", fields[0])
		}
		return daemonCall("browser_keys", map[string]interface{}{"keys": fields[1]})
	case "text":
		args := map[string]interface{}{}
		if len(fields) > 1 {
			args["selector"] = fields[1]
		}
		return daemonCall("browser_get_text", args)
	case "title":
		return daemonCall("browser_get_title", map[string]interface{}{})
	case "url":
		return daemonCall("browser_get_url", map[string]interface{}{})
	case "eval":
		if len(fields) != 2 {
			return nil, fmt.Errorf("eval requires expression")
		}
		return daemonCall("browser_evaluate", map[string]interface{}{"expression": fields[1]})
	case "viewport":
		return runBatchViewport(fields[1:])
	default:
		return runBatchSubcommand(fields)
	}
}

func runBatchViewport(fields []string) (*agent.ToolsCallResult, error) {
	if len(fields) == 0 {
		return daemonCall("browser_get_viewport", map[string]interface{}{})
	}
	if len(fields) >= 2 && fields[0] == "--device" {
		preset, ok := viewportDevicePreset(fields[1])
		if !ok {
			return nil, fmt.Errorf("unknown device preset: %s", fields[1])
		}
		return daemonCall("browser_set_viewport", map[string]interface{}{
			"width":            float64(preset.Width),
			"height":           float64(preset.Height),
			"devicePixelRatio": preset.DevicePixelRatio,
			"userAgent":        preset.UserAgent,
			"isMobile":         preset.IsMobile,
			"hasTouch":         preset.HasTouch,
		})
	}
	if len(fields) != 2 && len(fields) != 4 {
		return nil, fmt.Errorf("viewport requires no args, --device name, or width height [--dpr value]")
	}
	width, err := strconv.Atoi(fields[0])
	if err != nil {
		return nil, fmt.Errorf("invalid viewport width: %s", fields[0])
	}
	height, err := strconv.Atoi(fields[1])
	if err != nil {
		return nil, fmt.Errorf("invalid viewport height: %s", fields[1])
	}
	args := map[string]interface{}{"width": float64(width), "height": float64(height)}
	if len(fields) == 4 {
		if fields[2] != "--dpr" {
			return nil, fmt.Errorf("unknown viewport flag: %s", fields[2])
		}
		dpr, err := strconv.ParseFloat(fields[3], 64)
		if err != nil {
			return nil, fmt.Errorf("invalid viewport dpr: %s", fields[3])
		}
		args["devicePixelRatio"] = dpr
	}
	return daemonCall("browser_set_viewport", args)
}

func runBatchSubcommand(fields []string) (*agent.ToolsCallResult, error) {
	if fields[0] == "batch" {
		return nil, fmt.Errorf("nested batch commands are not supported")
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	args := append(batchForwardedGlobalArgs(), fields...)
	cmd := exec.Command(exe, args...)
	cmd.Stdin = os.Stdin
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%s failed: %w\n%s", strings.Join(fields, " "), err, string(out))
	}
	return &agent.ToolsCallResult{Content: []agent.Content{{Type: "text", Text: strings.TrimRight(string(out), "\n")}}}, nil
}

func batchForwardedGlobalArgs() []string {
	var args []string
	if headless {
		args = append(args, "--headless")
	}
	if jsonOutput {
		args = append(args, "--json")
	}
	if configPath != "" {
		args = append(args, "--config", configPath)
	}
	if profileDir != "" {
		args = append(args, "--profile-dir", profileDir)
	}
	if sessionName != "" {
		args = append(args, "--session-name", sessionName)
	}
	if chromeProfileName != "" {
		args = append(args, "--profile", chromeProfileName)
	}
	if provider != "" {
		args = append(args, "--provider", provider)
	}
	if autoConnect {
		args = append(args, "--auto-connect")
	}
	if engine != "" && engine != "chrome" {
		args = append(args, "--engine", engine)
	}
	for _, extension := range extensions {
		args = append(args, "--extension", extension)
	}
	for _, initScript := range initScripts {
		args = append(args, "--init-script", initScript)
	}
	for _, domain := range allowedDomains {
		args = append(args, "--allowed-domain", domain)
	}
	if actionPolicyPath != "" {
		args = append(args, "--action-policy", actionPolicyPath)
	}
	if maxOutput > 0 {
		args = append(args, "--max-output", fmt.Sprintf("%d", maxOutput))
	}
	if contentBoundaries {
		args = append(args, "--content-boundaries")
	}
	if verbose {
		args = append(args, "--verbose")
	}
	return args
}

func splitCommandLine(line string) ([]string, error) {
	var fields []string
	var b strings.Builder
	var quote rune
	escaped := false
	for _, r := range line {
		if escaped {
			b.WriteRune(r)
			escaped = false
			continue
		}
		if r == '\\' {
			escaped = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				b.WriteRune(r)
			}
			continue
		}
		if r == '\'' || r == '"' {
			quote = r
			continue
		}
		if r == ' ' || r == '\t' {
			if b.Len() > 0 {
				fields = append(fields, b.String())
				b.Reset()
			}
			continue
		}
		b.WriteRune(r)
	}
	if escaped {
		b.WriteRune('\\')
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated quote")
	}
	if b.Len() > 0 {
		fields = append(fields, b.String())
	}
	return fields, nil
}
