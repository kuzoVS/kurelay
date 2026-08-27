package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"sort"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const kuzrelayBinary = "/usr/local/bin/kuzrelay"

func balancerUnitName(name string) string { return "kuzrelay-balance-" + name + ".service" }

func (m *Manager) loadBalancer(name string) (Balancer, error) {
	var balancer Balancer
	if err := loadJSON(m.paths.balancer(name), &balancer); err != nil {
		if os.IsNotExist(err) {
			return balancer, fmt.Errorf("balancer not found: %s", name)
		}
		return balancer, err
	}
	return balancer, balancer.validate()
}

func (m *Manager) balancers() ([]Balancer, error) {
	return jsonFiles(m.paths.balancers(), func(b Balancer) error { return b.validate() })
}

func balancerUnit(b Balancer) string {
	return fmt.Sprintf(`[Unit]
Description=KuzRelay round-robin balancer %s
After=network-online.target
Wants=network-online.target
StartLimitIntervalSec=0

[Service]
Type=simple
ExecStart=%s balance-serve %s
Restart=always
RestartSec=2
LimitNOFILE=1048576
NoNewPrivileges=yes
PrivateTmp=yes
ProtectHome=yes
ProtectSystem=strict

[Install]
WantedBy=multi-user.target
`, b.Name, kuzrelayBinary, b.Name)
}

func (m *Manager) addBalancer(b Balancer, replace bool) error {
	if err := b.validate(); err != nil {
		return err
	}
	return withFileLock(m.paths.allocationLock(), func() error {
		existing, existingErr := m.loadBalancer(b.Name)
		if existingErr == nil && !replace {
			return fmt.Errorf("balancer already exists: %s; use --replace", b.Name)
		}
		balancers, err := m.balancers()
		if err != nil {
			return err
		}
		for _, candidate := range balancers {
			if candidate.Name != b.Name && candidate.listen() == b.listen() {
				return fmt.Errorf("listener %s is already allocated to balancer %s", b.listen(), candidate.Name)
			}
		}
		entries, err := m.entries()
		if err != nil {
			return err
		}
		for _, route := range entries {
			if route.listen() == b.listen() {
				return fmt.Errorf("listener %s is already allocated to entry route %s", b.listen(), route.Name)
			}
		}
		if existingErr != nil && !portAvailableOn(b.ListenHost, b.ListenPort) {
			return fmt.Errorf("listener %s is already in use", b.listen())
		}
		if existingErr == nil && existing.listen() != b.listen() && !portAvailableOn(b.ListenHost, b.ListenPort) {
			return fmt.Errorf("listener %s is already in use", b.listen())
		}
		if err := atomicJSON(m.paths.balancer(b.Name), b, 0o600); err != nil {
			return err
		}
		return atomicWrite(m.paths.balancerUnit(b.Name), []byte(balancerUnit(b)), 0o644)
	})
}

func (m *Manager) enableBalancer(name string) error {
	if _, err := runCommand(false, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	if _, err := runCommand(false, "systemctl", "enable", balancerUnitName(name)); err != nil {
		return err
	}
	_, err := runCommand(false, "systemctl", "restart", balancerUnitName(name))
	return err
}

func (m *Manager) removeBalancer(name string) error {
	if _, err := m.loadBalancer(name); err != nil {
		return err
	}
	_, _ = runCommand(true, "systemctl", "disable", "--now", balancerUnitName(name))
	for _, path := range []string{m.paths.balancerUnit(name), m.paths.balancer(name)} {
		_ = os.Remove(path)
	}
	_, err := runCommand(false, "systemctl", "daemon-reload")
	return err
}

func (m *Manager) setBalancerWeights(name string, weights map[string]int) error {
	balancer, err := m.loadBalancer(name)
	if err != nil {
		return err
	}
	configured := make(map[string]bool, len(balancer.Backends))
	for _, backend := range balancer.Backends {
		configured[backend] = true
	}
	for backend := range weights {
		if !configured[backend] {
			return fmt.Errorf("weight references unknown backend: %s", backend)
		}
	}
	for _, backend := range balancer.Backends {
		if _, ok := weights[backend]; !ok {
			if previous, exists := balancer.Weights[backend]; exists {
				weights[backend] = previous
			} else {
				weights[backend] = 1
			}
		}
	}
	balancer.Policy = "weighted-round-robin"
	balancer.Weights = weights
	balancer.RemnawaveManaged = false
	balancer.RemnawaveNodes = nil
	balancer.UserCapacity = 0
	if err := balancer.validate(); err != nil {
		return err
	}
	if err := atomicJSON(m.paths.balancer(name), balancer, 0o600); err != nil {
		return err
	}
	_, err = runCommand(false, "systemctl", "kill", "--kill-who=main", "--signal=HUP", balancerUnitName(name))
	return err
}

func portAvailableOn(host string, port int) bool {
	listener, err := net.Listen("tcp", formatEndpoint(host, port))
	if err != nil {
		return false
	}
	_ = listener.Close()
	return true
}

type backendTarget struct {
	endpoint   string
	weight     int
	current    int
	failures   int
	retryAfter time.Time
}

type backendRouter struct {
	mu       sync.Mutex
	policy   string
	backends []backendTarget
	next     uint64
	timeout  time.Duration
}

type balancerMetrics struct {
	active        atomic.Int64
	accepted      atomic.Uint64
	acceptErrors  atomic.Uint64
	dialFailures  atomic.Uint64
	copyErrors    atomic.Uint64
	uplinkBytes   atomic.Uint64
	downlinkBytes atomic.Uint64
}

type copyResult struct {
	bytes int64
	err   error
}

func configureTCPConnection(connection net.Conn) {
	tcp, ok := connection.(*net.TCPConn)
	if !ok {
		return
	}
	_ = tcp.SetNoDelay(true)
	_ = tcp.SetKeepAliveConfig(net.KeepAliveConfig{
		Enable:   true,
		Idle:     30 * time.Second,
		Interval: 10 * time.Second,
		Count:    3,
	})
}

func shouldLogFailure(count uint64) bool {
	return count <= 5 || count%100 == 0
}

func newBackendRouter(b Balancer) *backendRouter {
	router := &backendRouter{}
	router.update(b)
	return router
}

func (r *backendRouter) update(b Balancer) {
	targets := make([]backendTarget, 0, len(b.Backends))
	for _, endpoint := range b.Backends {
		weight := 1
		if configured, ok := b.Weights[endpoint]; ok {
			weight = configured
		}
		targets = append(targets, backendTarget{endpoint: endpoint, weight: weight})
	}
	policy := b.Policy
	if policy == "" {
		policy = "round-robin"
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.policy = policy
	r.backends = targets
	r.next = 0
	r.timeout = time.Duration(b.DialTimeout) * time.Second
}

func (r *backendRouter) order() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	available := make([]int, 0, len(r.backends))
	quarantined := make([]int, 0, len(r.backends))
	for index := range r.backends {
		if r.backends[index].weight <= 0 {
			continue
		}
		if now.Before(r.backends[index].retryAfter) {
			quarantined = append(quarantined, index)
		} else {
			available = append(available, index)
		}
	}
	if len(available) == 0 && len(quarantined) == 0 {
		return nil
	}
	sort.SliceStable(quarantined, func(left, right int) bool {
		return r.backends[quarantined[left]].retryAfter.Before(r.backends[quarantined[right]].retryAfter)
	})
	if len(available) == 0 {
		result := make([]string, 0, len(quarantined))
		for _, index := range quarantined {
			result = append(result, r.backends[index].endpoint)
		}
		return result
	}
	selectedPosition := 0
	if r.policy == "priority" {
		selectedPosition = 0
	} else if r.policy == "weighted-round-robin" {
		total, selectedIndex := 0, available[0]
		for _, index := range available {
			r.backends[index].current += r.backends[index].weight
			total += r.backends[index].weight
			if r.backends[index].current > r.backends[selectedIndex].current {
				selectedIndex = index
			}
		}
		r.backends[selectedIndex].current -= total
		for position, index := range available {
			if index == selectedIndex {
				selectedPosition = position
				break
			}
		}
	} else {
		selectedPosition = int(r.next % uint64(len(available)))
		r.next++
	}
	result := make([]string, 0, len(available)+len(quarantined))
	for offset := range available {
		index := available[(selectedPosition+offset)%len(available)]
		result = append(result, r.backends[index].endpoint)
	}
	for _, index := range quarantined {
		result = append(result, r.backends[index].endpoint)
	}
	return result
}

func (r *backendRouter) markDialResult(endpoint string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for index := range r.backends {
		backend := &r.backends[index]
		if backend.endpoint != endpoint {
			continue
		}
		if err == nil {
			backend.failures = 0
			backend.retryAfter = time.Time{}
			return
		}
		backend.failures++
		exponent := min(backend.failures-1, 5)
		backoff := time.Second * time.Duration(1<<exponent)
		if backoff > 30*time.Second {
			backoff = 30 * time.Second
		}
		backend.retryAfter = time.Now().Add(backoff)
		return
	}
}

func (r *backendRouter) dial() (net.Conn, string, error) {
	ordered := r.order()
	if len(ordered) == 0 {
		return nil, "", errors.New("no enabled backends")
	}
	r.mu.Lock()
	timeout := r.timeout
	r.mu.Unlock()
	var failures []error
	for _, backend := range ordered {
		connection, err := net.DialTimeout("tcp", backend, timeout)
		if err == nil {
			r.markDialResult(backend, nil)
			return connection, backend, nil
		}
		r.markDialResult(backend, err)
		failures = append(failures, fmt.Errorf("%s: %w", backend, err))
	}
	return nil, "", errors.Join(failures...)
}

func serveBalancer(b Balancer, reload func() (Balancer, error)) error {
	if err := b.validate(); err != nil {
		return err
	}
	listener, err := net.Listen("tcp", b.listen())
	if err != nil {
		return err
	}
	defer listener.Close()
	policy := b.Policy
	if policy == "" {
		policy = "round-robin"
	}
	log.Printf("balancer=%s listen=%s policy=%s backends=%v weights=%v proxy_protocol=%t", b.Name, b.listen(), policy, b.Backends, b.Weights, b.ProxyProtocol)
	router := newBackendRouter(b)
	metrics := &balancerMetrics{}
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			log.Printf("balancer=%s metrics active=%d accepted=%d accept_errors=%d dial_failures=%d copy_errors=%d uplink_bytes=%d downlink_bytes=%d",
				b.Name, metrics.active.Load(), metrics.accepted.Load(), metrics.acceptErrors.Load(), metrics.dialFailures.Load(),
				metrics.copyErrors.Load(), metrics.uplinkBytes.Load(), metrics.downlinkBytes.Load())
		}
	}()
	reloadSignals := make(chan os.Signal, 1)
	signal.Notify(reloadSignals, syscall.Signal(1))
	defer signal.Stop(reloadSignals)
	go func() {
		for range reloadSignals {
			updated, err := reload()
			if err != nil {
				log.Printf("balancer=%s reload_error=%v", b.Name, err)
				continue
			}
			if updated.listen() != b.listen() || updated.ProxyProtocol != b.ProxyProtocol {
				log.Printf("balancer=%s reload_error=listener or proxy protocol change requires restart", b.Name)
				continue
			}
			router.update(updated)
			updatedPolicy := updated.Policy
			if updatedPolicy == "" {
				updatedPolicy = "round-robin"
			}
			log.Printf("balancer=%s reloaded policy=%s backends=%v weights=%v", b.Name, updatedPolicy, updated.Backends, updated.Weights)
		}
	}()
	for {
		client, err := listener.Accept()
		if err != nil {
			if networkError, ok := err.(net.Error); ok && networkError.Temporary() {
				failures := metrics.acceptErrors.Add(1)
				if shouldLogFailure(failures) {
					log.Printf("balancer=%s accept_failure=%d error=%v", b.Name, failures, err)
				}
				time.Sleep(time.Second)
				continue
			}
			return err
		}
		go func() {
			defer client.Close()
			metrics.accepted.Add(1)
			metrics.active.Add(1)
			defer metrics.active.Add(-1)
			configureTCPConnection(client)
			backend, selected, err := router.dial()
			if err != nil {
				failures := metrics.dialFailures.Add(1)
				if shouldLogFailure(failures) {
					log.Printf("balancer=%s client=%s dial_failure=%d error=%v", b.Name, client.RemoteAddr(), failures, err)
				}
				_ = client.Close()
				return
			}
			configureTCPConnection(backend)
			if b.ProxyProtocol {
				if err := writeProxyV2Header(backend, client.RemoteAddr(), client.LocalAddr()); err != nil {
					log.Printf("balancer=%s client=%s backend=%s proxy_protocol_error=%v", b.Name, client.RemoteAddr(), selected, err)
					_ = backend.Close()
					return
				}
			}
			uplink, downlink := proxyConnections(client, backend)
			metrics.uplinkBytes.Add(uint64(uplink.bytes))
			metrics.downlinkBytes.Add(uint64(downlink.bytes))
			if uplink.err != nil || downlink.err != nil {
				failures := metrics.copyErrors.Add(1)
				if shouldLogFailure(failures) {
					log.Printf("balancer=%s client=%s backend=%s copy_error=%d uplink_error=%v downlink_error=%v", b.Name, client.RemoteAddr(), selected, failures, uplink.err, downlink.err)
				}
			}
		}()
	}
}

func writeProxyV2Header(destination io.Writer, sourceAddr, destinationAddr net.Addr) error {
	source, sourceOK := sourceAddr.(*net.TCPAddr)
	target, targetOK := destinationAddr.(*net.TCPAddr)
	if !sourceOK || !targetOK {
		return errors.New("PROXY protocol requires TCP addresses")
	}

	header := []byte("\r\n\r\n\x00\r\nQUIT\n")
	header = append(header, 0x21) // Version 2, PROXY command.
	sourceIP, targetIP := source.IP.To4(), target.IP.To4()
	if sourceIP != nil && targetIP != nil {
		header = append(header, 0x11, 0x00, 0x0c)
		header = append(header, sourceIP...)
		header = append(header, targetIP...)
	} else {
		sourceIP, targetIP = source.IP.To16(), target.IP.To16()
		if sourceIP == nil || targetIP == nil {
			return errors.New("PROXY protocol received an invalid IP address")
		}
		header = append(header, 0x21, 0x00, 0x24)
		header = append(header, sourceIP...)
		header = append(header, targetIP...)
	}
	ports := make([]byte, 4)
	binary.BigEndian.PutUint16(ports[0:2], uint16(source.Port))
	binary.BigEndian.PutUint16(ports[2:4], uint16(target.Port))
	header = append(header, ports...)

	written, err := destination.Write(header)
	if err != nil {
		return err
	}
	if written != len(header) {
		return io.ErrShortWrite
	}
	return nil
}

func proxyConnections(left, right net.Conn) (copyResult, copyResult) {
	defer left.Close()
	defer right.Close()
	uplinkDone := make(chan copyResult, 1)
	go func() {
		bytes, err := io.Copy(right, left)
		closeWrite(right)
		uplinkDone <- copyResult{bytes: bytes, err: normalizeCopyError(err)}
	}()
	bytes, err := io.Copy(left, right)
	closeWrite(left)
	uplink := <-uplinkDone
	return uplink, copyResult{bytes: bytes, err: normalizeCopyError(err)}
}

func normalizeCopyError(err error) error {
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

func closeWrite(connection net.Conn) {
	if tcp, ok := connection.(*net.TCPConn); ok {
		_ = tcp.CloseWrite()
	}
}
