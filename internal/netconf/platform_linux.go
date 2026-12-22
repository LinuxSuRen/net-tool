//go:build linux

package netconf

import (
	"net"
	"os/exec"
	"strings"
	"time"
)

// linuxManager implements Manager through NetworkManager's nmcli when
// present; without NetworkManager it degrades to a read-only view built
// from iproute2 and resolv.conf, and mutating operations report
// unsupported. Wi-Fi scanning is still available through a running
// wpa_supplicant (wpa_cli), which is what netplan/networkd images use.
// The desktop proxy goes through gsettings (GNOME).
type linuxManager struct {
	query  Runner
	mutate Runner
	hasNM  bool
	wpa    *wpaScanner
}

// NewManager returns the Linux backend, detecting NetworkManager.
func NewManager() Manager {
	return newLinuxManager(ExecRunner{})
}

// NewDryManager returns the Linux backend recording mutations instead of
// running them.
func NewDryManager() Manager {
	return newLinuxManager(&DryRunner{})
}

// newLinuxManager picks the Wi-Fi scanning backend: NetworkManager when it is
// installed, otherwise wpa_supplicant's control interface (when the machine
// has a wireless adapter at all).
func newLinuxManager(mutate Runner) *linuxManager {
	m := &linuxManager{query: ExecRunner{}, mutate: mutate}
	_, err := exec.LookPath("nmcli")
	if err == nil {
		m.hasNM = true
	} else if len(wifiInterfaceNames()) > 0 {
		m.wpa = newWpaScanner()
	}
	return m
}

// DryCommands returns the recorded mutations (used by the CLI dry run).
func (m *linuxManager) DryCommands() []string {
	if d, ok := m.mutate.(*DryRunner); ok {
		return d.Commands
	}
	return nil
}

func (m *linuxManager) Capabilities() Capabilities {
	return Capabilities{
		SetIP:               m.hasNM,
		SetDNS:              m.hasNM,
		WifiScan:            m.hasNM || (m.wpa != nil && m.wpa.available()),
		WifiInterfaceSelect: m.hasNM,
		WifiRadio:           m.hasNM,
		WifiJoin:            m.hasNM,
		WifiAP:              m.hasNM,
		Proxy:               hasGsettings(),
		Hosts:               true,
		Routes:              true,
		RoutePersist:        true,
	}
}

// Routes lists the IPv4 routing table through iproute2's JSON output.
func (m *linuxManager) Routes() ([]Route, error) {
	out, err := m.query.Run("ip", "-j", "-4", "route", "show")
	if err != nil {
		return nil, err
	}
	return markPersistedRoutes(parseIPRoutes(out)), nil
}

// AddRoute adds a runtime route with `ip route add`. With Persist it also
// writes the route to net-tool's own store, which serve replays on startup;
// no NetworkManager profile is guessed or rewritten.
func (m *linuxManager) AddRoute(route Route) error {
	route, err := NormalizeRoute(route)
	if err != nil {
		return err
	}
	args := []string{"route", "add", route.Destination, "via", route.Gateway}
	if route.Interface != "" {
		args = append(args, "dev", route.Interface)
	}
	if route.Metric > 0 {
		args = append(args, "metric", itoa(route.Metric))
	}
	if _, err := m.mutate.Run("ip", args...); err != nil {
		return err
	}
	if !route.Persist {
		return nil
	}
	if isDryRunner(m.mutate) {
		return nil
	}
	if err := addPersistedRoute(route); err != nil {
		// Best effort: do not leave a route that the user asked to persist
		// half-applied when the store cannot be written.
		rollback := []string{"route", "del", route.Destination, "via", route.Gateway}
		if route.Interface != "" {
			rollback = append(rollback, "dev", route.Interface)
		}
		_, _ = m.mutate.Run("ip", rollback...)
		return err
	}
	return nil
}

// DeleteRoute removes a runtime route; the gateway is optional and only
// narrows down a duplicate destination.
func (m *linuxManager) DeleteRoute(route Route) error {
	dest, err := normalizeDestination(strings.TrimSpace(route.Destination))
	if err != nil {
		return err
	}
	// Deleting a route always drops its net-tool saved entry too; otherwise it
	// would reappear on the next serve start. A dry run only records the
	// runtime command.
	if !isDryRunner(m.mutate) {
		if err := removePersistedRoute(route); err != nil {
			return err
		}
	}
	args := []string{"route", "del", dest}
	if gw := strings.TrimSpace(route.Gateway); gw != "" {
		ip := net.ParseIP(gw)
		if ip == nil || ip.To4() == nil {
			return newError(CodeInvalidArgument, "gateway %q is not an IPv4 address", gw)
		}
		args = append(args, "via", ip.String())
	}
	_, err = m.mutate.Run("ip", args...)
	return err
}

func hasGsettings() bool {
	_, err := exec.LookPath("gsettings")
	return err == nil
}

func (m *linuxManager) Interfaces() ([]Interface, error) {
	if m.hasNM {
		return m.interfacesNM()
	}
	return m.interfacesFallback()
}

func (m *linuxManager) interfacesNM() ([]Interface, error) {
	out, err := m.query.Run("nmcli", "-t", "-e", "no",
		"-f", "GENERAL.DEVICE,GENERAL.TYPE,GENERAL.HWADDR,GENERAL.MTU,GENERAL.STATE,GENERAL.CONNECTION,IP4.ADDRESS,IP4.GATEWAY,IP4.DNS",
		"device", "show")
	if err != nil {
		return nil, err
	}
	devices := parseNMDeviceShow(out)

	dhcpByDevice := m.activeConnectionMethods()

	// Each wireless device can be associated with a different network, so
	// resolve the SSID per device instead of sharing one machine-wide value.
	ssidByDevice := map[string]string{}
	for _, dev := range devices {
		if linuxClassify(dev.Type) != "wifi" || dev.Connection == "" {
			continue
		}
		if ssid := m.connectionSSID(dev.Connection); ssid != "" {
			ssidByDevice[dev.Device] = ssid
		}
	}

	result := make([]Interface, 0, len(devices))
	for _, dev := range devices {
		iface := Interface{
			Name: dev.Device, Label: dev.Device,
			Type:         linuxClassify(dev.Type),
			HardwareAddr: strings.ToLower(dev.HWAddr),
			MTU:          dev.MTU,
			DHCP:         dhcpByDevice[dev.Device],
			Gateway:      dev.Gateway,
			DNS:          dev.DNS,
		}
		iface.Up = strings.Contains(dev.State, "connected") || strings.Contains(dev.State, "connecting")
		for _, addr := range dev.IP4s {
			ip, prefix, ok := splitCIDR(addr)
			if !ok {
				continue
			}
			info := IPInfo{Address: ip, Family: "ipv4", Dynamic: iface.DHCP}
			if mask, ok := prefixLenToMask(prefix); ok {
				info.Netmask = mask
			}
			iface.IPs = append(iface.IPs, info)
		}
		if iface.Type == "wifi" {
			iface.SSID = ssidByDevice[dev.Device]
		}
		result = append(result, iface)
	}
	return result, nil
}

// activeConnectionMethods maps device -> "is the connection DHCP?" by asking
// every active profile for its ipv4.method. `nmcli connection show` rejects
// the ipv4.method field in a combined query (it only accepts connection
// properties for one named connection), and the failure used to be swallowed,
// which made every interface look static. Each active profile therefore gets
// its own cheap lookup.
func (m *linuxManager) activeConnectionMethods() map[string]bool {
	dhcp := map[string]bool{}
	out, err := m.query.Run("nmcli", "-t", "-e", "no",
		"-f", "NAME,DEVICE", "connection", "show", "--active")
	if err != nil {
		return dhcp
	}
	for _, raw := range strings.Split(out, "\n") {
		fields := splitTerse(strings.TrimRight(raw, "\r"))
		if len(fields) < 2 || fields[1] == "" {
			continue
		}
		name, device := fields[0], fields[1]
		method, err := m.query.Run("nmcli", "-t", "-f", "ipv4.method",
			"connection", "show", name)
		if err != nil {
			continue
		}
		dhcp[device] = parseNMMethod(method) == "auto"
	}
	return dhcp
}

// connectionSSID returns the SSID of one NetworkManager connection profile.
// nmcli escapes separators inside values, so SSIDs containing ':' survive.
func (m *linuxManager) connectionSSID(connection string) string {
	out, err := m.query.Run("nmcli", "-t", "-f", "802-11-wireless.ssid", "connection", "show", connection)
	if err != nil {
		return ""
	}
	for _, raw := range strings.Split(out, "\n") {
		fields := splitTerse(strings.TrimRight(raw, "\r"))
		if len(fields) >= 2 && fields[0] == "802-11-wireless.ssid" {
			return fields[1]
		}
	}
	return ""
}

func (m *linuxManager) interfacesFallback() ([]Interface, error) {
	out, err := m.query.Run("ip", "-j", "addr")
	if err != nil {
		return nil, newError(CodeUnsupported, "NetworkManager not found and `ip -j addr` failed: %v", err)
	}
	ifaces, err := parseIPAddr(out)
	if err != nil {
		return nil, err
	}
	gateways := map[string]string{}
	if out, err := m.query.Run("ip", "-j", "route", "show", "default"); err == nil {
		gateways = parseIPRoute(out)
	}
	dns := readResolvConfDNS(m)
	for i := range ifaces {
		ifaces[i].Gateway = gateways[ifaces[i].Name]
		ifaces[i].DNS = dns
		if ifaces[i].Type == "wifi" && m.wpa != nil {
			ifaces[i].SSID = m.wpa.ssid(ifaces[i].Name)
		}
	}
	return ifaces, nil
}

func readResolvConfDNS(m *linuxManager) []string {
	out, err := m.query.Run("cat", "/etc/resolv.conf")
	if err != nil {
		return nil
	}
	return parseResolvConf(out)
}

// connectionOf maps a device to its NetworkManager connection name.
func (m *linuxManager) connectionOf(device string) (string, error) {
	out, err := m.query.Run("nmcli", "-t", "-e", "no",
		"-f", "GENERAL.DEVICE,GENERAL.CONNECTION", "device", "show", device)
	if err != nil {
		return "", err
	}
	for _, raw := range strings.Split(out, "\n") {
		fields := splitTerse(strings.TrimSpace(raw))
		if len(fields) >= 2 && fields[0] == "GENERAL.CONNECTION" && fields[1] != "" && fields[1] != "--" {
			return fields[1], nil
		}
	}
	return "", newError(CodeUnsupported, "device %s has no NetworkManager connection", device)
}

func (m *linuxManager) requireDevice(name string) error {
	ifaces, err := m.Interfaces()
	if err != nil {
		return err
	}
	for _, iface := range ifaces {
		if iface.Name == name {
			return nil
		}
	}
	return ifaceNotFound(name)
}

func (m *linuxManager) SetIP(name string, cfg IPConfig) error {
	if !m.hasNM {
		return newError(CodeUnsupported, "NetworkManager (nmcli) not found; cannot change IP on this system")
	}
	if err := m.requireDevice(name); err != nil {
		return err
	}
	connection, err := m.connectionOf(name)
	if err != nil {
		return err
	}
	args := []string{"connection", "modify", connection}
	if cfg.DHCP {
		args = append(args, "ipv4.method", "auto", "ipv4.addresses", "", "ipv4.gateway", "")
		return errNil(m.mutate.Run("nmcli", args...))
	}
	ip := net.ParseIP(cfg.IP)
	if ip == nil || ip.To4() == nil {
		return newError(CodeInvalidArgument, "%q is not an IPv4 address", cfg.IP)
	}
	prefix, ok := maskToPrefixLen(cfg.Netmask)
	if !ok {
		return newError(CodeInvalidArgument, "%q is not a valid netmask", cfg.Netmask)
	}
	args = append(args, "ipv4.method", "manual", "ipv4.addresses", ipWithPrefix(cfg.IP, prefix))
	if cfg.Gateway != "" {
		if gw := net.ParseIP(cfg.Gateway); gw == nil || gw.To4() == nil {
			return newError(CodeInvalidArgument, "%q is not an IPv4 address", cfg.Gateway)
		}
		args = append(args, "ipv4.gateway", cfg.Gateway)
	} else {
		args = append(args, "ipv4.gateway", "")
	}
	if err := errNil(m.mutate.Run("nmcli", args...)); err != nil {
		return err
	}
	return errNil(m.mutate.Run("nmcli", "connection", "up", connection))
}

func (m *linuxManager) SetDNS(name string, cfg DNSConfig) error {
	if !m.hasNM {
		return newError(CodeUnsupported, "NetworkManager (nmcli) not found; cannot change DNS on this system")
	}
	if err := m.requireDevice(name); err != nil {
		return err
	}
	connection, err := m.connectionOf(name)
	if err != nil {
		return err
	}
	args := []string{"connection", "modify", connection}
	if cfg.Auto {
		args = append(args, "ipv4.ignore-auto-dns", "no", "ipv4.dns", "")
	} else {
		if len(cfg.Servers) == 0 {
			return newError(CodeInvalidArgument, "dns servers list is empty (use auto to clear)")
		}
		for _, s := range cfg.Servers {
			if net.ParseIP(s) == nil {
				return newError(CodeInvalidArgument, "%q is not an IP address", s)
			}
		}
		args = append(args, "ipv4.ignore-auto-dns", "yes", "ipv4.dns", strings.Join(cfg.Servers, ","))
	}
	if err := errNil(m.mutate.Run("nmcli", args...)); err != nil {
		return err
	}
	return errNil(m.mutate.Run("nmcli", "connection", "up", connection))
}

func (m *linuxManager) ScanWifi(iface string) ([]WifiNetwork, error) {
	if !m.hasNM {
		if m.wpa != nil {
			return m.scanWifiWPA()
		}
		return nil, newError(CodeUnsupported,
			"neither NetworkManager (nmcli) nor a wpa_supplicant-managed Wi-Fi adapter was found; Wi-Fi scanning is unavailable")
	}
	if err := m.requireWifiRadio(); err != nil {
		return nil, err
	}
	// Keep nmcli's value escaping: a BSSID contains colons, and with escaping
	// off those colons split the row into extra fields, shifting signal,
	// security and channel onto BSSID fragments.
	args := func(activeField string) []string {
		list := []string{"-t", "-f", "SSID,BSSID,CHAN,SIGNAL,SECURITY," + activeField,
			"device", "wifi", "list"}
		if iface != "" {
			list = append(list, "ifname", iface)
		}
		return list
	}
	// ACTIVE replaced IN-USE in newer nmcli; try the modern field first.
	out, err := m.query.Run("nmcli", args("ACTIVE")...)
	if err != nil {
		out, err = m.query.Run("nmcli", args("IN-USE")...)
		if err != nil {
			return nil, err
		}
	}
	return parseNMWifiList(out, true), nil
}

// WifiRadio reports whether the Wi-Fi radio is switched on. NetworkManager
// keeps this switch per machine and remembers it across reboots, so a radio
// left off in an earlier session makes every Wi-Fi operation look broken.
func (m *linuxManager) WifiRadio() (WifiRadioState, error) {
	if !m.hasNM {
		return WifiRadioState{}, newError(CodeUnsupported, "NetworkManager (nmcli) not found; the Wi-Fi radio cannot be read")
	}
	out, err := m.query.Run("nmcli", "-t", "-f", "WIFI", "radio")
	if err != nil {
		return WifiRadioState{}, err
	}
	return WifiRadioState{Enabled: parseNMRadio(out)}, nil
}

// SetWifiRadio switches the Wi-Fi radio on or off.
func (m *linuxManager) SetWifiRadio(enabled bool) error {
	if !m.hasNM {
		return newError(CodeUnsupported, "NetworkManager (nmcli) not found; the Wi-Fi radio cannot be changed")
	}
	state := "off"
	if enabled {
		state = "on"
	}
	return errNil(m.mutate.Run("nmcli", "radio", "wifi", state))
}

// requireWifiRadio turns "the radio is off" into an actionable error instead
// of letting every later nmcli call report a missing network. Unknown state
// (an old nmcli, a query failure) is not fatal: nmcli still gets its say.
func (m *linuxManager) requireWifiRadio() error {
	state, err := m.WifiRadio()
	if err != nil {
		return nil
	}
	if !state.Enabled {
		return newError(CodeRadioDisabled,
			"Wi-Fi radio is switched off, so no network can be found; turn it on with: net-tool wifi radio on")
	}
	return nil
}

func (m *linuxManager) ConnectWifi(iface, ssid string, opts WifiConnectOptions) error {
	if !m.hasNM {
		return newError(CodeUnsupported, "NetworkManager (nmcli) not found; joining Wi-Fi is unavailable")
	}
	if !validSSID(ssid) {
		return newError(CodeInvalidArgument, "invalid SSID %q", ssid)
	}
	if err := m.requireWifiRadio(); err != nil {
		return err
	}
	args := []string{"device", "wifi", "connect", ssid}
	if opts.Password != "" {
		args = append(args, "password", opts.Password)
	}
	if iface != "" {
		args = append(args, "ifname", iface)
	}
	if _, dry := m.mutate.(*DryRunner); dry {
		opts.Attempts = 1
	}
	return retryWifi(NormalizeWifiAttempts(opts.Attempts), time.Second, func(int) error {
		_, err := m.mutate.Run("nmcli", args...)
		return err
	})
}

func (m *linuxManager) DisconnectWifi(iface string) error {
	if !m.hasNM {
		return newError(CodeUnsupported, "NetworkManager (nmcli) not found; disconnecting Wi-Fi is unavailable")
	}
	if iface == "" {
		out, err := m.query.Run("nmcli", "-t", "-e", "no",
			"-f", "GENERAL.DEVICE,GENERAL.TYPE,GENERAL.STATE", "device", "show")
		if err != nil {
			return err
		}
		for _, dev := range parseNMDeviceShow(out) {
			if linuxClassify(dev.Type) == "wifi" && strings.Contains(dev.State, "connected") {
				iface = dev.Device
				break
			}
		}
	}
	if iface == "" {
		return newError(CodeNotFound, "no connected Wi-Fi device found")
	}
	return errNil(m.mutate.Run("nmcli", "device", "disconnect", iface))
}

// apConnectionName is the NetworkManager connection net-tool owns for hotspots.
func apConnectionName(opts WifiAPOptions) string {
	if opts.ConnName != "" {
		return opts.ConnName
	}
	return "net-tool-ap"
}

// defaultWifiDevice picks the first wifi interface for hotspot bring-up.
func (m *linuxManager) defaultWifiDevice() (string, error) {
	ifaces, err := m.Interfaces()
	if err != nil {
		return "", err
	}
	for _, iface := range ifaces {
		if iface.Type == "wifi" {
			return iface.Name, nil
		}
	}
	return "", newError(CodeNotFound, "no Wi-Fi interface found; plug in an adapter and check `net-tool list`")
}

func (m *linuxManager) StartWifiAP(iface, ssid, password string, opts WifiAPOptions) error {
	if !m.hasNM {
		return newError(CodeUnsupported, "NetworkManager (nmcli) not found; starting a hotspot is unavailable")
	}
	if err := validateWifiAPArgs(ssid, password, opts); err != nil {
		return err
	}
	if iface == "" {
		var err error
		if iface, err = m.defaultWifiDevice(); err != nil {
			return err
		}
	} else if err := m.requireDevice(iface); err != nil {
		return err
	}
	conn := apConnectionName(opts)
	// Replace a leftover hotspot profile of the same name so consecutive
	// starts converge instead of failing on the existing connection.
	if m.connectionExists(conn) {
		if _, err := m.mutate.Run("nmcli", "connection", "delete", conn); err != nil {
			return err
		}
	}
	args := []string{"connection", "add", "type", "wifi", "ifname", iface,
		"con-name", conn, "ssid", ssid,
		"802-11-wireless.mode", "ap",
		"802-11-wireless.band", "bg"}
	if opts.Band == "a" {
		args[len(args)-1] = "a"
	}
	if opts.Channel != 0 {
		args = append(args, "802-11-wireless.channel", itoa(opts.Channel))
	}
	if password != "" {
		args = append(args,
			"802-11-wireless-security.key-mgmt", "wpa-psk",
			"wifi-sec.psk", password)
	}
	args = append(args, "ipv4.method", "shared")
	if opts.Gateway != "" {
		args = append(args, "ipv4.addresses", opts.Gateway+"/24")
	}
	if _, err := m.mutate.Run("nmcli", args...); err != nil {
		return err
	}
	return errNil(m.mutate.Run("nmcli", "connection", "up", conn))
}

// connectionExists reports whether NetworkManager knows a connection name.
func (m *linuxManager) connectionExists(conn string) bool {
	out, err := m.query.Run("nmcli", "-t", "-f", "NAME", "connection", "show")
	if err != nil {
		return false
	}
	for _, name := range strings.Split(out, "\n") {
		if strings.TrimSpace(name) == conn {
			return true
		}
	}
	return false
}

func (m *linuxManager) StopWifiAP(opts WifiAPOptions) error {
	if !m.hasNM {
		return newError(CodeUnsupported, "NetworkManager (nmcli) not found; stopping a hotspot is unavailable")
	}
	conn := apConnectionName(opts)
	if !m.connectionExists(conn) {
		return newError(CodeNotFound, "no hotspot connection %q (was it started with net-tool?)", conn)
	}
	if _, err := m.mutate.Run("nmcli", "connection", "down", conn); err != nil {
		return err
	}
	return errNil(m.mutate.Run("nmcli", "connection", "delete", conn))
}

const gsettingsProxyBase = "org.gnome.system.proxy"

func (m *linuxManager) Proxy(iface string) (ProxyConfig, error) {
	_ = iface // GNOME proxy is session-global
	if !hasGsettings() {
		return ProxyConfig{}, newError(CodeUnsupported, "gsettings not found; no desktop proxy to read")
	}
	cfg := ProxyConfig{Mode: "none"}
	modeRaw, err := m.query.Run("gsettings", "get", gsettingsProxyBase, "mode")
	if err != nil {
		return ProxyConfig{}, err
	}
	if gvariantUnquote(modeRaw) != "manual" {
		return cfg, nil
	}
	cfg.Mode = "manual"
	if host, err := m.query.Run("gsettings", "get", gsettingsProxyBase+".http", "host"); err == nil {
		cfg.HTTPHost = gvariantUnquote(host)
	}
	if port, err := m.query.Run("gsettings", "get", gsettingsProxyBase+".http", "port"); err == nil {
		cfg.HTTPPort = gvariantToInt(port)
	}
	if host, err := m.query.Run("gsettings", "get", gsettingsProxyBase+".https", "host"); err == nil {
		cfg.HTTPSHost = gvariantUnquote(host)
	}
	if port, err := m.query.Run("gsettings", "get", gsettingsProxyBase+".https", "port"); err == nil {
		cfg.HTTPSPort = gvariantToInt(port)
	}
	if raw, err := m.query.Run("gsettings", "get", gsettingsProxyBase, "ignore-hosts"); err == nil {
		cfg.Bypass = gvariantArray(raw)
	}
	return cfg, nil
}

func gvariantToInt(v string) int {
	n := 0
	for _, r := range v {
		if r >= '0' && r <= '9' {
			n = n*10 + int(r-'0')
		}
	}
	return n
}

func (m *linuxManager) SetProxy(iface string, cfg ProxyConfig) error {
	_ = iface
	if !hasGsettings() {
		return newError(CodeUnsupported, "gsettings not found; cannot set a desktop proxy")
	}
	if cfg.Mode != "none" && cfg.Mode != "manual" {
		return newError(CodeInvalidArgument, "unknown proxy mode %q", cfg.Mode)
	}
	if cfg.Mode == "none" {
		return errNil(m.mutate.Run("gsettings", "set", gsettingsProxyBase, "mode", "'none'"))
	}
	if cfg.HTTPHost == "" || cfg.HTTPPort <= 0 {
		return newError(CodeInvalidArgument, "manual proxy needs http_host and http_port")
	}
	if !validProxyHost(cfg.HTTPHost) || (cfg.HTTPSHost != "" && !validProxyHost(cfg.HTTPSHost)) {
		return newError(CodeInvalidArgument, "proxy host is not an IP or hostname")
	}
	httpsHost, httpsPort := cfg.HTTPSHost, cfg.HTTPSPort
	if httpsHost == "" || httpsPort <= 0 {
		httpsHost, httpsPort = cfg.HTTPHost, cfg.HTTPPort
	}
	steps := [][]string{
		{"gsettings", "set", gsettingsProxyBase + ".http", "host", "'" + cfg.HTTPHost + "'"},
		{"gsettings", "set", gsettingsProxyBase + ".http", "port", itoa(cfg.HTTPPort)},
		{"gsettings", "set", gsettingsProxyBase + ".https", "host", "'" + httpsHost + "'"},
		{"gsettings", "set", gsettingsProxyBase + ".https", "port", itoa(httpsPort)},
		{"gsettings", "set", gsettingsProxyBase, "ignore-hosts", gvariantArrayString(cfg.Bypass)},
		{"gsettings", "set", gsettingsProxyBase, "mode", "'manual'"},
	}
	for _, step := range steps {
		if err := errNil(m.mutate.Run(step[0], step[1:]...)); err != nil {
			return err
		}
	}
	return nil
}

// HostsPath returns the Linux hosts file location.
func HostsPath() string { return "/etc/hosts" }
