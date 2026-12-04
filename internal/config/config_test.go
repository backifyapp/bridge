package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSaveLoadRoundtripAndPerms(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sub", "bridge.json")
	in := &Config{APIURL: "https://srv.backify.app", AgentID: "ag1", HMACSecret: "sek", AllowedHosts: []string{"*.svc", "10.0.0.0/8"}}

	if err := Save(p, in); err != nil {
		t.Fatal(err)
	}

	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("perm=%o want 600 (segredo em repouso)", perm)
	}

	out, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(out, in) {
		t.Fatalf("roundtrip diff: %+v vs %+v", out, in)
	}
	if !out.Enrolled() {
		t.Fatal("deveria estar enrolled")
	}
}

func TestEnrolledFalseWhenIncomplete(t *testing.T) {
	if (&Config{AgentID: "x"}).Enrolled() {
		t.Fatal("without a secret it should not be enrolled")
	}
}
