// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

package main

import (
	"os"
	"strings"
)

// isItalian selects the console language: REMOTINO_LANG=it|en forces it,
// otherwise it follows the user's locale.
var isItalian = detectItalian()

func detectItalian() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("REMOTINO_LANG"))) {
	case "it":
		return true
	case "en":
		return false
	}
	return localeIsItalian()
}

// tr returns the Italian or English variant of a console message.
func tr(it, en string) string {
	if isItalian {
		return it
	}
	return en
}
