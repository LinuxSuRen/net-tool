package api

import (
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/LinuxSuRen/net-tool/internal/netconf"
)

// writeRouteError logs the technical cause and sends a redacted, actionable
// error to the client. Route commands embed the full ip/PowerShell invocation
// and stderr; those details belong in the service log, not in the UI.
func writeRouteError(w http.ResponseWriter, action string, err error) {
	if err == nil {
		return
	}
	code := netconf.CodeOf(err)
	if code == netconf.CodeCommandFailed || code == netconf.CodePermissionDenied {
		log.Printf("net-tool route %s failed: %v", action, err)
	}
	writeError(w, redactRouteError(err))
}

func redactRouteError(err error) error {
	if err == nil {
		return nil
	}
	code := netconf.CodeOf(err)
	switch code {
	case netconf.CodePermissionDenied:
		return routePermissionError()
	case netconf.CodeCommandFailed:
		if looksLikePermissionDenial(err.Error()) {
			return routePermissionError()
		}
		return &netconf.Error{Code: netconf.CodeCommandFailed,
			Err: errors.New("the system rejected the route change; check the destination, gateway, interface and connectivity")}
	default:
		// Validation and not-found errors are safe and useful as-is.
		return err
	}
}

func routePermissionError() error {
	return &netconf.Error{Code: netconf.CodePermissionDenied,
		Err: errors.New("changing the system route table requires administrator/root privileges")}
}

func looksLikePermissionDenial(message string) bool {
	message = strings.ToLower(message)
	for _, marker := range []string{
		"operation not permitted",
		"permission denied",
		"access is denied",
		"access denied",
		"requires elevation",
		"not authorized",
		"拒绝访问",
		"权限不足",
		"操作不允许",
		"无权限",
	} {
		if strings.Contains(message, strings.ToLower(marker)) {
			return true
		}
	}
	return false
}
