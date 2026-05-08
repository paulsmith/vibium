package main

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
)

//go:embed SKILL.md
var skillMD string

func newSkillCmd() *cobra.Command {
	var stdout bool

	cmd := &cobra.Command{
		Use:   "add-skill",
		Short: "Install Vibium browser skill for Claude Code",
		Example: `  vibium add-skill
  # Installs skill to ~/.claude/skills/vibe-check/

  vibium add-skill --stdout
  # Print skill content to stdout`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if stdout {
				fmt.Print(skillMD)
				return nil
			}
			return installSkill()
		},
	}
	cmd.Flags().BoolVar(&stdout, "stdout", false, "Print skill content to stdout instead of installing")
	return cmd
}

func newSkillsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "skills",
		Short: "Read skills bundled with this Vibium binary",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			cmd.Help()
		},
	}

	getCmd := &cobra.Command{
		Use:   "get [name]",
		Short: "Print bundled skill content",
		Args:  cobra.MaximumNArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			if len(args) == 1 && args[0] != "vibe-check" {
				printError(fmt.Errorf("unknown bundled skill: %s", args[0]))
				return
			}
			fmt.Print(skillMD)
		},
	}

	cmd.AddCommand(getCmd)
	return cmd
}

func installSkill() error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("could not find home directory: %w", err)
	}

	skillDir := filepath.Join(home, ".claude", "skills", "vibe-check")

	if err := os.MkdirAll(skillDir, 0755); err != nil {
		return fmt.Errorf("could not create skill directory: %w", err)
	}

	// Write SKILL.md
	skillPath := filepath.Join(skillDir, "SKILL.md")
	if err := os.WriteFile(skillPath, []byte(skillMD), 0644); err != nil {
		return fmt.Errorf("could not write SKILL.md: %w", err)
	}

	fmt.Printf("Installed Vibium skill to %s\n", skillDir)
	fmt.Println("Files:")
	fmt.Printf("  %s\n", skillPath)
	return nil
}
