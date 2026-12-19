// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync/atomic"
	"time"

	mcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

type elevateIn struct {
	Reason string `json:"reason" jsonschema:"why the privileges are needed (shown in the PC console), e.g. to read SMART counters"`
}

var elevationPending atomic.Bool

// newElevateTool returns the request_elevation tool for the port in use.
func newElevateTool(port int) mcp.ToolHandlerFor[elevateIn, any] {
	return func(ctx context.Context, _ *mcp.CallToolRequest, in elevateIn) (*mcp.CallToolResult, any, error) {
		if isAdmin() {
			return textResult("remotino-agent is already running as administrator."), nil, nil
		}
		if !elevationPending.CompareAndSwap(false, true) {
			return textResult("There is already a privilege request waiting for an answer on the PC."), nil, nil
		}
		reason := clip(in.Reason, 200)
		audit("elevation", reason)
		log.Print(fmt.Sprintf(tr("L'AI chiede i privilegi di amministratore: %s", "The AI is requesting administrator privileges: %s"), reason))
		log.Print(tr("Se sei d'accordo, conferma la finestra di Controllo account utente (UAC).", "If you agree, confirm the User Account Control (UAC) prompt."))

		done := make(chan error, 1)
		go func() {
			err := relaunchElevated(childArgs(port))
			if err == nil {
				// The elevated instance waits for the port to be free: we exit
				// after answering the in-progress call.
				log.Print(tr("Privilegi concessi: riavvio come amministratore (stesso token, stessa porta).", "Privileges granted: restarting as administrator (same token, same port)."))
				// In remote mode the elevated instance adopts the running
				// tunnel: the public URL stays the same.
				tunnelHandedOff.Store(activeTunnel != nil)
				go func() {
					time.Sleep(1500 * time.Millisecond)
					exit(0)
				}()
			} else {
				elevationPending.Store(false)
			}
			done <- err
		}()

		select {
		case err := <-done:
			switch {
			case err == nil:
				return textResult("Privileges granted. remotino-agent restarts as administrator with the same token and same port: " +
					"wait about 5 seconds; the next call reconnects on its own (if a call that changes something reports " +
					"the reconnection, repeat it)."), nil, nil
			case errors.Is(err, errElevationDeclined):
				return textResult("The user declined administrator privileges. remotino-agent continues as a standard user."), nil, nil
			default:
				return nil, nil, fmt.Errorf("privilege request failed: %v", err)
			}
		case <-time.After(100 * time.Second):
			return textResult("The UAC prompt is still open on the PC and nobody answered. Ask the operator to confirm it: " +
				"if accepted, remotino-agent restarts on its own as administrator (same token and port)."), nil, nil
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
}
