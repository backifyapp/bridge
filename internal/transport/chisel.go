package transport

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"strings"
	"sync"
	"time"

	chclient "github.com/jpillora/chisel/client"

	"github.com/backifyapp/bridge/internal/api"
	"github.com/backifyapp/bridge/internal/sign"
)

// ChiselTransport keeps a Chisel client (TCP over HTTPS, SSH crypto) that opens
// reverse tunnels: Backify's chisel-server can then reach the customer's local
// services. The connection config (server/fingerprint) arrives in the heartbeat
// and may rotate. Auth is agentID:ChiselPassword(secret): the password is a key
// derived for this channel only (sign.ChiselPassword), because the chisel-server
// keeps it in clear in its users.json. Up to 0.4.0 that file held the enroll
// secret itself, which also signed the API and Docker helper calls.
type ChiselTransport struct {
	agentID  string
	password string // sign.ChiselPassword(secret), never the secret itself
	allow    *HostAllowlist

	mu      sync.Mutex
	client  *chclient.Client
	current string // current server+fingerprint+remotes (detects changes)
}

// NewChisel creates the transport with the agent identity (for tunnel auth).
// secret is the enroll secret; only the derived chisel password is kept. allow
// is the local list of other hosts the services may point to (nil: only this
// machine).
func NewChisel(agentID, secret string, allow *HostAllowlist) *ChiselTransport {
	return &ChiselTransport{agentID: agentID, password: sign.ChiselPassword(secret), allow: allow}
}

// authString is what chisel sends as the tunnel credential.
func (t *ChiselTransport) authString() string { return t.agentID + ":" + t.password }

// buildRemotes translates the authorized services into Chisel reverse remotes:
//
//	R:<bind on server>:<target host>:<target port>
//
// The bind (RemotePort) is assigned by the control plane; the worker connects to
// it. The target is the service host (backify#166) — 127.0.0.1 when the service
// names none — and only if the local allowlist lets the Bridge reach it.
// Services without an assigned port are skipped; services whose host is not
// allowed are returned in refused, so the caller can say why.
func buildRemotes(services []api.Service, allow *HostAllowlist) (remotes, refused []string) {
	remotes = make([]string, 0, len(services))
	for _, s := range services {
		if s.RemotePort == 0 || s.LocalPort == 0 {
			continue
		}
		host := "127.0.0.1"
		// The Docker helper always listens on this machine (agent.go).
		if s.Type != "DOCKER" && !IsLocalHost(s.Host) {
			if !allow.Allows(s.Host) {
				refused = append(refused, fmt.Sprintf("%s:%d", s.Host, s.LocalPort))
				continue
			}
			host = strings.ToLower(strings.TrimSpace(s.Host))
		}
		// Bind on 0.0.0.0 on the chisel-server (not loopback) — otherwise the reverse
		// port is unreachable outside the container (worker / published ports).
		remotes = append(remotes, fmt.Sprintf("R:0.0.0.0:%d:%s:%d", s.RemotePort, host, s.LocalPort))
	}
	return remotes, refused
}

// normalizeServer converts the websocket spellings to the http ones the chisel
// client expects.
//
// Chisel decides whether the address already has a scheme with
// `strings.HasPrefix(server, "http")` — not by looking for "://". So a perfectly
// valid "wss://host" is not recognised as a URL: chisel prepends its default
// scheme, producing "http://wss://host", which parses into host "wss:" and dials
// "wss::80" ("too many colons in address") forever. Chisel swaps http→ws itself,
// so https:// is what actually yields a wss:// connection.
func normalizeServer(server string) string {
	if rest, ok := strings.CutPrefix(server, "wss://"); ok {
		return "https://" + rest
	}
	if rest, ok := strings.CutPrefix(server, "ws://"); ok {
		return "http://" + rest
	}
	return server
}

// validateServer rejects addresses that would only blow up inside the chisel
// client — most importantly a scheme with no host ("https://"), which the control
// plane can hand out when its own env var is half-set.
func validateServer(server string) error {
	s := server
	if !strings.Contains(s, "://") {
		s = "https://" + s // chisel accepts a bare host:port
	}
	u, err := url.Parse(s)
	if err != nil {
		return err
	}
	if u.Hostname() == "" {
		return fmt.Errorf("no host")
	}
	return nil
}

// Sync (re)connects the Chisel client when the config changes; otherwise it's a no-op.
func (t *ChiselTransport) Sync(ctx context.Context, cfg *api.AgentConfig) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	remotes, refused := buildRemotes(cfg.Services, t.allow)
	key := cfg.Tunnel.Server + "|" + cfg.Tunnel.Fingerprint + "|" + strings.Join(remotes, ",") + "|" + strings.Join(refused, ",")
	if key == t.current && t.client != nil {
		return nil // nada mudou
	}
	if len(refused) > 0 && key != t.current {
		log.Printf("[tunnel] NOT exposing %s: host not in the local allowlist (allowedHosts in the config or %s)",
			strings.Join(refused, ", "), AllowedHostsEnv)
	}

	// Chisel can't swap remotes live — restart the client with the new config.
	if t.client != nil {
		_ = t.client.Close()
		t.client = nil
	}
	// While idle, key stays equal but client is nil, so Sync re-runs on every
	// heartbeat — only log when something actually changed, not every 30s.
	changed := key != t.current
	t.current = key

	// No server given, or nothing authorized yet: wait for the next heartbeat.
	// This used to be silent, which made a misconfigured control plane look
	// exactly like a healthy idle agent — say what is missing.
	if cfg.Tunnel.Server == "" {
		if changed {
			log.Printf("[tunnel] idle: the control plane sent no tunnel address (check CHISEL_TUNNEL_SERVER on the API)")
		}
		return nil
	}
	if len(remotes) == 0 {
		if changed {
			log.Printf("[tunnel] idle: no service has a remote port assigned yet (%d authorized)", len(cfg.Services))
		}
		return nil
	}
	// A malformed address fails deep inside the chisel client with a cryptic
	// message ("address wss::80: too many colons"). Catch it here instead.
	server := normalizeServer(cfg.Tunnel.Server)
	if err := validateServer(server); err != nil {
		return fmt.Errorf("invalid tunnel address %q: %w", cfg.Tunnel.Server, err)
	}
	log.Printf("[tunnel] connecting to %s (%d remotes)", server, len(remotes))

	cl, err := chclient.NewClient(&chclient.Config{
		Server:           server,
		Fingerprint:      cfg.Tunnel.Fingerprint,
		Auth:             t.authString(),
		Remotes:          remotes,
		KeepAlive:        25 * time.Second,
		MaxRetryCount:    -1,
		MaxRetryInterval: 30 * time.Second,
	})
	if err != nil {
		return err
	}
	// Start connects and keeps the tunnel alive in the background (with retry); non-blocking.
	if err := cl.Start(ctx); err != nil {
		return err
	}
	t.client = cl
	return nil
}

// Close tears the tunnel down.
func (t *ChiselTransport) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.client != nil {
		return t.client.Close()
	}
	return nil
}
