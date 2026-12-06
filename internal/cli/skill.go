package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/prdlk/gh-stars/internal/apperr"
	"github.com/prdlk/gh-stars/internal/skill"
)

func newSkillCmd(s *ioStreams) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "skill",
		Short: "Install the agent skill that teaches coding agents to use gh stars",
		Long: `Manage the SKILL.md file that Claude Code, Codex and opencode read.

install writes ~/.claude/skills/gh-stars/SKILL.md when ~/.claude exists, and
~/.agents/skills/gh-stars/SKILL.md when ~/.agents, ~/.codex or
~/.config/opencode exists (or when none of them exists).`,
		Args: usageArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	var force bool
	install := &cobra.Command{
		Use:   "install",
		Short: "Write the skill file",
		Args:  usageArgs(0),
		RunE: run(func(cmd *cobra.Command, args []string) error {
			home, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			res, err := skill.Install(home, force)
			if err != nil {
				return err
			}
			if err := skillResults(s, res); err != nil {
				return err
			}
			for _, r := range res {
				if r.Action == "skipped" {
					return apperr.New(apperr.Usage, "%s exists and was not written by gh stars.", r.Path).WithHint("Rerun with --force to overwrite it.")
				}
			}
			return nil
		}),
	}
	install.Flags().BoolVar(&force, "force", false, "Overwrite a skill file gh stars did not write")
	show := &cobra.Command{
		Use:   "show",
		Short: "Print the skill file",
		Args:  usageArgs(0),
		RunE: run(func(cmd *cobra.Command, args []string) error {
			_, err := fmt.Fprint(s.out, skill.Content)
			return err
		}),
	}
	uninstall := &cobra.Command{
		Use:   "uninstall",
		Short: "Remove the skill files gh stars wrote",
		Args:  usageArgs(0),
		RunE: run(func(cmd *cobra.Command, args []string) error {
			home, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			res, err := skill.Uninstall(home)
			if err != nil {
				return err
			}
			return skillResults(s, res)
		}),
	}
	cmd.AddCommand(install, show, uninstall)
	return cmd
}

func skillResults(s *ioStreams, res []skill.Result) error {
	if s.jsonOut {
		if res == nil {
			res = []skill.Result{}
		}
		return s.emitJSON(obj{{"schema_version", schemaVersion}, {"results", res}})
	}
	for _, r := range res {
		line := fmt.Sprintf("%s: %s", r.Action, r.Path)
		if r.Reason != "" {
			line += " (" + r.Reason + ")"
		}
		fmt.Fprintln(s.out, line)
	}
	return nil
}
