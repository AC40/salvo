package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/engine"
	"github.com/AC40/salvo/internal/provider"
	"github.com/AC40/salvo/internal/skill"
	"github.com/AC40/salvo/internal/tools"
)

func cmdBake() *cobra.Command {
	var account, location, arch string
	var auto bool
	c := &cobra.Command{
		Use:   "bake",
		Short: "Build the system image again",
		Long: `Build the system image again: Ubuntu with current updates, Docker, Tailscale,
the Salvo agent and your extra packages. It takes about 3 minutes on a small
server and costs a few cents. Machines use the new image from their next start.

Salvo builds the image on its own after the first ` + "`salvo up`" + `. Run this after
` + "`salvo config packages`" + `, or once a month for fresh system updates.`,
		Args: cobra.NoArgs,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			if account == "" {
				names := a.cfg.AccountNames()
				if len(names) == 0 {
					return config.Errf("Start here: salvo setup", "No cloud account is connected yet.")
				}
				account = names[0]
				if d := a.cfg.Settings.DefaultMachine; d != "" && a.cfg.Machines[d] != nil && a.cfg.Machines[d].Existing == nil {
					account = a.cfg.Machines[d].Provider
					if location == "" {
						location = a.cfg.Machines[d].Location
					}
				}
			}
			if auto {
				return a.eng.AutoBake(ctx, account, location, arch)
			}
			img, err := a.eng.Bake(ctx, account, location, arch)
			if err != nil {
				return err
			}
			if a.json {
				a.out.Result(img)
				return nil
			}
			a.out.Close()
			fmt.Println()
			fmt.Println(" " + sOK.Render("✓") + " The image is ready. Machines use it from their next start.")
			return nil
		}),
	}
	c.Flags().StringVar(&account, "provider", "", "the cloud account")
	c.Flags().StringVar(&location, "location", "", "the location to build in")
	c.Flags().StringVar(&arch, "arch", "", "amd64 (default) or arm64")
	c.Flags().BoolVar(&auto, "auto", false, "a build in the background, started by Salvo itself")
	_ = c.Flags().MarkHidden("auto")
	return c
}

func cmdDoctor() *cobra.Command {
	var fix bool
	c := &cobra.Command{
		Use:   "doctor",
		Short: "Check the setup and look for things that cost money for nothing",
		Args:  cobra.NoArgs,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			var fixed []string
			if fix {
				stop := startWork("Cleaning up")
				fixed = a.eng.Fix(ctx)
				stop()
			}
			stop := startWork("Checking this computer and your cloud accounts")
			findings := a.eng.Doctor(ctx)
			stop()
			if a.json {
				a.out.Result(map[string]any{"findings": findings, "fixed": fixed})
				return nil
			}
			for _, f := range fixed {
				fmt.Println(" " + sOK.Render("✓") + " " + f)
			}
			bad := 0
			for _, f := range findings {
				mark := sOK.Render("✓")
				switch f.Level {
				case "warn":
					mark = sWarn.Render("!")
					bad++
				case "fail":
					mark = sErr.Render("✗")
					bad++
				}
				line := " " + mark + " " + f.Title
				if f.Detail != "" {
					line += "  " + sDim.Render(f.Detail)
				}
				fmt.Println(line)
				if f.Fix != "" {
					fmt.Println("   " + sDim.Render(f.Fix))
				}
			}
			fmt.Println()
			if bad == 0 {
				fmt.Println(" " + sBold.Render("All good."))
			} else {
				fmt.Println(" " + sBold.Render(needLook(bad)))
			}
			return nil
		}),
	}
	c.Flags().BoolVar(&fix, "fix", false, "delete build servers that were left behind and old images")
	return c
}

// cmdCatalog prints what the app needs to draw its forms.
func cmdCatalog() *cobra.Command {
	return &cobra.Command{
		Use:    "catalog",
		Short:  "Print the clouds, sizes and tools that Salvo knows (for the app)",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			type detected struct {
				Kind   provider.Kind `json:"kind"`
				Source string        `json:"source"`
			}
			kinds := provider.Kinds(a.demo)
			sources := make([]string, len(kinds))
			var wg sync.WaitGroup
			for i, k := range kinds {
				if k.Detect == nil {
					continue
				}
				wg.Go(func() {
					if _, source, ok := k.Detect(ctx); ok {
						sources[i] = source
					}
				})
			}
			wg.Wait()
			var found []detected
			for i, source := range sources {
				if source != "" {
					found = append(found, detected{kinds[i].Kind, source})
				}
			}
			out := map[string]any{
				"version": Version, "providers": provider.Kinds(a.demo), "detected": found,
				"sizes": engine.Sizes, "tools": tools.All(), "tool_groups": tools.GroupTitles,
				"default_tools": tools.Defaults(), "default_user": config.DefaultUser(),
				"settable": engine.SettableKeys, "ssh_included": engine.SSHIncluded(),
				"skill_installed": skillInstalled(), "config_path": config.Path(),
				"secrets_where": a.eng.Secrets.Where(),
			}
			if !a.json {
				a.json = true
				a.out = NewPrinter(os.Stdout, true)
			}
			a.out.Result(out)
			return nil
		}),
	}
}

func cmdCompletion(root *cobra.Command) *cobra.Command {
	return &cobra.Command{
		Use:   "completion <bash|zsh|fish>",
		Short: "Print the shell completion script",
		Long: `Print the shell completion script.

  zsh:   salvo completion zsh > "${fpath[1]}/_salvo"
  bash:  salvo completion bash > /usr/local/etc/bash_completion.d/salvo
  fish:  salvo completion fish > ~/.config/fish/completions/salvo.fish`,
		Args:      cobra.ExactArgs(1),
		ValidArgs: []string{"bash", "zsh", "fish"},
		RunE: func(cmd *cobra.Command, args []string) error {
			switch args[0] {
			case "bash":
				return root.GenBashCompletionV2(os.Stdout, true)
			case "zsh":
				return root.GenZshCompletion(os.Stdout)
			case "fish":
				return root.GenFishCompletion(os.Stdout, true)
			}
			return fmt.Errorf("unknown shell %q", args[0])
		},
	}
}

// skillTargets returns the skill folders of the coding agents on this computer.
func skillTargets() map[string]string {
	home, _ := os.UserHomeDir()
	// The demo installs the skill into its own folder.
	if h := os.Getenv("SALVO_AGENT_HOME"); h != "" {
		home = h
	}
	out := map[string]string{}
	for name, dir := range map[string]string{
		"Claude Code": filepath.Join(home, ".claude"),
		"Codex":       filepath.Join(home, ".codex"),
	} {
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			out[name] = filepath.Join(dir, "skills", "salvo")
		}
	}
	return out
}

func skillNames(targets map[string]string) []string {
	var names []string
	for _, n := range []string{"Claude Code", "Codex"} {
		if _, ok := targets[n]; ok {
			names = append(names, n)
		}
	}
	return names
}

func skillInstalled() bool {
	targets := skillTargets()
	if len(targets) == 0 {
		return false
	}
	for _, dir := range targets {
		if _, err := os.Stat(filepath.Join(dir, "SKILL.md")); err != nil {
			return false
		}
	}
	return true
}

func installSkill() ([]string, error) {
	var done []string
	targets := skillTargets()
	for _, name := range skillNames(targets) {
		dir := targets[name]
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return done, err
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), skill.Markdown, 0o644); err != nil {
			return done, err
		}
		done = append(done, name)
	}
	return done, nil
}

func cmdSkill() *cobra.Command {
	var print, remove bool
	c := &cobra.Command{
		Use:   "skill",
		Short: "Teach your coding agents to use Salvo",
		Long: `Install the Salvo skill for the coding agents on this computer (Claude Code,
Codex). The skill tells an agent what Salvo is, when a machine helps, and how
to start one, run a job on it and let it stop. Salvo also puts the skill on
your machines, so that agents there know how to keep a machine up for a job.`,
		Args: cobra.NoArgs,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			if print {
				fmt.Print(string(skill.Markdown))
				return nil
			}
			if remove {
				for _, dir := range skillTargets() {
					_ = os.RemoveAll(dir)
				}
				if a.json {
					a.out.Result(map[string]any{"installed": false})
				} else {
					fmt.Println(" " + sOK.Render("✓") + " Removed the Salvo skill.")
				}
				return nil
			}
			done, err := installSkill()
			if err != nil {
				return err
			}
			if a.json {
				a.out.Result(map[string]any{"installed": len(done) > 0, "agents": done})
				return nil
			}
			if len(done) == 0 {
				fmt.Println(" Salvo found no coding agent on this computer (it looks for ~/.claude and ~/.codex).")
				fmt.Println(" " + sDim.Render("Print the skill and put it where your agent reads skills: ") + sCode.Render("salvo skill --print"))
				return nil
			}
			fmt.Println(" " + sOK.Render("✓") + " " + strings.Join(done, " and ") + " know Salvo now.")
			return nil
		}),
	}
	c.Flags().BoolVar(&print, "print", false, "print the skill instead of installing it")
	c.Flags().BoolVar(&remove, "remove", false, "remove the skill")
	return c
}
