// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

package main

// isItalian is set at startup: true if the PC locale is Italian
// (or REMOTINO_LANG=it forces it).
var isItalian = localeIsItalian()

// tr returns the Italian or English variant of a console message.
func tr(it, en string) string {
	if isItalian {
		return it
	}
	return en
}
