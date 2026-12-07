package prober

import (
	"context"
	"daed-next/internal/model"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestPublicSubTwoMillisecondsIsNotHealthy(t *testing.T) {
	if r := recordLatency(Result{Method: "tls"}, 1900*time.Microsecond, false); r.Alive || r.Status != "suspect" {
		t.Fatal(r)
	}
	if r := recordLatency(Result{}, 300*time.Microsecond, true); !r.Alive || r.LatencyMs != 0 {
		t.Fatal(r)
	}
}
func TestNativeHTTPProbe(t *testing.T) {
	var id string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/capabilities":
			w.Write([]byte(`{"resources":{"probes":{"available":true}}}`))
		case strings.HasPrefix(r.URL.Path, "/api/v1/nodes/"):
			id = strings.TrimPrefix(r.URL.Path, "/api/v1/nodes/")
			w.Write([]byte(`{"id":"` + id + `"}`))
		case r.URL.Path == "/api/v1/probes":
			w.WriteHeader(202)
			w.Write([]byte(`{"operation_id":"op"}`))
		case r.URL.Path == "/api/v1/operations/op":
			w.Write([]byte(`{"status":"succeeded","result":{"results":[{"member_id":"` + id + `","kind":"http","state":"healthy","latency_ms":79.4}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("DAESTUDIO_DAE_API_ADDR", strings.TrimPrefix(server.URL, "http://"))
	res := ProbeNodes(context.Background(), []model.Node{{ID: "a", URI: "test"}}, time.Second, 256)
	if len(res) != 1 || !res[0].Alive || res[0].Method != "http" || res[0].LatencyMs != 79 {
		t.Fatal(res)
	}
}

func TestManualNodeProbeAddressPolicy(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name          string
		host          string
		allowReserved bool
		wantErr       bool
	}{
		{"manual tailscale CGNAT", "100.123.219.68", true, false},
		{"subscription CGNAT", "100.123.219.68", false, true},
		{"manual private", "192.168.50.2", true, false},
		{"subscription private", "192.168.50.2", false, true},
		{"manual loopback still blocked", "127.0.0.1", true, true},
		{"manual ipv6 loopback still blocked", "::1", true, true},
		{"manual multicast still blocked", "224.0.0.1", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := resolvePublicProbeIPs(ctx, tc.host, tc.allowReserved)
			if (err != nil) != tc.wantErr {
				t.Fatalf("host=%s allowReserved=%v err=%v wantErr=%v", tc.host, tc.allowReserved, err, tc.wantErr)
			}
		})
	}
}

func TestIsLocalProbeAddress(t *testing.T) {
	cases := []struct {
		addr string
		want bool
	}{
		{"192.168.50.2", true},
		{"10.0.0.1", true},
		{"172.16.0.1", true},
		{"100.101.1.2", true},
		{"100.64.0.1", true},
		{"fd7a:115c:a1e0::1", true},
		{"169.254.1.1", true},
		{"1.1.1.1", false},
		{"18.183.254.89", false},
		{"2606:4700::1111", false},
	}
	for _, tc := range cases {
		if got := isLocalProbeAddress(netip.MustParseAddr(tc.addr)); got != tc.want {
			t.Errorf("isLocalProbeAddress(%s)=%v want %v", tc.addr, got, tc.want)
		}
	}
	// Local targets must not trip the <2ms transparent-proxy heuristic.
	if r := recordLatency(Result{Method: "tcp"}, 500*time.Microsecond, isLocalProbeAddress(netip.MustParseAddr("100.101.1.2"))); !r.Alive || r.Status != "ok" {
		t.Fatalf("local fast probe should be ok, got %+v", r)
	}
	if r := recordLatency(Result{Method: "tcp"}, 500*time.Microsecond, isLocalProbeAddress(netip.MustParseAddr("1.1.1.1"))); r.Alive || r.Status != "suspect" {
		t.Fatalf("public fast probe should be suspect, got %+v", r)
	}
}
