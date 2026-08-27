package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

func usage() {
	fmt.Fprintf(os.Stderr, `kuzrelay %s - isolated reverse FRP relay manager

Usage:
  kuzrelay api-init [options] ENTRY_IP
  kuzrelay api-token [options]
  kuzrelay join [options] NAME API_URL TOKEN FINGERPRINT TARGET_PORT
  kuzrelay entry-add [options] NAME RELAY_PORT
  kuzrelay add [options] NAME ENTRY_HOST CONTROL_PORT AUTH_TOKEN
  kuzrelay balance-add [options] NAME LISTEN BACKEND BACKEND...
  kuzrelay balance-weight NAME BACKEND=WEIGHT...
  kuzrelay balance-list|balance-status|balance-logs|balance-restart|balance-remove
  kuzrelay remnawave-init [options] PANEL_URL
  kuzrelay balance-remnawave [options] NAME BACKEND=NODE...
  kuzrelay remnawave-sync [--dry-run] [NAME]
  kuzrelay remnawave-enable|remnawave-disable|remnawave-status
  kuzrelay refresh [--restart]
  kuzrelay update [--check] [--version VERSION] [--force]
  kuzrelay update-enable|update-disable
  kuzrelay list | entry-list | doctor
  kuzrelay check|status|start|stop|restart|remove|endpoint|export NAME
  kuzrelay logs NAME [-n 50] [-f]
  kuzrelay entry-remove NAME
  kuzrelay api-info|api-status|api-logs
`, version)
}

func fail(err error) { fmt.Fprintln(os.Stderr, "error:", err); os.Exit(1) }

func requireArgs(args []string, count int, usage string) error {
	if len(args) != count {
		return fmt.Errorf("usage: %s", usage)
	}
	return nil
}

func printJoinCommand(apiURL, token, fingerprint, name string, targetPort int, proxyProtocol bool) {
	option := ""
	if proxyProtocol {
		option = " --proxy-protocol"
	}
	fmt.Println("Run on the exit server:")
	fmt.Printf("kuzrelay join%s %s %s %s %s %d\n", option, name, apiURL, token, fingerprint, targetPort)
}

func runCLI(m *Manager, args []string) error {
	if len(args) == 0 {
		usage()
		return errors.New("command is required")
	}
	command := args[0]
	args = args[1:]
	switch command {
	case "--help", "help":
		usage()
		return nil
	case "--version", "version":
		fmt.Printf("kuzrelay %s\n", version)
		return nil
	case "update":
		flags := flag.NewFlagSet(command, flag.ContinueOnError)
		checkOnly := flags.Bool("check", false, "check without installing")
		requested := flags.String("version", "", "install a specific release")
		force := flags.Bool("force", false, "allow downgrade")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if len(flags.Args()) != 0 {
			return errors.New("update accepts options only")
		}
		updated, available, err := updateBinary(*requested, *checkOnly, *force)
		if err != nil {
			return err
		}
		if updated {
			fmt.Printf("updated: v%s -> %s\n", version, available)
			m.restartBinaryServices()
			return nil
		}
		comparison, _ := compareVersions(version, available)
		if comparison < 0 {
			fmt.Printf("update available: v%s -> %s\n", version, available)
		} else {
			fmt.Printf("already current: v%s\n", version)
		}
		return nil
	case "update-enable":
		if err := requireArgs(args, 0, "kuzrelay update-enable"); err != nil {
			return err
		}
		return m.enableUpdates()
	case "update-disable":
		if err := requireArgs(args, 0, "kuzrelay update-disable"); err != nil {
			return err
		}
		return m.disableUpdates()
	case "refresh":
		flags := flag.NewFlagSet(command, flag.ContinueOnError)
		restart := flags.Bool("restart", false, "restart active FRP services after regenerating files")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if len(flags.Args()) != 0 {
			return errors.New("refresh accepts options only")
		}
		relays, entries, balancers, err := m.refreshManagedFiles(*restart)
		if err != nil {
			return err
		}
		fmt.Printf("refreshed: relays=%d entries=%d balancers=%d restart=%t\n", relays, entries, balancers, *restart)
		return nil
	case "remnawave-init":
		flags := flag.NewFlagSet(command, flag.ContinueOnError)
		token := flags.String("token", os.Getenv("REMNAWAVE_API_TOKEN"), "Remnawave API token (or REMNAWAVE_API_TOKEN)")
		caddyKey := flags.String("caddy-key", os.Getenv("REMNAWAVE_API_KEY"), "Caddy X-Api-Key (or REMNAWAVE_API_KEY)")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if err := requireArgs(flags.Args(), 1, "kuzrelay remnawave-init [options] PANEL_URL"); err != nil {
			return err
		}
		config := RemnawaveConfig{BaseURL: flags.Args()[0], Token: *token, CaddyAPIKey: *caddyKey}
		if err := saveRemnawaveConfig(m.paths, config); err != nil {
			return err
		}
		nodes, err := fetchRemnawaveNodes(config)
		if err != nil {
			return fmt.Errorf("configuration saved, but panel test failed: %w", err)
		}
		fmt.Printf("Remnawave connected: %d nodes\n", len(nodes))
		return nil
	case "balance-remnawave":
		flags := flag.NewFlagSet(command, flag.ContinueOnError)
		capacity := flags.Int("capacity-users", 1000, "online-user capacity per backend")
		selection := flags.String("selection", "latency-first", "selection mode: latency-first or capacity")
		pingTimeout := flags.Duration("ping-timeout", 1500*time.Millisecond, "ICMP latency probe timeout")
		noSync := flags.Bool("no-sync", false, "save mapping without immediate sync")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if len(flags.Args()) < 3 {
			return errors.New("usage: kuzrelay balance-remnawave [options] NAME BACKEND=NODE BACKEND=NODE...")
		}
		mappings := make(map[string]string, len(flags.Args())-1)
		for _, mapping := range flags.Args()[1:] {
			parts := strings.SplitN(mapping, "=", 2)
			if len(parts) != 2 {
				return fmt.Errorf("mapping must use BACKEND=NODE: %s", mapping)
			}
			host, port, err := parseEndpoint(parts[0])
			if err != nil {
				return err
			}
			mappings[formatEndpoint(host, port)] = parts[1]
		}
		if err := m.configureRemnawaveBalancer(flags.Args()[0], *capacity, *selection, *pingTimeout, mappings); err != nil {
			return err
		}
		if *noSync {
			fmt.Println("Remnawave mapping saved; run kuzrelay remnawave-sync", flags.Args()[0])
			return nil
		}
		reports, err := m.syncRemnawave(flags.Args()[0], false)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(reports)
	case "remnawave-sync":
		flags := flag.NewFlagSet(command, flag.ContinueOnError)
		dryRun := flags.Bool("dry-run", false, "show changes without applying")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if len(flags.Args()) > 1 {
			return errors.New("usage: kuzrelay remnawave-sync [--dry-run] [NAME]")
		}
		name := ""
		if len(flags.Args()) == 1 {
			name = flags.Args()[0]
		}
		reports, err := m.syncRemnawave(name, *dryRun)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(reports)
	case "remnawave-enable":
		if err := requireArgs(args, 0, "kuzrelay remnawave-enable"); err != nil {
			return err
		}
		if _, err := loadRemnawaveConfig(m.paths); err != nil {
			return err
		}
		return m.enableRemnawaveSync()
	case "remnawave-disable":
		if err := requireArgs(args, 0, "kuzrelay remnawave-disable"); err != nil {
			return err
		}
		return m.disableRemnawaveSync()
	case "remnawave-status":
		if err := requireArgs(args, 0, "kuzrelay remnawave-status"); err != nil {
			return err
		}
		_, err := runCommand(false, "systemctl", "status", "kuzrelay-remnawave-sync.timer", "--no-pager", "-l")
		return err
	case "api-init":
		flags := flag.NewFlagSet(command, flag.ContinueOnError)
		bind := flags.String("bind", "0.0.0.0:8787", "API bind endpoint")
		pool := flags.String("pool", "127.77.0.0/24", "loopback allocation pool")
		relayPort := flags.Int("relay-port", 19443, "Xray-facing relay port")
		controlRange := flags.String("control-range", "20000-20999", "FRP control port range")
		uses := flags.Int("token-uses", 1, "initial token uses")
		ttl := flags.Int("token-ttl", 3600, "initial token TTL seconds")
		forceCert := flags.Bool("force-cert", false, "replace API certificate")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if err := requireArgs(flags.Args(), 1, "kuzrelay api-init [options] ENTRY_IP"); err != nil {
			return err
		}
		bindHost, bindPort, err := parseEndpoint(*bind)
		if err != nil {
			return err
		}
		controlStart, controlEnd, err := parsePortRange(*controlRange)
		if err != nil {
			return err
		}
		config := APIConfig{BindHost: bindHost, BindPort: bindPort, AdvertiseHost: flags.Args()[0], Pool: *pool, ListenPort: *relayPort, ControlStart: controlStart, ControlEnd: controlEnd}
		apiURL, token, fingerprint, err := initializeAPI(m, config, *uses, time.Duration(*ttl)*time.Second, *forceCert)
		if err != nil {
			return err
		}
		fmt.Println("API ready:", apiURL)
		fmt.Println("SHA256 fingerprint:", fingerprint)
		printJoinCommand(apiURL, token, fingerprint, "EXIT_NAME", 9443, false)
		return nil
	case "api-token":
		flags := flag.NewFlagSet(command, flag.ContinueOnError)
		uses := flags.Int("uses", 1, "token uses")
		ttl := flags.Int("ttl", 3600, "TTL seconds")
		name := flags.String("name", "EXIT_NAME", "exit name")
		targetPort := flags.Int("target-port", 9443, "exit target port")
		publicPort := flags.Int("public-port", 0, "public TCP listener port on entry")
		proxyProtocol := flags.Bool("proxy-protocol", false, "preserve client IP with PROXY protocol v2")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if len(flags.Args()) != 0 {
			return errors.New("api-token accepts options only")
		}
		if err := validateName(*name); err != nil {
			return err
		}
		if err := validatePort(*targetPort); err != nil {
			return err
		}
		claims := tokenClaims{}
		if *name != "EXIT_NAME" {
			claims.Name = *name
		}
		if *publicPort != 0 {
			if err := validatePort(*publicPort); err != nil {
				return err
			}
			if claims.Name == "" {
				return errors.New("--public-port requires an explicit --name")
			}
			claims.ListenHost, claims.ListenPort = "0.0.0.0", *publicPort
		}
		config, err := loadAPIConfig(m.paths)
		if err != nil {
			return err
		}
		token, err := (&TokenStore{path: m.paths.apiTokens()}).create(*uses, time.Duration(*ttl)*time.Second, claims)
		if err != nil {
			return err
		}
		fingerprint, err := certificateFingerprint(m.paths.apiCert())
		if err != nil {
			return err
		}
		printJoinCommand(fmt.Sprintf("https://%s:%d", config.AdvertiseHost, config.BindPort), token, fingerprint, *name, *targetPort, *proxyProtocol)
		return nil
	case "api-info":
		config, err := loadAPIConfig(m.paths)
		if err != nil {
			return err
		}
		fingerprint, err := certificateFingerprint(m.paths.apiCert())
		if err != nil {
			return err
		}
		fmt.Printf("url=https://%s:%d\nfingerprint=%s\npool=%s relay_port=%d control_range=%d-%d\n", config.AdvertiseHost, config.BindPort, fingerprint, config.Pool, config.ListenPort, config.ControlStart, config.ControlEnd)
		return nil
	case "api-serve":
		return serveAPI(m)
	case "api-status":
		_, err := runCommand(false, "systemctl", "status", "kuzrelay-api.service", "--no-pager", "-l")
		return err
	case "api-logs":
		flags := flag.NewFlagSet(command, flag.ContinueOnError)
		lines := flags.Int("n", 50, "lines")
		follow := flags.Bool("f", false, "follow")
		if err := flags.Parse(args); err != nil {
			return err
		}
		journalArgs := []string{"-u", "kuzrelay-api.service", "--no-pager", "-n", strconv.Itoa(*lines)}
		if *follow {
			journalArgs = append(journalArgs, "-f")
		}
		_, err := runCommand(false, "journalctl", journalArgs...)
		return err
	case "join":
		flags := flag.NewFlagSet(command, flag.ContinueOnError)
		targetHost := flags.String("target-host", "127.0.0.1", "local target host")
		shards := flags.Int("shards", 1, "independent routes")
		replace := flags.Bool("replace", false, "replace route")
		proxyProtocol := flags.Bool("proxy-protocol", false, "preserve client IP with PROXY protocol v2")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if err := requireArgs(flags.Args(), 5, "kuzrelay join [options] NAME API_URL TOKEN FINGERPRINT TARGET_PORT"); err != nil {
			return err
		}
		targetPort, err := parsePort(flags.Args()[4])
		if err != nil {
			return err
		}
		relays, err := joinAPI(m, flags.Args()[0], flags.Args()[1], flags.Args()[2], flags.Args()[3], *targetHost, targetPort, *shards, *proxyProtocol, *replace)
		if err != nil {
			return err
		}
		for _, relay := range relays {
			fmt.Printf("%s: %s -> %s active\n", relay.Name, relay.listen(), relay.target())
		}
		return nil
	case "entry-add":
		flags := flag.NewFlagSet(command, flag.ContinueOnError)
		pool := flags.String("pool", "127.77.0.0/24", "loopback pool")
		controlRange := flags.String("control-range", "20000-20999", "control range")
		public := flags.Bool("public", false, "listen publicly on 0.0.0.0")
		replace := flags.Bool("replace", false, "replace")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if err := requireArgs(flags.Args(), 2, "kuzrelay entry-add [options] NAME RELAY_PORT"); err != nil {
			return err
		}
		relayPort, err := parsePort(flags.Args()[1])
		if err != nil {
			return err
		}
		start, end, err := parsePortRange(*controlRange)
		if err != nil {
			return err
		}
		listenHost := ""
		if *public {
			listenHost = "0.0.0.0"
		}
		route, err := m.provisionEntry(flags.Args()[0], listenHost, relayPort, *pool, start, end, *replace)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"name": route.Name, "listen": route.listen(), "control_port": route.ControlPort, "auth_token": route.AuthToken})
	case "add":
		flags := flag.NewFlagSet(command, flag.ContinueOnError)
		listen := flags.String("listen", "", "allocated entry endpoint")
		target := flags.String("target", "127.0.0.1:9443", "local target")
		noStart := flags.Bool("no-start", false, "do not start")
		replace := flags.Bool("replace", false, "replace")
		proxyProtocol := flags.Bool("proxy-protocol", false, "preserve client IP with PROXY protocol v2")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if err := requireArgs(flags.Args(), 4, "kuzrelay add --listen HOST:PORT [options] NAME ENTRY_HOST CONTROL_PORT AUTH_TOKEN"); err != nil {
			return err
		}
		if *listen == "" {
			return errors.New("--listen is required")
		}
		listenHost, listenPort, err := parseEndpoint(*listen)
		if err != nil {
			return err
		}
		targetHost, targetPort, err := parseEndpoint(*target)
		if err != nil {
			return err
		}
		controlPort, err := parsePort(flags.Args()[2])
		if err != nil {
			return err
		}
		relay := Relay{Name: flags.Args()[0], EntryHost: flags.Args()[1], ControlPort: controlPort, ListenHost: listenHost, ListenPort: listenPort, TargetHost: targetHost, TargetPort: targetPort, AuthToken: flags.Args()[3], ProxyProtocol: *proxyProtocol}
		return m.addRelay(relay, !*noStart, *replace)
	case "balance-add":
		flags := flag.NewFlagSet(command, flag.ContinueOnError)
		timeout := flags.Int("dial-timeout", 3, "backend dial timeout seconds")
		replace := flags.Bool("replace", false, "replace balancer")
		proxyProtocol := flags.Bool("proxy-protocol", false, "preserve client IP with PROXY protocol v2")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if len(flags.Args()) < 4 {
			return errors.New("usage: kuzrelay balance-add [options] NAME LISTEN BACKEND BACKEND...")
		}
		listenHost, listenPort, err := parseEndpoint(flags.Args()[1])
		if err != nil {
			return err
		}
		backends := make([]string, 0, len(flags.Args())-2)
		for _, value := range flags.Args()[2:] {
			host, port, err := parseEndpoint(value)
			if err != nil {
				return err
			}
			backends = append(backends, formatEndpoint(host, port))
		}
		balancer := Balancer{Name: flags.Args()[0], ListenHost: listenHost, ListenPort: listenPort, Backends: backends, DialTimeout: *timeout, ProxyProtocol: *proxyProtocol}
		if err := m.addBalancer(balancer, *replace); err != nil {
			return err
		}
		if err := m.enableBalancer(balancer.Name); err != nil {
			return err
		}
		fmt.Printf("%s: %s -> %s policy=round-robin active\n", balancer.Name, balancer.listen(), strings.Join(balancer.Backends, ","))
		return nil
	case "balance-serve":
		if err := requireArgs(args, 1, "kuzrelay balance-serve NAME"); err != nil {
			return err
		}
		balancer, err := m.loadBalancer(args[0])
		if err != nil {
			return err
		}
		return serveBalancer(balancer, func() (Balancer, error) { return m.loadBalancer(args[0]) })
	case "balance-weight":
		if len(args) < 2 {
			return errors.New("usage: kuzrelay balance-weight NAME BACKEND=WEIGHT...")
		}
		weights := make(map[string]int, len(args)-1)
		for _, mapping := range args[1:] {
			parts := strings.SplitN(mapping, "=", 2)
			if len(parts) != 2 {
				return fmt.Errorf("weight must use BACKEND=WEIGHT: %s", mapping)
			}
			host, port, err := parseEndpoint(parts[0])
			if err != nil {
				return err
			}
			weight, err := strconv.Atoi(parts[1])
			if err != nil {
				return fmt.Errorf("invalid weight for %s", parts[0])
			}
			weights[formatEndpoint(host, port)] = weight
		}
		return m.setBalancerWeights(args[0], weights)
	case "balance-list":
		balancers, err := m.balancers()
		if err != nil {
			return err
		}
		fmt.Printf("%-20s %-10s %-22s %s\n", "NAME", "STATE", "LISTEN", "BACKENDS")
		for _, balancer := range balancers {
			_, active, _ := serviceState(balancerUnitName(balancer.Name))
			fmt.Printf("%-20s %-10s %-22s %s\n", balancer.Name, active, balancer.listen(), strings.Join(balancer.Backends, ","))
		}
		return nil
	case "balance-status":
		if err := requireArgs(args, 1, "kuzrelay balance-status NAME"); err != nil {
			return err
		}
		if _, err := m.loadBalancer(args[0]); err != nil {
			return err
		}
		_, err := runCommand(false, "systemctl", "status", balancerUnitName(args[0]), "--no-pager", "-l")
		return err
	case "balance-logs":
		flags := flag.NewFlagSet(command, flag.ContinueOnError)
		lines := flags.Int("n", 50, "lines")
		follow := flags.Bool("f", false, "follow")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if err := requireArgs(flags.Args(), 1, "kuzrelay balance-logs [-n N] [-f] NAME"); err != nil {
			return err
		}
		journalArgs := []string{"-u", balancerUnitName(flags.Args()[0]), "--no-pager", "-n", strconv.Itoa(*lines)}
		if *follow {
			journalArgs = append(journalArgs, "-f")
		}
		_, err := runCommand(false, "journalctl", journalArgs...)
		return err
	case "balance-restart":
		if err := requireArgs(args, 1, "kuzrelay balance-restart NAME"); err != nil {
			return err
		}
		if _, err := m.loadBalancer(args[0]); err != nil {
			return err
		}
		_, err := runCommand(false, "systemctl", "restart", balancerUnitName(args[0]))
		return err
	case "balance-remove":
		if err := requireArgs(args, 1, "kuzrelay balance-remove NAME"); err != nil {
			return err
		}
		return m.removeBalancer(args[0])
	case "list":
		relays, err := m.relays()
		if err != nil {
			return err
		}
		fmt.Printf("%-20s %-10s %-24s %-22s %s\n", "NAME", "STATE", "ENTRY", "LISTEN", "TARGET")
		for _, relay := range relays {
			_, active, _ := serviceState(unitName(relay.Name))
			fmt.Printf("%-20s %-10s %-24s %-22s %s\n", relay.Name, active, fmt.Sprintf("%s:%d", relay.EntryHost, relay.ControlPort), relay.listen(), relay.target())
		}
		return nil
	case "entry-list":
		routes, err := m.entries()
		if err != nil {
			return err
		}
		fmt.Printf("%-20s %-10s %-22s %s\n", "NAME", "STATE", "LISTEN", "CONTROL")
		for _, route := range routes {
			_, active, _ := serviceState(entryUnitName(route.Name))
			fmt.Printf("%-20s %-10s %-22s 0.0.0.0:%d\n", route.Name, active, route.listen(), route.ControlPort)
		}
		return nil
	case "check":
		if err := requireArgs(args, 1, "kuzrelay check NAME"); err != nil {
			return err
		}
		relay, err := m.loadRelay(args[0])
		if err != nil {
			return err
		}
		enabled, active, pid := serviceState(unitName(relay.Name))
		fmt.Printf("enabled=%s active=%s pid=%s\ncontrol=%s:%d listen=%s target=%s\n", enabled, active, pid, relay.EntryHost, relay.ControlPort, relay.listen(), relay.target())
		if active != "active" {
			return errors.New("relay is not active")
		}
		return nil
	case "status":
		if err := requireArgs(args, 1, "kuzrelay status NAME"); err != nil {
			return err
		}
		if _, err := m.loadRelay(args[0]); err != nil {
			return err
		}
		_, err := runCommand(false, "systemctl", "status", unitName(args[0]), "--no-pager", "-l")
		return err
	case "logs":
		flags := flag.NewFlagSet(command, flag.ContinueOnError)
		lines := flags.Int("n", 50, "lines")
		follow := flags.Bool("f", false, "follow")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if err := requireArgs(flags.Args(), 1, "kuzrelay logs [-n N] [-f] NAME"); err != nil {
			return err
		}
		journalArgs := []string{"-u", unitName(flags.Args()[0]), "--no-pager", "-n", strconv.Itoa(*lines)}
		if *follow {
			journalArgs = append(journalArgs, "-f")
		}
		_, err := runCommand(false, "journalctl", journalArgs...)
		return err
	case "start", "stop", "restart":
		if err := requireArgs(args, 1, "kuzrelay "+command+" NAME"); err != nil {
			return err
		}
		if _, err := m.loadRelay(args[0]); err != nil {
			return err
		}
		_, err := runCommand(false, "systemctl", command, unitName(args[0]))
		return err
	case "remove":
		if err := requireArgs(args, 1, "kuzrelay remove NAME"); err != nil {
			return err
		}
		return m.removeRelay(args[0])
	case "entry-remove":
		if err := requireArgs(args, 1, "kuzrelay entry-remove NAME"); err != nil {
			return err
		}
		return m.removeEntry(args[0])
	case "endpoint":
		flags := flag.NewFlagSet(command, flag.ContinueOnError)
		asJSON := flags.Bool("json", false, "JSON output")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if err := requireArgs(flags.Args(), 1, "kuzrelay endpoint [--json] NAME"); err != nil {
			return err
		}
		relay, err := m.loadRelay(flags.Args()[0])
		if err != nil {
			return err
		}
		if *asJSON {
			return json.NewEncoder(os.Stdout).Encode(map[string]any{"address": relay.ListenHost, "port": relay.ListenPort})
		}
		fmt.Println(relay.listen())
		return nil
	case "export":
		if err := requireArgs(args, 1, "kuzrelay export NAME"); err != nil {
			return err
		}
		relay, err := m.loadRelay(args[0])
		if err != nil {
			return err
		}
		data, err := os.ReadFile(m.paths.frpcConfig(relay.Name))
		if err == nil {
			_, err = os.Stdout.Write(data)
		}
		return err
	case "doctor":
		failed := false
		checks := []string{"systemctl", "journalctl", "curl", "ping", "tar", "sha256sum"}
		for _, binary := range checks {
			path, err := exec.LookPath(binary)
			ok := err == nil
			if !ok {
				path = "not found"
				failed = true
			}
			fmt.Printf("%-4s %-12s %s\n", map[bool]string{true: "OK", false: "FAIL"}[ok], binary, path)
		}
		for _, path := range []string{frpcBinary, frpsBinary} {
			ok := fileExists(path)
			if !ok {
				failed = true
			}
			fmt.Printf("%-4s %-12s %s\n", map[bool]string{true: "OK", false: "FAIL"}[ok], strings.TrimPrefix(path, "/opt/frp/"), path)
		}
		if failed {
			return errors.New("doctor checks failed")
		}
		return nil
	default:
		usage()
		return fmt.Errorf("unknown command: %s", command)
	}
}

func main() {
	paths := systemPaths()
	manager := newManager(paths)
	if len(os.Args) > 1 {
		if os.Args[1] == "--version" || os.Args[1] == "version" {
			fmt.Printf("kuzrelay %s\n", version)
			return
		}
		if os.Args[1] == "--help" || os.Args[1] == "help" {
			usage()
			return
		}
	}
	if err := manager.initialize(); err != nil {
		fail(err)
	}
	if err := runCLI(manager, os.Args[1:]); err != nil {
		fail(err)
	}
}
