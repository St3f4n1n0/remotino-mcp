// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

package main

// Snapshot dell'interfaccia tramite UI Automation (UIAutomationClient .NET,
// presente in ogni Windows): elenco degli elementi visibili con un ID numerico,
// così Claude può agire su "l'elemento 12" invece che su coordinate.
// Viene eseguito da Windows PowerShell 5.1 nella sessione dell'utente.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"strings"
	"sync"
	"time"

	mcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

// psParams antepone allo script la variabile $p con i parametri, passati in
// base64 per evitare qualsiasi problema di quoting o iniezione.
func psParams(params any, script string) string {
	b, _ := json.Marshal(params)
	enc := base64.StdEncoding.EncodeToString(b)
	return fmt.Sprintf("$p = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('%s')) | ConvertFrom-Json\n", enc) + script
}

// Intestazione comune: assembly UIA, finestra in primo piano, DPI fisici.
const psUIAHeader = `
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName UIAutomationClient, UIAutomationTypes
if (-not ('LA.W' -as [type])) {
Add-Type -Namespace LA -Name W -MemberDefinition @'
[DllImport("user32.dll")] public static extern IntPtr GetForegroundWindow();
[DllImport("user32.dll")] public static extern IntPtr SetThreadDpiAwarenessContext(IntPtr c);
'@
}
try { [void][LA.W]::SetThreadDpiAwarenessContext([IntPtr](-4)) } catch {}
$AE = [System.Windows.Automation.AutomationElement]
$TS = [System.Windows.Automation.TreeScope]
function Find-Root($title) {
  if ($title) {
    $kids = $AE::RootElement.FindAll($TS::Children, [System.Windows.Automation.Condition]::TrueCondition)
    foreach ($k in $kids) { if ($k.Current.Name -like ('*' + $title + '*')) { return $k } }
    throw "finestra non trovata: $title"
  }
  $h = [LA.W]::GetForegroundWindow()
  if ($h -eq [IntPtr]::Zero) { throw 'nessuna finestra in primo piano (schermo bloccato?)' }
  return $AE::FromHandle($h)
}
$visibleCond = New-Object System.Windows.Automation.AndCondition(
  (New-Object System.Windows.Automation.PropertyCondition($AE::IsOffscreenProperty, $false)),
  (New-Object System.Windows.Automation.PropertyCondition($AE::IsControlElementProperty, $true)))
`

const psSnapshot = psUIAHeader + `
$root = Find-Root $p.window
$winName = $root.Current.Name
$procName = ''
try { $procName = (Get-Process -Id $root.Current.ProcessId -ErrorAction Stop).ProcessName } catch {}
$cr = New-Object System.Windows.Automation.CacheRequest
foreach ($pr in @($AE::NameProperty, $AE::ControlTypeProperty, $AE::AutomationIdProperty, $AE::BoundingRectangleProperty,
                  $AE::IsEnabledProperty, $AE::HasKeyboardFocusProperty, $AE::IsPasswordProperty,
                  [System.Windows.Automation.ValuePattern]::ValueProperty,
                  [System.Windows.Automation.TogglePattern]::ToggleStateProperty)) { $cr.Add($pr) }
$cr.Push()
try { $all = $root.FindAll($TS::Descendants, $visibleCond) } finally { $cr.Pop() }
$out = New-Object System.Collections.Generic.List[object]
foreach ($e in $all) {
  try {
    $r = $e.Cached.BoundingRectangle
    if ($r.IsEmpty -or [double]::IsInfinity($r.X) -or $r.Width -lt 2 -or $r.Height -lt 2) { continue }
    $ct = $e.Cached.ControlType.ProgrammaticName -replace '^ControlType\.', ''
    $v = $null
    if (-not $e.Cached.IsPassword) {
      try { $v = $e.GetCachedPropertyValue([System.Windows.Automation.ValuePattern]::ValueProperty) } catch {}
      if ($v -isnot [string]) { $v = $null }
    }
    $tg = $null
    try { $tv = $e.GetCachedPropertyValue([System.Windows.Automation.TogglePattern]::ToggleStateProperty); if ($tv -ne $AE::NotSupported) { $tg = "$tv" } } catch {}
    $out.Add([pscustomobject]@{ n = $e.Cached.Name; t = $ct; a = $e.Cached.AutomationId;
      x = [int]$r.X; y = [int]$r.Y; w = [int]$r.Width; h = [int]$r.Height;
      en = $e.Cached.IsEnabled; f = $e.Cached.HasKeyboardFocus; v = $v; tg = $tg })
  } catch {}
}
ConvertTo-Json -Compress -Depth 4 -InputObject ([pscustomobject]@{ window = $winName; process = $procName; elements = $out })
`

const psWaitText = psUIAHeader + `
$start = Get-Date
$deadline = $start.AddSeconds([double]$p.timeout)
$pattern = '*' + $p.text + '*'
$cr = New-Object System.Windows.Automation.CacheRequest
$cr.Add($AE::NameProperty)
do {
  $hit = $null
  try {
    $root = Find-Root $null
    $cr.Push()
    try { $all = $root.FindAll($TS::Descendants, $visibleCond) } finally { $cr.Pop() }
    foreach ($e in $all) { if ($e.Cached.Name -like $pattern) { $hit = $e.Cached.Name; break } }
    if (-not $hit) {
      foreach ($k in $AE::RootElement.FindAll($TS::Children, [System.Windows.Automation.Condition]::TrueCondition)) {
        if ($k.Current.Name -like $pattern) { $hit = $k.Current.Name; break }
      }
    }
  } catch {}
  $present = [bool]$hit
  if ($present -ne [bool]$p.gone) {
    ConvertTo-Json -Compress -InputObject ([pscustomobject]@{ ok = $true; hit = $hit; secs = [int]((Get-Date) - $start).TotalSeconds })
    return
  }
  Start-Sleep -Milliseconds 700
} while ((Get-Date) -lt $deadline)
ConvertTo-Json -Compress -InputObject ([pscustomobject]@{ ok = $false; hit = $null; secs = [int]((Get-Date) - $start).TotalSeconds })
`

// ---------------------------------------------------------------------------

type uiElem struct {
	Name    string  `json:"n"`
	Type    string  `json:"t"`
	AutoID  string  `json:"a"`
	X       int     `json:"x"`
	Y       int     `json:"y"`
	W       int     `json:"w"`
	H       int     `json:"h"`
	Enabled bool    `json:"en"`
	Focus   bool    `json:"f"`
	Value   *string `json:"v"`
	Toggle  *string `json:"tg"`
	id      int
}

type uiSnapshot struct {
	Window   string   `json:"window"`
	Process  string   `json:"process"`
	Elements []uiElem `json:"elements"`
}

var (
	elemMu   sync.Mutex
	elems    = map[int]uiElem{}
	elemWin  string
	elemTime time.Time
)

var interactiveTypes = map[string]bool{
	"Button": true, "Edit": true, "ComboBox": true, "CheckBox": true, "RadioButton": true,
	"Hyperlink": true, "ListItem": true, "MenuItem": true, "TabItem": true, "TreeItem": true,
	"Slider": true, "Spinner": true, "SplitButton": true, "DataItem": true, "Document": true,
	"HeaderItem": true, "MenuBar": false,
}

type snapshotIn struct {
	Window      string `json:"window,omitempty" jsonschema:"parte del titolo della finestra da analizzare (default: finestra in primo piano)"`
	MaxElements int    `json:"max_elements,omitempty" jsonschema:"elementi massimi da elencare (default 150, max 400); i controlli interattivi hanno la precedenza sulle etichette"`
	Screenshot  bool   `json:"screenshot,omitempty" jsonschema:"aggiunge uno screenshot con i riquadri numerati degli elementi"`
	MaxWidth    int    `json:"max_width,omitempty" jsonschema:"larghezza dello screenshot annotato (default 1280)"`
}

func snapshotTool(_ context.Context, _ *mcp.CallToolRequest, in snapshotIn) (*mcp.CallToolResult, any, error) {
	out, err := runPS(psParams(map[string]any{"window": in.Window}, psSnapshot), 90*time.Second)
	if err != nil {
		return nil, nil, fmt.Errorf("snapshot non riuscito: %v", err)
	}
	var snap uiSnapshot
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &snap); err != nil {
		return nil, nil, fmt.Errorf("risposta UI Automation non valida: %v", err)
	}

	maxN := in.MaxElements
	if maxN <= 0 {
		maxN = 150
	}
	if maxN > 400 {
		maxN = 400
	}

	// Selezione: prima i controlli interattivi, poi le etichette con testo,
	// mantenendo l'ordine dell'albero.
	keep := make([]bool, len(snap.Elements))
	n := 0
	for pass := 0; pass < 2 && n < maxN; pass++ {
		for i, e := range snap.Elements {
			if keep[i] || n >= maxN {
				continue
			}
			interactive := interactiveTypes[e.Type]
			named := strings.TrimSpace(e.Name) != "" || e.Value != nil
			if (pass == 0 && interactive) || (pass == 1 && named) {
				keep[i] = true
				n++
			}
		}
	}
	omitted := 0
	var list []uiElem
	for i, e := range snap.Elements {
		if keep[i] {
			list = append(list, e)
		} else if interactiveTypes[e.Type] || strings.TrimSpace(e.Name) != "" {
			omitted++
		}
	}

	elemMu.Lock()
	elems = map[int]uiElem{}
	for i := range list {
		list[i].id = i + 1
		elems[list[i].id] = list[i]
	}
	elemWin = snap.Window
	elemTime = time.Now()
	elemMu.Unlock()

	var b strings.Builder
	fmt.Fprintf(&b, "Finestra: %q", snap.Window)
	if snap.Process != "" {
		fmt.Fprintf(&b, " (processo %s)", snap.Process)
	}
	fmt.Fprintf(&b, " — %d elementi", len(list))
	if omitted > 0 {
		fmt.Fprintf(&b, " (altri %d omessi: aumenta max_elements o indica una finestra più specifica)", omitted)
	}
	b.WriteString(". Usa il tool element con l'ID tra parentesi quadre.\n")
	for _, e := range list {
		fmt.Fprintf(&b, "[%d] %s", e.id, e.Type)
		if name := clip(e.Name, 80); name != "" {
			fmt.Fprintf(&b, " %q", name)
		}
		if e.Value != nil && *e.Value != "" && *e.Value != e.Name {
			fmt.Fprintf(&b, " valore=%q", clip(*e.Value, 80))
		}
		if e.Toggle != nil {
			fmt.Fprintf(&b, " stato=%s", *e.Toggle)
		}
		if !e.Enabled {
			b.WriteString(" (disabilitato)")
		}
		if e.Focus {
			b.WriteString(" [focus]")
		}
		if e.AutoID != "" && len(e.AutoID) <= 40 {
			fmt.Fprintf(&b, " id=%s", e.AutoID)
		}
		b.WriteString("\n")
	}

	res := textResult(b.String())
	if in.Screenshot {
		shot, err := takeShot(shotOpts{maxWidth: in.MaxWidth, display: "all", annotate: func(dst *image.RGBA, m shotMap) {
			drawElements(dst, m, list)
		}})
		if err != nil {
			b.WriteString("\n(screenshot annotato non riuscito: " + err.Error() + ")")
			return textResult(b.String()), nil, nil
		}
		res.Content = append(res.Content, shot.Content...)
	}
	return res, nil, nil
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

var boxColors = []color.RGBA{
	{230, 25, 75, 255}, {60, 180, 75, 255}, {0, 130, 200, 255}, {245, 130, 48, 255},
	{145, 30, 180, 255}, {0, 128, 128, 255}, {170, 110, 40, 255}, {128, 0, 0, 255},
}

// drawElements disegna i riquadri numerati degli elementi sullo screenshot.
func drawElements(dst *image.RGBA, m shotMap, list []uiElem) {
	face := basicfont.Face7x13
	for i, e := range list {
		x0 := int(float64(e.X-m.originX) / m.scale)
		y0 := int(float64(e.Y-m.originY) / m.scale)
		x1 := int(float64(e.X+e.W-m.originX) / m.scale)
		y1 := int(float64(e.Y+e.H-m.originY) / m.scale)
		r := image.Rect(x0, y0, x1, y1).Intersect(dst.Bounds())
		if r.Empty() {
			continue
		}
		c := boxColors[i%len(boxColors)]
		u := image.NewUniform(c)
		for _, edge := range []image.Rectangle{
			image.Rect(r.Min.X, r.Min.Y, r.Max.X, r.Min.Y+2), image.Rect(r.Min.X, r.Max.Y-2, r.Max.X, r.Max.Y),
			image.Rect(r.Min.X, r.Min.Y, r.Min.X+2, r.Max.Y), image.Rect(r.Max.X-2, r.Min.Y, r.Max.X, r.Max.Y),
		} {
			draw.Draw(dst, edge.Intersect(dst.Bounds()), u, image.Point{}, draw.Src)
		}
		label := fmt.Sprint(e.id)
		lw := len(label)*7 + 4
		lr := image.Rect(r.Min.X, r.Min.Y-13, r.Min.X+lw, r.Min.Y)
		if lr.Min.Y < 0 {
			lr = lr.Add(image.Pt(0, 13))
		}
		draw.Draw(dst, lr.Intersect(dst.Bounds()), u, image.Point{}, draw.Src)
		d := font.Drawer{Dst: dst, Src: image.White, Face: face,
			Dot: fixed.P(lr.Min.X+2, lr.Min.Y+10)}
		d.DrawString(label)
	}
}

// ---------------------------------------------------------------------------
// Azioni su un elemento dell'ultimo snapshot
// ---------------------------------------------------------------------------

type elementIn struct {
	ID         int    `json:"id" jsonschema:"ID dell'elemento nell'ultimo snapshot"`
	Action     string `json:"action,omitempty" jsonschema:"click (default) | double_click | right_click | hover | type"`
	Text       string `json:"text,omitempty" jsonschema:"solo type: testo da scrivere nell'elemento"`
	Clear      bool   `json:"clear,omitempty" jsonschema:"solo type: svuota il campo prima di scrivere (ctrl+a, canc)"`
	Enter      bool   `json:"enter,omitempty" jsonschema:"solo type: preme Invio dopo il testo"`
	Force      bool   `json:"force,omitempty" jsonschema:"agisce anche se l'utente sta usando il PC (solo con il suo consenso)"`
	Screenshot *bool  `json:"screenshot,omitempty" jsonschema:"screenshot dopo l'azione (default true)"`
	WaitMs     int    `json:"wait_ms,omitempty" jsonschema:"attesa in ms prima dello screenshot (default 600)"`
}

func elementTool(_ context.Context, _ *mcp.CallToolRequest, in elementIn) (*mcp.CallToolResult, any, error) {
	elemMu.Lock()
	e, ok := elems[in.ID]
	age := time.Since(elemTime)
	win := elemWin
	elemMu.Unlock()
	if !ok {
		return nil, nil, errors.New("ID non presente nell'ultimo snapshot: rifai snapshot")
	}
	if err := checkUserIdle(in.Force); err != nil {
		return nil, nil, err
	}
	cx, cy := e.X+e.W/2, e.Y+e.H/2
	action := strings.ToLower(strings.TrimSpace(in.Action))
	if action == "" {
		action = "click"
	}
	audit("element", fmt.Sprintf("%s [%d] %s %q in %q", action, in.ID, e.Type, clip(e.Name, 60), win))

	var err error
	switch action {
	case "click":
		err = click(cx, cy, "left", 1)
	case "double_click":
		err = click(cx, cy, "left", 2)
	case "right_click":
		err = click(cx, cy, "right", 1)
	case "hover":
		err = moveTo(cx, cy)
	case "type":
		if err = click(cx, cy, "left", 1); err != nil {
			break
		}
		time.Sleep(120 * time.Millisecond)
		if in.Clear {
			k, _ := parseKeys("ctrl+a")
			if err = pressCombo(k); err != nil {
				break
			}
			k, _ = parseKeys("delete")
			if err = pressCombo(k); err != nil {
				break
			}
		}
		if err = typeText(in.Text); err != nil {
			break
		}
		if in.Enter {
			k, _ := parseKeys("enter")
			err = pressCombo(k)
		}
	default:
		err = fmt.Errorf("azione %q non valida", in.Action)
	}
	if err != nil {
		return nil, nil, err
	}
	msg := fmt.Sprintf("Eseguito %s su [%d] %s %q.", action, in.ID, e.Type, clip(e.Name, 60))
	if age > 2*time.Minute {
		msg += " (snapshot vecchio di oltre 2 minuti: se l'interfaccia è cambiata rifai snapshot)"
	}
	return afterAction(msg, in.Screenshot, in.WaitMs), nil, nil
}

// ---------------------------------------------------------------------------
// Attesa
// ---------------------------------------------------------------------------

type waitForIn struct {
	Window         string `json:"window,omitempty" jsonschema:"attende una finestra il cui titolo contiene questo testo"`
	Text           string `json:"text,omitempty" jsonschema:"attende un elemento con questo testo nella finestra in primo piano (o un titolo di finestra)"`
	Gone           bool   `json:"gone,omitempty" jsonschema:"attende invece che finestra/testo SPARISCANO (es. barra di avanzamento)"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"attesa massima (default 30, max 300)"`
}

func waitForTool(ctx context.Context, _ *mcp.CallToolRequest, in waitForIn) (*mcp.CallToolResult, any, error) {
	if in.Window == "" && in.Text == "" {
		return nil, nil, errors.New("indicare window e/o text")
	}
	timeout := time.Duration(in.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if timeout > 300*time.Second {
		timeout = 300 * time.Second
	}
	start := time.Now()
	deadline := start.Add(timeout)
	verb := "comparsa"
	if in.Gone {
		verb = "sparizione"
	}

	if in.Window != "" {
		found := ""
		for {
			found = ""
			for _, w := range listWindows() {
				if strings.Contains(strings.ToLower(w.Title), strings.ToLower(in.Window)) {
					found = w.Title
					break
				}
			}
			if (found != "") != in.Gone {
				break
			}
			if time.Now().After(deadline) || ctx.Err() != nil {
				return textResult(fmt.Sprintf("Timeout dopo %s: nessuna %s della finestra %q.", timeout, verb, in.Window)), nil, nil
			}
			time.Sleep(500 * time.Millisecond)
		}
		if in.Text == "" {
			msg := fmt.Sprintf("Finestra %q: %s rilevata dopo %ds.", in.Window, verb, int(time.Since(start).Seconds()))
			if found != "" {
				msg = fmt.Sprintf("Finestra %q comparsa dopo %ds.", found, int(time.Since(start).Seconds()))
			}
			return textResult(msg), nil, nil
		}
	}

	left := time.Until(deadline)
	if left < time.Second {
		left = time.Second
	}
	out, err := runPS(psParams(map[string]any{"text": in.Text, "gone": in.Gone, "timeout": int(left.Seconds())}, psWaitText), left+60*time.Second)
	if err != nil {
		return nil, nil, fmt.Errorf("attesa non riuscita: %v", err)
	}
	var r struct {
		OK   bool    `json:"ok"`
		Hit  *string `json:"hit"`
		Secs int     `json:"secs"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &r); err != nil {
		return nil, nil, fmt.Errorf("risposta non valida: %v", err)
	}
	total := int(time.Since(start).Seconds())
	if !r.OK {
		return textResult(fmt.Sprintf("Timeout dopo %ds: nessuna %s del testo %q.", total, verb, in.Text)), nil, nil
	}
	if r.Hit != nil {
		return textResult(fmt.Sprintf("Testo trovato dopo %ds: %q.", total, clip(*r.Hit, 120))), nil, nil
	}
	return textResult(fmt.Sprintf("Testo %q sparito dopo %ds.", in.Text, total)), nil, nil
}
