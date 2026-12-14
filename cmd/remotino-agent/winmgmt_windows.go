// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

//go:build windows

package main

import (
	"fmt"
	"path/filepath"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	dwmapi = windows.NewLazySystemDLL("dwmapi.dll")

	procEnumWindows              = user32.NewProc("EnumWindows")
	procGetWindowTextW           = user32.NewProc("GetWindowTextW")
	procGetWindowTextLengthW     = user32.NewProc("GetWindowTextLengthW")
	procIsWindowVisible          = user32.NewProc("IsWindowVisible")
	procIsWindow                 = user32.NewProc("IsWindow")
	procIsIconic                 = user32.NewProc("IsIconic")
	procIsZoomed                 = user32.NewProc("IsZoomed")
	procGetWindowRect            = user32.NewProc("GetWindowRect")
	procGetForegroundWindow      = user32.NewProc("GetForegroundWindow")
	procSetForegroundWindow      = user32.NewProc("SetForegroundWindow")
	procBringWindowToTop         = user32.NewProc("BringWindowToTop")
	procShowWindow               = user32.NewProc("ShowWindow")
	procSetWindowPos             = user32.NewProc("SetWindowPos")
	procPostMessageW             = user32.NewProc("PostMessageW")
	procGetWindowThreadProcessId = user32.NewProc("GetWindowThreadProcessId")
	procGetWindow                = user32.NewProc("GetWindow")
	procDwmGetWindowAttribute    = dwmapi.NewProc("DwmGetWindowAttribute")
)

const (
	swMinimize = 6
	swMaximize = 3
	swRestore  = 9
	wmClose    = 0x0010
	gwOwner    = 4

	swpNoZOrder    = 0x0004
	swpNoActivate  = 0x0010
	dwmwaCloaked   = 14
	processQueryLI = 0x1000
)

type rect32 struct{ Left, Top, Right, Bottom int32 }

func windowTitle(h uintptr) string {
	n, _, _ := procGetWindowTextLengthW.Call(h)
	if n == 0 {
		return ""
	}
	buf := make([]uint16, n+1)
	procGetWindowTextW.Call(h, uintptr(unsafe.Pointer(&buf[0])), n+1)
	return syscall.UTF16ToString(buf)
}

func processName(pid uint32) string {
	hp, err := windows.OpenProcess(processQueryLI, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(hp)
	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(hp, 0, &buf[0], &size); err != nil {
		return ""
	}
	return filepath.Base(syscall.UTF16ToString(buf[:size]))
}

func isCloaked(h uintptr) bool {
	if procDwmGetWindowAttribute.Find() != nil {
		return false
	}
	var v uint32
	r, _, _ := procDwmGetWindowAttribute.Call(h, dwmwaCloaked, uintptr(unsafe.Pointer(&v)), 4)
	return r == 0 && v != 0
}

// windows.NewCallback alloca slot non riutilizzabili (limite ~2000 per
// processo): il callback è creato una sola volta e lo stato è globale.
var (
	enumMu  sync.Mutex
	enumFG  uintptr
	enumOut []winInfo
	enumCB  = windows.NewCallback(enumProc)
)

// listWindows elenca le finestre di primo livello visibili e con un titolo.
func listWindows() []winInfo {
	enumMu.Lock()
	defer enumMu.Unlock()
	enumFG, _, _ = procGetForegroundWindow.Call()
	enumOut = nil
	procEnumWindows.Call(enumCB, 0)
	return enumOut
}

func enumProc(h uintptr, _ uintptr) uintptr {
	{
		if v, _, _ := procIsWindowVisible.Call(h); v == 0 {
			return 1
		}
		if owner, _, _ := procGetWindow.Call(h, gwOwner); owner != 0 {
			return 1 // finestre di proprietà (tooltip, ecc.)
		}
		title := windowTitle(h)
		if title == "" || isCloaked(h) {
			return 1
		}
		var r rect32
		procGetWindowRect.Call(h, uintptr(unsafe.Pointer(&r)))
		var pid uint32
		procGetWindowThreadProcessId.Call(h, uintptr(unsafe.Pointer(&pid)))
		ic, _, _ := procIsIconic.Call(h)
		zm, _, _ := procIsZoomed.Call(h)
		enumOut = append(enumOut, winInfo{
			Handle: uint64(h), Title: title, PID: pid, Process: processName(pid),
			X: int(r.Left), Y: int(r.Top), W: int(r.Right - r.Left), H: int(r.Bottom - r.Top),
			Minimized: ic != 0, Maximized: zm != 0, Foreground: h == enumFG,
		})
		return 1
	}
}

func validWindow(h uint64) error {
	if r, _, _ := procIsWindow.Call(uintptr(h)); r == 0 {
		return fmt.Errorf("finestra %d non più esistente", h)
	}
	return nil
}

func focusWindow(h uint64) error {
	if err := validWindow(h); err != nil {
		return err
	}
	hw := uintptr(h)
	if ic, _, _ := procIsIconic.Call(hw); ic != 0 {
		procShowWindow.Call(hw, swRestore)
	}
	// Windows impedisce di rubare il primo piano: un tasto Alt "sblocca" la richiesta.
	if alt, err := parseKeys("alt"); err == nil {
		_ = pressCombo(alt)
	}
	procSetForegroundWindow.Call(hw)
	procBringWindowToTop.Call(hw)
	time.Sleep(150 * time.Millisecond)
	if fg, _, _ := procGetForegroundWindow.Call(); fg != hw {
		return fmt.Errorf("Windows non ha concesso il primo piano alla finestra (riprova o clicca sulla finestra)")
	}
	return nil
}

func showWindow(h uint64, how string) error {
	if err := validWindow(h); err != nil {
		return err
	}
	cmd := map[string]uintptr{"minimize": swMinimize, "maximize": swMaximize, "restore": swRestore}[how]
	procShowWindow.Call(uintptr(h), cmd)
	return nil
}

func closeWindow(h uint64) error {
	if err := validWindow(h); err != nil {
		return err
	}
	procPostMessageW.Call(uintptr(h), wmClose, 0, 0)
	return nil
}

func moveWindow(h uint64, x, y, w, ht int) error {
	if err := validWindow(h); err != nil {
		return err
	}
	if zm, _, _ := procIsZoomed.Call(uintptr(h)); zm != 0 {
		procShowWindow.Call(uintptr(h), swRestore)
	}
	r, _, err := procSetWindowPos.Call(uintptr(h), 0, uintptr(int32(x)), uintptr(int32(y)), uintptr(int32(w)), uintptr(int32(ht)), swpNoZOrder|swpNoActivate)
	if r == 0 {
		return fmt.Errorf("SetWindowPos: %v", err)
	}
	return nil
}
