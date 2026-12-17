//go:build windows

package netconf

import (
	"strings"
	"testing"
)

func TestWindowsAddRouteUsesNetToolStore(t *testing.T) {
	useTempRouteStore(t)
	recorder := &recordingRunner{}
	mgr := &windowsManager{mutate: recorder}
	route := Route{
		Destination: "192.168.122.0/24",
		Gateway:     "192.168.110.11",
		Interface:   "Wi-Fi",
		Metric:      25,
		Persist:     true,
	}
	if err := mgr.AddRoute(route); err != nil {
		t.Fatalf("add: %v", err)
	}
	if len(recorder.commands) != 1 {
		t.Fatalf("commands = %v", recorder.commands)
	}
	command := recorder.commands[0]
	if !strings.Contains(command, "-PolicyStore ActiveStore") {
		t.Errorf("route should be active: %s", command)
	}
	if strings.Contains(command, "PersistentStore") {
		t.Errorf("net-tool store must replace the Windows PersistentStore: %s", command)
	}
	saved, err := loadPersistedRoutes()
	if err != nil || len(saved) != 1 {
		t.Fatalf("saved = %+v, %v", saved, err)
	}

	if err := mgr.DeleteRoute(Route{
		Destination: "192.168.122.0/24",
		Gateway:     "192.168.110.11",
		Persist:     true,
	}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if len(recorder.commands) != 2 || !strings.Contains(recorder.commands[1], "Remove-NetRoute") {
		t.Fatalf("commands = %v", recorder.commands)
	}
	saved, _ = loadPersistedRoutes()
	if len(saved) != 0 {
		t.Fatalf("saved after delete = %+v", saved)
	}
}
