// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

// remotino-bridge — MCP bridge (stdio) between the MCP client on the lab workstation and
// the remotino-agent instances started on the assisted PCs in the LAN.
//
// The MCP client launches it as a local MCP server. The AI can then:
//   - search the LAN for PCs with remotino-agent running (lab_discover)
//   - connect to one or more PCs (lab_connect), even without restarting Desktop
//   - use the tools of the connected PC (pc_*), forwarded to remotino-agent
//
// Environment variables (optional):
//
//	REMOTINO_BRIDGE_TOKEN  lab token, if the remotino-agent instances are started with the same -token
//	REMOTINO_BRIDGE_PORT   default port of the remotino-agent instances (default 38711)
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

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const (
	discoveryPort   = 38712
	discoveryPrefix = "REMOTINO_DISCOVER v2 "
)

var defaultPort = 38711

// ---------------------------------------------------------------------------
// Connections to the remotino-agent instances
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
	conns  map[string]*conn // key: lowercase alias
	active string
}

func newBridge() *bridge { return &bridge{conns: map[string]*conn{}} }

func dial(ctx context.Context, endpoint, token string) (*mcp.ClientSession, error) {
	client := mcp.NewClient(&mcp.Implementation{Name: "remotino-bridge", Version: version}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint: endpoint,
		HTTPClient: &http.Client{
			Transport: authRT{token},
			// Never follow redirects: the token would end up at another host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		DisableStandaloneSSE: true,
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	s, err := client.Connect(cctx, transport, nil)
	if err != nil {
		if strings.Contains(err.Error(), "401") || strings.Contains(strings.ToLower(err.Error()), "unauthorized") {
			return nil, fmt.Errorf("token rejected by %s", endpoint)
		}
		return nil, fmt.Errorf("connection to %s failed: %v", endpoint, err)
	}
	return s, nil
}

// get returns the given connection (or the active one).
func (b *bridge) get(pc string) (*conn, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := strings.ToLower(strings.TrimSpace(pc))
	if key == "" {
		key = b.active
	}
	if key == "" {
		return nil, errors.New("no PC connected: use lab_connect first (or lab_discover to find them)")
	}
	c, ok := b.conns[key]
	if !ok {
		return nil, fmt.Errorf("PC %q not connected; connected: %s", pc, strings.Join(b.aliasesLocked(), ", "))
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
		return []string{"(none)"}
	}
	return out
}

// call forwards a tool to the remotino-agent. If the session dropped, it reopens it; it retries
// only for read-only tools, so it does not run a command twice that may already have started.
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
	// Error returned by remotino-agent (nonexistent or disabled tool, invalid arguments):
	// the connection is healthy, no need to reconnect.
	var rpcErr *jsonrpc.Error
	if errors.As(err, &rpcErr) {
		return nil, fmt.Errorf("%s: %s", tool, rpcErr.Message)
	}
	log.Printf("call %s on %s failed (%v): reconnecting", tool, c.alias, err)
	s, derr := dial(ctx, c.url, c.token)
	if derr != nil {
		return nil, fmt.Errorf("PC %s unreachable (%v). remotino-agent was probably closed or expired: restart it and reconnect", c.alias, derr)
	}
	b.mu.Lock()
	old := c.session
	c.session = s
	b.mu.Unlock()
	_ = old.Close()
	if !readOnly {
		return nil, fmt.Errorf("the connection with %s had dropped and was restored; the command %s may NOT have been executed: verify and retry if needed", c.alias, tool)
	}
	return s.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
}

// ---------------------------------------------------------------------------
// Automatic LAN search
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
	From       string   `json:"-"` // IP that replied
	nonce      string
}

func (f found) url() string { return fmt.Sprintf("http://%s:%d/mcp", f.From, f.Port) }

// verified checks that the response comes from the PC that knows the token and that the
// sender's IP is among the signed ones: only then can we send it the token.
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

// safeText cleans text received from the network before showing it.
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
	// Two sends spaced apart to tolerate the loss of a packet.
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
// Bridge tools
// ---------------------------------------------------------------------------

type discoverIn struct {
	WaitSeconds int `json:"wait_seconds,omitempty" jsonschema:"seconds to wait for responses (default 3)"`
}

type connectIn struct {
	Target string `json:"target,omitempty" jsonschema:"PC to connect to: hostname, IP, IP:port, full URL (http://IP:PORT/mcp) or, for remote mode, the https://...trycloudflare.com URL. Empty = the only PC found in the LAN"`
	Token  string `json:"token,omitempty" jsonschema:"token shown in the remotino-agent console; if empty, use the configured lab token (REMOTINO_BRIDGE_TOKEN)"`
	Alias  string `json:"alias,omitempty" jsonschema:"short name to refer to the PC by (default: hostname)"`
}

type pcIn struct {
	PC string `json:"pc,omitempty" jsonschema:"PC alias (default: the last connected)"`
}

type shellIn struct {
	Command        string `json:"command" jsonschema:"PowerShell command to run on the assisted PC"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"timeout in seconds (default 60, max 600)"`
	PC             string `json:"pc,omitempty" jsonschema:"PC alias (default: the last connected)"`
}

type readIn struct {
	Path     string `json:"path" jsonschema:"absolute path of the file on the assisted PC"`
	MaxBytes int    `json:"max_bytes,omitempty" jsonschema:"maximum bytes to read (default 512 KB)"`
	PC       string `json:"pc,omitempty" jsonschema:"PC alias (default: the last connected)"`
}

type listIn struct {
	Path       string `json:"path" jsonschema:"absolute path of the directory on the assisted PC"`
	MaxEntries int    `json:"max_entries,omitempty" jsonschema:"maximum entries (default 500)"`
	PC         string `json:"pc,omitempty" jsonschema:"PC alias (default: the last connected)"`
}

type writeIn struct {
	Path    string `json:"path" jsonschema:"absolute path of the file to write on the assisted PC"`
	Content string `json:"content" jsonschema:"textual content of the file"`
	PC      string `json:"pc,omitempty" jsonschema:"PC alias (default: the last connected)"`
}

type screenshotIn struct {
	Display  string `json:"display,omitempty" jsonschema:"primary (default) = main monitor; all = all monitors"`
	MaxWidth int    `json:"max_width,omitempty" jsonschema:"maximum width in pixels (default 1280, max 2560)"`
	Format   string `json:"format,omitempty" jsonschema:"jpeg (default) or png"`
	PC       string `json:"pc,omitempty" jsonschema:"PC alias (default: the last connected)"`
}

type mouseIn struct {
	Action     string `json:"action" jsonschema:"move | left_click | right_click | middle_click | double_click | drag | scroll"`
	X          int    `json:"x" jsonschema:"X coordinate in the last screenshot (for drag: start)"`
	Y          int    `json:"y" jsonschema:"Y coordinate in the last screenshot (for drag: start)"`
	ToX        int    `json:"to_x,omitempty" jsonschema:"drag only: arrival X"`
	ToY        int    `json:"to_y,omitempty" jsonschema:"drag only: arrival Y"`
	Direction  string `json:"direction,omitempty" jsonschema:"scroll only: up | down | left | right (default down)"`
	Amount     int    `json:"amount,omitempty" jsonschema:"scroll only: wheel notches (default 3)"`
	Modifiers  string `json:"modifiers,omitempty" jsonschema:"keys held down, e.g. ctrl or ctrl+shift"`
	Force      bool   `json:"force,omitempty" jsonschema:"acts even if the user is using the PC (only with their consent)"`
	Screenshot *bool  `json:"screenshot,omitempty" jsonschema:"screenshot after the action (default true)"`
	WaitMs     int    `json:"wait_ms,omitempty" jsonschema:"wait in ms before the screenshot (default 600)"`
	PC         string `json:"pc,omitempty" jsonschema:"PC alias (default: the last connected)"`
}

type keyboardIn struct {
	Text       string `json:"text,omitempty" jsonschema:"text to type (Unicode; \\n = Enter, \\t = Tab)"`
	Keys       string `json:"keys,omitempty" jsonschema:"key combinations, e.g. enter, ctrl+c, alt+f4, win+r; multiple combinations separated by space in sequence"`
	Repeat     int    `json:"repeat,omitempty" jsonschema:"repeat keys (default 1, max 50)"`
	Force      bool   `json:"force,omitempty" jsonschema:"acts even if the user is using the PC (only with their consent)"`
	Screenshot *bool  `json:"screenshot,omitempty" jsonschema:"screenshot after the action (default true)"`
	WaitMs     int    `json:"wait_ms,omitempty" jsonschema:"wait in ms before the screenshot (default 600)"`
	PC         string `json:"pc,omitempty" jsonschema:"PC alias (default: the last connected)"`
}

type snapshotIn struct {
	Window      string `json:"window,omitempty" jsonschema:"part of the window title (default: foreground window)"`
	MaxElements int    `json:"max_elements,omitempty" jsonschema:"maximum elements (default 150, max 400)"`
	Screenshot  bool   `json:"screenshot,omitempty" jsonschema:"adds a screenshot with numbered boxes"`
	MaxWidth    int    `json:"max_width,omitempty" jsonschema:"width of the annotated screenshot (default 1280)"`
	PC          string `json:"pc,omitempty" jsonschema:"PC alias (default: the last connected)"`
}

type elementIn struct {
	ID         int    `json:"id" jsonschema:"ID of the element in the last pc_snapshot"`
	Action     string `json:"action,omitempty" jsonschema:"click (default) | double_click | right_click | hover | type"`
	Text       string `json:"text,omitempty" jsonschema:"type only: text to write"`
	Clear      bool   `json:"clear,omitempty" jsonschema:"type only: clear the field first"`
	Enter      bool   `json:"enter,omitempty" jsonschema:"type only: press Enter after"`
	Force      bool   `json:"force,omitempty" jsonschema:"acts even if the user is using the PC (only with their consent)"`
	Screenshot *bool  `json:"screenshot,omitempty" jsonschema:"screenshot after the action (default true)"`
	WaitMs     int    `json:"wait_ms,omitempty" jsonschema:"wait in ms before the screenshot (default 600)"`
	PC         string `json:"pc,omitempty" jsonschema:"PC alias (default: the last connected)"`
}

type waitForIn struct {
	Window         string `json:"window,omitempty" jsonschema:"waits for a window whose title contains this text"`
	Text           string `json:"text,omitempty" jsonschema:"waits for an element with this text in the foreground window"`
	Gone           bool   `json:"gone,omitempty" jsonschema:"waits instead for it to disappear"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"maximum wait (default 30, max 300)"`
	PC             string `json:"pc,omitempty" jsonschema:"PC alias (default: the last connected)"`
}

type windowIn struct {
	Action     string `json:"action" jsonschema:"list | focus | minimize | maximize | restore | close | move | launch"`
	Title      string `json:"title,omitempty" jsonschema:"part of the window title"`
	Handle     uint64 `json:"handle,omitempty" jsonschema:"window handle from list (alternative to title)"`
	X          *int   `json:"x,omitempty" jsonschema:"move only: X in real pixels"`
	Y          *int   `json:"y,omitempty" jsonschema:"move only: Y in real pixels"`
	Width      int    `json:"width,omitempty" jsonschema:"move only: width in real pixels"`
	Height     int    `json:"height,omitempty" jsonschema:"move only: height in real pixels"`
	Command    string `json:"command,omitempty" jsonschema:"launch only: program, .msc/.cpl or URI (e.g. devmgmt.msc, ms-settings:)"`
	Args       string `json:"args,omitempty" jsonschema:"launch only: arguments"`
	Force      bool   `json:"force,omitempty" jsonschema:"acts even if the user is using the PC (only with their consent)"`
	Screenshot bool   `json:"screenshot,omitempty" jsonschema:"screenshot after the action (default false)"`
	PC         string `json:"pc,omitempty" jsonschema:"PC alias (default: the last connected)"`
}

type clipboardIn struct {
	Action string `json:"action" jsonschema:"get | set"`
	Text   string `json:"text,omitempty" jsonschema:"set only: text to copy"`
	PC     string `json:"pc,omitempty" jsonschema:"PC alias (default: the last connected)"`
}

type notifyIn struct {
	Title   string `json:"title,omitempty" jsonschema:"title (default: Remote Assistance)"`
	Message string `json:"message" jsonschema:"text for the user in front of the PC"`
	PC      string `json:"pc,omitempty" jsonschema:"PC alias (default: the last connected)"`
}

// toArgs converts an input struct into arguments for remotino-agent, removing "pc".
func toArgs(v any) map[string]any {
	b, _ := json.Marshal(v)
	m := map[string]any{}
	_ = json.Unmarshal(b, &m)
	delete(m, "pc")
	return m
}

type callIn struct {
	Tool      string         `json:"tool" jsonschema:"name of the remotino-agent tool"`
	Arguments map[string]any `json:"arguments,omitempty" jsonschema:"tool arguments"`
	PC        string         `json:"pc,omitempty" jsonschema:"PC alias (default: the last connected)"`
}

func text(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func errText(s string) *mcp.CallToolResult {
	r := text(s)
	r.IsError = true
	return r
}

// resolveTarget turns target into a URL, using the LAN search when needed.
func resolveTarget(target, token string) (endpoint, host string, err error) {
	t := strings.TrimSpace(target)

	// Explicit address given by the operator: connect directly.
	if strings.Contains(t, "://") {
		u, perr := url.Parse(t)
		if perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return "", "", fmt.Errorf("invalid URL: %s", t)
		}
		if u.Path == "" || u.Path == "/" {
			u.Path = "/mcp"
		}
		u.User = nil    // no credentials in the URL
		u.RawQuery = "" // the token goes in the header, not the URL
		u.Fragment = ""
		return u.String(), u.Hostname(), nil
	}
	if h, p, serr := net.SplitHostPort(t); serr == nil {
		return fmt.Sprintf("http://%s/mcp", net.JoinHostPort(h, p)), h, nil
	}

	// Otherwise LAN search: only responses that prove they know the token are used,
	// so an impostor cannot get the token sent to it.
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
				return "", "", fmt.Errorf("%d PCs answered but none with this token: specify the IP and token shown in the PC's console", len(list))
			}
			return "", "", errors.New("no remotino-agent found in LAN: specify the IP or name of the PC (e.g. 192.168.1.50 or 192.168.1.50:38711)")
		default:
			var names []string
			for _, f := range good {
				names = append(names, fmt.Sprintf("%s (%s)", f.Host, f.From))
			}
			return "", "", fmt.Errorf("found multiple PCs with this token, specify which: %s", strings.Join(names, ", "))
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
			return "", "", fmt.Errorf("%s answered the search but not with this token (wrong token or unauthenticated response): connect with the IP and token shown in the PC's console", t)
		}
	}
	// Not found in LAN (e.g. other subnet): try directly on the default port.
	return fmt.Sprintf("http://%s/mcp", net.JoinHostPort(t, strconv.Itoa(defaultPort))), t, nil
}

func registerTools(s *mcp.Server, b *bridge) {
	ro := &mcp.ToolAnnotations{ReadOnlyHint: true}
	destructive := true

	mcp.AddTool(s, &mcp.Tool{
		Name:        "lab_discover",
		Description: "Search the LAN for PCs where remotino-agent is running (UDP broadcast). Returns hostname, IP, port, whether it runs as administrator and whether it uses the lab token.",
		Annotations: ro,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in discoverIn) (*mcp.CallToolResult, any, error) {
		wait := 3 * time.Second
		if in.WaitSeconds > 0 && in.WaitSeconds <= 15 {
			wait = time.Duration(in.WaitSeconds) * time.Second
		}
		list, err := discover(wait)
		if err != nil {
			return errText("search failed: " + err.Error()), nil, nil
		}
		if len(list) == 0 {
			return text("No remotino-agent answered. Check that it is started on the PC, that the network is the same (subnet) and that the PC's firewall allows UDP 38712; alternatively, connect specifying IP and token."), nil, nil
		}
		labToken := strings.TrimSpace(os.Getenv("REMOTINO_BRIDGE_TOKEN"))
		var sb strings.Builder
		fmt.Fprintf(&sb, "Found %d PCs:\n", len(list))
		for _, f := range list {
			ver := ""
			if f.FixedToken && labToken != "" {
				if f.verified(labToken) {
					ver = ", verified with the lab token"
				} else {
					ver = ", NOT verified with the lab token (different token or fake response)"
				}
			}
			tok := "one-time token (use the one shown in the console)"
			if f.FixedToken {
				tok = "lab token"
			}
			adm := "standard user"
			if f.Admin {
				adm = "administrator"
			}
			fmt.Fprintf(&sb, "- %s — %s — %s, %s%s, remotino-agent %s, started %s\n", f.Host, f.url(), adm, tok, ver, f.Version, f.Started)
		}
		return text(sb.String()), nil, nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "lab_connect",
		Description: "Connect the AI to a PC with remotino-agent. Without target it uses the only PC found in the LAN. The token is the one shown in the remotino-agent console, or the configured lab one. After connecting, the pc_* tools act on this PC.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in connectIn) (*mcp.CallToolResult, any, error) {
		token := strings.TrimSpace(in.Token)
		if token == "" {
			token = strings.TrimSpace(os.Getenv("REMOTINO_BRIDGE_TOKEN"))
		}
		if token == "" {
			return errText("missing token: ask the operator for the one shown in the remotino-agent console (or configure REMOTINO_BRIDGE_TOKEN)"), nil, nil
		}
		endpoint, host, err := resolveTarget(in.Target, token)
		if err != nil {
			return errText(err.Error()), nil, nil
		}
		sess, err := dial(ctx, endpoint, token)
		if err != nil {
			return errText(err.Error()), nil, nil
		}

		// Verification and identification of the PC.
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

		msg := fmt.Sprintf("Connected to %s (%s). It is the active PC for the pc_* tools.\n\n%s", alias, endpoint, strings.TrimSpace(info))
		return text(msg), nil, nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "lab_status",
		Description: "List the connected PCs and indicate the active one.",
		Annotations: ro,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if len(b.conns) == 0 {
			return text("No PCs connected."), nil, nil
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
			fmt.Fprintf(&sb, "%s %s — %s — connected for %s\n", mark, c.alias, c.url, time.Since(c.connected).Round(time.Second))
		}
		sb.WriteString("(* = active)")
		return text(sb.String()), nil, nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "lab_use",
		Description: "Makes an already connected PC active (for pc_* tools without the pc parameter).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in pcIn) (*mcp.CallToolResult, any, error) {
		c, err := b.get(in.PC)
		if err != nil {
			return errText(err.Error()), nil, nil
		}
		b.mu.Lock()
		b.active = strings.ToLower(c.alias)
		b.mu.Unlock()
		return text("Active PC: " + c.alias), nil, nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "lab_disconnect",
		Description: "Closes the connection with a PC (default: the active one). Does not close remotino-agent on the PC: its console must be closed.",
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
		return text("Disconnected from " + c.alias + ". Remember to close the remotino-agent console on the PC."), nil, nil
	})

	// --- Forwarding of the remotino-agent tools --------------------------------------

	forward := func(ctx context.Context, pc, tool string, args map[string]any, readOnly bool) (*mcp.CallToolResult, any, error) {
		res, err := b.call(ctx, pc, tool, args, readOnly)
		if err != nil {
			return errText(err.Error()), nil, nil
		}
		return res, nil, nil
	}

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_system_info",
		Description: "Assisted PC: OS, uptime, CPU, RAM, manufacturer/model. Read-only.",
		Annotations: ro,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in pcIn) (*mcp.CallToolResult, any, error) {
		return forward(ctx, in.PC, "system_info", map[string]any{}, true)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_health_report",
		Description: "Assisted PC: disk status, SMART/reliability counters, volumes and recent disk errors in the event log. Read-only. May take up to 3 minutes.",
		Annotations: ro,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in pcIn) (*mcp.CallToolResult, any, error) {
		return forward(ctx, in.PC, "health_report", map[string]any{}, true)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_shell_exec",
		Description: "Assisted PC: runs a PowerShell command (with the privileges of the remotino-agent console) and returns stdout/stderr. Logged in the PC's audit log. For destructive or irreversible commands, ask the operator for confirmation first.",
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
		Description: "Assisted PC: reads a text file (UTF-8/UTF-16), truncated to max_bytes. Read-only.",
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
		Description: "Assisted PC: lists a directory (name, size, date). Read-only.",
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
		Description: "Assisted PC: writes or overwrites a text file (e.g. a diagnosis or repair script). Logged in the PC's audit log.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in writeIn) (*mcp.CallToolResult, any, error) {
		return forward(ctx, in.PC, "write_file", map[string]any{"path": in.Path, "content": in.Content}, false)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_screenshot",
		Description: "Assisted PC: captures the screen and returns the image. pc_mouse coordinates refer to the last screenshot. Black screen or error = screen locked or UAC prompt.",
		Annotations: ro,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in screenshotIn) (*mcp.CallToolResult, any, error) {
		return forward(ctx, in.PC, "screenshot", toArgs(in), true)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_mouse",
		Description: "Assisted PC: mouse (move, left_click, right_click, middle_click, double_click, drag, scroll) at the coordinates of the last pc_screenshot. Returns a screenshot after the action. Ask the operator for confirmation before irreversible actions.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mouseIn) (*mcp.CallToolResult, any, error) {
		return forward(ctx, in.PC, "mouse", toArgs(in), false)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_keyboard",
		Description: "Assisted PC: types text (text) and/or presses key combinations (keys: ctrl+c, alt+tab, win+r, enter...). Returns a screenshot after the action. Ctrl+Alt+Del cannot be sent.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in keyboardIn) (*mcp.CallToolResult, any, error) {
		return forward(ctx, in.PC, "keyboard", toArgs(in), false)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_snapshot",
		Description: "Assisted PC: lists the elements of the foreground window's interface (UI Automation), each with an ID to use with pc_element. Prefer it over screenshots for clicking and filling forms: it is more reliable and works even without vision. screenshot=true adds the image with numbered boxes.",
		Annotations: ro,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in snapshotIn) (*mcp.CallToolResult, any, error) {
		return forward(ctx, in.PC, "snapshot", toArgs(in), true)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_element",
		Description: "Assisted PC: acts on an element of the last pc_snapshot by ID (click, double_click, right_click, hover, type with clear/enter). If the interface changed, run pc_snapshot again.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in elementIn) (*mcp.CallToolResult, any, error) {
		return forward(ctx, in.PC, "element", toArgs(in), false)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_wait_for",
		Description: "Assisted PC: waits for a window or text to appear (or disappear with gone=true), up to timeout_seconds. Use it instead of repeated screenshots during installations and loading.",
		Annotations: ro,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in waitForIn) (*mcp.CallToolResult, any, error) {
		return forward(ctx, in.PC, "wait_for", toArgs(in), true)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_window",
		Description: "Assisted PC: window management (list, focus, minimize, maximize, restore, close, move) and launching programs/consoles (launch: devmgmt.msc, diskmgmt.msc, eventvwr.msc, ms-settings:...).",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in windowIn) (*mcp.CallToolResult, any, error) {
		readOnly := strings.EqualFold(in.Action, "list")
		return forward(ctx, in.PC, "window", toArgs(in), readOnly)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_clipboard",
		Description: "Assisted PC: reads (get) or sets (set) the clipboard text. To paste long texts: set, then pc_keyboard keys=ctrl+v.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in clipboardIn) (*mcp.CallToolResult, any, error) {
		return forward(ctx, in.PC, "clipboard", toArgs(in), strings.EqualFold(in.Action, "get"))
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_notify",
		Description: "Assisted PC: shows a notification to the user in front of the PC (e.g. to warn them not to shut down or not to use the mouse).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in notifyIn) (*mcp.CallToolResult, any, error) {
		return forward(ctx, in.PC, "notify", toArgs(in), false)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "pc_call_tool",
		Description: "Assisted PC: invokes by name a remotino-agent tool not covered by the other pc_* (for future versions of remotino-agent).",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in callIn) (*mcp.CallToolResult, any, error) {
		args := in.Arguments
		if args == nil {
			args = map[string]any{}
		}
		return forward(ctx, in.PC, in.Tool, args, false)
	})
}

const instructions = `remotino-bridge connects the AI to PCs under assistance on which the operator started remotino-agent.
Flow: lab_discover to see the PCs in the LAN → lab_connect (target and token as indicated by the operator,
or empty if there is a single PC and a lab token; for a PC in remote mode the target is the
https://...trycloudflare.com URL shown in its console) → pc_system_info / pc_health_report for diagnosis →
pc_shell_exec for targeted PowerShell commands. For the graphical interface: pc_snapshot + pc_element
(preferable, by ID), pc_window for windows and launching consoles (.msc, ms-settings:), pc_wait_for to
wait; pc_screenshot/pc_mouse/pc_keyboard when you need to see or act by coordinates.
If an action reports that the user is using the PC, wait or ask the operator before force=true. Prefer read-only commands; ask the operator
for confirmation before changes to the disk, registry or system. At the end of the work, lab_disconnect
and remind the operator to close the remotino-agent console.`

func main() {
	log.SetOutput(os.Stderr) // stdout is reserved for the MCP protocol
	log.SetPrefix("remotino-bridge: ")

	if len(os.Args) > 1 && (os.Args[1] == "-discover" || os.Args[1] == "--discover") {
		// Quick test from the console: remotino-bridge.exe -discover
		list, err := discover(3 * time.Second)
		if err != nil {
			fmt.Println("error:", err)
			os.Exit(1)
		}
		if len(list) == 0 {
			fmt.Println("no remotino-agent found")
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
		Title:   "Remotino Bridge — lab PC assistance",
	}, &mcp.ServerOptions{Instructions: instructions})

	registerTools(s, newBridge())

	if err := s.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Fatal(err)
	}
}
