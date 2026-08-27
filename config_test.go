package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseEndpoint(t *testing.T) {
	host, port, err := parseEndpoint("127.0.0.1:19443")
	if err != nil || host != "127.0.0.1" || port != 19443 {
		t.Fatalf("unexpected endpoint: %s %d %v", host, port, err)
	}
	host, port, err = parseEndpoint("[::1]:9443")
	if err != nil || host != "::1" || port != 9443 {
		t.Fatalf("unexpected IPv6 endpoint: %s %d %v", host, port, err)
	}
}

func TestPortRangeValidation(t *testing.T) {
	start, end, err := parsePortRange("20000-20999")
	if err != nil || start != 20000 || end != 20999 {
		t.Fatalf("unexpected range: %d %d %v", start, end, err)
	}
	for _, value := range []string{"20000", "30000-20000", "0-20"} {
		if _, _, err := parsePortRange(value); err == nil {
			t.Fatalf("accepted invalid range %q", value)
		}
	}
}

func TestRelayRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relay.json")
	want := Relay{Name: "nl", EntryHost: "192.0.2.10", ControlPort: 20000, ListenHost: "127.77.0.2", ListenPort: 19443, TargetHost: "127.0.0.1", TargetPort: 9443, AuthToken: strings.Repeat("x", 48), ProxyProtocol: true}
	if err := atomicJSON(path, want, 0o600); err != nil {
		t.Fatal(err)
	}
	var got Relay
	if err := loadJSON(path, &got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestFRPConfigsDisableTCPMux(t *testing.T) {
	root := t.TempDir()
	paths := Paths{Base: filepath.Join(root, "etc"), Units: filepath.Join(root, "units")}
	if err := paths.ensure(); err != nil {
		t.Fatal(err)
	}
	if err := mkdir(paths.Units); err != nil {
		t.Fatal(err)
	}
	m := newManager(paths)
	relay := Relay{Name: "nl", EntryHost: "192.0.2.10", ControlPort: 20000, ListenHost: "127.77.0.2", ListenPort: 19443, TargetHost: "127.0.0.1", TargetPort: 9443, AuthToken: strings.Repeat("s", 48), ProxyProtocol: true}
	route := EntryRoute{Name: "nl", ListenHost: "127.77.0.2", ListenPort: 19443, ControlPort: 20000, AuthToken: relay.AuthToken}
	if err := m.writeFRPCConfig(relay); err != nil {
		t.Fatal(err)
	}
	if err := m.writeFRPSConfig(route); err != nil {
		t.Fatal(err)
	}
	client := mustRead(t, paths.frpcConfig("nl"))
	server := mustRead(t, paths.frpsConfig("nl"))
	for _, content := range []string{client, server} {
		if !strings.Contains(content, "transport.tcpMux = false") {
			t.Fatal("tcpMux was not disabled")
		}
		if !strings.Contains(content, `log.level = "warn"`) {
			t.Fatal("FRP high-volume info logging was not disabled")
		}
	}
	if !strings.Contains(client, "transport.tls.enable = true") || !strings.Contains(server, "transport.tls.force = true") {
		t.Fatal("FRP transport TLS was not enforced")
	}
	if !strings.Contains(client, "transport.poolCount = 128") {
		t.Fatal("FRP client connection pool was not configured")
	}
	if !strings.Contains(client, "transport.dialServerKeepalive = 30") || !strings.Contains(server, "transport.tcpKeepalive = 30") {
		t.Fatal("FRP TCP keepalive was not configured")
	}
	if !strings.Contains(client, `healthCheck.type = "tcp"`) || !strings.Contains(client, "healthCheck.maxFailed = 3") {
		t.Fatal("FRP backend health check was not configured")
	}
	if !strings.Contains(server, "transport.maxPoolCount = 10000") {
		t.Fatal("FRP server connection pool limit was not configured")
	}
	if !strings.Contains(client, "localPort = 9443") || !strings.Contains(client, "remotePort = 19443") {
		t.Fatal("client mapping is missing")
	}
	if !strings.Contains(client, `transport.proxyProtocolVersion = "v2"`) {
		t.Fatal("PROXY protocol v2 was not enabled")
	}
	if !strings.Contains(server, `proxyBindAddr = "127.77.0.2"`) {
		t.Fatal("server loopback bind is missing")
	}
	relay.Name = "plain"
	relay.ProxyProtocol = false
	if err := m.writeFRPCConfig(relay); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(mustRead(t, paths.frpcConfig("plain")), "proxyProtocolVersion") {
		t.Fatal("PROXY protocol was enabled by default")
	}
}

func TestLoopbackCandidates(t *testing.T) {
	values, err := loopbackCandidates("127.77.0.0/29")
	if err != nil {
		t.Fatal(err)
	}
	if len(values) != 5 || values[0] != "127.77.0.2" || values[4] != "127.77.0.6" {
		t.Fatalf("unexpected candidates: %v", values)
	}
	if _, err := loopbackCandidates("10.0.0.0/24"); err == nil {
		t.Fatal("accepted non-loopback pool")
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
func mkdir(path string) error { return os.MkdirAll(path, 0o700) }
