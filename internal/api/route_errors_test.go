package api

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/LinuxSuRen/net-tool/internal/netconf"
)

func TestRedactRouteError(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		wantCode string
		hidden   []string
		contains string
	}{
		{
			name: "linux permission denied",
			err: &netconf.Error{Code: netconf.CodeCommandFailed,
				Err: errors.New("ip route add 192.0.2.0/24 via 192.0.2.1: RTNETLINK answers: Operation not permitted")},
			wantCode: netconf.CodePermissionDenied,
			hidden:   []string{"ip route", "Operation not permitted", "RTNETLINK"},
			contains: "privileges",
		},
		{
			name: "windows access denied",
			err: &netconf.Error{Code: netconf.CodeCommandFailed,
				Err: errors.New("powershell New-NetRoute: Access is denied")},
			wantCode: netconf.CodePermissionDenied,
			hidden:   []string{"powershell", "New-NetRoute", "Access is denied"},
			contains: "privileges",
		},
		{
			name: "store permission error",
			err: &netconf.Error{Code: netconf.CodePermissionDenied,
				Err: errors.New("write route store /etc/net-tool/routes.json: permission denied")},
			wantCode: netconf.CodePermissionDenied,
			hidden:   []string{"/etc/net-tool", "routes.json", "permission denied"},
			contains: "privileges",
		},
		{
			name: "other command failure",
			err: &netconf.Error{Code: netconf.CodeCommandFailed,
				Err: errors.New("ip route add 192.0.2.0/24 via 192.0.2.1: Network is unreachable")},
			wantCode: netconf.CodeCommandFailed,
			hidden:   []string{"ip route", "Network is unreachable"},
			contains: "connectivity",
		},
		{
			name:     "validation stays intact",
			err:      &netconf.Error{Code: netconf.CodeInvalidArgument, Err: errors.New("destination is required")},
			wantCode: netconf.CodeInvalidArgument,
			contains: "destination is required",
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			got := redactRouteError(tt.err)
			if code := netconf.CodeOf(got); code != tt.wantCode {
				t.Fatalf("code = %s, want %s", code, tt.wantCode)
			}
			message := got.Error()
			if !strings.Contains(message, tt.contains) {
				t.Errorf("message %q does not contain %q", message, tt.contains)
			}
			for _, hidden := range tt.hidden {
				if strings.Contains(message, hidden) {
					t.Errorf("message %q leaked %q", message, hidden)
				}
			}
		})
	}
}

func TestRouteAddPermissionErrorIsRedacted(t *testing.T) {
	srv, mgr, _ := newTestServer(t)
	mgr.addRouteErr = &netconf.Error{Code: netconf.CodeCommandFailed,
		Err: errors.New("ip route add 192.0.2.0/24 via 192.0.2.1 dev wlan0: RTNETLINK answers: Operation not permitted")}

	rec, body := doJSON(t, srv, http.MethodPost, "/api/routes",
		`{"destination":"192.0.2.0/24","gateway":"192.0.2.1","interface":"wlan0"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("code = %d body = %v", rec.Code, body)
	}
	errBody, ok := body["error"].(map[string]any)
	if !ok {
		t.Fatalf("error body = %v", body)
	}
	if errBody["code"] != netconf.CodePermissionDenied {
		t.Errorf("code = %v", errBody["code"])
	}
	message, _ := errBody["message"].(string)
	for _, leaked := range []string{"ip route", "Operation not permitted", "RTNETLINK", "wlan0"} {
		if strings.Contains(message, leaked) {
			t.Errorf("message %q leaked %q", message, leaked)
		}
	}
}
