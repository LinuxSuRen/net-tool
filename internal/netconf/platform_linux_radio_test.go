//go:build linux

package netconf

import (
	"strings"
	"testing"
)

// escapedWifiList is real `nmcli -t device wifi list` output: nmcli escapes
// the colons inside BSSID values as "\:".
const escapedWifiList = `CMCC-SN5P:48\:D6\:82\:C4\:F3\:64:1:100:WPA1 WPA2:yes
:4A\:D6\:82\:94\:F3\:64:1:100:WPA2:no
CU_8JFf:84\:3E\:92\:97\:D1\:D0:3:52:WPA2:no
`

// TestScanWifiKeepsNMLEscaping guards the regression where the scan passed
// `-e no`: with escaping disabled the BSSID colons split the row, so signal,
// security and channel were read out of the BSSID fragments (signal 82,
// security "C4", channel "D6") and the table looked plausible but wrong.
func TestScanWifiKeepsNMLEscaping(t *testing.T) {
	var calls []string
	query := &fakeRunner{
		calls: &calls,
		outputs: map[string]string{
			"nmcli -t -f WIFI radio": "WIFI:enabled",
			"nmcli -t -f SSID,BSSID,CHAN,SIGNAL,SECURITY,ACTIVE device wifi list": escapedWifiList,
		},
	}
	mgr := &linuxManager{query: query, mutate: &DryRunner{}, hasNM: true}

	nets, err := mgr.ScanWifi()
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(nets) != 2 {
		t.Fatalf("nets = %+v", nets)
	}
	first := nets[0]
	if first.SSID != "CMCC-SN5P" || first.BSSID != "48:D6:82:C4:F3:64" {
		t.Errorf("identity = %+v", first)
	}
	if first.Signal != 100 || first.Channel != "1" || first.Security != "WPA1 WPA2" || !first.Current {
		t.Errorf("row misparsed: %+v", first)
	}
	for _, call := range calls {
		if strings.Contains(call, "device wifi list") && strings.Contains(call, "-e no") {
			t.Errorf("wifi list must keep nmcli escaping: %s", call)
		}
	}
}

func TestScanWifiRejectsDisabledRadio(t *testing.T) {
	query := &fakeRunner{outputs: map[string]string{
		"nmcli -t -f WIFI radio": "WIFI:disabled",
	}}
	mgr := &linuxManager{query: query, mutate: &DryRunner{}, hasNM: true}

	if _, err := mgr.ScanWifi(); CodeOf(err) != CodeRadioDisabled {
		t.Fatalf("err = %v (code %s)", err, CodeOf(err))
	}
}

// TestConnectWifiReportsRadioOff keeps the "no network with SSID" false lead
// out of the message: the network is in range, the radio is simply off.
func TestConnectWifiReportsRadioOff(t *testing.T) {
	query := &fakeRunner{outputs: map[string]string{
		"nmcli -t -f WIFI radio": "WIFI:disabled",
	}}
	mgr := &linuxManager{query: query, mutate: &DryRunner{}, hasNM: true}

	err := mgr.ConnectWifi("wlan0", "CMCC-SN5P", WifiConnectOptions{Password: "secret123"})
	if CodeOf(err) != CodeRadioDisabled {
		t.Fatalf("err = %v (code %s)", err, CodeOf(err))
	}
	if !strings.Contains(err.Error(), "net-tool wifi radio on") {
		t.Errorf("error should name the fix: %v", err)
	}
}

func TestWifiRadioCommands(t *testing.T) {
	query := &fakeRunner{outputs: map[string]string{
		"nmcli -t -f WIFI radio": "enabled",
	}}
	dry := &DryRunner{}
	mgr := &linuxManager{query: query, mutate: dry, hasNM: true}

	state, err := mgr.WifiRadio()
	if err != nil {
		t.Fatalf("radio: %v", err)
	}
	if !state.Enabled {
		t.Errorf("state = %+v", state)
	}

	if err := mgr.SetWifiRadio(false); err != nil {
		t.Fatalf("set off: %v", err)
	}
	if err := mgr.SetWifiRadio(true); err != nil {
		t.Fatalf("set on: %v", err)
	}
	want := []string{"nmcli radio wifi off", "nmcli radio wifi on"}
	if len(dry.Commands) != len(want) {
		t.Fatalf("commands = %v", dry.Commands)
	}
	for i := range want {
		if dry.Commands[i] != want[i] {
			t.Errorf("cmd[%d] = %s, want %s", i, dry.Commands[i], want[i])
		}
	}
}

// TestInterfacesReadsPerConnectionMethod covers the query that used to fail
// silently: `nmcli connection show` rejects the ipv4.method field, so every
// active interface was reported as static even when it ran on DHCP.
func TestInterfacesReadsPerConnectionMethod(t *testing.T) {
	query := &fakeRunner{outputs: map[string]string{
		"nmcli -t -e no -f GENERAL.DEVICE,GENERAL.TYPE,GENERAL.HWADDR,GENERAL.MTU,GENERAL.STATE,GENERAL.CONNECTION,IP4.ADDRESS,IP4.GATEWAY,IP4.DNS device show": `GENERAL.DEVICE:eth0
GENERAL.TYPE:ethernet
GENERAL.HWADDR:AA:BB:CC:DD:EE:01
GENERAL.MTU:1500
GENERAL.STATE:100 (connected)
GENERAL.CONNECTION:Wired connection 1
IP4.ADDRESS[1]:192.168.1.9/24
IP4.GATEWAY:192.168.1.1
IP4.DNS[1]:192.168.1.1
`,
		"nmcli -t -e no -f NAME,DEVICE connection show --active":     "Wired connection 1:eth0",
		"nmcli -t -f ipv4.method connection show Wired connection 1": `ipv4.method:auto`,
		"nmcli -t -e no -f ACTIVE,SSID device wifi":                  "",
	}}
	mgr := &linuxManager{query: query, mutate: &DryRunner{}, hasNM: true}

	ifaces, err := mgr.Interfaces()
	if err != nil {
		t.Fatalf("interfaces: %v", err)
	}
	if len(ifaces) != 1 {
		t.Fatalf("ifaces = %+v", ifaces)
	}
	if !ifaces[0].DHCP {
		t.Errorf("DHCP connection reported as static: %+v", ifaces[0])
	}
	if len(ifaces[0].IPs) != 1 || ifaces[0].IPs[0].Dynamic != true {
		t.Errorf("address should be dynamic: %+v", ifaces[0].IPs)
	}
}
