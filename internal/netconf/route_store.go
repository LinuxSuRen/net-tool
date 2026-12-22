package netconf

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
)

// routeStoreEnv overrides the persisted-route file. Tests and packaging use
// it; the default is a system path so a root service and the CLI share it.
const routeStoreEnv = "NET_TOOL_ROUTES_FILE"

// routeStoreMu serialises read-modify-write cycles inside one process. The
// file itself is replaced atomically, so concurrent readers never see a
// partial document.
var routeStoreMu sync.Mutex

// routeStorePath is the net-tool-owned route file. It is deliberately not a
// NetworkManager profile, netplan YAML or Windows PersistentStore: net-tool
// replays the file itself when serve starts, which works the same way on
// every supported platform.
func routeStorePath() string {
	if path := strings.TrimSpace(os.Getenv(routeStoreEnv)); path != "" {
		return path
	}
	if runtime.GOOS == "windows" {
		base := strings.TrimSpace(os.Getenv("ProgramData"))
		if base == "" {
			base = `C:\ProgramData`
		}
		return filepath.Join(base, "net-tool", "routes.json")
	}
	return "/etc/net-tool/routes.json"
}

// storedRoute is the on-disk shape; Persist/Source are runtime-only flags and
// are intentionally not stored.
type storedRoute struct {
	Destination string `json:"destination"`
	Gateway     string `json:"gateway,omitempty"`
	Interface   string `json:"interface,omitempty"`
	Metric      int    `json:"metric,omitempty"`
}

type storedRouteFile struct {
	Version int           `json:"version"`
	Routes  []storedRoute `json:"routes"`
}

// RouteApplier is the subset of Manager needed to restore persisted routes.
// Manager satisfies it; tests can use a tiny fake.
type RouteApplier interface {
	Routes() ([]Route, error)
	AddRoute(route Route) error
}

// loadPersistedRoutes reads and validates the route store. A missing file is
// an empty store, not an error.
func loadPersistedRoutes() ([]Route, error) {
	path := routeStorePath()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, routeStoreError("read", path, err)
	}
	var file storedRouteFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, newError(CodeCommandFailed, "parse route store %s: %v", path, err)
	}
	routes := make([]Route, 0, len(file.Routes))
	for _, stored := range file.Routes {
		route, err := NormalizeRoute(Route{
			Destination: stored.Destination,
			Gateway:     stored.Gateway,
			Interface:   stored.Interface,
			Metric:      stored.Metric,
		})
		if err != nil {
			return nil, newError(CodeCommandFailed,
				"invalid persisted route %s via %s in %s: %v",
				stored.Destination, stored.Gateway, path, err)
		}
		routes = append(routes, route)
	}
	return routes, nil
}

// savePersistedRoutes replaces the store atomically, sorting and deduplicating
// entries by destination/gateway/interface so repeated adds converge.
func savePersistedRoutes(routes []Route) error {
	path := routeStorePath()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return routeStoreError("create", dir, err)
	}

	seen := map[string]bool{}
	stored := make([]storedRoute, 0, len(routes))
	for _, route := range routes {
		normalized, err := NormalizeRoute(route)
		if err != nil {
			return err
		}
		key := routeStoreKey(normalized)
		if seen[key] {
			continue
		}
		seen[key] = true
		stored = append(stored, storedRoute{
			Destination: normalized.Destination,
			Gateway:     normalized.Gateway,
			Interface:   normalized.Interface,
			Metric:      normalized.Metric,
		})
	}
	sort.Slice(stored, func(i, j int) bool {
		return routeStoreKey(Route{
			Destination: stored[i].Destination,
			Gateway:     stored[i].Gateway,
			Interface:   stored[i].Interface,
		}) < routeStoreKey(Route{
			Destination: stored[j].Destination,
			Gateway:     stored[j].Gateway,
			Interface:   stored[j].Interface,
		})
	})

	payload, err := json.MarshalIndent(storedRouteFile{Version: 1, Routes: stored}, "", "  ")
	if err != nil {
		return newError(CodeCommandFailed, "encode route store: %v", err)
	}
	payload = append(payload, '\n')

	tmp, err := os.CreateTemp(dir, ".routes-*.tmp")
	if err != nil {
		return routeStoreError("create temporary", dir, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return routeStoreError("secure", tmpName, err)
	}
	if _, err := tmp.Write(payload); err != nil {
		tmp.Close()
		return routeStoreError("write", tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return routeStoreError("sync", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return routeStoreError("close", tmpName, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return routeStoreError("replace", path, err)
	}
	return nil
}

// addPersistedRoute upserts one route. The key ignores the metric so changing
// the hop count updates the saved entry instead of duplicating it.
func addPersistedRoute(route Route) error {
	route, err := NormalizeRoute(route)
	if err != nil {
		return err
	}
	route.Persist = false
	route.Source = ""

	routeStoreMu.Lock()
	defer routeStoreMu.Unlock()

	routes, err := loadPersistedRoutes()
	if err != nil {
		return err
	}
	key := routeStoreKey(route)
	updated := false
	for i := range routes {
		if routeStoreKey(routes[i]) == key {
			routes[i] = route
			updated = true
			break
		}
	}
	if !updated {
		routes = append(routes, route)
	}
	return savePersistedRoutes(routes)
}

// removePersistedRoute drops matching saved routes. A missing gateway removes
// every entry for the destination; a missing file is a successful no-op.
func removePersistedRoute(route Route) error {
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
	}
	gateway := strings.TrimSpace(route.Gateway)
	if gateway != "" {
		ip := net.ParseIP(gateway)
		if ip == nil || ip.To4() == nil {
			return newError(CodeInvalidArgument, "gateway %q is not an IPv4 address", gateway)
		}
		gateway = ip.To4().String()
	}
	destKey := canonicalRouteDestination(dest)

	routeStoreMu.Lock()
	defer routeStoreMu.Unlock()

	routes, err := loadPersistedRoutes()
	if err != nil {
		return err
	}
	kept := routes[:0]
	removed := false
	for _, saved := range routes {
		if canonicalRouteDestination(saved.Destination) == destKey &&
			(gateway == "" || canonicalRouteGateway(saved.Gateway) == gateway) {
			removed = true
			continue
		}
		kept = append(kept, saved)
	}
	if !removed {
		return nil
	}
	return savePersistedRoutes(kept)
}

// markPersistedRoutes flags the routes that are also in net-tool's store.
// Native OS persistence is intentionally ignored: the store is the single
// source of truth for net-tool-managed routes.
func markPersistedRoutes(routes []Route) []Route {
	for i := range routes {
		routes[i].Persist = false
	}
	persisted, err := loadPersistedRoutes()
	if err != nil {
		return routes
	}
	for i := range routes {
		for _, saved := range persisted {
			if routeMatches(routes[i], saved) {
				routes[i].Persist = true
				break
			}
		}
	}
	return routes
}

// ApplyPersistedRoutes compares the saved routes with the live routing table
// and adds the missing ones. It is called when serve starts; existing routes
// are left untouched.
func ApplyPersistedRoutes(mgr RouteApplier) (int, error) {
	persisted, err := loadPersistedRoutes()
	if err != nil {
		return 0, err
	}
	if len(persisted) == 0 {
		return 0, nil
	}
	current, err := mgr.Routes()
	if err != nil {
		return 0, err
	}

	restored := 0
	var errs []error
	for _, route := range persisted {
		if routeInList(current, route) {
			continue
		}
		route.Persist = false
		if err := mgr.AddRoute(route); err != nil {
			errs = append(errs, fmt.Errorf("%s via %s: %w", route.Destination, route.Gateway, err))
			continue
		}
		restored++
	}
	return restored, errors.Join(errs...)
}

func routeInList(routes []Route, want Route) bool {
	for _, route := range routes {
		if routeMatches(route, want) {
			return true
		}
	}
	return false
}

// routeMatches compares the identity of two routes. Metric is ignored because
// the OS may choose its own default; interface only matters when both sides
// name one.
func routeMatches(a, b Route) bool {
	if canonicalRouteDestination(a.Destination) != canonicalRouteDestination(b.Destination) {
		return false
	}
	if canonicalRouteGateway(a.Gateway) != canonicalRouteGateway(b.Gateway) {
		return false
	}
	ai, bi := strings.TrimSpace(a.Interface), strings.TrimSpace(b.Interface)
	if ai != "" && bi != "" && ai != bi {
		return false
	}
	return true
}

// routeStoreKey identifies an entry independently of its metric.
func routeStoreKey(route Route) string {
	return canonicalRouteDestination(route.Destination) + "|" +
		canonicalRouteGateway(route.Gateway) + "|" + strings.TrimSpace(route.Interface)
}

func canonicalRouteDestination(dest string) string {
	dest = strings.TrimSpace(dest)
	if dest == "" || dest == "default" {
		return dest
	}
	if dest == "0.0.0.0/0" {
		return "default"
	}
	if normalized, err := normalizeDestination(dest); err == nil {
		return normalized
	}
	// macOS netstat prints shorthand prefixes such as "10.0.0/8" or
	// "192.168.1"; expand the missing octets so those rows still match the
	// canonical CIDR saved in the store.
	ipPart, prefixPart, hasSlash := strings.Cut(dest, "/")
	parts := strings.Split(ipPart, ".")
	if len(parts) == 0 || len(parts) > 4 {
		return dest
	}
	for i, part := range parts {
		value, err := parseOctet(part)
		if err != nil {
			return dest
		}
		parts[i] = fmt.Sprintf("%d", value)
	}
	for len(parts) < 4 {
		parts = append(parts, "0")
	}
	if !hasSlash {
		switch len(strings.Split(ipPart, ".")) {
		case 1:
			prefixPart = "8"
		case 2:
			prefixPart = "16"
		case 3:
			prefixPart = "24"
		default:
			prefixPart = "32"
		}
	}
	if _, ipnet, err := net.ParseCIDR(strings.Join(parts, ".") + "/" + prefixPart); err == nil {
		return ipnet.String()
	}
	return dest
}

func parseOctet(part string) (int, error) {
	if part == "" {
		return 0, fmt.Errorf("empty octet")
	}
	value := 0
	for _, r := range part {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("invalid octet")
		}
		value = value*10 + int(r-'0')
	}
	if value > 255 {
		return 0, fmt.Errorf("octet out of range")
	}
	return value, nil
}

func canonicalRouteGateway(gateway string) string {
	gateway = strings.TrimSpace(gateway)
	if gateway == "" {
		return ""
	}
	if ip := net.ParseIP(gateway); ip != nil && ip.To4() != nil {
		return ip.To4().String()
	}
	return gateway
}

func routeStoreError(action, path string, err error) error {
	code := CodeCommandFailed
	if errors.Is(err, os.ErrPermission) {
		code = CodePermissionDenied
	}
	return newError(code, "%s route store %s: %v", action, path, err)
}

// isDryRunner reports whether mutations are being recorded instead of run.
// Persistence must follow the same rule: --dry-run never touches the store.
func isDryRunner(r Runner) bool {
	_, ok := r.(*DryRunner)
	return ok
}
