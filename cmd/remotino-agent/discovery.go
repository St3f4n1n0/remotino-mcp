// Copyright (c) 2026 St3f4n1n0
// SPDX-License-Identifier: MIT

package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

// Protocollo di ricerca automatica (condiviso con remotino-bridge):
//
//	bridge → broadcast UDP 38712:  "REMOTINO_DISCOVER v2 <nonce esadecimale>"
//	agent  → unicast al mittente:  JSON discoveryReply
//
// Il token non viene mai inviato. La risposta contiene però proof =
// HMAC-SHA256(token, nonce|host|port|ips): il bridge, che conosce il token,
// verifica che la risposta venga davvero dal PC con quel token e che l'IP del
// mittente sia tra quelli firmati, prima di inviargli il token via HTTP.
// Un impostore in LAN non può quindi farsi mandare il token.
const (
	discoveryPort   = 38712
	discoveryPrefix = "REMOTINO_DISCOVER v2 "
)

type discoveryReply struct {
	Agent      string   `json:"agent"`
	Version    string   `json:"version"`
	Host       string   `json:"host"`
	Port       int      `json:"port"`
	IPs        []string `json:"ips"`
	Started    string   `json:"started"`
	Admin      bool     `json:"admin"`
	FixedToken bool     `json:"fixed_token"`
	Proof      string   `json:"proof"`
}

func discoveryProof(token, nonce, host string, port int, ips []string) string {
	m := hmac.New(sha256.New, []byte(token))
	fmt.Fprintf(m, "remotino-agent-discovery|%s|%s|%d|%s", nonce, host, port, strings.Join(ips, ","))
	return hex.EncodeToString(m.Sum(nil))
}

func startDiscoveryResponder(port int, fixedToken bool) string {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{Port: discoveryPort})
	if err != nil {
		return fmt.Sprintf("non disponibile (UDP %d occupata: %v)", discoveryPort, err)
	}
	host, _ := os.Hostname()
	started := time.Now().Format(time.RFC3339)

	// Limiti contro l'uso come amplificatore: una risposta ogni 500 ms per
	// mittente, al massimo 20 al secondo in tutto.
	var (
		mu        sync.Mutex
		lastBySrc = map[string]time.Time{}
		winStart  = time.Now()
		winCount  = 0
	)
	allow := func(src string) bool {
		mu.Lock()
		defer mu.Unlock()
		now := time.Now()
		if now.Sub(winStart) > time.Second {
			winStart, winCount = now, 0
			if len(lastBySrc) > 1024 {
				lastBySrc = map[string]time.Time{}
			}
		}
		if winCount >= 20 || now.Sub(lastBySrc[src]) < 500*time.Millisecond {
			return false
		}
		winCount++
		lastBySrc[src] = now
		return true
	}

	go func() {
		buf := make([]byte, 256)
		for {
			n, from, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			msg := string(buf[:n])
			if !strings.HasPrefix(msg, discoveryPrefix) || !ipAllowed(from.String()) {
				continue
			}
			nonce := strings.TrimPrefix(msg, discoveryPrefix)
			if len(nonce) < 16 || len(nonce) > 64 {
				continue
			}
			if _, err := hex.DecodeString(nonce); err != nil {
				continue
			}
			if !allow(from.IP.String()) {
				continue
			}
			ips := lanIPv4()
			reply, _ := json.Marshal(discoveryReply{
				Agent:      "remotino-agent",
				Version:    version,
				Host:       host,
				Port:       port,
				IPs:        ips,
				Started:    started,
				Admin:      isAdmin(),
				FixedToken: fixedToken,
				Proof:      discoveryProof(cfg.token, nonce, host, port, ips),
			})
			_, _ = conn.WriteToUDP(reply, from)
		}
	}()
	return fmt.Sprintf("attiva (UDP %d)", discoveryPort)
}
