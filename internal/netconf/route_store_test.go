package netconf

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func useTempRouteStore(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "routes.json")
	t.Setenv(routeStoreEnv, path)
	return path
}

// recordingRunner is a non-dry Runner: mutations are recorded but the
// platform code still treats the manager as a real one, so persistence runs.
type recordingRunner struct {
	commands []string
}

func (r *recordingRunner) Run(name string, args ...string) (string, error) {
	r.commands = append(r.commands, name+" "+strings.Join(args, " "))
	return "", nil
}

func TestRouteStoreAddUpdateAndRemove(t *testing.T) {
	useTempRouteStore(t)

	first := Route{Destination: "192.168.122.0/24", Gateway: "192.168.110.11", Interface: "wlan0", Metric: 50, Persist: true}
	if err := addPersistedRoute(first); err != nil {
		t.Fatalf("add: %v", err)
	}
	routes, err := loadPersistedRoutes()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(routes) != 1 {
		t.Fatalf("routes = %+v", routes)
	}
	if routes[0].Destination != "192.168.122.0/24" || routes[0].Gateway != "192.168.110.11" ||
		routes[0].Interface != "wlan0" || routes[0].Metric != 50 {
		t.Errorf("stored = %+v", routes[0])
	}
	if routes[0].Persist {
		t.Error("Persist is runtime state and must not be persisted in the store")
	}

	// Same destination/gateway/interface with a new metric updates the entry.
	second := first
	second.Metric = 100
	if err := addPersistedRoute(second); err != nil {
		t.Fatalf("update: %v", err)
	}
	routes, _ = loadPersistedRoutes()
	if len(routes) != 1 || routes[0].Metric != 100 {
		t.Fatalf("update => %+v", routes)
	}

	// A different destination appends.
	if err := addPersistedRoute(Route{Destination: "10.0.0.0/8", Gateway: "192.168.110.11"}); err != nil {
		t.Fatalf("add second: %v", err)
	}
	routes, _ = loadPersistedRoutes()
	if len(routes) != 2 {
		t.Fatalf("routes = %+v", routes)
	}

	if err := removePersistedRoute(Route{Destination: "192.168.122.0/24", Gateway: "192.168.110.11"}); err != nil {
		t.Fatalf("remove: %v", err)
	}
	routes, _ = loadPersistedRoutes()
	if len(routes) != 1 || routes[0].Destination != "10.0.0.0/8" {
		t.Fatalf("after remove = %+v", routes)
	}

	// Removing a destination without a gateway drops every hop for it.
	if err := removePersistedRoute(Route{Destination: "10.0.0.0/8"}); err != nil {
		t.Fatalf("remove all: %v", err)
	}
	routes, _ = loadPersistedRoutes()
	if len(routes) != 0 {
		t.Fatalf("after remove all = %+v", routes)
	}
}

func TestRouteStoreMissingAndMalformed(t *testing.T) {
	path := useTempRouteStore(t)
	routes, err := loadPersistedRoutes()
	if err != nil || len(routes) != 0 {
		t.Fatalf("missing store = %+v, %v", routes, err)
	}

	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadPersistedRoutes(); err == nil {
		t.Fatal("malformed store must fail")
	} else if CodeOf(err) != CodeCommandFailed {
		t.Fatalf("code = %s", CodeOf(err))
	}
}

func TestMarkPersistedRoutes(t *testing.T) {
	useTempRouteStore(t)
	if err := addPersistedRoute(Route{Destination: "10.0.0.0/8", Gateway: "192.168.1.1", Interface: "en0"}); err != nil {
		t.Fatal(err)
	}

	// macOS prints shorthand destinations such as 10.0.0/8; matching is
	// canonical, not textual.
	live := []Route{
		{Destination: "10.0.0/8", Gateway: "192.168.1.1", Interface: "en0"},
		{Destination: "192.168.1.0/24", Gateway: "192.168.1.1", Interface: "en0"},
		{Destination: "default", Gateway: "192.168.1.1"},
	}
	marked := markPersistedRoutes(live)
	if !marked[0].Persist {
		t.Errorf("persisted route not marked: %+v", marked[0])
	}
	if marked[1].Persist || marked[2].Persist {
		t.Errorf("unrelated routes marked: %+v", marked)
	}
}

func TestApplyPersistedRoutes(t *testing.T) {
	useTempRouteStore(t)
	if err := addPersistedRoute(Route{Destination: "192.168.122.0/24", Gateway: "192.168.110.11", Interface: "wlan0"}); err != nil {
		t.Fatal(err)
	}
	if err := addPersistedRoute(Route{Destination: "10.1.0.0/16", Gateway: "192.168.110.11"}); err != nil {
		t.Fatal(err)
	}

	applier := &fakeRouteApplier{routes: []Route{
		{Destination: "192.168.122.0/24", Gateway: "192.168.110.11", Interface: "wlan0"},
	}}
	restored, err := ApplyPersistedRoutes(applier)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if restored != 1 {
		t.Errorf("restored = %d, want 1", restored)
	}
	if len(applier.added) != 1 || applier.added[0].Destination != "10.1.0.0/16" {
		t.Fatalf("added = %+v", applier.added)
	}
	if applier.added[0].Persist {
		t.Error("restored routes must be added as runtime routes, not persisted again")
	}
}

func TestApplyPersistedRoutesReportsFailures(t *testing.T) {
	useTempRouteStore(t)
	if err := addPersistedRoute(Route{Destination: "10.1.0.0/16", Gateway: "192.168.110.11"}); err != nil {
		t.Fatal(err)
	}
	applier := &fakeRouteApplier{failDestination: "10.1.0.0/16"}
	restored, err := ApplyPersistedRoutes(applier)
	if err == nil || !strings.Contains(err.Error(), "10.1.0.0/16") {
		t.Fatalf("err = %v", err)
	}
	if restored != 0 {
		t.Errorf("restored = %d", restored)
	}
}

type fakeRouteApplier struct {
	routes          []Route
	added           []Route
	failDestination string
}

func (f *fakeRouteApplier) Routes() ([]Route, error) { return f.routes, nil }

func (f *fakeRouteApplier) AddRoute(route Route) error {
	if route.Destination == f.failDestination {
		return newError(CodeCommandFailed, "cannot add %s", route.Destination)
	}
	f.added = append(f.added, route)
	return nil
}
