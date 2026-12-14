// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

//go:build !windows

package main

func listWindows() []winInfo                     { return nil }
func focusWindow(h uint64) error                 { return errNoScreen }
func showWindow(h uint64, how string) error      { return errNoScreen }
func closeWindow(h uint64) error                 { return errNoScreen }
func moveWindow(h uint64, x, y, w, ht int) error { return errNoScreen }
