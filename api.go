package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

type tokenRecord struct {
	Hash       string `json:"hash"`
	Uses       int    `json:"uses"`
	ExpiresAt  int64  `json:"expires_at"`
	Name       string `json:"name,omitempty"`
	ListenHost string `json:"listen_host,omitempty"`
	ListenPort int    `json:"listen_port,omitempty"`
}

type tokenFile struct {
	Tokens []tokenRecord `json:"tokens"`
}

type TokenStore struct {
	path string
	mu   sync.Mutex
}

func (s *TokenStore) read() (tokenFile, error) {
	var state tokenFile
	err := loadJSON(s.path, &state)
	if os.IsNotExist(err) {
		return state, nil
	}
	return state, err
}

func (s *TokenStore) write(state tokenFile) error { return atomicJSON(s.path, state, 0o600) }

type tokenClaims struct {
	Name       string
	ListenHost string
	ListenPort int
}

func (s *TokenStore) create(uses int, ttl time.Duration, claims tokenClaims) (string, error) {
	if uses < 1 || uses > 128 {
		return "", errors.New("token uses must be between 1 and 128")
	}
	if ttl < time.Minute || ttl > 24*time.Hour {
		return "", errors.New("token TTL must be between 60 and 86400 seconds")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var result string
	err := withFileLock(s.path+".lock", func() error {
		state, err := s.read()
		if err != nil {
			return err
		}
		now := time.Now().Unix()
		retained := state.Tokens[:0]
		for _, item := range state.Tokens {
			if item.ExpiresAt > now {
				retained = append(retained, item)
			}
		}
		result, err = randomToken()
		if err != nil {
			return err
		}
		digest := sha256.Sum256([]byte(result))
		state.Tokens = append(retained, tokenRecord{
			Hash: hex.EncodeToString(digest[:]), Uses: uses, ExpiresAt: time.Now().Add(ttl).Unix(),
			Name: claims.Name, ListenHost: claims.ListenHost, ListenPort: claims.ListenPort,
		})
		return s.write(state)
	})
	return result, err
}

func (s *TokenStore) consume(token, name string) (tokenRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	accepted := false
	var selected tokenRecord
	err := withFileLock(s.path+".lock", func() error {
		state, err := s.read()
		if err != nil {
			return err
		}
		now := time.Now().Unix()
		digest := sha256.Sum256([]byte(token))
		candidate := hex.EncodeToString(digest[:])
		retained := make([]tokenRecord, 0, len(state.Tokens))
		for _, item := range state.Tokens {
			if item.ExpiresAt <= now {
				continue
			}
			if !accepted && subtleEqual(item.Hash, candidate) && (item.Name == "" || item.Name == name) {
				accepted = true
				selected = item
				item.Uses--
			}
			if item.Uses > 0 {
				retained = append(retained, item)
			}
		}
		state.Tokens = retained
		return s.write(state)
	})
	return selected, accepted, err
}

func subtleEqual(left, right string) bool {
	return subtle.ConstantTimeCompare([]byte(left), []byte(right)) == 1
}

func normalizeFingerprint(value string) (string, error) {
	value = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(value), ":", ""))
	decoded, err := hex.DecodeString(value)
	if err != nil || len(decoded) != sha256.Size {
		return "", errors.New("certificate fingerprint must be a SHA-256 hex string")
	}
	return value, nil
}

func generateCertificate(certPath, keyPath, advertiseHost string) error {
	ip := net.ParseIP(advertiseHost)
	if ip == nil {
		return errors.New("API advertise host must be an IP address")
	}
	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return err
	}
	now := time.Now()
	template := x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: advertiseHost},
		NotBefore:    now.Add(-time.Hour), NotAfter: now.AddDate(2, 3, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IPAddresses: []net.IP{ip},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &privateKey.PublicKey, privateKey)
	if err != nil {
		return err
	}
	keyDER, err := x509.MarshalECPrivateKey(privateKey)
	if err != nil {
		return err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := atomicWrite(certPath, certPEM, 0o644); err != nil {
		return err
	}
	return atomicWrite(keyPath, keyPEM, 0o600)
}

func certificateFingerprint(certPath string) (string, error) {
	data, err := os.ReadFile(certPath)
	if err != nil {
		return "", err
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" {
		return "", errors.New("invalid API certificate")
	}
	digest := sha256.Sum256(block.Bytes)
	return hex.EncodeToString(digest[:]), nil
}

func loadAPIConfig(paths Paths) (APIConfig, error) {
	var config APIConfig
	if err := loadJSON(paths.apiConfig(), &config); err != nil {
		if os.IsNotExist(err) {
			return config, errors.New("API is not initialized; run api-init")
		}
		return config, err
	}
	if config.ControlStart == 0 {
		return config, errors.New("API uses the obsolete SSH format; run api-init again")
	}
	return config, nil
}

func initializeAPI(m *Manager, config APIConfig, uses int, ttl time.Duration, forceCert bool) (string, string, string, error) {
	if net.ParseIP(config.AdvertiseHost) == nil {
		return "", "", "", errors.New("API advertise host must be an IP address")
	}
	if _, _, err := net.ParseCIDR(config.Pool); err != nil {
		return "", "", "", err
	}
	if _, err := loopbackCandidates(config.Pool); err != nil {
		return "", "", "", err
	}
	for _, port := range []int{config.BindPort, config.ListenPort, config.ControlStart, config.ControlEnd} {
		if err := validatePort(port); err != nil {
			return "", "", "", err
		}
	}
	if config.ControlStart > config.ControlEnd {
		return "", "", "", errors.New("control range start must not exceed end")
	}
	if err := requireFRP(); err != nil {
		return "", "", "", err
	}
	if forceCert || !fileExists(m.paths.apiCert()) || !fileExists(m.paths.apiKey()) {
		if err := generateCertificate(m.paths.apiCert(), m.paths.apiKey(), config.AdvertiseHost); err != nil {
			return "", "", "", err
		}
	}
	if err := atomicJSON(m.paths.apiConfig(), config, 0o600); err != nil {
		return "", "", "", err
	}
	if !fileExists(m.paths.apiTokens()) {
		if err := atomicJSON(m.paths.apiTokens(), tokenFile{}, 0o600); err != nil {
			return "", "", "", err
		}
	}
	unit := fmt.Sprintf(`[Unit]
Description=KuzRelay enrollment API
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=/usr/local/bin/kuzrelay api-serve
Restart=always
RestartSec=3
LimitNOFILE=65536
NoNewPrivileges=yes
PrivateTmp=yes
ProtectHome=yes
ProtectSystem=strict
ReadWritePaths=%s %s

[Install]
WantedBy=multi-user.target
`, m.paths.Base, m.paths.Units)
	if err := atomicWrite(m.paths.Units+string(os.PathSeparator)+"kuzrelay-api.service", []byte(unit), 0o644); err != nil {
		return "", "", "", err
	}
	if _, err := runCommand(false, "systemctl", "daemon-reload"); err != nil {
		return "", "", "", err
	}
	if _, err := runCommand(false, "systemctl", "enable", "kuzrelay-api.service"); err != nil {
		return "", "", "", err
	}
	if _, err := runCommand(false, "systemctl", "restart", "kuzrelay-api.service"); err != nil {
		return "", "", "", err
	}
	store := &TokenStore{path: m.paths.apiTokens()}
	token, err := store.create(uses, ttl, tokenClaims{})
	if err != nil {
		return "", "", "", err
	}
	fingerprint, err := certificateFingerprint(m.paths.apiCert())
	if err != nil {
		return "", "", "", err
	}
	return fmt.Sprintf("https://%s:%d", config.AdvertiseHost, config.BindPort), token, fingerprint, nil
}

func fileExists(path string) bool { _, err := os.Stat(path); return err == nil }

type enrollRequest struct {
	Name    string `json:"name"`
	Token   string `json:"token"`
	Replace bool   `json:"replace"`
}
type enrollResponse struct {
	Name        string `json:"name"`
	EntryHost   string `json:"entry_host"`
	ControlPort int    `json:"control_port"`
	ListenHost  string `json:"listen_host"`
	ListenPort  int    `json:"listen_port"`
	AuthToken   string `json:"auth_token"`
}

func jsonResponse(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func serveAPI(m *Manager) error {
	config, err := loadAPIConfig(m.paths)
	if err != nil {
		return err
	}
	store := &TokenStore{path: m.paths.apiTokens()}
	semaphore := make(chan struct{}, 32)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case semaphore <- struct{}{}:
			defer func() { <-semaphore }()
		default:
			jsonResponse(w, 503, map[string]string{"error": "busy"})
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/v1/health" {
			jsonResponse(w, 200, map[string]any{"status": "ok", "version": 2, "transport": "frp"})
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/enroll" {
			jsonResponse(w, 404, map[string]string{"error": "not found"})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		var request enrollRequest
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil {
			jsonResponse(w, 400, map[string]string{"error": "invalid request"})
			return
		}
		if err := validateName(request.Name); err != nil {
			jsonResponse(w, 400, map[string]string{"error": err.Error()})
			return
		}
		claims, accepted, err := store.consume(request.Token, request.Name)
		if err != nil {
			jsonResponse(w, 500, map[string]string{"error": "token store failure"})
			return
		}
		if !accepted {
			jsonResponse(w, 403, map[string]string{"error": "invalid or expired enrollment token"})
			return
		}
		listenHost, listenPort := claims.ListenHost, config.ListenPort
		if claims.ListenPort != 0 {
			listenPort = claims.ListenPort
		}
		route, err := m.provisionEntry(request.Name, listenHost, listenPort, config.Pool, config.ControlStart, config.ControlEnd, request.Replace)
		if err != nil {
			jsonResponse(w, 400, map[string]string{"error": err.Error()})
			return
		}
		jsonResponse(w, 201, enrollResponse{Name: route.Name, EntryHost: config.AdvertiseHost, ControlPort: route.ControlPort, ListenHost: route.ListenHost, ListenPort: route.ListenPort, AuthToken: route.AuthToken})
	})
	server := &http.Server{Addr: net.JoinHostPort(config.BindHost, strconv.Itoa(config.BindPort)), Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
	log.Printf("enrollment API listening on %s", server.Addr)
	return server.ListenAndServeTLS(m.paths.apiCert(), m.paths.apiKey())
}

func pinnedEnroll(apiURL, fingerprint, token, name string, replace bool) (enrollResponse, error) {
	var response enrollResponse
	parsed, err := url.Parse(apiURL)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" {
		return response, errors.New("API URL must use https://IP:PORT")
	}
	expected, err := normalizeFingerprint(fingerprint)
	if err != nil {
		return response, err
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}
	tlsConfig.VerifyConnection = func(state tls.ConnectionState) error {
		if len(state.PeerCertificates) == 0 {
			return errors.New("API returned no certificate")
		}
		digest := sha256.Sum256(state.PeerCertificates[0].Raw)
		if !subtleEqual(hex.EncodeToString(digest[:]), expected) {
			return errors.New("API certificate fingerprint mismatch")
		}
		return nil
	}
	client := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{TLSClientConfig: tlsConfig, ForceAttemptHTTP2: true}}
	body, _ := json.Marshal(enrollRequest{Name: name, Token: token, Replace: replace})
	request, err := http.NewRequestWithContext(context.Background(), http.MethodPost, strings.TrimRight(apiURL, "/")+"/v1/enroll", strings.NewReader(string(body)))
	if err != nil {
		return response, err
	}
	request.Header.Set("Content-Type", "application/json")
	httpResponse, err := client.Do(request)
	if err != nil {
		return response, err
	}
	defer httpResponse.Body.Close()
	limited, err := io.ReadAll(io.LimitReader(httpResponse.Body, 64<<10))
	if err != nil {
		return response, err
	}
	if httpResponse.StatusCode != 201 {
		var apiError map[string]string
		_ = json.Unmarshal(limited, &apiError)
		if message := apiError["error"]; message != "" {
			return response, errors.New(message)
		}
		return response, fmt.Errorf("API returned HTTP %d", httpResponse.StatusCode)
	}
	if err := json.Unmarshal(limited, &response); err != nil {
		return response, err
	}
	return response, nil
}

func joinAPI(m *Manager, name, apiURL, token, fingerprint, targetHost string, targetPort, shards int, proxyProtocol, replace bool) ([]Relay, error) {
	if shards < 1 || shards > 32 {
		return nil, errors.New("shards must be between 1 and 32")
	}
	result := make([]Relay, 0, shards)
	for index := 1; index <= shards; index++ {
		routeName := name
		if shards > 1 {
			routeName = fmt.Sprintf("%s-%d", name, index)
		}
		if fileExists(m.paths.relay(routeName)) && !replace {
			return nil, fmt.Errorf("relay already exists: %s; use --replace", routeName)
		}
		enrollment, err := pinnedEnroll(apiURL, fingerprint, token, routeName, replace)
		if err != nil {
			return nil, err
		}
		relay := Relay{Name: routeName, EntryHost: enrollment.EntryHost, ControlPort: enrollment.ControlPort, ListenHost: enrollment.ListenHost, ListenPort: enrollment.ListenPort, TargetHost: targetHost, TargetPort: targetPort, AuthToken: enrollment.AuthToken, ProxyProtocol: proxyProtocol}
		if err := m.addRelay(relay, true, replace); err != nil {
			return nil, err
		}
		result = append(result, relay)
	}
	return result, nil
}
