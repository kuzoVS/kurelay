package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const version = "1.3.1"

var namePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

type Paths struct {
	Base  string
	Units string
}

func systemPaths() Paths {
	base := os.Getenv("KUZRELAY_HOME")
	if base == "" {
		base = "/etc/kuzrelay"
	}
	units := os.Getenv("KUZRELAY_UNIT_DIR")
	if units == "" {
		units = "/etc/systemd/system"
	}
	return Paths{Base: base, Units: units}
}

func (p Paths) relays() string                { return filepath.Join(p.Base, "relays") }
func (p Paths) entries() string               { return filepath.Join(p.Base, "entries") }
func (p Paths) frpc() string                  { return filepath.Join(p.Base, "frpc") }
func (p Paths) frps() string                  { return filepath.Join(p.Base, "frps") }
func (p Paths) balancers() string             { return filepath.Join(p.Base, "balancers") }
func (p Paths) relay(name string) string      { return filepath.Join(p.relays(), name+".json") }
func (p Paths) entry(name string) string      { return filepath.Join(p.entries(), name+".json") }
func (p Paths) frpcConfig(name string) string { return filepath.Join(p.frpc(), name+".toml") }
func (p Paths) frpsConfig(name string) string { return filepath.Join(p.frps(), name+".toml") }
func (p Paths) apiConfig() string             { return filepath.Join(p.Base, "api.json") }
func (p Paths) apiTokens() string             { return filepath.Join(p.Base, "api-tokens.json") }
func (p Paths) apiCert() string               { return filepath.Join(p.Base, "api.crt") }
func (p Paths) apiKey() string                { return filepath.Join(p.Base, "api.key") }
func (p Paths) remnawaveConfig() string       { return filepath.Join(p.Base, "remnawave.json") }
func (p Paths) allocationLock() string        { return filepath.Join(p.Base, "allocations.lock") }
func (p Paths) unit(name string) string       { return filepath.Join(p.Units, unitName(name)) }
func (p Paths) entryUnit(name string) string  { return filepath.Join(p.Units, entryUnitName(name)) }
func (p Paths) balancer(name string) string   { return filepath.Join(p.balancers(), name+".json") }
func (p Paths) balancerUnit(name string) string {
	return filepath.Join(p.Units, balancerUnitName(name))
}

func (p Paths) ensure() error {
	for _, dir := range []string{p.Base, p.relays(), p.entries(), p.frpc(), p.frps(), p.balancers()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		info, err := os.Stat(dir)
		if err != nil {
			return err
		}
		if info.Mode().Perm() != 0o700 {
			err = os.Chmod(dir, 0o700)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

type Balancer struct {
	Name               string            `json:"name"`
	ListenHost         string            `json:"listen_host"`
	ListenPort         int               `json:"listen_port"`
	Backends           []string          `json:"backends"`
	DialTimeout        int               `json:"dial_timeout_seconds"`
	ProxyProtocol      bool              `json:"proxy_protocol,omitempty"`
	Policy             string            `json:"policy,omitempty"`
	Weights            map[string]int    `json:"weights,omitempty"`
	RemnawaveNodes     map[string]string `json:"remnawave_nodes,omitempty"`
	RemnawaveManaged   bool              `json:"remnawave_managed,omitempty"`
	UserCapacity       int               `json:"user_capacity,omitempty"`
	RemnawaveSelection string            `json:"remnawave_selection,omitempty"`
	PingTimeoutMS      int               `json:"ping_timeout_ms,omitempty"`
}

func (b Balancer) validate() error {
	if err := validateName(b.Name); err != nil {
		return err
	}
	if err := validateHost(b.ListenHost); err != nil {
		return err
	}
	if err := validatePort(b.ListenPort); err != nil {
		return err
	}
	if len(b.Backends) < 2 {
		return errors.New("round-robin balancer requires at least two backends")
	}
	seen := make(map[string]bool, len(b.Backends))
	for _, backend := range b.Backends {
		host, port, err := parseEndpoint(backend)
		if err != nil {
			return fmt.Errorf("invalid backend %q: %w", backend, err)
		}
		normalized := formatEndpoint(host, port)
		if seen[normalized] {
			return fmt.Errorf("duplicate backend: %s", normalized)
		}
		seen[normalized] = true
	}
	if b.DialTimeout < 1 || b.DialTimeout > 60 {
		return errors.New("dial timeout must be between 1 and 60 seconds")
	}
	if b.Policy != "" && b.Policy != "round-robin" && b.Policy != "weighted-round-robin" && b.Policy != "priority" {
		return errors.New("policy must be round-robin, weighted-round-robin or priority")
	}
	for backend, weight := range b.Weights {
		if !seen[backend] {
			return fmt.Errorf("weight references unknown backend: %s", backend)
		}
		if weight < 0 || weight > 1000 {
			return fmt.Errorf("backend weight must be between 0 and 1000: %s", backend)
		}
	}
	for backend, node := range b.RemnawaveNodes {
		if !seen[backend] {
			return fmt.Errorf("Remnawave mapping references unknown backend: %s", backend)
		}
		if strings.TrimSpace(node) == "" {
			return fmt.Errorf("Remnawave node selector is empty for backend: %s", backend)
		}
	}
	if b.RemnawaveManaged {
		if len(b.RemnawaveNodes) != len(b.Backends) {
			return errors.New("every backend requires a Remnawave node mapping")
		}
		if b.UserCapacity < 1 || b.UserCapacity > 1000000 {
			return errors.New("user capacity must be between 1 and 1000000")
		}
		if b.RemnawaveSelection != "" && b.RemnawaveSelection != "latency-first" && b.RemnawaveSelection != "capacity" {
			return errors.New("Remnawave selection must be latency-first or capacity")
		}
		if b.PingTimeoutMS != 0 && (b.PingTimeoutMS < 100 || b.PingTimeoutMS > 10000) {
			return errors.New("ping timeout must be between 100 and 10000 milliseconds")
		}
	}
	return nil
}

func (b Balancer) listen() string { return formatEndpoint(b.ListenHost, b.ListenPort) }

type Relay struct {
	Name          string `json:"name"`
	EntryHost     string `json:"entry_host"`
	ControlPort   int    `json:"control_port"`
	ListenHost    string `json:"listen_host"`
	ListenPort    int    `json:"listen_port"`
	TargetHost    string `json:"target_host"`
	TargetPort    int    `json:"target_port"`
	AuthToken     string `json:"auth_token"`
	ProxyProtocol bool   `json:"proxy_protocol,omitempty"`
}

func (r Relay) validate() error {
	if err := validateName(r.Name); err != nil {
		return err
	}
	if err := validateHost(r.EntryHost); err != nil {
		return err
	}
	if err := validateHost(r.ListenHost); err != nil {
		return err
	}
	if err := validateHost(r.TargetHost); err != nil {
		return err
	}
	for _, port := range []int{r.ControlPort, r.ListenPort, r.TargetPort} {
		if err := validatePort(port); err != nil {
			return err
		}
	}
	return validateAuthToken(r.AuthToken)
}

func (r Relay) listen() string { return formatEndpoint(r.ListenHost, r.ListenPort) }
func (r Relay) target() string { return formatEndpoint(r.TargetHost, r.TargetPort) }

type EntryRoute struct {
	Name        string `json:"name"`
	ListenHost  string `json:"listen_host"`
	ListenPort  int    `json:"listen_port"`
	ControlPort int    `json:"control_port"`
	AuthToken   string `json:"auth_token"`
}

func (r EntryRoute) validate() error {
	if err := validateName(r.Name); err != nil {
		return err
	}
	if err := validateHost(r.ListenHost); err != nil {
		return err
	}
	if err := validatePort(r.ListenPort); err != nil {
		return err
	}
	if err := validatePort(r.ControlPort); err != nil {
		return err
	}
	return validateAuthToken(r.AuthToken)
}

func (r EntryRoute) listen() string { return formatEndpoint(r.ListenHost, r.ListenPort) }

type APIConfig struct {
	BindHost      string `json:"bind_host"`
	BindPort      int    `json:"bind_port"`
	AdvertiseHost string `json:"advertise_host"`
	Pool          string `json:"pool"`
	ListenPort    int    `json:"listen_port"`
	ControlStart  int    `json:"control_start"`
	ControlEnd    int    `json:"control_end"`
}

func validateName(value string) error {
	if !namePattern.MatchString(value) {
		return errors.New("name may contain only letters, numbers, dot, dash and underscore")
	}
	return nil
}

func validateHost(value string) error {
	if net.ParseIP(value) != nil {
		return nil
	}
	if value == "" || len(value) > 253 {
		return fmt.Errorf("invalid host: %s", value)
	}
	for _, label := range strings.Split(value, ".") {
		if label == "" || len(label) > 63 {
			return fmt.Errorf("invalid host: %s", value)
		}
		for i, char := range label {
			if !(char == '-' || char >= '0' && char <= '9' || char >= 'A' && char <= 'Z' || char >= 'a' && char <= 'z') || (char == '-' && (i == 0 || i == len(label)-1)) {
				return fmt.Errorf("invalid host: %s", value)
			}
		}
	}
	return nil
}

func validatePort(port int) error {
	if port < 1 || port > 65535 {
		return errors.New("port must be between 1 and 65535")
	}
	return nil
}

func validateAuthToken(token string) error {
	if len(token) < 32 || strings.IndexFunc(token, func(r rune) bool { return r == '\r' || r == '\n' || r == '\t' || r == ' ' }) >= 0 {
		return errors.New("FRP authentication token is invalid")
	}
	return nil
}

func parsePort(value string) (int, error) {
	port, err := strconv.Atoi(value)
	if err != nil {
		return 0, errors.New("port must be a number")
	}
	return port, validatePort(port)
}

func parseEndpoint(value string) (string, int, error) {
	host, rawPort, err := net.SplitHostPort(value)
	if err != nil {
		if strings.Count(value, ":") == 1 {
			parts := strings.SplitN(value, ":", 2)
			host, rawPort = parts[0], parts[1]
		} else {
			return "", 0, errors.New("endpoint must use HOST:PORT; wrap IPv6 in brackets")
		}
	}
	if err := validateHost(host); err != nil {
		return "", 0, err
	}
	port, err := parsePort(rawPort)
	return host, port, err
}

func parsePortRange(value string) (int, int, error) {
	parts := strings.SplitN(value, "-", 2)
	if len(parts) != 2 {
		return 0, 0, errors.New("port range must use START-END")
	}
	start, err := parsePort(parts[0])
	if err != nil {
		return 0, 0, err
	}
	end, err := parsePort(parts[1])
	if err != nil {
		return 0, 0, err
	}
	if start > end {
		return 0, 0, errors.New("port range start must not exceed end")
	}
	return start, end, nil
}

func formatEndpoint(host string, port int) string { return net.JoinHostPort(host, strconv.Itoa(port)) }

func atomicJSON(path string, value any, mode os.FileMode) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return atomicWrite(path, data, mode)
}

func atomicWrite(path string, data []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

func loadJSON(path string, value any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, value)
}
