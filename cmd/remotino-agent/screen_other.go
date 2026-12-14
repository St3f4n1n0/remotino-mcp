// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

//go:build !windows

package main

import (
	"errors"
	"image"
	"time"
)

var errNoScreen = errors.New("controllo dello schermo disponibile solo su Windows")

func captureScreen(all bool) (*image.RGBA, image.Point, error) {
	return nil, image.Point{}, errNoScreen
}
func cursorPos() (int, int, error)                   { return 0, 0, errNoScreen }
func moveTo(x, y int) error                          { return errNoScreen }
func click(x, y int, button string, count int) error { return errNoScreen }
func drag(x1, y1, x2, y2 int) error                  { return errNoScreen }
func scroll(x, y int, dir string, n int) error       { return errNoScreen }
func keysDown(keys []keySpec) error {
	if len(keys) == 0 {
		return nil
	}
	return errNoScreen
}
func keysUp(keys []keySpec) error {
	if len(keys) == 0 {
		return nil
	}
	return errNoScreen
}
func typeText(s string) error { return errNoScreen }

func userRecentInput() (time.Duration, bool) { return 0, false }
