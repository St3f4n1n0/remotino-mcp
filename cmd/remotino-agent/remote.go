// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

// Remote mode: the agent exposes itself through a temporary Cloudflare quick
// tunnel (no account, no domain). cloudflared.exe ships in the agent's zip,
// next to remotino-agent.exe, pinned to one release: before running it the
// agent checks its SHA-256 against the value embedded at build time, through
// a handle that blocks writes until the process has started. Nothing is
// downloaded at run time. Only the log goes to a private folder under %TEMP%,
// removed on exit.
//
// When the agent restarts elevated (request_elevation) the running tunnel is
// handed over to the new instance, so the public URL does not change.
package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

const cloudflaredExe = "cloudflared.exe"

// Set at build time (-ldflags -X) to the bundled release; empty in dev builds.
var (
	cloudflaredVersion = ""
	cloudflaredSHA256  = ""
)

var cloudflaredURLRe = regexp.MustCompile(`https://[a-z0-9-]+\.trycloudflare\.com`)

// tunnel describes the running quick tunnel.
type tunnel struct {
	url string
	pid int
	dir string // private folder with cloudflared's log
}

var (
	activeTunnel    *tunnel
	tunnelHandedOff atomic.Bool // set when an elevated instance takes over the tunnel
)

// cloudflaredPath returns the bundled cloudflared.exe next to the agent.
func cloudflaredPath() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	p := filepath.Join(filepath.Dir(self), cloudflaredExe)
	if _, err := os.Stat(p); err != nil {
		return "", fmt.Errorf(tr("%s non trovato accanto a remotino-agent.exe: la modalità remota richiede il pacchetto completo dello zip",
			"%s not found next to remotino-agent.exe: remote mode needs the complete zip package"), cloudflaredExe)
	}
	return p, nil
}

// cleanupStaleTunnelDirs removes log folders left by crashed sessions (a
// folder still in use cannot be deleted and is left alone).
func cleanupStaleTunnelDirs() {
	old, _ := filepath.Glob(filepath.Join(os.TempDir(), "remotino-cf-*"))
	for _, d := range old {
		if fi, err := os.Stat(d); err == nil && time.Since(fi.ModTime()) > time.Hour {
			_ = os.RemoveAll(d)
		}
	}
}

// startCloudflared verifies the bundled cloudflared, starts the quick tunnel to
// the local port and waits for the public URL. cloudflared writes its log to a
// file (not a pipe), so it keeps running if this process hands it over to an
// elevated instance.
func startCloudflared(port int) (*tunnel, error) {
	exe, err := cloudflaredPath()
	if err != nil {
		return nil, err
	}
	// Keep the file open without write/delete sharing from the hash check to
	// the start of the process: nobody can swap it in between.
	f, err := openNoWriteShare(exe)
	if err != nil {
		return nil, fmt.Errorf(tr("apertura di %s non riuscita: %v", "cannot open %s: %v"), cloudflaredExe, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	got := hex.EncodeToString(h.Sum(nil))
	switch {
	case cloudflaredSHA256 == "":
		fmt.Println(tr("ATTENZIONE: build di sviluppo, checksum di cloudflared non verificato",
			"WARNING: development build, cloudflared checksum not verified"))
	case !strings.EqualFold(got, cloudflaredSHA256):
		return nil, fmt.Errorf(tr("checksum di %s NON valido (atteso %s %s, trovato %s): usa il pacchetto originale",
			"%s checksum MISMATCH (expected %s %s, found %s): use the original package"),
			cloudflaredExe, cloudflaredVersion, cloudflaredSHA256, got)
	}

	cleanupStaleTunnelDirs()
	dir, err := os.MkdirTemp("", "remotino-cf-")
	if err != nil {
		return nil, err
	}
	logPath := filepath.Join(dir, "cloudflared.log")
	cmd := exec.Command(exe, "tunnel", "--no-autoupdate", "--logfile", logPath,
		"--url", fmt.Sprintf("http://127.0.0.1:%d", port))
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

// stopTunnel terminates cloudflared and removes its log folder, unless the
// tunnel has been handed over to an elevated instance.
func stopTunnel(t *tunnel) {
	if t == nil || tunnelHandedOff.Load() {
		return
	}
	if t.ownsProcess() {
		if p, err := os.FindProcess(t.pid); err == nil {
			_ = p.Kill()
		}
	}
	for i := 0; i < 10; i++ { // the log file is locked until the process is gone
		if err := os.RemoveAll(t.dir); err == nil {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// ownsProcess checks that pid is still a cloudflared.exe (PIDs are reused):
// only then may it be killed. The image is compared by name because an
// elevated instance may see the agent's folder under a different path (a
// mapped drive becomes a UNC path).
func (t *tunnel) ownsProcess() bool {
	img, err := processImagePath(t.pid)
	return err == nil && strings.EqualFold(filepath.Base(img), cloudflaredExe)
}

// adoptTunnel takes over a tunnel started by the previous (non-elevated)
// instance. The parameters come from the command line of an elevated process,
// so they are validated strictly: the log folder must be a remotino-cf-*
// folder directly under %TEMP% and the PID must be a cloudflared.exe.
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
