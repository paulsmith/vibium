package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

func newChatCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "chat [instruction]",
		Short: "Ask an LLM to translate an instruction into Vibium commands",
		Args:  cobra.RangeArgs(0, 1),
		Run: func(cmd *cobra.Command, args []string) {
			printPrompt, _ := cmd.Flags().GetBool("print-prompt")
			planOnly, _ := cmd.Flags().GetBool("plan")
			repl, _ := cmd.Flags().GetBool("repl")
			if len(args) == 0 || repl {
				runChatREPL(printPrompt, planOnly)
				return
			}
			prompt := buildChatPrompt(args[0])
			if printPrompt {
				fmt.Print(prompt)
				return
			}
			commands, err := chatCommands(prompt)
			if err != nil {
				printError(err)
				return
			}
			for _, command := range commands {
				fmt.Printf("$ vibium %s\n", command)
				if planOnly {
					continue
				}
				result, err := runBatchCommand(command)
				if err != nil {
					printError(err)
					return
				}
				printResult(result)
			}
		},
	}
	cmd.Flags().Bool("print-prompt", false, "Print the prompt without calling a model")
	cmd.Flags().Bool("plan", false, "Print planned commands without executing them")
	cmd.Flags().Bool("repl", false, "Run an interactive chat loop")
	return cmd
}

func runChatREPL(printPrompt, planOnly bool) {
	scanner := bufio.NewScanner(os.Stdin)
	for {
		fmt.Fprint(os.Stderr, "vibium chat> ")
		if !scanner.Scan() {
			break
		}
		instruction := strings.TrimSpace(scanner.Text())
		if instruction == "" {
			continue
		}
		if instruction == "exit" || instruction == "quit" {
			break
		}
		prompt := buildChatPrompt(instruction)
		if printPrompt {
			fmt.Print(prompt)
			continue
		}
		commands, err := chatCommands(prompt)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			continue
		}
		for _, command := range commands {
			fmt.Printf("$ vibium %s\n", command)
			if planOnly {
				continue
			}
			result, err := runBatchCommand(command)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				break
			}
			printResult(result)
		}
	}
	if err := scanner.Err(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
	}
}

func buildChatPrompt(instruction string) string {
	parts := []string{
		"You are controlling Vibium. Return only a JSON array of Vibium command strings.",
		"Use commands such as go, map, click, fill, text, title, url, wait, screenshot, eval.",
		"User instruction: " + instruction,
	}
	if result, err := daemonCall("browser_get_url", map[string]interface{}{}); err == nil {
		parts = append(parts, "Current URL: "+extractText(result))
	}
	if result, err := daemonCall("browser_get_title", map[string]interface{}{}); err == nil {
		parts = append(parts, "Current title: "+extractText(result))
	}
	if result, err := daemonCall("browser_map", map[string]interface{}{"format": "json"}); err == nil {
		parts = append(parts, "Current map JSON: "+extractText(result))
	}
	return strings.Join(parts, "\n") + "\n"
}

func chatCommands(prompt string) ([]string, error) {
	apiKey := os.Getenv("VIBIUM_CHAT_API_KEY")
	if apiKey == "" {
		return nil, fmt.Errorf("VIBIUM_CHAT_API_KEY is required, or use --print-prompt")
	}
	baseURL := os.Getenv("VIBIUM_CHAT_BASE_URL")
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1/chat/completions"
	}
	model := os.Getenv("VIBIUM_CHAT_MODEL")
	if model == "" {
		model = "gpt-4.1-mini"
	}
	body := map[string]interface{}{
		"model": model,
		"messages": []map[string]string{
			{"role": "system", "content": "Return only JSON. No markdown."},
			{"role": "user", "content": prompt},
		},
	}
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodPost, baseURL, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("chat request failed: HTTP %d: %s", resp.StatusCode, string(respBody))
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, err
	}
	if len(parsed.Choices) == 0 {
		return nil, fmt.Errorf("chat response had no choices")
	}
	var commands []string
	if err := json.Unmarshal([]byte(strings.TrimSpace(parsed.Choices[0].Message.Content)), &commands); err != nil {
		return nil, fmt.Errorf("chat response was not a JSON command array: %w", err)
	}
	return commands, nil
}
