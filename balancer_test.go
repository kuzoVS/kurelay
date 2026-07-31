package main

import (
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

func testListener(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return listener
}
