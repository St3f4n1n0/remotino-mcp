// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"encoding/base64"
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
	maxOutputBytes   = 64 * 1024 // troncamento output shell
	maxReportBytes   = 128 * 1024
	maxFileReadBytes = 512 * 1024
	maxListEntries   = 500
	defaultTimeout   = 60 * time.Second
	maxTimeout       = 600 * time.Second
)

// addTool registra un tool solo se non è escluso con -deny.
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
		Title:   "Remotino Agent — assistenza PC in riparazione",
	}, nil)

	ro := func(title string) *mcp.ToolAnnotations { return &mcp.ToolAnnotations{Title: title, ReadOnlyHint: true} }
	rw := func(title string) *mcp.ToolAnnotations {
		return &mcp.ToolAnnotations{Title: title, DestructiveHint: ptr(true)}
	}

	addTool(s, deny, &mcp.Tool{Name: "system_info", Annotations: ro("System info"),
		Description: "Informazioni di sistema: OS, uptime, CPU, RAM, produttore/modello. Sola lettura."}, systemInfo)
	addTool(s, deny, &mcp.Tool{Name: "health_report", Annotations: ro("Health report"),
		Description: "Report di salute hardware: dischi, contatori SMART/reliability, volumi ed errori recenti nel System event log (disco/NSTOR/storacc). Sola lettura, leggero sul disco."}, healthReport)
	addTool(s, deny, &mcp.Tool{Name: "shell_exec", Annotations: &mcp.ToolAnnotations{Title: "Shell", DestructiveHint: ptr(true), OpenWorldHint: ptr(true)},
		Description: "Esegue un comando PowerShell sul PC assistito e restituisce stdout/stderr con exit code. Ogni comando viene registrato nell'audit log. Usare con cautela per comandi distruttivi."}, shellExec)
	addTool(s, deny, &mcp.Tool{Name: "read_file", Annotations: ro("Read file"),
		Description: "Legge un file di testo (con rilevamento BOM UTF-8/UTF-16) e ne restituisce il contenuto, troncato a una dimensione massima. Sola lettura."}, readFile)
	addTool(s, deny, &mcp.Tool{Name: "list_dir", Annotations: ro("List directory"),
		Description: "Elenca il contenuto di una directory (nome, dimensione, data modifica). Sola lettura."}, listDir)
	addTool(s, deny, &mcp.Tool{Name: "write_file", Annotations: rw("Write file"),
		Description: "Scrive (o sovrascrive) un file di testo sul PC assistito. Utile per creare script di riparazione o fix. Registrato nell'audit log."}, writeFile)

	if canElevate {
		addTool(s, deny, &mcp.Tool{Name: "request_elevation", Annotations: rw("Request elevation"),
			Description: "remotino-agent gira senza privilegi di amministratore: chiede all'utente (finestra UAC sul PC) di concederli. Se accetta, remotino-agent si riavvia elevato con lo stesso token e la stessa porta e il collegamento riprende da solo. Serve per SMART, comandi amministrativi, firewall e finestre elevate. Avvisare prima l'operatore: la finestra UAC va confermata da chi è davanti al PC."}, newElevateTool(port))
	}

	if screen {
		addTool(s, deny, &mcp.Tool{Name: "screenshot", Annotations: ro("Screenshot"),
			Description: "Cattura lo schermo del PC assistito e restituisce un'immagine (ridimensionata a max_width). Le coordinate dei tool mouse si riferiscono all'ultimo screenshot."}, screenshotTool)
		addTool(s, deny, &mcp.Tool{Name: "snapshot", Annotations: ro("UI snapshot"),
			Description: "Elenca gli elementi dell'interfaccia (pulsanti, campi, voci di menu, schede...) della finestra in primo piano tramite UI Automation, ciascuno con un ID numerico da usare con il tool element. Con screenshot=true aggiunge un'immagine con i riquadri numerati. Più affidabile delle coordinate e utilizzabile anche senza visione."}, snapshotTool)
		addTool(s, deny, &mcp.Tool{Name: "element", Annotations: rw("UI element"),
			Description: "Agisce su un elemento dell'ultimo snapshot tramite il suo ID: click, double_click, right_click, hover, type (scrive testo nel campo, con clear ed enter opzionali)."}, serialized(elementTool))
		addTool(s, deny, &mcp.Tool{Name: "wait_for", Annotations: ro("Wait for"),
			Description: "Attende che una finestra (titolo) o un testo dell'interfaccia compaia, oppure sparisca (gone=true), fino a timeout_seconds. Utile durante installazioni, riavvii di servizi e caricamenti."}, waitForTool)
		addTool(s, deny, &mcp.Tool{Name: "window", Annotations: rw("Window"),
			Description: "Gestione finestre: list, focus, minimize, maximize, restore, close, move (posizione/dimensione), launch (avvia programmi, .msc, .cpl, URI ms-settings:)."}, serialized(windowTool))
		addTool(s, deny, &mcp.Tool{Name: "mouse", Annotations: rw("Mouse"),
			Description: "Mouse sul PC assistito: move, left_click, right_click, middle_click, double_click, drag, scroll. Coordinate nello spazio dell'ultimo screenshot. Restituisce uno screenshot dopo l'azione."}, serialized(mouseTool))
		addTool(s, deny, &mcp.Tool{Name: "keyboard", Annotations: rw("Keyboard"),
			Description: "Tastiera sul PC assistito: digita testo (text) e/o preme combinazioni di tasti (keys, es. ctrl+c, alt+tab, win+r, enter). Restituisce uno screenshot dopo l'azione."}, serialized(keyboardTool))
		addTool(s, deny, &mcp.Tool{Name: "clipboard", Annotations: rw("Clipboard"),
			Description: "Appunti del PC assistito: get (legge il testo) o set (copia un testo, da incollare poi con ctrl+v)."}, clipboardTool)
		addTool(s, deny, &mcp.Tool{Name: "notify", Annotations: rw("Notify"),
			Description: "Mostra una notifica all'utente davanti al PC (es. 'Non spegnere, sto aggiornando i driver')."}, notifyTool)
	}

	return s
}

// ---------------------------------------------------------------------------
// Tool: system_info
// ---------------------------------------------------------------------------

type systemInfoIn struct{}

func systemInfo(_ context.Context, _ *mcp.CallToolRequest, _ systemInfoIn) (*mcp.CallToolResult, any, error) {
	script := `
$ErrorActionPreference = 'Continue'
$os = Get-CimInstance Win32_OperatingSystem
$cs = Get-CimInstance Win32_ComputerSystem
$up = (Get-Date) - $os.LastBootUpTime
"Host: $env:COMPUTERNAME"
"Produttore/Modello: $($cs.Manufacturer) $($cs.Model)"
"OS: $($os.Caption) — $($os.OSArchitecture), build $($os.BuildNumber)"
"Boot: $($os.LastBootUpTime)"
"Uptime: {0:dd} giorni {0:hh}:{0:mm}:{0:ss}" -f $up
foreach ($c in (Get-CimInstance Win32_Processor)) {
  "CPU: $($c.Name.Trim()) — carico attuale $($c.LoadPercentage)%"
}
"RAM: totale $([math]::Round($os.TotalVisibleMemorySize/1MB,1)) GB — libera $([math]::Round($os.FreePhysicalMemory/1MB,1)) GB"
"Sessione utente: $env:USERNAME da $env:COMPUTERNAME"
"PowerShell: $($PSVersionTable.PSVersion)"
`
	out, err := runPS(script, 60*time.Second)
	if err != nil {
		return nil, nil, err
	}
	priv := "remotino-agent: utente standard (SMART, firewall e finestre elevate non disponibili; usare request_elevation se servono)"
	if isAdmin() {
		priv = "remotino-agent: amministratore"
	}
	return textResult(out + priv + "\n"), nil, nil
}

// ---------------------------------------------------------------------------
// Tool: health_report
// ---------------------------------------------------------------------------

type healthReportIn struct{}

func healthReport(_ context.Context, _ *mcp.CallToolRequest, _ healthReportIn) (*mcp.CallToolResult, any, error) {
	script := `
$ErrorActionPreference = 'Continue'

function Section($name) { "" ; "=== $name ===" }

Section 'DISCHI (Get-Disk)'
try {
  Get-Disk | Select-Object Number, FriendlyName, PartitionStyle, HealthStatus, OperationalStatus, BusType, @{n='SizeGB';e={[math]::Round($_.Size/1GB,1)}} | Format-Table -AutoSize | Out-String -Width 220
} catch { "errore: $_" }

Section 'DISCHI FISICI + SMART (reliability counter)'
try {
  Get-PhysicalDisk | ForEach-Object {
    $d = $_
    "--- Disk $($d.DeviceId): $($d.FriendlyName) [$($d.MediaType)] — Health=$($d.HealthStatus), Operational=$($d.OperationalStatus)"
    try {
      $r = $d | Get-StorageReliabilityCounter -ErrorAction Stop
      "  Temperatura: $($r.Temperature) C | Usura (Wear): $($r.Wear) | Ore accensione: $($r.PowerOnHours) | Cicli start/stop: $($r.StartStopCycleCount)"
      "  Errori lettura  total/corrected/uncorrected: $($r.ReadErrorsTotal)/$($r.ReadErrorsCorrected)/$($r.ReadErrorsUncorrected)"
      "  Errori scrittura total/corrected/uncorrected: $($r.WriteErrorsTotal)/$($r.WriteErrorsCorrected)/$($r.WriteErrorsUncorrected)"
    } catch { "  (reliability counter non disponibile: $($_.Exception.Message))" }
  }
} catch { "errore: $_" }

Section 'VOLUMI'
try {
  Get-Volume | Where-Object { $_.DriveLetter } | Select-Object DriveLetter, FileSystemLabel, FileSystem, HealthStatus, @{n='SizeGB';e={[math]::Round($_.Size/1GB,1)}}, @{n='FreeGB';e={[math]::Round($_.SizeRemaining/1GB,1)}} | Format-Table -AutoSize | Out-String -Width 220
} catch { "errore: $_" }

Section 'ERRORI/WARNING SYSTEM LOG (7 giorni, provider disco/NSTOR/controller, righe deduplicate)'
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
  } else { "nessun evento pertinente negli ultimi 7 giorni" }
} catch { "nessun evento o errore nella query: $_" }
`
	out, err := runPS(script, 180*time.Second)
	if err != nil {
		return nil, nil, err
	}
	if !isAdmin() {
		out = "NOTA: remotino-agent non è amministratore, quindi SMART/reliability counter possono mancare: usare request_elevation se servono.\n" + out
	}
	return textResult(truncate(out, maxReportBytes)), nil, nil
}

// ---------------------------------------------------------------------------
// Tool: shell_exec
// ---------------------------------------------------------------------------

type shellExecIn struct {
	Command        string `json:"command" jsonschema:"comando PowerShell da eseguire sul PC assistito"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"timeout massimo in secondi (default 60, max 600)"`
}

func shellExec(ctx context.Context, _ *mcp.CallToolRequest, in shellExecIn) (*mcp.CallToolResult, any, error) {
	if strings.TrimSpace(in.Command) == "" {
		return nil, nil, fmt.Errorf("command è obbligatorio")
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
		fmt.Fprintf(&b, "ERRORE: %v\n", err)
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
		b.WriteString("(nessun output)\n")
	}
	return textResult(b.String()), nil, nil
}

// ---------------------------------------------------------------------------
// Tool: read_file
// ---------------------------------------------------------------------------

type readFileIn struct {
	Path     string `json:"path" jsonschema:"percorso assoluto del file da leggere"`
	MaxBytes int    `json:"max_bytes,omitempty" jsonschema:"numero massimo di byte da leggere (default 512 KB, max 8 MB)"`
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

	// Una singola f.Read può restituire meno byte di quelli disponibili:
	// leggiamo fino a maxBytes+1 per sapere se il file va troncato.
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
		return textResult(fmt.Sprintf("Il file %s sembra binario (contiene byte NUL). Contenuto non mostrato.\nDimensione(letta): %d byte", abs, n)), nil, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "File: %s (%d byte letti", abs, n)
	if truncated {
		b.WriteString(", TRONCATO")
	}
	b.WriteString(")\n\n")
	b.WriteString(text)
	return textResult(b.String()), nil, nil
}

// decodeText gestisce BOM UTF-8/UTF-16 e converte in stringa UTF-8.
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
	Path       string `json:"path" jsonschema:"percorso assoluto della directory"`
	MaxEntries int    `json:"max_entries,omitempty" jsonschema:"numero massimo di voci (default 500, max 5000)"`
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
	fmt.Fprintf(&b, "Directory: %s (%d voci, mostrate max %d)\n\n", abs, len(entries), maxEntries)
	shown := 0
	for _, e := range entries {
		if shown >= maxEntries {
			fmt.Fprintf(&b, "... e altre %d voci\n", len(entries)-shown)
			break
		}
		info, err := e.Info()
		if err != nil {
			fmt.Fprintf(&b, "%s (info non disponibile)\n", e.Name())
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
	Path    string `json:"path" jsonschema:"percorso assoluto del file da scrivere"`
	Content string `json:"content" jsonschema:"contenuto testuale del file"`
}

func writeFile(_ context.Context, _ *mcp.CallToolRequest, in writeFileIn) (*mcp.CallToolResult, any, error) {
	abs, err := filepath.Abs(in.Path)
	if err != nil {
		return nil, nil, err
	}
	audit("write_file", fmt.Sprintf("%s (%d byte)", abs, len(in.Content)))
	if err := os.WriteFile(abs, []byte(in.Content), 0o644); err != nil {
		return nil, nil, err
	}
	return textResult(fmt.Sprintf("Scritti %d byte in %s", len(in.Content), abs)), nil, nil
}

// ---------------------------------------------------------------------------
// Helper: esecuzione PowerShell
// ---------------------------------------------------------------------------

// runPS esegue uno script PowerShell e restituisce stdout (troncato).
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

// runPSFull esegue uno script e restituisce stdout e stderr separatamente.
func runPSFull(script string, timeout time.Duration) (string, string, error) {
	// Forziamo UTF-8 in output ed eliminiamo il rumore dei progress stream.
	wrapped := "$ProgressPreference='SilentlyContinue'; [Console]::OutputEncoding=[System.Text.Encoding]::UTF8; " + script
	enc := base64.StdEncoding.EncodeToString(utf16Bytes(wrapped))

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := shellCommand(ctx,
		"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
		"-EncodedCommand", enc,
	)
	// Nessuna finestra (console) che lampeggia.
	hideWindow(cmd)
	// Se un processo figlio tiene aperti i pipe dopo il timeout, non restiamo appesi.
	cmd.WaitDelay = 5 * time.Second

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return stdout.String(), stderr.String(), fmt.Errorf("timeout dopo %s (processo terminato)", timeout)
	}
	return stdout.String(), stderr.String(), err
}

func utf16Bytes(s string) []byte {
	u := utf16.Encode([]rune(s))
	b := make([]byte, len(u)*2)
	for i, v := range u {
		b[2*i] = byte(v)
		b[2*i+1] = byte(v >> 8)
	}
	return b
}

// truncate taglia s a max byte senza spezzare un carattere UTF-8.
func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + fmt.Sprintf("\n... [troncato: %d byte omessi]", len(s)-cut)
}

func textResult(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func ptr[T any](v T) *T { return &v }

// audit registra ogni azione sul PC assistito in un file di log in TEMP.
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
