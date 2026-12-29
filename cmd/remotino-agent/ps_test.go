// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

package main

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

// These tests need PowerShell 7 (pwsh) outside Windows; CI skips them if absent.
func needPwsh(t *testing.T) {
	if _, err := exec.LookPath("pwsh"); err != nil {
		t.Skip("pwsh not installed")
	}
}

// Every embedded script must parse: a syntax error would only show up on the
// serviced PC.
func TestPowerShellScriptsParse(t *testing.T) {
	needPwsh(t)
	scripts := map[string]string{
		"systemInfo": psSystemInfo, "healthReport": psHealthReport,
		"snapshot": psParams(map[string]any{"window": "x"}, psSnapshot),
		"waitText": psParams(map[string]any{"text": "x"}, psWaitText),
		"notify":   psParams(map[string]any{"title": "t", "message": "m"}, psNotify),
	}
	for name, sc := range scripts {
		check := `$e = $null; [void][System.Management.Automation.Language.Parser]::ParseInput($p.s, [ref]$null, [ref]$e); ` +
			`if ($e) { $e | ForEach-Object { "$($_.Extent.StartLineNumber): $($_.Message)" } } else { 'OK' }`
		out, err := runPS(psParams(map[string]any{"s": sc}, check), time.Minute)
		if err != nil || strings.TrimSpace(out) != "OK" {
			t.Errorf("%s: %v %s", name, err, out)
		}
	}
}

// The launcher must run multi-line scripts from stdin with UTF-8, here-string
// parameters, functions, early return and stderr, with a plain command line.
func TestPowerShellLauncher(t *testing.T) {
	needPwsh(t)
	script := psParams(map[string]any{"name": "Città 'quoted' \"double\" '@ $(Get-Date)"}, `
function Greet($n) {
  "ciao $n"
}
Greet $p.name
foreach ($i in 1..3) { if ($i -eq 2) { 'two'; return } }
'never'`)
	out, err := runPS(script, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	want := "ciao Città 'quoted' \"double\" '@ $(Get-Date)\ntwo"
	if got := strings.TrimSpace(strings.ReplaceAll(out, "\r\n", "\n")); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	_, stderr, err := runPSFull(`Write-Error 'boom'; exit 3`, time.Minute)
	if err == nil || !strings.Contains(stderr, "boom") {
		t.Fatalf("errors must surface: %v %q", err, stderr)
	}
	if strings.Contains(psLauncher, "Encoded") || strings.Contains(psLauncher, "Bypass") {
		t.Fatal("the command line must stay plain")
	}
}
