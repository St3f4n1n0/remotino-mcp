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

// openFirewall creates temporary rules (private/domain networks) and registers
// them for removal on exit. Without privileges it does nothing: Windows will
// show its prompt on first listen.
func openFirewall(port int, discovery, admin bool) string {
	if !admin {
		return tr("non modificato (serve amministratore; consentire l'avviso di Windows se compare)",
			"unchanged (admin needed; allow the Windows prompt if it appears)")
	}
	tcpRule := fmt.Sprintf("remotino-agent-tcp-%d", port)
	if err := netsh("add", "rule", "name="+tcpRule, "dir=in", "action=allow",
		"protocol=TCP", fmt.Sprintf("localport=%d", port), "profile=private,domain"); err != nil {
		return fmt.Sprintf(tr("errore apertura TCP %d: %v", "error opening TCP %d: %v"), port, err)
	}
	onExit(func() { _ = netsh("delete", "rule", "name="+tcpRule) })
	status := fmt.Sprintf(tr("aperta TCP %d", "opened TCP %d"), port)

	if discovery {
		udpRule := fmt.Sprintf("remotino-agent-udp-%d", discoveryPort)
		if err := netsh("add", "rule", "name="+udpRule, "dir=in", "action=allow",
			"protocol=UDP", fmt.Sprintf("localport=%d", discoveryPort), "profile=private,domain"); err == nil {
			onExit(func() { _ = netsh("delete", "rule", "name="+udpRule) })
			status += fmt.Sprintf(" + UDP %d", discoveryPort)
		}
	}
	return status + tr(" (reti private/dominio), regole rimosse all'uscita", " (private/domain networks), rules removed on exit")
}

var errElevationDeclined = errors.New("administrator privileges declined by the user")

// relaunchElevated restarts remotino-agent as administrator (UAC prompt on the
// assisted PC). Returns when the user has answered.
func relaunchElevated(args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// Mapped network drives (Z:) don't exist for the elevated process:
	// use the equivalent UNC path (\\server\share\...).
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

// toUNC converts a path on a mapped network drive to the UNC path.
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

// processImagePath returns the full path of a process's executable.
func processImagePath(pid int) (string, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return "", err
	}
	return windows.UTF16ToString(buf[:size]), nil
}

// openNoWriteShare opens a file for reading while denying write and delete
// access to everyone else until it is closed.
func openNoWriteShare(path string) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

// lockDownDir restricts a folder to SYSTEM and Administrators when the agent
// is elevated: a non-elevated process of the same user (it can write to
// %TEMP%) must not be able to swap cloudflared.exe before an elevated agent
// runs it.
func lockDownDir(dir string) error {
	if !isAdmin() {
		return nil
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)")
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}
