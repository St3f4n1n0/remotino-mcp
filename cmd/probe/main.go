// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

// probe — test MCP client for remotino-agent.
//
// Usage:
//
//	go run ./probe -url http://127.0.0.1:PORT/mcp -token TOKEN [-tool system_info] [-args '{"path":"C:/"}']
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	mcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

type authRT struct{ token string }

func (a authRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r.Header.Set("Authorization", "Bearer "+a.token)
	return http.DefaultTransport.RoundTrip(r)
}

func main() {
	var (
		urlFlag  = flag.String("url", "", "URL of the remotino-agent server (e.g. http://10.0.0.5:34567/mcp)")
		token    = flag.String("token", "", "authentication token")
		toolName = flag.String("tool", "", "name of the tool to invoke (if empty: tools/list only)")
		argsJSON = flag.String("args", "{}", "tool arguments in JSON")
	)
	flag.Parse()

	if *urlFlag == "" || *token == "" {
		fmt.Fprintln(os.Stderr, "usage: probe -url URL -token TOKEN [-tool NAME] [-args JSON]")
		os.Exit(2)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	client := mcp.NewClient(&mcp.Implementation{Name: "probe", Version: "0.0.1"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint: *urlFlag,
		HTTPClient: &http.Client{
			Transport: authRT{*token},
			Timeout:   0,
		},
		DisableStandaloneSSE: true,
	}

	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "connect: %v\n", err)
		os.Exit(1)
	}
	defer session.Close()

	tools, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "list tools: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("Available tools:")
	for _, t := range tools.Tools {
		fmt.Printf("  - %s: %s\n", t.Name, t.Description)
	}

	if *toolName == "" {
		return
	}

	var args map[string]any
	if err := json.Unmarshal([]byte(*argsJSON), &args); err != nil {
		fmt.Fprintf(os.Stderr, "invalid args: %v\n", err)
		os.Exit(2)
	}

	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: *toolName, Arguments: args})
	if err != nil {
		fmt.Fprintf(os.Stderr, "call tool: %v\n", err)
		os.Exit(1)
	}
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			fmt.Println(tc.Text)
		}
	}
	if res.IsError {
		os.Exit(1)
	}
}
