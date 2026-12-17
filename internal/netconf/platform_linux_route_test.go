//go:build linux

package netconf

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLinuxAddRoutePersistsAndDeleteRemoves(t *testing.T) {
	useTempRouteStore(t)
	recorder := &recordingRunner{}
	mgr := &linuxManager{query: &fakeRunner{}, mutate: recorder, hasNM: true}
	route := Route{
		Destination: "192.168.122.0/24",
		Gateway:     "192.168.110.11",
		Interface:   "wlan0",
		Metric:      50,
		Persist:     true,
	}
	if err := mgr.AddRoute(route); err != nil {
		t.Fatalf("add: %v", err)
	}
	wantAdd := "ip route add 192.168.122.0/24 via 192.168.110.11 dev wlan0 metric 50"
	if len(recorder.commands) != 1 || recorder.commands[0] != wantAdd {
		t.Fatalf("commands = %v", recorder.commands)
	}
	saved, err := loadPersistedRoutes()
	if err != nil || len(saved) != 1 {
		t.Fatalf("saved = %+v, %v", saved, err)
	}

	if err := mgr.DeleteRoute(Route{
		Destination: "192.168.122.0/24",
		Gateway:     "192.168.110.11",
	}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if len(recorder.commands) != 2 || recorder.commands[1] != "ip route del 192.168.122.0/24 via 192.168.110.11" {
		t.Fatalf("commands = %v", recorder.commands)
	}
	saved, _ = loadPersistedRoutes()
	if len(saved) != 0 {
		t.Fatalf("saved after delete = %+v", saved)
	}
}

func TestLinuxRoutesMarksPersisted(t *testing.T) {
	useTempRouteStore(t)
	if err := addPersistedRoute(Route{
		Destination: "192.168.122.0/24",
		Gateway:     "192.168.110.11",
		Interface:   "wlan0",
	}); err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{outputs: map[string]string{
		"ip -j -4 route show": `[{"dst":"192.168.122.0/24","gateway":"192.168.110.11","dev":"wlan0","metric":100,"protocol":"boot"},` +
			`{"dst":"default","gateway":"192.168.110.1","dev":"wlan0","protocol":"dhcp"}]`,
	}}
	mgr := &linuxManager{query: runner, mutate: &DryRunner{}, hasNM: true}

	routes, err := mgr.Routes()
	if err != nil {
		t.Fatalf("routes: %v", err)
	}
	if len(routes) != 2 {
		t.Fatalf("routes = %+v", routes)
	}
	if !routes[0].Persist {
		t.Errorf("saved route not marked: %+v", routes[0])
	}
	if routes[1].Persist {
		t.Errorf("default route marked persisted: %+v", routes[1])
	}
}

func TestLinuxAddRouteRollsBackWhenStoreFails(t *testing.T) {
	dir := t.TempDir()
	blocked := filepath.Join(dir, "blocked")
	if err := os.WriteFile(blocked, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(routeStoreEnv, filepath.Join(blocked, "routes.json"))

	recorder := &recordingRunner{}
	mgr := &linuxManager{query: &fakeRunner{}, mutate: recorder, hasNM: true}
	err := mgr.AddRoute(Route{
		Destination: "192.168.122.0/24",
		Gateway:     "192.168.110.11",
		Persist:     true,
	})
	if err == nil {
		t.Fatal("expected store failure")
	}
	if len(recorder.commands) != 2 || !strings.HasPrefix(recorder.commands[1], "ip route del ") {
		t.Fatalf("runtime route was not rolled back: %v", recorder.commands)
	}
}

func TestLinuxRoutePersistDryRunDoesNotTouchStore(t *testing.T) {
	useTempRouteStore(t)
	dry := &DryRunner{}
	mgr := &linuxManager{query: &fakeRunner{}, mutate: dry, hasNM: true}

	if err := mgr.AddRoute(Route{
		Destination: "192.168.122.0/24",
		Gateway:     "192.168.110.11",
		Persist:     true,
	}); err != nil {
		t.Fatalf("dry-run add: %v", err)
	}
	if len(dry.Commands) != 1 {
		t.Fatalf("commands = %v", dry.Commands)
	}
	saved, err := loadPersistedRoutes()
	if err != nil || len(saved) != 0 {
		t.Fatalf("dry run wrote the store: %+v, %v", saved, err)
	}

	if err := addPersistedRoute(Route{Destination: "10.0.0.0/8", Gateway: "192.168.110.11"}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.DeleteRoute(Route{Destination: "10.0.0.0/8", Gateway: "192.168.110.11"}); err != nil {
		t.Fatalf("dry-run delete: %v", err)
	}
	saved, _ = loadPersistedRoutes()
	if len(saved) != 1 {
		t.Fatalf("dry run removed the store entry: %+v", saved)
	}
}
