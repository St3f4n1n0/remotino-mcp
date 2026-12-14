// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

// remotino-bridge — ponte MCP (stdio) tra Claude Desktop sulla workstation del
// laboratorio e i remotino-agent avviati sui PC assistiti in LAN.
//
// Claude Desktop lo avvia come server MCP locale. Claude può così:
//   - cercare i PC con remotino-agent attivo in LAN (lab_discover)
//   - collegarsi a uno o più PC (lab_connect), anche senza riavviare Desktop
//   - usare i tool del PC collegato (pc_*), inoltrati a remotino-agent
//
// Variabili d'ambiente (facoltative):
//
//	REMOTINO_BRIDGE_TOKEN  token di laboratorio, se i remotino-agent sono avviati con lo stesso -token
//	REMOTINO_BRIDGE_PORT   porta predefinita dei remotino-agent (default 38711)
package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	mcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// version è impostata in fase di build con -ldflags "-X main.version=...".
var version = "dev"

const (
	discoveryPort   = 38712
	discoveryPrefix = "REMOTINO_DISCOVER v2 "
)

var defaultPort = 38711

// ---------------------------------------------------------------------------
// Connessioni ai remotino-agent
// ---------------------------------------------------------------------------

type authRT struct{ token string }

func (a authRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+a.token)
	return http.DefaultTransport.RoundTrip(r)
}

type conn struct {
	alias     string
	url       string
	token     string
	session   *mcp.ClientSession
	connected time.Time
}

type bridge struct {
	mu     sync.Mutex
	conns  map[string]*conn // chiave: alias in minuscolo
	active string
}

func newBridge() *bridge { return &bridge{conns: map[string]*conn{}} }

func dial(ctx context.Context, endpoint, token string) (*mcp.ClientSession, error) {
	client := mcp.NewClient(&mcp.Implementation{Name: "remotino-bridge", Version: version}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint: endpoint,
		HTTPClient: &http.Client{
			Transport: authRT{token},
			// Mai seguire redirect: il token finirebbe a un altro host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		DisableStandaloneSSE: true,
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	s, err := client.Connect(cctx, transport, nil)
	if err != nil {
		if strings.Contains(err.Error(), "401") || strings.Contains(strings.ToLower(err.Error()), "unauthorized") {
			return nil, fmt.Errorf("token rifiutato da %s", endpoint)
		}
		return nil, fmt.Errorf("connessione a %s non riuscita: %v", endpoint, err)
	}
	return s, nil
}

// get restituisce la connessione indicata (o quella attiva).
func (b *bridge) get(pc string) (*conn, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := strings.ToLower(strings.TrimSpace(pc))
	if key == "" {
		key = b.active
	}
	if key == "" {
		return nil, errors.New("nessun PC collegato: usa prima lab_connect (o lab_discover per trovarli)")
	}
	c, ok := b.conns[key]
	if !ok {
		return nil, fmt.Errorf("PC %q non collegato; collegati: %s", pc, strings.Join(b.aliasesLocked(), ", "))
	}
	return c, nil
}

func (b *bridge) aliasesLocked() []string {
	var out []string
	for _, c := range b.conns {
		out = append(out, c.alias)
	}
	sort.Strings(out)
	if len(out) == 0 {
		return []string{"(nessuno)"}
	}
	return out
}

// call inoltra un tool al remotino-agent. Se la sessione è caduta, la riapre; ripete
// la chiamata solo per i tool in sola lettura, per non eseguire due volte un
// comando che potrebbe essere già partito.
func (b *bridge) call(ctx context.Context, pc, tool string, args map[string]any, readOnly bool) (*mcp.CallToolResult, error) {
	c, err := b.get(pc)
	if err != nil {
		return nil, err
	}
	res, err := c.session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err == nil {
		return res, nil
	}
	if ctx.Err() != nil {
		return nil, err
	}
	// Errore restituito da remotino-agent (tool inesistente o disattivato, argomenti
	// non validi): la connessione è sana, non serve riconnettersi.
	var rpcErr *jsonrpc.Error
	if errors.As(err, &rpcErr) {
		return nil, fmt.Errorf("%s: %s", tool, rpcErr.Message)
	}
	log.Printf("chiamata %s su %s fallita (%v): riconnessione", tool, c.alias, err)
	s, derr := dial(ctx, c.url, c.token)
	if derr != nil {
		return nil, fmt.Errorf("PC %s non raggiungibile (%v). Probabilmente remotino-agent è stato chiuso o è scaduto: riavvialo e ricollegati", c.alias, derr)
	}
	b.mu.Lock()
	old := c.session
	c.session = s
	b.mu.Unlock()
	_ = old.Close()
	if !readOnly {
		return nil, fmt.Errorf("la connessione con %s era caduta ed è stata ripristinata; il comando %s potrebbe NON essere stato eseguito: verifica e ripeti se serve", c.alias, tool)
	}
	return s.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
}

// ---------------------------------------------------------------------------
// Ricerca automatica in LAN
// ---------------------------------------------------------------------------

type found struct {
	Agent      string   `json:"agent"`
	Version    string   `json:"version"`
	Host       string   `json:"host"`
	Port       int      `json:"port"`
	IPs        []string `json:"ips"`
	Started    string   `json:"started"`
	Admin      bool     `json:"admin"`
	FixedToken bool     `json:"fixed_token"`
	Proof      string   `json:"proof"`
	From       string   `json:"-"` // IP che ha risposto
	nonce      string
}

func (f found) url() string { return fmt.Sprintf("http://%s:%d/mcp", f.From, f.Port) }

// verified controlla che la risposta venga dal PC che conosce token e che l'IP
// del mittente sia tra quelli firmati: solo allora gli si può mandare il token.
func (f found) verified(token string) bool {
	if token == "" || f.Proof == "" {
		return false
	}
	inList := false
	for _, ip := range f.IPs {
		if ip == f.From {
			inList = true
			break
		}
	}
	if !inList {
		return false
	}
	m := hmac.New(sha256.New, []byte(token))
	fmt.Fprintf(m, "remotino-agent-discovery|%s|%s|%d|%s", f.nonce, f.Host, f.Port, strings.Join(f.IPs, ","))
	want := hex.EncodeToString(m.Sum(nil))
	return hmac.Equal([]byte(want), []byte(f.Proof))
}

// safeText ripulisce un testo arrivato dalla rete prima di mostrarlo.
func safeText(s string, max int) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 0x20 && r != 0x7f {
			b.WriteRune(r)
		}
	}
	out := []rune(b.String())
	if len(out) > max {
		out = out[:max]
	}
	return string(out)
}

func broadcastAddrs() []net.IP {
	out := []net.IP{net.IPv4bcast}
	ifaces, _ := net.Interfaces()
	for _, ifi := range ifaces {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifi.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.To4() == nil || ipn.IP.IsLinkLocalUnicast() {
				continue
			}
			ip := ipn.IP.To4()
			mask := net.IP(ipn.Mask).To4()
			if mask == nil {
				continue
			}
			bc := make(net.IP, 4)
			for i := range bc {
				bc[i] = ip[i] | ^mask[i]
			}
			out = append(out, bc)
		}
	}
	return out
}

func discover(wait time.Duration) ([]found, error) {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		return nil, err
	}
	defer c.Close()
	nb := make([]byte, 16)
	if _, err := rand.Read(nb); err != nil {
		return nil, err
	}
	nonce := hex.EncodeToString(nb)
	query := []byte(discoveryPrefix + nonce)
	targets := broadcastAddrs()
	// Due invii a distanza per tollerare la perdita di un pacchetto.
	send := func() {
		for _, ip := range targets {
			_, _ = c.WriteToUDP(query, &net.UDPAddr{IP: ip, Port: discoveryPort})
		}
	}
	send()
	go func() { time.Sleep(wait / 3); send() }()

	_ = c.SetReadDeadline(time.Now().Add(wait))
	seen := map[string]bool{}
	var out []found
	buf := make([]byte, 2048)
	for {
		n, from, err := c.ReadFromUDP(buf)
		if err != nil {
			break // deadline
		}
		var f found
		if json.Unmarshal(buf[:n], &f) != nil || f.Agent != "remotino-agent" {
			continue
		}
		f.From = from.IP.String()
		f.nonce = nonce
		f.Host = safeText(f.Host, 63)
		f.Version = safeText(f.Version, 20)
		f.Started = safeText(f.Started, 40)
		key := strings.ToLower(f.Host) + ":" + strconv.Itoa(f.Port) + "@" + f.From
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out, nil
}

// ---------------------------------------------------------------------------
// Tool del bridge
// ---------------------------------------------------------------------------

type discoverIn struct {
	WaitSeconds int `json:"wait_seconds,omitempty" jsonschema:"secondi di attesa delle risposte (default 3)"`
}

type connectIn struct {
	Target string `json:"target,omitempty" jsonschema:"PC da collegare: nome host, IP, IP:porta o URL completo (http://IP:PORTA/mcp). Vuoto = l'unico PC trovato in LAN"`
	Token  string `json:"token,omitempty" jsonschema:"token mostrato nella console di remotino-agent; se vuoto usa il token di laboratorio configurato (REMOTINO_BRIDGE_TOKEN)"`
	Alias  string `json:"alias,omitempty" jsonschema:"nome breve con cui riferirsi al PC (default: nome host)"`
}

type pcIn struct {
	PC string `json:"pc,omitempty" jsonschema:"alias del PC (default: l'ultimo collegato)"`
}

type shellIn struct {
	Command        string `json:"command" jsonschema:"comando PowerShell da eseguire sul PC assistito"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"timeout in secondi (default 60, max 600)"`
	PC             string `json:"pc,omitempty" jsonschema:"alias del PC (default: l'ultimo collegato)"`
}

type readIn struct {
	Path     string `json:"path" jsonschema:"percorso assoluto del file sul PC assistito"`
	MaxBytes int    `json:"max_bytes,omitempty" jsonschema:"byte massimi da leggere (default 512 KB)"`
	PC       string `json:"pc,omitempty" jsonschema:"alias del PC (default: l'ultimo collegato)"`
}

type listIn struct {
	Path       string `json:"path" jsonschema:"percorso assoluto della directory sul PC assistito"`
	MaxEntries int    `json:"max_entries,omitempty" jsonschema:"voci massime (default 500)"`
	PC         string `json:"pc,omitempty" jsonschema:"alias del PC (default: l'ultimo collegato)"`
}

type writeIn struct {
	Path    string `json:"path" jsonschema:"percorso assoluto del file da scrivere sul PC assistito"`
	Content string `json:"content" jsonschema:"contenuto testuale del file"`
	PC      string `json:"pc,omitempty" jsonschema:"alias del PC (default: l'ultimo collegato)"`
}

type screenshotIn struct {
	Display  string `json:"display,omitempty" jsonschema:"primary (default) = monitor principale; all = tutti i monitor"`
	MaxWidth int    `json:"max_width,omitempty" jsonschema:"larghezza massima in pixel (default 1280, max 2560)"`
	Format   string `json:"format,omitempty" jsonschema:"jpeg (default) oppure png"`
	PC       string `json:"pc,omitempty" jsonschema:"alias del PC (default: l'ultimo collegato)"`
}

type mouseIn struct {
	Action     string `json:"action" jsonschema:"move | left_click | right_click | middle_click | double_click | drag | scroll"`
	X          int    `json:"x" jsonschema:"coordinata X nell'ultimo screenshot (per drag: partenza)"`
	Y          int    `json:"y" jsonschema:"coordinata Y nell'ultimo screenshot (per drag: partenza)"`
	ToX        int    `json:"to_x,omitempty" jsonschema:"solo drag: X di arrivo"`
	ToY        int    `json:"to_y,omitempty" jsonschema:"solo drag: Y di arrivo"`
	Direction  string `json:"direction,omitempty" jsonschema:"solo scroll: up | down | left | right (default down)"`
	Amount     int    `json:"amount,omitempty" jsonschema:"solo scroll: scatti della rotella (default 3)"`
	Modifiers  string `json:"modifiers,omitempty" jsonschema:"tasti tenuti premuti, es. ctrl o ctrl+shift"`
	Force      bool   `json:"force,omitempty" jsonschema:"agisce anche se l'utente sta usando il PC (solo con il suo consenso)"`
	Screenshot *bool  `json:"screenshot,omitempty" jsonschema:"screenshot dopo l'azione (default true)"`
	WaitMs     int    `json:"wait_ms,omitempty" jsonschema:"attesa in ms prima dello screenshot (default 600)"`
	PC         string `json:"pc,omitempty" jsonschema:"alias del PC (default: l'ultimo collegato)"`
}

type keyboardIn struct {
	Text       string `json:"text,omitempty" jsonschema:"testo da digitare (Unicode; \\n = Invio, \\t = Tab)"`
	Keys       string `json:"keys,omitempty" jsonschema:"combinazioni di tasti, es. enter, ctrl+c, alt+f4, win+r; più combinazioni separate da spazio in sequenza"`
	Repeat     int    `json:"repeat,omitempty" jsonschema:"ripete keys (default 1, max 50)"`
	Force      bool   `json:"force,omitempty" jsonschema:"agisce anche se l'utente sta usando il PC (solo con il suo consenso)"`
	Screenshot *bool  `json:"screenshot,omitempty" jsonschema:"screenshot dopo l'azione (default true)"`
	WaitMs     int    `json:"wait_ms,omitempty" jsonschema:"attesa in ms prima dello screenshot (default 600)"`
	PC         string `json:"pc,omitempty" jsonschema:"alias del PC (default: l'ultimo collegato)"`
}

type snapshotIn struct {
	Window      string `json:"window,omitempty" jsonschema:"parte del titolo della finestra (default: finestra in primo piano)"`
	MaxElements int    `json:"max_elements,omitempty" jsonschema:"elementi massimi (default 150, max 400)"`
	Screenshot  bool   `json:"screenshot,omitempty" jsonschema:"aggiunge uno screenshot con i riquadri numerati"`
	MaxWidth    int    `json:"max_width,omitempty" jsonschema:"larghezza dello screenshot annotato (default 1280)"`
	PC          string `json:"pc,omitempty" jsonschema:"alias del PC (default: l'ultimo collegato)"`
}

type elementIn struct {
	ID         int    `json:"id" jsonschema:"ID dell'elemento nell'ultimo pc_snapshot"`
	Action     string `json:"action,omitempty" jsonschema:"click (default) | double_click | right_click | hover | type"`
	Text       string `json:"text,omitempty" jsonschema:"solo type: testo da scrivere"`
	Clear      bool   `json:"clear,omitempty" jsonschema:"solo type: svuota il campo prima"`
	Enter      bool   `json:"enter,omitempty" jsonschema:"solo type: preme Invio dopo"`
	Force      bool   `json:"force,omitempty" jsonschema:"agisce anche se l'utente sta usando il PC (solo con il suo consenso)"`
	Screenshot *bool  `json:"screenshot,omitempty" jsonschema:"screenshot dopo l'azione (default true)"`
	WaitMs     int    `json:"wait_ms,omitempty" jsonschema:"attesa in ms prima dello screenshot (default 600)"`
	PC         string `json:"pc,omitempty" jsonschema:"alias del PC (default: l'ultimo collegato)"`
}

type waitForIn struct {
	Window         string `json:"window,omitempty" jsonschema:"attende una finestra il cui titolo contiene questo testo"`
	Text           string `json:"text,omitempty" jsonschema:"attende un elemento con questo testo nella finestra in primo piano"`
	Gone           bool   `json:"gone,omitempty" jsonschema:"attende invece che spariscano"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"attesa massima (default 30, max 300)"`
	PC             string `json:"pc,omitempty" jsonschema:"alias del PC (default: l'ultimo collegato)"`
}

type windowIn struct {
	Action     string `json:"action" jsonschema:"list | focus | minimize | maximize | restore | close | move | launch"`
	Title      string `json:"title,omitempty" jsonschema:"parte del titolo della finestra"`
	Handle     uint64 `json:"handle,omitempty" jsonschema:"handle della finestra da list (alternativa a title)"`
	X          *int   `json:"x,omitempty" jsonschema:"solo move: X in pixel reali"`
	Y          *int   `json:"y,omitempty" jsonschema:"solo move: Y in pixel reali"`
	Width      int    `json:"width,omitempty" jsonschema:"solo move: larghezza in pixel reali"`
	Height     int    `json:"height,omitempty" jsonschema:"solo move: altezza in pixel reali"`
	Command    string `json:"command,omitempty" jsonschema:"solo launch: programma, .msc/.cpl o URI (es. devmgmt.msc, ms-settings:)"`
	Args       string `json:"args,omitempty" jsonschema:"solo launch: argomenti"`
	Force      bool   `json:"force,omitempty" jsonschema:"agisce anche se l'utente sta usando il PC (solo con il suo consenso)"`
	Screenshot bool   `json:"screenshot,omitempty" jsonschema:"screenshot dopo l'azione (default false)"`
	PC         string `json:"pc,omitempty" jsonschema:"alias del PC (default: l'ultimo collegato)"`
}

type clipboardIn struct {
	Action string `json:"action" jsonschema:"get | set"`
	Text   string `json:"text,omitempty" jsonschema:"solo set: testo da copiare"`
	PC     string `json:"pc,omitempty" jsonschema:"alias del PC (default: l'ultimo collegato)"`
}

type notifyIn struct {
	Title   string `json:"title,omitempty" jsonschema:"titolo (default: Assistenza remota)"`
	Message string `json:"message" jsonschema:"testo per l'utente davanti al PC"`
	PC      string `json:"pc,omitempty" jsonschema:"alias del PC (default: l'ultimo collegato)"`
}

// toArgs converte una struct di input in argomenti per remotino-agent, togliendo "pc".
func toArgs(v any) map[string]any {
	b, _ := json.Marshal(v)
	m := map[string]any{}
	_ = json.Unmarshal(b, &m)
	delete(m, "pc")
	return m
}

type callIn struct {
	Tool      string         `json:"tool" jsonschema:"nome del tool di remotino-agent"`
	Arguments map[string]any `json:"arguments,omitempty" jsonschema:"argomenti del tool"`
	PC        string         `json:"pc,omitempty" jsonschema:"alias del PC (default: l'ultimo collegato)"`
}

func text(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func errText(s string) *mcp.CallToolResult {
	r := text(s)
	r.IsError = true
	return r
}

// resolveTarget trasforma target in un URL, usando la ricerca in LAN quando serve.
func resolveTarget(target, token string) (endpoint, host string, err error) {
	t := strings.TrimSpace(target)

	// Indirizzo esplicito dato dall'operatore: ci si collega direttamente.
	if strings.Contains(t, "://") {
		u, perr := url.Parse(t)
		if perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return "", "", fmt.Errorf("URL non valido: %s", t)
		}
		if u.Path == "" || u.Path == "/" {
			u.Path = "/mcp"
		}
		u.User = nil    // niente credenziali nell'URL
		u.RawQuery = "" // il token va nell'header, non nell'URL
		u.Fragment = ""
		return u.String(), u.Hostname(), nil
	}
	if h, p, serr := net.SplitHostPort(t); serr == nil {
		return fmt.Sprintf("http://%s/mcp", net.JoinHostPort(h, p)), h, nil
	}

	// Altrimenti ricerca in LAN: si usano solo le risposte che dimostrano di
	// conoscere il token, così un impostore non può farsi inviare il token.
	list, derr := discover(3 * time.Second)
	if derr != nil {
		list = nil
	}
	var good []found
	for _, f := range list {
		if f.verified(token) {
			good = append(good, f)
		}
	}
	if t == "" {
		switch len(good) {
		case 1:
			return good[0].url(), good[0].Host, nil
		case 0:
			if len(list) > 0 {
				return "", "", fmt.Errorf("%d PC hanno risposto ma nessuno con questo token: indica IP e token mostrati nella console del PC", len(list))
			}
			return "", "", errors.New("nessun remotino-agent trovato in LAN: indica IP o nome del PC (es. 192.168.1.50 o 192.168.1.50:38711)")
		default:
			var names []string
			for _, f := range good {
				names = append(names, fmt.Sprintf("%s (%s)", f.Host, f.From))
			}
			return "", "", fmt.Errorf("trovati più PC con questo token, specifica quale: %s", strings.Join(names, ", "))
		}
	}
	matches := func(f found) bool {
		if strings.EqualFold(f.Host, t) || f.From == t {
			return true
		}
		for _, ip := range f.IPs {
			if ip == t {
				return true
			}
		}
		return false
	}
	for _, f := range good {
		if matches(f) {
			return f.url(), f.Host, nil
		}
	}
	for _, f := range list {
		if matches(f) {
			return "", "", fmt.Errorf("%s ha risposto alla ricerca ma non con questo token (token sbagliato o risposta non autentica): collegati con IP e token mostrati nella console del PC", t)
		}
	}
	// Non trovato in LAN (es. altra subnet): proviamo direttamente sulla porta predefinita.
	return fmt.Sprintf("http://%s/mcp", net.JoinHostPort(t, strconv.Itoa(defaultPort))), t, nil
}

func registerTools(s *mcp.Server, b *bridge) {
	ro := &mcp.ToolAnnotations{ReadOnlyHint: true}
	destructive := true

	mcp.AddTool(s, &mcp.Tool{
		Name:        "lab_discover",
		Description: "Cerca in LAN i PC su cui è avviato remotino-agent (broadcast UDP). Restituisce nome host, IP, porta, se gira come amministratore e se usa il token di laboratorio.",
		Annotations: ro,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in discoverIn) (*mcp.CallToolResult, any, error) {
		wait := 3 * time.Second
		if in.WaitSeconds > 0 && in.WaitSeconds <= 15 {
			wait = time.Duration(in.WaitSeconds) * time.Second
		}
		list, err := discover(wait)
		if err != nil {
			return errText("ricerca non riuscita: " + err.Error()), nil, nil
		}
		if len(list) == 0 {
			return text("Nessun remotino-agent ha risposto. Verifica che sia avviato sul PC, che la rete sia la stessa (subnet) e che il firewall del PC consenta UDP 38712; in alternativa collegati indicando IP e token."), nil, nil
		}
		labToken := strings.TrimSpace(os.Getenv("REMOTINO_BRIDGE_TOKEN"))
		var sb strings.Builder
		fmt.Fprintf(&sb, "Trovati %d PC:\n", len(list))
		for _, f := range list {
			ver := ""
			if f.FixedToken && labToken != "" {
				if f.verified(labToken) {
					ver = ", verificato con il token di laboratorio"
				} else {
					ver = ", NON verificato con il token di laboratorio (token diverso o risposta falsa)"
				}
			}
			tok := "token monouso (serve quello mostrato in console)"
			if f.FixedToken {
				tok = "token di laboratorio"
			}
			adm := "utente standard"
			if f.Admin {
				adm = "amministratore"
			}
			fmt.Fprintf(&sb, "- %s — %s — %s, %s%s, remotino-agent %s, avviato %s\n", f.Host, f.url(), adm, tok, ver, f.Version, f.Started)
		}
		return text(sb.String()), nil, nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "lab_connect",
		Description: "Collega Claude a un PC con remotino-agent. Senza target usa l'unico PC trovato in LAN. Il token è quello mostrato nella console di remotino-agent, oppure quello di laboratorio configurato. Dopo il collegamento i tool pc_* agiscono su questo PC.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in connectIn) (*mcp.CallToolResult, any, error) {
		token := strings.TrimSpace(in.Token)
		if token == "" {
			token = strings.TrimSpace(os.Getenv("REMOTINO_BRIDGE_TOKEN"))
		}
		if token == "" {
			return errText("manca il token: chiedi all'operatore quello mostrato nella console di remotino-agent (o configura REMOTINO_BRIDGE_TOKEN)"), nil, nil
		}
		endpoint, host, err := resolveTarget(in.Target, token)
		if err != nil {
			return errText(err.Error()), nil, nil
		}
		sess, err := dial(ctx, endpoint, token)
		if err != nil {
			return errText(err.Error()), nil, nil
		}

		// Verifica e identificazione del PC.
		info := ""
		ictx, cancel := context.WithTimeout(ctx, 60*time.Second)
		if res, ierr := sess.CallTool(ictx, &mcp.CallToolParams{Name: "system_info", Arguments: map[string]any{}}); ierr == nil {
			for _, c := range res.Content {
				if tc, ok := c.(*mcp.TextContent); ok {
					info += tc.Text
				}
			}
		}
		cancel()
		for _, line := range strings.Split(info, "\n") {
			if strings.HasPrefix(line, "Host: ") {
				host = strings.TrimSpace(strings.TrimPrefix(line, "Host: "))
			}
		}

		alias := strings.TrimSpace(in.Alias)
		if alias == "" {
			alias = host
		}
		key := strings.ToLower(alias)

		b.mu.Lock()
		if old, ok := b.conns[key]; ok {
			_ = old.session.Close()
		}
		b.conns[key] = &conn{alias: alias, url: endpoint, token: token, session: sess, connected: time.Now()}
		b.active = key
		b.mu.Unlock()

		msg := fmt.Sprintf("Collegato a %s (%s). È il PC attivo per i tool pc_*.\n\n%s", alias, endpoint, strings.TrimSpace(info))
		return text(msg), nil, nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "lab_status",
		Description: "Elenca i PC collegati e indica quello attivo.",
		Annotations: ro,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if len(b.conns) == 0 {
			return text("Nessun PC collegato."), nil, nil
		}
		var keys []string
		for k := range b.conns {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var sb strings.Builder
		for _, k := range keys {
			c := b.conns[k]
			mark := " "
			if k == b.active {
				mark = "*"
			}
			fmt.Fprintf(&sb, "%s %s — %s — collegato da %s\n", mark, c.alias, c.url, time.Since(c.connected).Round(time.Second))
		}
		sb.WriteString("(* = attivo)")
		return text(sb.String()), nil, nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "lab_use",
		Description: "Rende attivo un PC già collegato (per i tool pc_* senza parametro pc).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in pcIn) (*mcp.CallToolResult, any, error) {
		c, err := b.get(in.PC)
		if err != nil {
			return errText(err.Error()), nil, nil
		}
		b.mu.Lock()
		b.active = strings.ToLower(c.alias)
		b.mu.Unlock()
		return text("PC attivo: " + c.alias), nil, nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "lab_disconnect",
		Description: "Chiude il collegamento con un PC (default: quello attivo). Non chiude remotino-agent sul PC: va chiusa la sua console.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in pcIn) (*mcp.CallToolResult, any, error) {
		c, err := b.get(in.PC)
		if err != nil {
			return errText(err.Error()), nil, nil
		}
		b.mu.Lock()
		key := strings.ToLower(c.alias)
		delete(b.conns, key)
		if b.active == key {
			b.active = ""
			for k := range b.conns {
				b.active = k
				break
			}
		}
		b.mu.Unlock()
		_ = c.session.Close()
		return text("Scollegato da " + c.alias + ". Ricorda di chiudere la console di remotino-agent sul PC."), nil, nil
	})

	// --- Inoltro dei tool di remotino-agent ---------------------------------------

	forward := func(ctx context.Context, pc, tool string, args map[string]any, readOnly bool) (*mcp.CallToolResult, any, error) {
		res, err := b.call(ctx, pc, tool, args, readOnly)
		if err != nil {
			return errText(err.Error()), nil, nil
		}
		return res, nil, nil
	}

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_system_info",
		Description: "PC assistito: OS, uptime, CPU, RAM, produttore/modello. Sola lettura.",
		Annotations: ro,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in pcIn) (*mcp.CallToolResult, any, error) {
		return forward(ctx, in.PC, "system_info", map[string]any{}, true)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_health_report",
		Description: "PC assistito: stato dischi, SMART/reliability counter, volumi ed errori disco recenti nel registro eventi. Sola lettura. Può richiedere fino a 3 minuti.",
		Annotations: ro,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in pcIn) (*mcp.CallToolResult, any, error) {
		return forward(ctx, in.PC, "health_report", map[string]any{}, true)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_shell_exec",
		Description: "PC assistito: esegue un comando PowerShell (con i privilegi della console di remotino-agent) e restituisce stdout/stderr. Registrato nell'audit log del PC. Per comandi distruttivi o irreversibili chiedere prima conferma all'operatore.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in shellIn) (*mcp.CallToolResult, any, error) {
		args := map[string]any{"command": in.Command}
		if in.TimeoutSeconds > 0 {
			args["timeout_seconds"] = in.TimeoutSeconds
		}
		return forward(ctx, in.PC, "shell_exec", args, false)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_read_file",
		Description: "PC assistito: legge un file di testo (UTF-8/UTF-16), troncato a max_bytes. Sola lettura.",
		Annotations: ro,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in readIn) (*mcp.CallToolResult, any, error) {
		args := map[string]any{"path": in.Path}
		if in.MaxBytes > 0 {
			args["max_bytes"] = in.MaxBytes
		}
		return forward(ctx, in.PC, "read_file", args, true)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_list_dir",
		Description: "PC assistito: elenca una directory (nome, dimensione, data). Sola lettura.",
		Annotations: ro,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in listIn) (*mcp.CallToolResult, any, error) {
		args := map[string]any{"path": in.Path}
		if in.MaxEntries > 0 {
			args["max_entries"] = in.MaxEntries
		}
		return forward(ctx, in.PC, "list_dir", args, true)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_write_file",
		Description: "PC assistito: scrive o sovrascrive un file di testo (es. uno script di diagnosi o riparazione). Registrato nell'audit log del PC.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in writeIn) (*mcp.CallToolResult, any, error) {
		return forward(ctx, in.PC, "write_file", map[string]any{"path": in.Path, "content": in.Content}, false)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_screenshot",
		Description: "PC assistito: cattura lo schermo e restituisce l'immagine. Le coordinate di pc_mouse si riferiscono all'ultimo screenshot. Schermata nera o errore = schermo bloccato o prompt UAC.",
		Annotations: ro,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in screenshotIn) (*mcp.CallToolResult, any, error) {
		return forward(ctx, in.PC, "screenshot", toArgs(in), true)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_mouse",
		Description: "PC assistito: mouse (move, left_click, right_click, middle_click, double_click, drag, scroll) alle coordinate dell'ultimo pc_screenshot. Restituisce uno screenshot dopo l'azione. Chiedere conferma all'operatore prima di azioni irreversibili.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mouseIn) (*mcp.CallToolResult, any, error) {
		return forward(ctx, in.PC, "mouse", toArgs(in), false)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_keyboard",
		Description: "PC assistito: digita testo (text) e/o preme combinazioni di tasti (keys: ctrl+c, alt+tab, win+r, enter...). Restituisce uno screenshot dopo l'azione. Ctrl+Alt+Canc non è inviabile.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in keyboardIn) (*mcp.CallToolResult, any, error) {
		return forward(ctx, in.PC, "keyboard", toArgs(in), false)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_snapshot",
		Description: "PC assistito: elenca gli elementi dell'interfaccia della finestra in primo piano (UI Automation), ognuno con un ID da usare con pc_element. Preferirlo agli screenshot per cliccare e compilare: è più affidabile e funziona anche senza visione. screenshot=true aggiunge l'immagine con i riquadri numerati.",
		Annotations: ro,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in snapshotIn) (*mcp.CallToolResult, any, error) {
		return forward(ctx, in.PC, "snapshot", toArgs(in), true)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_element",
		Description: "PC assistito: agisce su un elemento dell'ultimo pc_snapshot tramite ID (click, double_click, right_click, hover, type con clear/enter). Se l'interfaccia è cambiata, rifare pc_snapshot.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in elementIn) (*mcp.CallToolResult, any, error) {
		return forward(ctx, in.PC, "element", toArgs(in), false)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_wait_for",
		Description: "PC assistito: attende che una finestra o un testo compaia (o sparisca con gone=true), fino a timeout_seconds. Usarlo invece di screenshot ripetuti durante installazioni e caricamenti.",
		Annotations: ro,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in waitForIn) (*mcp.CallToolResult, any, error) {
		return forward(ctx, in.PC, "wait_for", toArgs(in), true)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_window",
		Description: "PC assistito: gestione finestre (list, focus, minimize, maximize, restore, close, move) e avvio di programmi/console (launch: devmgmt.msc, diskmgmt.msc, eventvwr.msc, ms-settings:...).",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in windowIn) (*mcp.CallToolResult, any, error) {
		readOnly := strings.EqualFold(in.Action, "list")
		return forward(ctx, in.PC, "window", toArgs(in), readOnly)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_clipboard",
		Description: "PC assistito: legge (get) o imposta (set) il testo degli appunti. Per incollare testi lunghi: set, poi pc_keyboard keys=ctrl+v.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in clipboardIn) (*mcp.CallToolResult, any, error) {
		return forward(ctx, in.PC, "clipboard", toArgs(in), strings.EqualFold(in.Action, "get"))
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_notify",
		Description: "PC assistito: mostra una notifica all'utente davanti al PC (es. avvisarlo di non spegnere o di non usare il mouse).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in notifyIn) (*mcp.CallToolResult, any, error) {
		return forward(ctx, in.PC, "notify", toArgs(in), false)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_call_tool",
		Description: "PC assistito: invoca per nome un tool di remotino-agent non coperto dagli altri pc_* (per versioni future di remotino-agent).",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in callIn) (*mcp.CallToolResult, any, error) {
		args := in.Arguments
		if args == nil {
			args = map[string]any{}
		}
		return forward(ctx, in.PC, in.Tool, args, false)
	})
}

const instructions = `remotino-bridge collega Claude ai PC in assistenza su cui l'operatore ha avviato remotino-agent.
Flusso: lab_discover per vedere i PC in LAN → lab_connect (target e token come indicati dall'operatore,
o vuoti se c'è un solo PC e un token di laboratorio) → pc_system_info / pc_health_report per la diagnosi →
pc_shell_exec per comandi PowerShell mirati. Per l'interfaccia grafica: pc_snapshot + pc_element
(per ID, preferibile), pc_window per finestre e avvio di console (.msc, ms-settings:), pc_wait_for per
attendere; pc_screenshot/pc_mouse/pc_keyboard quando serve vedere o agire a coordinate.
Se un'azione risponde che l'utente sta usando il PC, attendere o chiedere all'operatore prima di force=true. Preferire comandi in sola lettura; chiedere conferma
all'operatore prima di modifiche al disco, al registro o al sistema. A fine lavoro lab_disconnect
e ricordare all'operatore di chiudere la console di remotino-agent.`

func main() {
	log.SetOutput(os.Stderr) // stdout è riservato al protocollo MCP
	log.SetPrefix("remotino-bridge: ")

	if len(os.Args) > 1 && (os.Args[1] == "-discover" || os.Args[1] == "--discover") {
		// Test rapido da console: remotino-bridge.exe -discover
		list, err := discover(3 * time.Second)
		if err != nil {
			fmt.Println("errore:", err)
			os.Exit(1)
		}
		if len(list) == 0 {
			fmt.Println("nessun remotino-agent trovato")
		}
		for _, f := range list {
			fmt.Printf("%s  %s  admin=%v  token_lab=%v\n", f.Host, f.url(), f.Admin, f.FixedToken)
		}
		return
	}
	if len(os.Args) > 1 && (os.Args[1] == "-version" || os.Args[1] == "--version") {
		fmt.Println("remotino-bridge", version)
		return
	}

	if p, err := strconv.Atoi(os.Getenv("REMOTINO_BRIDGE_PORT")); err == nil && p > 0 {
		defaultPort = p
	}

	s := mcp.NewServer(&mcp.Implementation{
		Name:    "remotino-bridge",
		Version: version,
		Title:   "Remotino Bridge — assistenza PC in laboratorio",
	}, &mcp.ServerOptions{Instructions: instructions})

	registerTools(s, newBridge())

	if err := s.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Fatal(err)
	}
}
