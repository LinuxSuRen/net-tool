package netconf

import (
	"strconv"
	"strings"
)

// Parsers for wpa_supplicant's `wpa_cli` output. They are build-tag free so
// the table-driven tests run on every OS, like the other pure parsers.

// parseWPAStatus converts the key=value lines of `wpa_cli status` into a map.
// Values may themselves contain '=' (the SSID), so only the first one splits.
func parseWPAStatus(out string) map[string]string {
	status := map[string]string{}
	for _, raw := range strings.Split(out, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(raw), "=")
		if ok {
			status[key] = value
		}
	}
	return status
}

// parseWPAScanResults parses `wpa_cli scan_results`. The first line is a
// header; every following line is tab separated:
//
//	bssid / frequency / signal level / flags / ssid
//
// Hidden networks carry an empty SSID and are skipped, exactly like the nmcli
// parser does.
func parseWPAScanResults(out, currentBSSID string) []WifiNetwork {
	networks := make([]WifiNetwork, 0)
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimRight(raw, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 5 {
			continue // header or malformed row
		}
		ssid := strings.Join(fields[4:], "\t")
		if ssid == "" {
			continue // hidden network
		}
		freq, _ := strconv.Atoi(strings.TrimSpace(fields[1]))
		dbm, _ := strconv.Atoi(strings.TrimSpace(fields[2]))
		bssid := strings.TrimSpace(fields[0])
		networks = append(networks, WifiNetwork{
			SSID:     ssid,
			BSSID:    bssid,
			Signal:   wpaSignalQuality(dbm),
			Security: wpaSecurity(fields[3]),
			Channel:  wpaFrequencyChannel(freq),
			Current:  currentBSSID != "" && strings.EqualFold(bssid, currentBSSID),
		})
	}
	return networks
}

// wpaSecurity turns wpa_cli's flag soup into the same vocabulary nmcli uses
// ("WPA1 WPA2", "WPA2 802.1X", "WEP", ...). An open network has no security.
func wpaSecurity(flags string) string {
	var modes []string
	if strings.Contains(flags, "WEP") {
		modes = append(modes, "WEP")
	}
	// Check WPA2/WPA3 first: "WPA2-PSK" also contains "WPA", but must not be
	// reported as WPA1.
	if strings.Contains(flags, "WPA-PSK") || strings.Contains(flags, "WPA-EAP") {
		modes = append(modes, "WPA1")
	}
	if strings.Contains(flags, "WPA2") {
		modes = append(modes, "WPA2")
	}
	if strings.Contains(flags, "WPA3") || strings.Contains(flags, "SAE") {
		modes = append(modes, "WPA3")
	}
	if strings.Contains(flags, "OWE") {
		modes = append(modes, "OWE")
	}
	if len(modes) == 0 {
		return ""
	}
	if strings.Contains(flags, "EAP") || strings.Contains(flags, "802.1X") {
		modes = append(modes, "802.1X")
	}
	return strings.Join(modes, " ")
}

// wpaFrequencyChannel maps a center frequency in MHz to its channel number.
func wpaFrequencyChannel(freq int) string {
	switch {
	case freq == 2484: // channel 14 is the one 2.4 GHz exception
		return "14"
	case freq >= 2412 && freq <= 2472:
		return strconv.Itoa((freq - 2407) / 5)
	case freq >= 5000 && freq < 5925:
		return strconv.Itoa((freq - 5000) / 5)
	case freq >= 5925 && freq <= 7125:
		return strconv.Itoa((freq - 5950) / 5)
	default:
		return ""
	}
}

// wpaSignalQuality converts wpa_cli's dBm level into the 0-100 percentage the
// Web UI and the nmcli parser both use. -100 dBm is unusable, -50 is perfect.
func wpaSignalQuality(dbm int) int {
	quality := 2 * (dbm + 100)
	if quality < 0 {
		return 0
	}
	if quality > 100 {
		return 100
	}
	return quality
}

// markWifiCurrent flags the row matching the associated BSSID.
func markWifiCurrent(networks []WifiNetwork, bssid string) []WifiNetwork {
	if bssid == "" {
		return networks
	}
	for i := range networks {
		networks[i].Current = strings.EqualFold(networks[i].BSSID, bssid)
	}
	return networks
}

// wpaResultSignature fingerprints a scan result list. wpa_supplicant updates
// its BSS table in one step when a scan completes, so a changed signature
// means the new scan has landed.
func wpaResultSignature(networks []WifiNetwork) string {
	var b strings.Builder
	for _, network := range networks {
		b.WriteString(network.BSSID)
		b.WriteByte('|')
		b.WriteString(network.SSID)
		b.WriteByte('|')
		b.WriteString(network.Channel)
		b.WriteByte('|')
		b.WriteString(strconv.Itoa(network.Signal))
		b.WriteByte('\n')
	}
	return b.String()
}
