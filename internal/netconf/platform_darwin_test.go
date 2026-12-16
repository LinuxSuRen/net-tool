//go:build darwin

package netconf

import (
	"path/filepath"
	"strings"
	"testing"
)

// cmdRunner returns canned output per command name (basename of argv[0]).
type cmdRunner map[string]string

func (c cmdRunner) Run(name string, _ ...string) (string, error) {
	return c[filepath.Base(name)], nil
}

// radioRunner distinguishes commands by their full argv, which is needed to
// tell the service-order query from the airport-power query.
type radioRunner struct {
	outputs map[string]string
	calls   []string
}

func (r *radioRunner) Run(name string, args ...string) (string, error) {
	full := filepath.Base(name) + " " + strings.Join(args, " ")
	r.calls = append(r.calls, full)
	if out, ok := r.outputs[full]; ok {
		return out, nil
	}
	return "", newError(CodeCommandFailed, "unexpected command in test: %s", full)
}

const airportWarning = "WARNING: The airport command line tool is deprecated and will be removed in a future release."

const sysprofFixture = `Wi-Fi:

      Interfaces:
        en0:
          Status: Connected
          Current Network Information:
            HomeNet:
              PHY Mode: 802.11ac
              Channel: 48 (5GHz, 80MHz)
              Security: WPA2 Personal
              Signal / Noise: -55 dBm / -92 dBm
          Other Local Wi-Fi Networks:
            Neighbor:
              PHY Mode: 802.11b/g/n
              Channel: 1 (2GHz, 40MHz)
              Security: None
              Signal / Noise: -43 dBm / -93 dBm
            <redacted>:
              Security: WPA3 Personal
        awdl0:
          Card Type: AWDL
`

// TestDarwinScanWifiAirportRows keeps the airport fast path honest. The
// binary was removed in macOS 26, so guard instead of assuming the host
// still ships it.
func TestDarwinScanWifiAirportRows(t *testing.T) {
	if airportPath() == "" {
		t.Skip("airport tool not present on this macOS")
	}
	m := &darwinManager{query: cmdRunner{
		"airport": "     SSID BSSID             RSSI CHANNEL HT CC SECURITY\n" +
			"     Home aa:bb:cc:dd:ee:ff -55  6       Y  US WPA2(PSK/AES)",
	}}
	nets, err := m.ScanWifi("")
	if err != nil {
		t.Fatal(err)
	}
	if len(nets) != 1 || nets[0].SSID != "Home" || nets[0].Signal != 90 {
		t.Errorf("nets = %+v", nets)
	}
}

func TestDarwinWifiRadioUsesDevice(t *testing.T) {
	const order = `Network services (2, least to most priority)
(1) Wi-Fi
(Hardware Port: Wi-Fi, Device: en0, Ethernet Address: aa:bb:cc:dd:ee:ff)

(2) Ethernet
(Hardware Port: Ethernet, Device: en5, Ethernet Address: 11:22:33:44:55:66)
`
	query := &radioRunner{outputs: map[string]string{
		"networksetup -listnetworkserviceorder": order,
		"networksetup -getairportpower en0":     "Wi-Fi Power (en0): On\n",
	}}
	dry := &DryRunner{}
	mgr := &darwinManager{query: query, mutate: dry}

	state, err := mgr.WifiRadio()
	if err != nil {
		t.Fatalf("radio: %v", err)
	}
	if !state.Enabled {
		t.Errorf("state = %+v", state)
	}
	if err := mgr.SetWifiRadio(false); err != nil {
		t.Fatalf("set radio: %v", err)
	}
	if len(dry.Commands) != 1 || dry.Commands[0] != "networksetup -setairportpower en0 off" {
		t.Errorf("commands = %v", dry.Commands)
	}
}

// TestDarwinScanWifiSystemProfilerFallback covers macOS 15+: airport empty
// or missing, system_profiler lists networks (a redacted neighbor must be
// dropped).
func TestDarwinScanWifiSystemProfilerFallback(t *testing.T) {
	m := &darwinManager{query: cmdRunner{
		"airport":         airportWarning,
		"system_profiler": sysprofFixture,
	}}
	nets, err := m.ScanWifi("")
	if err != nil {
		t.Fatal(err)
	}
	if len(nets) != 2 {
		t.Fatalf("len = %d: %+v", len(nets), nets)
	}
	if !nets[0].Current || nets[0].SSID != "HomeNet" || nets[0].Channel != "48" {
		t.Errorf("current = %+v", nets[0])
	}
	if nets[1].SSID != "Neighbor" || nets[1].Security != "" || nets[1].Signal != 100 {
		t.Errorf("neighbor = %+v", nets[1])
	}
}

// TestDarwinScanWifiAllRedacted covers the fully redacted case: net-tool must
// trigger the Location authorization helper itself (here a recording stub)
// and return an actionable prompt message.
func TestDarwinScanWifiAllRedacted(t *testing.T) {
	triggered := false
	m := &darwinManager{
		query: cmdRunner{
			"airport":         airportWarning,
			"system_profiler": "          Other Local Wi-Fi Networks:\n            <redacted>:\n              Security: WPA2 Personal\n",
			"wdutil":          "     SSID: <redacted>\n",
		},
		requestLocation: func() bool { triggered = true; return true },
	}
	_, err := m.ScanWifi("")
	if err == nil {
		t.Fatal("expected an error")
	}
	if CodeOf(err) != CodePermissionDenied {
		t.Errorf("code = %s (%v)", CodeOf(err), err)
	}
	if !triggered {
		t.Error("location authorization helper was not triggered")
	}
	if !strings.Contains(err.Error(), "Allow") {
		t.Errorf("message lacks prompt guidance: %v", err)
	}
}
