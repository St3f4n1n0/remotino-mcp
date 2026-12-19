// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

//go:build windows

package main

import (
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32                    = windows.NewLazySystemDLL("kernel32.dll")
	procSetThreadExecutionState = kernel32.NewProc("SetThreadExecutionState")
	procGetTickCount            = kernel32.NewProc("GetTickCount")
	procGetLastInputInfo        = user32.NewProc("GetLastInputInfo")
)

const (
	esSystemRequired  = 0x00000001
	esDisplayRequired = 0x00000002
	esContinuous      = 0x80000000

	mouseMove = 0x0001

	awakeCheckEvery = 30 * time.Second
	awakeIdleLimit  = 50 * time.Second
)

// idleTime restituisce da quanto tempo non arriva input (tastiera/mouse) alla sessione.
func idleTime() (time.Duration, bool) {
	info := struct {
		Size uint32
		Time uint32
	}{Size: 8}
	if r, _, _ := procGetLastInputInfo.Call(uintptr(unsafe.Pointer(&info))); r == 0 {
		return 0, false
	}
	now, _, _ := procGetTickCount.Call()
	return time.Duration(uint32(now)-info.Time) * time.Millisecond, true // uint32: handles counter wrap-around
}

// startKeepAwake prevents sleep, screen off and idle lock while the process is
// alive. It doesn't change any setting: the state cancels itself when
// remotino-agent exits.
func startKeepAwake() string {
	ok := make(chan bool, 1)
	go func() {
		// The ES_CONTINUOUS state applies to the thread that sets it: keep it alive.
		runtime.LockOSThread()
		r, _, _ := procSetThreadExecutionState.Call(uintptr(esContinuous | esSystemRequired | esDisplayRequired))
		ok <- r != 0
		select {}
	}()
	continuous := <-ok

	// SetThreadExecutionState doesn't stop screensaver and idle lock:
	// if nobody touches the PC, a 0-pixel mouse move resets the timer.
	go func() {
		for {
			time.Sleep(awakeCheckEvery)
			procSetThreadExecutionState.Call(uintptr(esSystemRequired | esDisplayRequired))
			if idle, ok := idleTime(); ok && idle >= awakeIdleLimit {
				_ = sendMouse(mouseMove, 0)
			}
		}
	}()

	if continuous {
		return tr("attivo (niente sospensione, schermo acceso, niente blocco per inattivita')",
			"enabled (no sleep, screen on, no idle lock)")
	}
	return "parziale (SetThreadExecutionState non riuscito; attivo solo l'azzeramento del timer di inattivita')"
}
