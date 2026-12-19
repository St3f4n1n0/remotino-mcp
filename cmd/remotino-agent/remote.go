// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

// Remote mode: cloudflared is downloaded at startup (latest version, in
// %TEMP%), used to expose the agent with a temporary URL and removed on
// exit. No account, no domain, no permanent file.
package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

var cloudflaredURLRe = regexp.MustCompile(`https://[a-z0-9-]+\.trycloudflare\.com`)

// cloudflaredPath is the path of the executable downloaded in %TEMP%.
func cloudflaredPath() string {
	name := "remotino-cloudflared"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(os.TempDir(), name)
}

// downloadCloudflared downloads the latest version from the official repository.
func downloadCloudflared() error {
	arch := runtime.GOARCH
	if arch == "" {
		arch = "amd64"
	}
	name := fmt.Sprintf("cloudflared-%s-%s", runtime.GOOS, arch)
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	url := "https://github.com/cloudflare/cloudflared/releases/latest/download/" + name

	fmt.Println(tr("Scarico cloudflared (ultima versione, ~50 MB)...",
		"Downloading cloudflared (latest version, ~50 MB)..."))
	client := &http.Client{Timeout: 3 * time.Minute}
	resp, err := client.Get(url)
	if err != nil {
		return fmt.Errorf(tr("download da GitHub non riuscito (serve internet): %v",
			"download from GitHub failed (internet required): %v"), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf(tr("download non riuscito: HTTP %d", "download failed: HTTP %d"), resp.StatusCode)
	}

	// Kill any orphaned cloudflared from a previous crashed session, then remove it.
	_ = exec.Command("taskkill", "/F", "/IM", "remotino-cloudflared.exe").Run()
	os.Remove(cloudflaredPath())

	tmp := cloudflaredPath() + ".new"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	os.Remove(cloudflaredPath()) // previous version, if any
	if err := os.Rename(tmp, cloudflaredPath()); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// startCloudflared starts the tunnel and returns the process and the public URL.
// The URL changes on every start and is valid only while the tunnel is active.
func startCloudflared(port int) (*exec.Cmd, string, error) {
	cmd := exec.Command(cloudflaredPath(), "tunnel", "--url", fmt.Sprintf("http://127.0.0.1:%d", port))
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, "", err
	}
	cmd.Stdout = io.Discard // cloudflared logs are not needed in the console
	if err := cmd.Start(); err != nil {
		return nil, "", fmt.Errorf(tr("avvio di cloudflared non riuscito: %v", "cloudflared start failed: %v"), err)
	}

	// The URL appears in stderr (INF log line); keep draining to avoid blocking.
	urlCh := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			if m := cloudflaredURLRe.FindString(sc.Text()); m != "" {
				select {
				case urlCh <- m:
				default:
				}
			}
		}
	}()

	select {
	case u := <-urlCh:
		return cmd, u, nil
	case <-time.After(90 * time.Second):
		_ = cmd.Process.Kill()
		os.Remove(cloudflaredPath())
		return nil, "", errors.New(tr("timeout: cloudflared non ha ottenuto un URL (connessione a Cloudflare?)",
			"timeout: cloudflared did not get a URL (connection to Cloudflare?)"))
	}
}

// stopCloudflared terminates the tunnel and removes the executable from %TEMP%.
func stopCloudflared(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
	_, _ = cmd.Process.Wait()
	if err := os.Remove(cloudflaredPath()); err != nil {
		log.Printf("cleanup: %v", err)
	}
}

// modePrompt asks for the network mode; empty = default LAN.
func modePrompt(current string) string {
	if current != "" {
		return strings.ToLower(current)
	}
	fmt.Println(tr("Modalità di rete:", "Network mode:"))
	fmt.Println(tr("  1) LAN    — PC in laboratorio, sulla stessa rete del bridge",
		"  1) LAN    — PC in the lab, on the same network as the bridge"))
	fmt.Println(tr("  2) Remoto — PC fuori dalla LAN (tunnel temporaneo via Cloudflare)",
		"  2) Remote — PC outside the LAN (temporary tunnel via Cloudflare)"))
	fmt.Print(tr("Scelta [1/2,Invio = LAN]: ", "Choice [1/2,Enter = LAN]: "))
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "2", "r", "remoto", "remote":
		return "remoto"
	default:
		return "lan"
	}
}
