// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

// remotino-agent — one-shot MCP server for remote PC assistance.
//
// It starts on the assisted PC and exposes an MCP server over Streamable HTTP,
// protected by a token generated at every start (or a lab token passed with
// -token / REMOTINO_TOKEN). It installs nothing, writes no registry keys and
// creates no services: the process dies with the window that started it (or
// after an idle timeout).
//
// At startup it asks for administrator privileges; if declined it continues
// with the features that don't need them, and privileges can be requested
// later from the remote (request_elevation tool) without changing token or
// port.
package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	mcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const (
	defaultPort    = 38711
	maxBodyBytes   = 16 << 20 // 16 MB per request (write_file included)
	exitHandedOff  = 3        // the process handed off to an elevated instance
	handoffTimeout = 30 * time.Second
)

var auditPath = filepath.Join(os.TempDir(), "remotino-agent-audit.log")

// Cleanup functions run once on exit (firewall, tunnel, ...).
var (
	cleanupMu    sync.Mutex
	cleanupFuncs []func()
	cleanupOnce  sync.Once
)

func onExit(f func()) {
	cleanupMu.Lock()
	defer cleanupMu.Unlock()
	cleanupFuncs = append(cleanupFuncs, f)
}

func runCleanup() {
	cleanupOnce.Do(func() {
		cleanupMu.Lock()
		defer cleanupMu.Unlock()
		for i := len(cleanupFuncs) - 1; i >= 0; i-- {
			cleanupFuncs[i]()
		}
	})
}

func exit(code int) {
	runCleanup()
	os.Exit(code)
}

func fatalf(format string, args ...any) {
	log.Printf(format, args...)
	exit(1)
}

// config holds the effective options, also needed for the elevated restart.
type config struct {
	mode       string
	port       int
	token      string
	fixedToken bool
	idle       time.Duration
	fw         bool
	discovery  bool
	screen     bool
	awake      bool
	control    string
	allow      string
	deny       string
}

var cfg config

// childArgs rebuilds the command line for the elevated instance: same
// port, same token, same options.
func childArgs(port int) []string {
	args := []string{
		"-mode", cfg.mode,
		"-port", fmt.Sprint(port),
		"-idle", cfg.idle.String(),
		fmt.Sprintf("-fw=%v", cfg.fw),
		fmt.Sprintf("-discovery=%v", cfg.discovery),
		fmt.Sprintf("-screen=%v", cfg.screen),
		fmt.Sprintf("-awake=%v", cfg.awake),
		"-control", cfg.control,
		"-elevate=false",
		"-handoff",
	}
	if cfg.fixedToken {
		args = append(args, "-token", cfg.token)
	} else {
		args = append(args, "-session-token", cfg.token)
	}
	if cfg.allow != "" {
		args = append(args, "-allow", cfg.allow)
	}
	if t := activeTunnel; t != nil {
		args = append(args, "-tunnel-url", t.url, "-tunnel-pid", fmt.Sprint(t.pid), "-tunnel-dir", t.dir)
	}
	if cfg.deny != "" {
		args = append(args, "-deny", cfg.deny)
	}
	return args
}

func main() {
	log.SetFlags(log.Ltime)
	var (
		portFlag      = flag.Int("port", defaultPort, "TCP listen port (0 = random port)")
		modeFlag      = flag.String("mode", "", "network mode: lan (default) or remoto (temporary Cloudflare tunnel)")
		tokenFlag     = flag.String("token", "", "fixed lab token (default: REMOTINO_TOKEN env var, otherwise random one-shot token)")
		sessionToken  = flag.String("session-token", "", "internal: one-shot token inherited on elevated restart")
		idleFlag      = flag.Duration("idle", 4*time.Hour, "the process exits after this idle period")
		fwFlag        = flag.Bool("fw", true, "temporarily opens the firewall (needs admin) and closes it on exit")
		discoveryFlag = flag.Bool("discovery", true, "answers automatic discovery from remotino-bridge on the LAN (UDP 38712)")
		screenFlag    = flag.Bool("screen", true, "enables screen, mouse, keyboard, windows and UI")
		controlFlag   = flag.String("control", "shared", "shared = the AI stops when the user moves mouse/keyboard; full = the AI always acts")
		allowFlag     = flag.String("allow", "", "allowed IPs or networks, comma separated (e.g. 10.0.0.0/24,192.168.1.5); empty = all")
		denyFlag      = flag.String("deny", "", "tools to disable, comma separated (e.g. shell_exec,write_file)")
		awakeFlag     = flag.Bool("awake", true, "prevents sleep, screen off and idle lock while remotino-agent is open")
		elevateFlag   = flag.Bool("elevate", true, "asks for administrator privileges at startup (continues anyway if declined)")
		handoffFlag   = flag.Bool("handoff", false, "internal: waits for the port to be free (elevated restart)")
		tunnelURLFlag = flag.String("tunnel-url", "", "internal: quick tunnel handed over on elevated restart")
		tunnelPIDFlag = flag.Int("tunnel-pid", 0, "internal: cloudflared process handed over on elevated restart")
		tunnelDirFlag = flag.String("tunnel-dir", "", "internal: cloudflared folder handed over on elevated restart")
		versionFlag   = flag.Bool("version", false, "prints the version and exits")
	)
	flag.Parse()
	if *versionFlag {
		fmt.Println("remotino-agent", version)
		return
	}

	cfg = config{mode: modePrompt(*modeFlag), port: *portFlag, idle: *idleFlag, fw: *fwFlag, discovery: *discoveryFlag,
		screen: *screenFlag, awake: *awakeFlag, control: *controlFlag, allow: *allowFlag, deny: *denyFlag}
	if cfg.mode == "remote" {
		cfg.mode = "remoto"
	}
	if cfg.mode != "lan" && cfg.mode != "remoto" {
		log.Fatalf("-mode must be lan or remoto")
	}

	switch {
	case *tokenFlag != "":
		cfg.token, cfg.fixedToken = *tokenFlag, true
	case cfg.mode == "lan" && strings.TrimSpace(os.Getenv("REMOTINO_TOKEN")) != "":
		// The lab token (labtoken.txt) is a LAN convenience: on the internet
		// only one-time tokens are used, unless -token is given explicitly.
		cfg.token, cfg.fixedToken = strings.TrimSpace(os.Getenv("REMOTINO_TOKEN")), true
	case *sessionToken != "":
		cfg.token = *sessionToken
	default:
		b := make([]byte, 16)
		if _, err := rand.Read(b); err != nil {
			log.Fatalf("token generation: %v", err)
		}
		cfg.token = hex.EncodeToString(b)
	}
	if cfg.fixedToken && cfg.mode == "remoto" && len(cfg.token) < 32 {
		log.Fatal(tr("in modalità remota un token fisso deve avere almeno 32 caratteri",
			"in remote mode a fixed token must have at least 32 characters"))
	}
	if cfg.fixedToken && len(cfg.token) < 16 {
		log.Fatalf("the lab token must have at least 16 characters")
	}

	switch cfg.control {
	case "shared", "full":
		controlPolicy = cfg.control
	default:
		log.Fatalf("-control must be shared or full")
	}
	allowNets, err := parseAllow(cfg.allow)
	if err != nil {
		log.Fatalf("-allow: %v", err)
	}
	allowed = allowNets
	deny := map[string]bool{}
	for _, t := range strings.Split(cfg.deny, ",") {
		if t = strings.TrimSpace(t); t != "" {
			deny[t] = true
		}
	}

	// Privileges: asked at startup; if declined we continue.
	admin := isAdmin()
	elevNote := ""
	if !admin && *elevateFlag {
		fmt.Println(tr("Richiesta dei privilegi di amministratore (consigliati: SMART, firewall, finestre elevate)...",
			"Requesting administrator privileges (recommended: SMART, firewall, elevated windows)..."))
		switch err := relaunchElevated(childArgs(cfg.port)); {
		case err == nil:
			fmt.Println(tr("remotino-agent prosegue come amministratore in una nuova finestra.",
				"remotino-agent continues as administrator in a new window."))
			time.Sleep(1500 * time.Millisecond)
			os.Exit(exitHandedOff)
		case errors.Is(err, errElevationDeclined):
			elevNote = tr("privilegi rifiutati all'avvio: si possono richiedere più tardi da remoto",
				"privileges declined at startup: they can be requested later from the remote")
		default:
			elevNote = tr("elevazione non riuscita: ", "elevation failed: ") + err.Error()
		}
	}

	// Ctrl+C, window close (CTRL_CLOSE_EVENT → SIGTERM), logoff.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	go func() {
		s := <-sigs
		log.Printf(tr("segnale %v: chiusura", "signal %v: closing"), s)
		exit(0)
	}()

	// In remote mode the agent is only reachable from the local tunnel.
	bindHost := ""
	if cfg.mode == "remoto" {
		bindHost = "127.0.0.1"
	}
	ln, err := listen(bindHost, cfg.port, *handoffFlag)
	if err != nil {
		log.Fatalf(tr("listen sulla porta %d: %v (prova con -port 0 per una porta libera)",
			"listen on port %d: %v (try -port 0 for a free port)"), cfg.port, err)
	}
	port := ln.Addr().(*net.TCPAddr).Port

	server := newServer(cfg.screen, deny, !admin, port)

	var lastActivity atomic.Int64
	lastActivity.Store(time.Now().UnixNano())
	root := newHTTPHandler(server, cfg.token, &lastActivity)

	// Remote mode: temporary Cloudflare tunnel (URL changes on every start).
	tunnelURL := ""
	if cfg.mode == "remoto" {
		var t *tunnel
		if *tunnelURLFlag != "" {
			t, err = adoptTunnel(*tunnelURLFlag, *tunnelPIDFlag, *tunnelDirFlag)
		} else {
			var dir, exe, sum string
			if dir, exe, sum, err = downloadCloudflared(); err == nil {
				t, err = startCloudflared(dir, exe, sum, port)
			}
		}
		if err != nil {
			fatalf("%v", err)
		}
		activeTunnel = t
		tunnelURL = t.url
		setTunnelHost(t.url)
		onExit(func() { stopTunnel(t) })
	}

	fwStatus := tr("disattivata (-fw=false)", "disabled (-fw=false)")
	if cfg.fw && cfg.mode == "lan" {
		fwStatus = openFirewall(port, cfg.discovery, admin)
	}
	awakeStatus := tr("disattivato (-awake=false)", "disabled (-awake=false)")
	if cfg.awake {
		awakeStatus = startKeepAwake()
	}
	discStatus := tr("disattivata", "disabled")
	if cfg.discovery && cfg.mode == "lan" {
		discStatus = startDiscoveryResponder(port, cfg.fixedToken)
	}

	// Idle watchdog: the process must not survive the session.
	go func() {
		for {
			time.Sleep(30 * time.Second)
			if time.Since(time.Unix(0, lastActivity.Load())) > cfg.idle {
				log.Printf(tr("inattività oltre %s: chiusura", "idle over %s: closing"), cfg.idle)
				exit(0)
			}
		}
	}()

	printBanner(port, admin, elevNote, fwStatus, discStatus, awakeStatus, tunnelURL)

	srv := &http.Server{
		Handler:           root,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       5 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          log.New(discardWriter{}, "", 0), // no console noise from network scanners
	}
	if err := srv.Serve(ln); err != nil {
		fatalf("server: %v", err)
	}
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }

// listen opens the port; on handoff it retries until the previous instance frees it.
func listen(host string, port int, handoff bool) (net.Listener, error) {
	deadline := time.Now().Add(handoffTimeout)
	for {
		ln, err := net.Listen("tcp", net.JoinHostPort(host, fmt.Sprint(port)))
		if err == nil || !handoff || time.Now().After(deadline) {
			return ln, err
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// ---------------------------------------------------------------------------
// HTTP protection: allowed IPs, Origin, token, limits, failed attempts
// ---------------------------------------------------------------------------

type failInfo struct {
	count int
	first time.Time
}

func guard(next http.Handler, token string, lastActivity *atomic.Int64) http.Handler {
	var (
		mu    sync.Mutex
		fails = map[string]*failInfo{}
		seen  = map[string]bool{}
	)
	const (
		maxFails   = 10
		failWindow = time.Minute
	)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := clientIP(r)
		if !hostAllowed(r) {
			http.Error(w, `{"error":"invalid host"}`, http.StatusForbidden)
			return
		}
		if !ipAllowed(host) {
			http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
			return
		}
		// Browsers always send Origin: blocks requests from web pages
		// (DNS rebinding, CSRF). MCP clients don't send it.
		if r.Header.Get("Origin") != "" {
			http.Error(w, `{"error":"forbidden origin"}`, http.StatusForbidden)
			return
		}

		mu.Lock()
		if len(fails) > 4096 { // many sources (e.g. through the tunnel): drop expired entries
			for k, v := range fails {
				if time.Since(v.first) > failWindow {
					delete(fails, k)
				}
			}
		}
		fi := fails[host]
		if fi != nil && time.Since(fi.first) > failWindow {
			delete(fails, host)
			fi = nil
		}
		blocked := fi != nil && fi.count >= maxFails
		mu.Unlock()
		if blocked {
			http.Error(w, `{"error":"too many attempts"}`, http.StatusTooManyRequests)
			return
		}

		got := r.Header.Get("Authorization")
		const prefix = "Bearer "
		if !strings.HasPrefix(got, prefix) ||
			subtle.ConstantTimeCompare([]byte(strings.TrimPrefix(got, prefix)), []byte(token)) != 1 {
			mu.Lock()
			if fails[host] == nil {
				fails[host] = &failInfo{first: time.Now()}
			}
			fails[host].count++
			n := fails[host].count
			mu.Unlock()
			if n == 1 || n == maxFails {
				log.Printf(tr("ATTENZIONE: token errato da %s (%d tentativi)", "WARNING: wrong token from %s (%d attempts)"), host, n)
			}
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}

		mu.Lock()
		first := !seen[host]
		seen[host] = true
		mu.Unlock()
		if first {
			log.Printf(tr("Collegato: %s", "Connected: %s"), host)
		}

		// Only authenticated requests keep the agent alive.
		lastActivity.Store(time.Now().UnixNano())
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		next.ServeHTTP(w, r)
	})
}

// ---------------------------------------------------------------------------

// printBanner prints URL, token and connection instructions on the console.
func printBanner(port int, admin bool, elevNote, fwStatus, discStatus, awakeStatus, tunnelURL string) {
	ips := lanIPv4()
	if len(ips) == 0 {
		ips = []string{"127.0.0.1"}
	}
	host, _ := os.Hostname()

	var b strings.Builder
	line := strings.Repeat("=", 66)
	fmt.Fprintln(&b, line)
	fmt.Fprintf(&b, " remotino-agent %s — %s — PC: %s\n", version,
		tr("assistenza remota", "remote assistance"), host)
	fmt.Fprintln(&b, line)
	if cfg.mode == "remoto" {
		fmt.Fprintln(&b, tr(" Modalità: REMOTO (tunnel Cloudflare temporaneo)", " Mode: REMOTE (temporary Cloudflare tunnel)"))
		fmt.Fprintln(&b, tr(" URL pubblico (valido finché questa finestra è aperta):", " Public URL (valid while this window is open):"))
		fmt.Fprintf(&b, "   %s\n", tunnelURL)
		fmt.Fprintln(&b, tr(" cloudflared scaricato in TEMP, rimosso all'uscita", " cloudflared downloaded to TEMP, removed on exit"))
	} else {
		fmt.Fprintln(&b, tr(" Modalità: LAN", " Mode: LAN"))
		fmt.Fprintln(&b, tr(" In ascolto su:", " Listening on:"))
		for _, ip := range ips {
			fmt.Fprintf(&b, "   http://%s:%d/mcp\n", ip, port)
		}
	}
	if admin {
		fmt.Fprintln(&b, tr(" Privilegi: AMMINISTRATORE", " Privileges: ADMINISTRATOR"))
	} else {
		fmt.Fprintln(&b, tr(" Privilegi: utente standard — SMART, firewall automatico e finestre",
			" Privileges: standard user — SMART, automatic firewall and elevated"))
		fmt.Fprintln(&b, tr("            elevate non disponibili; l'AI può richiederli più tardi",
			"            windows unavailable; the AI can request them later"))
		if elevNote != "" {
			fmt.Fprintf(&b, "            (%s)\n", elevNote)
		}
	}
	fmt.Fprintf(&b, " %s: %s\n", tr("Firewall", "Firewall"), fwStatus)
	fmt.Fprintf(&b, " %s: %s\n", tr("Ricerca automatica (remotino-bridge)", "Automatic discovery (remotino-bridge)"), discStatus)
	fmt.Fprintf(&b, " %s: %s\n", tr("PC sempre sveglio", "PC always awake"), awakeStatus)
	if len(allowed) > 0 {
		var nets []string
		for _, n := range allowed {
			nets = append(nets, n.String())
		}
		fmt.Fprintf(&b, " %s: %s\n", tr("IP ammessi", "Allowed IPs"), strings.Join(nets, ", "))
	}
	if cfg.screen {
		fmt.Fprintf(&b, " %s: %s\n", tr("Schermo, mouse e tastiera", "Screen, mouse and keyboard"),
			tr("ABILITATI, controllo ", "ENABLED, control ")+map[string]string{
				"shared": tr("condiviso (l'AI si ferma se usi mouse/tastiera)", "shared (the AI stops when you use mouse/keyboard)"),
				"full":   tr("completo", "full")}[controlPolicy])
	} else {
		fmt.Fprintln(&b, tr(" Schermo, mouse e tastiera: disabilitati (-screen=false)",
			" Screen, mouse and keyboard: disabled (-screen=false)"))
	}
	fmt.Fprintln(&b)
	if cfg.fixedToken {
		fmt.Fprintln(&b, tr(" Token: token di laboratorio (impostato con -token / REMOTINO_TOKEN)",
			" Token: lab token (set with -token / REMOTINO_TOKEN)"))
		fmt.Fprintln(&b)
		if cfg.mode == "remoto" {
			fmt.Fprintln(&b, tr(" Da incollare in chat:", " Paste in chat:"))
			fmt.Fprintf(&b, "   %s\n", fmt.Sprintf(tr("collegati a %s", "connect to %s"), tunnelURL))
		} else {
			fmt.Fprintln(&b, tr(" In chat basta dire: \"collegati al PC "+host+"\"",
				" In chat just say: \"connect to PC "+host+"\""))
		}
	} else {
		fmt.Fprintln(&b, tr(" Token (valido solo per questa sessione):", " Token (valid only for this session):"))
		fmt.Fprintf(&b, "   %s\n", cfg.token)
		fmt.Fprintln(&b)
		fmt.Fprintln(&b, tr(" Da incollare in chat:", " Paste in chat:"))
		if cfg.mode == "remoto" {
			fmt.Fprintf(&b, "   %s\n", fmt.Sprintf(tr("collegati a %s token %s", "connect to %s token %s"), tunnelURL, cfg.token))
		} else {
			fmt.Fprintf(&b, "   %s\n", fmt.Sprintf(tr("collegati a %s:%d token %s", "connect to %s:%d token %s"), ips[0], port, cfg.token))
		}
	}
	fmt.Fprintln(&b)
	fmt.Fprintf(&b, " %s: %s\n", tr("Audit log", "Audit log"), auditPath)
	fmt.Fprintf(&b, " %s\n", fmt.Sprintf(tr("Termina alla chiusura di questa finestra (o Ctrl+C) o dopo %s di inattività.",
		"Exits when this window closes (or Ctrl+C) or after %s of inactivity."), cfg.idle))
	fmt.Fprintln(&b, line)
	fmt.Print(b.String())
}

// lanIPv4 returns the non-loopback IPv4 addresses of the active interfaces.
func lanIPv4() []string {
	var out []string
	for _, n := range lanNets() {
		out = append(out, n.IP.String())
	}
	return out
}

// lanNets returns the non-loopback IPv4 networks of the active interfaces.
func lanNets() []*net.IPNet {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []*net.IPNet
	for _, ifi := range ifaces {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifi.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if ipnet, ok := a.(*net.IPNet); ok && ipnet.IP.To4() != nil && !ipnet.IP.IsLoopback() && !ipnet.IP.IsLinkLocalUnicast() {
				out = append(out, ipnet)
			}
		}
	}
	return out
}

// --- Allowed IPs list (-allow) ---------------------------------------------

var allowed []*net.IPNet

func parseAllow(s string) ([]*net.IPNet, error) {
	var out []*net.IPNet
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if !strings.Contains(part, "/") {
			if ip := net.ParseIP(part); ip != nil && ip.To4() != nil {
				part += "/32"
			} else if ip != nil {
				part += "/128"
			}
		}
		_, n, err := net.ParseCIDR(part)
		if err != nil {
			return nil, fmt.Errorf("%q is not a valid IP or network", part)
		}
		out = append(out, n)
	}
	return out, nil
}

func ipAllowed(remote string) bool {
	if len(allowed) == 0 {
		return true
	}
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	for _, n := range allowed {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// clientIP returns the caller's IP. In remote mode every request arrives from
// the local cloudflared, which reports the real address in Cf-Connecting-Ip:
// it is trusted only on loopback connections, so lockout and -allow apply to
// the real caller and not to the tunnel.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if cfg.mode == "remoto" {
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			if cf := net.ParseIP(strings.TrimSpace(r.Header.Get("Cf-Connecting-Ip"))); cf != nil {
				return cf.String()
			}
		}
	}
	return host
}

// newHTTPHandler builds the MCP endpoint with all protections.
func newHTTPHandler(server *mcp.Server, token string, lastActivity *atomic.Int64) http.Handler {
	return guard(mcp.NewStreamableHTTPHandler(
		func(r *http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{
			SessionTimeout: cfg.idle,
			// Quick tunnels buffer Server-Sent Events: in remote mode answer with plain JSON.
			JSONResponse: cfg.mode == "remoto",
			// Behind the tunnel every request arrives on 127.0.0.1 with the
			// public Host (xxx.trycloudflare.com), which the SDK's localhost
			// DNS-rebinding check would reject with 403. In remote mode guard
			// performs an equivalent check that also accepts the tunnel host.
			DisableLocalhostProtection: cfg.mode == "remoto",
		},
	), token, lastActivity)
}

// tunnelHost is the public host name of the quick tunnel (remote mode).
var tunnelHost atomic.Value

func setTunnelHost(rawURL string) {
	if u, err := url.Parse(rawURL); err == nil && u.Hostname() != "" {
		tunnelHost.Store(strings.ToLower(u.Hostname()))
	}
}

// hostAllowed is the remote-mode replacement for the SDK's DNS-rebinding
// protection: the Host header must be loopback or the tunnel's own host.
func hostAllowed(r *http.Request) bool {
	if cfg.mode != "remoto" {
		return true // LAN: the SDK's own check stays active
	}
	h := r.Host
	if hh, _, err := net.SplitHostPort(h); err == nil {
		h = hh
	}
	h = strings.ToLower(strings.Trim(h, "[]"))
	if h == "localhost" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return true
	}
	th, _ := tunnelHost.Load().(string)
	return th != "" && h == th
}
