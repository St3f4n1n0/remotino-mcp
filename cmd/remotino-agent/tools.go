// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	mcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxOutputBytes   = 64 * 1024 // shell output truncation
	maxReportBytes   = 128 * 1024
	maxFileReadBytes = 512 * 1024
	maxListEntries   = 500
	defaultTimeout   = 60 * time.Second
	maxTimeout       = 600 * time.Second
)

// addTool registers a tool only if it is not excluded with -deny.
func addTool[In any](s *mcp.Server, deny map[string]bool, t *mcp.Tool, h mcp.ToolHandlerFor[In, any]) {
	if deny[t.Name] {
		return
	}
	mcp.AddTool(s, t, h)
}

func newServer(screen bool, deny map[string]bool, canElevate bool, port int) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{
		Name:    "remotino-agent",
		Version: version,
		Title:   "Remotino Agent — PC repair assistance",
	}, nil)

	ro := func(title string) *mcp.ToolAnnotations { return &mcp.ToolAnnotations{Title: title, ReadOnlyHint: true} }
	rw := func(title string) *mcp.ToolAnnotations {
		return &mcp.ToolAnnotations{Title: title, DestructiveHint: ptr(true)}
	}

	addTool(s, deny, &mcp.Tool{Name: "system_info", Annotations: ro("System info"),
		Description: "System info: OS, uptime, CPU, RAM, manufacturer/model. Read-only."}, systemInfo)
	addTool(s, deny, &mcp.Tool{Name: "health_report", Annotations: ro("Health report"),
		Description: "Hardware health report: disks, SMART/reliability counters, volumes and recent errors in the System event log (disk/NSTOR/storacc). Read-only, light on disk."}, healthReport)
	addTool(s, deny, &mcp.Tool{Name: "shell_exec", Annotations: &mcp.ToolAnnotations{Title: "Shell", DestructiveHint: ptr(true), OpenWorldHint: ptr(true)},
		Description: "Runs a PowerShell command on the assisted PC and returns stdout/stderr with exit code. Every command is logged in the audit log. Use with care for destructive commands."}, shellExec)
	addTool(s, deny, &mcp.Tool{Name: "read_file", Annotations: ro("Read file"),
		Description: "Reads a text file (with UTF-8/UTF-16 BOM detection) and returns its content, truncated to a maximum size. Read-only."}, readFile)
	addTool(s, deny, &mcp.Tool{Name: "list_dir", Annotations: ro("List directory"),
		Description: "Lists directory contents (name, size, modification date). Read-only."}, listDir)
	addTool(s, deny, &mcp.Tool{Name: "write_file", Annotations: rw("Write file"),
		Description: "Writes (or overwrites) a text file on the assisted PC. Useful for creating repair or fix scripts. Logged in the audit log."}, writeFile)

	if canElevate {
		addTool(s, deny, &mcp.Tool{Name: "request_elevation", Annotations: rw("Request elevation"),
			Description: "remotino-agent runs without administrator privileges: it asks the user (UAC prompt on the PC) to grant them. If accepted, remotino-agent restarts elevated with the same token and same port and the connection resumes on its own. Needed for SMART, admin commands, firewall and elevated windows. Warn the operator first: the UAC prompt must be confirmed by whoever is in front of the PC."}, newElevateTool(port))
	}

	if screen {
		addTool(s, deny, &mcp.Tool{Name: "screenshot", Annotations: ro("Screenshot"),
			Description: "Captures the assisted PC's screen and returns an image (resized to max_width). Mouse tool coordinates refer to the last screenshot."}, screenshotTool)
		addTool(s, deny, &mcp.Tool{Name: "snapshot", Annotations: ro("UI snapshot"),
			Description: "Lists the UI elements (buttons, fields, menu items, tabs...) of the foreground window via UI Automation, each with a numeric ID to use with the element tool. With screenshot=true it adds an image with numbered boxes. More reliable than coordinates and usable even without vision."}, snapshotTool)
		addTool(s, deny, &mcp.Tool{Name: "element", Annotations: rw("UI element"),
			Description: "Acts on an element from the last snapshot by its ID: click, double_click, right_click, hover, type (writes text into the field, with optional clear and enter)."}, serialized(elementTool))
		addTool(s, deny, &mcp.Tool{Name: "wait_for", Annotations: ro("Wait for"),
			Description: "Waits for a window (title) or UI text to appear, or to disappear (gone=true), up to timeout_seconds. Useful during installations, service restarts and loading."}, waitForTool)
		addTool(s, deny, &mcp.Tool{Name: "window", Annotations: rw("Window"),
			Description: "Window management: list, focus, minimize, maximize, restore, close, move (position/size), launch (start programs, .msc, .cpl, ms-settings: URIs)."}, serialized(windowTool))
		addTool(s, deny, &mcp.Tool{Name: "mouse", Annotations: rw("Mouse"),
			Description: "Mouse on the assisted PC: move, left_click, right_click, middle_click, double_click, drag, scroll. Coordinates in the last screenshot space. Returns a screenshot after the action."}, serialized(mouseTool))
		addTool(s, deny, &mcp.Tool{Name: "keyboard", Annotations: rw("Keyboard"),
			Description: "Keyboard on the assisted PC: types text (text) and/or presses key combos (keys, e.g. ctrl+c, alt+tab, win+r, enter). Returns a screenshot after the action."}, serialized(keyboardTool))
		addTool(s, deny, &mcp.Tool{Name: "clipboard", Annotations: rw("Clipboard"),
			Description: "Clipboard of the assisted PC: get (read the text) or set (copy a text, to be pasted later with ctrl+v)."}, clipboardTool)
		addTool(s, deny, &mcp.Tool{Name: "notify", Annotations: rw("Notify"),
			Description: "Shows a notification to the user in front of the PC (e.g. 'Do not turn off, I am updating the drivers')."}, notifyTool)
	}

	return s
}

// ---------------------------------------------------------------------------
// Tool: system_info
// ---------------------------------------------------------------------------

type systemInfoIn struct{}

const psSystemInfo = `
$ErrorActionPreference = 'Continue'
$os = Get-CimInstance Win32_OperatingSystem
$cs = Get-CimInstance Win32_ComputerSystem
$up = (Get-Date) - $os.LastBootUpTime
"Host: $env:COMPUTERNAME"
"Manufacturer/Model: $($cs.Manufacturer) $($cs.Model)"
"OS: $($os.Caption) — $($os.OSArchitecture), build $($os.BuildNumber)"
"Boot: $($os.LastBootUpTime)"
"Uptime: {0:dd} days {0:hh}:{0:mm}:{0:ss}" -f $up
foreach ($c in (Get-CimInstance Win32_Processor)) {
  "CPU: $($c.Name.Trim()) — current load $($c.LoadPercentage)%"
}
"RAM: total $([math]::Round($os.TotalVisibleMemorySize/1MB,1)) GB — free $([math]::Round($os.FreePhysicalMemory/1MB,1)) GB"
"User session: $env:USERNAME from $env:COMPUTERNAME"
"PowerShell: $($PSVersionTable.PSVersion)"
`

func systemInfo(_ context.Context, _ *mcp.CallToolRequest, _ systemInfoIn) (*mcp.CallToolResult, any, error) {
	script := psSystemInfo
	out, err := runPS(script, 60*time.Second)
	if err != nil {
		return nil, nil, err
	}
	priv := "remotino-agent: standard user (SMART, firewall and elevated windows not available; use request_elevation if needed)"
	if isAdmin() {
		priv = "remotino-agent: administrator"
	}
	return textResult(out + priv + "\n"), nil, nil
}

// ---------------------------------------------------------------------------
// Tool: health_report
// ---------------------------------------------------------------------------

type healthReportIn struct{}

const psHealthReport = `
$ErrorActionPreference = 'Continue'

function Section($name) { "" ; "=== $name ===" }

Section 'DISKS (Get-Disk)'
try {
  Get-Disk | Select-Object Number, FriendlyName, PartitionStyle, HealthStatus, OperationalStatus, BusType, @{n='SizeGB';e={[math]::Round($_.Size/1GB,1)}} | Format-Table -AutoSize | Out-String -Width 220
} catch { "error: $_" }

Section 'PHYSICAL DISKS + SMART (reliability counter)'
try {
  Get-PhysicalDisk | ForEach-Object {
    $d = $_
    "--- Disk $($d.DeviceId): $($d.FriendlyName) [$($d.MediaType)] — Health=$($d.HealthStatus), Operational=$($d.OperationalStatus)"
    try {
      $r = $d | Get-StorageReliabilityCounter -ErrorAction Stop
      "  Temperature: $($r.Temperature) C | Wear: $($r.Wear) | Power-on hours: $($r.PowerOnHours) | Start/stop cycles: $($r.StartStopCycleCount)"
      "  Read errors  total/corrected/uncorrected: $($r.ReadErrorsTotal)/$($r.ReadErrorsCorrected)/$($r.ReadErrorsUncorrected)"
      "  Write errors total/corrected/uncorrected: $($r.WriteErrorsTotal)/$($r.WriteErrorsCorrected)/$($r.WriteErrorsUncorrected)"
    } catch { "  (reliability counter unavailable: $($_.Exception.Message))" }
  }
} catch { "error: $_" }

Section 'VOLUMES'
try {
  Get-Volume | Where-Object { $_.DriveLetter } | Select-Object DriveLetter, FileSystemLabel, FileSystem, HealthStatus, @{n='SizeGB';e={[math]::Round($_.Size/1GB,1)}}, @{n='FreeGB';e={[math]::Round($_.SizeRemaining/1GB,1)}} | Format-Table -AutoSize | Out-String -Width 220
} catch { "error: $_" }

Section 'SYSTEM LOG ERRORS/WARNINGS (7 days, disk/NSTOR/controller providers, deduplicated rows)'
try {
  $evts = Get-WinEvent -FilterHashtable @{LogName='System'; Level=1,2,3; StartTime=(Get-Date).AddDays(-7)} -ErrorAction Stop |
    Where-Object { $_.ProviderName -match 'disk|ntfs|storahci|iaStor|stornvme|volmgr|partmgr|uas|storport' }
  if ($evts) {
    $righe = foreach ($e in $evts) {
      $m = $e.Message -replace '\s+', ' '
      if ($m.Length -gt 180) { $m = $m.Substring(0, 180) }
      "[$($e.TimeCreated)] $($e.ProviderName) (id $($e.Id), $($e.LevelDisplayName)): $m"
    }
    $righe | Select-Object -Unique -First 20
  } else { "no relevant events in the last 7 days" }
} catch { "no events or query error: $_" }
`

func healthReport(_ context.Context, _ *mcp.CallToolRequest, _ healthReportIn) (*mcp.CallToolResult, any, error) {
	script := psHealthReport
	out, err := runPS(script, 180*time.Second)
	if err != nil {
		return nil, nil, err
	}
	if !isAdmin() {
		out = "NOTE: remotino-agent is not running as administrator, so SMART/reliability counters may be missing: use request_elevation if needed.\n" + out
	}
	return textResult(truncate(out, maxReportBytes)), nil, nil
}

// ---------------------------------------------------------------------------
// Tool: shell_exec
// ---------------------------------------------------------------------------

type shellExecIn struct {
	Command        string `json:"command" jsonschema:"PowerShell command to run on the assisted PC"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"maximum timeout in seconds (default 60, max 600)"`
}

func shellExec(ctx context.Context, _ *mcp.CallToolRequest, in shellExecIn) (*mcp.CallToolResult, any, error) {
	if strings.TrimSpace(in.Command) == "" {
		return nil, nil, fmt.Errorf("command is required")
	}
	timeout := defaultTimeout
	if in.TimeoutSeconds > 0 {
		timeout = time.Duration(in.TimeoutSeconds) * time.Second
		if timeout > maxTimeout {
			timeout = maxTimeout
		}
	}

	audit("shell_exec", in.Command)
	stdout, stderr, err := runPSFull(in.Command, timeout)

	var b strings.Builder
	if err != nil {
		fmt.Fprintf(&b, "ERROR: %v\n", err)
	}
	if stdout != "" {
		b.WriteString("--- stdout ---\n")
		b.WriteString(truncate(stdout, maxOutputBytes))
		b.WriteString("\n")
	}
	if stderr != "" {
		b.WriteString("--- stderr ---\n")
		b.WriteString(truncate(stderr, maxOutputBytes))
		b.WriteString("\n")
	}
	if stdout == "" && stderr == "" && err == nil {
		b.WriteString("(no output)\n")
	}
	return textResult(b.String()), nil, nil
}

// ---------------------------------------------------------------------------
// Tool: read_file
// ---------------------------------------------------------------------------

type readFileIn struct {
	Path     string `json:"path" jsonschema:"absolute path of the file to read"`
	MaxBytes int    `json:"max_bytes,omitempty" jsonschema:"maximum number of bytes to read (default 512 KB, max 8 MB)"`
}

func readFile(_ context.Context, _ *mcp.CallToolRequest, in readFileIn) (*mcp.CallToolResult, any, error) {
	maxBytes := int64(maxFileReadBytes)
	if in.MaxBytes > 0 {
		maxBytes = min(int64(in.MaxBytes), 8<<20)
	}
	abs, err := filepath.Abs(in.Path)
	if err != nil {
		return nil, nil, err
	}
	f, err := os.Open(abs)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()

	// A single f.Read may return fewer bytes than available:
	// read up to maxBytes+1 to know whether the file gets truncated.
	buf := make([]byte, maxBytes+1)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, nil, err
	}
	truncated := false
	if int64(n) > maxBytes {
		truncated = true
		n = int(maxBytes)
	}
	buf = buf[:n]

	text := decodeText(buf)
	if strings.ContainsRune(text, 0) {
		return textResult(fmt.Sprintf("File %s looks binary (contains NUL bytes). Content not shown.\nSize(read): %d bytes", abs, n)), nil, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "File: %s (%d bytes read", abs, n)
	if truncated {
		b.WriteString(", TRUNCATED")
	}
	b.WriteString(")\n\n")
	b.WriteString(text)
	return textResult(b.String()), nil, nil
}

// decodeText handles UTF-8/UTF-16 BOM and converts to a UTF-8 string.
func decodeText(b []byte) string {
	if len(b) >= 2 {
		switch {
		case b[0] == 0xFF && b[1] == 0xFE: // UTF-16 LE
			return string(utf16.Decode(toUTF16(b[2:])))
		case b[0] == 0xFE && b[1] == 0xFF: // UTF-16 BE
			s := toUTF16(b[2:])
			for i := 0; i < len(s); i++ {
				s[i] = s[i]<<8 | s[i]>>8
			}
			return string(utf16.Decode(s))
		}
	}
	return string(bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})) // UTF-8 (o ASCII)
}

func toUTF16(b []byte) []uint16 {
	out := make([]uint16, len(b)/2)
	for i := range out {
		out[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8
	}
	return out
}

// ---------------------------------------------------------------------------
// Tool: list_dir
// ---------------------------------------------------------------------------

type listDirIn struct {
	Path       string `json:"path" jsonschema:"absolute path of the directory"`
	MaxEntries int    `json:"max_entries,omitempty" jsonschema:"maximum number of entries (default 500, max 5000)"`
}

func listDir(_ context.Context, _ *mcp.CallToolRequest, in listDirIn) (*mcp.CallToolResult, any, error) {
	maxEntries := maxListEntries
	if in.MaxEntries > 0 {
		maxEntries = min(in.MaxEntries, 5000)
	}
	abs, err := filepath.Abs(in.Path)
	if err != nil {
		return nil, nil, err
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return nil, nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })

	var b strings.Builder
	fmt.Fprintf(&b, "Directory: %s (%d entries, showing max %d)\n\n", abs, len(entries), maxEntries)
	shown := 0
	for _, e := range entries {
		if shown >= maxEntries {
			fmt.Fprintf(&b, "... and %d more entries\n", len(entries)-shown)
			break
		}
		info, err := e.Info()
		if err != nil {
			fmt.Fprintf(&b, "%s (info unavailable)\n", e.Name())
			shown++
			continue
		}
		kind := "FILE"
		if e.IsDir() {
			kind = "DIR "
		}
		fmt.Fprintf(&b, "%s  %12d  %s  %s\n", kind, info.Size(), info.ModTime().Format("2006-01-02 15:04"), e.Name())
		shown++
	}
	return textResult(b.String()), nil, nil
}

// ---------------------------------------------------------------------------
// Tool: write_file
// ---------------------------------------------------------------------------

type writeFileIn struct {
	Path    string `json:"path" jsonschema:"absolute path of the file to write"`
	Content string `json:"content" jsonschema:"textual content of the file"`
}

func writeFile(_ context.Context, _ *mcp.CallToolRequest, in writeFileIn) (*mcp.CallToolResult, any, error) {
	abs, err := filepath.Abs(in.Path)
	if err != nil {
		return nil, nil, err
	}
	audit("write_file", fmt.Sprintf("%s (%d bytes)", abs, len(in.Content)))
	if err := os.WriteFile(abs, []byte(in.Content), 0o644); err != nil {
		return nil, nil, err
	}
	return textResult(fmt.Sprintf("Wrote %d bytes to %s", len(in.Content), abs)), nil, nil
}

// ---------------------------------------------------------------------------
// Helper: PowerShell execution
// ---------------------------------------------------------------------------

// runPS runs a PowerShell script and returns stdout (truncated).
func runPS(script string, timeout time.Duration) (string, error) {
	stdout, stderr, err := runPSFull(script, timeout)
	if err != nil {
		if stderr != "" {
			return "", fmt.Errorf("%w\nstderr: %s", err, truncate(stderr, 4096))
		}
		return "", err
	}
	return stdout, nil
}

// runPSFull runs a script and returns stdout and stderr separately.
func runPSFull(script string, timeout time.Duration) (string, string, error) {
	stdout, stderr, err := runPSOnce(script, timeout, "")
	// Windows' default policy (Restricted) may refuse to load a module that a
	// command needs: retry once with the more permissive policy for this process only.
	if err != nil && strings.Contains(stderr, "PSSecurityException") {
		return runPSOnce(script, timeout, "RemoteSigned")
	}
	return stdout, stderr, err
}

// psLauncher is the fixed, readable command line of every PowerShell call: the
// script itself travels on standard input (UTF-8), never as an encoded
// argument. Encoded commands with a bypassed execution policy in a hidden
// window are a classic malware pattern that behaviour-based antivirus engines
// (e.g. Kaspersky PDM) flag.
const psLauncher = `$r = New-Object System.IO.StreamReader([Console]::OpenStandardInput(), (New-Object System.Text.UTF8Encoding $false)); ` +
	`& ([scriptblock]::Create($r.ReadToEnd()))`

func runPSOnce(script string, timeout time.Duration, policy string) (string, string, error) {
	// Force UTF-8 in output and remove progress stream noise.
	full := "$ProgressPreference='SilentlyContinue'\n[Console]::OutputEncoding=[System.Text.Encoding]::UTF8\n" + script

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	args := []string{"-NoProfile", "-NonInteractive"}
	if policy != "" {
		args = append(args, "-ExecutionPolicy", policy)
	}
	args = append(args, "-Command", psLauncher)
	cmd := shellCommand(ctx, args...)
	// No flashing console window.
	hideWindow(cmd)
	// If a child process keeps the pipes open after the timeout, don't hang.
	cmd.WaitDelay = 5 * time.Second

	var stdout, stderr bytes.Buffer
	cmd.Stdin = strings.NewReader(full)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return stdout.String(), stderr.String(), fmt.Errorf("timeout after %s (process killed)", timeout)
	}
	return stdout.String(), stderr.String(), err
}

// truncate cuts s to max bytes without breaking a UTF-8 character.
func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + fmt.Sprintf("\n... [truncated: %d bytes omitted]", len(s)-cut)
}

func textResult(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func ptr[T any](v T) *T { return &v }

// audit logs every action on the assisted PC to a log file in TEMP.
func audit(tool, detail string) {
	f, err := os.OpenFile(auditPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	line := strings.ReplaceAll(detail, "\n", " ")
	if len(line) > 2000 {
		line = line[:2000] + "..."
	}
	fmt.Fprintf(f, "%s | %-12s | %s\n", time.Now().Format(time.RFC3339), tool, line)
}
