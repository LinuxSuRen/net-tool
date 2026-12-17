//go:build linux

package netconf

import (
	"strings"
	"testing"
)

// wifiIfaceRunner records commands and answers them from a map, so the
// per-adapter queries can be asserted exactly.
type wifiIfaceRunner struct {
	outputs map[string]string
	fail    map[string]bool
	calls   []string
}

func (r *wifiIfaceRunner) Run(name string, args ...string) (string, error) {
	full := name + " " + strings.Join(args, " ")
	r.calls = append(r.calls, full)
	if r.fail[full] {
		return "", newError(CodeCommandFailed, "command failed in test: %s", full)
	}
	if out, ok := r.outputs[full]; ok {
		return out, nil
	}
	return "", newError(CodeCommandFailed, "unexpected command in test: %s", full)
}

const twoWifiDeviceShow = `GENERAL.DEVICE:wlan0
GENERAL.TYPE:wifi
GENERAL.HWADDR:AA:BB:CC:DD:EE:01
GENERAL.MTU:1500
GENERAL.STATE:100 (connected)
GENERAL.CONNECTION:HomeNet

GENERAL.DEVICE:wlan1
GENERAL.TYPE:wifi
GENERAL.HWADDR:AA:BB:CC:DD:EE:02
GENERAL.MTU:1500
GENERAL.STATE:100 (connected)
GENERAL.CONNECTION:LabNet

GENERAL.DEVICE:eth0
GENERAL.TYPE:ethernet
GENERAL.HWADDR:AA:BB:CC:DD:EE:03
GENERAL.MTU:1500
GENERAL.STATE:100 (connected)
GENERAL.CONNECTION:Wired

`

// TestInterfacesResolveSSIDPerDevice guards the old machine-wide SSID: with
// two adapters on different networks, every Wi-Fi row reported the first
// active SSID, so the UI could not tell the adapters apart.
func TestInterfacesResolveSSIDPerDevice(t *testing.T) {
	runner := &wifiIfaceRunner{outputs: map[string]string{
		"nmcli -t -e no -f GENERAL.DEVICE,GENERAL.TYPE,GENERAL.HWADDR,GENERAL.MTU,GENERAL.STATE,GENERAL.CONNECTION,IP4.ADDRESS,IP4.GATEWAY,IP4.DNS device show": twoWifiDeviceShow,
		"nmcli -t -e no -f NAME,DEVICE connection show --active":   "",
		"nmcli -t -f 802-11-wireless.ssid connection show HomeNet": `802-11-wireless.ssid:HomeNet`,
		"nmcli -t -f 802-11-wireless.ssid connection show LabNet":  `802-11-wireless.ssid:LabNet`,
	}}
	mgr := &linuxManager{query: runner, mutate: &DryRunner{}, hasNM: true}

	ifaces, err := mgr.Interfaces()
	if err != nil {
		t.Fatalf("interfaces: %v", err)
	}
	if len(ifaces) != 3 {
		t.Fatalf("ifaces = %+v", ifaces)
	}
	byName := map[string]Interface{}
	for _, iface := range ifaces {
		byName[iface.Name] = iface
	}
	if byName["wlan0"].SSID != "HomeNet" {
		t.Errorf("wlan0 SSID = %q", byName["wlan0"].SSID)
	}
	if byName["wlan1"].SSID != "LabNet" {
		t.Errorf("wlan1 SSID = %q", byName["wlan1"].SSID)
	}
	if byName["eth0"].SSID != "" {
		t.Errorf("ethernet SSID = %q", byName["eth0"].SSID)
	}
}

// TestScanWifiOnSelectedInterface covers the scoped nmcli query: the adapter
// goes on the command line and the BSSID keeps its escaping.
func TestScanWifiOnSelectedInterface(t *testing.T) {
	key := "nmcli -t -f SSID,BSSID,CHAN,SIGNAL,SECURITY,ACTIVE device wifi list ifname wlan1"
	runner := &wifiIfaceRunner{outputs: map[string]string{
		"nmcli -t -f WIFI radio": "enabled",
		key:                      `HomeNet:48\:D6\:82\:C4\:F3\:64:36:80:WPA2:yes`,
	}}
	mgr := &linuxManager{query: runner, mutate: &DryRunner{}, hasNM: true}

	nets, err := mgr.ScanWifi("wlan1")
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(nets) != 1 {
		t.Fatalf("nets = %+v", nets)
	}
	net := nets[0]
	if net.SSID != "HomeNet" || net.BSSID != "48:D6:82:C4:F3:64" {
		t.Errorf("identity = %+v", net)
	}
	if net.Channel != "36" || net.Signal != 80 || net.Security != "WPA2" || !net.Current {
		t.Errorf("row misparsed: %+v", net)
	}
	scoped := false
	for _, call := range runner.calls {
		if strings.Contains(call, "-e no") {
			t.Errorf("nmcli escaping was disabled: %s", call)
		}
		if strings.Contains(call, "device wifi list") {
			scoped = strings.Contains(call, "ifname wlan1")
		}
	}
	if !scoped {
		t.Errorf("calls = %v, want a scan scoped to wlan1", runner.calls)
	}
}

// TestScanWifiFallsBackToOlderActiveField covers nmcli versions where ACTIVE
// is unknown and IN-USE prints a '*' marker.
func TestScanWifiFallsBackToOlderActiveField(t *testing.T) {
	activeKey := "nmcli -t -f SSID,BSSID,CHAN,SIGNAL,SECURITY,ACTIVE device wifi list"
	inuseKey := "nmcli -t -f SSID,BSSID,CHAN,SIGNAL,SECURITY,IN-USE device wifi list"
	runner := &wifiIfaceRunner{
		fail: map[string]bool{activeKey: true},
		outputs: map[string]string{
			"nmcli -t -f WIFI radio": "enabled",
			inuseKey:                 `HomeNet:48\:D6\:82\:C4\:F3\:64:36:80:WPA2:*`,
		},
	}
	mgr := &linuxManager{query: runner, mutate: &DryRunner{}, hasNM: true}

	nets, err := mgr.ScanWifi("")
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(nets) != 1 || !nets[0].Current {
		t.Fatalf("nets = %+v", nets)
	}
	for _, call := range runner.calls {
		if strings.Contains(call, "ifname") {
			t.Errorf("unscoped scan must not name an interface: %s", call)
		}
	}
}
