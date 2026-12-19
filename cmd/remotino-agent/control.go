// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"fmt"
	"sync"
	"time"

	mcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// inputMu serializes actions on mouse, keyboard and windows: two clients
// connected together must not interleave clicks and keys.
var inputMu sync.Mutex

func serialized[In any](h mcp.ToolHandlerFor[In, any]) mcp.ToolHandlerFor[In, any] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		inputMu.Lock()
		defer inputMu.Unlock()
		return h(ctx, req, in)
	}
}

// Desktop control policy (-control):
//
//	shared (default): if the user used mouse/keyboard within the last
//	                  userGrace seconds, the AI's actions are rejected
//	                  until they stop (or force=true, with their consent).
//	full:             the AI always acts.
var controlPolicy = "shared"

const userGrace = 10 * time.Second

type winInfo struct {
	Handle     uint64 `json:"handle"`
	Title      string `json:"title"`
	PID        uint32 `json:"pid"`
	Process    string `json:"process"`
	X          int    `json:"x"`
	Y          int    `json:"y"`
	W          int    `json:"w"`
	H          int    `json:"h"`
	Minimized  bool   `json:"minimized"`
	Maximized  bool   `json:"maximized"`
	Foreground bool   `json:"foreground"`
}

func checkUserIdle(force bool) error {
	if force || controlPolicy == "full" {
		return nil
	}
	if ago, ok := userRecentInput(); ok && ago < userGrace {
		return fmt.Errorf("the user is using the PC (input %ds ago): wait a few seconds or ask the operator; use force=true only with their consent", int(ago.Seconds()))
	}
	return nil
}
