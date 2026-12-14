// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

package main

// Tool per finestre, appunti e notifiche.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	mcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

type windowIn struct {
	Action     string `json:"action" jsonschema:"list | focus | minimize | maximize | restore | close | move | launch"`
	Title      string `json:"title,omitempty" jsonschema:"parte del titolo della finestra (per focus/minimize/maximize/restore/close/move)"`
	Handle     uint64 `json:"handle,omitempty" jsonschema:"handle della finestra da list (alternativa a title, univoca)"`
	X          *int   `json:"x,omitempty" jsonschema:"solo move: posizione X in pixel reali dello schermo"`
	Y          *int   `json:"y,omitempty" jsonschema:"solo move: posizione Y in pixel reali dello schermo"`
	Width      int    `json:"width,omitempty" jsonschema:"solo move: larghezza in pixel reali"`
	Height     int    `json:"height,omitempty" jsonschema:"solo move: altezza in pixel reali"`
	Command    string `json:"command,omitempty" jsonschema:"solo launch: programma, file, .msc/.cpl o URI (es. notepad, devmgmt.msc, ms-settings:storagesense)"`
	Args       string `json:"args,omitempty" jsonschema:"solo launch: argomenti"`
	Force      bool   `json:"force,omitempty" jsonschema:"agisce anche se l'utente sta usando il PC (solo con il suo consenso)"`
	Screenshot bool   `json:"screenshot,omitempty" jsonschema:"restituisce uno screenshot dopo l'azione (default false)"`
}

func findWindow(title string, handle uint64) (winInfo, error) {
	wins := listWindows()
	if handle != 0 {
		for _, w := range wins {
			if w.Handle == handle {
				return w, nil
			}
		}
		return winInfo{}, fmt.Errorf("nessuna finestra visibile con handle %d", handle)
	}
	if title == "" {
		return winInfo{}, errors.New("indicare title o handle")
	}
	var matches []winInfo
	for _, w := range wins {
		if strings.Contains(strings.ToLower(w.Title), strings.ToLower(title)) {
			matches = append(matches, w)
		}
	}
	switch len(matches) {
	case 0:
		return winInfo{}, fmt.Errorf("nessuna finestra il cui titolo contiene %q (usa action=list)", title)
	case 1:
		return matches[0], nil
	}
	for _, w := range matches { // preferisce il titolo identico
		if strings.EqualFold(w.Title, title) {
			return w, nil
		}
	}
	var names []string
	for _, w := range matches {
		names = append(names, fmt.Sprintf("%q (handle %d)", w.Title, w.Handle))
	}
	return winInfo{}, fmt.Errorf("più finestre corrispondono, usa handle: %s", strings.Join(names, ", "))
}

func windowTool(_ context.Context, _ *mcp.CallToolRequest, in windowIn) (*mcp.CallToolResult, any, error) {
	action := strings.ToLower(strings.TrimSpace(in.Action))
	no := false
	shot := &no
	if in.Screenshot {
		shot = nil
	}

	switch action {
	case "list":
		wins := listWindows()
		if len(wins) == 0 {
			return textResult("Nessuna finestra visibile (schermo bloccato o sessione senza desktop?)."), nil, nil
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%d finestre (* = primo piano; coordinate in pixel reali):\n", len(wins))
		for _, w := range wins {
			mark := " "
			if w.Foreground {
				mark = "*"
			}
			state := ""
			if w.Minimized {
				state = " [ridotta a icona]"
			} else if w.Maximized {
				state = " [ingrandita]"
			}
			fmt.Fprintf(&b, "%s %q — %s (pid %d) — handle %d — %dx%d a (%d,%d)%s\n",
				mark, clip(w.Title, 90), w.Process, w.PID, w.Handle, w.W, w.H, w.X, w.Y, state)
		}
		return textResult(b.String()), nil, nil

	case "launch":
		if strings.TrimSpace(in.Command) == "" {
			return nil, nil, errors.New("indicare command")
		}
		if err := checkUserIdle(in.Force); err != nil {
			return nil, nil, err
		}
		audit("window", fmt.Sprintf("launch %q %q", in.Command, in.Args))
		script := psParams(map[string]any{"cmd": in.Command, "args": in.Args}, `
$ErrorActionPreference = 'Stop'
if ($p.args) { Start-Process -FilePath $p.cmd -ArgumentList $p.args } else { Start-Process -FilePath $p.cmd }
'avviato'`)
		if _, err := runPS(script, 30*time.Second); err != nil {
			return nil, nil, fmt.Errorf("avvio non riuscito: %v", err)
		}
		return afterAction(fmt.Sprintf("Avviato %s %s.", in.Command, in.Args), shot, 1500), nil, nil
	}

	w, err := findWindow(in.Title, in.Handle)
	if err != nil {
		return nil, nil, err
	}
	if err := checkUserIdle(in.Force); err != nil {
		return nil, nil, err
	}
	audit("window", fmt.Sprintf("%s %q (handle %d)", action, w.Title, w.Handle))

	switch action {
	case "focus":
		err = focusWindow(w.Handle)
	case "minimize", "maximize", "restore":
		err = showWindow(w.Handle, action)
	case "close":
		err = closeWindow(w.Handle)
	case "move":
		x, y := w.X, w.Y
		if in.X != nil {
			x = *in.X
		}
		if in.Y != nil {
			y = *in.Y
		}
		wd, ht := w.W, w.H
		if in.Width > 0 {
			wd = in.Width
		}
		if in.Height > 0 {
			ht = in.Height
		}
		err = moveWindow(w.Handle, x, y, wd, ht)
	default:
		err = fmt.Errorf("azione %q non valida", in.Action)
	}
	if err != nil {
		return nil, nil, err
	}
	msg := fmt.Sprintf("Eseguito %s su %q.", action, w.Title)
	if action == "close" {
		msg += " (inviata richiesta di chiusura: l'app potrebbe chiedere di salvare)"
	}
	return afterAction(msg, shot, 0), nil, nil
}

// ---------------------------------------------------------------------------

type clipboardIn struct {
	Action string `json:"action" jsonschema:"get | set"`
	Text   string `json:"text,omitempty" jsonschema:"solo set: testo da copiare negli appunti"`
}

func clipboardTool(_ context.Context, _ *mcp.CallToolRequest, in clipboardIn) (*mcp.CallToolResult, any, error) {
	switch strings.ToLower(in.Action) {
	case "get":
		out, err := runPS(`$t = Get-Clipboard -Raw; if ($null -eq $t) { '' } else { $t }`, 30*time.Second)
		if err != nil {
			return nil, nil, err
		}
		out = strings.TrimRight(out, "\r\n")
		if out == "" {
			return textResult("(appunti vuoti o senza testo)"), nil, nil
		}
		return textResult(truncate(out, maxOutputBytes)), nil, nil
	case "set":
		audit("clipboard", fmt.Sprintf("set (%d caratteri)", len([]rune(in.Text))))
		if _, err := runPS(psParams(map[string]any{"t": in.Text}, `Set-Clipboard -Value $p.t; 'ok'`), 30*time.Second); err != nil {
			return nil, nil, err
		}
		return textResult(fmt.Sprintf("Copiati %d caratteri negli appunti (incolla con keyboard keys=ctrl+v).", len([]rune(in.Text)))), nil, nil
	}
	return nil, nil, fmt.Errorf("azione %q non valida", in.Action)
}

// ---------------------------------------------------------------------------

type notifyIn struct {
	Title   string `json:"title,omitempty" jsonschema:"titolo (default: Assistenza remota)"`
	Message string `json:"message" jsonschema:"testo della notifica per l'utente davanti al PC"`
}

const psNotify = `
$ErrorActionPreference = 'Stop'
$t = [Security.SecurityElement]::Escape($p.title)
$m = [Security.SecurityElement]::Escape($p.message)
try {
  [void][Windows.UI.Notifications.ToastNotificationManager, Windows.UI.Notifications, ContentType = WindowsRuntime]
  [void][Windows.Data.Xml.Dom.XmlDocument, Windows.Data.Xml.Dom.XmlDocument, ContentType = WindowsRuntime]
  $xml = New-Object Windows.Data.Xml.Dom.XmlDocument
  $xml.LoadXml("<toast><visual><binding template='ToastGeneric'><text>$t</text><text>$m</text></binding></visual></toast>")
  $app = '{1AC14E77-02E7-4E5D-B744-2EB1AE5198B7}\WindowsPowerShell\v1.0\powershell.exe'
  [Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier($app).Show([Windows.UI.Notifications.ToastNotification]::new($xml))
  'notifica Windows'
} catch {
  & "$env:SystemRoot\System32\msg.exe" * /TIME:120 ($p.title + ': ' + $p.message)
  if ($LASTEXITCODE -ne 0) { throw 'notifica non disponibile su questo sistema' }
  'messaggio di sistema (msg.exe)'
}`

func notifyTool(_ context.Context, _ *mcp.CallToolRequest, in notifyIn) (*mcp.CallToolResult, any, error) {
	if strings.TrimSpace(in.Message) == "" {
		return nil, nil, errors.New("indicare message")
	}
	title := in.Title
	if title == "" {
		title = "Assistenza remota"
	}
	audit("notify", clip(in.Message, 200))
	out, err := runPS(psParams(map[string]any{"title": title, "message": in.Message}, psNotify), 30*time.Second)
	if err != nil {
		return nil, nil, err
	}
	return textResult("Notifica mostrata all'utente (" + strings.TrimSpace(out) + ")."), nil, nil
}
