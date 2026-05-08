package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

func connectFromProviderEnv(name string) (string, http.Header) {
	headers := make(http.Header)
	keyEnv := ""
	createEnv := ""
	bodyEnv := ""
	url := ""
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "agentcore":
		url = firstEnv("AGENTCORE_WS_URL", "AGENTCORE_CONNECT_URL")
		keyEnv = "AGENTCORE_API_KEY"
		createEnv = "AGENTCORE_CREATE_URL"
		bodyEnv = "AGENTCORE_CREATE_BODY"
	case "browserbase":
		url = firstEnv("BROWSERBASE_WS_URL", "BROWSERBASE_CONNECT_URL")
		keyEnv = "BROWSERBASE_API_KEY"
		createEnv = "BROWSERBASE_CREATE_URL"
		bodyEnv = "BROWSERBASE_CREATE_BODY"
	case "browserless":
		url = firstEnv("BROWSERLESS_WS_URL", "BROWSERLESS_CONNECT_URL")
		keyEnv = "BROWSERLESS_API_KEY"
		createEnv = "BROWSERLESS_CREATE_URL"
		bodyEnv = "BROWSERLESS_CREATE_BODY"
	case "browser-use", "browseruse":
		url = firstEnv("BROWSER_USE_WS_URL", "BROWSER_USE_CONNECT_URL")
		keyEnv = "BROWSER_USE_API_KEY"
		createEnv = "BROWSER_USE_CREATE_URL"
		bodyEnv = "BROWSER_USE_CREATE_BODY"
	case "kernel":
		url = firstEnv("KERNEL_WS_URL", "KERNEL_CONNECT_URL")
		keyEnv = "KERNEL_API_KEY"
		createEnv = "KERNEL_CREATE_URL"
		bodyEnv = "KERNEL_CREATE_BODY"
	default:
		url = os.Getenv("VIBIUM_CONNECT_URL")
		keyEnv = "VIBIUM_CONNECT_API_KEY"
		createEnv = "VIBIUM_PROVIDER_CREATE_URL"
		bodyEnv = "VIBIUM_PROVIDER_CREATE_BODY"
	}
	if key := os.Getenv(keyEnv); key != "" {
		headers.Set("Authorization", "Bearer "+key)
	}
	if url == "" {
		if created, err := createProviderSession(os.Getenv(createEnv), os.Getenv(bodyEnv), headers); err == nil {
			url = created
		}
	}
	if len(headers) == 0 {
		headers = nil
	}
	return url, headers
}

func createProviderSession(endpoint, body string, headers http.Header) (string, error) {
	if endpoint == "" {
		return "", fmt.Errorf("provider create URL is not configured")
	}
	if body == "" {
		body = "{}"
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewBufferString(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	for name, values := range headers {
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("provider create failed: HTTP %d: %s", resp.StatusCode, string(data))
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(data, &payload); err != nil {
		return "", err
	}
	if url := findProviderConnectURL(payload); url != "" {
		return url, nil
	}
	return "", fmt.Errorf("provider create response did not include a connect URL")
}

func findProviderConnectURL(value interface{}) string {
	switch v := value.(type) {
	case map[string]interface{}:
		for _, key := range []string{"wsUrl", "webSocketDebuggerUrl", "browserWSEndpoint", "connectUrl", "connectionUrl", "endpoint", "url"} {
			if raw, ok := v[key].(string); ok && isProviderConnectURL(raw) {
				return raw
			}
		}
		for _, child := range v {
			if url := findProviderConnectURL(child); url != "" {
				return url
			}
		}
	case []interface{}:
		for _, child := range v {
			if url := findProviderConnectURL(child); url != "" {
				return url
			}
		}
	}
	return ""
}

func isProviderConnectURL(url string) bool {
	return strings.HasPrefix(url, "ws://") || strings.HasPrefix(url, "wss://") || strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://")
}

func firstEnv(names ...string) string {
	for _, name := range names {
		if value := os.Getenv(name); value != "" {
			return value
		}
	}
	return ""
}
