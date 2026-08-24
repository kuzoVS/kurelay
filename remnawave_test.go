package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestFetchRemnawaveNodesAuthAndCustomPath(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/secret/api/nodes" {
			t.Fatalf("unexpected path: %s", request.URL.Path)
		}
		if request.Header.Get("Authorization") != "Bearer panel-token" {
			t.Fatal("missing bearer token")
		}
		if request.Header.Get("X-Api-Key") != "caddy-key" {
			t.Fatal("missing Caddy API key")
		}
		_ = json.NewEncoder(w).Encode(remnawaveNodesResponse{Response: []RemnawaveNode{{UUID: "node-1", Name: "nl", Address: "nl.example.com", IsConnected: true, UsersOnline: 42}}})
	}))
	defer server.Close()
	previous := remnawaveHTTPClient
	remnawaveHTTPClient = server.Client()
	defer func() { remnawaveHTTPClient = previous }()

	nodes, err := fetchRemnawaveNodes(RemnawaveConfig{BaseURL: server.URL + "/secret/api", Token: "panel-token", CaddyAPIKey: "caddy-key"})
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 1 || nodes[0].UsersOnline != 42 {
		t.Fatalf("unexpected nodes: %#v", nodes)
	}
}

func TestCapacityWeight(t *testing.T) {
	for _, test := range []struct{ online, capacity, want int }{
		{0, 1000, 100},
		{250, 1000, 75},
		{999, 1000, 1},
		{1000, 1000, 1},
		{1200, 1000, 1},
	} {
		if got := capacityWeight(test.online, test.capacity); got != test.want {
			t.Fatalf("capacityWeight(%d, %d) = %d, want %d", test.online, test.capacity, got, test.want)
		}
	}
}

func TestParsePingLatency(t *testing.T) {
	for _, test := range []struct {
		output string
		want   time.Duration
	}{
		{"64 bytes: time=12.4 ms", 12400 * time.Microsecond},
		{"64 bytes: time=12,4 ms", 12400 * time.Microsecond},
		{"64 bytes: time<1 ms", time.Millisecond},
	} {
		got, err := parsePingLatency([]byte(test.output))
		if err != nil {
			t.Fatal(err)
		}
		if got != test.want {
			t.Fatalf("parsePingLatency(%q) = %s, want %s", test.output, got, test.want)
		}
	}
}

func TestLatencyOrderingHasFiveMillisecondHysteresis(t *testing.T) {
	left := remnawaveBackendState{latency: 20 * time.Millisecond}
	right := remnawaveBackendState{latency: 24 * time.Millisecond}
	if latencyStateLess(left, right) {
		t.Fatal("latency difference inside hysteresis changed order")
	}
	right.latency = 26 * time.Millisecond
	if !latencyStateLess(left, right) {
		t.Fatal("meaningfully lower latency did not change order")
	}
}

func TestRemnawaveDryRunOnlyUsesConfiguredBackends(t *testing.T) {
	root := t.TempDir()
	paths := Paths{Base: filepath.Join(root, "etc"), Units: filepath.Join(root, "units")}
	if err := paths.ensure(); err != nil {
		t.Fatal(err)
	}
	m := newManager(paths)
	first, second := "127.77.0.2:19443", "127.77.0.3:19443"
	balancer := Balancer{
		Name: "pool", ListenHost: "0.0.0.0", ListenPort: 25570,
		Backends: []string{first, second}, DialTimeout: 3,
		Policy: "weighted-round-robin", Weights: map[string]int{first: 1, second: 1},
		RemnawaveManaged: true, UserCapacity: 1000,
		RemnawaveSelection: "capacity",
		RemnawaveNodes:     map[string]string{first: "192.0.2.10", second: "node-two"},
	}
	if err := atomicJSON(paths.balancer("pool"), balancer, 0o600); err != nil {
		t.Fatal(err)
	}
	nodes := []RemnawaveNode{
		{UUID: "one", Name: "node-one", Address: "192.0.2.10", IsConnected: true, UsersOnline: 250},
		{UUID: "two", Name: "node-two", Address: "198.51.100.20", IsConnected: false, UsersOnline: 10},
		{UUID: "ignored", Name: "not-in-relay", Address: "203.0.113.30", IsConnected: true},
	}
	report, err := m.syncRemnawaveBalancer("pool", nodes, true)
	if err != nil {
		t.Fatal(err)
	}
	if !report.Changed || report.IgnoredNodes != 1 || len(report.Items) != 2 {
		t.Fatalf("unexpected report: %#v", report)
	}
	if report.Items[0].Weight != 75 || report.Items[1].Weight != 0 {
		t.Fatalf("unexpected weights: %#v", report.Items)
	}
	loaded, err := m.loadBalancer("pool")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Weights[first] != 1 || loaded.Weights[second] != 1 {
		t.Fatal("dry-run changed persisted weights")
	}
}

func TestRemnawaveLatencyFirstOrdersByCapacityThenRTT(t *testing.T) {
	root := t.TempDir()
	paths := Paths{Base: filepath.Join(root, "etc"), Units: filepath.Join(root, "units")}
	if err := paths.ensure(); err != nil {
		t.Fatal(err)
	}
	m := newManager(paths)
	first, second, full := "127.77.0.2:19443", "127.77.0.3:19443", "127.77.0.4:19443"
	balancer := Balancer{
		Name: "pool", ListenHost: "0.0.0.0", ListenPort: 25570,
		Backends: []string{first, second, full}, DialTimeout: 3,
		Policy: "weighted-round-robin", Weights: map[string]int{first: 10, second: 10, full: 10},
		RemnawaveManaged: true, UserCapacity: 1000,
		RemnawaveNodes: map[string]string{first: "slow", second: "fast", full: "full"},
	}
	if err := atomicJSON(paths.balancer("pool"), balancer, 0o600); err != nil {
		t.Fatal(err)
	}
	previous := latencyProbe
	latencyProbe = func(_ context.Context, address string) (time.Duration, error) {
		return map[string]time.Duration{
			"slow.example": 80 * time.Millisecond,
			"fast.example": 20 * time.Millisecond,
			"full.example": 5 * time.Millisecond,
		}[address], nil
	}
	defer func() { latencyProbe = previous }()

	nodes := []RemnawaveNode{
		{UUID: "one", Name: "slow", Address: "slow.example", IsConnected: true, UsersOnline: 100},
		{UUID: "two", Name: "fast", Address: "fast.example", IsConnected: true, UsersOnline: 200},
		{UUID: "three", Name: "full", Address: "full.example", IsConnected: true, UsersOnline: 1000},
	}
	report, err := m.syncRemnawaveBalancer("pool", nodes, true)
	if err != nil {
		t.Fatal(err)
	}
	if !report.Changed || len(report.Items) != 3 {
		t.Fatalf("unexpected report: %#v", report)
	}
	if report.Items[0].Backend != second || report.Items[0].LatencyMS != 20 || report.Items[0].Priority != 1 {
		t.Fatalf("fast available backend is not first: %#v", report.Items)
	}
	if report.Items[1].Backend != first || report.Items[2].Backend != full {
		t.Fatalf("unexpected priority order: %#v", report.Items)
	}
}
