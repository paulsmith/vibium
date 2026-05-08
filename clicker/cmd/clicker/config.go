package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/spf13/cobra"
)

type cliConfig struct {
	Headless          *bool                      `json:"headless,omitempty"`
	ScreenshotDir     *string                    `json:"screenshotDir,omitempty"`
	ProfileDir        string                     `json:"profileDir,omitempty"`
	SessionName       string                     `json:"sessionName,omitempty"`
	Profile           string                     `json:"profile,omitempty"`
	Provider          string                     `json:"provider,omitempty"`
	AutoConnect       *bool                      `json:"autoConnect,omitempty"`
	Engine            string                     `json:"engine,omitempty"`
	Extensions        []string                   `json:"extensions,omitempty"`
	InitScripts       []string                   `json:"initScripts,omitempty"`
	AllowedDomains    []string                   `json:"allowedDomains,omitempty"`
	ActionPolicy      string                     `json:"actionPolicy,omitempty"`
	MaxOutput         int                        `json:"maxOutput,omitempty"`
	ConfirmActions    *bool                      `json:"confirmActions,omitempty"`
	ContentBoundaries *bool                      `json:"contentBoundaries,omitempty"`
	ConnectURL        string                     `json:"connectUrl,omitempty"`
	ConnectAPIKey     string                     `json:"connectApiKey,omitempty"`
	Env               map[string]string          `json:"env,omitempty"`
	Commands          map[string]json.RawMessage `json:"commands,omitempty"`
}

var (
	configPath          string
	configLoaded        cliConfig
	configScreenshotDir string
)

func loadConfig(path string) (cliConfig, error) {
	if path == "" {
		path = defaultConfigPath()
	}
	if path == "" {
		return cliConfig{}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cliConfig{}, nil
		}
		return cliConfig{}, err
	}
	var cfg cliConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cliConfig{}, fmt.Errorf("parse config %s: %w", path, err)
	}
	return cfg, nil
}

func defaultConfigPath() string {
	if _, err := os.Stat("vibium.json"); err == nil {
		return "vibium.json"
	}
	if _, err := os.Stat("agent-browser.json"); err == nil {
		return "agent-browser.json"
	}

	var base string
	switch runtime.GOOS {
	case "windows":
		base = os.Getenv("APPDATA")
	case "darwin":
		if home, err := os.UserHomeDir(); err == nil {
			base = filepath.Join(home, "Library", "Application Support")
		}
	default:
		base = os.Getenv("XDG_CONFIG_HOME")
		if base == "" {
			if home, err := os.UserHomeDir(); err == nil {
				base = filepath.Join(home, ".config")
			}
		}
	}
	if base == "" {
		return ""
	}
	return filepath.Join(base, "vibium", "config.json")
}

func applyConfigDefaults(cmd *cobra.Command, cfg cliConfig) {
	if cfg.Headless != nil && !cmd.Root().PersistentFlags().Changed("headless") {
		headless = *cfg.Headless
	}
	if cfg.ScreenshotDir != nil {
		configScreenshotDir = *cfg.ScreenshotDir
	}
	if cfg.ProfileDir != "" && !cmd.Root().PersistentFlags().Changed("profile-dir") {
		profileDir = cfg.ProfileDir
	}
	if cfg.SessionName != "" && !cmd.Root().PersistentFlags().Changed("session-name") {
		sessionName = cfg.SessionName
	}
	if cfg.Profile != "" && !cmd.Root().PersistentFlags().Changed("profile") {
		chromeProfileName = cfg.Profile
	}
	if cfg.Provider != "" && !cmd.Root().PersistentFlags().Changed("provider") {
		provider = cfg.Provider
	}
	if cfg.AutoConnect != nil && !cmd.Root().PersistentFlags().Changed("auto-connect") {
		autoConnect = *cfg.AutoConnect
	}
	if cfg.Engine != "" && !cmd.Root().PersistentFlags().Changed("engine") {
		engine = cfg.Engine
	}
	if len(cfg.Extensions) > 0 && !cmd.Root().PersistentFlags().Changed("extension") {
		extensions = cfg.Extensions
	}
	if len(cfg.InitScripts) > 0 && !cmd.Root().PersistentFlags().Changed("init-script") {
		initScripts = cfg.InitScripts
	}
	if len(cfg.AllowedDomains) > 0 && !cmd.Root().PersistentFlags().Changed("allowed-domain") {
		allowedDomains = cfg.AllowedDomains
	}
	if cfg.ActionPolicy != "" && !cmd.Root().PersistentFlags().Changed("action-policy") {
		actionPolicyPath = cfg.ActionPolicy
	}
	if cfg.MaxOutput > 0 && !cmd.Root().PersistentFlags().Changed("max-output") {
		maxOutput = cfg.MaxOutput
	}
	if cfg.ConfirmActions != nil && !cmd.Root().PersistentFlags().Changed("confirm-actions") {
		confirmActions = *cfg.ConfirmActions
	}
	if cfg.ContentBoundaries != nil && !cmd.Root().PersistentFlags().Changed("content-boundaries") {
		contentBoundaries = *cfg.ContentBoundaries
	}
	if cfg.ConnectURL != "" && os.Getenv("VIBIUM_CONNECT_URL") == "" {
		_ = os.Setenv("VIBIUM_CONNECT_URL", cfg.ConnectURL)
	}
	if cfg.ConnectAPIKey != "" && os.Getenv("VIBIUM_CONNECT_API_KEY") == "" {
		_ = os.Setenv("VIBIUM_CONNECT_API_KEY", cfg.ConnectAPIKey)
	}
	for key, value := range cfg.Env {
		if os.Getenv(key) == "" {
			_ = os.Setenv(key, value)
		}
	}
	applyCommandDefaults(cmd, cfg)
}

func applyCommandDefaults(cmd *cobra.Command, cfg cliConfig) {
	if len(cfg.Commands) == 0 {
		return
	}
	commandConfig, ok := cfg.Commands[cmd.CommandPath()]
	if !ok {
		commandConfig, ok = cfg.Commands[cmd.Name()]
	}
	if !ok {
		return
	}
	values := map[string]interface{}{}
	if err := json.Unmarshal(commandConfig, &values); err != nil {
		return
	}
	for key, value := range values {
		flag := cmd.Flags().Lookup(key)
		if flag == nil {
			flag = cmd.PersistentFlags().Lookup(key)
		}
		if flag == nil || flag.Changed {
			continue
		}
		_ = flag.Value.Set(fmt.Sprintf("%v", value))
	}
}
