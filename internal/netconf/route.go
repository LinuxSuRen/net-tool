package netconf

import (
	"fmt"
	"net"
	"strings"
)

// NormalizeRoute validates and canonicalizes a route before it is handed to
// a platform backend. Destination must be an IPv4 CIDR (or a bare address,
// normalized to /32) and Gateway must be a usable IPv4 next hop; Metric must
// not be negative. The returned Route has trimmed fields and a canonical
// destination, so the same input always produces the same os command.
func NormalizeRoute(r Route) (Route, error) {
	dest := strings.TrimSpace(r.Destination)
	if dest == "" {
		return Route{}, newError(CodeInvalidArgument, "destination is required")
	}
	if dest != "default" {
		normalized, err := normalizeDestination(dest)
		if err != nil {
			return Route{}, err
		}
		dest = normalized
	}

	gateway := strings.TrimSpace(r.Gateway)
	if gateway == "" {
		return Route{}, newError(CodeInvalidArgument, "gateway is required")
	}
	ip := net.ParseIP(gateway)
	if ip == nil || ip.To4() == nil {
		return Route{}, newError(CodeInvalidArgument, "gateway %q is not an IPv4 address", gateway)
	}
	if ip.IsUnspecified() {
		return Route{}, newError(CodeInvalidArgument, "gateway must not be 0.0.0.0")
	}
	if r.Metric < 0 {
		return Route{}, newError(CodeInvalidArgument, "metric must not be negative")
	}

	return Route{
		Destination: dest,
		Gateway:     ip.String(),
		Interface:   strings.TrimSpace(r.Interface),
		Metric:      r.Metric,
		Persist:     r.Persist,
	}, nil
}

// normalizeDestination turns a bare IPv4 address into a /32 CIDR and
// validates a CIDR, returning its canonical form.
func normalizeDestination(dest string) (string, error) {
	if strings.Contains(dest, "/") {
		ip, ipnet, err := net.ParseCIDR(dest)
		if err != nil || ip.To4() == nil {
			return "", newError(CodeInvalidArgument, "destination %q is not an IPv4 CIDR", dest)
		}
		return ipnet.String(), nil
	}
	ip := net.ParseIP(dest)
	if ip == nil || ip.To4() == nil {
		return "", newError(CodeInvalidArgument, "destination %q is not an IPv4 address or CIDR", dest)
	}
	return fmt.Sprintf("%s/32", ip.To4().String()), nil
}
