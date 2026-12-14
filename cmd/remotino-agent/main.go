// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

// remotino-agent — MCP server one-shot per l'assistenza remota di PC Windows.
//
// Si avvia sul PC assistito, espone un MCP server via Streamable HTTP sulla
// LAN, protetto da un token generato a ogni avvio (o da un token di
// laboratorio passato con -token / REMOTINO_TOKEN). Non installa nulla, non
// scrive nel registro, non crea servizi: il processo muore con la finestra
// che lo ha avviato (o dopo un periodo di inattività).
//
// All'avvio chiede i privilegi di amministratore; se l'utente rifiuta parte
// comunque con le funzioni che non ne hanno bisogno, e i privilegi si possono
// richiedere più tardi da remoto (tool request_elevation) senza cambiare
// token né porta.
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

// version è impostata in fase di build con -ldflags "-X main.version=...".
var version = "dev"

const (
	defaultPort    = 38711
	maxBodyBytes   = 16 << 20 // 16 MB per richiesta (write_file incluso)
	exitHandedOff  = 3        // il processo ha passato il testimone a un'istanza elevata
	handoffTimeout = 30 * time.Second
)

var auditPath = filepath.Join(os.TempDir(), "remotino-agent-audit.log")

// Funzioni di pulizia eseguite una sola volta all'uscita (firewall, ecc.).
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

// config raccoglie le opzioni effettive, necessarie anche per il riavvio elevato.
type config struct {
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

// childArgs ricostruisce la riga di comando per l'istanza elevata: stessa
// porta, stesso token, stesse opzioni.
func childArgs(port int) []string {
	args := []string{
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
	if cfg.deny != "" {
		args = append(args, "-deny", cfg.deny)
	}
	return args
}

func main() {
	log.SetFlags(log.Ltime)
	var (
		portFlag      = flag.Int("port", defaultPort, "porta TCP di ascolto (0 = porta casuale)")
		tokenFlag     = flag.String("token", "", "token di laboratorio fisso (default: variabile REMOTINO_TOKEN, altrimenti token casuale monouso)")
		sessionToken  = flag.String("session-token", "", "uso interno: token monouso ereditato al riavvio elevato")
		idleFlag      = flag.Duration("idle", 4*time.Hour, "il processo termina dopo questo periodo di inattività")
		fwFlag        = flag.Bool("fw", true, "apre temporaneamente il firewall (serve amministratore) e lo richiude all'uscita")
		discoveryFlag = flag.Bool("discovery", true, "risponde alla ricerca automatica di remotino-bridge in LAN (UDP 38712)")
		screenFlag    = flag.Bool("screen", true, "abilita schermo, mouse, tastiera, finestre e interfaccia")
		controlFlag   = flag.String("control", "shared", "shared = Claude si ferma se l'utente usa mouse/tastiera; full = Claude agisce sempre")
		allowFlag     = flag.String("allow", "", "IP o reti ammessi, separati da virgola (es. 10.0.0.0/24,192.168.1.5); vuoto = tutti")
		denyFlag      = flag.String("deny", "", "tool da disattivare, separati da virgola (es. shell_exec,write_file)")
		awakeFlag     = flag.Bool("awake", true, "impedisce sospensione, spegnimento schermo e blocco per inattività finché remotino-agent è aperto")
		elevateFlag   = flag.Bool("elevate", true, "all'avvio chiede i privilegi di amministratore (se rifiutati parte comunque)")
		handoffFlag   = flag.Bool("handoff", false, "uso interno: attende che la porta si liberi (riavvio elevato)")
		versionFlag   = flag.Bool("version", false, "mostra la versione ed esce")
	)
	flag.Parse()
	if *versionFlag {
		fmt.Println("remotino-agent", version)
		return
	}

	cfg = config{port: *portFlag, idle: *idleFlag, fw: *fwFlag, discovery: *discoveryFlag,
		screen: *screenFlag, awake: *awakeFlag, control: *controlFlag, allow: *allowFlag, deny: *denyFlag}

	switch {
	case *tokenFlag != "":
		cfg.token, cfg.fixedToken = *tokenFlag, true
	case strings.TrimSpace(os.Getenv("REMOTINO_TOKEN")) != "":
		cfg.token, cfg.fixedToken = strings.TrimSpace(os.Getenv("REMOTINO_TOKEN")), true
	case *sessionToken != "":
		cfg.token = *sessionToken
	default:
		b := make([]byte, 16)
		if _, err := rand.Read(b); err != nil {
			log.Fatalf("generazione token: %v", err)
		}
		cfg.token = hex.EncodeToString(b)
	}
	if cfg.fixedToken && len(cfg.token) < 16 {
		log.Fatalf("il token di laboratorio deve avere almeno 16 caratteri")
	}

	switch cfg.control {
	case "shared", "full":
		controlPolicy = cfg.control
	default:
		log.Fatalf("-control deve essere shared o full")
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

	// Privilegi: si chiedono all'avvio; se l'utente rifiuta si prosegue.
	admin := isAdmin()
	elevNote := ""
	if !admin && *elevateFlag {
		fmt.Println("Richiesta dei privilegi di amministratore (consigliati: SMART, firewall, finestre elevate)...")
		switch err := relaunchElevated(childArgs(cfg.port)); {
		case err == nil:
			fmt.Println("remotino-agent prosegue come amministratore in una nuova finestra.")
			time.Sleep(1500 * time.Millisecond)
			os.Exit(exitHandedOff)
		case errors.Is(err, errElevationDeclined):
			elevNote = "privilegi rifiutati all'avvio: si possono richiedere più tardi da remoto"
		default:
			elevNote = "elevazione non riuscita: " + err.Error()
		}
	}

	// Ctrl+C, chiusura della finestra (CTRL_CLOSE_EVENT → SIGTERM), logoff.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	go func() {
		s := <-sigs
		log.Printf("segnale %v: chiusura", s)
		exit(0)
	}()

	ln, err := listen(cfg.port, *handoffFlag)
	if err != nil {
		log.Fatalf("listen sulla porta %d: %v (prova con -port 0 per una porta libera)", cfg.port, err)
	}
	port := ln.Addr().(*net.TCPAddr).Port

	server := newServer(cfg.screen, deny, !admin, port)

	var lastActivity atomic.Int64
	lastActivity.Store(time.Now().UnixNano())
	root := guard(mcp.NewStreamableHTTPHandler(
		func(r *http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{SessionTimeout: cfg.idle},
	), cfg.token, &lastActivity)

	fwStatus := "disattivata (-fw=false)"
	if cfg.fw {
		fwStatus = openFirewall(port, cfg.discovery, admin)
	}
	awakeStatus := "disattivato (-awake=false)"
	if cfg.awake {
		awakeStatus = startKeepAwake()
	}
	discStatus := "disattivata"
	if cfg.discovery {
		discStatus = startDiscoveryResponder(port, cfg.fixedToken)
	}

	// Watchdog di inattività: il processo non deve sopravvivere alla sessione.
	go func() {
		for {
			time.Sleep(30 * time.Second)
			if time.Since(time.Unix(0, lastActivity.Load())) > cfg.idle {
				log.Printf("inattività oltre %s: chiusura", cfg.idle)
				exit(0)
			}
		}
	}()

	printBanner(port, admin, elevNote, fwStatus, discStatus, awakeStatus)

	srv := &http.Server{
		Handler:           root,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       5 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          log.New(discardWriter{}, "", 0), // niente rumore in console da scanner di rete
	}
	if err := srv.Serve(ln); err != nil {
		fatalf("server: %v", err)
	}
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }

// listen apre la porta; in handoff riprova finché l'istanza precedente la libera.
func listen(port int, handoff bool) (net.Listener, error) {
	deadline := time.Now().Add(handoffTimeout)
	for {
		ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
		if err == nil || !handoff || time.Now().After(deadline) {
			return ln, err
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// ---------------------------------------------------------------------------
// Protezione HTTP: IP ammessi, Origin, token, limiti, tentativi falliti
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
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = r.RemoteAddr
		}
		if !ipAllowed(r.RemoteAddr) {
			http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
			return
		}
		// Un browser invia sempre Origin: blocca richieste da pagine web
		// (DNS rebinding, CSRF). I client MCP non lo inviano.
		if r.Header.Get("Origin") != "" {
			http.Error(w, `{"error":"forbidden origin"}`, http.StatusForbidden)
			return
		}

		mu.Lock()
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
				log.Printf("ATTENZIONE: token errato da %s (%d tentativi)", host, n)
			}
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}

		mu.Lock()
		first := !seen[host]
		seen[host] = true
		mu.Unlock()
		if first {
			log.Printf("Collegato: %s", host)
		}

		// Solo le richieste autenticate tengono vivo l'agente.
		lastActivity.Store(time.Now().UnixNano())
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		next.ServeHTTP(w, r)
	})
}

// ---------------------------------------------------------------------------

// printBanner stampa a schermo URL, token e istruzioni per il collegamento.
func printBanner(port int, admin bool, elevNote, fwStatus, discStatus, awakeStatus string) {
	ips := lanIPv4()
	if len(ips) == 0 {
		ips = []string{"127.0.0.1"}
	}
	host, _ := os.Hostname()

	var b strings.Builder
	line := strings.Repeat("=", 66)
	fmt.Fprintln(&b, line)
	fmt.Fprintf(&b, " remotino-agent %s — assistenza remota — PC: %s\n", version, host)
	fmt.Fprintln(&b, line)
	fmt.Fprintln(&b, " In ascolto su:")
	for _, ip := range ips {
		fmt.Fprintf(&b, "   http://%s:%d/mcp\n", ip, port)
	}
	if admin {
		fmt.Fprintln(&b, " Privilegi: AMMINISTRATORE")
	} else {
		fmt.Fprintln(&b, " Privilegi: utente standard — SMART, firewall automatico e finestre")
		fmt.Fprintln(&b, "            elevate non disponibili; Claude può richiederli più tardi")
		if elevNote != "" {
			fmt.Fprintf(&b, "            (%s)\n", elevNote)
		}
	}
	fmt.Fprintf(&b, " Firewall: %s\n", fwStatus)
	fmt.Fprintf(&b, " Ricerca automatica (remotino-bridge): %s\n", discStatus)
	fmt.Fprintf(&b, " PC sempre sveglio: %s\n", awakeStatus)
	if len(allowed) > 0 {
		var nets []string
		for _, n := range allowed {
			nets = append(nets, n.String())
		}
		fmt.Fprintf(&b, " IP ammessi: %s\n", strings.Join(nets, ", "))
	}
	if cfg.screen {
		fmt.Fprintf(&b, " Schermo, mouse e tastiera: ABILITATI, controllo %s\n", map[string]string{
			"shared": "condiviso (Claude si ferma se usi mouse/tastiera)", "full": "completo"}[controlPolicy])
	} else {
		fmt.Fprintln(&b, " Schermo, mouse e tastiera: disabilitati (-screen=false)")
	}
	fmt.Fprintln(&b)
	if cfg.fixedToken {
		fmt.Fprintln(&b, " Token: token di laboratorio (impostato con -token / REMOTINO_TOKEN)")
		fmt.Fprintln(&b)
		fmt.Fprintln(&b, " In chat basta dire a Claude: \"collegati al PC "+host+"\"")
	} else {
		fmt.Fprintln(&b, " Token (valido solo per questa sessione):")
		fmt.Fprintf(&b, "   %s\n", cfg.token)
		fmt.Fprintln(&b)
		fmt.Fprintln(&b, " Da incollare in chat a Claude:")
		fmt.Fprintf(&b, "   collegati a %s:%d token %s\n", ips[0], port, cfg.token)
	}
	fmt.Fprintln(&b)
	fmt.Fprintf(&b, " Audit log: %s\n", auditPath)
	fmt.Fprintf(&b, " Termina alla chiusura di questa finestra (o Ctrl+C) o dopo %s di inattività.\n", cfg.idle)
	fmt.Fprintln(&b, line)
	fmt.Print(b.String())
}

// lanIPv4 restituisce gli IPv4 non-loopback delle interfacce attive.
func lanIPv4() []string {
	var out []string
	for _, n := range lanNets() {
		out = append(out, n.IP.String())
	}
	return out
}

// lanNets restituisce le reti IPv4 non-loopback delle interfacce attive.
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

// --- Elenco IP ammessi (-allow) ---------------------------------------------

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
			return nil, fmt.Errorf("%q non è un IP o una rete valida", part)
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
