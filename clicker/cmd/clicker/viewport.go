package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

func newViewportCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "viewport [width] [height]",
		Short: "Get or set the browser viewport size",
		Example: `  vibium viewport
  # {"width":1280,"height":720,"devicePixelRatio":1}

  vibium viewport 1280 720
  # Set viewport to 1280x720

  vibium viewport 375 812 --dpr 3
  # Simulate iPhone X viewport

  vibium viewport --device "iPhone 15 Pro"
  # Use a named device preset`,
		Args: cobra.RangeArgs(0, 2),
		Run: func(cmd *cobra.Command, args []string) {
			device, _ := cmd.Flags().GetString("device")
			if device != "" {
				preset, ok := viewportDevicePreset(device)
				if !ok {
					fmt.Fprintf(os.Stderr, "Error: unknown device preset: %s\n", device)
					os.Exit(1)
				}
				result, err := daemonCall("browser_set_viewport", map[string]interface{}{
					"width":            float64(preset.Width),
					"height":           float64(preset.Height),
					"devicePixelRatio": preset.DevicePixelRatio,
					"userAgent":        preset.UserAgent,
					"isMobile":         preset.IsMobile,
					"hasTouch":         preset.HasTouch,
				})
				if err != nil {
					printError(err)
					return
				}
				printResult(result)
				return
			}

			if len(args) == 0 {
				// Get viewport
				result, err := daemonCall("browser_get_viewport", map[string]interface{}{})
				if err != nil {
					printError(err)
					return
				}
				printResult(result)
				return
			}

			if len(args) == 1 {
				fmt.Fprintf(os.Stderr, "Error: provide both width and height\n")
				os.Exit(1)
			}

			// Set viewport
			width, err := strconv.Atoi(args[0])
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: invalid width: %s\n", args[0])
				os.Exit(1)
			}
			height, err := strconv.Atoi(args[1])
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: invalid height: %s\n", args[1])
				os.Exit(1)
			}

			dpr, _ := cmd.Flags().GetFloat64("dpr")

			callArgs := map[string]interface{}{
				"width":  float64(width),
				"height": float64(height),
			}
			if dpr > 0 {
				callArgs["devicePixelRatio"] = dpr
			}
			result, err := daemonCall("browser_set_viewport", callArgs)
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}
	cmd.Flags().Float64("dpr", 0, "Device pixel ratio (e.g., 2 for Retina)")
	cmd.Flags().String("device", "", "Named viewport preset (iPhone 15 Pro, iPad Pro 11, Pixel 8, Desktop 1080p, etc.)")
	return cmd
}

type viewportPreset struct {
	Width            int
	Height           int
	DevicePixelRatio float64
	UserAgent        string
	IsMobile         bool
	HasTouch         bool
}

const (
	desktopUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/125.0.0.0 Safari/537.36"
	iosUserAgent     = "Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Mobile/15E148 Safari/604.1"
	ipadUserAgent    = "Mozilla/5.0 (iPad; CPU OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Mobile/15E148 Safari/604.1"
	androidUserAgent = "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/125.0.0.0 Mobile Safari/537.36"
	tabletUserAgent  = "Mozilla/5.0 (Linux; Android 14; SM-X700) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/125.0.0.0 Safari/537.36"
)

func viewportDevicePreset(name string) (viewportPreset, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "iphone se", "iphonese":
		return viewportPreset{Width: 375, Height: 667, DevicePixelRatio: 2, UserAgent: iosUserAgent, IsMobile: true, HasTouch: true}, true
	case "iphone 12", "iphone12", "iphone 13", "iphone13", "iphone 14", "iphone14":
		return viewportPreset{Width: 390, Height: 844, DevicePixelRatio: 3, UserAgent: iosUserAgent, IsMobile: true, HasTouch: true}, true
	case "iphone 15 pro", "iphone15pro":
		return viewportPreset{Width: 393, Height: 852, DevicePixelRatio: 3, UserAgent: iosUserAgent, IsMobile: true, HasTouch: true}, true
	case "iphone 15 pro max", "iphone15promax":
		return viewportPreset{Width: 430, Height: 932, DevicePixelRatio: 3, UserAgent: iosUserAgent, IsMobile: true, HasTouch: true}, true
	case "ipad mini", "ipadmini":
		return viewportPreset{Width: 768, Height: 1024, DevicePixelRatio: 2, UserAgent: ipadUserAgent, IsMobile: false, HasTouch: true}, true
	case "ipad pro 11", "ipadpro11":
		return viewportPreset{Width: 834, Height: 1194, DevicePixelRatio: 2, UserAgent: ipadUserAgent, IsMobile: false, HasTouch: true}, true
	case "ipad pro 12.9", "ipad pro 13", "ipadpro129", "ipadpro13":
		return viewportPreset{Width: 1024, Height: 1366, DevicePixelRatio: 2, UserAgent: ipadUserAgent, IsMobile: false, HasTouch: true}, true
	case "pixel 5", "pixel5":
		return viewportPreset{Width: 393, Height: 851, DevicePixelRatio: 2.75, UserAgent: androidUserAgent, IsMobile: true, HasTouch: true}, true
	case "pixel 8", "pixel8":
		return viewportPreset{Width: 412, Height: 915, DevicePixelRatio: 2.625, UserAgent: androidUserAgent, IsMobile: true, HasTouch: true}, true
	case "pixel 8 pro", "pixel8pro":
		return viewportPreset{Width: 448, Height: 998, DevicePixelRatio: 3, UserAgent: androidUserAgent, IsMobile: true, HasTouch: true}, true
	case "galaxy s9", "galaxys9":
		return viewportPreset{Width: 360, Height: 740, DevicePixelRatio: 4, UserAgent: androidUserAgent, IsMobile: true, HasTouch: true}, true
	case "galaxy s20", "galaxys20":
		return viewportPreset{Width: 360, Height: 800, DevicePixelRatio: 3, UserAgent: androidUserAgent, IsMobile: true, HasTouch: true}, true
	case "galaxy tab s4", "galaxytabs4":
		return viewportPreset{Width: 712, Height: 1138, DevicePixelRatio: 2.25, UserAgent: tabletUserAgent, IsMobile: false, HasTouch: true}, true
	case "desktop 720p":
		return viewportPreset{Width: 1280, Height: 720, DevicePixelRatio: 1, UserAgent: desktopUserAgent}, true
	case "desktop 1080p", "desktop":
		return viewportPreset{Width: 1920, Height: 1080, DevicePixelRatio: 1, UserAgent: desktopUserAgent}, true
	case "desktop 1440p":
		return viewportPreset{Width: 2560, Height: 1440, DevicePixelRatio: 1, UserAgent: desktopUserAgent}, true
	default:
		return viewportPreset{}, false
	}
}
