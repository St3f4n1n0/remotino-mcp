// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

package main

// Tools for windows, clipboard and notifications.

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
	Title      string `json:"title,omitempty" jsonschema:"substring of the window title (for focus/minimize/maximize/restore/close/move)"`
	Handle     uint64 `json:"handle,omitempty" jsonschema:"window handle from list (alternative to title, unique)"`
	X          *int   `json:"x,omitempty" jsonschema:"move only: X position in real screen pixels"`
	Y          *int   `json:"y,omitempty" jsonschema:"move only: Y position in real screen pixels"`
	Width      int    `json:"width,omitempty" jsonschema:"move only: width in real pixels"`
	Height     int    `json:"height,omitempty" jsonschema:"move only: height in real pixels"`
	Command    string `json:"command,omitempty" jsonschema:"launch only: program, file, .msc/.cpl or URI (e.g. notepad, devmgmt.msc, ms-settings:storagesense)"`
	Args       string `json:"args,omitempty" jsonschema:"launch only: arguments"`
	Force      bool   `json:"force,omitempty" jsonschema:"acts even if the user is using the PC (only with their consent)"`
	Screenshot bool   `json:"screenshot,omitempty" jsonschema:"returns a screenshot after the action (default false)"`
}

func findWindow(title string, handle uint64) (winInfo, error) {
	wins := listWindows()
	if handle != 0 {
		for _, w := range wins {
			if w.Handle == handle {
				return w, nil
			}
		}
		return winInfo{}, fmt.Errorf("no visible window with handle %d", handle)
	}
	if title == "" {
		return winInfo{}, errors.New("specify title or handle")
	}
	var matches []winInfo
	for _, w := range wins {
		if strings.Contains(strings.ToLower(w.Title), strings.ToLower(title)) {
			matches = append(matches, w)
		}
	}
	switch len(matches) {
	case 0:
		return winInfo{}, fmt.Errorf("no window whose title contains %q (use action=list)", title)
	case 1:
		return matches[0], nil
	}
	for _, w := range matches { // prefers the exact title
		if strings.EqualFold(w.Title, title) {
			return w, nil
		}
	}
	var names []string
	for _, w := range matches {
		names = append(names, fmt.Sprintf("%q (handle %d)", w.Title, w.Handle))
	}
	return winInfo{}, fmt.Errorf("multiple windows match, use handle: %s", strings.Join(names, ", "))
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
			return textResult("No visible windows (screen locked or session without desktop?)."), nil, nil
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%d windows (* = foreground; coordinates in real pixels):\n", len(wins))
		for _, w := range wins {
			mark := " "
			if w.Foreground {
				mark = "*"
			}
			state := ""
			if w.Minimized {
				state = " [minimized]"
			} else if w.Maximized {
				state = " [maximized]"
			}
			fmt.Fprintf(&b, "%s %q — %s (pid %d) — handle %d — %dx%d a (%d,%d)%s\n",
				mark, clip(w.Title, 90), w.Process, w.PID, w.Handle, w.W, w.H, w.X, w.Y, state)
		}
		return textResult(b.String()), nil, nil

	case "launch":
		if strings.TrimSpace(in.Command) == "" {
			return nil, nil, errors.New("specify command")
		}
		if err := checkUserIdle(in.Force); err != nil {
			return nil, nil, err
		}
		audit("window", fmt.Sprintf("launch %q %q", in.Command, in.Args))
		script := psParams(map[string]any{"cmd": in.Command, "args": in.Args}, `
$ErrorActionPreference = 'Stop'
if ($p.args) { Start-Process -FilePath $p.cmd -ArgumentList $p.args } else { Start-Process -FilePath $p.cmd }
'started'`)
		if _, err := runPS(script, 30*time.Second); err != nil {
			return nil, nil, fmt.Errorf("launch failed: %v", err)
		}
		return afterAction(fmt.Sprintf("Launched %s %s.", in.Command, in.Args), shot, 1500), nil, nil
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
		err = fmt.Errorf("invalid action %q", in.Action)
	}
	if err != nil {
		return nil, nil, err
	}
	msg := fmt.Sprintf("Performed %s on %q.", action, w.Title)
	if action == "close" {
		msg += " (close request sent: the app may ask to save)"
	}
	return afterAction(msg, shot, 0), nil, nil
}

// ---------------------------------------------------------------------------

type clipboardIn struct {
	Action string `json:"action" jsonschema:"get | set"`
	Text   string `json:"text,omitempty" jsonschema:"set only: text to copy to the clipboard"`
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
			return textResult("(clipboard empty or without text)"), nil, nil
		}
		return textResult(truncate(out, maxOutputBytes)), nil, nil
	case "set":
		audit("clipboard", fmt.Sprintf("set (%d chars)", len([]rune(in.Text))))
		if _, err := runPS(psParams(map[string]any{"t": in.Text}, `Set-Clipboard -Value $p.t; 'ok'`), 30*time.Second); err != nil {
			return nil, nil, err
		}
		return textResult(fmt.Sprintf("Copied %d chars to clipboard (paste with keyboard keys=ctrl+v).", len([]rune(in.Text)))), nil, nil
	}
	return nil, nil, fmt.Errorf("invalid action %q", in.Action)
}

// ---------------------------------------------------------------------------

type notifyIn struct {
	Title   string `json:"title,omitempty" jsonschema:"title (default: Remote Assistance)"`
	Message string `json:"message" jsonschema:"notification text for the user in front of the PC"`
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
  'Windows notification'
} catch {
  & "$env:SystemRoot\System32\msg.exe" * /TIME:120 ($p.title + ': ' + $p.message)
  if ($LASTEXITCODE -ne 0) { throw 'notification unavailable on this system' }
  'system message (msg.exe)'
}`

func notifyTool(_ context.Context, _ *mcp.CallToolRequest, in notifyIn) (*mcp.CallToolResult, any, error) {
	if strings.TrimSpace(in.Message) == "" {
		return nil, nil, errors.New("specify message")
	}
	title := in.Title
	if title == "" {
		title = "Remote Assistance"
	}
	audit("notify", clip(in.Message, 200))
	out, err := runPS(psParams(map[string]any{"title": title, "message": in.Message}, psNotify), 30*time.Second)
	if err != nil {
		return nil, nil, err
	}
	return textResult("Notification shown to the user (" + strings.TrimSpace(out) + ")."), nil, nil
}
