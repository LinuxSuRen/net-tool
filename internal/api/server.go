// Package api exposes the netconf manager and hosts manager over a small
// REST surface used by the embedded Web UI. Responses use {"data": ...} and
// {"error": {"code": ..., "message": ...}} envelopes; codes are stable so
// the frontend can map them to friendly wording.
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/LinuxSuRen/net-tool/internal/netconf"
)

// Version metadata, wired from -ldflags at release time.
var (
	Version = "dev"
	Commit  = "none"
)

// Server wires the platform manager to HTTP.
type Server struct {
	mgr     netconf.Manager
	hosts   netconf.HostsManager
	wifiPwd netconf.WifiPasswordBackend
	auditor *netconf.PasswordAuditor
	mux     *http.ServeMux
}

// New builds the API server. webFS is the embedded frontend (may be nil in
// tests).
func New(mgr netconf.Manager, hosts netconf.HostsManager, webFS fs.FS) *Server {
	s := &Server{mgr: mgr, hosts: hosts, mux: http.NewServeMux()}
	// Password recovery is optional: a manager that cannot safely read or try
	// credentials simply leaves these endpoints reporting unsupported.
	if backend, ok := mgr.(netconf.WifiPasswordBackend); ok {
		s.wifiPwd = backend
		s.auditor = netconf.NewPasswordAuditor(backend)
	}
	s.routes(webFS)
	return s
}

func (s *Server) routes(webFS fs.FS) {
	m := s.mux
	m.HandleFunc("GET /api/version", s.handleVersion)
	m.HandleFunc("GET /api/interfaces", s.handleInterfaces)
	m.HandleFunc("GET /api/interfaces/{name}", s.handleInterface)
	m.HandleFunc("POST /api/interfaces/{name}/ip", s.handleSetIP)
	m.HandleFunc("POST /api/interfaces/{name}/dns", s.handleSetDNS)
	m.HandleFunc("GET /api/wifi", s.handleWifiScan)
	m.HandleFunc("GET /api/wifi/stream", s.handleWifiStream)
	m.HandleFunc("GET /api/wifi/radio", s.handleWifiRadioGet)
	m.HandleFunc("POST /api/wifi/radio", s.handleWifiRadioSet)
	m.HandleFunc("POST /api/wifi/connect", s.handleWifiConnect)
	m.HandleFunc("DELETE /api/wifi/connect", s.handleWifiDisconnect)
	m.HandleFunc("GET /api/wifi/saved-password", s.handleWifiSavedPassword)
	m.HandleFunc("POST /api/wifi/password-candidates", s.handleWifiPasswordCandidates)
	m.HandleFunc("POST /api/wifi/password-audit", s.handleWifiPasswordAuditStart)
	m.HandleFunc("GET /api/wifi/password-audit/{id}", s.handleWifiPasswordAuditGet)
	m.HandleFunc("DELETE /api/wifi/password-audit/{id}", s.handleWifiPasswordAuditCancel)
	m.HandleFunc("POST /api/wifi/ap", s.handleWifiAPStart)
	m.HandleFunc("DELETE /api/wifi/ap", s.handleWifiAPStop)
	m.HandleFunc("GET /api/hosts", s.handleHostsList)
	m.HandleFunc("POST /api/hosts", s.handleHostsAdd)
	m.HandleFunc("DELETE /api/hosts/{hostname}", s.handleHostsRemove)
	m.HandleFunc("GET /api/routes", s.handleRoutesList)
	m.HandleFunc("POST /api/routes", s.handleRouteAdd)
	m.HandleFunc("DELETE /api/routes", s.handleRouteDelete)
	m.HandleFunc("GET /api/proxy", s.handleProxyGet)
	m.HandleFunc("PUT /api/proxy", s.handleProxySet)
	if webFS != nil {
		m.Handle("GET /", spaHandler(webFS))
	}
}

// Handler returns the full handler (API + embedded UI).
func (s *Server) Handler() http.Handler { return s.mux }

func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	writeData(w, http.StatusOK, map[string]any{
		"version":      Version,
		"commit":       Commit,
		"os":           runtime.GOOS,
		"arch":         runtime.GOARCH,
		"capabilities": s.mgr.Capabilities(),
	})
}

func (s *Server) handleInterfaces(w http.ResponseWriter, r *http.Request) {
	ifaces, err := s.mgr.Interfaces()
	if err != nil {
		writeError(w, err)
		return
	}
	writeData(w, http.StatusOK, ifaces)
}

func (s *Server) handleInterface(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	ifaces, err := s.mgr.Interfaces()
	if err != nil {
		writeError(w, err)
		return
	}
	for _, iface := range ifaces {
		if strings.EqualFold(iface.Name, name) {
			writeData(w, http.StatusOK, iface)
			return
		}
	}
	writeError(w, &netconf.Error{Code: netconf.CodeNotFound,
		Err: fmt.Errorf("interface %s not found", name)})
}

func (s *Server) handleSetIP(w http.ResponseWriter, r *http.Request) {
	var cfg netconf.IPConfig
	if err := decodeBody(r, &cfg); err != nil {
		writeError(w, err)
		return
	}
	if err := s.mgr.SetIP(r.PathValue("name"), cfg); err != nil {
		writeError(w, err)
		return
	}
	writeData(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleSetDNS(w http.ResponseWriter, r *http.Request) {
	var cfg netconf.DNSConfig
	if err := decodeBody(r, &cfg); err != nil {
		writeError(w, err)
		return
	}
	if err := s.mgr.SetDNS(r.PathValue("name"), cfg); err != nil {
		writeError(w, err)
		return
	}
	writeData(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleRoutesList returns the IPv4 routing table, including the default
// route, so the UI can show how specific subnets are currently reached.
func (s *Server) handleRoutesList(w http.ResponseWriter, r *http.Request) {
	routes, err := s.mgr.Routes()
	if err != nil {
		writeError(w, err)
		return
	}
	writeData(w, http.StatusOK, routes)
}

// handleRouteAdd adds one route (destination CIDR + gateway). Validation and
// canonicalization happen in the netconf layer so every entry point behaves
// the same.
func (s *Server) handleRouteAdd(w http.ResponseWriter, r *http.Request) {
	var route netconf.Route
	if err := decodeBody(r, &route); err != nil {
		writeError(w, err)
		return
	}
	if err := s.mgr.AddRoute(route); err != nil {
		writeRouteError(w, "add", err)
		return
	}
	writeData(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleRouteDelete removes a route identified by destination and, when
// given, gateway; persist selects the persistent store on backends that
// support it.
func (s *Server) handleRouteDelete(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	route := netconf.Route{
		Destination: q.Get("destination"),
		Gateway:     q.Get("gateway"),
		Persist:     q.Get("persist") == "true" || q.Get("persist") == "1",
	}
	if err := s.mgr.DeleteRoute(route); err != nil {
		writeRouteError(w, "delete", err)
		return
	}
	writeData(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleWifiScan(w http.ResponseWriter, r *http.Request) {
	// ?interface= scopes the scan to one wireless adapter when the machine
	// has more than one; omitted, the platform default is used.
	nets, err := s.mgr.ScanWifi(r.URL.Query().Get("interface"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeData(w, http.StatusOK, nets)
}

// handleWifiStream sends scan snapshots over SSE so the browser can update
// only the Wi-Fi table without reloading the page.
func (s *Server) handleWifiStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming is not supported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	iface := r.URL.Query().Get("interface")

	send := func() {
		nets, err := s.mgr.ScanWifi(iface)
		if err != nil {
			payload, _ := json.Marshal(map[string]any{
				"code": netconf.CodeOf(err), "message": err.Error(),
			})
			fmt.Fprintf(w, "event: error\ndata: %s\n\n", payload)
		} else if payload, err := json.Marshal(nets); err == nil {
			fmt.Fprintf(w, "event: wifi\ndata: %s\n\n", payload)
		}
		flusher.Flush()
	}

	send()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			send()
		}
	}
}

func (s *Server) handleWifiRadioGet(w http.ResponseWriter, r *http.Request) {
	state, err := s.mgr.WifiRadio()
	if err != nil {
		writeError(w, err)
		return
	}
	writeData(w, http.StatusOK, state)
}

func (s *Server) handleWifiRadioSet(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeError(w, err)
		return
	}
	if body.Enabled == nil {
		writeError(w, &netconf.Error{Code: netconf.CodeInvalidArgument,
			Err: errors.New("enabled is required")})
		return
	}
	if err := s.mgr.SetWifiRadio(*body.Enabled); err != nil {
		writeError(w, err)
		return
	}
	writeData(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleWifiConnect(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Interface string `json:"interface"`
		SSID      string `json:"ssid"`
		Password  string `json:"password"`
		Attempts  int    `json:"attempts"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeError(w, err)
		return
	}
	if body.SSID == "" {
		writeError(w, &netconf.Error{Code: netconf.CodeInvalidArgument,
			Err: errors.New("ssid is required")})
		return
	}
	opts := netconf.WifiConnectOptions{
		Password: body.Password,
		Attempts: body.Attempts,
	}
	if err := s.mgr.ConnectWifi(body.Interface, body.SSID, opts); err != nil {
		writeError(w, err)
		return
	}
	writeData(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleWifiDisconnect(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.DisconnectWifi(r.URL.Query().Get("interface")); err != nil {
		writeError(w, err)
		return
	}
	writeData(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleWifiAPStart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Interface string `json:"interface"`
		SSID      string `json:"ssid"`
		Password  string `json:"password"`
		Channel   int    `json:"channel"`
		Band      string `json:"band"`
		Gateway   string `json:"gateway"`
		ConnName  string `json:"conn_name"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeError(w, err)
		return
	}
	if body.SSID == "" {
		writeError(w, &netconf.Error{Code: netconf.CodeInvalidArgument,
			Err: errors.New("ssid is required")})
		return
	}
	opts := netconf.WifiAPOptions{
		Channel:  body.Channel,
		Band:     body.Band,
		Gateway:  body.Gateway,
		ConnName: body.ConnName,
	}
	if err := s.mgr.StartWifiAP(body.Interface, body.SSID, body.Password, opts); err != nil {
		writeError(w, err)
		return
	}
	writeData(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleWifiAPStop(w http.ResponseWriter, r *http.Request) {
	conn := r.URL.Query().Get("name")
	if err := s.mgr.StopWifiAP(netconf.WifiAPOptions{ConnName: conn}); err != nil {
		writeError(w, err)
		return
	}
	writeData(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleHostsList(w http.ResponseWriter, r *http.Request) {
	entries, err := s.hosts.Entries()
	if err != nil {
		writeError(w, err)
		return
	}
	writeData(w, http.StatusOK, entries)
}

func (s *Server) handleHostsAdd(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IP       string `json:"ip"`
		Hostname string `json:"hostname"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeError(w, err)
		return
	}
	if err := s.hosts.Add(body.IP, body.Hostname); err != nil {
		writeError(w, err)
		return
	}
	writeData(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleHostsRemove(w http.ResponseWriter, r *http.Request) {
	if err := s.hosts.Remove(r.PathValue("hostname")); err != nil {
		writeError(w, err)
		return
	}
	writeData(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleProxyGet(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.mgr.Proxy(r.URL.Query().Get("interface"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeData(w, http.StatusOK, cfg)
}

func (s *Server) handleProxySet(w http.ResponseWriter, r *http.Request) {
	var cfg netconf.ProxyConfig
	if err := decodeBody(r, &cfg); err != nil {
		writeError(w, err)
		return
	}
	if err := s.mgr.SetProxy(r.URL.Query().Get("interface"), cfg); err != nil {
		writeError(w, err)
		return
	}
	writeData(w, http.StatusOK, map[string]bool{"ok": true})
}
