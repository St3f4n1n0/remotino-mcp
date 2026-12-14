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
	Reason string `json:"reason" jsonschema:"perché servono i privilegi (mostrato nella console del PC), es. leggere i contatori SMART"`
}

var elevationPending atomic.Bool

// newElevateTool restituisce il tool request_elevation per la porta in uso.
func newElevateTool(port int) mcp.ToolHandlerFor[elevateIn, any] {
	return func(ctx context.Context, _ *mcp.CallToolRequest, in elevateIn) (*mcp.CallToolResult, any, error) {
		if isAdmin() {
			return textResult("remotino-agent è già in esecuzione come amministratore."), nil, nil
		}
		if !elevationPending.CompareAndSwap(false, true) {
			return textResult("C'è già una richiesta di privilegi in attesa di risposta sul PC."), nil, nil
		}
		reason := clip(in.Reason, 200)
		audit("elevation", reason)
		log.Printf("Claude chiede i privilegi di amministratore: %s", reason)
		log.Printf("Se sei d'accordo, conferma la finestra di Controllo account utente (UAC).")

		done := make(chan error, 1)
		go func() {
			err := relaunchElevated(childArgs(port))
			if err == nil {
				// L'istanza elevata attende che la porta si liberi: chiudiamo
				// dopo aver risposto alla chiamata in corso.
				log.Printf("Privilegi concessi: riavvio come amministratore (stesso token, stessa porta).")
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
				return textResult("Privilegi concessi. remotino-agent si riavvia come amministratore con lo stesso token e la stessa porta: " +
					"attendi circa 5 secondi; la prossima chiamata si ricollega da sola (se una chiamata che modifica qualcosa segnala " +
					"la riconnessione, ripetila)."), nil, nil
			case errors.Is(err, errElevationDeclined):
				return textResult("L'utente ha rifiutato i privilegi di amministratore. remotino-agent continua come utente standard."), nil, nil
			default:
				return nil, nil, fmt.Errorf("richiesta dei privilegi non riuscita: %v", err)
			}
		case <-time.After(100 * time.Second):
			return textResult("La finestra UAC è ancora aperta sul PC e nessuno ha risposto. Chiedi all'operatore di confermarla: " +
				"se viene accettata remotino-agent si riavvia da solo come amministratore (stesso token e porta)."), nil, nil
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
}
