// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

package main

import (
	"image"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseKeys(t *testing.T) {
	for _, c := range []string{"ctrl+c", "alt+f4", "win+r", "ctrl+shift+esc", "enter", "f12", "pagedown", "a", "9"} {
		if k, err := parseKeys(c); err != nil || len(k) == 0 {
			t.Errorf("%q: %v", c, err)
		}
	}
	for _, c := range []string{"ctrl+", "f25", "foo", "f1x", "+"} {
		if _, err := parseKeys(c); err == nil {
			t.Errorf("%q dovrebbe fallire", c)
		}
	}
}

func TestCoordinateMapping(t *testing.T) {
	lastShot = shotMap{originX: -1920, originY: 0, scale: 1.5, w: 1280, h: 720, valid: true}
	defer func() { lastShot = shotMap{} }()
	if x, y, _ := toScreen(0, 0); x != -1920 || y != 0 {
		t.Fatalf("origine: %d,%d", x, y)
	}
	if x, y, _ := toScreen(1279, 719); x != -1 || y != 1079 {
		t.Fatalf("angolo: %d,%d", x, y)
	}
	if a, b, ok := fromScreen(-1920+960, 540); !ok || a != 640 || b != 360 {
		t.Fatalf("inverso: %d,%d", a, b)
	}
	if _, _, err := toScreen(1280, 0); err == nil {
		t.Fatal("fuori dallo screenshot dovrebbe fallire")
	}
}

func TestAllowList(t *testing.T) {
	n, err := parseAllow("10.0.0.0/24, 192.168.1.5")
	if err != nil || len(n) != 2 {
		t.Fatal(err)
	}
	allowed = n
	defer func() { allowed = nil }()
	cases := map[string]bool{"10.0.0.7:5555": true, "10.0.1.7:1": false, "192.168.1.5:9": true, "127.0.0.1:1": true}
	for addr, want := range cases {
		if ipAllowed(addr) != want {
			t.Errorf("%s: atteso %v", addr, want)
		}
	}
	if _, err := parseAllow("abc"); err == nil {
		t.Error("abc dovrebbe fallire")
	}
}

func TestDiscoveryProofBindsFields(t *testing.T) {
	a := discoveryProof("tok", "n1", "pc", 1, []string{"10.0.0.2"})
	for _, b := range []string{
		discoveryProof("tok2", "n1", "pc", 1, []string{"10.0.0.2"}),
		discoveryProof("tok", "n2", "pc", 1, []string{"10.0.0.2"}),
		discoveryProof("tok", "n1", "pc2", 1, []string{"10.0.0.2"}),
		discoveryProof("tok", "n1", "pc", 2, []string{"10.0.0.2"}),
		discoveryProof("tok", "n1", "pc", 1, []string{"10.0.0.3"}),
	} {
		if a == b {
			t.Fatal("la prova deve cambiare con token, nonce, host, porta e IP")
		}
	}
}

func TestGuard(t *testing.T) {
	var last atomic.Int64
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	h := guard(ok, "segreto-segreto-1", &last)
	do := func(auth, origin, remote string) int {
		r := httptest.NewRequest("POST", "/mcp", nil)
		r.RemoteAddr = remote
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if c := do("Bearer segreto-segreto-1", "", "10.0.0.1:1"); c != 200 {
		t.Fatalf("token giusto: %d", c)
	}
	if c := do("Bearer segreto-segreto-1", "http://evil", "10.0.0.1:1"); c != 403 {
		t.Fatalf("Origin: %d", c)
	}
	if c := do("", "", "10.0.0.2:1"); c != 401 {
		t.Fatalf("senza token: %d", c)
	}
	for i := 0; i < 10; i++ {
		do("Bearer sbagliato", "", "10.0.0.3:1")
	}
	if c := do("Bearer segreto-segreto-1", "", "10.0.0.3:1"); c != 429 {
		t.Fatalf("dopo troppi tentativi: %d", c)
	}
	if c := do("Bearer segreto-segreto-1", "", "10.0.0.4:1"); c != 200 {
		t.Fatalf("altro IP non deve essere bloccato: %d", c)
	}
}

func TestDrawElementsClipping(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 320, 200))
	m := shotMap{originX: 0, originY: 0, scale: 2, w: 320, h: 200, valid: true}
	drawElements(img, m, []uiElem{{X: -50, Y: -50, W: 100, H: 100, id: 1}, {X: 5000, Y: 5000, W: 10, H: 10, id: 2}, {X: 600, Y: 380, W: 200, H: 200, id: 3}})
}

func TestTruncateUTF8(t *testing.T) {
	s := truncate("àèìòù", 3)
	for _, r := range s {
		if r == '�' {
			t.Fatal("carattere spezzato")
		}
	}
}

func TestClientIPBehindTunnel(t *testing.T) {
	defer func() { cfg.mode = "" }()
	r := httptest.NewRequest("POST", "/mcp", nil)
	r.Header.Set("Cf-Connecting-Ip", "203.0.113.7")

	cfg.mode = "lan"
	r.RemoteAddr = "127.0.0.1:5000"
	if got := clientIP(r); got != "127.0.0.1" {
		t.Fatalf("LAN mode must ignore Cf-Connecting-Ip: %s", got)
	}
	cfg.mode = "remoto"
	if got := clientIP(r); got != "203.0.113.7" {
		t.Fatalf("remote mode via tunnel: %s", got)
	}
	r.RemoteAddr = "10.0.0.9:5000"
	if got := clientIP(r); got != "10.0.0.9" {
		t.Fatalf("the header is trusted only from loopback: %s", got)
	}
}

func TestTunnelLogParsing(t *testing.T) {
	dir := t.TempDir()
	p := dir + "/cloudflared.log"
	log := "INF Requesting new quick Tunnel on trycloudflare.com...\n" +
		"ERR failed to reach https://api.trycloudflare.com/tunnel\n" +
		"INF |  https://brave-lion-example.trycloudflare.com  |\n"
	if err := os.WriteFile(p, []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := findTunnelURL(p); got != "https://brave-lion-example.trycloudflare.com" {
		t.Fatalf("URL: %q", got)
	}
	if _, err := adoptTunnel("https://evil.example.com", 1, dir); err == nil {
		t.Fatal("foreign URL accepted")
	}
}

// Behind the Cloudflare tunnel requests reach 127.0.0.1 with Host
// xxx.trycloudflare.com: they must pass in remote mode (bug of 2.0.0: 403
// from the SDK's localhost DNS-rebinding check), other hosts must not.
func TestTunnelHostHeader(t *testing.T) {
	defer func() { cfg = config{}; tunnelHost = atomic.Value{} }()
	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`
	post := func(srvURL, host string) int {
		req, _ := http.NewRequest("POST", srvURL+"/mcp", strings.NewReader(initBody))
		req.Host = host
		req.Header.Set("Authorization", "Bearer token-token-token-1")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	run := func(mode string) *httptest.Server {
		cfg = config{mode: mode, idle: time.Minute}
		var last atomic.Int64
		return httptest.NewServer(newHTTPHandler(newServer(false, nil, false, 0), "token-token-token-1", &last))
	}

	// LAN: the SDK protection is active (this is what broke the tunnel).
	lan := run("lan")
	if c := post(lan.URL, "brave-lion.trycloudflare.com"); c != http.StatusForbidden {
		t.Fatalf("LAN with foreign Host on loopback: %d", c)
	}
	lan.Close()

	remote := run("remoto")
	defer remote.Close()
	setTunnelHost("https://brave-lion.trycloudflare.com")
	if c := post(remote.URL, "brave-lion.trycloudflare.com"); c != http.StatusOK {
		t.Fatalf("remote via tunnel host: %d", c)
	}
	if c := post(remote.URL, "evil.example.com"); c != http.StatusForbidden {
		t.Fatalf("remote with foreign Host: %d", c)
	}
	if c := post(remote.URL, "127.0.0.1"); c != http.StatusOK {
		t.Fatalf("remote from loopback: %d", c)
	}
}

func TestAdoptTunnelValidation(t *testing.T) {
	tmp := os.TempDir()
	bad := []struct{ url, dir string }{
		{"https://evil.example.com", tmp + "/remotino-cf-1"},
		{"https://a-b.trycloudflare.com", "/etc/remotino-cf-1"},
		{"https://a-b.trycloudflare.com", tmp + "/other"},
		{"https://a-b.trycloudflare.com", tmp + "/remotino-cf-1/../../x"},
	}
	for _, b := range bad {
		if _, err := adoptTunnel(b.url, os.Getpid(), b.dir); err == nil {
			t.Errorf("accepted %q %q", b.url, b.dir)
		}
	}
	// A valid-looking folder whose PID is not its cloudflared.exe (PID reuse).
	if _, err := adoptTunnel("https://a-b.trycloudflare.com", os.Getpid(), tmp+"/remotino-cf-1"); err == nil {
		t.Error("foreign process accepted")
	}
}

// The bundled cloudflared must match the hash embedded at build time.
func TestBundledCloudflaredVerification(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	p := filepath.Join(filepath.Dir(self), cloudflaredExe)
	defer os.Remove(p)
	defer func() { cloudflaredSHA256 = "" }()

	os.Remove(p)
	if _, err := startCloudflared(1); err == nil || !strings.Contains(err.Error(), cloudflaredExe) {
		t.Fatalf("missing file: %v", err)
	}
	if err := os.WriteFile(p, []byte("not the real cloudflared"), 0o700); err != nil {
		t.Skip(err)
	}
	cloudflaredSHA256 = strings.Repeat("0", 64)
	if _, err := startCloudflared(1); err == nil || !strings.Contains(strings.ToLower(err.Error()), "checksum") {
		t.Fatalf("tampered file must be refused: %v", err)
	}
}
