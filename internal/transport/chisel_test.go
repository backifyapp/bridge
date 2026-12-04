package transport

import (
	"strings"
	"testing"

	"github.com/jpillora/chisel/share/settings"

	"github.com/backifyapp/bridge/internal/api"
	"github.com/backifyapp/bridge/internal/sign"
)

func TestBuildRemotesFormatsAndSkips(t *testing.T) {
	got, refused := buildRemotes([]api.Service{
		{Type: "POSTGRES", LocalPort: 5432, RemotePort: 40001},
		{Type: "SSH", LocalPort: 22, RemotePort: 0},      // no bind assigned → skipped
		{Type: "REDIS", LocalPort: 0, RemotePort: 40002}, // sem porta local → ignorado
	}, nil)
	if len(got) != 1 || len(refused) != 0 {
		t.Fatalf("esperava 1 remote, veio %d: %v (recusados %v)", len(got), got, refused)
	}
	const want = "R:0.0.0.0:40001:127.0.0.1:5432"
	if got[0] != want {
		t.Fatalf("remote=%q want=%q", got[0], want)
	}
}

// backify#166: a service may point to another host of the Bridge's network,
// but only one the operator allowed locally. Without an allowlist the Bridge
// keeps the pre-0.7.0 behaviour: this machine only.
func TestBuildRemotesHostNeedsLocalAllowlist(t *testing.T) {
	svcs := []api.Service{
		{Type: "POSTGRES", LocalPort: 5432, RemotePort: 40001, Host: "localhost"},
		{Type: "POSTGRES", LocalPort: 5432, RemotePort: 40002, Host: "pg-a.app.svc.cluster.local"},
		{Type: "MARIADB", LocalPort: 3306, RemotePort: 40003, Host: "10.0.0.7"},
		{Type: "DOCKER", LocalPort: 9099, RemotePort: 40004, Host: "10.0.0.7"},
	}
	got, refused := buildRemotes(svcs, nil)
	want := []string{"R:0.0.0.0:40001:127.0.0.1:5432", "R:0.0.0.0:40004:127.0.0.1:9099"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("sem allowlist: remotes=%v want=%v", got, want)
	}
	if strings.Join(refused, ",") != "pg-a.app.svc.cluster.local:5432,10.0.0.7:3306" {
		t.Fatalf("refused=%v", refused)
	}

	allow, err := ParseAllowlist([]string{"*.svc.cluster.local", "10.0.0.0/24"})
	if err != nil {
		t.Fatal(err)
	}
	got, refused = buildRemotes(svcs, allow)
	want = []string{
		"R:0.0.0.0:40001:127.0.0.1:5432",
		"R:0.0.0.0:40002:pg-a.app.svc.cluster.local:5432",
		"R:0.0.0.0:40003:10.0.0.7:3306",
		"R:0.0.0.0:40004:127.0.0.1:9099", // the Docker helper is always local
	}
	if strings.Join(got, ",") != strings.Join(want, ",") || len(refused) != 0 {
		t.Fatalf("com allowlist: remotes=%v refused=%v", got, refused)
	}
}

func TestHostAllowlist(t *testing.T) {
	a, err := ParseAllowlist([]string{"DB.internal", "*.app.svc", "10.1.0.0/16", " "})
	if err != nil {
		t.Fatal(err)
	}
	yes := []string{"localhost", "127.0.0.1", "", "db.internal", "pg.app.svc", "x.pg.app.svc", "10.1.2.3"}
	no := []string{"app.svc", "db.internal.evil", "10.2.0.1", "evil.com", "pg.app.svc.evil", "169.254.169.254"}
	for _, h := range yes {
		if !a.Allows(h) {
			t.Errorf("Allows(%q) = false, want true", h)
		}
	}
	for _, h := range no {
		if a.Allows(h) {
			t.Errorf("Allows(%q) = true, want false", h)
		}
	}
	// A CIDR never matches a DNS name (no lookup).
	b, _ := ParseAllowlist([]string{"0.0.0.0/0"})
	if b.Allows("evil.com") {
		t.Error("CIDR casou com nome DNS")
	}
	for _, bad := range []string{"*", "10.0.0.0/33", "*.", "a b", "-x.com"} {
		if _, err := ParseAllowlist([]string{bad}); err == nil {
			t.Errorf("ParseAllowlist(%q) aceitou", bad)
		}
	}
	var nilList *HostAllowlist
	if nilList.Allows("db.internal") || !nilList.Allows("localhost") || !nilList.Empty() {
		t.Error("allowlist nil deve permitir só a máquina local")
	}
}

func TestAllowlistFromEnv(t *testing.T) {
	t.Setenv(AllowedHostsEnv, "pg.internal, *.svc")
	a, err := AllowlistFromEnv([]string{"10.0.0.5"})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"pg.internal", "x.svc", "10.0.0.5"} {
		if !a.Allows(h) {
			t.Errorf("Allows(%q) = false", h)
		}
	}
}

// A half-set CHISEL_TUNNEL_SERVER on the control plane used to reach the chisel
// client as "wss://", which only failed there with "address wss::80: too many
// colons in address" — after retrying forever. Reject it up front.
func TestValidateServer(t *testing.T) {
	valid := []string{
		"https://tunnel.backify.app",
		"wss://tunnel.backify.app:443",
		"https://tunnel.backify.app",
		"tunnel.backify.app:8080",
		"chisel:8080",
	}
	for _, s := range valid {
		if err := validateServer(s); err != nil {
			t.Errorf("validateServer(%q) = %v, want nil", s, err)
		}
	}
	invalid := []string{"https://", "://"}
	for _, s := range invalid {
		if err := validateServer(s); err == nil {
			t.Errorf("validateServer(%q) = nil, want error", s)
		}
	}
}

// Regression: chisel applies its default scheme with HasPrefix(server, "http"),
// so it does not recognise "wss://host" as a URL at all — it prepends its own
// scheme and ends up dialing "wss::80" forever. The control plane published
// wss:// (that is what the docs said), so normalise it here.
func TestNormalizeServer(t *testing.T) {
	cases := map[string]string{
		"wss://tunnel.backify.app":   "https://tunnel.backify.app",
		"ws://chisel:8080":           "http://chisel:8080",
		"https://tunnel.backify.app": "https://tunnel.backify.app",
		"http://chisel:8080":         "http://chisel:8080",
		"chisel:8080":                "chisel:8080",
	}
	for in, want := range cases {
		if got := normalizeServer(in); got != want {
			t.Errorf("normalizeServer(%q) = %q, want %q", in, got, want)
		}
	}
}

// users.json on the chisel-server holds the password in clear. It must be the
// key derived for the tunnel, never the enroll secret (which used to sign the
// API and Docker helper calls too).
func TestChiselAuthUsesTheDerivedPassword(t *testing.T) {
	tr := NewChisel("agent-1", "chave-hmac-do-agent-de-teste", nil)
	const want = "agent-1:4946d480dabb80c77898bc6ec0a0eacc0048429414070fa2bd4db5d058b44ab8"
	if got := tr.authString(); got != want {
		t.Fatalf("auth=%q want=%q", got, want)
	}
	if tr.password == "chave-hmac-do-agent-de-teste" || tr.password != sign.ChiselPassword("chave-hmac-do-agent-de-teste") {
		t.Fatal("the transport kept the enroll secret")
	}
}

// The chisel client must parse the remote with a DNS target into the right
// host and port (it splits on ":").
func TestRemoteWithHostParsesInChisel(t *testing.T) {
	r, err := settings.DecodeRemote("R:0.0.0.0:40002:pg-a.app.svc.cluster.local:5432")
	if err != nil {
		t.Fatal(err)
	}
	if !r.Reverse || r.RemoteHost != "pg-a.app.svc.cluster.local" || r.RemotePort != "5432" || r.LocalPort != "40002" {
		t.Fatalf("decodificou errado: %+v", r)
	}
}
