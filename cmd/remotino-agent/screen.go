// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

package main

// Screen control tools: screenshot, mouse and keyboard.
// Coordinates used by mouse are ALWAYS in the pixel space of the last
// screenshot returned (which may be resized): conversion to real screen
// coordinates happens here.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"math"
	"strings"
	"sync"
	"time"

	mcp "github.com/modelcontextprotocol/go-sdk/mcp"
	xdraw "golang.org/x/image/draw"
)

const (
	defaultShotWidth = 1280
	maxShotWidth     = 2560
	defaultSettleMs  = 600
)

// Mapping between the last screenshot and the real screen.
type shotMap struct {
	originX, originY int     // top-left corner of the captured area (screen coordinates)
	scale            float64 // screen pixels per screenshot pixel
	w, h             int     // dimensions of the returned screenshot
	all              bool    // all monitors captured
	valid            bool
}

var (
	shotMu   sync.Mutex
	lastShot shotMap
)

func toScreen(x, y int) (int, int, error) {
	shotMu.Lock()
	m := lastShot
	shotMu.Unlock()
	if !m.valid {
		return 0, 0, errors.New("take a screenshot first: coordinates refer to the last screenshot")
	}
	if x < 0 || y < 0 || x >= m.w || y >= m.h {
		return 0, 0, fmt.Errorf("coordinates (%d,%d) outside the %dx%d screenshot", x, y, m.w, m.h)
	}
	sx := m.originX + int(math.Round((float64(x)+0.5)*m.scale-0.5))
	sy := m.originY + int(math.Round((float64(y)+0.5)*m.scale-0.5))
	return sx, sy, nil
}

func fromScreen(sx, sy int) (int, int, bool) {
	shotMu.Lock()
	m := lastShot
	shotMu.Unlock()
	if !m.valid {
		return 0, 0, false
	}
	x := int(float64(sx-m.originX) / m.scale)
	y := int(float64(sy-m.originY) / m.scale)
	return x, y, x >= 0 && y >= 0 && x < m.w && y < m.h
}

// ---------------------------------------------------------------------------
// Screenshot
// ---------------------------------------------------------------------------

type screenshotIn struct {
	Display  string `json:"display,omitempty" jsonschema:"primary (default) = main monitor; all = all monitors together"`
	MaxWidth int    `json:"max_width,omitempty" jsonschema:"max image width in pixels (default 1280, max 2560); larger = more detail"`
	Format   string `json:"format,omitempty" jsonschema:"jpeg (default, lighter) or png (sharper text)"`
}

type shotOpts struct {
	display  string
	maxWidth int
	format   string
	// annotate, if set, draws on the already-resized image.
	annotate func(dst *image.RGBA, m shotMap)
}

func takeShot(o shotOpts) (*mcp.CallToolResult, error) {
	all := strings.EqualFold(o.display, "all")
	img, origin, err := captureScreen(all)
	if err != nil {
		return nil, err
	}
	srcW, srcH := img.Bounds().Dx(), img.Bounds().Dy()

	maxW := o.maxWidth
	if maxW <= 0 {
		maxW = defaultShotWidth
	}
	if maxW > maxShotWidth {
		maxW = maxShotWidth
	}
	out := img
	w, h := srcW, srcH
	if srcW > maxW {
		w = maxW
		h = int(math.Round(float64(srcH) * float64(maxW) / float64(srcW)))
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		xdraw.ApproxBiLinear.Scale(dst, dst.Bounds(), img, img.Bounds(), xdraw.Src, nil)
		out = dst
	}
	m := shotMap{originX: origin.X, originY: origin.Y, scale: float64(srcW) / float64(w), w: w, h: h, all: all, valid: true}
	if o.annotate != nil {
		o.annotate(out, m)
	}

	var buf bytes.Buffer
	mime := "image/jpeg"
	if strings.EqualFold(o.format, "png") {
		mime = "image/png"
		enc := png.Encoder{CompressionLevel: png.BestSpeed}
		err = enc.Encode(&buf, out)
	} else {
		err = jpeg.Encode(&buf, out, &jpeg.Options{Quality: 75})
	}
	if err != nil {
		return nil, fmt.Errorf("codifica immagine: %v", err)
	}

	shotMu.Lock()
	lastShot = m
	shotMu.Unlock()

	desc := fmt.Sprintf("Screenshot %dx%d (schermo reale %dx%d, scala %.2f).", w, h, srcW, srcH, m.scale)
	if cx, cy, err := cursorPos(); err == nil {
		if x, y, ok := fromScreen(cx, cy); ok {
			desc += fmt.Sprintf(" Puntatore del mouse a (%d,%d).", x, y)
		}
	}
	desc += " Le coordinate per mouse si riferiscono a questa immagine."

	return &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.TextContent{Text: desc},
		&mcp.ImageContent{Data: buf.Bytes(), MIMEType: mime},
	}}, nil
}

func screenshotTool(_ context.Context, _ *mcp.CallToolRequest, in screenshotIn) (*mcp.CallToolResult, any, error) {
	res, err := takeShot(shotOpts{display: in.Display, maxWidth: in.MaxWidth, format: in.Format})
	if err != nil {
		return nil, nil, err
	}
	return res, nil, nil
}

// afterAction restituisce un testo e, se richiesto, un nuovo screenshot con le
// stesse impostazioni dell'ultimo.
func afterAction(msg string, screenshot *bool, waitMs int) *mcp.CallToolResult {
	if screenshot != nil && !*screenshot {
		return textResult(msg)
	}
	if waitMs <= 0 {
		waitMs = defaultSettleMs
	}
	if waitMs > 5000 {
		waitMs = 5000
	}
	time.Sleep(time.Duration(waitMs) * time.Millisecond)

	shotMu.Lock()
	prev := lastShot
	shotMu.Unlock()
	opts := shotOpts{}
	if prev.valid {
		opts.maxWidth = prev.w
		if prev.all {
			opts.display = "all"
		}
	}
	res, err := takeShot(opts)
	if err != nil {
		return textResult(msg + "\n(screenshot successivo non riuscito: " + err.Error() + ")")
	}
	res.Content = append([]mcp.Content{&mcp.TextContent{Text: msg}}, res.Content...)
	return res
}

// ---------------------------------------------------------------------------
// Mouse
// ---------------------------------------------------------------------------

type mouseIn struct {
	Action     string `json:"action" jsonschema:"move | left_click | right_click | middle_click | double_click | drag | scroll"`
	X          int    `json:"x" jsonschema:"coordinata X nello screenshot (per drag: punto di partenza)"`
	Y          int    `json:"y" jsonschema:"coordinata Y nello screenshot (per drag: punto di partenza)"`
	ToX        int    `json:"to_x,omitempty" jsonschema:"solo drag: X di arrivo nello screenshot"`
	ToY        int    `json:"to_y,omitempty" jsonschema:"solo drag: Y di arrivo nello screenshot"`
	Direction  string `json:"direction,omitempty" jsonschema:"solo scroll: up | down | left | right (default down)"`
	Amount     int    `json:"amount,omitempty" jsonschema:"solo scroll: numero di scatti della rotella (default 3)"`
	Modifiers  string `json:"modifiers,omitempty" jsonschema:"tasti tenuti premuti durante l'azione, es. ctrl o ctrl+shift"`
	Force      bool   `json:"force,omitempty" jsonschema:"agisce anche se l'utente sta usando il PC (solo con il suo consenso)"`
	Screenshot *bool  `json:"screenshot,omitempty" jsonschema:"restituisce uno screenshot dopo l'azione (default true)"`
	WaitMs     int    `json:"wait_ms,omitempty" jsonschema:"attesa in ms prima dello screenshot successivo (default 600)"`
}

func mouseTool(_ context.Context, _ *mcp.CallToolRequest, in mouseIn) (*mcp.CallToolResult, any, error) {
	action := strings.ToLower(strings.TrimSpace(in.Action))
	sx, sy, err := toScreen(in.X, in.Y)
	if err != nil {
		return nil, nil, err
	}
	mods, err := parseKeys(in.Modifiers)
	if err != nil {
		return nil, nil, err
	}
	if err := checkUserIdle(in.Force); err != nil {
		return nil, nil, err
	}
	audit("mouse", fmt.Sprintf("%s (%d,%d) mods=%q", action, in.X, in.Y, in.Modifiers))

	if err := keysDown(mods); err != nil {
		return nil, nil, err
	}
	defer keysUp(mods)

	switch action {
	case "move":
		err = moveTo(sx, sy)
	case "left_click", "click":
		err = click(sx, sy, "left", 1)
	case "right_click":
		err = click(sx, sy, "right", 1)
	case "middle_click":
		err = click(sx, sy, "middle", 1)
	case "double_click":
		err = click(sx, sy, "left", 2)
	case "drag":
		var tx, ty int
		tx, ty, err = toScreen(in.ToX, in.ToY)
		if err == nil {
			err = drag(sx, sy, tx, ty)
		}
	case "scroll":
		n := in.Amount
		if n <= 0 {
			n = 3
		}
		dir := strings.ToLower(in.Direction)
		if dir == "" {
			dir = "down"
		}
		err = scroll(sx, sy, dir, n)
	default:
		err = fmt.Errorf("azione %q non valida", in.Action)
	}
	if err != nil {
		return nil, nil, err
	}
	return afterAction(fmt.Sprintf("Eseguito %s su (%d,%d).", action, in.X, in.Y), in.Screenshot, in.WaitMs), nil, nil
}

// ---------------------------------------------------------------------------
// Tastiera
// ---------------------------------------------------------------------------

type keyboardIn struct {
	Text       string `json:"text,omitempty" jsonschema:"text to type as-is (Unicode; \\n = Enter, \\t = Tab)"`
	Keys       string `json:"keys,omitempty" jsonschema:"key combination, e.g. enter, ctrl+c, alt+f4, win+r, ctrl+shift+esc; multiple combinations separated by space are pressed in sequence"`
	Repeat     int    `json:"repeat,omitempty" jsonschema:"ripete la combinazione keys (default 1, max 50)"`
	Force      bool   `json:"force,omitempty" jsonschema:"agisce anche se l'utente sta usando il PC (solo con il suo consenso)"`
	Screenshot *bool  `json:"screenshot,omitempty" jsonschema:"restituisce uno screenshot dopo l'azione (default true)"`
	WaitMs     int    `json:"wait_ms,omitempty" jsonschema:"attesa in ms prima dello screenshot successivo (default 600)"`
}

func keyboardTool(_ context.Context, _ *mcp.CallToolRequest, in keyboardIn) (*mcp.CallToolResult, any, error) {
	if in.Text == "" && in.Keys == "" {
		return nil, nil, errors.New("indicare text oppure keys")
	}
	if err := checkUserIdle(in.Force); err != nil {
		return nil, nil, err
	}
	var done []string
	if in.Keys != "" {
		combos := strings.Fields(in.Keys)
		var parsed [][]keySpec
		for _, c := range combos {
			k, err := parseKeys(c)
			if err != nil {
				return nil, nil, err
			}
			if len(k) == 0 {
				continue
			}
			parsed = append(parsed, k)
		}
		rep := in.Repeat
		if rep <= 0 {
			rep = 1
		}
		if rep > 50 {
			rep = 50
		}
		audit("keyboard", fmt.Sprintf("keys=%q x%d", in.Keys, rep))
		for i := 0; i < rep; i++ {
			for _, k := range parsed {
				if err := pressCombo(k); err != nil {
					return nil, nil, err
				}
				time.Sleep(30 * time.Millisecond)
			}
		}
		done = append(done, fmt.Sprintf("premuto %s", in.Keys))
		if rep > 1 {
			done[len(done)-1] += fmt.Sprintf(" ×%d", rep)
		}
	}
	if in.Text != "" {
		audit("keyboard", fmt.Sprintf("text (%d caratteri)", len([]rune(in.Text))))
		if err := typeText(in.Text); err != nil {
			return nil, nil, err
		}
		done = append(done, fmt.Sprintf("digitati %d caratteri", len([]rune(in.Text))))
	}
	return afterAction(strings.Join(done, "; ")+".", in.Screenshot, in.WaitMs), nil, nil
}

// keySpec descrive un tasto virtuale.
type keySpec struct {
	vk       uint16
	extended bool
}

var keyNames = map[string]keySpec{
	"ctrl": {0x11, false}, "control": {0x11, false}, "alt": {0x12, false}, "shift": {0x10, false},
	"win": {0x5B, true}, "windows": {0x5B, true}, "cmd": {0x5B, true}, "super": {0x5B, true},
	"enter": {0x0D, false}, "return": {0x0D, false}, "tab": {0x09, false},
	"esc": {0x1B, false}, "escape": {0x1B, false}, "space": {0x20, false},
	"backspace": {0x08, false}, "delete": {0x2E, true}, "del": {0x2E, true}, "insert": {0x2D, true}, "ins": {0x2D, true},
	"home": {0x24, true}, "end": {0x23, true}, "pageup": {0x21, true}, "pgup": {0x21, true},
	"pagedown": {0x22, true}, "pgdn": {0x22, true},
	"up": {0x26, true}, "down": {0x28, true}, "left": {0x25, true}, "right": {0x27, true},
	"capslock": {0x14, false}, "printscreen": {0x2C, true}, "prtsc": {0x2C, true},
	"menu": {0x5D, true}, "apps": {0x5D, true}, "pause": {0x13, false},
	"volumeup": {0xAF, true}, "volumedown": {0xAE, true}, "volumemute": {0xAD, true},
}

// parseKeys interpreta "ctrl+shift+esc" in una lista di tasti.
func parseKeys(s string) ([]keySpec, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return nil, nil
	}
	var out []keySpec
	for _, p := range strings.Split(s, "+") {
		p = strings.TrimSpace(p)
		if p == "" {
			return nil, fmt.Errorf("combinazione %q non valida", s)
		}
		if k, ok := keyNames[p]; ok {
			out = append(out, k)
			continue
		}
		if len(p) == 1 {
			c := p[0]
			switch {
			case c >= 'a' && c <= 'z':
				out = append(out, keySpec{uint16(c - 'a' + 'A'), false})
				continue
			case c >= '0' && c <= '9':
				out = append(out, keySpec{uint16(c), false})
				continue
			}
		}
		if len(p) >= 2 && p[0] == 'f' {
			var n int
			if _, err := fmt.Sscanf(p[1:], "%d", &n); err == nil && n >= 1 && n <= 24 && fmt.Sprint(n) == p[1:] {
				out = append(out, keySpec{uint16(0x70 + n - 1), false})
				continue
			}
		}
		return nil, fmt.Errorf("tasto sconosciuto %q (per digitare testo usa il parametro text)", p)
	}
	return out, nil
}

func pressCombo(keys []keySpec) error {
	if err := keysDown(keys); err != nil {
		return err
	}
	return keysUp(keys)
}
