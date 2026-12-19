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

// Auto-discovery protocol (shared with remotino-bridge):
//
//	bridge → UDP broadcast 38712:  "REMOTINO_DISCOVER v2 <hex nonce>"
//	agent  → unicast to sender:  JSON discoveryReply
//
// The token is never sent. The reply does contain proof =
// HMAC-SHA256(token, nonce|host|port|ips): the bridge, which knows the token,
// verifies that the reply really comes from the PC with that token and that the
// sender's IP is among the signed ones, before sending it the token via HTTP.
// An impostor on the LAN therefore cannot get the token sent to it.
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
		return fmt.Sprintf("unavailable (UDP %d in use: %v)", discoveryPort, err)
	}
	host, _ := os.Hostname()
	started := time.Now().Format(time.RFC3339)

	// Limits against use as an amplifier: one reply per 500 ms per
	// sender, at most 20 per second overall.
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
	return fmt.Sprintf("active (UDP %d)", discoveryPort)
}
