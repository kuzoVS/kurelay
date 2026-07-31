package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	releaseAPI  = "https://api.github.com/repos/kuzoVS/kuzrelay/releases/latest"
	releaseBase = "https://github.com/kuzoVS/kuzrelay/releases/download"
)

var updateHTTPClient = &http.Client{Timeout: 60 * time.Second}

type githubRelease struct {
	TagName string `json:"tag_name"`
}

func latestRelease() (string, error) {
	request, err := http.NewRequest(http.MethodGet, releaseAPI, nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", "kuzrelay/"+version)
	response, err := updateHTTPClient.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GitHub release API returned %s", response.Status)
	}
	var release githubRelease
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&release); err != nil {
		return "", err
	}
	if _, err := parseVersion(release.TagName); err != nil {
		return "", fmt.Errorf("invalid latest release tag: %w", err)
	}
	return normalizeVersion(release.TagName), nil
}

func parseVersion(value string) ([3]int, error) {
	var result [3]int
	value = strings.TrimPrefix(strings.TrimSpace(value), "v")
	parts := strings.Split(value, ".")
	if len(parts) != 3 {
		return result, errors.New("version must use MAJOR.MINOR.PATCH")
	}
	for index, part := range parts {
		if part == "" || strings.TrimLeft(part, "0123456789") != "" {
			return result, errors.New("version must contain numbers only")
		}
		number, err := strconv.Atoi(part)
		if err != nil || number < 0 {
			return result, errors.New("invalid version number")
		}
		result[index] = number
	}
	return result, nil
}

func normalizeVersion(value string) string {
	return "v" + strings.TrimPrefix(strings.TrimSpace(value), "v")
}

func compareVersions(left, right string) (int, error) {
	a, err := parseVersion(left)
	if err != nil {
		return 0, err
	}
	b, err := parseVersion(right)
	if err != nil {
		return 0, err
	}
	for index := range a {
		if a[index] < b[index] {
			return -1, nil
		}
		if a[index] > b[index] {
			return 1, nil
		}
	}
	return 0, nil
}

func downloadReleaseFile(tag, name string, maxBytes int64) ([]byte, error) {
	url := fmt.Sprintf("%s/%s/%s", releaseBase, tag, name)
	request, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", "kuzrelay/"+version)
	response, err := updateHTTPClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s returned %s", name, response.Status)
	}
	limited := io.LimitReader(response.Body, maxBytes+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("download %s exceeds size limit", name)
	}
	return data, nil
}

func checksumFor(data []byte, asset string) (string, error) {
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == asset {
			checksum := strings.ToLower(fields[0])
			decoded, err := hex.DecodeString(checksum)
			if err != nil || len(decoded) != sha256.Size {
				return "", errors.New("release checksum is invalid")
			}
			return checksum, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("checksum for %s was not found", asset)
}

func updateBinary(requested string, checkOnly, force bool) (bool, string, error) {
	tag := requested
	var err error
	if tag == "" {
		tag, err = latestRelease()
		if err != nil {
			return false, "", err
		}
	} else {
		tag = normalizeVersion(tag)
		if _, err := parseVersion(tag); err != nil {
			return false, "", err
		}
	}
	comparison, err := compareVersions(version, tag)
	if err != nil {
		return false, "", err
	}
	if comparison == 0 {
		return false, tag, nil
	}
	if comparison > 0 && !force {
		return false, tag, fmt.Errorf("refusing to downgrade from v%s to %s without --force", version, tag)
	}
	if checkOnly {
		return false, tag, nil
	}
	if runtime.GOOS != "linux" || (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") {
		return false, tag, fmt.Errorf("updates support linux amd64/arm64, got %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	asset := "kuzrelay-linux-" + runtime.GOARCH
	checksums, err := downloadReleaseFile(tag, "SHA256SUMS", 1<<20)
	if err != nil {
		return false, tag, err
	}
	want, err := checksumFor(checksums, asset)
	if err != nil {
		return false, tag, err
	}
	binary, err := downloadReleaseFile(tag, asset, 100<<20)
	if err != nil {
		return false, tag, err
	}
	digest := sha256.Sum256(binary)
	if hex.EncodeToString(digest[:]) != want {
		return false, tag, errors.New("downloaded binary checksum mismatch")
	}
	target := os.Getenv("KUZRELAY_UPDATE_TARGET")
	if target == "" {
		target = kuzrelayBinary
	}
	if err := replaceExecutable(target, binary); err != nil {
		return false, tag, err
	}
	return true, tag, nil
}

func replaceExecutable(target string, data []byte) error {
	directory := filepath.Dir(target)
	file, err := os.CreateTemp(directory, ".kuzrelay-update-*")
	if err != nil {
		return err
	}
	temporary := file.Name()
	defer os.Remove(temporary)
	if err := file.Chmod(0o755); err != nil {
		file.Close()
		return err
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(temporary, target)
}

func updateServiceUnit() string {
	return `[Unit]
Description=Update KuzRelay from checksum-verified GitHub release
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
ExecStart=/usr/local/bin/kuzrelay update
NoNewPrivileges=yes
PrivateTmp=yes
ProtectHome=yes
`
}

func updateTimerUnit() string {
	return `[Unit]
Description=Weekly KuzRelay update check

[Timer]
OnCalendar=weekly
Persistent=true
RandomizedDelaySec=6h

[Install]
WantedBy=timers.target
`
}

func (m *Manager) enableUpdates() error {
	if err := atomicWrite(filepath.Join(m.paths.Units, "kuzrelay-update.service"), []byte(updateServiceUnit()), 0o644); err != nil {
		return err
	}
	if err := atomicWrite(filepath.Join(m.paths.Units, "kuzrelay-update.timer"), []byte(updateTimerUnit()), 0o644); err != nil {
		return err
	}
	if _, err := runCommand(false, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	_, err := runCommand(false, "systemctl", "enable", "--now", "kuzrelay-update.timer")
	return err
}

func (m *Manager) disableUpdates() error {
	_, _ = runCommand(true, "systemctl", "disable", "--now", "kuzrelay-update.timer")
	_ = os.Remove(filepath.Join(m.paths.Units, "kuzrelay-update.timer"))
	_ = os.Remove(filepath.Join(m.paths.Units, "kuzrelay-update.service"))
	_, err := runCommand(false, "systemctl", "daemon-reload")
	return err
}

func (m *Manager) restartBinaryServices() {
	units := []string{"kuzrelay-api.service"}
	files, _ := filepath.Glob(filepath.Join(m.paths.Units, "kuzrelay-balance-*.service"))
	for _, file := range files {
		units = append(units, filepath.Base(file))
	}
	for _, unit := range units {
		if _, err := runCommand(true, "systemctl", "is-active", "--quiet", unit); err == nil {
			_, _ = runCommand(true, "systemctl", "restart", unit)
		}
	}
}
