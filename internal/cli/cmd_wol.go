package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/engine"
	"github.com/AC40/salvo/internal/remote"
)

// cmdWOL sends a Wake-on-LAN packet. It is the usual start command of a
// server of the user's own that sits on a home or office network.
func cmdWOL() *cobra.Command {
	var via string
	c := &cobra.Command{
		Use:   "wol <hardware address>",
		Short: "Wake a computer on a local network (Wake-on-LAN)",
		Long: `Send a Wake-on-LAN packet to a computer that is off.

The packet only travels inside one local network. Without --via it goes out
from this computer, so this computer must be on the same network. With --via
it goes out from another computer that you reach over SSH, for example a
small server at home that is always on.

Use it as the start command of a server of your own:
  salvo set lab up='salvo wol 00:00:5e:00:53:01 --via pi'`,
		Example: `  salvo wol 00:00:5e:00:53:01
  salvo wol 00:00:5e:00:53:01 --via pi`,
		Args: cobra.ExactArgs(1),
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			hw, err := engine.ParseMAC(args[0])
			if err != nil {
				return err
			}
			from := "this computer"
			if via != "" {
				if strings.ContainsAny(via, " \t'\"`;$") || strings.HasPrefix(via, "-") {
					return config.Errf("Give a host of your SSH config.", "%q is not an SSH host.", via)
				}
				t := remote.Target{Host: via, Config: true}
				if _, err := t.Output(ctx, "sh -s", remote.Opts{Stdin: strings.NewReader(engine.WakeOnLANScript(hw))}); err != nil {
					return config.Errf("Check that `ssh "+via+"` works.", "The packet did not go out from %s: %v", via, err)
				}
				from = via
			} else if err := engine.WakeOnLAN(hw); err != nil {
				return err
			}
			if a.json {
				a.out.Result(map[string]string{"mac": hw.String(), "from": from})
				return nil
			}
			a.out.Close()
			fmt.Println(" " + sOK.Render("✓") + " Sent the wake-up to " + hw.String() + " from " + from + ". A computer needs a minute or two before it answers.")
			return nil
		}),
	}
	c.Flags().StringVar(&via, "via", "", "send the packet from this SSH host, on the sleeping computer's network")
	return c
}
