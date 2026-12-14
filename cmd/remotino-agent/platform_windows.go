// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const createNoWindow = 0x08000000

func shellCommand(ctx context.Context, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, "powershell.exe", args...)
}

func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
}

func isAdmin() bool {
	return windows.GetCurrentProcessToken().IsElevated()
}

func netsh(args ...string) error {
	cmd := exec.Command("netsh", append([]string{"advfirewall", "firewall"}, args...)...)
	hideWindow(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, out)
	}
	return nil
}

// openFirewall crea regole temporanee (rete privata/dominio) e le registra per
// la rimozione all'uscita. Senza privilegi non fa nulla: Windows mostrerà il
// suo avviso al primo ascolto.
func openFirewall(port int, discovery, admin bool) string {
	if !admin {
		return "non modificato (serve amministratore; consentire l'avviso di Windows se compare)"
	}
	tcpRule := fmt.Sprintf("remotino-agent-tcp-%d", port)
	if err := netsh("add", "rule", "name="+tcpRule, "dir=in", "action=allow",
		"protocol=TCP", fmt.Sprintf("localport=%d", port), "profile=private,domain"); err != nil {
		return fmt.Sprintf("errore apertura TCP %d: %v", port, err)
	}
	onExit(func() { _ = netsh("delete", "rule", "name="+tcpRule) })
	status := fmt.Sprintf("aperta TCP %d", port)

	if discovery {
		udpRule := fmt.Sprintf("remotino-agent-udp-%d", discoveryPort)
		if err := netsh("add", "rule", "name="+udpRule, "dir=in", "action=allow",
			"protocol=UDP", fmt.Sprintf("localport=%d", discoveryPort), "profile=private,domain"); err == nil {
			onExit(func() { _ = netsh("delete", "rule", "name="+udpRule) })
			status += fmt.Sprintf(" + UDP %d", discoveryPort)
		}
	}
	return status + " (reti private/dominio), regole rimosse all'uscita"
}

var errElevationDeclined = errors.New("privilegi di amministratore rifiutati dall'utente")

// relaunchElevated riavvia remotino-agent come amministratore (finestra UAC sul PC
// assistito). Ritorna quando l'utente ha risposto.
func relaunchElevated(args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// Le unità di rete mappate (Z:) non esistono per il processo elevato:
	// si usa il percorso UNC equivalente (\\server\share\...).
	exe = toUNC(exe)
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = syscall.EscapeArg(a)
	}
	verb, _ := windows.UTF16PtrFromString("runas")
	file, _ := windows.UTF16PtrFromString(exe)
	params, _ := windows.UTF16PtrFromString(strings.Join(quoted, " "))
	dir, _ := windows.UTF16PtrFromString(filepath.Dir(exe))
	err = windows.ShellExecute(0, verb, file, params, dir, windows.SW_SHOWNORMAL)
	if errors.Is(err, windows.ERROR_CANCELLED) {
		return errElevationDeclined
	}
	return err
}

var (
	mpr                       = windows.NewLazySystemDLL("mpr.dll")
	procWNetGetUniversalNameW = mpr.NewProc("WNetGetUniversalNameW")
)

// toUNC converte un percorso su unità di rete mappata nel percorso UNC.
func toUNC(path string) string {
	if len(path) < 3 || path[1] != ':' {
		return path
	}
	root, _ := windows.UTF16PtrFromString(path[:3])
	if windows.GetDriveType(root) != windows.DRIVE_REMOTE {
		return path
	}
	p, _ := windows.UTF16PtrFromString(path)
	buf := make([]byte, 4096)
	size := uint32(len(buf))
	const universalNameInfoLevel = 1
	r, _, _ := procWNetGetUniversalNameW.Call(uintptr(unsafe.Pointer(p)), universalNameInfoLevel,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if r != 0 {
		return path
	}
	// UNIVERSAL_NAME_INFOW { LPWSTR lpUniversalName; }
	unc := windows.UTF16PtrToString(*(**uint16)(unsafe.Pointer(&buf[0])))
	if unc == "" {
		return path
	}
	return unc
}
