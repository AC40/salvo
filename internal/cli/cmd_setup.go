package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/huh"
	"github.com/spf13/cobra"

	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/engine"
	"github.com/AC40/salvo/internal/provider"
	"github.com/AC40/salvo/internal/tools"
)

// safeLink reports whether Salvo opens a link that came from a server. Only a
// web page and the T3 Code app count. A path, a file: or an smb: link would
// make this computer start a program that the server chose, and a text that
// starts with "-" would be an option of the open command.
func safeLink(link string) bool {
	u, err := url.Parse(link)
	return err == nil && (u.Scheme == "https" && u.Host != "" || u.Scheme == "t3code")
}

// openLink opens a link or an app link on this computer.
func openLink(url string) {
	if !safeLink(url) {
		return
	}
	if a.cfg != nil && a.cfg.Settings.NoOpenLinks || os.Getenv("SALVO_NO_OPEN") != "" {
		return
	}
	switch runtime.GOOS {
	case "darwin":
		_ = exec.Command("open", url).Start()
	case "linux":
		if os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != "" {
			_ = exec.Command("xdg-open", url).Start()
		}
	}
}

// setupOptions are the flags of `salvo setup`.
type setupOptions struct {
	// yes takes the defaults and asks nothing.
	yes, plan, noLogin, noSSH, noSkill, shared bool
	provider, name, size, location             string
}

func cmdSetup() *cobra.Command {
	var o setupOptions
	c := &cobra.Command{
		Use:   "setup",
		Short: "Connect a cloud and make your first machine",
		Long: `Connect a cloud and make your first machine. Salvo proposes a machine with good
defaults and its price, and starts it when you say yes. You can change
everything first.

With --yes it asks nothing: it uses the cloud account that is connected, or the
one cloud login that it finds on this computer. --plan shows the proposal and
makes nothing.`,
		Example: `  salvo setup
  salvo setup --yes --size s
  salvo setup --plan --json
  salvo --demo setup          # try it without a cloud account`,
		Args: cobra.NoArgs,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			if !o.yes && !o.plan && (a.json || !isTTY(os.Stdin)) {
				return config.Errf("In a script, use: salvo setup --yes. Or in steps: salvo provider add <kind> --field key=value, then salvo new <name> --size m", "The setup asks questions, so it needs a terminal.")
			}
			return runSetup(ctx, o)
		}),
	}
	c.Flags().BoolVarP(&o.yes, "yes", "y", false, "take the defaults and ask nothing")
	c.Flags().BoolVar(&o.plan, "plan", false, "show what the setup would make, and make nothing")
	c.Flags().StringVar(&o.provider, "provider", "", "the cloud account, or the cloud to connect: hetzner, azure or gcp")
	c.Flags().StringVar(&o.name, "name", "dev", "the name of the machine")
	c.Flags().StringVar(&o.size, "size", "", "xs, s, m, l, xl, CPUsxGB such as 8x32, or a server type (default m)")
	c.Flags().StringVar(&o.location, "location", "", "where the machine lives (default: the nearest location with stock)")
	c.Flags().BoolVar(&o.shared, "shared-project", false, "with --yes: use a login that was found, although its project holds other things")
	c.Flags().BoolVar(&o.noLogin, "no-login", false, "do not wait for the tools and their logins")
	c.Flags().BoolVar(&o.noSSH, "no-ssh-config", false, "do not add Salvo's line to ~/.ssh/config")
	c.Flags().BoolVar(&o.noSkill, "no-skill", false, "do not teach the coding agents on this computer to use Salvo")
	return c
}

func heading(s string) {
	fmt.Println()
	fmt.Println(" " + sAccent.Bold(true).Render(s))
}

// say prints a line for people. With --json, standard output is for programs.
func say(line string) {
	if !a.json {
		a.out.Close()
		fmt.Println(line)
	}
}

// foundLogin is a cloud login that is on this computer already.
type foundLogin struct {
	desc   provider.Descriptor
	creds  provider.Credentials
	source string
}

// findLogins looks for all clouds at the same time: a look can take seconds,
// because some of them ask a command line tool. only limits it to one cloud.
func findLogins(ctx context.Context, only string) []foundLogin {
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	kinds := provider.Kinds(false)
	found := make([]*foundLogin, len(kinds))
	var wg sync.WaitGroup
	for i, k := range kinds {
		if k.Detect == nil || (only != "" && string(k.Kind) != only) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if creds, source, ok := k.Detect(cctx); ok {
				found[i] = &foundLogin{k, creds, source}
			}
		}()
	}
	wg.Wait()
	var out []foundLogin
	for _, f := range found {
		if f != nil {
			out = append(out, *f)
		}
	}
	return out
}

// setupAccount returns the account for the first machine and connects one
// when there is none.
func setupAccount(ctx context.Context, o setupOptions) (string, error) {
	if o.provider != "" && a.cfg.Providers[o.provider] != nil {
		return o.provider, nil
	}
	if names := a.cfg.AccountNames(); len(names) > 0 && o.provider == "" {
		return names[0], nil
	}
	if a.demo {
		d, err := provider.Describe(provider.Fake)
		if err != nil {
			return "", err
		}
		return connectNow(ctx, d, provider.Credentials{})
	}
	if !o.yes && !o.plan {
		return connectFlow(ctx, o.provider, false)
	}
	stop := startWork("Looking for cloud logins on this computer")
	fit := findLogins(ctx, o.provider)
	stop()
	switch {
	case len(fit) == 1:
		if n, shared := sharedProject(ctx, fit[0]); shared && !o.shared {
			return "", config.Errf("Make a project that is only for Salvo at "+fit[0].desc.SetupURL+", and give Salvo a token of it: salvo provider add hetzner --field token=-. To use this one anyway, add --shared-project.",
				"%s %s", sharedProjectText(n), tokenText)
		}
		return connectNow(ctx, fit[0].desc, fit[0].creds)
	case len(fit) > 1:
		return "", config.Errf("Say which one: salvo setup --yes --provider "+string(fit[0].desc.Kind), "Salvo found logins for more than one cloud on this computer.")
	}
	return "", config.Errf("Connect one first: salvo provider add hetzner --field token=-", "No cloud account is connected, and Salvo found no cloud login on this computer.")
}

// planLines describes the proposal: what it is, what it costs, when it stops.
func planLines(p *engine.SetupPlan) []string {
	where := p.Location
	if p.City != "" {
		where = p.City + " (" + p.Location + ")"
	}
	shape := "size " + p.Size
	if p.CPUs > 0 {
		shape = fmt.Sprintf("%d CPUs, %.0f GB", p.CPUs, p.MemGB)
	}
	cost := engine.Money(p.Hourly, p.Currency, 3) + " per hour, only while it runs"
	if p.BillingUnit == string(provider.BillHour) {
		cost += ", in full hours"
	}
	disk := fmt.Sprintf("%d GB for your files", p.VolumeGB)
	if p.VolumeMonthly > 0 {
		disk += ", " + engine.Money(p.VolumeMonthly, p.Currency, 2) + " per month, also while it is off"
	}
	return []string{
		shape + " at " + p.ProviderTitle + " in " + where,
		cost,
		fmt.Sprintf("Stops itself after %d idle minutes", p.IdleMinutes),
		disk,
	}
}

// runSetup is the first run: connect a cloud, propose a machine, start it.
func runSetup(ctx context.Context, o setupOptions) error {
	if o.name == "" {
		o.name = "dev"
	}
	if !a.json {
		fmt.Println()
		fmt.Println(" " + sBold.Render("Salvo") + sDim.Render("  cloud machines that exist only while they work"))
	}

	account, err := setupAccount(ctx, o)
	if err != nil {
		return err
	}

	// The machine: one that is there, or a new one with good defaults.
	name := ""
	if names := a.cfg.MachineNames(); len(names) > 0 && !o.plan {
		name = names[0]
		if d := a.cfg.Settings.DefaultMachine; a.cfg.Machines[d] != nil {
			name = d
		}
		say(" " + sOK.Render("✓") + " You have the machine " + sBold.Render(name) + ".")
		if !o.yes {
			if ok, err := confirm("Start "+name+" now?", "", true); err != nil {
				return err
			} else if !ok {
				say(" Start it when you are ready: " + sCode.Render("salvo up "+name))
				return nil
			}
		}
	} else {
		d, _ := provider.Describe(a.cfg.Providers[account].Kind)
		stop := startWork("Asking " + d.Title + " for sizes, prices and the nearest location")
		plan, err := a.eng.PlanFirst(ctx, account, o.name, o.size, o.location)
		stop()
		if err != nil {
			return err
		}
		if o.plan {
			if a.json {
				a.out.Result(map[string]any{"plan": plan})
				return nil
			}
			heading(plan.Name)
			for _, l := range planLines(plan) {
				fmt.Println("   " + l)
			}
			return nil
		}
		m := plan.Machine()
		name = plan.Name
		choice := "start"
		switch {
		case o.yes && plan.SoldOut:
			return config.Errf("Try another size: salvo setup --yes --size l", "The size %s is sold out near you right now.", plan.Size).WithCode(config.CodeSoldOut)
		case !o.yes:
			text := strings.Join(planLines(plan), "\n")
			if plan.SoldOut {
				text, choice = "The size "+plan.Size+" is sold out near you right now. Choose another one.", "change"
			}
			if !o.noSSH && !engine.SSHIncluded() {
				text += "\n`ssh " + name + "` works too: Salvo adds one line to ~/.ssh/config"
			}
			if dirs := skillTargets(); !o.noSkill && len(dirs) > 0 && !skillInstalled() {
				text += "\n" + strings.Join(skillNames(dirs), " and ") + " on this computer learn to use Salvo (a small skill file)"
			}
			if err := form(huh.NewGroup(huh.NewSelect[string]().Title("Start your first machine, "+name+"?").Description(text).Options(
				huh.NewOption("Start it", "start"),
				huh.NewOption("Change something first", "change"),
				huh.NewOption("Not now", "no"),
			).Value(&choice))); err != nil {
				return err
			}
		}
		switch choice {
		case "no":
			say(" Nothing was made. Run " + sCode.Render("salvo setup") + " again when you are ready.")
			return nil
		case "change":
			if err := askLocation(ctx, account, plan.Location); err != nil {
				return err
			}
			n, mm, err := askMachine(ctx, name, account)
			if err != nil {
				return err
			}
			name, m = n, *mm
			if !o.noSSH && !engine.SSHIncluded() {
				ok, err := confirm("Make `ssh "+name+"` work?", "Salvo adds one Include line at the top of ~/.ssh/config. Then ssh, scp, rsync and editors reach your machines by name, and wake them when they are off.", true)
				if err != nil {
					return err
				}
				o.noSSH = !ok
			}
			if dirs := skillTargets(); !o.noSkill && len(dirs) > 0 && !skillInstalled() {
				ok, err := confirm("Teach your coding agents to use Salvo?", "Salvo installs a small skill for "+strings.Join(skillNames(dirs), " and ")+". Your agents then know when and how to start a machine.", true)
				if err != nil {
					return err
				}
				o.noSkill = !ok
			}
		}
		if err := a.eng.NewMachine(name, m); err != nil {
			return err
		}
	}

	if !o.noSSH && !engine.SSHIncluded() {
		err := engine.WriteSSHConfig(a.cfg)
		if err == nil {
			err = engine.IncludeSSH()
		}
		if err != nil {
			say(" " + sWarn.Render("!") + " The SSH config was not changed: " + err.Error())
		}
	}
	if !o.noSkill && len(skillTargets()) > 0 && !skillInstalled() {
		_, _ = installSkill()
	}

	say("")
	res, err := a.eng.Up(ctx, name, engine.UpOptions{})
	if err != nil {
		return err
	}
	if a.json {
		a.out.Result(res)
		return nil
	}
	a.out.Close()
	printUp(res)
	fmt.Println()
	rows := [][]string{
		{"   " + sCode.Render("salvo up"), sDim.Render("start " + name)},
		{"   " + sCode.Render("salvo ssh"), sDim.Render("a shell on it")},
		{"   " + sCode.Render("salvo status"), sDim.Render("what it does and what it costs")},
		{"   " + sCode.Render("salvo down"), sDim.Render("stop it now. It also stops itself when it is idle.")},
	}
	if res.CannotStopItself {
		rows[3][1] = sDim.Render("stop it. It cannot stop itself (see the warning above).")
	}
	fmt.Print(table(rows, 3))
	return afterUp(ctx, res, o.noLogin)
}

// afterUp follows the install of the tools and runs the open logins, when a
// person sits there. Both can also happen later.
func afterUp(ctx context.Context, res *engine.UpResult, noLogin bool) error {
	if !res.ToolsInstalling && len(res.NeedLogin) == 0 {
		return nil
	}
	name := res.View.Name
	if noLogin || !isTTY(os.Stdin) {
		return nil
	}
	fmt.Println()
	if res.ToolsInstalling {
		fmt.Println(" " + sDim.Render("Your tools install on "+name+" now. You can work already, in another window. When they are"))
		fmt.Println(" " + sDim.Render("ready, Salvo asks for the logins. Ctrl-C ends only this wait. Later: ") + sCode.Render("salvo login "+name))
	}
	return runLogin(ctx, name, nil, true)
}

// askLocation lets the user pick where the machines of an account live.
func askLocation(ctx context.Context, account, loc string) error {
	acc, p, err := a.eng.Account(account)
	if err != nil {
		return err
	}
	desc, _ := provider.Describe(acc.Kind)
	stop := startWork("Asking " + desc.Title + " for locations")
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	locs, lerr := p.Locations(cctx)
	cancel()
	stop()
	if lerr != nil || len(locs) < 2 {
		return nil
	}
	var opts []huh.Option[string]
	for _, l := range locs {
		opts = append(opts, huh.NewOption(fmt.Sprintf("%-18s %s", l.ID, sDim.Render(strings.TrimSuffix(l.City+", "+l.Country, ", "))), l.ID))
	}
	if err := form(huh.NewGroup(huh.NewSelect[string]().Title("Where should your machines live?").
		Description("Near you is best. A machine and its volume stay in one location.").Options(opts...).Value(&loc).Height(10))); err != nil {
		return err
	}
	a.cfg.Providers[account].Location = loc
	return a.cfg.Save()
}

// connectFlow asks for a cloud and its credentials, checks them and saves
// the account. It returns the account name. With askWhere it also asks for the
// location of new machines.
func connectFlow(ctx context.Context, kindArg string, askWhere bool) (string, error) {
	finish := func(desc provider.Descriptor, creds provider.Credentials) (string, error) {
		name, err := connectNow(ctx, desc, creds)
		if err == nil && askWhere {
			err = askLocation(ctx, name, a.cfg.Providers[name].Location)
		}
		return name, err
	}
	kinds := provider.Kinds(a.demo)
	var desc provider.Descriptor
	if kindArg != "" {
		d, err := provider.Describe(provider.Kind(kindArg))
		if err != nil {
			var names []string
			for _, k := range kinds {
				names = append(names, string(k.Kind))
			}
			return "", config.Errf("Salvo knows: "+strings.Join(names, ", "), "%q is not a cloud that Salvo knows.", kindArg)
		}
		desc = d
	} else {
		// Credentials that are on this computer already make the choice easy.
		stop := startWork("Looking for cloud logins on this computer")
		found := map[provider.Kind]foundLogin{}
		for _, f := range findLogins(ctx, "") {
			found[f.desc.Kind] = f
		}
		stop()
		var opts []huh.Option[string]
		choice := ""
		for _, k := range kinds {
			label := fmt.Sprintf("%-14s %s", k.Title, sDim.Render(clip(k.Tagline, termWidth()-24)))
			if f, ok := found[k.Kind]; ok {
				opts = append(opts, huh.NewOption(fmt.Sprintf("%-14s %s", k.Title, sOK.Render("use "+f.source)), "found:"+string(k.Kind)))
				if choice == "" {
					choice = "found:" + string(k.Kind)
				}
				label = fmt.Sprintf("%-14s %s", k.Title, sDim.Render("with another login"))
			}
			opts = append(opts, huh.NewOption(label, string(k.Kind)))
		}
		if choice == "" {
			choice = string(kinds[0].Kind)
		}
		if err := form(huh.NewGroup(huh.NewSelect[string]().Title("Which cloud?").Description("You can connect more later with `salvo provider add`.").Options(opts...).Value(&choice))); err != nil {
			return "", err
		}
		if kind, ok := strings.CutPrefix(choice, "found:"); ok {
			f := found[provider.Kind(kind)]
			// A login that is here already can belong to a project with other
			// things in it. Then Salvo says what it does with it, and asks.
			if n, shared := sharedProject(ctx, f); shared {
				use, err := confirm("Use "+f.source+"?", sharedProjectText(n)+" "+tokenText+" Better: say no, and make a project that is only for Salvo.", false)
				if err != nil {
					return "", err
				}
				if use {
					return finish(f.desc, f.creds)
				}
				choice = kind
			} else {
				return finish(f.desc, f.creds)
			}
		}
		desc, _ = provider.Describe(provider.Kind(choice))
	}

	if desc.Kind == provider.Fake {
		return finish(desc, provider.Credentials{})
	}
	fmt.Println()
	for i, s := range desc.SetupSteps {
		fmt.Printf("   %s %s\n", sDim.Render(fmt.Sprintf("%d.", i+1)), s)
	}
	fmt.Println("   " + sCode.Render(desc.SetupURL))
	fmt.Println()
	if open, err := confirm("Open that page in the browser?", "", true); err != nil {
		return "", err
	} else if open {
		openLink(desc.SetupURL)
	}
	creds := provider.Credentials{}
	for {
		var fields []huh.Field
		values := map[string]*string{}
		for _, f := range desc.Fields {
			v := creds[f.Key]
			values[f.Key] = &v
			title := f.Label
			if f.Optional {
				title += " (optional)"
			}
			var field huh.Field
			if f.Multiline {
				field = huh.NewText().Title(title).Description(f.Help).Value(values[f.Key]).Lines(6)
			} else {
				in := huh.NewInput().Title(title).Description(f.Help).Value(values[f.Key])
				if f.Secret {
					in = in.EchoMode(huh.EchoModePassword)
				}
				field = in
			}
			fields = append(fields, field)
		}
		if err := form(huh.NewGroup(fields...)); err != nil {
			return "", err
		}
		for k, v := range values {
			creds[k] = strings.TrimSpace(*v)
		}
		name, err := finish(desc, creds)
		if err == nil {
			return name, nil
		}
		a.out.Close()
		fmt.Fprintln(os.Stderr, " "+sErr.Render("✗")+" "+err.Error())
		again, cerr := confirm("Try again?", "", true)
		if cerr != nil || !again {
			return "", &exitError{1}
		}
	}
}

// connectNow checks credentials and saves the account.
func connectNow(ctx context.Context, desc provider.Descriptor, creds provider.Credentials) (string, error) {
	name := string(desc.Kind)
	if a.demo && desc.Kind == provider.Fake {
		name = "demo"
	}
	for i := 2; a.cfg.Providers[name] != nil; i++ {
		name = fmt.Sprintf("%s%d", desc.Kind, i)
	}
	stop := startWork("Checking the credentials with " + desc.Title)
	acct, err := a.eng.Connect(ctx, name, desc.Kind, creds, "")
	stop()
	if err != nil {
		return "", err
	}
	label := acct.Name
	if label == "" {
		label = acct.ID
	}
	say(" " + sOK.Render("✓") + " Connected to " + desc.Title + sDim.Render("  "+label+"  ·  secrets are in "+tilde(a.eng.Secrets.Where())))
	return name, nil
}

// tokenText says what Salvo does with a Hetzner token.
const tokenText = "Salvo copies this token to each server, so that the server can delete itself. The token opens the whole Hetzner project."

// sharedProject reports whether the project of a login that was found on this
// computer holds, or may hold, things that Salvo did not make. The token of
// such a project goes to each server, so the user must know.
func sharedProject(ctx context.Context, f foundLogin) (int, bool) {
	if f.desc.Kind != provider.Hetzner {
		return 0, false
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	n, err := engine.ForeignResources(cctx, f.desc, f.creds)
	return n, err != nil || n > 0
}

// sharedProjectText says that a project holds things that are not Salvo's.
func sharedProjectText(n int) string {
	if n <= 0 {
		return "Salvo could not see whether this project holds other things."
	}
	return "This project holds other things: " + plural(n, "resource") + " (servers, volumes) that Salvo did not make."
}

func cmdProvider() *cobra.Command {
	c := &cobra.Command{
		Use:     "provider",
		Aliases: []string{"providers"},
		Short:   "Connect, list and remove cloud accounts",
		Args:    cobra.NoArgs,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			return listProviders()
		}),
	}
	var fields []string
	var location, name string
	add := &cobra.Command{
		Use:   "add [hetzner|azure|gcp]",
		Short: "Connect a cloud account",
		Long: `Connect a cloud account. In a terminal salvo asks for what it needs. With
--field it does not ask, so that scripts and the app can use it. A field value
"-" is read from standard input, so that a secret does not show in the list of
running programs.`,
		Example: `  salvo provider add
  salvo provider add hetzner
  echo "$TOKEN" | salvo provider add hetzner --field token=- --location hel1`,
		Args: cobra.MaximumNArgs(1),
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			kind := ""
			if len(args) == 1 {
				kind = args[0]
			}
			if len(fields) == 0 && !cmd.Flags().Changed("detect") {
				if a.json || !isTTY(os.Stdin) {
					return config.Errf("Example: salvo provider add hetzner --field token=-", "Give the credentials with --field, or use --detect.")
				}
				_, err := connectFlow(ctx, kind, true)
				return err
			}
			desc, err := provider.Describe(provider.Kind(kind))
			if err != nil {
				return config.Errf("Salvo knows: hetzner, azure, gcp", "Name the cloud to connect.")
			}
			creds := provider.Credentials{}
			if detect, _ := cmd.Flags().GetBool("detect"); detect {
				found, _, ok := desc.Detect(ctx)
				if !ok {
					return config.Errf(desc.SetupURL, "Salvo found no %s login on this computer.", desc.Title)
				}
				if shared, _ := cmd.Flags().GetBool("shared-project"); !shared {
					cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
					n, err := engine.ForeignResources(cctx, desc, found)
					cancel()
					if err == nil && n > 0 {
						return config.Errf("Make a new project at "+desc.SetupURL+" that is only for Salvo, and give Salvo a token of that project. To use this one anyway: salvo provider add "+string(desc.Kind)+" --detect --shared-project",
							"%s Salvo copies the token to each of its servers, and the token opens the whole project.", sharedProjectText(n))
					}
				}
				creds = found
			}
			// Values that come from standard input: one field takes all of
			// it, so that a key file with many lines works. Several fields
			// take one line each, in the order of the flags.
			fromStdin := 0
			for _, f := range fields {
				if strings.HasSuffix(f, "=-") {
					fromStdin++
				}
			}
			stdin := bufio.NewReader(os.Stdin)
			for _, f := range fields {
				k, v, ok := strings.Cut(f, "=")
				if !ok {
					return config.Errf("", "%q is not key=value.", f)
				}
				for _, d := range desc.Fields {
					if d.Key == k && d.Secret && v != "-" {
						return config.Errf("Send it on standard input: echo \"$TOKEN\" | salvo provider add "+string(desc.Kind)+" --field "+k+"=-",
							"The %s is a secret, and every program on this computer can read the arguments of a command.", d.Label)
					}
				}
				if v == "-" {
					if fromStdin == 1 {
						data, _ := io.ReadAll(stdin)
						v = strings.TrimSpace(string(data))
					} else {
						line, _ := stdin.ReadString('\n')
						v = strings.TrimSpace(line)
					}
				}
				creds[k] = v
			}
			if name == "" {
				name = string(desc.Kind)
			}
			acct, err := a.eng.Connect(ctx, name, desc.Kind, creds, location)
			if err != nil {
				return err
			}
			if a.json {
				a.out.Result(map[string]any{"name": name, "kind": desc.Kind, "account": acct, "location": a.cfg.Providers[name].Location})
				return nil
			}
			fmt.Println(" " + sOK.Render("✓") + " Connected to " + desc.Title + sDim.Render("  "+acct.Name))
			return nil
		}),
	}
	add.Flags().StringArrayVar(&fields, "field", nil, "a credential field as key=value; value - reads standard input")
	add.Flags().Bool("detect", false, "use the login that is on this computer already")
	add.Flags().Bool("shared-project", false, "with --detect: use the login although its project holds other things")
	add.Flags().StringVar(&location, "location", "", "the default location for new machines")
	add.Flags().StringVar(&name, "name", "", "a name for the account, when you connect two of one cloud")

	rm := &cobra.Command{
		Use:   "rm <account>",
		Short: "Disconnect a cloud account. Nothing in the cloud is deleted",
		Args:  cobra.ExactArgs(1),
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			if err := a.eng.Disconnect(args[0]); err != nil {
				return err
			}
			if a.json {
				a.out.Result(map[string]string{"removed": args[0]})
				return nil
			}
			fmt.Println(" " + sOK.Render("✓") + " Disconnected " + args[0] + ".")
			return nil
		}),
	}
	ls := &cobra.Command{
		Use:   "ls",
		Short: "List the connected cloud accounts",
		Args:  cobra.NoArgs,
		RunE:  run(func(ctx context.Context, cmd *cobra.Command, args []string) error { return listProviders() }),
	}
	set := &cobra.Command{
		Use:   "location <account> <location>",
		Short: "Set the default location of an account for new machines",
		Args:  cobra.ExactArgs(2),
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			acc, ok := a.cfg.Providers[args[0]]
			if !ok {
				return config.Errf("See: salvo provider ls", "No cloud account named %q is connected.", args[0])
			}
			acc.Location = args[1]
			if err := a.cfg.Save(); err != nil {
				return err
			}
			if a.json {
				a.out.Result(map[string]string{"account": args[0], "location": args[1]})
			} else {
				fmt.Println(" " + sOK.Render("✓") + " New machines of " + args[0] + " go to " + args[1] + ".")
			}
			return nil
		}),
	}
	locs := &cobra.Command{
		Use:   "locations <account>",
		Short: "List the locations of an account",
		Args:  cobra.ExactArgs(1),
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			_, p, err := a.eng.Account(args[0])
			if err != nil {
				return err
			}
			list, err := p.Locations(ctx)
			if err != nil {
				return err
			}
			if a.json {
				a.out.Result(map[string]any{"locations": list})
				return nil
			}
			var rows [][]string
			for _, l := range list {
				rows = append(rows, []string{"   " + l.ID, sDim.Render(l.City), sDim.Render(l.Country)})
			}
			fmt.Print(table(rows, 3))
			return nil
		}),
	}
	c.AddCommand(add, rm, ls, set, locs)
	return c
}

func listProviders() error {
	type row struct {
		Name string `json:"name"`
		*config.Account
		Title    string   `json:"title"`
		Machines []string `json:"machines"`
	}
	var rows []row
	for _, n := range a.cfg.AccountNames() {
		acc := a.cfg.Providers[n]
		d, _ := provider.Describe(acc.Kind)
		r := row{Name: n, Account: acc, Title: d.Title, Machines: []string{}}
		for _, m := range a.cfg.MachineNames() {
			if a.cfg.Machines[m].Provider == n {
				r.Machines = append(r.Machines, m)
			}
		}
		rows = append(rows, r)
	}
	if a.json {
		if rows == nil {
			rows = []row{}
		}
		a.out.Result(map[string]any{"providers": rows})
		return nil
	}
	if len(rows) == 0 {
		fmt.Println(" No cloud account is connected. Connect one: " + sCode.Render("salvo provider add"))
		return nil
	}
	var t [][]string
	for _, r := range rows {
		t = append(t, []string{" " + sOK.Render("●"), sBold.Render(r.Name), r.Title, sDim.Render(r.Location), sDim.Render(r.AccountName), sDim.Render(strings.Join(r.Machines, ", "))})
	}
	fmt.Print(table(t, 3))
	return nil
}

func cmdTools() *cobra.Command {
	var install bool
	c := &cobra.Command{
		Use:               "tools [machine]",
		Short:             "Show the tools of a machine, or the catalog",
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: completeMachines,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			if len(args) == 0 && !install {
				if a.json {
					a.out.Result(map[string]any{"tools": tools.All()})
					return nil
				}
				for _, g := range tools.GroupTitles {
					fmt.Println(" " + sDim.Render(g.Title))
					var rows [][]string
					for _, t := range tools.All() {
						if t.Group != g.ID {
							continue
						}
						tag := ""
						if t.BuiltIn {
							tag = sFaint.Render("always")
						} else if t.Default {
							tag = sFaint.Render("default")
						}
						rows = append(rows, []string{"   " + sBold.Render(t.ID), t.Summary, tag})
					}
					fmt.Print(table(rows, 3))
				}
				fmt.Println("\n " + sDim.Render("Change a machine's tools: ") + sCode.Render("salvo set <machine> tools=+herdr,-codex"))
				return nil
			}
			name, err := machineArg(args)
			if err != nil {
				return err
			}
			if install {
				if err := a.eng.InstallTools(ctx, name); err != nil {
					return err
				}
				a.out.Close()
			}
			stop := startWork("Asking " + name + " about its tools")
			state, err := a.eng.ToolState(ctx, name)
			stop()
			if err != nil {
				return err
			}
			if a.json {
				a.out.Result(map[string]any{"machine": name, "tools": state})
				return nil
			}
			fmt.Print(toolTable(state))
			if open := tools.NeedLogin(state); len(open) > 0 {
				fmt.Println("\n " + sDim.Render("Finish the open logins: ") + sCode.Render("salvo login "+name))
			}
			return nil
		}),
	}
	c.Flags().BoolVar(&install, "install", false, "install the machine's tools again")
	return c
}

func cmdSSHConfig() *cobra.Command {
	var install, uninstall bool
	c := &cobra.Command{
		Use:   "ssh-config",
		Short: "Make `ssh <machine>` work, or show Salvo's SSH config",
		Long: `Salvo keeps its own SSH config with one entry per machine. With --install it
adds one Include line at the top of ~/.ssh/config. After that ssh, scp, rsync,
git and editors reach a machine by its name, and a machine that is off starts
when you connect.`,
		Args: cobra.NoArgs,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			if err := engine.WriteSSHConfig(a.cfg); err != nil {
				return err
			}
			switch {
			case install:
				if err := engine.IncludeSSH(); err != nil {
					return err
				}
			case uninstall:
				if err := engine.ExcludeSSH(); err != nil {
					return err
				}
			}
			if a.json {
				a.out.Result(map[string]any{"path": config.SSHConfigPath(), "included": engine.SSHIncluded()})
				return nil
			}
			switch {
			case install:
				fmt.Println(" " + sOK.Render("✓") + " `ssh <machine>` works now.")
			case uninstall:
				fmt.Println(" " + sOK.Render("✓") + " Removed the Include line from ~/.ssh/config.")
			default:
				data, _ := os.ReadFile(config.SSHConfigPath())
				fmt.Print(string(data))
				if !engine.SSHIncluded() {
					fmt.Fprintln(os.Stderr, "\n "+sDim.Render("Not in ~/.ssh/config yet. Add it: ")+sCode.Render("salvo ssh-config --install"))
				}
			}
			return nil
		}),
	}
	c.Flags().BoolVar(&install, "install", false, "add the Include line to ~/.ssh/config")
	c.Flags().BoolVar(&uninstall, "uninstall", false, "remove the Include line again")
	return c
}

func cmdConfig() *cobra.Command {
	c := &cobra.Command{
		Use:   "config [key] [value]",
		Short: "Show or change general settings",
		Long: `Show or change general settings.

Settings:
  tax_percent   Tax to add to prices on screen, for example 19. Clouds list prices without tax.
  packages      Extra apt packages for the system image, comma separated. Applies at the next ` + "`salvo bake`" + `.
  open_links    false: Salvo does not open login links in the browser.
  notify_command  A command on this computer that runs for each alert about a server or a
                service, next to the app's notification. It gets the alert in
                $SALVO_ALERT_TITLE and $SALVO_ALERT_TEXT. Try it: salvo alerts test`,
		Args: cobra.MaximumNArgs(2),
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			s := &a.cfg.Settings
			if len(args) == 2 {
				switch args[0] {
				case "tax_percent", "tax":
					var v float64
					if _, err := fmt.Sscanf(args[1], "%g", &v); err != nil || v < 0 || v > 50 {
						return config.Errf("", "The tax must be a number between 0 and 50.")
					}
					s.TaxPercent = v
				case "packages":
					var pkgs []string
					for _, p := range strings.Split(args[1], ",") {
						if p = strings.TrimSpace(p); p != "" {
							if err := config.ValidPackage(p); err != nil {
								return err
							}
							pkgs = append(pkgs, p)
						}
					}
					sort.Strings(pkgs)
					s.Packages = pkgs
				case "open_links":
					s.NoOpenLinks = args[1] == "false"
				case "notify_command":
					s.NotifyCommand = strings.TrimSpace(args[1])
				default:
					return config.Errf("See: salvo config --help", "%q is not a setting.", args[0])
				}
				if err := a.cfg.Save(); err != nil {
					return err
				}
			}
			if a.json {
				a.out.Result(map[string]any{"settings": s, "path": config.Path()})
				return nil
			}
			rows := [][]string{
				{"   " + sDim.Render("tax_percent"), fmt.Sprintf("%g", s.TaxPercent)},
				{"   " + sDim.Render("packages"), orText(strings.Join(s.Packages, ", "), sFaint.Render("none"))},
				{"   " + sDim.Render("open_links"), fmt.Sprint(!s.NoOpenLinks)},
				{"   " + sDim.Render("notify_command"), orText(s.NotifyCommand, sFaint.Render("none"))},
				{"   " + sDim.Render("file"), config.Path()},
			}
			fmt.Print(table(rows, 3))
			return nil
		}),
	}
	return c
}

func orText(s, alt string) string {
	if s == "" {
		return alt
	}
	return s
}
