//go:build linux

package netconf

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

// wpaCtrlDirs are the directories wpa_supplicant uses for its control
// sockets. netplan and most distributions use the first one; /var/run is an
// alias for /run on current systems but kept for older images.
var wpaCtrlDirs = []string{"/run/wpa_supplicant", "/var/run/wpa_supplicant"}

// sysClassNet is the netdev class directory. It is a variable so tests can
// point it at a fake tree instead of the host's real adapters.
var sysClassNet = "/sys/class/net"

const (
	// wpaCommandTimeout bounds every control-interface exchange. A wedged
	// daemon must not turn an HTTP request into an indefinite hang.
	wpaCommandTimeout = 2 * time.Second
	// wpaReplyLimit is larger than any BSS table wpa_supplicant sends in one
	// datagram (a few KB for dozens of networks).
	wpaReplyLimit = 64 * 1024
)

// errWpaScanBusy means a scan requested by someone else is still running; the
// caller can keep reading the table instead of treating it as a failure.
var errWpaScanBusy = errors.New("wpa_supplicant scan already running")

// wpaClientSeq makes every control connection use a distinct abstract name.
var wpaClientSeq atomic.Uint64

// wpaScanner talks to wpa_supplicant's control interface directly. It is the
// fallback for Linux systems where wpa_supplicant manages the adapter but
// NetworkManager is not installed (netplan + systemd-networkd servers, for
// example), where nmcli simply does not exist.
//
// The control protocol is deliberately used in-process instead of shelling out
// to wpa_cli: wpa_cli creates its client socket under /tmp, which a service
// with PrivateTmp=yes cannot share with wpa_supplicant, so every command would
// hang forever waiting for a reply the daemon could never deliver.
type wpaScanner struct {
	dirs    []string
	poll    time.Duration // how often to look for the finished scan
	settle  time.Duration // give up waiting for a change after this long
	request func(path, command string) (string, error)
}

func newWpaScanner() *wpaScanner {
	return &wpaScanner{
		dirs:    wpaCtrlDirs,
		poll:    200 * time.Millisecond,
		settle:  3 * time.Second,
		request: wpaRequest,
	}
}

// available reports whether an adapter has a live control socket.
func (w *wpaScanner) available() bool {
	for _, name := range wifiInterfaceNames() {
		if _, err := w.controlPath(name); err == nil {
			return true
		}
	}
	return false
}

// wifiInterfaceNames lists wireless adapters from sysfs. This is more
// reliable than guessing from the interface name prefix and needs no helper
// binary.
func wifiInterfaceNames() []string {
	entries, err := os.ReadDir(sysClassNet)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		dir := filepath.Join(sysClassNet, entry.Name())
		if _, err := os.Stat(filepath.Join(dir, "wireless")); err == nil {
			names = append(names, entry.Name())
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, "phy80211")); err == nil {
			names = append(names, entry.Name())
		}
	}
	return names
}

// controlPath finds the control socket owning iface.
func (w *wpaScanner) controlPath(iface string) (string, error) {
	dirs := w.dirs
	if len(dirs) == 0 {
		dirs = wpaCtrlDirs
	}
	for _, dir := range dirs {
		path := filepath.Join(dir, iface)
		if _, err := os.Stat(path); err == nil {
			return path, nil
		}
	}
	return "", newError(CodeUnsupported,
		"no wpa_supplicant control interface for %s (is wpa_supplicant running for this adapter?)", iface)
}

// send issues one control command and turns wpa_supplicant's FAIL replies
// into errors. Command replies are plain text; the SCAN request is the only
// one whose "FAIL-BUSY" answer is not fatal.
func (w *wpaScanner) send(path, command string) (string, error) {
	reply, err := w.request(path, command)
	if err != nil {
		return "", err
	}
	first := strings.SplitN(strings.TrimRight(reply, "\n"), "\n", 2)[0]
	switch {
	case first == "FAIL-BUSY":
		return "", errWpaScanBusy
	case strings.HasPrefix(first, "FAIL"):
		return "", newError(CodeCommandFailed, "wpa_supplicant rejected %s: %s", command, first)
	case first == "UNKNOWN COMMAND":
		return "", newError(CodeCommandFailed, "wpa_supplicant does not support %s", command)
	}
	return reply, nil
}

// status returns `STATUS` as a key/value map.
func (w *wpaScanner) status(iface string) (map[string]string, error) {
	path, err := w.controlPath(iface)
	if err != nil {
		return nil, err
	}
	out, err := w.send(path, "STATUS")
	if err != nil {
		return nil, err
	}
	return parseWPAStatus(out), nil
}

// ssid returns the SSID this adapter is associated with, or "" when it is
// not connected. Failures are not fatal: the caller only fills a label.
func (w *wpaScanner) ssid(iface string) string {
	status, err := w.status(iface)
	if err != nil || status["wpa_state"] != "COMPLETED" {
		return ""
	}
	return status["ssid"]
}

// scan triggers a fresh scan on iface and waits for wpa_supplicant to publish
// the new BSS table. The SCAN command returns immediately (it only means the
// request was accepted), so the table is polled until it changes or the settle
// time expires; the latter keeps an unchanged list from delaying every refresh.
func (w *wpaScanner) scan(iface string) ([]WifiNetwork, error) {
	path, err := w.controlPath(iface)
	if err != nil {
		return nil, err
	}

	currentBSSID := ""
	if status, err := w.status(iface); err == nil && status["wpa_state"] == "COMPLETED" {
		currentBSSID = status["bssid"]
	}

	before, beforeErr := w.results(path)
	beforeSig := wpaResultSignature(before)

	if _, err := w.send(path, "SCAN"); err != nil && !errors.Is(err, errWpaScanBusy) {
		return nil, err
	}

	poll := w.poll
	if poll <= 0 {
		poll = 200 * time.Millisecond
	}
	settle := w.settle
	if settle <= 0 {
		settle = 3 * time.Second
	}
	deadline := time.Now().Add(settle)

	var lastErr error
	last := before
	for {
		time.Sleep(poll)
		if networks, err := w.results(path); err != nil {
			lastErr = err
		} else {
			last, lastErr = networks, nil
			if wpaResultSignature(networks) != beforeSig {
				return markWifiCurrent(networks, currentBSSID), nil
			}
		}
		if !time.Now().Before(deadline) {
			if last == nil && lastErr != nil {
				return nil, lastErr
			}
			if last == nil && beforeErr != nil {
				return nil, beforeErr
			}
			return markWifiCurrent(last, currentBSSID), nil
		}
	}
}

// results returns the cached BSS table of a control socket.
func (w *wpaScanner) results(path string) ([]WifiNetwork, error) {
	out, err := w.send(path, "SCAN_RESULTS")
	if err != nil {
		return nil, err
	}
	return parseWPAScanResults(out, ""), nil
}

// scanWifiWPA scans every wireless adapter through wpa_supplicant and merges
// the results. One broken control interface must not hide the networks seen
// by another adapter, so only a total failure is an error.
func (m *linuxManager) scanWifiWPA() ([]WifiNetwork, error) {
	names := wifiInterfaceNames()
	if len(names) == 0 {
		return nil, newError(CodeNotFound,
			"no Wi-Fi interface found; plug in an adapter and check `net-tool list`")
	}

	networks := make([]WifiNetwork, 0)
	seen := map[string]int{}
	var firstErr error
	scanned := 0
	for _, name := range names {
		found, err := m.wpa.scan(name)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		scanned++
		for _, network := range found {
			key := strings.ToLower(network.BSSID) + "|" + network.SSID
			if idx, ok := seen[key]; ok {
				// Another adapter may be the associated one; keep its flag.
				if network.Current {
					networks[idx].Current = true
				}
				continue
			}
			seen[key] = len(networks)
			networks = append(networks, network)
		}
	}
	if scanned == 0 && firstErr != nil {
		return nil, firstErr
	}
	return networks, nil
}

// wpaRequest sends one command over an abstract UNIX datagram socket and
// returns the daemon's reply. The abstract address needs no filesystem entry,
// so it keeps working inside a service's private /tmp; an unbound socket
// would never receive the reply because it has no address to answer to.
func wpaRequest(path, command string) (string, error) {
	local := &net.UnixAddr{
		Name: fmt.Sprintf("@net-tool-%d-%d", os.Getpid(), wpaClientSeq.Add(1)),
		Net:  "unixgram",
	}
	conn, err := net.DialUnix("unixgram", local, &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		return "", newError(CodeCommandFailed, "connect to wpa_supplicant %s: %v", path, err)
	}
	defer conn.Close()

	if err := conn.SetDeadline(time.Now().Add(wpaCommandTimeout)); err != nil {
		return "", newError(CodeCommandFailed, "set wpa_supplicant deadline: %v", err)
	}
	// No trailing newline: wpa_supplicant matches some commands exactly and
	// answers "UNKNOWN COMMAND" to "SCAN\n".
	if _, err := conn.Write([]byte(command)); err != nil {
		return "", newError(CodeCommandFailed, "send %s to wpa_supplicant: %v", command, err)
	}
	buf := make([]byte, wpaReplyLimit)
	n, err := conn.Read(buf)
	if err != nil {
		return "", newError(CodeCommandFailed, "wpa_supplicant %s did not answer %s: %v", path, command, err)
	}
	return string(buf[:n]), nil
}
