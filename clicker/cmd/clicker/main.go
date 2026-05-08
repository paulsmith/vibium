package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"github.com/spf13/cobra"
	"github.com/vibium/clicker/internal/bidi"
	"github.com/vibium/clicker/internal/log"
)

// connectFromEnv reads VIBIUM_CONNECT_URL and VIBIUM_CONNECT_API_KEY from the environment.
// Returns the connect URL and any headers to send with the WebSocket connection.
func connectFromEnv() (string, http.Header) {
	if engine == "lightpanda" {
		return firstEnv("LIGHTPANDA_BIDI_URL", "LIGHTPANDA_WS_URL", "LIGHTPANDA_CONNECT_URL"), nil
	}
	if provider != "" {
		return connectFromProviderEnv(provider)
	}
	url := os.Getenv("VIBIUM_CONNECT_URL")
	apiKey := os.Getenv("VIBIUM_CONNECT_API_KEY")

	var headers http.Header
	if apiKey != "" {
		headers = make(http.Header)
		headers.Set("Authorization", "Bearer "+apiKey)
	}

	return url, headers
}

func autoConnectURL() string {
	if url := os.Getenv("VIBIUM_AUTO_CONNECT_URL"); url != "" {
		return url
	}
	ports := []int{9515, 9516, 9222, 9223}
	if raw := os.Getenv("VIBIUM_AUTO_CONNECT_PORT"); raw != "" {
		if port, err := strconv.Atoi(raw); err == nil {
			ports = append([]int{port}, ports...)
		}
	}
	for _, port := range ports {
		url := fmt.Sprintf("ws://127.0.0.1:%d/session", port)
		conn, err := bidi.Connect(url)
		if err == nil {
			conn.Close()
			return url
		}
	}
	return ""
}

var version = "dev"

// Global flags
var (
	headless          bool
	verbose           bool
	jsonOutput        bool
	profileDir        string
	sessionName       string
	chromeProfileName string
	provider          string
	autoConnect       bool
	engine            string
	extensions        []string
	initScripts       []string
	allowedDomains    []string
	actionPolicyPath  string
	maxOutput         int
	confirmActions    bool
	contentBoundaries bool
)

func main() {
	progName := filepath.Base(os.Args[0])

	rootCmd := &cobra.Command{
		Use:   progName,
		Short: "Browser automation for AI agents and humans",
		PersistentPreRun: func(cmd *cobra.Command, args []string) {
			cfg, err := loadConfig(configPath)
			if err != nil {
				printError(err)
				return
			}
			configLoaded = cfg
			applyConfigDefaults(cmd, cfg)
			if err := resolveProfileDefaults(); err != nil {
				printError(err)
				return
			}
			// Enable logging only if --verbose is used
			if verbose {
				log.Setup(log.LevelVerbose)
			}
		},
		Run: func(cmd *cobra.Command, args []string) {
			cmd.Help()
		},
	}

	// Add global flags for browser commands
	rootCmd.PersistentFlags().BoolVar(&headless, "headless", false, "Hide browser window (visible by default)")
	rootCmd.PersistentFlags().BoolVarP(&verbose, "verbose", "v", false, "Enable debug logging")
	rootCmd.PersistentFlags().BoolVar(&jsonOutput, "json", false, "Output as JSON")
	rootCmd.PersistentFlags().StringVar(&configPath, "config", "", "Path to vibium JSON config file")
	rootCmd.PersistentFlags().StringVar(&profileDir, "profile-dir", "", "Use a persistent Chrome profile directory")
	rootCmd.PersistentFlags().StringVar(&sessionName, "session-name", "", "Use a managed persistent Vibium session profile")
	rootCmd.PersistentFlags().StringVar(&chromeProfileName, "profile", "", "Copy and reuse a named local Chrome profile when launching")
	rootCmd.PersistentFlags().StringVar(&provider, "provider", "", "Remote browser provider (agentcore, browserbase, browserless, browser-use, kernel)")
	rootCmd.PersistentFlags().BoolVar(&autoConnect, "auto-connect", false, "Discover and connect to a local running WebDriver BiDi endpoint")
	rootCmd.PersistentFlags().StringVar(&engine, "engine", "chrome", "Browser engine: chrome or lightpanda")
	rootCmd.PersistentFlags().StringArrayVar(&extensions, "extension", nil, "Load a Chrome extension directory (repeatable)")
	rootCmd.PersistentFlags().StringArrayVar(&initScripts, "init-script", nil, "JavaScript file to run before page scripts (repeatable)")
	rootCmd.PersistentFlags().StringArrayVar(&allowedDomains, "allowed-domain", nil, "Allow navigation and network traffic only for this domain (repeatable)")
	rootCmd.PersistentFlags().StringVar(&actionPolicyPath, "action-policy", "", "JSON action policy with allow/deny command lists")
	rootCmd.PersistentFlags().IntVar(&maxOutput, "max-output", 0, "Maximum text output bytes before truncation")
	rootCmd.PersistentFlags().BoolVar(&confirmActions, "confirm-actions", false, "Prompt before daemon-backed browser actions")
	rootCmd.PersistentFlags().BoolVar(&contentBoundaries, "content-boundaries", false, "Wrap daemon text output in untrusted-content boundary markers")

	// Register all commands
	rootCmd.AddCommand(newVersionCmd())
	rootCmd.AddCommand(newPathsCmd())
	rootCmd.AddCommand(newDoctorCmd())
	rootCmd.AddCommand(newInstallCmd())
	rootCmd.AddCommand(newLaunchTestCmd())
	rootCmd.AddCommand(newWSTestCmd())
	rootCmd.AddCommand(newBiDiTestCmd())
	rootCmd.AddCommand(newBatchCmd())
	rootCmd.AddCommand(newChatCmd())
	rootCmd.AddCommand(newNavigateCmd())
	rootCmd.AddCommand(newScreenshotCmd())
	rootCmd.AddCommand(newEvalCmd())
	rootCmd.AddCommand(newFindCmd())
	rootCmd.AddCommand(newClickCmd())
	rootCmd.AddCommand(newTypeCmd())
	rootCmd.AddCommand(newServeCmd())
	rootCmd.AddCommand(newPipeCmd())
	rootCmd.AddCommand(newMCPCmd())
	rootCmd.AddCommand(newDaemonCmd())
	rootCmd.AddCommand(newTextCmd())
	rootCmd.AddCommand(newURLCmd())
	rootCmd.AddCommand(newTitleCmd())
	rootCmd.AddCommand(newHTMLCmd())
	rootCmd.AddCommand(newConsoleCmd())
	rootCmd.AddCommand(newErrorsCmd())
	rootCmd.AddCommand(newVitalsCmd())
	rootCmd.AddCommand(newReactCmd())
	rootCmd.AddCommand(newProfilerCmd())
	rootCmd.AddCommand(newInspectCmd())
	rootCmd.AddCommand(newDashboardCmd())
	rootCmd.AddCommand(newNetworkCmd())
	rootCmd.AddCommand(newClipboardCmd())
	rootCmd.AddCommand(newAuthCmd())
	rootCmd.AddCommand(newInitScriptCmd())
	rootCmd.AddCommand(newWaitCmd())
	rootCmd.AddCommand(newHoverCmd())
	rootCmd.AddCommand(newSelectCmd())
	rootCmd.AddCommand(newScrollCmd())
	rootCmd.AddCommand(newKeysCmd())
	rootCmd.AddCommand(newPagesCmd())
	rootCmd.AddCommand(newBackCmd())
	rootCmd.AddCommand(newForwardCmd())
	rootCmd.AddCommand(newReloadCmd())
	rootCmd.AddCommand(newStartCmd())
	rootCmd.AddCommand(newStopCmd())
	rootCmd.AddCommand(newQuitCmd())
	rootCmd.AddCommand(newFillCmd())
	rootCmd.AddCommand(newPressCmd())
	rootCmd.AddCommand(newCheckCmd())
	rootCmd.AddCommand(newUncheckCmd())
	rootCmd.AddCommand(newValueCmd())
	rootCmd.AddCommand(newAttrCmd())
	rootCmd.AddCommand(newA11yTreeCmd())
	rootCmd.AddCommand(newSleepCmd())
	rootCmd.AddCommand(newSkillCmd())
	rootCmd.AddCommand(newSkillsCmd())
	rootCmd.AddCommand(newMapCmd())
	rootCmd.AddCommand(newDiffCmd())
	rootCmd.AddCommand(newPDFCmd())
	rootCmd.AddCommand(newHighlightCmd())
	rootCmd.AddCommand(newDblClickCmd())
	rootCmd.AddCommand(newFocusCmd())
	rootCmd.AddCommand(newCountCmd())
	rootCmd.AddCommand(newDialogCmd())
	rootCmd.AddCommand(newCookiesCmd())
	rootCmd.AddCommand(newDragCmd())
	rootCmd.AddCommand(newViewportCmd())
	rootCmd.AddCommand(newWindowCmd())
	rootCmd.AddCommand(newFramesCmd())
	rootCmd.AddCommand(newFrameCmd())
	rootCmd.AddCommand(newUploadCmd())
	rootCmd.AddCommand(newRecordCmd())
	rootCmd.AddCommand(newDownloadCmd())

	// Subcommand groups
	rootCmd.AddCommand(newIsCmd())
	rootCmd.AddCommand(newPageCmd())
	rootCmd.AddCommand(newMouseCmd())
	rootCmd.AddCommand(newStorageCmd())

	// Renamed commands
	rootCmd.AddCommand(newGeolocationCmd())
	rootCmd.AddCommand(newContentCmd())
	rootCmd.AddCommand(newMediaCmd())

	rootCmd.Version = version
	rootCmd.SetVersionTemplate(progName + " v{{.Version}}\n")

	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
