package netconf

import "testing"

// wpaScanResultsOut is real `wpa_cli scan_results` output from a netplan /
// wpa_supplicant host, with extra security variants and hidden networks.
const wpaScanResultsOut = "bssid / frequency / signal level / flags / ssid\n" +
	"74:08:aa:22:62:e4\t5240\t-42\t[WPA-PSK-CCMP][WPA2-PSK-CCMP][ESS]\tJUSHENZHINENG\n" +
	"28:4d:7d:2d:5b:8c\t5200\t-32\t[WPA-PSK-CCMP][WPA2-PSK-CCMP][WPS][ESS]\tChinaNet-QZfU-5G\n" +
	"2a:4d:7d:7d:5b:8c\t5200\t-32\t[WPA-PSK-CCMP][WPA2-PSK-CCMP][ESS]\t\n" +
	"b0:08:75:b4:11:fb\t5745\t-44\t[WPA2-PSK-CCMP][ESS]\tHUAWEI-5GCPE-5G-11F6\n" +
	"36:aa:bb:cc:dd:01\t2437\t-60\t[WPA3-SAE-CCMP][ESS]\tWPA3-Home\n" +
	"36:aa:bb:cc:dd:02\t2412\t-70\t[WEP][ESS]\tOld-WEP\n" +
	"36:aa:bb:cc:dd:03\t2412\t-80\t[ESS]\tOpen-Guest\n" +
	"36:aa:bb:cc:dd:04\t2412\t-85\t[WPA2-EAP-CCMP][ESS]\tCorp\n" +
	"36:aa:bb:cc:dd:05\t5975\t-70\t[WPA3-SAE-CCMP][ESS]\tSix-GHz\n"

func TestParseWPAScanResults(t *testing.T) {
	nets := parseWPAScanResults(wpaScanResultsOut, "74:08:aa:22:62:e4")
	if len(nets) != 8 {
		t.Fatalf("networks = %d, want 8 (header + hidden row skipped): %+v", len(nets), nets)
	}

	first := nets[0]
	if first.SSID != "JUSHENZHINENG" || first.BSSID != "74:08:aa:22:62:e4" {
		t.Errorf("identity = %+v", first)
	}
	if first.Channel != "48" || first.Signal != 100 || first.Security != "WPA1 WPA2" {
		t.Errorf("5 GHz row misparsed: %+v", first)
	}
	if !first.Current {
		t.Errorf("associated BSSID must be marked current: %+v", first)
	}
	for _, net := range nets[1:] {
		if net.Current {
			t.Errorf("only the associated BSSID is current: %+v", net)
		}
	}

	bySSID := map[string]WifiNetwork{}
	for _, net := range nets {
		bySSID[net.SSID] = net
	}
	cases := []struct {
		ssid, security, channel string
	}{
		{"ChinaNet-QZfU-5G", "WPA1 WPA2", "40"},
		{"HUAWEI-5GCPE-5G-11F6", "WPA2", "149"},
		{"WPA3-Home", "WPA3", "6"},
		{"Old-WEP", "WEP", "1"},
		{"Open-Guest", "", "1"},
		{"Corp", "WPA2 802.1X", "1"},
		{"Six-GHz", "WPA3", "5"},
	}
	for _, want := range cases {
		got, ok := bySSID[want.ssid]
		if !ok {
			t.Errorf("missing %q", want.ssid)
			continue
		}
		if got.Security != want.security || got.Channel != want.channel {
			t.Errorf("%s = security %q channel %q, want %q %q",
				want.ssid, got.Security, got.Channel, want.security, want.channel)
		}
	}
}

func TestWPASecurity(t *testing.T) {
	cases := map[string]string{
		"[ESS]":                              "",
		"[WEP][ESS]":                         "WEP",
		"[WPA-PSK-CCMP][WPA2-PSK-CCMP][ESS]": "WPA1 WPA2",
		"[WPA2-PSK-CCMP][ESS]":               "WPA2",
		"[WPA2-PSK+SAE-CCMP][ESS]":           "WPA2 WPA3",
		"[WPA3-SAE-CCMP][ESS]":               "WPA3",
		"[WPA2-EAP-CCMP][ESS]":               "WPA2 802.1X",
		"[WPA-EAP-TKIP][WPA2-EAP-CCMP][ESS]": "WPA1 WPA2 802.1X",
		"[OWE][ESS]":                         "OWE",
	}
	for flags, want := range cases {
		if got := wpaSecurity(flags); got != want {
			t.Errorf("wpaSecurity(%q) = %q, want %q", flags, got, want)
		}
	}
}

func TestWPAFrequencyChannel(t *testing.T) {
	cases := map[int]string{
		2484: "14",
		2412: "1",
		2437: "6",
		2472: "13",
		5180: "36",
		5200: "40",
		5240: "48",
		5745: "149",
		5955: "1",
		5975: "5",
		0:    "",
		6000: "10",
	}
	for freq, want := range cases {
		if got := wpaFrequencyChannel(freq); got != want {
			t.Errorf("wpaFrequencyChannel(%d) = %q, want %q", freq, got, want)
		}
	}
}

func TestWPASignalQuality(t *testing.T) {
	cases := map[int]int{
		-30:  100,
		-42:  100,
		-50:  100,
		-60:  80,
		-70:  60,
		-80:  40,
		-100: 0,
		-110: 0,
	}
	for dbm, want := range cases {
		if got := wpaSignalQuality(dbm); got != want {
			t.Errorf("wpaSignalQuality(%d) = %d, want %d", dbm, got, want)
		}
	}
}

func TestParseWPAStatus(t *testing.T) {
	status := parseWPAStatus("bssid=74:08:aa:22:62:e4\nssid=Home=5G\nwpa_state=COMPLETED\n")
	if status["ssid"] != "Home=5G" {
		t.Errorf("ssid = %q", status["ssid"])
	}
	if status["wpa_state"] != "COMPLETED" || status["bssid"] != "74:08:aa:22:62:e4" {
		t.Errorf("status = %+v", status)
	}
}

func TestWPAResultSignatureChangesWithScan(t *testing.T) {
	before := parseWPAScanResults(wpaScanResultsOut, "")
	if wpaResultSignature(before) != wpaResultSignature(parseWPAScanResults(wpaScanResultsOut, "")) {
		t.Fatal("identical scan results must share a signature")
	}
	after := parseWPAScanResults(wpaScanResultsOut+
		"36:aa:bb:cc:dd:06\t2412\t-50\t[WPA2-PSK-CCMP][ESS]\tNew-Network\n", "")
	if wpaResultSignature(before) == wpaResultSignature(after) {
		t.Fatal("a new BSS must change the signature")
	}
}
