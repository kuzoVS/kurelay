package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestVersionComparison(t *testing.T) {
	tests := []struct {
		left, right string
		want        int
	}{
		{"1.1.0", "v1.1.0", 0},
		{"1.0.9", "1.1.0", -1},
		{"2.0.0", "1.9.9", 1},
	}
	for _, test := range tests {
		got, err := compareVersions(test.left, test.right)
		if err != nil || got != test.want {
			t.Fatalf("compare %s %s: got %d, %v", test.left, test.right, got, err)
		}
	}
	for _, invalid := range []string{"1.0", "v1.0.x", "1.0.0-beta"} {
		if _, err := parseVersion(invalid); err == nil {
			t.Fatalf("accepted invalid version %q", invalid)
		}
	}
}

func TestChecksumFor(t *testing.T) {
	payload := []byte("kuzrelay")
	digest := sha256.Sum256(payload)
	want := hex.EncodeToString(digest[:])
	manifest := []byte(want + "  kuzrelay-linux-amd64\n")
	got, err := checksumFor(manifest, "kuzrelay-linux-amd64")
	if err != nil || got != want {
		t.Fatalf("got %s, %v", got, err)
	}
	if _, err := checksumFor(manifest, "kuzrelay-linux-arm64"); err == nil {
		t.Fatal("accepted missing asset")
	}
}

func TestReplaceExecutable(t *testing.T) {
	target := filepath.Join(t.TempDir(), "kuzrelay")
	if err := os.WriteFile(target, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := replaceExecutable(target, []byte("new")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != "new" {
		t.Fatalf("got %q, %v", data, err)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o755 {
		t.Fatalf("unexpected mode: %v", info.Mode())
	}
}
