package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

func newDiffCmd() *cobra.Command {
	diffCmd := &cobra.Command{
		Use:   "diff",
		Short: "Compare current state vs previous",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			cmd.Help()
		},
	}

	diffMapCmd := &cobra.Command{
		Use:   "map",
		Short: "Compare current page elements vs last map",
		Example: `  vibium map           # take initial snapshot
  vibium click @e3     # interact with page
  vibium diff map      # see what changed`,
		Args: cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			result, err := daemonCall("browser_diff_map", map[string]interface{}{})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}

	diffSnapshotCmd := &cobra.Command{
		Use:   "snapshot --baseline file",
		Short: "Compare current map output against a baseline text file",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			baseline, _ := cmd.Flags().GetString("baseline")
			if baseline == "" {
				printError(fmt.Errorf("--baseline is required"))
				return
			}
			oldData, err := os.ReadFile(baseline)
			if err != nil {
				printError(err)
				return
			}
			result, err := daemonCall("browser_map", map[string]interface{}{})
			if err != nil {
				printError(err)
				return
			}
			diff := lineDiff(string(oldData), extractText(result))
			if diff == "" {
				diff = "No differences"
			}
			fmt.Println(diff)
		},
	}
	diffSnapshotCmd.Flags().String("baseline", "", "Baseline map output file")

	diffScreenshotCmd := &cobra.Command{
		Use:   "screenshot --baseline before.png",
		Short: "Compare current screenshot against a PNG baseline",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			baseline, _ := cmd.Flags().GetString("baseline")
			output, _ := cmd.Flags().GetString("output")
			threshold, _ := cmd.Flags().GetFloat64("threshold")
			if baseline == "" {
				printError(fmt.Errorf("--baseline is required"))
				return
			}
			current, err := captureScreenshotPNG()
			if err != nil {
				printError(err)
				return
			}
			baselineData, err := os.ReadFile(baseline)
			if err != nil {
				printError(err)
				return
			}
			report, diffPNG, err := comparePNG(baselineData, current, threshold)
			if err != nil {
				printError(err)
				return
			}
			if output != "" && diffPNG != nil {
				if err := os.WriteFile(output, diffPNG, 0644); err != nil {
					printError(err)
					return
				}
				report += fmt.Sprintf("\nDiff image: %s", output)
			}
			fmt.Println(report)
		},
	}
	diffScreenshotCmd.Flags().String("baseline", "", "Baseline PNG file")
	diffScreenshotCmd.Flags().StringP("output", "o", "", "Write a visual diff PNG")
	diffScreenshotCmd.Flags().Float64P("threshold", "t", 0, "Per-channel threshold from 0 to 255")

	diffURLCmd := &cobra.Command{
		Use:   "url [url-a] [url-b]",
		Short: "Compare screenshots of two URLs",
		Args:  cobra.ExactArgs(2),
		Run: func(cmd *cobra.Command, args []string) {
			output, _ := cmd.Flags().GetString("output")
			threshold, _ := cmd.Flags().GetFloat64("threshold")
			if _, err := daemonCall("browser_navigate", map[string]interface{}{"url": args[0]}); err != nil {
				printError(err)
				return
			}
			first, err := captureScreenshotPNG()
			if err != nil {
				printError(err)
				return
			}
			if _, err := daemonCall("browser_navigate", map[string]interface{}{"url": args[1]}); err != nil {
				printError(err)
				return
			}
			second, err := captureScreenshotPNG()
			if err != nil {
				printError(err)
				return
			}
			report, diffPNG, err := comparePNG(first, second, threshold)
			if err != nil {
				printError(err)
				return
			}
			if output != "" && diffPNG != nil {
				if err := os.WriteFile(output, diffPNG, 0644); err != nil {
					printError(err)
					return
				}
				report += fmt.Sprintf("\nDiff image: %s", output)
			}
			fmt.Println(report)
		},
	}
	diffURLCmd.Flags().StringP("output", "o", "", "Write a visual diff PNG")
	diffURLCmd.Flags().Float64P("threshold", "t", 0, "Per-channel threshold from 0 to 255")

	diffCmd.AddCommand(diffMapCmd)
	diffCmd.AddCommand(diffSnapshotCmd)
	diffCmd.AddCommand(diffScreenshotCmd)
	diffCmd.AddCommand(diffURLCmd)
	return diffCmd
}

func captureScreenshotPNG() ([]byte, error) {
	result, err := daemonCall("browser_screenshot", map[string]interface{}{})
	if err != nil {
		return nil, err
	}
	for _, content := range result.Content {
		if content.Type == "image" && content.Data != "" {
			return base64.StdEncoding.DecodeString(content.Data)
		}
	}
	return nil, fmt.Errorf("screenshot returned no image data")
}

func comparePNG(aData, bData []byte, threshold float64) (string, []byte, error) {
	a, err := png.Decode(bytes.NewReader(aData))
	if err != nil {
		return "", nil, fmt.Errorf("decode baseline PNG: %w", err)
	}
	b, err := png.Decode(bytes.NewReader(bData))
	if err != nil {
		return "", nil, fmt.Errorf("decode comparison PNG: %w", err)
	}
	ab, bb := a.Bounds(), b.Bounds()
	w, h := ab.Dx(), ab.Dy()
	if bb.Dx() < w {
		w = bb.Dx()
	}
	if bb.Dy() < h {
		h = bb.Dy()
	}
	if w <= 0 || h <= 0 {
		return "", nil, fmt.Errorf("screenshots do not overlap")
	}
	diffImg := image.NewRGBA(image.Rect(0, 0, w, h))
	different := 0
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			ar, ag, abv, _ := a.At(ab.Min.X+x, ab.Min.Y+y).RGBA()
			br, bg, bbv, _ := b.At(bb.Min.X+x, bb.Min.Y+y).RGBA()
			dr := abs8(ar, br)
			dg := abs8(ag, bg)
			db := abs8(abv, bbv)
			if float64(dr) > threshold || float64(dg) > threshold || float64(db) > threshold {
				different++
				diffImg.Set(x, y, color.RGBA{R: 255, G: uint8(255 - minInt(dg, 255)), B: uint8(255 - minInt(db, 255)), A: 255})
			} else {
				diffImg.Set(x, y, color.RGBA{R: 255, G: 255, B: 255, A: 255})
			}
		}
	}
	var out bytes.Buffer
	if err := png.Encode(&out, diffImg); err != nil {
		return "", nil, err
	}
	percent := float64(different) * 100 / float64(w*h)
	extra := ""
	if ab.Dx() != bb.Dx() || ab.Dy() != bb.Dy() {
		extra = fmt.Sprintf("\nDimensions differ: %dx%d vs %dx%d", ab.Dx(), ab.Dy(), bb.Dx(), bb.Dy())
	}
	return fmt.Sprintf("Pixels different: %d/%d (%.2f%%)%s", different, w*h, percent, extra), out.Bytes(), nil
}

func abs8(a, b uint32) int {
	ai, bi := int(a>>8), int(b>>8)
	if ai > bi {
		return ai - bi
	}
	return bi - ai
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func lineDiff(oldText, newText string) string {
	oldLines := map[string]int{}
	newLines := map[string]int{}
	for _, line := range strings.Split(strings.TrimSpace(oldText), "\n") {
		if line != "" {
			oldLines[line]++
		}
	}
	for _, line := range strings.Split(strings.TrimSpace(newText), "\n") {
		if line != "" {
			newLines[line]++
		}
	}
	var out []string
	for line, count := range oldLines {
		if newLines[line] < count {
			out = append(out, "- "+line)
		}
	}
	for line, count := range newLines {
		if oldLines[line] < count {
			out = append(out, "+ "+line)
		}
	}
	return strings.Join(out, "\n")
}
