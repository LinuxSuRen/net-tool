//go:build linux

package netconf

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	wpaStatusAssociated   = "bssid=74:08:aa:22:62:e4\nssid=JUSHENZHINENG\nwpa_state=COMPLETED\n"
	wpaStatusDisconnected = "wpa_state=DISCONNECTED\n"
	wpaResultsOne         = "bssid / frequency / signal level / flags / ssid\n" +
		"74:08:aa:22:62:e4\t5240\t-42\t[WPA-PSK-CCMP][WPA2-PSK-CCMP][ESS]\tJUSHENZHINENG\n"
	wpaResultsTwo = wpaResultsOne +
		"28:4d:7d:2d:5b:8c\t5200\t-32\t[WPA2-PSK-CCMP][ESS]\tChinaNet-QZfU-5G\n"
)

// ipTestRunner answers the iproute2/resolv.conf calls of the read-only
// interface fallback; wpa_supplicant commands now go through wpaFakeControl.
type ipTestRunner struct{}

func (ipTestRunner) Run(name string, args ...string) (string, error) {
	full := name + " " + strings.Join(args, " ")
	switch name {
	case "ip":
		if strings.Contains(full, " addr") {
			return `[{"ifname":"wlan0","flags":["UP"],"operstate":"up","address":"aa:bb:cc:dd:ee:01","addr_info":[{"family":"inet","local":"192.168.1.20","prefixlen":24}]}]`, nil
		}
		return `[]`, nil
	case "cat":
		return "nameserver 192.168.1.1\n", nil
	}
	return "", fmt.Errorf("unexpected command in test: %s", full)
}

// wpaFakeControl replaces the control-interface exchange. The first
// SCAN_RESULTS read returns the old table and later ones the finished table,
// like a real scan would.
type wpaFakeControl struct {
	statusOut   string
	results     []string
	scanReply   string
	resultsCall int
}

func (f *wpaFakeControl) request(_ string, command string) (string, error) {
	switch command {
	case "STATUS":
		return f.statusOut, nil
	case "SCAN":
		if f.scanReply != "" {
			return f.scanReply, nil
		}
		return "OK\n", nil
	case "SCAN_RESULTS":
		if len(f.results) == 0 {
			return "", fmt.Errorf("no fake scan results")
		}
		f.resultsCall++
		if f.resultsCall == 1 {
			return f.results[0], nil
		}
		return f.results[len(f.results)-1], nil
	}
	return "", fmt.Errorf("unexpected wpa_supplicant command in test: %s", command)
}

// newWPATestManager wires a Linux fallback manager to a fake sysfs tree, a
// fake control socket and a fake wpa_supplicant exchange.
func newWPATestManager(t *testing.T, control *wpaFakeControl) (*linuxManager, *wpaScanner) {
	t.Helper()

	sysRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(sysRoot, "wlan0", "wireless"), 0o755); err != nil {
		t.Fatalf("fake sysfs: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(sysRoot, "eth0"), 0o755); err != nil {
		t.Fatalf("fake sysfs: %v", err)
	}
	oldSysClassNet := sysClassNet
	sysClassNet = sysRoot
	t.Cleanup(func() { sysClassNet = oldSysClassNet })

	ctrlDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(ctrlDir, "wlan0"), nil, 0o600); err != nil {
		t.Fatalf("fake control socket: %v", err)
	}

	scanner := newWpaScanner()
	scanner.dirs = []string{ctrlDir}
	scanner.poll = time.Millisecond
	scanner.settle = 200 * time.Millisecond
	scanner.request = control.request

	return &linuxManager{query: ipTestRunner{}, mutate: &DryRunner{}, wpa: scanner}, scanner
}

func TestLinuxCapabilitiesUseWPAWithoutNetworkManager(t *testing.T) {
	mgr, _ := newWPATestManager(t, &wpaFakeControl{statusOut: wpaStatusAssociated})
	caps := mgr.Capabilities()
	if !caps.WifiScan {
		t.Error("a live wpa_supplicant control interface must report Wi-Fi scanning support")
	}
	if caps.WifiJoin {
		t.Error("joining still requires NetworkManager; wifi_join must stay false")
	}

	// A wireless adapter without a running wpa_supplicant cannot scan.
	stopped, scanner := newWPATestManager(t, &wpaFakeControl{statusOut: wpaStatusAssociated})
	scanner.dirs = []string{t.TempDir()}
	if stopped.Capabilities().WifiScan {
		t.Error("without a control socket, Wi-Fi scanning must not be advertised")
	}
}

func TestScanWifiThroughWPASupplicant(t *testing.T) {
	control := &wpaFakeControl{
		statusOut: wpaStatusAssociated,
		results:   []string{wpaResultsOne, wpaResultsTwo},
	}
	mgr, _ := newWPATestManager(t, control)

	nets, err := mgr.ScanWifi("")
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(nets) != 2 {
		t.Fatalf("networks = %+v", nets)
	}
	if nets[0].SSID != "JUSHENZHINENG" || !nets[0].Current || nets[0].Security != "WPA1 WPA2" {
		t.Errorf("row = %+v", nets[0])
	}
	if nets[1].SSID != "ChinaNet-QZfU-5G" || nets[1].Current {
		t.Errorf("second row = %+v", nets[1])
	}
	if control.resultsCall < 2 {
		t.Errorf("a scan must re-read the BSS table; results calls = %d", control.resultsCall)
	}
}

func TestScanWifiToleratesBusyScan(t *testing.T) {
	control := &wpaFakeControl{
		statusOut: wpaStatusAssociated,
		results:   []string{wpaResultsOne, wpaResultsTwo},
		scanReply: "FAIL-BUSY\n",
	}
	mgr, _ := newWPATestManager(t, control)

	nets, err := mgr.ScanWifi("")
	if err != nil {
		t.Fatalf("a scan started by someone else must not fail the request: %v", err)
	}
	if len(nets) != 2 {
		t.Fatalf("networks = %+v", nets)
	}
}

func TestScanWifiReportsRejectedScan(t *testing.T) {
	control := &wpaFakeControl{
		statusOut: wpaStatusAssociated,
		results:   []string{wpaResultsOne},
		scanReply: "FAIL\n",
	}
	mgr, _ := newWPATestManager(t, control)

	_, err := mgr.ScanWifi("")
	if CodeOf(err) != CodeCommandFailed {
		t.Fatalf("err = %v (code %s)", err, CodeOf(err))
	}
}

func TestInterfacesFallbackFillsSSIDFromWPASupplicant(t *testing.T) {
	mgr, _ := newWPATestManager(t, &wpaFakeControl{statusOut: wpaStatusAssociated})

	ifaces, err := mgr.Interfaces()
	if err != nil {
		t.Fatalf("interfaces: %v", err)
	}
	if len(ifaces) != 1 {
		t.Fatalf("ifaces = %+v", ifaces)
	}
	if ifaces[0].Name != "wlan0" || ifaces[0].Type != "wifi" {
		t.Errorf("iface = %+v", ifaces[0])
	}
	if ifaces[0].SSID != "JUSHENZHINENG" {
		t.Errorf("SSID = %q, want JUSHENZHINENG", ifaces[0].SSID)
	}
	if len(ifaces[0].IPs) != 1 || ifaces[0].IPs[0].Address != "192.168.1.20" {
		t.Errorf("IPs = %+v", ifaces[0].IPs)
	}
	if mgr.wpa.ssid("wlan0") != "JUSHENZHINENG" {
		t.Error("the associated adapter must report its SSID")
	}
	disconnected, _ := newWPATestManager(t, &wpaFakeControl{statusOut: wpaStatusDisconnected})
	if got := disconnected.wpa.ssid("wlan0"); got != "" {
		t.Errorf("disconnected SSID = %q", got)
	}
}

func TestScanWifiThroughWPAReportsMissingControlInterface(t *testing.T) {
	mgr, scanner := newWPATestManager(t, &wpaFakeControl{statusOut: wpaStatusDisconnected})
	scanner.dirs = []string{t.TempDir()} // no socket for wlan0

	_, err := mgr.ScanWifi("")
	if CodeOf(err) != CodeUnsupported {
		t.Fatalf("err = %v (code %s)", err, CodeOf(err))
	}
	if !strings.Contains(err.Error(), "wpa_supplicant") {
		t.Errorf("error should name the missing control interface: %v", err)
	}
}

func TestScanWifiWithoutAnyBackend(t *testing.T) {
	mgr := &linuxManager{query: &ipTestRunner{}, mutate: &DryRunner{}}
	_, err := mgr.ScanWifi("")
	if CodeOf(err) != CodeUnsupported {
		t.Fatalf("err = %v (code %s)", err, CodeOf(err))
	}
	if !strings.Contains(err.Error(), "wpa_supplicant") {
		t.Errorf("error should mention both backends: %v", err)
	}
}
