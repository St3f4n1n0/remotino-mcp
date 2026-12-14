// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

// probe — client MCP di test per remotino-agent.
//
// Uso:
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
		urlFlag  = flag.String("url", "", "URL del server remotino-agent (es. http://10.0.0.5:34567/mcp)")
		token    = flag.String("token", "", "token di autenticazione")
		toolName = flag.String("tool", "", "nome del tool da invocare (se vuoto: solo tools/list)")
		argsJSON = flag.String("args", "{}", "argomenti del tool in JSON")
	)
	flag.Parse()

	if *urlFlag == "" || *token == "" {
		fmt.Fprintln(os.Stderr, "uso: probe -url URL -token TOKEN [-tool NOME] [-args JSON]")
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
	fmt.Println("Tool disponibili:")
	for _, t := range tools.Tools {
		fmt.Printf("  - %s: %s\n", t.Name, t.Description)
	}

	if *toolName == "" {
		return
	}

	var args map[string]any
	if err := json.Unmarshal([]byte(*argsJSON), &args); err != nil {
		fmt.Fprintf(os.Stderr, "args non validi: %v\n", err)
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
