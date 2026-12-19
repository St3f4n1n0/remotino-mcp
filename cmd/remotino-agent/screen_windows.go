// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

//go:build windows

package main

import (
	"errors"
	"fmt"
	"image"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32 = windows.NewLazySystemDLL("user32.dll")
	gdi32  = windows.NewLazySystemDLL("gdi32.dll")

	procSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware            = user32.NewProc("SetProcessDPIAware")
	procGetSystemMetrics              = user32.NewProc("GetSystemMetrics")
	procGetDC                         = user32.NewProc("GetDC")
	procReleaseDC                     = user32.NewProc("ReleaseDC")
	procSetCursorPos                  = user32.NewProc("SetCursorPos")
	procGetCursorPos                  = user32.NewProc("GetCursorPos")
	procSendInput                     = user32.NewProc("SendInput")

	procCreateCompatibleDC     = gdi32.NewProc("CreateCompatibleDC")
	procCreateCompatibleBitmap = gdi32.NewProc("CreateCompatibleBitmap")
	procSelectObject           = gdi32.NewProc("SelectObject")
	procBitBlt                 = gdi32.NewProc("BitBlt")
	procGetDIBits              = gdi32.NewProc("GetDIBits")
	procDeleteObject           = gdi32.NewProc("DeleteObject")
	procDeleteDC               = gdi32.NewProc("DeleteDC")
)

const (
	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79
	smCXScreen        = 0
	smCYScreen        = 1

	srcCopy    = 0x00CC0020
	captureBlt = 0x40000000

	inputMouse    = 0
	inputKeyboard = 1

	mouseLeftDown   = 0x0002
	mouseLeftUp     = 0x0004
	mouseRightDown  = 0x0008
	mouseRightUp    = 0x0010
	mouseMiddleDown = 0x0020
	mouseMiddleUp   = 0x0040
	mouseWheel      = 0x0800
	mouseHWheel     = 0x1000

	keyExtended = 0x0001
	keyUp       = 0x0002
	keyUnicode  = 0x0004
)

func init() {
	// Coordinate in pixel fisici anche con ridimensionamento schermo (125%, 150%...).
	const perMonitorAwareV2 = ^uintptr(3) // (DPI_AWARENESS_CONTEXT)-4
	if procSetProcessDpiAwarenessContext.Find() == nil {
		if r, _, _ := procSetProcessDpiAwarenessContext.Call(perMonitorAwareV2); r != 0 {
			return
		}
	}
	if procSetProcessDPIAware.Find() == nil {
		procSetProcessDPIAware.Call()
	}
}

func metric(i int) int {
	r, _, _ := procGetSystemMetrics.Call(uintptr(i))
	return int(int32(r))
}

type bitmapInfoHeader struct {
	Size          uint32
	Width         int32
	Height        int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPelsPerMeter int32
	YPelsPerMeter int32
	ClrUsed       uint32
	ClrImportant  uint32
}

type bitmapInfo struct {
	Header bitmapInfoHeader
	Colors [4]uint32
}

func captureScreen(all bool) (*image.RGBA, image.Point, error) {
	x, y, w, h := 0, 0, metric(smCXScreen), metric(smCYScreen)
	if all {
		x, y, w, h = metric(smXVirtualScreen), metric(smYVirtualScreen), metric(smCXVirtualScreen), metric(smCYVirtualScreen)
	}
	if w <= 0 || h <= 0 {
		return nil, image.Point{}, errors.New("nessuno schermo disponibile (sessione senza desktop interattivo?)")
	}

	hdcScreen, _, _ := procGetDC.Call(0)
	if hdcScreen == 0 {
		return nil, image.Point{}, errors.New("GetDC non riuscito: desktop non accessibile")
	}
	defer procReleaseDC.Call(0, hdcScreen)

	hdcMem, _, _ := procCreateCompatibleDC.Call(hdcScreen)
	if hdcMem == 0 {
		return nil, image.Point{}, errors.New("CreateCompatibleDC non riuscito")
	}
	defer procDeleteDC.Call(hdcMem)

	hbm, _, _ := procCreateCompatibleBitmap.Call(hdcScreen, uintptr(w), uintptr(h))
	if hbm == 0 {
		return nil, image.Point{}, errors.New("CreateCompatibleBitmap non riuscito")
	}
	defer procDeleteObject.Call(hbm)

	old, _, _ := procSelectObject.Call(hdcMem, hbm)
	r, _, _ := procBitBlt.Call(hdcMem, 0, 0, uintptr(w), uintptr(h), hdcScreen, uintptr(x), uintptr(y), srcCopy|captureBlt)
	procSelectObject.Call(hdcMem, old)
	if r == 0 {
		return nil, image.Point{}, errors.New("cattura non riuscita: schermo bloccato, UAC o desktop protetto in primo piano")
	}

	bi := bitmapInfo{Header: bitmapInfoHeader{
		Size: uint32(unsafe.Sizeof(bitmapInfoHeader{})), Width: int32(w), Height: -int32(h), // top-down
		Planes: 1, BitCount: 32,
	}}
	buf := make([]byte, w*h*4)
	lines, _, _ := procGetDIBits.Call(hdcMem, hbm, 0, uintptr(h), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&bi)), 0)
	if int(lines) != h {
		return nil, image.Point{}, errors.New("GetDIBits non riuscito")
	}

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	p := img.Pix
	for i := 0; i < len(buf); i += 4 { // BGRA → RGBA
		p[i], p[i+1], p[i+2], p[i+3] = buf[i+2], buf[i+1], buf[i], 255
	}
	return img, image.Point{X: x, Y: y}, nil
}

func cursorPos() (int, int, error) {
	var pt struct{ X, Y int32 }
	r, _, err := procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	if r == 0 {
		return 0, 0, err
	}
	return int(pt.X), int(pt.Y), nil
}

// --- SendInput --------------------------------------------------------------

type mouseInput struct {
	Dx, Dy    int32
	MouseData uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

type keybdInput struct {
	Vk        uint16
	Scan      uint16
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
	_         [8]byte // allineamento alla union INPUT (come MOUSEINPUT)
}

type mouseINPUT struct {
	Type uint32
	Mi   mouseInput
}

type keybdINPUT struct {
	Type uint32
	Ki   keybdInput
}

func sendInputs(ptr unsafe.Pointer, n int, size uintptr) error {
	if n == 0 {
		return nil
	}
	r, _, err := procSendInput.Call(uintptr(n), uintptr(ptr), size)
	markInjected()
	if int(r) != n {
		return fmt.Errorf("SendInput bloccato (%v): finestra con privilegi superiori, UAC o schermo bloccato", err)
	}
	return nil
}

func sendMouse(flags uint32, data int32) error {
	in := []mouseINPUT{{Type: inputMouse, Mi: mouseInput{Flags: flags, MouseData: uint32(data)}}}
	return sendInputs(unsafe.Pointer(&in[0]), 1, unsafe.Sizeof(in[0]))
}

func sendKeys(ins []keybdINPUT) error {
	if len(ins) == 0 {
		return nil
	}
	return sendInputs(unsafe.Pointer(&ins[0]), len(ins), unsafe.Sizeof(ins[0]))
}

func vkInput(k keySpec, up bool) keybdINPUT {
	var f uint32
	if k.extended {
		f |= keyExtended
	}
	if up {
		f |= keyUp
	}
	return keybdINPUT{Type: inputKeyboard, Ki: keybdInput{Vk: k.vk, Flags: f}}
}

func moveTo(x, y int) error {
	r, _, err := procSetCursorPos.Call(uintptr(x), uintptr(y))
	markInjected()
	if r == 0 {
		return fmt.Errorf("SetCursorPos: %v", err)
	}
	return nil
}

func buttonFlags(button string) (uint32, uint32) {
	switch button {
	case "right":
		return mouseRightDown, mouseRightUp
	case "middle":
		return mouseMiddleDown, mouseMiddleUp
	default:
		return mouseLeftDown, mouseLeftUp
	}
}

func click(x, y int, button string, count int) error {
	if err := moveTo(x, y); err != nil {
		return err
	}
	time.Sleep(40 * time.Millisecond)
	down, up := buttonFlags(button)
	for i := 0; i < count; i++ {
		if err := sendMouse(down, 0); err != nil {
			return err
		}
		if err := sendMouse(up, 0); err != nil {
			return err
		}
		if i+1 < count {
			time.Sleep(60 * time.Millisecond)
		}
	}
	return nil
}

func drag(x1, y1, x2, y2 int) error {
	if err := moveTo(x1, y1); err != nil {
		return err
	}
	time.Sleep(60 * time.Millisecond)
	if err := sendMouse(mouseLeftDown, 0); err != nil {
		return err
	}
	const steps = 20
	for i := 1; i <= steps; i++ {
		_ = moveTo(x1+(x2-x1)*i/steps, y1+(y2-y1)*i/steps)
		time.Sleep(15 * time.Millisecond)
	}
	time.Sleep(60 * time.Millisecond)
	return sendMouse(mouseLeftUp, 0)
}

func scroll(x, y int, dir string, n int) error {
	if err := moveTo(x, y); err != nil {
		return err
	}
	time.Sleep(40 * time.Millisecond)
	flag, sign := uint32(mouseWheel), int32(-1)
	switch dir {
	case "up":
		sign = 1
	case "down":
	case "right":
		flag, sign = mouseHWheel, 1
	case "left":
		flag, sign = mouseHWheel, -1
	default:
		return fmt.Errorf("direzione %q non valida", dir)
	}
	for i := 0; i < n; i++ {
		if err := sendMouse(flag, sign*120); err != nil {
			return err
		}
		time.Sleep(30 * time.Millisecond)
	}
	return nil
}

func keysDown(keys []keySpec) error {
	ins := make([]keybdINPUT, 0, len(keys))
	for _, k := range keys {
		ins = append(ins, vkInput(k, false))
	}
	return sendKeys(ins)
}

func keysUp(keys []keySpec) error {
	ins := make([]keybdINPUT, 0, len(keys))
	for i := len(keys) - 1; i >= 0; i-- {
		ins = append(ins, vkInput(keys[i], true))
	}
	return sendKeys(ins)
}

// typeText digita il testo come caratteri Unicode (indipendente dal layout di tastiera).
func typeText(s string) error {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	for _, r := range s {
		var ins []keybdINPUT
		switch r {
		case '\n':
			ins = []keybdINPUT{vkInput(keyNames["enter"], false), vkInput(keyNames["enter"], true)}
		case '\t':
			ins = []keybdINPUT{vkInput(keyNames["tab"], false), vkInput(keyNames["tab"], true)}
		default:
			for _, u := range utf16.Encode([]rune{r}) {
				ins = append(ins,
					keybdINPUT{Type: inputKeyboard, Ki: keybdInput{Scan: u, Flags: keyUnicode}},
					keybdINPUT{Type: inputKeyboard, Ki: keybdInput{Scan: u, Flags: keyUnicode | keyUp}},
				)
			}
		}
		if err := sendKeys(ins); err != nil {
			return err
		}
		time.Sleep(5 * time.Millisecond)
	}
	return nil
}

// Verifica a compilazione: INPUT deve misurare 40 byte su Windows a 64 bit.
var (
	_ [40 - unsafe.Sizeof(mouseINPUT{})]byte
	_ [unsafe.Sizeof(mouseINPUT{}) - 40]byte
	_ [40 - unsafe.Sizeof(keybdINPUT{})]byte
	_ [unsafe.Sizeof(keybdINPUT{}) - 40]byte
	_ [40 - unsafe.Sizeof(bitmapInfoHeader{})]byte
)

// --- Shared control: tell the user's input from ours ------------------------

var lastInjected atomic.Uint32 // GetTickCount of the last input generated by remotino-agent

func tickNow() uint32 {
	r, _, _ := procGetTickCount.Call()
	return uint32(r)
}

func markInjected() { lastInjected.Store(tickNow()) }

// userRecentInput reports whether, after the last remotino-agent input, there
// has been real user input (keyboard/mouse), and how long ago.
func userRecentInput() (time.Duration, bool) {
	info := struct {
		Size uint32
		Time uint32
	}{Size: 8}
	if r, _, _ := procGetLastInputInfo.Call(uintptr(unsafe.Pointer(&info))); r == 0 {
		return 0, false
	}
	inj := lastInjected.Load()
	if inj != 0 && int32(info.Time-inj) <= 300 {
		return 0, false // the last input was ours
	}
	return time.Duration(tickNow()-info.Time) * time.Millisecond, true
}
