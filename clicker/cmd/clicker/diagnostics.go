package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
	"github.com/vibium/clicker/internal/bidi"
	"github.com/vibium/clicker/internal/browser"
	"github.com/vibium/clicker/internal/daemon"
	"github.com/vibium/clicker/internal/paths"
	"github.com/vibium/clicker/internal/process"
)

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the version number",
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Printf("%s v%s\n", filepath.Base(os.Args[0]), version)
		},
	}
}

func newPathsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "paths",
		Short: "Print browser and cache paths",
		Run: func(cmd *cobra.Command, args []string) {
			cacheDir, err := paths.GetCacheDir()
			if err != nil {
				fmt.Printf("Cache directory: error: %v\n", err)
			} else {
				fmt.Printf("Cache directory: %s\n", cacheDir)
			}

			chromePath, err := paths.GetChromeExecutable()
			if err != nil {
				fmt.Println("Chrome: not found")
			} else {
				fmt.Printf("Chrome: %s\n", chromePath)
			}

			chromedriverPath, err := paths.GetChromedriverPath()
			if err != nil {
				fmt.Println("Chromedriver: not found")
			} else {
				fmt.Printf("Chromedriver: %s\n", chromedriverPath)
			}
		},
	}
}

func newDoctorCmd() *cobra.Command {
	var quick bool
	var offline bool
	var fix bool
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check Vibium browser, daemon, and cache setup",
		Run: func(cmd *cobra.Command, args []string) {
			ok := true
			structured := jsonOutput
			results := []doctorCheck{}
			check := func(name string, err error, detail string) {
				status := "ok"
				message := detail
				if err != nil {
					ok = false
					status = "fail"
					message = err.Error()
					if !structured {
						fmt.Printf("FAIL %s: %v\n", name, err)
					}
					results = append(results, doctorCheck{Name: name, Status: status, Message: message})
					return
				}
				if !structured {
					if detail != "" {
						fmt.Printf("OK   %s: %s\n", name, detail)
					} else {
						fmt.Printf("OK   %s\n", name)
					}
				}
				results = append(results, doctorCheck{Name: name, Status: status, Message: message})
			}
			warn := func(name string, detail string) {
				if !structured {
					fmt.Printf("WARN %s: %s\n", name, detail)
				}
				results = append(results, doctorCheck{Name: name, Status: "warn", Message: detail})
			}
			skip := func(name string, detail string) {
				if !structured {
					fmt.Printf("SKIP %s: %s\n", name, detail)
				}
				results = append(results, doctorCheck{Name: name, Status: "skip", Message: detail})
			}

			if fix {
				daemon.CleanStale()
			}

			cacheDir, err := paths.GetCacheDir()
			check("cache directory", err, cacheDir)
			if err == nil {
				if mkErr := os.MkdirAll(cacheDir, 0755); mkErr != nil {
					check("cache writable", mkErr, "")
				} else {
					probe := filepath.Join(cacheDir, ".doctor")
					writeErr := os.WriteFile(probe, []byte("ok"), 0644)
					if writeErr == nil {
						_ = os.Remove(probe)
					}
					check("cache writable", writeErr, "")
				}
			}

			chromePath, err := paths.GetChromeExecutable()
			check("Chrome for Testing", err, chromePath)
			driverPath, err := paths.GetChromedriverPath()
			check("chromedriver", err, driverPath)
			socketPath, err := paths.GetSocketPath()
			check("daemon socket path", err, socketPath)
			pidPath, err := paths.GetPIDPath()
			check("daemon pid path", err, pidPath)

			if !daemon.IsRunning() {
				warn("daemon status", "not running")
			} else if _, err := daemon.Status(); err != nil {
				warn("daemon status", err.Error())
			} else {
				check("daemon status", nil, "running")
			}
			if os.Getenv("VIBIUM_AUTH_KEY") == "" {
				warn("encryption key", "VIBIUM_AUTH_KEY not set; auth vault and encrypted storage unavailable")
			} else {
				check("encryption key", nil, "VIBIUM_AUTH_KEY set")
			}

			if quick {
				skip("live launch", "--quick set")
			} else if chromePath != "" && driverPath != "" {
				result, err := browser.Launch(browser.LaunchOptions{Headless: true})
				if err != nil {
					check("live launch", err, "")
				} else {
					check("live launch", nil, fmt.Sprintf("chromedriver port %d", result.Port))
					_ = result.Close()
				}
			} else {
				skip("live launch", "Chrome or chromedriver missing")
			}

			if offline {
				skip("network", "--offline set")
			} else if provider != "" {
				connectURL, connectHeaders := connectFromProviderEnv(provider)
				if connectURL == "" {
					check("provider", fmt.Errorf("no endpoint env found for provider %s", provider), "")
				} else if len(connectHeaders) == 0 {
					warn("provider", fmt.Sprintf("%s endpoint configured without API key", provider))
				} else {
					check("provider", nil, fmt.Sprintf("%s endpoint configured", provider))
				}
			} else {
				check("network", nil, "no provider configured")
			}

			if structured {
				status := "ok"
				if !ok {
					status = "fail"
				}
				printJSON(map[string]interface{}{
					"ok":     ok,
					"status": status,
					"checks": results,
				})
			}

			if !ok {
				os.Exit(1)
			}
		},
	}
	cmd.Flags().BoolVar(&quick, "quick", false, "Skip slow live launch checks")
	cmd.Flags().BoolVar(&offline, "offline", false, "Skip network/provider checks")
	cmd.Flags().BoolVar(&fix, "fix", false, "Clean stale daemon files and create writable directories where possible")
	return cmd
}

type doctorCheck struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Message string `json:"message,omitempty"`
}

func newInstallCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "install",
		Short: "Download Chrome for Testing and chromedriver",
		Run: func(cmd *cobra.Command, args []string) {
			result, err := browser.Install()
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}

			fmt.Println("Installation complete!")
			fmt.Printf("Chrome: %s\n", result.ChromePath)
			fmt.Printf("Chromedriver: %s\n", result.ChromedriverPath)
			fmt.Printf("Version: %s\n", result.Version)
		},
	}
}

func newLaunchTestCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "launch-test",
		Short: "Launch browser via chromedriver and print BiDi WebSocket URL",
		Run: func(cmd *cobra.Command, args []string) {
			result, err := browser.Launch(browser.LaunchOptions{Headless: headless})
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}

			fmt.Printf("Session ID: %s\n", result.SessionID)
			fmt.Printf("BiDi WebSocket: %s\n", result.WebSocketURL)
			fmt.Println("Press Ctrl+C to stop...")

			// Wait for signal, then cleanup
			process.WaitForSignal()
			result.Close()
		},
	}
}

func newWSTestCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ws-test [url]",
		Short: "Test WebSocket connection (type messages, see echoes)",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			url := args[0]
			fmt.Printf("Connecting to %s...\n", url)

			conn, err := bidi.Connect(url)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
			defer conn.Close()

			fmt.Println("Connected! Type messages (Ctrl+C to quit):")

			// Read responses in background
			go func() {
				for {
					msg, err := conn.Receive()
					if err != nil {
						return
					}
					fmt.Printf("< %s\n", msg)
				}
			}()

			// Read input and send
			scanner := bufio.NewScanner(os.Stdin)
			for scanner.Scan() {
				msg := scanner.Text()
				if err := conn.Send(msg); err != nil {
					fmt.Fprintf(os.Stderr, "Send error: %v\n", err)
					break
				}
				fmt.Printf("> %s\n", msg)
			}
		},
	}
}

func newBiDiTestCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "bidi-test",
		Short: "Launch browser, connect via BiDi, send session.status",
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Println("[1/5] Launching chromedriver...")
			launchResult, err := browser.Launch(browser.LaunchOptions{Headless: true, Verbose: true})
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error launching browser: %v\n", err)
				os.Exit(1)
			}
			defer launchResult.Close()
			fmt.Printf("       Chromedriver started on port %d\n", launchResult.Port)
			fmt.Printf("       Session ID: %s\n", launchResult.SessionID)

			fmt.Println("[2/5] WebDriver session created with BiDi enabled")
			fmt.Printf("       WebSocket URL: %s\n", launchResult.WebSocketURL)

			fmt.Println("[3/5] Connecting to BiDi WebSocket...")
			conn, err := bidi.Connect(launchResult.WebSocketURL)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error connecting: %v\n", err)
				os.Exit(1)
			}
			defer conn.Close()
			fmt.Println("       Connected!")

			fmt.Println("[4/5] Sending BiDi command: session.status")
			client := bidi.NewClient(conn)
			client.SetVerbose(true)

			status, err := client.SessionStatus()
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}

			fmt.Println("[5/5] Parsed response:")
			fmt.Printf("       Ready: %v\n", status.Ready)
			fmt.Printf("       Message: %s\n", status.Message)

			fmt.Println("\nTest complete!")
		},
	}
}
