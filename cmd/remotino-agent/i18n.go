// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

//go:build windows

package main

import (
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

// localeIsItalian reports whether the PC user locale is Italian.
func localeIsItalian() bool {
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	getLocaleInfoEx := kernel32.NewProc("GetLocaleInfoEx")
	name, _ := syscall.UTF16FromString(".DEFAULT") // LOCALE_NAME_USER_DEFAULT
	buf := make([]uint16, 16)
	r1, _, _ := getLocaleInfoEx.Call(
		uintptr(unsafe.Pointer(&name[0])),
		0x3, // LOCALE_SABBREVLANGNAME
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)-1),
	)
	if r1 == 0 {
		return false
	}
	return strings.HasPrefix(string(utf16.Decode(buf)), "IT")
}
