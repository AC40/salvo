package cli

import (
	"context"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/huh"
	"github.com/charmbracelet/lipgloss"
	"github.com/spf13/cobra"

	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/engine"
	"github.com/AC40/salvo/internal/provider"
	"github.com/AC40/salvo/internal/tools"
)

// theme is the look of Salvo's forms.
func theme() *huh.Theme {
	t := huh.ThemeBase()
	t.Focused.Title = t.Focused.Title.Foreground(accent).Bold(true)
	t.Focused.Description = t.Focused.Description.Foreground(gray)
	t.Focused.SelectSelector = t.Focused.SelectSelector.Foreground(accent)
	t.Focused.MultiSelectSelector = t.Focused.MultiSelectSelector.Foreground(accent)
	t.Focused.SelectedOption = t.Focused.SelectedOption.Foreground(accent)
	t.Focused.SelectedPrefix = t.Focused.SelectedPrefix.Foreground(green)
	t.Focused.FocusedButton = t.Focused.FocusedButton.Background(accent).Foreground(lipgloss.Color("#ffffff"))
	t.Focused.TextInput.Cursor = t.Focused.TextInput.Cursor.Foreground(accent)
	t.Focused.TextInput.Prompt = t.Focused.TextInput.Prompt.Foreground(accent)
	t.Focused.Base = t.Focused.Base.BorderForeground(accent)
	t.Blurred.Title = t.Blurred.Title.Foreground(gray)
	return t
}

func form(groups ...*huh.Group) error {
	err := huh.NewForm(groups...).WithTheme(theme()).Run()
	if err == huh.ErrUserAborted {
		return &exitError{130}
	}
	return err
}

func confirm(title, desc string, def bool) (bool, error) {
	v := def
	c := huh.NewConfirm().Title(title).Affirmative("Yes").Negative("No").Value(&v)
	if desc != "" {
		c = c.Description(desc)
	}
	return v, form(huh.NewGroup(c))
}

// sizeOptions builds the size picker with live prices of a location.
func sizeOptions(kind provider.Kind, offers []provider.Offer, arch string) []huh.Option[string] {
	var opts []huh.Option[string]
	for _, s := range engine.Sizes {
		label := fmt.Sprintf("%-2s  %2d CPUs, %2.0f GB", s.Name, s.CPUs, s.MemGB)
		if c := engine.Candidates(kind, offers, engine.Need{CPUs: s.CPUs, MemGB: s.MemGB}, arch, false); len(c) > 0 {
			label += fmt.Sprintf("   %s/h", engine.Money(a.eng.WithTax(c[0].Hourly), c[0].Currency, 3))
		} else if len(offers) > 0 {
			label += "   sold out right now"
		}
		label += "   " + s.For
		opts = append(opts, huh.NewOption(label, s.Name))
	}
	return opts
}

func toolOptions(selected []string) []huh.Option[string] {
	on := map[string]bool{}
	for _, s := range selected {
		on[s] = true
	}
	var opts []huh.Option[string]
	for _, g := range tools.GroupTitles {
		for _, t := range tools.All() {
			if t.Group != g.ID || t.BuiltIn {
				continue
			}
			opts = append(opts, huh.NewOption(fmt.Sprintf("%-12s %s", t.Title, sDim.Render(clip(t.Summary, termWidth()-26))), t.ID).Selected(on[t.ID]))
		}
	}
	return opts
}

// askMachine runs the form for a new machine and returns its name and config.
func askMachine(ctx context.Context, name, account string) (string, *config.Machine, error) {
	acc, p, err := a.eng.Account(account)
	if err != nil {
		return "", nil, err
	}
	desc, _ := provider.Describe(acc.Kind)
	m := &config.Machine{Provider: account, Location: acc.Location, Tools: tools.Defaults()}
	m.Defaults()

	var offers []provider.Offer
	stop := startWork("Asking " + desc.Title + " for sizes and prices")
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	offers, _ = a.eng.Offers(cctx, account, m.Location, time.Hour)
	_ = p
	cancel()
	stop()

	idle := "30"
	selected := tools.Defaults()
	nameField := huh.NewInput().Title("Name").Description("Short, because you type it: `salvo up <name>`.").Value(&name).Validate(func(s string) error {
		if err := config.ValidName(s); err != nil {
			return err
		}
		if _, ok := a.cfg.Machines[s]; ok {
			return fmt.Errorf("a machine named %q exists already", s)
		}
		return nil
	})
	err = form(
		huh.NewGroup(
			nameField,
			huh.NewSelect[string]().Title("Size").Description("You can pick another size at any `salvo up`. Prices are per hour of use.").
				Options(sizeOptions(acc.Kind, offers, m.Arch)...).Value(&m.Size),
			huh.NewSelect[string]().Title("When nothing happens").Description("Salvo watches for agents, jobs and logins. An idle machine stops itself and costs nothing.").
				Options(
					huh.NewOption("Stop after 15 minutes", "15"),
					huh.NewOption("Stop after 30 minutes", "30"),
					huh.NewOption("Stop after 1 hour", "60"),
					huh.NewOption("Stop after 3 hours", "180"),
					huh.NewOption("Never stop on its own", "never"),
				).Value(&idle),
		),
		huh.NewGroup(
			huh.NewMultiSelect[string]().Title("Tools").Description("Docker, Node.js, Python, git and the GitHub CLI are always there. Press x or space to select.").
				Options(toolOptions(selected)...).Value(&selected).Height(14),
		),
	)
	if err != nil {
		return "", nil, err
	}
	if idle == "never" {
		m.AlwaysOn = true
	} else {
		fmt.Sscanf(idle, "%d", &m.IdleMinutes)
	}
	m.Tools = selected
	return name, m, nil
}

// startWork shows a spinner line for work that is not an engine step.
func startWork(title string) func() {
	if a.json || !isTTY(os.Stdout) {
		return func() {}
	}
	a.out.Event(engine.Event{Kind: engine.StepStart, Step: "work", Title: title})
	return func() { a.out.Close() }
}

func cmdNew() *cobra.Command {
	var m config.Machine
	var account, toolList string
	var idle int
	c := &cobra.Command{
		Use:   "new [name]",
		Short: "Make a new machine",
		Long: `Make a new machine. This writes the machine into your config and costs nothing.
The first ` + "`salvo up`" + ` makes its volume and starts it.

Without flags, salvo asks. With --size and friends it does not, so that
scripts and agents can use it.`,
		Example: `  salvo new
  salvo new big --size xl --idle 15
  salvo new lab --size s --always-on --provider azure`,
		Args: cobra.MaximumNArgs(1),
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			name := ""
			if len(args) == 1 {
				name = args[0]
			}
			if len(a.cfg.Providers) == 0 {
				return config.Errf("Start here: salvo setup", "No cloud account is connected yet.")
			}
			if account == "" {
				names := a.cfg.AccountNames()
				account = names[0]
				if len(names) > 1 && !cmd.Flags().Changed("size") && isTTY(os.Stdin) && !a.json {
					var opts []huh.Option[string]
					for _, n := range names {
						d, _ := provider.Describe(a.cfg.Providers[n].Kind)
						opts = append(opts, huh.NewOption(d.Title+sDim.Render("  "+a.cfg.Providers[n].Location), n))
					}
					if err := form(huh.NewGroup(huh.NewSelect[string]().Title("Cloud").Options(opts...).Value(&account))); err != nil {
						return err
					}
				}
			}
			interactive := !cmd.Flags().Changed("size") && isTTY(os.Stdin) && !a.json
			var machine *config.Machine
			if interactive {
				var err error
				if name, machine, err = askMachine(ctx, name, account); err != nil {
					return err
				}
			} else {
				if name == "" {
					return config.Errf("Example: salvo new dev --size m", "Give the machine a name.")
				}
				m.Provider = account
				if idle > 0 {
					m.IdleMinutes = idle
				}
				if toolList != "" {
					m.Tools = strings.Split(toolList, ",")
				} else {
					m.Tools = tools.Defaults()
				}
				machine = &m
			}
			if err := a.eng.NewMachine(name, *machine); err != nil {
				return err
			}
			if a.json {
				a.out.Result(map[string]any{"name": name, "config": a.cfg.Machines[name]})
				return nil
			}
			fmt.Println(" " + sOK.Render("✓") + " Made the machine " + sBold.Render(name) + ". Start it: " + sCode.Render("salvo up "+name))
			return nil
		}),
	}
	c.Flags().StringVar(&account, "provider", "", "the cloud account to use")
	c.Flags().StringVar(&m.Location, "location", "", "where the machine lives (default: the account's location)")
	c.Flags().StringVar(&m.Size, "size", "", "xs, s, m, l, xl, CPUsxGB such as 8x32, or a server type")
	c.Flags().StringVar(&m.Arch, "arch", "", "amd64 (default) or arm64")
	c.Flags().IntVar(&m.VolumeGB, "volume", 0, "size of the home volume in GB (default 40)")
	c.Flags().StringVar(&m.User, "user", "", "the Linux account (default: your login name)")
	c.Flags().IntVar(&idle, "idle", 0, "minutes without activity before the machine stops itself (default 30)")
	c.Flags().BoolVar(&m.AlwaysOn, "always-on", false, "never stop on its own")
	c.Flags().BoolVar(&m.Spot, "spot", false, "use cheaper spot compute")
	c.Flags().StringVar(&toolList, "tools", "", "comma separated tool IDs (default: the standard coding set)")
	return c
}

func cmdSet() *cobra.Command {
	c := &cobra.Command{
		Use:   "set <machine> <key>=<value>...",
		Short: "Change a machine",
		Long: func() string {
			var sb strings.Builder
			sb.WriteString("Change settings of a machine.\n\nSettings:\n")
			for _, k := range engine.SettableKeys {
				fmt.Fprintf(&sb, "  %-10s %s\n", k.Key, k.Help)
			}
			return sb.String()
		}(),
		Example: `  salvo set dev size=l
  salvo set dev idle=60
  salvo set dev tools=+herdr,-codex
  salvo set dev volume_gb=80`,
		Args:              cobra.MinimumNArgs(2),
		ValidArgsFunction: completeMachines,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			name := args[0]
			var notes []string
			for _, pair := range args[1:] {
				k, v, ok := strings.Cut(pair, "=")
				if !ok {
					return config.Errf("Example: salvo set "+name+" size=l", "%q is not key=value.", pair)
				}
				note, err := a.eng.Set(ctx, name, k, v)
				if err != nil {
					return err
				}
				if note != "" {
					notes = append(notes, note)
				}
			}
			if a.json {
				a.out.Result(map[string]any{"name": name, "config": a.cfg.Machines[name], "notes": notes})
				return nil
			}
			fmt.Println(" " + sOK.Render("✓") + " Changed " + sBold.Render(name) + ".")
			seen := map[string]bool{}
			for _, n := range notes {
				if !seen[n] {
					fmt.Println("   " + sDim.Render(n))
					seen[n] = true
				}
			}
			return nil
		}),
	}
	return c
}

func cmdRemove() *cobra.Command {
	var yes bool
	c := &cobra.Command{
		Use:   "rm <machine>",
		Short: "Delete a machine and its volume, with all data on it",
		Long: `Delete a machine and its volume, with all data on it.

For a server of your own (one you added with salvo add), rm only takes Salvo's
agent and key off it and forgets it here. The server and its files stay.`,
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeMachines,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			name := args[0]
			m, _, _, err := a.eng.Machine(name)
			if err != nil {
				return err
			}
			if engine.IsExisting(m) {
				if err := a.eng.Remove(ctx, name); err != nil {
					return err
				}
				if a.json {
					a.out.Result(map[string]any{"removed": name, "existing": true})
					return nil
				}
				a.out.Close()
				fmt.Println(" " + sOK.Render("✓") + " Salvo forgot " + sBold.Render(name) + ". The server and its files are as they were.")
				return nil
			}
			if !yes {
				if a.json || !isTTY(os.Stdin) {
					return config.Errf("Add --yes to confirm.", "This deletes the volume of %s with all files, repos and logins on it.", name)
				}
				typed := ""
				err := form(huh.NewGroup(huh.NewInput().
					Title("Delete " + name + " for good?").
					Description("This deletes its volume with all files, repos and logins. There is no undo.\nType the name of the machine to confirm.").
					Value(&typed).Validate(func(s string) error {
					if s != name {
						return fmt.Errorf("type %q, or press ctrl+c to keep the machine", name)
					}
					return nil
				})))
				if err != nil {
					return err
				}
			}
			if err := a.eng.Remove(ctx, name); err != nil {
				return err
			}
			// Take the machine out of the tailnet too, when Salvo may.
			if ts := tailscaleClient(); ts != nil {
				_ = ts.Remove(ctx, name)
			}
			if a.json {
				a.out.Result(map[string]string{"removed": name})
				return nil
			}
			a.out.Close()
			fmt.Println(" " + sOK.Render("✓") + " " + sBold.Render(name) + " is gone.")
			return nil
		}),
	}
	c.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask")
	return c
}

func cmdDefault() *cobra.Command {
	return &cobra.Command{
		Use:               "default [machine]",
		Short:             "Show or set the machine that commands use when you name none",
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: completeMachines,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				if _, ok := a.cfg.Machines[args[0]]; !ok {
					return config.Errf("See your machines: salvo ls", "There is no machine named %q.", args[0])
				}
				a.cfg.Settings.DefaultMachine = args[0]
				if err := a.cfg.Save(); err != nil {
					return err
				}
			}
			name, err := a.cfg.ResolveMachine("")
			if err != nil {
				return err
			}
			if a.json {
				a.out.Result(map[string]string{"default": name})
				return nil
			}
			fmt.Println(" The default machine is " + sBold.Render(name) + ".")
			return nil
		}),
	}
}

// sizesMaxAge is how old a price list with its stock may be when `salvo
// sizes` shows it. `salvo up` allows 10 minutes for the same list, and asks
// the cloud again when nothing fits.
const sizesMaxAge = 5 * time.Minute

func cmdSizes() *cobra.Command {
	var account, location, arch string
	var all, fresh bool
	c := &cobra.Command{
		Use:   "sizes",
		Short: "Show the sizes with today's server types and prices",
		Long: `Show the sizes with today's server types and prices. Salvo keeps the answer of
the cloud for 5 minutes and says how old it is. --fresh asks the cloud again.`,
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
				}
			}
			acc, _, err := a.eng.Account(account)
			if err != nil {
				return err
			}
			if location == "" {
				location = acc.Location
			}
			if arch == "" {
				arch = provider.ArchAMD64
			}
			desc, _ := provider.Describe(acc.Kind)
			stop := startWork("Asking " + desc.Title + " for server types and prices")
			maxAge := sizesMaxAge
			if fresh {
				maxAge = 0
			}
			offers, err := a.eng.Offers(ctx, account, location, maxAge)
			stop()
			if err != nil {
				return err
			}
			type row struct {
				engine.SizeClass
				Pick *provider.Offer `json:"pick,omitempty"`
				// HourlyWithTax is the price of Pick with the configured tax.
				HourlyWithTax float64 `json:"hourly_with_tax,omitempty"`
				// MonthAt8h is the cost of 8 hours on 22 days, with tax.
				MonthAt8h float64 `json:"month_at_8h,omitempty"`
				// MonthAlwaysOn is the cost of a full month, with tax.
				MonthAlwaysOn float64 `json:"month_always_on,omitempty"`
			}
			var rowsJSON []row
			for _, s := range engine.Sizes {
				r := row{SizeClass: s}
				if c := engine.Candidates(acc.Kind, offers, engine.Need{CPUs: s.CPUs, MemGB: s.MemGB}, arch, false); len(c) > 0 {
					o := c[0]
					r.Pick = &o
					r.HourlyWithTax = a.eng.WithTax(o.Hourly)
					r.MonthAt8h = r.HourlyWithTax * 8 * 22
					r.MonthAlwaysOn = r.HourlyWithTax * 730
				}
				rowsJSON = append(rowsJSON, r)
			}
			if a.json {
				out := map[string]any{"account": account, "location": location, "arch": arch, "sizes": rowsJSON, "age": math.Floor(a.eng.OffersAge(account, location).Seconds())}
				if all {
					out["offers"] = offers
				}
				a.out.Result(out)
				return nil
			}
			head := "  " + location + "  ·  " + arch
			if age := a.eng.OffersAge(account, location); age >= time.Minute {
				head += "  ·  as of " + engine.Span(age) + " ago"
			}
			fmt.Println(" " + sBold.Render(desc.Title) + sDim.Render(head))
			fmt.Println()
			rows := [][]string{{"   " + sDim.Render("size"), sDim.Render("at least"), sDim.Render("today's pick"), sDim.Render("per hour"), sDim.Render("8 h on 22 days"), sDim.Render("always on")}}
			for _, r := range rowsJSON {
				least := fmt.Sprintf("%d CPUs, %.0f GB", r.CPUs, r.MemGB)
				if r.Pick == nil {
					rows = append(rows, []string{"   " + sBold.Render(r.Name), least, sWarn.Render("sold out right now"), "", "", ""})
					continue
				}
				cur := r.Pick.Currency
				rows = append(rows, []string{"   " + sBold.Render(r.Name), least,
					r.Pick.Type + sDim.Render(fmt.Sprintf(" · %d CPUs, %.0f GB", r.Pick.CPUs, r.Pick.MemGB)),
					engine.Money(r.HourlyWithTax, cur, 3), engine.Money(r.MonthAt8h, cur, 2), sDim.Render(engine.Money(r.MonthAlwaysOn, cur, 2))})
			}
			fmt.Print(table(rows, 3))
			if a.cfg.Settings.TaxPercent > 0 {
				fmt.Println("\n   " + sDim.Render(fmt.Sprintf("Prices include %.0f %% tax.", a.cfg.Settings.TaxPercent)))
			}
			if all {
				fmt.Println()
				sort.SliceStable(offers, func(i, j int) bool { return offers[i].Hourly < offers[j].Hourly })
				rows := [][]string{{"   " + sDim.Render("type"), sDim.Render("CPUs"), sDim.Render("GB"), sDim.Render("arch"), sDim.Render("per hour"), sDim.Render("spot"), ""}}
				for _, o := range offers {
					stock, spotP := "", ""
					if !o.Available {
						stock = sWarn.Render("sold out")
					}
					if o.SpotHourly > 0 {
						spotP = engine.Money(a.eng.WithTax(o.SpotHourly), o.Currency, 3)
					}
					rows = append(rows, []string{"   " + o.Type, fmt.Sprint(o.CPUs), fmt.Sprintf("%.0f", o.MemGB), o.Arch, engine.Money(a.eng.WithTax(o.Hourly), o.Currency, 3), spotP, stock})
				}
				fmt.Print(table(rows, 3))
			}
			return nil
		}),
	}
	c.Flags().StringVar(&account, "provider", "", "the cloud account")
	c.Flags().StringVar(&location, "location", "", "the location (default: the account's)")
	c.Flags().StringVar(&arch, "arch", "", "amd64 (default) or arm64")
	c.Flags().BoolVar(&all, "all", false, "also list every server type")
	c.Flags().BoolVar(&fresh, "fresh", false, "ask the cloud again, also when Salvo has an answer from a moment ago")
	return c
}

func cmdCost() *cobra.Command {
	var days int
	c := &cobra.Command{
		Use:   "cost",
		Short: "Show what your machines cost, and what Salvo saved",
		Args:  cobra.NoArgs,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			sum := a.eng.Cost(days)
			if a.json {
				a.out.Result(sum)
				return nil
			}
			if sum.Sessions == 0 {
				fmt.Println(" No session in the last " + fmt.Sprint(days) + " days.")
				return nil
			}
			cur := sum.Currency
			fmt.Println(" " + sBold.Render(engine.Money(sum.Total, cur, 2)) + sDim.Render(fmt.Sprintf("  in the last %d days  ·  %s, %s", days, plural(sum.Sessions, "session"), plural(int(sum.Hours+0.5), "paid hour"))))
			if sum.Saved > 0.01 {
				fmt.Println(" " + sOK.Render(engine.Money(sum.Saved, cur, 2)+" saved") + sDim.Render("  compared with the same machines running the whole time ("+engine.Money(sum.AlwaysOn, cur, 2)+")"))
			}
			if sum.Month.Sessions > 0 {
				fmt.Println(" " + sDim.Render(fmt.Sprintf("%s so far: %s, %s saved", sum.Month.Name, engine.Money(sum.Month.Total, cur, 2), engine.Money(sum.Month.Saved, cur, 2))))
			}
			var vals []float64
			for _, d := range sum.Days {
				vals = append(vals, d.Total)
			}
			fmt.Println()
			fmt.Println("   " + sAccent.Render(spark(vals, 0)) + sDim.Render("  per day"))
			fmt.Println()
			var rows [][]string
			for _, m := range sum.Machines {
				rows = append(rows, []string{"   " + sBold.Render(m.Name), engine.Money(m.Total, m.Currency, 2), sDim.Render(fmt.Sprintf("%s, %.0f h", plural(m.Sessions, "session"), m.Hours))})
			}
			fmt.Print(table(rows, 3))
			fmt.Println()
			rows = nil
			for i, r := range sum.Recent {
				if i >= 8 {
					break
				}
				rows = append(rows, []string{"   " + sDim.Render(r.Start.Local().Format("Mon 2 Jan 15:04")), r.Machine, r.Type,
					engine.Span(r.End.Sub(r.Start)), engine.Money(r.CostWithTax, r.Currency, 2), sDim.Render(r.Reason)})
			}
			fmt.Print(table(rows, 3))
			return nil
		}),
	}
	c.Flags().IntVar(&days, "days", 30, "how many days to look back")
	return c
}

func cmdAdopt() *cobra.Command {
	var account, user string
	c := &cobra.Command{
		Use:   "adopt [machine]",
		Short: "Use a machine here that you made on another computer",
		Long: `A machine lives in your cloud account, not on one computer. When you made it
on another computer, this command adds it to the config here. Without a name
it lists the machines that it can adopt.`,
		Args: cobra.MaximumNArgs(1),
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			stop := startWork("Looking through your cloud accounts")
			orphans := a.eng.Adoptable(ctx)
			stop()
			if len(args) == 0 {
				if a.json {
					a.out.Result(map[string]any{"adoptable": orphans})
					return nil
				}
				if len(orphans) == 0 {
					fmt.Println(" Every machine in your accounts is known here.")
					return nil
				}
				for _, o := range orphans {
					fmt.Println(" " + sBold.Render(o.Machine) + sDim.Render(fmt.Sprintf("  %s %s, %d GB volume", o.Account, o.Location, o.VolumeGB)) + "  " + sCode.Render("salvo adopt "+o.Machine))
				}
				return nil
			}
			for _, o := range orphans {
				if o.Machine == args[0] && (account == "" || account == o.Account) {
					if err := a.eng.Adopt(ctx, o.Account, o.Machine, user); err != nil {
						return err
					}
					if a.json {
						a.out.Result(map[string]string{"adopted": o.Machine})
						return nil
					}
					fmt.Println(" " + sOK.Render("✓") + " " + sBold.Render(o.Machine) + " is known here now. Start it: " + sCode.Render("salvo up "+o.Machine))
					fmt.Println("   " + sDim.Render("Salvo assumes the account name "+a.cfg.Machines[o.Machine].User+" on the machine. If you made it with another name, adopt it again with --user."))
					return nil
				}
			}
			return config.Errf("See what is there: salvo adopt", "No connected account has a machine named %q that is unknown here.", args[0])
		}),
	}
	c.Flags().StringVar(&account, "provider", "", "the cloud account, when two have a machine with that name")
	c.Flags().StringVar(&user, "user", "", "the Linux account that the machine was made with (default: your login name here)")
	return c
}
