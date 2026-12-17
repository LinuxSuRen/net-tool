package cmd

import (
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/LinuxSuRen/net-tool/internal/netconf"
)

var (
	routeVia     string
	routeIface   string
	routeMetric  int
	routePersist bool
	routeDry     bool
)

var routeListCmd = &cobra.Command{
	Use:     "list",
	Aliases: []string{"ls"},
	Short:   "List the IPv4 routing table",
	RunE: func(cmd *cobra.Command, args []string) error {
		routes, err := netconf.NewManager().Routes()
		if err != nil {
			return exitErr(cmd, err)
		}
		if outputJSON {
			printJSON(cmd.OutOrStdout(), routes)
			return nil
		}
		w := tabwriter.NewWriter(cmd.OutOrStdout(), 2, 4, 2, ' ', 0)
		fmt.Fprintln(w, "DESTINATION\tGATEWAY\tINTERFACE\tMETRIC\tSOURCE\tPERSIST")
		for _, route := range routes {
			persist := ""
			if route.Persist {
				persist = "yes"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\t%s\n",
				route.Destination, route.Gateway, route.Interface, route.Metric, route.Source, persist)
		}
		return w.Flush()
	},
}

var routeAddCmd = &cobra.Command{
	Use:   "add <destination>",
	Short: "Send traffic for a subnet through a given gateway",
	Long: "Send traffic for a subnet through a given gateway.\n\n" +
		"Destination is an IPv4 CIDR such as 192.168.122.0/24 (a bare address becomes a /32 host route);\n" +
		"--via is the gateway that must already be reachable on an interface. --iface and --metric are optional.\n\n" +
		"--persist stores the route in net-tool's route file; serve re-adds it at startup when it is missing.\n" +
		"Requires administrator privileges; --dry-run prints the exact system commands instead of running them.",
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		route := netconf.Route{
			Destination: args[0],
			Gateway:     routeVia,
			Interface:   routeIface,
			Metric:      routeMetric,
			Persist:     routePersist,
		}
		mgr := newManager(routeDry)
		if err := mgr.AddRoute(route); err != nil {
			return exitErr(cmd, err)
		}
		if routeDry {
			reportDry(mgr)
			return nil
		}
		normalized, err := netconf.NormalizeRoute(route)
		if err != nil {
			return exitErr(cmd, err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s via %s added\n", normalized.Destination, normalized.Gateway)
		return nil
	},
}

var routeDeleteCmd = &cobra.Command{
	Use:     "delete <destination>",
	Aliases: []string{"del", "remove", "rm"},
	Short:   "Remove a route by destination (and optionally gateway)",
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		route := netconf.Route{Destination: args[0], Gateway: routeVia, Persist: routePersist}
		mgr := newManager(routeDry)
		if err := mgr.DeleteRoute(route); err != nil {
			return exitErr(cmd, err)
		}
		if routeDry {
			reportDry(mgr)
			return nil
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s removed\n", args[0])
		return nil
	},
}

var routeApplyCmd = &cobra.Command{
	Use:   "apply",
	Args:  cobra.NoArgs,
	Short: "Re-add persisted routes that are missing from the routing table",
	Long: "Compare net-tool's persisted routes with the live IPv4 table and add\n" +
		"the missing entries. serve does this automatically at startup; this command\n" +
		"is useful when running net-tool as a one-shot boot job instead.",
	RunE: func(cmd *cobra.Command, args []string) error {
		restored, err := netconf.ApplyPersistedRoutes(netconf.NewManager())
		if restored > 0 {
			fmt.Fprintf(cmd.OutOrStdout(), "restored %d persisted route(s)\n", restored)
		}
		if err != nil {
			return exitErr(cmd, err)
		}
		return nil
	},
}

var routeCmd = &cobra.Command{
	Use:   "route",
	Short: "Inspect and manage IPv4 routes",
	Long: "Inspect and manage IPv4 routes.\n\n" +
		"Use route add to send traffic for one subnet through a specific gateway without changing the\n" +
		"default route. Without --persist the route is runtime only; with --persist net-tool saves it\n" +
		"and restores missing entries when serve starts.",
}

func init() {
	f := routeAddCmd.Flags()
	f.StringVar(&routeVia, "via", "", "gateway IPv4 address (required)")
	f.StringVar(&routeIface, "iface", "", "interface to pin the route to")
	f.IntVar(&routeMetric, "metric", 0, "route metric (0 keeps the platform default)")
	f.BoolVar(&routePersist, "persist", false, "store the route in net-tool's route file and restore it when serve starts")
	f.BoolVar(&routeDry, "dry-run", false, "print the system commands instead of running them")

	routeDeleteCmd.Flags().StringVar(&routeVia, "via", "", "gateway IPv4 address (optional)")
	routeDeleteCmd.Flags().BoolVar(&routePersist, "persist", false, "accepted for compatibility; deleting a route also removes its persisted entry")
	routeDeleteCmd.Flags().BoolVar(&routeDry, "dry-run", false, "print the system commands instead of running them")

	routeCmd.AddCommand(routeListCmd, routeAddCmd, routeDeleteCmd, routeApplyCmd)
	rootCmd.AddCommand(routeCmd)
}
