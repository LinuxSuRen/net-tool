package cmd

import (
	"fmt"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/LinuxSuRen/net-tool/internal/netconf"
)

var wifiListIface string

var wifiListCmd = &cobra.Command{
	Use:   "list",
	Short: "Scan for visible Wi-Fi networks",
	RunE: func(cmd *cobra.Command, args []string) error {
		nets, err := netconf.NewManager().ScanWifi(wifiListIface)
		if err != nil {
			return exitErr(cmd, err)
		}
		if outputJSON {
			printJSON(cmd.OutOrStdout(), nets)
			return nil
		}
		w := tabwriter.NewWriter(cmd.OutOrStdout(), 2, 4, 2, ' ', 0)
		fmt.Fprintln(w, "SSID\tSIGNAL\tSECURITY\tCHANNEL\tCURRENT")
		for _, net := range nets {
			current := ""
			if net.Current {
				current = "*"
			}
			fmt.Fprintf(w, "%s\t%d%%\t%s\t%s\t%s\n", net.SSID, net.Signal, net.Security, net.Channel, current)
		}
		if err := w.Flush(); err == nil && len(nets) == 0 {
			fmt.Fprintln(cmd.ErrOrStderr(), "no networks found; scanning may need administrator privileges on this system")
		}
		return nil
	},
}

var (
	wifiConnectIface    string
	wifiConnectPassword string
	wifiConnectAttempts int
	wifiConnectDry      bool
)

var wifiConnectCmd = &cobra.Command{
	Use:   "connect <ssid>",
	Short: "Join a Wi-Fi network",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		ssid := args[0]
		password := wifiConnectPassword
		if password == "" {
			raw, err := readPasswordPrompt(cmd)
			if err != nil {
				return exitErr(cmd, err)
			}
			password = raw
		}
		mgr := newManager(wifiConnectDry)
		opts := netconf.WifiConnectOptions{Password: password, Attempts: wifiConnectAttempts}
		if err := mgr.ConnectWifi(wifiConnectIface, ssid, opts); err != nil {
			return exitErr(cmd, err)
		}
		if wifiConnectDry {
			reportDry(mgr)
			return nil
		}
		fmt.Fprintf(cmd.OutOrStdout(), "connected to %s\n", ssid)
		return nil
	},
}

var (
	wifiDisconnectIface string
	wifiDisconnectDry   bool
)

var wifiDisconnectCmd = &cobra.Command{
	Use:   "disconnect",
	Short: "Disconnect from the current Wi-Fi network",
	RunE: func(cmd *cobra.Command, args []string) error {
		mgr := newManager(wifiDisconnectDry)
		if err := mgr.DisconnectWifi(wifiDisconnectIface); err != nil {
			return exitErr(cmd, err)
		}
		if wifiDisconnectDry {
			reportDry(mgr)
			return nil
		}
		fmt.Fprintln(cmd.OutOrStdout(), "disconnected from Wi-Fi")
		return nil
	},
}

var (
	wifiAPIface    string
	wifiAPPassword string
	wifiAPChannel  int
	wifiAPBand     string
	wifiAPGateway  string
	wifiAPName     string
	wifiAPDry      bool
)

func readPasswordPrompt(cmd *cobra.Command) (string, error) {
	fmt.Fprint(cmd.ErrOrStderr(), "password (input hidden, empty for open network): ")
	raw, err := term.ReadPassword(int(syscall.Stdin))
	fmt.Fprintln(cmd.ErrOrStderr())
	if err != nil {
		return "", fmt.Errorf("read password: %v", err)
	}
	return strings.TrimSpace(string(raw)), nil
}

var wifiAPStartCmd = &cobra.Command{
	Use:   "start <ssid>",
	Short: "Start a Wi-Fi hotspot (AP mode)",
	Long: `Start a Wi-Fi hotspot (AP mode) sharing this machine's connectivity.

Creates a NetworkManager connection (default name net-tool-ap) in AP mode
with WPA2 when a password is given, or an open network without one.
Clients get addresses from the built-in shared DHCP (default gateway
10.42.0.1 on Linux).`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		ssid := args[0]
		password := wifiAPPassword
		if password == "" && !cmd.Flags().Changed("password") {
			raw, err := readPasswordPrompt(cmd)
			if err != nil {
				return exitErr(cmd, err)
			}
			password = raw
		}
		opts := netconf.WifiAPOptions{
			Channel:  wifiAPChannel,
			Band:     wifiAPBand,
			Gateway:  wifiAPGateway,
			ConnName: wifiAPName,
		}
		mgr := newManager(wifiAPDry)
		if err := mgr.StartWifiAP(wifiAPIface, ssid, password, opts); err != nil {
			return exitErr(cmd, err)
		}
		if wifiAPDry {
			reportDry(mgr)
			return nil
		}
		fmt.Fprintf(cmd.OutOrStdout(), "hotspot %s started (stop with: net-tool wifi ap stop)\n", ssid)
		return nil
	},
}

var wifiAPStopCmd = &cobra.Command{
	Use:   "stop",
	Short: "Stop the Wi-Fi hotspot started via `wifi ap start`",
	RunE: func(cmd *cobra.Command, args []string) error {
		opts := netconf.WifiAPOptions{ConnName: wifiAPName}
		mgr := newManager(wifiAPDry)
		if err := mgr.StopWifiAP(opts); err != nil {
			return exitErr(cmd, err)
		}
		if wifiAPDry {
			reportDry(mgr)
			return nil
		}
		fmt.Fprintln(cmd.OutOrStdout(), "hotspot stopped")
		return nil
	},
}

var (
	wifiRadioDry bool
)

var wifiRadioCmd = &cobra.Command{
	Use:   "radio [on|off]",
	Short: "Show or switch the machine's Wi-Fi radio",
	Long: `Show the Wi-Fi radio state, or switch it on or off.

When the radio is switched off, scanning finds nothing and joining fails with
"no network found" even though the network is well in range. Run this first
when a Wi-Fi adapter looks dead.`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		mgr := newManager(wifiRadioDry)
		if len(args) == 0 {
			state, err := mgr.WifiRadio()
			if err != nil {
				return exitErr(cmd, err)
			}
			if outputJSON {
				printJSON(cmd.OutOrStdout(), state)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Wi-Fi radio: %s\n", radioLabel(state.Enabled))
			return nil
		}
		enabled, ok := parseRadioArg(args[0])
		if !ok {
			return exitErr(cmd, &netconf.Error{Code: netconf.CodeInvalidArgument,
				Err: fmt.Errorf("invalid radio state %q (use on or off)", args[0])})
		}
		if err := mgr.SetWifiRadio(enabled); err != nil {
			return exitErr(cmd, err)
		}
		if wifiRadioDry {
			reportDry(mgr)
			return nil
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Wi-Fi radio turned %s\n", radioLabel(enabled))
		return nil
	},
}

func radioLabel(enabled bool) string {
	if enabled {
		return "on"
	}
	return "off"
}

// parseRadioArg accepts the words users actually type for a switch.
func parseRadioArg(arg string) (enabled, ok bool) {
	switch strings.ToLower(strings.TrimSpace(arg)) {
	case "on", "up", "enable", "enabled", "1", "true":
		return true, true
	case "off", "down", "disable", "disabled", "0", "false":
		return false, true
	}
	return false, false
}

var wifiAPCmd = &cobra.Command{
	Use:   "ap",
	Short: "Start and stop a Wi-Fi hotspot (AP mode)",
}

var wifiCmd = &cobra.Command{
	Use:   "wifi",
	Short: "Scan and join Wi-Fi networks, or start a hotspot",
}

func init() {
	wifiCmd.AddCommand(wifiListCmd)
	wifiListCmd.Flags().StringVar(&wifiListIface, "iface", "", "wireless interface to scan (defaults to the platform's Wi-Fi interface)")
	f := wifiConnectCmd.Flags()
	f.StringVar(&wifiConnectIface, "iface", "", "interface to use (defaults to the platform's Wi-Fi interface)")
	f.StringVar(&wifiConnectPassword, "password", "", "pre-shared key (prompted when omitted)")
	f.IntVar(&wifiConnectAttempts, "attempts", netconf.DefaultWifiAttempts, "association attempts on failure (1-5)")
	f.BoolVar(&wifiConnectDry, "dry-run", false, "print the system commands instead of running them")
	wifiCmd.AddCommand(wifiConnectCmd)

	df := wifiDisconnectCmd.Flags()
	df.StringVar(&wifiDisconnectIface, "iface", "", "interface to disconnect (defaults to the connected Wi-Fi interface)")
	df.BoolVar(&wifiDisconnectDry, "dry-run", false, "print the system commands instead of running them")
	wifiCmd.AddCommand(wifiDisconnectCmd)

	rf := wifiRadioCmd.Flags()
	rf.BoolVar(&wifiRadioDry, "dry-run", false, "print the system commands instead of running them")
	wifiCmd.AddCommand(wifiRadioCmd)

	sf := wifiAPStartCmd.Flags()
	sf.StringVar(&wifiAPIface, "iface", "", "interface to use (defaults to the platform's Wi-Fi interface)")
	sf.StringVar(&wifiAPPassword, "password", "", "WPA2 pre-shared key, 8..63 chars (prompted when omitted; pass an empty value for an open network)")
	sf.IntVar(&wifiAPChannel, "channel", 0, "channel (0 = auto)")
	sf.StringVar(&wifiAPBand, "band", "bg", "frequency band: bg (2.4 GHz) or a (5 GHz)")
	sf.StringVar(&wifiAPGateway, "gateway", "", "hotspot gateway IPv4 (default 10.42.0.1 on Linux)")
	sf.StringVar(&wifiAPName, "name", "", "connection profile name (default net-tool-ap)")
	sf.BoolVar(&wifiAPDry, "dry-run", false, "print the system commands instead of running them")
	wifiAPCmd.AddCommand(wifiAPStartCmd)

	tf := wifiAPStopCmd.Flags()
	tf.StringVar(&wifiAPName, "name", "", "connection profile name (default net-tool-ap)")
	tf.BoolVar(&wifiAPDry, "dry-run", false, "print the system commands instead of running them")
	wifiAPCmd.AddCommand(wifiAPStopCmd)
	wifiCmd.AddCommand(wifiAPCmd)

	sp := wifiSavedPasswordCmd.Flags()
	sp.StringVar(&wifiSavedIface, "iface", "", "Wi-Fi interface to use (platform default when empty)")
	sp.BoolVar(&wifiSavedDry, "dry-run", false, "accepted for consistency; reading saved passwords never changes the system")
	wifiCmd.AddCommand(wifiSavedPasswordCmd)

	cp := wifiCandidatesCmd.Flags()
	cp.BoolVar(&wifiCandidatesBuiltin, "builtin", true, "include the built-in common password list")
	cp.StringVar(&wifiCandidatesWordlist, "wordlist", "", "local file with one candidate per line (or first CSV column)")
	cp.IntVar(&wifiCandidatesMax, "max", netconf.DefaultCandidateLimit, "maximum number of candidates")
	wifiCmd.AddCommand(wifiCandidatesCmd)

	rp := wifiRecoverCmd.Flags()
	rp.StringVar(&wifiRecoverIface, "iface", "", "Wi-Fi interface to use (platform default when empty)")
	rp.BoolVar(&wifiRecoverBuiltin, "builtin", true, "include the built-in common password list")
	rp.StringVar(&wifiRecoverWordlist, "wordlist", "", "local file with one candidate per line (or first CSV column)")
	rp.IntVar(&wifiRecoverMax, "max", netconf.DefaultCandidateLimit, "maximum number of candidates")
	rp.IntVar(&wifiRecoverAttemptMS, "attempt-ms", int(netconf.DefaultAuditAttemptTime/time.Millisecond), "association timeout per candidate")
	rp.IntVar(&wifiRecoverDelayMS, "delay-ms", int(netconf.DefaultAuditDelay/time.Millisecond), "pause between candidates")
	rp.BoolVar(&wifiRecoverAuthorized, "i-am-authorized", false, "confirm this is your own network or you have permission")
	wifiCmd.AddCommand(wifiRecoverCmd)

	rootCmd.AddCommand(wifiCmd)
}
