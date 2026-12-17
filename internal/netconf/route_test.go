package netconf

import "testing"

func TestNormalizeRoute(t *testing.T) {
	tests := []struct {
		name    string
		in      Route
		want    Route
		wantErr bool
	}{
		{
			name: "cidr via gateway",
			in:   Route{Destination: "192.168.122.0/24", Gateway: "192.168.110.11"},
			want: Route{Destination: "192.168.122.0/24", Gateway: "192.168.110.11"},
		},
		{
			name: "default route",
			in:   Route{Destination: "default", Gateway: "192.168.1.1"},
			want: Route{Destination: "default", Gateway: "192.168.1.1"},
		},
		{
			name: "bare address becomes host route",
			in:   Route{Destination: "10.1.2.3", Gateway: "10.0.0.1"},
			want: Route{Destination: "10.1.2.3/32", Gateway: "10.0.0.1"},
		},
		{
			name: "interface and metric are kept",
			in:   Route{Destination: "10.0.0.0/8", Gateway: "192.168.1.1", Interface: " en0 ", Metric: 42, Persist: true},
			want: Route{Destination: "10.0.0.0/8", Gateway: "192.168.1.1", Interface: "en0", Metric: 42, Persist: true},
		},
		{
			name: "canonicalizes host bits",
			in:   Route{Destination: "192.168.122.136/24", Gateway: "192.168.110.11"},
			want: Route{Destination: "192.168.122.0/24", Gateway: "192.168.110.11"},
		},
		{
			name:    "destination required",
			in:      Route{Gateway: "192.168.1.1"},
			wantErr: true,
		},
		{
			name:    "invalid destination",
			in:      Route{Destination: "not-a-net", Gateway: "192.168.1.1"},
			wantErr: true,
		},
		{
			name:    "gateway required",
			in:      Route{Destination: "10.0.0.0/8"},
			wantErr: true,
		},
		{
			name:    "gateway must be ipv4",
			in:      Route{Destination: "10.0.0.0/8", Gateway: "fe80::1"},
			wantErr: true,
		},
		{
			name:    "unspecified gateway rejected",
			in:      Route{Destination: "10.0.0.0/8", Gateway: "0.0.0.0"},
			wantErr: true,
		},
		{
			name:    "negative metric rejected",
			in:      Route{Destination: "10.0.0.0/8", Gateway: "192.168.1.1", Metric: -1},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NormalizeRoute(tt.in)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				if CodeOf(err) != CodeInvalidArgument {
					t.Fatalf("code = %s want %s", CodeOf(err), CodeInvalidArgument)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Fatalf("got %+v want %+v", got, tt.want)
			}
		})
	}
}

func TestParseIPRoutes(t *testing.T) {
	out := `[
		{"dst":"default","gateway":"192.168.110.1","dev":"wlx6c1ff78ac86f","metric":600,"protocol":"dhcp"},
		{"dst":"192.168.122.0/24","dev":"virbr0","protocol":"kernel"},
		{"dst":"10.1.0.0/16","gateway":"192.168.110.11","dev":"wlx6c1ff78ac86f","metric":10,"protocol":"boot"}
	]`
	routes := parseIPRoutes(out)
	if len(routes) != 3 {
		t.Fatalf("len = %d: %+v", len(routes), routes)
	}
	if routes[0].Destination != "default" || routes[0].Gateway != "192.168.110.1" ||
		routes[0].Source != "default" || routes[0].Metric != 600 {
		t.Errorf("default = %+v", routes[0])
	}
	if routes[1].Gateway != "" || routes[1].Source != "connected" || routes[1].Interface != "virbr0" {
		t.Errorf("connected = %+v", routes[1])
	}
	if routes[2].Source != "boot" || routes[2].Metric != 10 {
		t.Errorf("static = %+v", routes[2])
	}
}

func TestParseWindowsRoutes(t *testing.T) {
	out := `[{"DestinationPrefix":"0.0.0.0/0","NextHop":"192.168.1.1","InterfaceAlias":"Ethernet","RouteMetric":25,"Protocol":"Dhcp","Store":"ActiveStore"},` +
		`{"DestinationPrefix":"192.168.122.0/24","NextHop":"192.168.110.11","InterfaceAlias":"Wi-Fi","RouteMetric":1,"Protocol":"NetMgmt","Store":"PersistentStore"},` +
		`{"DestinationPrefix":"192.168.1.0/24","NextHop":"0.0.0.0","InterfaceAlias":"Ethernet","RouteMetric":256,"Protocol":"NetMgmt","Store":"ActiveStore"}]`
	routes := parseWindowsRoutes(out)
	if len(routes) != 3 {
		t.Fatalf("len = %d: %+v", len(routes), routes)
	}
	if routes[0].Destination != "default" || routes[0].Source != "default" || routes[0].Gateway != "192.168.1.1" {
		t.Errorf("default = %+v", routes[0])
	}
	if routes[1].Destination != "192.168.122.0/24" || !routes[1].Persist || routes[1].Source != "static" {
		t.Errorf("static = %+v", routes[1])
	}
	if routes[2].Gateway != "" || routes[2].Source != "connected" {
		t.Errorf("connected = %+v", routes[2])
	}
}

func TestParseDarwinRoutes(t *testing.T) {
	out := `Routing tables

Internet:
Destination        Gateway            Flags        Netif Expire
default            192.168.1.1        UGScg          en0
127                127.0.0.1          UCS            lo0
192.168.1          link#5             UCS            en0      !
10.0.0/8           192.168.1.1        UGSc           en0
`
	routes := parseDarwinRoutes(out)
	if len(routes) != 3 {
		t.Fatalf("len = %d: %+v", len(routes), routes)
	}
	if routes[0].Destination != "default" || routes[0].Gateway != "192.168.1.1" || routes[0].Source != "default" {
		t.Errorf("default = %+v", routes[0])
	}
	if routes[1].Gateway != "" || routes[1].Source != "connected" || routes[1].Interface != "en0" {
		t.Errorf("connected = %+v", routes[1])
	}
	if routes[2].Destination != "10.0.0/8" || routes[2].Gateway != "192.168.1.1" {
		t.Errorf("static = %+v", routes[2])
	}
}
