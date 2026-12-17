//go:build darwin

package netconf

import (
	"strings"
	"testing"
)

func TestDarwinAddRouteUsesNetToolStore(t *testing.T) {
	useTempRouteStore(t)
	recorder := &recordingRunner{}
	mgr := &darwinManager{mutate: recorder}
	route := Route{
		Destination: "192.168.122.0/24",
		Gateway:     "192.168.110.11",
		Interface:   "en0",
		Persist:     true,
	}
	if err := mgr.AddRoute(route); err != nil {
		t.Fatalf("add: %v", err)
	}
	if len(recorder.commands) != 1 || recorder.commands[0] != "route -n add -net 192.168.122.0/24 192.168.110.11 -ifscope en0" {
		t.Fatalf("commands = %v", recorder.commands)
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
	if len(recorder.commands) != 2 || !strings.HasPrefix(recorder.commands[1], "route -n delete -net ") {
		t.Fatalf("commands = %v", recorder.commands)
	}
	saved, _ = loadPersistedRoutes()
	if len(saved) != 0 {
		t.Fatalf("saved after delete = %+v", saved)
	}
}
