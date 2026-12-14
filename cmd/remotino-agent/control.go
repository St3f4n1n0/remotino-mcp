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

// inputMu serializza le azioni su mouse, tastiera e finestre: due client
// collegati insieme non devono mescolare click e tasti.
var inputMu sync.Mutex

func serialized[In any](h mcp.ToolHandlerFor[In, any]) mcp.ToolHandlerFor[In, any] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		inputMu.Lock()
		defer inputMu.Unlock()
		return h(ctx, req, in)
	}
}

// Politica di controllo del desktop (-control):
//
//	shared (default): se l'utente ha usato mouse/tastiera negli ultimi
//	                  userGrace secondi, le azioni di Claude vengono rifiutate
//	                  finché non smette (o force=true, con il suo consenso).
//	full:             Claude agisce sempre.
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
		return fmt.Errorf("l'utente sta usando il PC (input %ds fa): attendi qualche secondo o chiedi all'operatore; usa force=true solo con il suo consenso", int(ago.Seconds()))
	}
	return nil
}
