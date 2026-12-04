package transport

import (
	"fmt"
	"net"
	"os"
	"strings"
)

// AllowedHostsEnv lists extra destination hosts (comma-separated), on top of
// allowedHosts in the config file. Handy in a container, where the config file
// is written by enroll.
const AllowedHostsEnv = "BACKIFY_BRIDGE_ALLOWED_HOSTS"

// HostAllowlist is the operator's local list of hosts, other than this machine,
// that the Bridge may forward to (backify#166). Backify decides WHICH services
// to expose; this list caps WHERE they can point, so a compromised or mistaken
// control plane can not turn the Bridge into a scanner of the customer's network.
//
// Entries:
//   - an exact name or IPv4 ("db.internal", "10.0.0.5");
//   - a suffix wildcard ("*.svc.cluster.local", "*.app.svc") — matches names
//     that END with it, never the bare suffix itself;
//   - a CIDR ("10.0.0.0/8") — matches IP literals only, never a DNS name (no
//     lookup: what a name resolves to can change after the check).
//
// The local machine (127.0.0.1 / localhost) is always allowed and needs no entry.
type HostAllowlist struct {
	exact    map[string]bool
	suffixes []string
	nets     []*net.IPNet
}

// ParseAllowlist builds the list. An invalid entry is an error: a typo must not
// silently allow less (or more) than the operator meant.
func ParseAllowlist(entries []string) (*HostAllowlist, error) {
	a := &HostAllowlist{exact: map[string]bool{}}
	for _, raw := range entries {
		e := strings.ToLower(strings.TrimSpace(raw))
		switch {
		case e == "":
			continue
		case strings.Contains(e, "/"):
			_, n, err := net.ParseCIDR(e)
			if err != nil {
				return nil, fmt.Errorf("allowed host %q: invalid CIDR: %w", raw, err)
			}
			a.nets = append(a.nets, n)
		case strings.HasPrefix(e, "*."):
			suffix := e[1:] // ".svc.cluster.local"
			if !validHostName(suffix[1:]) {
				return nil, fmt.Errorf("allowed host %q: invalid wildcard", raw)
			}
			a.suffixes = append(a.suffixes, suffix)
		case e == "*":
			return nil, fmt.Errorf("allowed host %q: a bare * is not accepted; list the hosts, a *.suffix or a CIDR", raw)
		default:
			if net.ParseIP(e) == nil && !validHostName(e) {
				return nil, fmt.Errorf("allowed host %q: not a host name, IPv4, *.suffix or CIDR", raw)
			}
			a.exact[e] = true
		}
	}
	return a, nil
}

// AllowlistFromEnv merges the config entries with AllowedHostsEnv.
func AllowlistFromEnv(fromConfig []string) (*HostAllowlist, error) {
	entries := append([]string{}, fromConfig...)
	if env := os.Getenv(AllowedHostsEnv); env != "" {
		entries = append(entries, strings.Split(env, ",")...)
	}
	return ParseAllowlist(entries)
}

// IsLocalHost reports whether host is this machine (or empty, the default).
func IsLocalHost(host string) bool {
	switch strings.ToLower(strings.TrimSpace(host)) {
	case "", "localhost", "127.0.0.1", "::1", "[::1]", "0.0.0.0":
		return true
	}
	return false
}

// Allows reports whether the Bridge may forward to host.
func (a *HostAllowlist) Allows(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if IsLocalHost(h) {
		return true
	}
	if a == nil {
		return false
	}
	if a.exact[h] {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		for _, n := range a.nets {
			if n.Contains(ip) {
				return true
			}
		}
		return false
	}
	for _, s := range a.suffixes {
		if strings.HasSuffix(h, s) && len(h) > len(s) {
			return true
		}
	}
	return false
}

// Empty reports whether only the local machine is allowed.
func (a *HostAllowlist) Empty() bool {
	return a == nil || (len(a.exact) == 0 && len(a.suffixes) == 0 && len(a.nets) == 0)
}

func validHostName(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	for _, label := range strings.Split(h, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}
