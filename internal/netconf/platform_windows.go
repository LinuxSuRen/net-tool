//go:build windows

package netconf

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// windowsManager implements Manager on top of PowerShell (Get-Net* read),
// netsh (writes, WLAN) and the WinINET per-user proxy registry keys. netsh
// subcommand keywords are English regardless of UI locale; only output is
// localized, which is why reads go through PowerShell JSON.
type windowsManager struct {
	query       Runner
	mutate      Runner
	joinTimeout time.Duration
	joinPoll    time.Duration
	retryDelay  time.Duration
	scanTries   int
	scanDelay   time.Duration
	scanTrigger func() error
	// tempDir is injectable so password-audit tests can use t.TempDir().
	tempDir func() (string, error)
}

// netsh wlan connect returns as soon as the request is accepted; association
// happens asynchronously, so a successful exit code alone is not proof that
// the SSID was joined.
const (
	defaultJoinTimeout = 15 * time.Second
	defaultJoinPoll    = 500 * time.Millisecond
	defaultRetryDelay  = time.Second
	defaultScanTries   = 3
	defaultScanDelay   = 700 * time.Millisecond
)

// NewManager returns the Windows backend.
func NewManager() Manager {
	return &windowsManager{query: ExecRunner{}, mutate: ExecRunner{},
		joinTimeout: defaultJoinTimeout, joinPoll: defaultJoinPoll, retryDelay: defaultRetryDelay,
		scanTries: defaultScanTries, scanDelay: defaultScanDelay, scanTrigger: triggerWlanScan}
}

// NewDryManager returns the Windows backend recording mutations instead of
// running them.
func NewDryManager() Manager {
	return &windowsManager{query: ExecRunner{}, mutate: &DryRunner{},
		joinTimeout: defaultJoinTimeout, joinPoll: defaultJoinPoll, retryDelay: defaultRetryDelay,
		scanTries: defaultScanTries, scanDelay: defaultScanDelay, scanTrigger: triggerWlanScan}
}

// DryCommands returns the recorded mutations (used by the CLI dry run).
func (m *windowsManager) DryCommands() []string {
	if d, ok := m.mutate.(*DryRunner); ok {
		return d.Commands
	}
	return nil
}

func (m *windowsManager) Capabilities() Capabilities {
	return Capabilities{SetIP: true, SetDNS: true, WifiScan: true,
		WifiInterfaceSelect: true, WifiJoin: true, Proxy: true, Hosts: true,
		Routes: true, RoutePersist: true}
}

// psRoutesScript lists the IPv4 routing table as compact JSON; the parser
// maps Windows' 0.0.0.0/0 and 0.0.0.0 next hop to the neutral Route shape.
const psRoutesScript = `$ErrorActionPreference='SilentlyContinue'; ` +
	`Get-NetRoute -AddressFamily IPv4 | ` +
	`Select-Object DestinationPrefix,NextHop,InterfaceAlias,RouteMetric,Protocol,Store | ` +
	`ConvertTo-Json -Compress`

// Routes lists the IPv4 routing table via Get-NetRoute.
func (m *windowsManager) Routes() ([]Route, error) {
	out, err := m.query.Run("powershell", psArgs(psRoutesScript)...)
	if err != nil {
		return nil, err
	}
	return markPersistedRoutes(parseWindowsRoutes(out)), nil
}

// AddRoute adds a route to Windows' ActiveStore. With Persist it also records
// the route in net-tool's own store, which serve replays on startup; the
// Windows PersistentStore is intentionally not used so all platforms behave
// the same way.
func (m *windowsManager) AddRoute(route Route) error {
	route, err := NormalizeRoute(route)
	if err != nil {
		return err
	}
	dest := route.Destination
	if dest == "default" {
		dest = "0.0.0.0/0"
	}
	script := "New-NetRoute -DestinationPrefix '" + psQuote(dest) + "' -NextHop '" + psQuote(route.Gateway) + "'"
	if route.Interface != "" {
		script += " -InterfaceAlias '" + psQuote(route.Interface) + "'"
	}
	if route.Metric > 0 {
		script += " -RouteMetric " + itoa(route.Metric)
	}
	script += " -PolicyStore ActiveStore"
	if _, err = m.mutate.Run("powershell", psArgs(script)...); err != nil {
		return err
	}
	if !route.Persist {
		return nil
	}
	if isDryRunner(m.mutate) {
		return nil
	}
	if err := addPersistedRoute(route); err != nil {
		rollback := "Remove-NetRoute -DestinationPrefix '" + psQuote(dest) + "' -NextHop '" + psQuote(route.Gateway) + "' -PolicyStore ActiveStore -Confirm:$false"
		_, _ = m.mutate.Run("powershell", psArgs(rollback)...)
		return err
	}
	return nil
}

// DeleteRoute removes the ActiveStore route and the matching net-tool saved
// entry. The persist flag is accepted for API compatibility; deleting a route
// always removes its saved entry so it cannot reappear at startup.
func (m *windowsManager) DeleteRoute(route Route) error {
	dest := strings.TrimSpace(route.Destination)
	if dest == "" {
		return newError(CodeInvalidArgument, "destination is required")
	}
	if dest != "default" {
		normalized, err := normalizeDestination(dest)
		if err != nil {
			return err
		}
		dest = normalized
	} else {
		dest = "0.0.0.0/0"
	}
	script := "Remove-NetRoute -DestinationPrefix '" + psQuote(dest) + "' -Confirm:$false"
	if gw := strings.TrimSpace(route.Gateway); gw != "" {
		ip := net.ParseIP(gw)
		if ip == nil || ip.To4() == nil {
			return newError(CodeInvalidArgument, "gateway %q is not an IPv4 address", gw)
		}
		script += " -NextHop '" + psQuote(ip.String()) + "'"
	}
	if !isDryRunner(m.mutate) {
		if err := removePersistedRoute(route); err != nil {
			return err
		}
	}
	script += " -PolicyStore ActiveStore"
	_, err := m.mutate.Run("powershell", psArgs(script)...)
	return err
}

// psUTF8 forces Windows PowerShell 5.1 to write UTF-8 to a redirected
// stdout. By default it uses the system ANSI code page (GBK on Chinese
// Windows), which Go then reads as UTF-8 and displays as mojibake.
const psUTF8 = "[Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false); "

// psArgs builds the common PowerShell flags with UTF-8 output enabled.
func psArgs(script string) []string {
	return []string{"-NoProfile", "-NonInteractive", "-Command", psUTF8 + script}
}

// psInterfacesScript builds one PowerShell invocation returning all
// adapters with addresses, routes and DNS as JSON.
const psInterfacesScript = `$ErrorActionPreference='SilentlyContinue'
$routes=@{}
Get-NetRoute -DestinationPrefix '0.0.0.0/0' | ForEach-Object { if (-not $routes.ContainsKey($_.InterfaceAlias)) { $routes[$_.InterfaceAlias]=$_.NextHop } }
$dnss=@{}
Get-DnsClientServerAddress -AddressFamily IPv4 | ForEach-Object { if ($_.ServerAddresses) { $dnss[$_.InterfaceAlias]=@($_.ServerAddresses) } }
$out=@()
Get-NetAdapter | ForEach-Object {
  $a=$_
  $ips=@(Get-NetIPAddress -InterfaceIndex $a.ifIndex | Where-Object { $_.IPAddress -ne '127.0.0.1' -and $_.IPAddress -notlike 'fe80*' } | ForEach-Object {
    $fam='ipv6'; if ($_.AddressFamily -eq 2) { $fam='ipv4' }
    @{ address=$_.IPAddress; prefix=$_.PrefixLength; family=$fam; dynamic=($_.PrefixOrigin -eq 'Dhcp') }
  })
  $dhcp=$false
  $ips | ForEach-Object { if ($_['dynamic']) { $dhcp=$true } }
  $type='ethernet'; if ($a.PhysicalMediaType -eq 'Native 802.11') { $type='wifi' }
  $gw=''
  if ($routes.ContainsKey($a.Name)) { $gw=$routes[$a.Name] }
  $d=@()
  if ($dnss.ContainsKey($a.Name)) { $d=$dnss[$a.Name] }
  $out += @{ name=$a.Name; label=$a.InterfaceDescription; type=$type; hardware_addr=$a.MacAddress; mtu=$a.MtuSize; up=($a.Status -eq 'Up'); ips=$ips; dhcp=$dhcp; gateway=$gw; dns=$d }
}
ConvertTo-Json -InputObject @($out) -Depth 6`

func (m *windowsManager) Interfaces() ([]Interface, error) {
	out, err := m.query.Run("powershell", psArgs(psInterfacesScript)...)
	if err != nil {
		return nil, err
	}
	ifaces, err := parsePSInterfaces(out)
	if err != nil {
		return nil, err
	}
	current := m.currentSSID()
	for i := range ifaces {
		// Windows exposes virtual/disabled Wi-Fi adapters too; only the
		// adapter that is actually up owns the current association.
		if ifaces[i].Type == "wifi" && ifaces[i].Up && current != "" {
			ifaces[i].SSID = current
		}
	}
	return ifaces, nil
}

// currentSSID returns the SSID of the connected WLAN interface.
func (m *windowsManager) currentSSID() string {
	out, err := m.query.Run("netsh", "wlan", "show", "interfaces")
	if err != nil {
		return ""
	}
	return parseWlanCurrentSSID(out)
}

// currentSSIDOn is currentSSID scoped to one adapter, which matters when the
// machine has more than one wireless interface.
func (m *windowsManager) currentSSIDOn(iface string) string {
	if iface == "" {
		return m.currentSSID()
	}
	out, err := m.query.Run("netsh", "wlan", "show", "interfaces", "name="+iface)
	if err != nil {
		return ""
	}
	return parseWlanCurrentSSID(out)
}

func (m *windowsManager) requireInterface(name string) error {
	ifaces, err := m.Interfaces()
	if err != nil {
		return err
	}
	for _, iface := range ifaces {
		if strings.EqualFold(iface.Name, name) {
			return nil
		}
	}
	return ifaceNotFound(name)
}

func (m *windowsManager) SetIP(name string, cfg IPConfig) error {
	if err := m.requireInterface(name); err != nil {
		return err
	}
	if cfg.DHCP {
		return errNil(m.mutate.Run("netsh", "interface", "ipv4", "set", "address",
			"name="+name, "source=dhcp"))
	}
	ip := net.ParseIP(cfg.IP)
	if ip == nil || ip.To4() == nil {
		return newError(CodeInvalidArgument, "%q is not an IPv4 address", cfg.IP)
	}
	prefix, ok := maskToPrefixLen(cfg.Netmask)
	if !ok {
		return newError(CodeInvalidArgument, "%q is not a valid netmask", cfg.Netmask)
	}
	_ = prefix // netsh takes the netmask itself
	args := []string{"interface", "ipv4", "set", "address", "name=" + name,
		"source=static", "address=" + cfg.IP, "mask=" + cfg.Netmask}
	if cfg.Gateway != "" {
		if gw := net.ParseIP(cfg.Gateway); gw == nil || gw.To4() == nil {
			return newError(CodeInvalidArgument, "%q is not an IPv4 address", cfg.Gateway)
		}
		args = append(args, "gateway="+cfg.Gateway)
	}
	return errNil(m.mutate.Run("netsh", args...))
}

func (m *windowsManager) SetDNS(name string, cfg DNSConfig) error {
	if err := m.requireInterface(name); err != nil {
		return err
	}
	if cfg.Auto {
		return errNil(m.mutate.Run("netsh", "interface", "ipv4", "set", "dnsservers",
			"name="+name, "source=dhcp"))
	}
	if len(cfg.Servers) == 0 {
		return newError(CodeInvalidArgument, "dns servers list is empty (use auto to clear)")
	}
	for _, s := range cfg.Servers {
		if net.ParseIP(s) == nil {
			return newError(CodeInvalidArgument, "%q is not an IP address", s)
		}
	}
	if err := errNil(m.mutate.Run("netsh", "interface", "ipv4", "set", "dnsservers",
		"name="+name, "source=static", "address="+cfg.Servers[0], "validate=no")); err != nil {
		return err
	}
	for i, s := range cfg.Servers[1:] {
		if err := errNil(m.mutate.Run("netsh", "interface", "ipv4", "add", "dns",
			"name="+name, "address="+s, "index="+itoa(i+2), "validate=no")); err != nil {
			return err
		}
	}
	return nil
}

// scanLooksStale detects the transient reply Windows gives right after a join:
// only the associated SSID is reported until the visible-network cache
// refreshes. Showing that as the whole list hides every other network.
func scanLooksStale(nets []WifiNetwork, current string) bool {
	if current == "" {
		return false
	}
	return len(nets) == 0 || (len(nets) == 1 && nets[0].SSID == current)
}

// WifiRadio reports the Wi-Fi radio state. Windows exposes the switch only
// through the WLAN API / airplane-mode UI, which net-tool does not drive.
func (m *windowsManager) WifiRadio() (WifiRadioState, error) {
	return WifiRadioState{}, newError(CodeUnsupported, "reading the Wi-Fi radio switch is not supported on Windows; use the Airplane mode / Wi-Fi toggle in Settings")
}

// SetWifiRadio is not supported on Windows for the same reason.
func (m *windowsManager) SetWifiRadio(enabled bool) error {
	return newError(CodeUnsupported, "changing the Wi-Fi radio switch is not supported on Windows; use the Airplane mode / Wi-Fi toggle in Settings")
}

func (m *windowsManager) ScanWifi(iface string) ([]WifiNetwork, error) {
	current := m.currentSSIDOn(iface)
	tries := m.scanTries
	if tries <= 0 {
		tries = 1
	}
	var nets []WifiNetwork
	for i := 0; i < tries; i++ {
		if m.scanTrigger != nil {
			// Triggering a fresh scan is best effort: netsh may still return
			// usable cached results if the native API is unavailable.
			_ = m.scanTrigger()
		}
		if m.scanDelay > 0 {
			time.Sleep(m.scanDelay)
		}
		args := []string{"wlan", "show", "networks"}
		if iface != "" {
			args = append(args, "interface="+iface)
		}
		args = append(args, "mode=bssid")
		out, err := m.query.Run("netsh", args...)
		if err != nil {
			return nil, err
		}
		nets = parseWlanNetworks(out, current)
		if !scanLooksStale(nets, current) || i == tries-1 {
			break
		}
	}
	return nets, nil
}

// wifiSecurity returns the security advertised by the scanned network, or ""
// when it is not visible right now (hidden networks). It is best effort: the
// association check below still reports an honest failure if the guess is
// wrong.
func (m *windowsManager) wifiSecurity(ssid string) string {
	nets, err := m.ScanWifi("")
	if err != nil {
		return ""
	}
	for _, net := range nets {
		if net.SSID == ssid {
			return net.Security
		}
	}
	return ""
}

// waitForWlanState polls the real adapter state until it reports want (an
// SSID when joining, "" when disconnecting). netsh reports success as soon as
// a request is accepted, so the exit code alone proves nothing.
func (m *windowsManager) waitForWlanState(iface, want string) error {
	args := []string{"wlan", "show", "interfaces"}
	if iface != "" {
		args = append(args, "name="+iface)
	}
	timeout, poll := m.joinTimeout, m.joinPoll
	if timeout <= 0 {
		timeout = defaultJoinTimeout
	}
	if poll <= 0 {
		poll = defaultJoinPoll
	}
	_, err := waitForWlanSSID(func() (string, error) {
		out, err := m.query.Run("netsh", args...)
		if err != nil {
			return "", err
		}
		return parseWlanCurrentSSID(out), nil
	}, want, timeout, poll)
	return err
}

func (m *windowsManager) ConnectWifi(iface, ssid string, opts WifiConnectOptions) error {
	if !validSSID(ssid) {
		return newError(CodeInvalidArgument, "invalid SSID %q", ssid)
	}
	profile, err := wlanProfileXMLFor(ssid, opts.Password, m.wifiSecurity(ssid))
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp("", "net-tool-wlan-*.xml")
	if err != nil {
		return newError(CodeCommandFailed, "create temp profile: %v", err)
	}
	path := tmp.Name()
	defer os.Remove(path)
	if _, err := tmp.WriteString(profile); err != nil {
		tmp.Close()
		return newError(CodeCommandFailed, "write temp profile: %v", err)
	}
	tmp.Close()
	// Re-adding a profile over an existing one leaves stale security state
	// behind: netsh reports success but the following connect never
	// associates. Delete first; a missing profile is not an error.
	_, _ = m.mutate.Run("netsh", "wlan", "delete", "profile", "name="+ssid)
	if _, err := m.mutate.Run("netsh", "wlan", "add", "profile",
		"filename="+path, "user=all"); err != nil {
		return err
	}
	args := []string{"wlan", "connect", "name=" + ssid}
	if iface != "" {
		args = append(args, "interface="+iface)
	}
	_, dry := m.mutate.(*DryRunner)
	attempts := NormalizeWifiAttempts(opts.Attempts)
	if dry {
		// A dry run records mutations only; there is nothing to retry.
		attempts = 1
	}
	return retryWifi(attempts, m.retryDelay, func(attempt int) error {
		if attempt > 1 {
			// A failed association can leave the adapter stuck in
			// associating; clear it before issuing the next request.
			_, _ = m.mutate.Run("netsh", "wlan", "disconnect")
		}
		if _, err := m.mutate.Run("netsh", args...); err != nil {
			return err
		}
		if dry {
			return nil
		}
		return m.waitForWlanState(iface, ssid)
	})
}

func (m *windowsManager) DisconnectWifi(iface string) error {
	args := []string{"wlan", "disconnect"}
	if iface != "" {
		args = append(args, "interface="+iface)
	}
	if err := errNil(m.mutate.Run("netsh", args...)); err != nil {
		return err
	}
	if _, dry := m.mutate.(*DryRunner); dry {
		return nil
	}
	return m.waitForWlanState(iface, "")
}

// StartWifiAP is not implemented on Windows: the Mobile Hotspot feature is
// driven through WinRT (NetworkOperatorTetheringManager), not netsh, and is
// out of scope for now. The capability reports false accordingly.
func (m *windowsManager) StartWifiAP(iface, ssid, password string, opts WifiAPOptions) error {
	_ = iface
	_ = ssid
	_ = password
	_ = opts
	return newError(CodeUnsupported, "starting a hotspot is not supported on Windows yet; use Settings > Network & internet > Mobile hotspot")
}

func (m *windowsManager) StopWifiAP(opts WifiAPOptions) error {
	_ = opts
	return newError(CodeUnsupported, "stopping a hotspot is not supported on Windows yet; use Settings > Network & internet > Mobile hotspot")
}

const proxyRegPath = `HKCU\Software\Microsoft\Windows\CurrentVersion\Internet Settings`

func (m *windowsManager) Proxy(iface string) (ProxyConfig, error) {
	_ = iface // the WinINET proxy is per-user and machine-global
	out, err := m.query.Run("powershell", psArgs(
		`Get-ItemProperty '`+proxyRegPath+`' | Select-Object ProxyEnable, ProxyServer, ProxyOverride, AutoConfigURL | ConvertTo-Json`)...)
	if err != nil {
		return ProxyConfig{}, err
	}
	return parsePSProxy(out)
}

func (m *windowsManager) SetProxy(iface string, cfg ProxyConfig) error {
	_ = iface
	if cfg.Mode != "none" && cfg.Mode != "manual" {
		return newError(CodeInvalidArgument, "unknown proxy mode %q", cfg.Mode)
	}
	if cfg.Mode == "none" {
		return errNil(m.mutate.Run("reg", "add", proxyRegPath, "/v", "ProxyEnable",
			"/t", "REG_DWORD", "/d", "0", "/f"))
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
	full := ProxyConfig{HTTPHost: cfg.HTTPHost, HTTPPort: cfg.HTTPPort,
		HTTPSHost: httpsHost, HTTPSPort: httpsPort, Bypass: cfg.Bypass}
	steps := [][]string{
		{"reg", "add", proxyRegPath, "/v", "ProxyEnable", "/t", "REG_DWORD", "/d", "1", "/f"},
		{"reg", "add", proxyRegPath, "/v", "ProxyServer", "/t", "REG_SZ", "/d", buildProxyServer(full), "/f"},
	}
	override := "<local>"
	if len(cfg.Bypass) > 0 {
		override = strings.Join(append(append([]string{}, cfg.Bypass...), "<local>"), ";")
	}
	steps = append(steps, []string{"reg", "add", proxyRegPath, "/v", "ProxyOverride",
		"/t", "REG_SZ", "/d", override, "/f"})
	for _, step := range steps {
		if err := errNil(m.mutate.Run(step[0], step[1:]...)); err != nil {
			return err
		}
	}
	return nil
}

// HostsPath returns the Windows hosts file location.
func HostsPath() string {
	root := os.Getenv("SystemRoot")
	if root == "" {
		root = `C:\Windows`
	}
	return filepath.Join(root, `System32\drivers\etc\hosts`)
}
