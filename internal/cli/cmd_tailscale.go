package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/charmbracelet/huh"
	"github.com/spf13/cobra"

	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/plain"
	"github.com/AC40/salvo/internal/remote"
	"github.com/AC40/salvo/internal/secrets"
	"github.com/AC40/salvo/internal/tailscale"
)

// tailscaleClient returns the API client when the user stored a key, else nil.
func tailscaleClient() *tailscale.Client {
	key, err := a.eng.Secrets.Get(tailscale.SecretKey)
	if err != nil || key == "" {
		return nil
	}
	return tailscale.New(key)
}

// tailscaleJoin adds a machine to the tailnet with a one-time key, so that
// nobody has to click. It reports whether it worked.
func tailscaleJoin(ctx context.Context, ts *tailscale.Client, name string, userT remote.Target) (bool, string) {
	key, err := ts.AuthKey(ctx, "salvo "+name)
	if err != nil {
		return false, err.Error()
	}
	// The key goes over standard input and through a file that only the
	// account can read. As an argument it would be in the list of processes
	// and in the log of sudo.
	script := `umask 077; f="$(mktemp)" && trap 'rm -f "$f"' EXIT && cat >"$f" && sudo tailscale up --auth-key="file:$f" --hostname="$(hostname)" --operator="$USER" --ssh`
	cmd := userT.Command(ctx, "bash -lc "+remote.Quote(script), remote.Opts{Stdin: strings.NewReader(key + "\n")})
	if out, err := cmd.CombinedOutput(); err != nil {
		return false, plain.Line(strings.TrimSpace(string(out)))
	}
	// Keep the machine in the tailnet for good. The machine is off most of
	// the time, and a key that ends while it is off would lock it out.
	_ = ts.DisableKeyExpiry(ctx, name)
	return true, ""
}

func cmdTailscale() *cobra.Command {
	var remove bool
	c := &cobra.Command{
		Use:   "tailscale",
		Short: "Let Salvo add machines to your tailnet without a click",
		Long: `Give Salvo a Tailscale API access token. With it, a new machine joins your
tailnet on its own, and Salvo turns off key expiry for it, so that it never
drops out. Without the token everything works too: you approve each new
machine once in the browser.

Make the token at https://login.tailscale.com/admin/settings/keys (API access
tokens). It ends after 90 days at most; Salvo tells you when it has ended.
The token goes into the keychain.`,
		Example: `  salvo tailscale
  echo "$TOKEN" | salvo tailscale
  salvo tailscale --remove`,
		Args: cobra.NoArgs,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			if remove {
				if err := a.eng.Secrets.Delete(tailscale.SecretKey); err != nil {
					return err
				}
				if a.json {
					a.out.Result(map[string]bool{"connected": false})
				} else {
					fmt.Println(" " + sOK.Render("✓") + " Salvo forgot the Tailscale token.")
				}
				return nil
			}
			key := ""
			if !isTTY(os.Stdin) {
				line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
				key = strings.TrimSpace(line)
			} else if !a.json {
				if ts := tailscaleClient(); ts != nil {
					if _, err := ts.Devices(ctx); err == nil {
						fmt.Println(" " + sOK.Render("✓") + " A Tailscale token is stored and works. Remove it with: " + sCode.Render("salvo tailscale --remove"))
						return nil
					}
				}
				fmt.Println(" Make an API access token here, then paste it:")
				fmt.Println("   " + sCode.Render(tailscale.KeysURL))
				fmt.Println()
				openLink(tailscale.KeysURL)
				if err := form(huh.NewGroup(huh.NewInput().Title("Tailscale API access token").Description("It starts with tskey-api-.").EchoMode(huh.EchoModePassword).Value(&key))); err != nil {
					return err
				}
				key = strings.TrimSpace(key)
			}
			if key == "" {
				if a.json {
					ts := tailscaleClient()
					ok := false
					if ts != nil {
						_, err := ts.Devices(ctx)
						ok = err == nil
					}
					a.out.Result(map[string]bool{"connected": ok})
					return nil
				}
				return config.Errf("Example: echo \"$TOKEN\" | salvo tailscale", "No token was given.")
			}
			if _, err := tailscale.New(key).Devices(ctx); err != nil {
				if errors.Is(err, tailscale.ErrUnauthorized) {
					return config.Errf("Make a new one: "+tailscale.KeysURL, "Tailscale did not accept this token.")
				}
				return err
			}
			if err := a.eng.Secrets.Set(tailscale.SecretKey, key); err != nil {
				return err
			}
			if a.json {
				a.out.Result(map[string]bool{"connected": true})
				return nil
			}
			fmt.Println(" " + sOK.Render("✓") + " New machines join your tailnet on their own from now on. The token is in " + a.eng.Secrets.Where() + ".")
			return nil
		}),
	}
	c.Flags().BoolVar(&remove, "remove", false, "forget the token")
	_ = secrets.ErrMissing
	return c
}
