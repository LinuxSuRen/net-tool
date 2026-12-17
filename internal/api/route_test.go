package api

import (
	"net/http"
	"testing"
)

func TestRoutesEndpoints(t *testing.T) {
	srv, mgr, _ := newTestServer(t)

	rec, body := doJSON(t, srv, http.MethodGet, "/api/routes", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list code = %d body = %v", rec.Code, body)
	}
	if data, ok := body["data"].([]any); !ok || len(data) != 1 {
		t.Fatalf("data = %v", body["data"])
	}

	rec, body = doJSON(t, srv, http.MethodPost, "/api/routes",
		`{"destination":"192.168.122.0/24","gateway":"192.168.110.11","persist":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("add code = %d body = %v", rec.Code, body)
	}
	if mgr.addedRoute.Destination != "192.168.122.0/24" || mgr.addedRoute.Gateway != "192.168.110.11" || !mgr.addedRoute.Persist {
		t.Errorf("addedRoute = %+v", mgr.addedRoute)
	}

	rec, body = doJSON(t, srv, http.MethodPost, "/api/routes", `{not json`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad json code = %d body = %v", rec.Code, body)
	}

	rec, body = doJSON(t, srv, http.MethodDelete,
		"/api/routes?destination=192.168.122.0/24&gateway=192.168.110.11&persist=true", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("delete code = %d body = %v", rec.Code, body)
	}
	if mgr.deletedRoute.Destination != "192.168.122.0/24" || !mgr.deletedRoute.Persist {
		t.Errorf("deletedRoute = %+v", mgr.deletedRoute)
	}
}
