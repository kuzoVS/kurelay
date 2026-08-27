package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"net"
	"testing"
)

func TestBalancerValidation(t *testing.T) {
	valid := Balancer{Name: "eu-pool", ListenHost: "0.0.0.0", ListenPort: 25570, Backends: []string{"127.77.0.2:19443", "127.77.0.3:19443"}, DialTimeout: 3}
	if err := valid.validate(); err != nil {
		t.Fatal(err)
	}
	invalid := valid
	invalid.Backends = invalid.Backends[:1]
	if err := invalid.validate(); err == nil {
		t.Fatal("accepted a balancer with one backend")
	}
	invalid = valid
	invalid.Backends = []string{valid.Backends[0], valid.Backends[0]}
	if err := invalid.validate(); err == nil {
		t.Fatal("accepted duplicate backends")
	}
}

func TestRoundRobinOrderAndFailover(t *testing.T) {
	first := testListener(t)
	defer first.Close()
	second := testListener(t)
	defer second.Close()
	router := newBackendRouter(Balancer{Policy: "round-robin", Backends: []string{first.Addr().String(), second.Addr().String()}, DialTimeout: 1})
	for index, want := range []string{first.Addr().String(), second.Addr().String(), first.Addr().String()} {
		connection, got, err := router.dial()
		if err != nil {
			t.Fatalf("dial %d: %v", index, err)
		}
		_ = connection.Close()
		if got != want {
			t.Fatalf("dial %d selected %s, want %s", index, got, want)
		}
	}

	failedAddress := first.Addr().String()
	_ = first.Close()
	router.next = 0
	connection, got, err := router.dial()
	if err != nil {
		t.Fatal(err)
	}
	_ = connection.Close()
	if got == failedAddress || got != second.Addr().String() {
		t.Fatalf("failover selected %s", got)
	}
}

func TestSmoothWeightedRoundRobin(t *testing.T) {
	first, second := "127.0.0.1:10001", "127.0.0.1:10002"
	router := newBackendRouter(Balancer{
		Policy: "weighted-round-robin", Backends: []string{first, second},
		Weights: map[string]int{first: 3, second: 1}, DialTimeout: 1,
	})
	counts := map[string]int{}
	for range 8 {
		order := router.order()
		counts[order[0]]++
	}
	if counts[first] != 6 || counts[second] != 2 {
		t.Fatalf("unexpected weighted distribution: %v", counts)
	}

	router = newBackendRouter(Balancer{
		Policy: "weighted-round-robin", Backends: []string{first, second},
		Weights: map[string]int{first: 0, second: 10}, DialTimeout: 1,
	})
	if got := router.order(); len(got) != 1 || got[0] != second {
		t.Fatalf("disabled backend was selected: %v", got)
	}
}

func TestPriorityRouterAlwaysStartsWithFirstBackend(t *testing.T) {
	first := testListener(t)
	defer first.Close()
	second := testListener(t)
	defer second.Close()
	router := newBackendRouter(Balancer{
		Policy: "priority", Backends: []string{first.Addr().String(), second.Addr().String()},
		Weights: map[string]int{first.Addr().String(): 1, second.Addr().String(): 1}, DialTimeout: 1,
	})
	for index := 0; index < 10; index++ {
		connection, selected, err := router.dial()
		if err != nil {
			t.Fatal(err)
		}
		_ = connection.Close()
		if selected != first.Addr().String() {
			t.Fatalf("priority router selected %s, want %s", selected, first.Addr())
		}
	}
}

func TestBackendRouterHotUpdate(t *testing.T) {
	first, second := "127.0.0.1:10001", "127.0.0.1:10002"
	router := newBackendRouter(Balancer{
		Policy: "priority", Backends: []string{first, second},
		Weights: map[string]int{first: 1, second: 1}, DialTimeout: 1,
	})
	if got := router.order(); got[0] != first {
		t.Fatalf("initial priority is %v", got)
	}
	router.update(Balancer{
		Policy: "priority", Backends: []string{second, first},
		Weights: map[string]int{first: 1, second: 1}, DialTimeout: 2,
	})
	if got := router.order(); got[0] != second {
		t.Fatalf("reloaded priority is %v", got)
	}
}

func TestFailureLoggingIsRateLimited(t *testing.T) {
	for _, value := range []uint64{1, 5, 100, 200} {
		if !shouldLogFailure(value) {
			t.Fatalf("failure %d should be logged", value)
		}
	}
	for _, value := range []uint64{6, 99, 101} {
		if shouldLogFailure(value) {
			t.Fatalf("failure %d should be rate limited", value)
		}
	}
}

func TestBackendCircuitBreakerPrefersHealthyFallback(t *testing.T) {
	first, second := "127.0.0.1:10001", "127.0.0.1:10002"
	router := newBackendRouter(Balancer{
		Policy: "priority", Backends: []string{first, second},
		Weights: map[string]int{first: 1, second: 1}, DialTimeout: 1,
	})
	router.markDialResult(first, errors.New("unreachable"))
	if got := router.order(); len(got) != 2 || got[0] != second || got[1] != first {
		t.Fatalf("circuit breaker order is %v", got)
	}
	router.markDialResult(first, nil)
	if got := router.order(); got[0] != first {
		t.Fatalf("recovered backend order is %v", got)
	}
}

func TestProxyV2HeaderCarriesClientAddress(t *testing.T) {
	var output bytes.Buffer
	source := &net.TCPAddr{IP: net.ParseIP("198.51.100.27"), Port: 54321}
	target := &net.TCPAddr{IP: net.ParseIP("192.0.2.10"), Port: 25570}
	if err := writeProxyV2Header(&output, source, target); err != nil {
		t.Fatal(err)
	}
	header := output.Bytes()
	if len(header) != 28 || !bytes.Equal(header[:12], []byte("\r\n\r\n\x00\r\nQUIT\n")) {
		t.Fatalf("invalid PROXY v2 header: %x", header)
	}
	if header[12] != 0x21 || header[13] != 0x11 || binary.BigEndian.Uint16(header[14:16]) != 12 {
		t.Fatalf("invalid PROXY v2 metadata: %x", header[12:16])
	}
	if !net.IP(header[16:20]).Equal(source.IP) || !net.IP(header[20:24]).Equal(target.IP) {
		t.Fatalf("invalid PROXY v2 addresses: %v %v", net.IP(header[16:20]), net.IP(header[20:24]))
	}
	if binary.BigEndian.Uint16(header[24:26]) != uint16(source.Port) || binary.BigEndian.Uint16(header[26:28]) != uint16(target.Port) {
		t.Fatalf("invalid PROXY v2 ports: %x", header[24:28])
	}
}

func testListener(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return listener
}
