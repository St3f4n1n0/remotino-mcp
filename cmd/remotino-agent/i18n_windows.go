// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

//go:build windows

package main

import (
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procGetUserDefaultLocaleName = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetUserDefaultLocaleName")

// localeIsItalian reports whether the user's locale is Italian (it-IT, it-CH, ...).
func localeIsItalian() bool {
	const localeNameMaxLength = 85
	buf := make([]uint16, localeNameMaxLength)
	r, _, _ := procGetUserDefaultLocaleName.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if r == 0 {
		return false
	}
	return strings.HasPrefix(strings.ToLower(windows.UTF16ToString(buf)), "it")
}
