package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestEnrollmentTokenUses(t *testing.T) {
	store := &TokenStore{path: filepath.Join(t.TempDir(), "tokens.json")}
	token, err := store.create(2, time.Minute, tokenClaims{})
	if err != nil {
		t.Fatal(err)
	}
	for index := 0; index < 2; index++ {
		_, accepted, err := store.consume(token, "nl")
		if err != nil || !accepted {
			t.Fatalf("use %d: %v %v", index, accepted, err)
		}
	}
	_, accepted, err := store.consume(token, "nl")
	if err != nil || accepted {
		t.Fatalf("token remained valid: %v %v", accepted, err)
	}
}

func TestWrongTokenDoesNotConsumeValidToken(t *testing.T) {
	store := &TokenStore{path: filepath.Join(t.TempDir(), "tokens.json")}
	token, err := store.create(1, time.Minute, tokenClaims{})
	if err != nil {
		t.Fatal(err)
	}
	_, accepted, err := store.consume("wrong", "nl")
	if err != nil || accepted {
		t.Fatal("wrong token accepted")
	}
	_, accepted, err = store.consume(token, "nl")
	if err != nil || !accepted {
		t.Fatal("valid token was consumed")
	}
}

func TestPublicTokenClaimsAndNameRestriction(t *testing.T) {
	store := &TokenStore{path: filepath.Join(t.TempDir(), "tokens.json")}
	token, err := store.create(1, time.Minute, tokenClaims{Name: "eu-01", ListenHost: "0.0.0.0", ListenPort: 25570})
	if err != nil {
		t.Fatal(err)
	}
	if _, accepted, err := store.consume(token, "eu-02"); err != nil || accepted {
		t.Fatal("token was accepted for the wrong route name")
	}
	claims, accepted, err := store.consume(token, "eu-01")
	if err != nil || !accepted {
		t.Fatal("token was not accepted for its route")
	}
	if claims.ListenHost != "0.0.0.0" || claims.ListenPort != 25570 {
		t.Fatalf("unexpected claims: %#v", claims)
	}
}

func TestCertificateFingerprint(t *testing.T) {
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "api.crt"), filepath.Join(dir, "api.key")
	if err := generateCertificate(cert, key, "192.0.2.10"); err != nil {
		t.Fatal(err)
	}
	fingerprint, err := certificateFingerprint(cert)
	if err != nil {
		t.Fatal(err)
	}
	normalized, err := normalizeFingerprint(fingerprint)
	if err != nil || normalized != fingerprint {
		t.Fatalf("invalid fingerprint: %s %v", normalized, err)
	}
}

func TestPinnedEnrollment(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/enroll" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(enrollResponse{
			Name: "nl", EntryHost: "192.0.2.10", ControlPort: 20000,
			ListenHost: "127.77.0.2", ListenPort: 19443, AuthToken: "x",
		})
	}))
	defer server.Close()
	digest := sha256.Sum256(server.Certificate().Raw)
	fingerprint := hex.EncodeToString(digest[:])
	response, err := pinnedEnroll(server.URL, fingerprint, "token", "nl", false)
	if err != nil {
		t.Fatal(err)
	}
	if response.ControlPort != 20000 || response.ListenHost != "127.77.0.2" {
		t.Fatalf("unexpected response: %#v", response)
	}
	if _, err := pinnedEnroll(server.URL, "00"+fingerprint[2:], "token", "nl", false); err == nil {
		t.Fatal("mismatched certificate fingerprint was accepted")
	}
}
