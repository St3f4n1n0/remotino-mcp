// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

// Remote mode: cloudflared is downloaded at every start (latest release, into a
// private folder under %TEMP%), verified against the SHA-256 published in the
// release notes, used to expose the agent through a temporary Cloudflare quick
// tunnel and removed on exit. No account, no domain, no permanent file.
// Right before it runs it is hashed again through a handle that denies writes
// until the process has started.
//
// When the agent restarts elevated (request_elevation) the running tunnel is
// handed over to the new instance, so the public URL does not change.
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
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
)

var cloudflaredURLRe = regexp.MustCompile(`https://[a-z0-9-]+\.trycloudflare\.com`)

// tunnel describes the running quick tunnel.
type tunnel struct {
	url string
	pid int
	dir string // private folder with cloudflared.exe and its log
}

var (
	activeTunnel    *tunnel
	tunnelHandedOff atomic.Bool // set when an elevated instance takes over the tunnel
)

// cloudflaredAsset returns the release asset for this PC. Cloudflare publishes
// no native Windows ARM64 build: the x64 one runs under emulation.
func cloudflaredAsset() string {
	arch := runtime.GOARCH
	if runtime.GOOS == "windows" && arch == "arm64" {
		arch = "amd64"
	}
	name := fmt.Sprintf("cloudflared-%s-%s", runtime.GOOS, arch)
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

// downloadCloudflared downloads the latest cloudflared into a new private
// folder and checks its SHA-256 against the one in the release notes.
func downloadCloudflared() (dir, exe, sum string, err error) {
	asset := cloudflaredAsset()
	client := &http.Client{Timeout: 3 * time.Minute}

	// 1. Release metadata: tag, asset URL and published checksums.
	req, _ := http.NewRequest("GET", "https://api.github.com/repos/cloudflare/cloudflared/releases/latest", nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "remotino-agent/"+version)
	resp, err := client.Do(req)
	if err != nil {
		return "", "", "", fmt.Errorf(tr("GitHub non raggiungibile (serve internet): %v",
			"GitHub unreachable (internet required): %v"), err)
	}
	var rel struct {
		Tag    string `json:"tag_name"`
		Body   string `json:"body"`
		Assets []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		} `json:"assets"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&rel)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK {
		return "", "", "", fmt.Errorf(tr("informazioni sulla release di cloudflared non disponibili (HTTP %d)",
			"cloudflared release information unavailable (HTTP %d)"), resp.StatusCode)
	}
	var assetURL string
	for _, a := range rel.Assets {
		if a.Name == asset {
			assetURL = a.URL
		}
	}
	m := regexp.MustCompile(regexp.QuoteMeta(asset) + `:\s*([0-9a-f]{64})`).FindStringSubmatch(rel.Body)
	if assetURL == "" || m == nil {
		return "", "", "", fmt.Errorf(tr("cloudflared %s: file %s o checksum non trovati nella release",
			"cloudflared %s: asset %s or checksum not found in the release"), rel.Tag, asset)
	}
	want := m[1]

	// 2. Download into a private folder, hashing on the fly.
	fmt.Println(fmt.Sprintf(tr("Scarico cloudflared %s (~50 MB)...", "Downloading cloudflared %s (~50 MB)..."), rel.Tag))
	resp, err = client.Get(assetURL)
	if err != nil {
		return "", "", "", fmt.Errorf(tr("download di cloudflared non riuscito: %v", "cloudflared download failed: %v"), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", "", fmt.Errorf(tr("download non riuscito: HTTP %d", "download failed: HTTP %d"), resp.StatusCode)
	}
	cleanupStaleTunnelDirs()
	dir, err = os.MkdirTemp("", "remotino-cf-")
	if err != nil {
		return "", "", "", err
	}
	if err := lockDownDir(dir); err != nil {
		os.RemoveAll(dir)
		return "", "", "", fmt.Errorf(tr("protezione della cartella di cloudflared non riuscita: %v",
			"could not protect the cloudflared folder: %v"), err)
	}
	exe = filepath.Join(dir, "cloudflared.exe")
	f, err := os.Create(exe)
	if err != nil {
		os.RemoveAll(dir)
		return "", "", "", err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, 200<<20))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.RemoveAll(dir)
		return "", "", "", err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		os.RemoveAll(dir)
		return "", "", "", fmt.Errorf(tr("checksum di cloudflared NON valido (atteso %s, ottenuto %s): file scartato",
			"cloudflared checksum MISMATCH (expected %s, got %s): file discarded"), want, got)
	}
	return dir, exe, want, nil
}

// cleanupStaleTunnelDirs removes folders left by crashed sessions (a folder
// whose cloudflared is still running cannot be deleted and is left alone).
func cleanupStaleTunnelDirs() {
	old, _ := filepath.Glob(filepath.Join(os.TempDir(), "remotino-cf-*"))
	for _, d := range old {
		if fi, err := os.Stat(d); err == nil && time.Since(fi.ModTime()) > time.Hour {
			_ = os.RemoveAll(d)
		}
	}
}

// startCloudflared starts the quick tunnel to the local port and waits for
// the public URL. cloudflared writes its log to a file (not a pipe), so it
// keeps running if this process hands it over to an elevated instance.
func startCloudflared(dir, exe, sum string, port int) (*tunnel, error) {
	// Hash again through a handle that denies writes and deletes, kept open
	// until the process has started: nobody can swap the file in between.
	f, err := openNoWriteShare(exe)
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil || hex.EncodeToString(h.Sum(nil)) != sum {
		f.Close()
		os.RemoveAll(dir)
		return nil, errors.New(tr("cloudflared modificato dopo il download: avvio annullato",
			"cloudflared changed after download: start cancelled"))
	}

	logPath := filepath.Join(dir, "cloudflared.log")
	cmd := exec.Command(exe, "tunnel", "--no-autoupdate", "--logfile", logPath,
		"--url", fmt.Sprintf("http://127.0.0.1:%d", port))
	cmd.Stdout, cmd.Stderr = nil, nil
	hideWindow(cmd)
	if err := cmd.Start(); err != nil {
		os.RemoveAll(dir)
		return nil, fmt.Errorf(tr("avvio di cloudflared non riuscito: %v", "cloudflared start failed: %v"), err)
	}
	f.Close()
	go func() { _ = cmd.Wait() }() // reap the process if it exits

	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(500 * time.Millisecond)
		if u := findTunnelURL(logPath); u != "" {
			return &tunnel{url: u, pid: cmd.Process.Pid, dir: dir}, nil
		}
	}
	_ = cmd.Process.Kill()
	time.Sleep(500 * time.Millisecond)
	os.RemoveAll(dir)
	return nil, errors.New(tr("timeout: cloudflared non ha ottenuto un URL (connessione a Cloudflare bloccata?)",
		"timeout: cloudflared did not get a URL (connection to Cloudflare blocked?)"))
}

func findTunnelURL(logPath string) string {
	f, err := os.Open(logPath)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if m := cloudflaredURLRe.FindString(sc.Text()); m != "" && !strings.Contains(m, "api.trycloudflare.com") {
			return m
		}
	}
	return ""
}

// stopTunnel terminates cloudflared and removes its folder, unless the tunnel
// has been handed over to an elevated instance.
func stopTunnel(t *tunnel) {
	if t == nil || tunnelHandedOff.Load() {
		return
	}
	if t.ownsProcess() {
		if p, err := os.FindProcess(t.pid); err == nil {
			_ = p.Kill()
		}
	}
	for i := 0; i < 10; i++ { // the executable is locked until the process is gone
		if err := os.RemoveAll(t.dir); err == nil {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// ownsProcess checks that pid is still our cloudflared (PIDs are reused):
// only then may it be killed.
func (t *tunnel) ownsProcess() bool {
	img, err := processImagePath(t.pid)
	return err == nil && strings.EqualFold(filepath.Clean(img), filepath.Join(t.dir, "cloudflared.exe"))
}

// adoptTunnel takes over a tunnel started by the previous (non-elevated)
// instance. The parameters come from the command line of an elevated process,
// so they are validated strictly: the folder must be a remotino-cf-* folder
// directly under %TEMP% and the PID must belong to its cloudflared.exe.
func adoptTunnel(url string, pid int, dir string) (*tunnel, error) {
	dir = filepath.Clean(dir)
	if !cloudflaredURLRe.MatchString(url) || pid <= 0 ||
		!strings.HasPrefix(filepath.Base(dir), "remotino-cf-") ||
		!strings.EqualFold(filepath.Dir(dir), filepath.Clean(os.TempDir())) {
		return nil, errors.New(tr("parametri del tunnel non validi", "invalid tunnel parameters"))
	}
	t := &tunnel{url: url, pid: pid, dir: dir}
	if !t.ownsProcess() {
		return nil, fmt.Errorf(tr("il processo %d non è il cloudflared di questa sessione",
			"process %d is not this session's cloudflared"), pid)
	}
	return t, nil
}

// modePrompt asks for the network mode when -mode was not given; empty or a
// missing console means LAN.
func modePrompt(current string) string {
	if current != "" {
		return strings.ToLower(current)
	}
	fmt.Println(tr("Modalità di rete:", "Network mode:"))
	fmt.Println(tr("  1) LAN    — PC in laboratorio, sulla stessa rete del bridge",
		"  1) LAN    — PC in the lab, on the same network as the bridge"))
	fmt.Println(tr("  2) Remoto — PC fuori dalla LAN (tunnel temporaneo via Cloudflare)",
		"  2) Remote — PC outside the LAN (temporary tunnel via Cloudflare)"))
	fmt.Print(tr("Scelta [1/2, Invio = LAN]: ", "Choice [1/2, Enter = LAN]: "))
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "2", "r", "remoto", "remote":
		return "remoto"
	default:
		return "lan"
	}
}
