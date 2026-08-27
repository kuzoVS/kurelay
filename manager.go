package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	frpcBinary = "/opt/frp/frpc"
	frpsBinary = "/opt/frp/frps"
)

type Manager struct{ paths Paths }

func newManager(paths Paths) *Manager { return &Manager{paths: paths} }

func (m *Manager) initialize() error {
	if os.Geteuid() != 0 {
		return errors.New("run kuzrelay as root")
	}
	return m.paths.ensure()
}

func requireFRP() error {
	for _, path := range []string{frpcBinary, frpsBinary} {
		info, err := os.Stat(path)
		if err != nil || info.IsDir() {
			return errors.New("FRP is not installed; run install.sh as root")
		}
	}
	return nil
}

func runCommand(capture bool, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	if capture {
		output, err := cmd.CombinedOutput()
		if err != nil {
			return string(output), fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(output)))
		}
		return string(output), nil
	}
	cmd.Stdout, cmd.Stderr, cmd.Stdin = os.Stdout, os.Stderr, os.Stdin
	return "", cmd.Run()
}

func unitName(name string) string      { return "kuzrelay-" + name + ".service" }
func entryUnitName(name string) string { return "kuzrelay-entry-" + name + ".service" }

func tomlString(value string) string {
	return strconv.Quote(value)
}

func (m *Manager) loadRelay(name string) (Relay, error) {
	var relay Relay
	if err := loadJSON(m.paths.relay(name), &relay); err != nil {
		if os.IsNotExist(err) {
			return relay, fmt.Errorf("relay not found: %s", name)
		}
		return relay, err
	}
	if relay.ControlPort == 0 {
		return relay, fmt.Errorf("relay %s uses the obsolete SSH format", name)
	}
	return relay, relay.validate()
}

func (m *Manager) loadEntry(name string) (EntryRoute, error) {
	var route EntryRoute
	if err := loadJSON(m.paths.entry(name), &route); err != nil {
		if os.IsNotExist(err) {
			return route, fmt.Errorf("entry route not found: %s", name)
		}
		return route, err
	}
	return route, route.validate()
}

func jsonFiles[T any](directory string, validate func(T) error) ([]T, error) {
	files, err := filepath.Glob(filepath.Join(directory, "*.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	result := make([]T, 0, len(files))
	for _, path := range files {
		var value T
		if err := loadJSON(path, &value); err != nil {
			return nil, err
		}
		if err := validate(value); err != nil {
			continue
		}
		result = append(result, value)
	}
	return result, nil
}

func (m *Manager) relays() ([]Relay, error) {
	return jsonFiles(m.paths.relays(), func(r Relay) error { return r.validate() })
}

func (m *Manager) entries() ([]EntryRoute, error) {
	return jsonFiles(m.paths.entries(), func(r EntryRoute) error { return r.validate() })
}

func (m *Manager) refreshManagedFiles(restart bool) (int, int, int, error) {
	relays, err := m.relays()
	if err != nil {
		return 0, 0, 0, err
	}
	entries, err := m.entries()
	if err != nil {
		return 0, 0, 0, err
	}
	balancers, err := m.balancers()
	if err != nil {
		return 0, 0, 0, err
	}
	units := make([]string, 0, len(relays)+len(entries)+len(balancers))
	for _, relay := range relays {
		if err := m.writeFRPCConfig(relay); err != nil {
			return 0, 0, 0, err
		}
		if err := atomicWrite(m.paths.unit(relay.Name), []byte(clientUnit(m.paths, relay)), 0o644); err != nil {
			return 0, 0, 0, err
		}
		units = append(units, unitName(relay.Name))
	}
	for _, entry := range entries {
		if err := m.writeFRPSConfig(entry); err != nil {
			return 0, 0, 0, err
		}
		if err := atomicWrite(m.paths.entryUnit(entry.Name), []byte(entryUnit(m.paths, entry)), 0o644); err != nil {
			return 0, 0, 0, err
		}
		units = append(units, entryUnitName(entry.Name))
	}
	for _, balancer := range balancers {
		if err := atomicWrite(m.paths.balancerUnit(balancer.Name), []byte(balancerUnit(balancer)), 0o644); err != nil {
			return 0, 0, 0, err
		}
		units = append(units, balancerUnitName(balancer.Name))
	}
	if _, err := runCommand(false, "systemctl", "daemon-reload"); err != nil {
		return 0, 0, 0, err
	}
	if restart {
		for _, unit := range units {
			if _, err := runCommand(true, "systemctl", "is-active", "--quiet", unit); err == nil {
				if _, err := runCommand(false, "systemctl", "restart", unit); err != nil {
					return 0, 0, 0, err
				}
			}
		}
	}
	return len(relays), len(entries), len(balancers), nil
}

func (m *Manager) writeFRPCConfig(relay Relay) error {
	proxyProtocol := ""
	if relay.ProxyProtocol {
		proxyProtocol = "transport.proxyProtocolVersion = \"v2\"\n"
	}
	config := fmt.Sprintf(`serverAddr = %s
serverPort = %d
auth.method = "token"
auth.token = %s
log.to = "console"
log.level = "warn"
log.disablePrintColor = true
transport.protocol = "tcp"
transport.tcpMux = false
transport.poolCount = 128
transport.dialServerTimeout = 5
transport.dialServerKeepalive = 30
transport.tls.enable = true
loginFailExit = true

[[proxies]]
name = %s
type = "tcp"
localIP = %s
localPort = %d
remotePort = %d
%s
healthCheck.type = "tcp"
healthCheck.timeoutSeconds = 3
healthCheck.maxFailed = 3
healthCheck.intervalSeconds = 10
`, tomlString(relay.EntryHost), relay.ControlPort, tomlString(relay.AuthToken),
		tomlString(relay.Name), tomlString(relay.TargetHost), relay.TargetPort, relay.ListenPort, proxyProtocol)
	return atomicWrite(m.paths.frpcConfig(relay.Name), []byte(config), 0o600)
}

func (m *Manager) writeFRPSConfig(route EntryRoute) error {
	config := fmt.Sprintf(`bindAddr = "0.0.0.0"
bindPort = %d
proxyBindAddr = %s
auth.method = "token"
auth.token = %s
log.to = "console"
log.level = "warn"
log.disablePrintColor = true
transport.tcpMux = false
transport.maxPoolCount = 10000
transport.tcpKeepalive = 30
transport.tls.force = true
`, route.ControlPort, tomlString(route.ListenHost), tomlString(route.AuthToken))
	return atomicWrite(m.paths.frpsConfig(route.Name), []byte(config), 0o600)
}

func clientUnit(paths Paths, relay Relay) string {
	return fmt.Sprintf(`[Unit]
Description=KuzRelay FRP client %s
After=network-online.target
Wants=network-online.target
StartLimitIntervalSec=0

[Service]
Type=simple
ExecStart=%s -c %s
Restart=always
RestartSec=1
LimitNOFILE=1048576
TasksMax=infinity
NoNewPrivileges=yes
PrivateTmp=yes
ProtectHome=yes
ProtectSystem=strict

[Install]
WantedBy=multi-user.target
`, relay.Name, frpcBinary, paths.frpcConfig(relay.Name))
}

func entryUnit(paths Paths, route EntryRoute) string {
	return fmt.Sprintf(`[Unit]
Description=KuzRelay FRP server %s
After=network-online.target
Wants=network-online.target
StartLimitIntervalSec=0

[Service]
Type=simple
ExecStart=%s -c %s
Restart=always
RestartSec=1
LimitNOFILE=1048576
TasksMax=infinity
NoNewPrivileges=yes
PrivateTmp=yes
ProtectHome=yes
ProtectSystem=strict

[Install]
WantedBy=multi-user.target
`, route.Name, frpsBinary, paths.frpsConfig(route.Name))
}

func (m *Manager) addRelay(relay Relay, start, replace bool) error {
	if err := requireFRP(); err != nil {
		return err
	}
	if err := relay.validate(); err != nil {
		return err
	}
	if _, err := os.Stat(m.paths.relay(relay.Name)); err == nil && !replace {
		return fmt.Errorf("relay already exists: %s; use --replace", relay.Name)
	}
	if err := atomicJSON(m.paths.relay(relay.Name), relay, 0o600); err != nil {
		return err
	}
	if err := m.writeFRPCConfig(relay); err != nil {
		return err
	}
	if err := atomicWrite(m.paths.unit(relay.Name), []byte(clientUnit(m.paths, relay)), 0o644); err != nil {
		return err
	}
	if _, err := runCommand(false, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	if start {
		if _, err := runCommand(false, "systemctl", "enable", unitName(relay.Name)); err != nil {
			return err
		}
		_, err := runCommand(false, "systemctl", "restart", unitName(relay.Name))
		return err
	}
	return nil
}

func randomToken() (string, error) {
	data := make([]byte, 48)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func withFileLock(path string, fn func() error) error {
	deadline := time.Now().Add(10 * time.Second)
	for {
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = fmt.Fprintf(file, "%d\n", os.Getpid())
			_ = file.Close()
			defer os.Remove(path)
			return fn()
		}
		if !os.IsExist(err) {
			return err
		}
		if info, statErr := os.Stat(path); statErr == nil && time.Since(info.ModTime()) > 30*time.Second {
			_ = os.Remove(path)
			continue
		}
		if time.Now().After(deadline) {
			return errors.New("timed out waiting for allocation lock")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func portAvailable(port int) bool {
	listener, err := net.Listen("tcp4", fmt.Sprintf("0.0.0.0:%d", port))
	if err != nil {
		return false
	}
	_ = listener.Close()
	return true
}

func loopbackCandidates(cidr string) ([]string, error) {
	ip, network, err := net.ParseCIDR(cidr)
	if err != nil || ip.To4() == nil {
		return nil, errors.New("entry pool must be an IPv4 loopback subnet")
	}
	base := binary.BigEndian.Uint32(ip.To4()) & binary.BigEndian.Uint32(network.Mask)
	mask := binary.BigEndian.Uint32(network.Mask)
	last := base | ^mask
	if base < binary.BigEndian.Uint32(net.ParseIP("127.0.0.0").To4()) || last > binary.BigEndian.Uint32(net.ParseIP("127.255.255.255").To4()) {
		return nil, errors.New("entry pool must be inside 127.0.0.0/8")
	}
	if last-base > 65536 {
		return nil, errors.New("entry pool is too large")
	}
	result := make([]string, 0, last-base)
	for value := base + 2; value < last; value++ {
		candidate := make(net.IP, 4)
		binary.BigEndian.PutUint32(candidate, value)
		result = append(result, candidate.String())
	}
	return result, nil
}

func (m *Manager) provisionEntry(name, requestedHost string, listenPort int, pool string, controlStart, controlEnd int, replace bool) (EntryRoute, error) {
	var selected EntryRoute
	err := withFileLock(m.paths.allocationLock(), func() error {
		if err := requireFRP(); err != nil {
			return err
		}
		if err := validateName(name); err != nil {
			return err
		}
		if err := validatePort(listenPort); err != nil {
			return err
		}
		if controlStart > controlEnd {
			return errors.New("control port range start must not exceed end")
		}
		existing, existingErr := m.loadEntry(name)
		if existingErr == nil && !replace {
			return fmt.Errorf("entry route already exists: %s; use --replace", name)
		}
		routes, err := m.entries()
		if err != nil {
			return err
		}
		usedHosts, usedPorts := map[string]bool{}, map[int]bool{}
		for _, route := range routes {
			if route.Name == name {
				continue
			}
			if requestedHost != "" && route.ListenHost == requestedHost && route.ListenPort == listenPort {
				return fmt.Errorf("listener %s is already allocated to %s", formatEndpoint(requestedHost, listenPort), route.Name)
			}
			if route.ListenPort == listenPort {
				usedHosts[route.ListenHost] = true
			}
			usedPorts[route.ControlPort] = true
		}
		listenHost, controlPort := "", 0
		if existingErr == nil {
			listenHost, controlPort = existing.ListenHost, existing.ControlPort
		}
		if requestedHost != "" {
			if requestedHost != "0.0.0.0" {
				return errors.New("public listener host must be 0.0.0.0")
			}
			listenHost = requestedHost
		}
		if listenHost == "" {
			candidates, err := loopbackCandidates(pool)
			if err != nil {
				return err
			}
			for _, candidate := range candidates {
				if !usedHosts[candidate] {
					listenHost = candidate
					break
				}
			}
		}
		if listenHost == "" {
			return errors.New("entry loopback pool is exhausted")
		}
		if requestedHost == "0.0.0.0" && existingErr != nil && !portAvailable(listenPort) {
			return fmt.Errorf("public listener port %d is already in use", listenPort)
		}
		if controlPort == 0 {
			for candidate := controlStart; candidate <= controlEnd; candidate++ {
				if !usedPorts[candidate] && portAvailable(candidate) {
					controlPort = candidate
					break
				}
			}
		}
		if controlPort == 0 {
			return errors.New("FRP control port range is exhausted")
		}
		token, err := randomToken()
		if err != nil {
			return err
		}
		selected = EntryRoute{Name: name, ListenHost: listenHost, ListenPort: listenPort, ControlPort: controlPort, AuthToken: token}
		if err := atomicJSON(m.paths.entry(name), selected, 0o600); err != nil {
			return err
		}
		if err := m.writeFRPSConfig(selected); err != nil {
			return err
		}
		return atomicWrite(m.paths.entryUnit(name), []byte(entryUnit(m.paths, selected)), 0o644)
	})
	if err != nil {
		return selected, err
	}
	if _, err := runCommand(false, "systemctl", "daemon-reload"); err != nil {
		return selected, err
	}
	if _, err := runCommand(false, "systemctl", "enable", entryUnitName(name)); err != nil {
		return selected, err
	}
	_, err = runCommand(false, "systemctl", "restart", entryUnitName(name))
	return selected, err
}

func serviceState(unit string) (string, string, string) {
	enabled, _ := runCommand(true, "systemctl", "is-enabled", unit)
	active, _ := runCommand(true, "systemctl", "is-active", unit)
	pid, _ := runCommand(true, "systemctl", "show", unit, "--property", "MainPID", "--value")
	return strings.TrimSpace(enabled), strings.TrimSpace(active), strings.TrimSpace(pid)
}

func (m *Manager) removeRelay(name string) error {
	if _, err := m.loadRelay(name); err != nil {
		return err
	}
	_, _ = runCommand(true, "systemctl", "disable", "--now", unitName(name))
	for _, path := range []string{m.paths.unit(name), m.paths.frpcConfig(name), m.paths.relay(name)} {
		_ = os.Remove(path)
	}
	_, err := runCommand(false, "systemctl", "daemon-reload")
	return err
}

func (m *Manager) removeEntry(name string) error {
	if _, err := m.loadEntry(name); err != nil {
		return err
	}
	_, _ = runCommand(true, "systemctl", "disable", "--now", entryUnitName(name))
	for _, path := range []string{m.paths.entryUnit(name), m.paths.frpsConfig(name), m.paths.entry(name)} {
		_ = os.Remove(path)
	}
	_, err := runCommand(false, "systemctl", "daemon-reload")
	return err
}
