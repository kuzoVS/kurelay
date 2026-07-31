package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type RemnawaveConfig struct {
	BaseURL     string `json:"base_url"`
	Token       string `json:"token"`
	CaddyAPIKey string `json:"caddy_api_key,omitempty"`
}

func (c RemnawaveConfig) validate() error {
	parsed, err := url.Parse(c.BaseURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return errors.New("Remnawave base URL must be a valid HTTPS URL")
	}
	if strings.TrimSpace(c.Token) == "" {
		return errors.New("Remnawave API token is required")
	}
	return nil
}

type RemnawaveNode struct {
	UUID        string `json:"uuid"`
	Name        string `json:"name"`
	Address     string `json:"address"`
	IsConnected bool   `json:"isConnected"`
	IsDisabled  bool   `json:"isDisabled"`
	UsersOnline int    `json:"usersOnline"`
}

type remnawaveNodesResponse struct {
	Response []RemnawaveNode `json:"response"`
}

type RemnawaveSyncItem struct {
	Backend     string `json:"backend"`
	Selector    string `json:"selector"`
	Node        string `json:"node,omitempty"`
	Address     string `json:"address,omitempty"`
	UsersOnline int    `json:"users_online"`
	Weight      int    `json:"weight"`
	Status      string `json:"status"`
}

type RemnawaveSyncReport struct {
	Balancer     string              `json:"balancer"`
	Changed      bool                `json:"changed"`
	DryRun       bool                `json:"dry_run"`
	IgnoredNodes int                 `json:"ignored_panel_nodes"`
	Items        []RemnawaveSyncItem `json:"items"`
}

var remnawaveHTTPClient = &http.Client{Timeout: 20 * time.Second}

func saveRemnawaveConfig(paths Paths, config RemnawaveConfig) error {
	config.BaseURL = strings.TrimRight(config.BaseURL, "/")
	if err := config.validate(); err != nil {
		return err
	}
	return atomicJSON(paths.remnawaveConfig(), config, 0o600)
}

func loadRemnawaveConfig(paths Paths) (RemnawaveConfig, error) {
	var config RemnawaveConfig
	if err := loadJSON(paths.remnawaveConfig(), &config); err != nil {
		if os.IsNotExist(err) {
			return config, errors.New("Remnawave is not configured; run kuzrelay remnawave-init")
		}
		return config, err
	}
	return config, config.validate()
}

func remnawaveNodesURL(baseURL string) string {
	baseURL = strings.TrimRight(baseURL, "/")
	if strings.HasSuffix(baseURL, "/api") {
		return baseURL + "/nodes"
	}
	return baseURL + "/api/nodes"
}

func fetchRemnawaveNodes(config RemnawaveConfig) ([]RemnawaveNode, error) {
	request, err := http.NewRequest(http.MethodGet, remnawaveNodesURL(config.BaseURL), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+config.Token)
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "kuzrelay/"+version)
	if config.CaddyAPIKey != "" {
		request.Header.Set("X-Api-Key", config.CaddyAPIKey)
	}
	response, err := remnawaveHTTPClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return nil, fmt.Errorf("Remnawave returned %s: %s", response.Status, strings.TrimSpace(string(body)))
	}
	var payload remnawaveNodesResponse
	if err := json.NewDecoder(io.LimitReader(response.Body, 10<<20)).Decode(&payload); err != nil {
		return nil, err
	}
	return payload.Response, nil
}

func hostFromAddress(value string) string {
	value = strings.TrimSpace(value)
	if parsed, err := url.Parse(value); err == nil && parsed.Hostname() != "" {
		return parsed.Hostname()
	}
	if host, _, err := net.SplitHostPort(value); err == nil {
		return host
	}
	return strings.Trim(value, "[]")
}

func resolveAddresses(ctx context.Context, value string) (map[string]bool, error) {
	host := hostFromAddress(value)
	if ip := net.ParseIP(host); ip != nil {
		return map[string]bool{ip.String(): true}, nil
	}
	addresses, err := net.DefaultResolver.LookupHost(ctx, host)
	if err != nil {
		return nil, err
	}
	result := make(map[string]bool, len(addresses))
	for _, address := range addresses {
		if ip := net.ParseIP(address); ip != nil {
			result[ip.String()] = true
		}
	}
	return result, nil
}

func addressesIntersect(left, right map[string]bool) bool {
	for address := range left {
		if right[address] {
			return true
		}
	}
	return false
}

func matchRemnawaveNode(ctx context.Context, selector string, nodes []RemnawaveNode) (*RemnawaveNode, error) {
	for index := range nodes {
		if strings.EqualFold(nodes[index].Name, selector) || strings.EqualFold(nodes[index].UUID, selector) {
			return &nodes[index], nil
		}
	}
	selectorAddresses, err := resolveAddresses(ctx, selector)
	if err != nil {
		return nil, fmt.Errorf("resolve selector %s: %w", selector, err)
	}
	var matches []*RemnawaveNode
	for index := range nodes {
		nodeAddresses, err := resolveAddresses(ctx, nodes[index].Address)
		if err == nil && addressesIntersect(selectorAddresses, nodeAddresses) {
			matches = append(matches, &nodes[index])
		}
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("no Remnawave node matches %s", selector)
	}
	if len(matches) > 1 {
		return nil, fmt.Errorf("multiple Remnawave nodes match %s", selector)
	}
	return matches[0], nil
}

func capacityWeight(online, capacity int) int {
	if online >= capacity {
		return 1
	}
	weight := (capacity - online) * 100 / capacity
	if weight < 1 {
		return 1
	}
	if weight > 100 {
		return 100
	}
	return weight
}

func (m *Manager) configureRemnawaveBalancer(name string, capacity int, mappings map[string]string) error {
	balancer, err := m.loadBalancer(name)
	if err != nil {
		return err
	}
	balancer.Policy = "weighted-round-robin"
	balancer.RemnawaveManaged = true
	balancer.UserCapacity = capacity
	balancer.RemnawaveNodes = mappings
	if balancer.Weights == nil {
		balancer.Weights = make(map[string]int, len(balancer.Backends))
	}
	for _, backend := range balancer.Backends {
		if _, ok := balancer.Weights[backend]; !ok {
			balancer.Weights[backend] = 1
		}
	}
	if err := balancer.validate(); err != nil {
		return err
	}
	return atomicJSON(m.paths.balancer(name), balancer, 0o600)
}

func (m *Manager) syncRemnawaveBalancer(name string, nodes []RemnawaveNode, dryRun bool) (RemnawaveSyncReport, error) {
	balancer, err := m.loadBalancer(name)
	if err != nil {
		return RemnawaveSyncReport{}, err
	}
	if !balancer.RemnawaveManaged {
		return RemnawaveSyncReport{}, fmt.Errorf("balancer %s is not managed by Remnawave", name)
	}
	report := RemnawaveSyncReport{Balancer: name, DryRun: dryRun}
	weights := make(map[string]int, len(balancer.Backends))
	matched := make(map[string]bool)
	for _, backend := range balancer.Backends {
		selector := balancer.RemnawaveNodes[backend]
		item := RemnawaveSyncItem{Backend: backend, Selector: selector, Status: "unmatched", Weight: 0}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		node, matchErr := matchRemnawaveNode(ctx, selector, nodes)
		cancel()
		if matchErr == nil {
			matched[node.UUID] = true
			item.Node, item.Address, item.UsersOnline = node.Name, node.Address, node.UsersOnline
			if node.IsDisabled || !node.IsConnected {
				item.Status = "offline"
				item.Weight = 0
			} else {
				item.Status = "active"
				item.Weight = capacityWeight(node.UsersOnline, balancer.UserCapacity)
			}
		} else {
			item.Status = matchErr.Error()
		}
		weights[backend] = item.Weight
		report.Items = append(report.Items, item)
	}
	for _, node := range nodes {
		if !matched[node.UUID] {
			report.IgnoredNodes++
		}
	}
	for backend, weight := range weights {
		if balancer.Weights[backend] != weight {
			report.Changed = true
		}
	}
	if !dryRun && report.Changed {
		balancer.Weights = weights
		if err := atomicJSON(m.paths.balancer(name), balancer, 0o600); err != nil {
			return report, err
		}
		if _, err := runCommand(false, "systemctl", "restart", balancerUnitName(name)); err != nil {
			return report, err
		}
	}
	return report, nil
}

func (m *Manager) syncRemnawave(name string, dryRun bool) ([]RemnawaveSyncReport, error) {
	config, err := loadRemnawaveConfig(m.paths)
	if err != nil {
		return nil, err
	}
	nodes, err := fetchRemnawaveNodes(config)
	if err != nil {
		return nil, err
	}
	names := []string{name}
	if name == "" {
		balancers, err := m.balancers()
		if err != nil {
			return nil, err
		}
		names = names[:0]
		for _, balancer := range balancers {
			if balancer.RemnawaveManaged {
				names = append(names, balancer.Name)
			}
		}
		sort.Strings(names)
	}
	reports := make([]RemnawaveSyncReport, 0, len(names))
	for _, balancerName := range names {
		report, err := m.syncRemnawaveBalancer(balancerName, nodes, dryRun)
		if err != nil {
			return reports, err
		}
		reports = append(reports, report)
	}
	return reports, nil
}

func remnawaveSyncServiceUnit() string {
	return `[Unit]
Description=Synchronize KuzRelay weights from Remnawave
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
ExecStart=/usr/local/bin/kuzrelay remnawave-sync
NoNewPrivileges=yes
PrivateTmp=yes
ProtectHome=yes
ProtectSystem=strict
ReadWritePaths=/etc/kuzrelay
`
}

func remnawaveSyncTimerUnit() string {
	return `[Unit]
Description=KuzRelay Remnawave weight synchronization

[Timer]
OnBootSec=30s
OnUnitActiveSec=60s
AccuracySec=10s
Persistent=true

[Install]
WantedBy=timers.target
`
}

func (m *Manager) enableRemnawaveSync() error {
	if err := atomicWrite(filepath.Join(m.paths.Units, "kuzrelay-remnawave-sync.service"), []byte(remnawaveSyncServiceUnit()), 0o644); err != nil {
		return err
	}
	if err := atomicWrite(filepath.Join(m.paths.Units, "kuzrelay-remnawave-sync.timer"), []byte(remnawaveSyncTimerUnit()), 0o644); err != nil {
		return err
	}
	if _, err := runCommand(false, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	_, err := runCommand(false, "systemctl", "enable", "--now", "kuzrelay-remnawave-sync.timer")
	return err
}

func (m *Manager) disableRemnawaveSync() error {
	_, _ = runCommand(true, "systemctl", "disable", "--now", "kuzrelay-remnawave-sync.timer")
	_ = os.Remove(filepath.Join(m.paths.Units, "kuzrelay-remnawave-sync.timer"))
	_ = os.Remove(filepath.Join(m.paths.Units, "kuzrelay-remnawave-sync.service"))
	_, err := runCommand(false, "systemctl", "daemon-reload")
	return err
}
