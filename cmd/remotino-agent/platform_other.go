// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

//go:build !windows

// Solo per sviluppo e test fuori da Windows (richiede pwsh nel PATH).
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
)

var errElevationDeclined = errors.New("privilegi di amministratore rifiutati dall'utente")

func relaunchElevated(args []string) error {
	return errors.New("elevazione disponibile solo su Windows")
}

func shellCommand(ctx context.Context, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, "pwsh", args...)
}

func hideWindow(cmd *exec.Cmd) {}

func isAdmin() bool { return os.Geteuid() == 0 }

func openFirewall(port int, discovery, admin bool) string {
	return "non gestito su questo sistema"
}

func processImagePath(pid int) (string, error) {
	return os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
}

func openNoWriteShare(path string) (*os.File, error) { return os.Open(path) }

func lockDownDir(dir string) error { return nil }
