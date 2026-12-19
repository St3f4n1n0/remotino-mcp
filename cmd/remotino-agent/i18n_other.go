// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

//go:build !windows

package main

import (
	"os"
	"strings"
)

// localeIsItalian reports whether the user locale is Italian.
func localeIsItalian() bool {
	for _, v := range []string{os.Getenv("LC_ALL"), os.Getenv("LC_MESSAGES"), os.Getenv("LANG")} {
		if strings.HasPrefix(strings.ToLower(v), "it") {
			return true
		}
	}
	return false
}
