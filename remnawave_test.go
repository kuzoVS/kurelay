package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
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
		RemnawaveNodes: map[string]string{first: "192.0.2.10", second: "node-two"},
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
