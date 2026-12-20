package config

import (
	"errors"
	"net/netip"
	"os"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, data string) {
	t.Helper()
	if err := os.WriteFile("config.yml", []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestConfigFileRequired(t *testing.T) {
	t.Chdir(t.TempDir())
	if _, err := Load(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing config.yml: %v", err)
	}
}

func TestDefaults(t *testing.T) {
	t.Chdir(t.TempDir())
	writeConfig(t, "admin_token: "+strings.Repeat("x", 32)+"\nadmin_allow_cidrs: [127.0.0.1]\n")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.DBPath != "/data/honeyhit.db" || c.SSHListen != ":22" || c.HTTPListen != "127.0.0.1:8080" || c.AdminListen != ":8443" {
		t.Fatal("unexpected default path or listener")
	}
	if c.PublicSSHHost != "" || len(c.PublicHosts) != 0 {
		t.Fatal("unconfigured bait listeners should be disabled")
	}
	if len(c.Trusted) != 2 || !c.Trusted[0].Contains(netip.MustParseAddr("127.0.0.1")) || !c.Trusted[1].Contains(netip.IPv6Loopback()) {
		t.Fatalf("default trusted proxies: %v", c.Trusted)
	}
}

func TestExampleConfig(t *testing.T) {
	data, err := os.ReadFile("../../config.example.yml")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	writeConfig(t, string(data))
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.AdminListen != "127.0.0.1:8443" || len(c.AdminAllow) != 1 || c.AdminAllow[0].String() != "127.0.0.1/32" {
		t.Fatal("example should restrict management to localhost")
	}
	if c.DBPath != "./honeyhit.db" || len(c.PublicHosts) != 1 || c.PublicHosts[0] != "localhost" || c.PublicSSHHost != "" {
		t.Fatal("unexpected example settings")
	}
	if len(c.AdminToken) != 64 {
		t.Fatal("expected an automatically generated token")
	}
	info, err := os.Stat("admin.token")
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("admin.token permissions: %o", info.Mode().Perm())
	}
	saved, err := os.ReadFile("admin.token")
	if err != nil || strings.TrimSpace(string(saved)) != c.AdminToken {
		t.Fatalf("reading generated token: %v", err)
	}

	writeConfig(t, "admin_allow_cidrs: [127.0.0.1]\n")
	reloaded, err := Load()
	if err != nil || reloaded.AdminToken != c.AdminToken {
		t.Fatalf("expected to reuse admin.token when admin_token is omitted: %v", err)
	}
}

func TestExistingTokenFile(t *testing.T) {
	t.Chdir(t.TempDir())
	writeConfig(t, "admin_allow_cidrs: [127.0.0.1]\n")
	if err := os.WriteFile("admin.token", []byte("truncated"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "admin.token") {
		t.Fatalf("expected an error for a corrupt token file: %v", err)
	}
	if err := os.WriteFile("admin.token", []byte(strings.Repeat("a", 64)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod("admin.token", 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "chmod") {
		t.Fatalf("expected an error for a public token file: %v", err)
	}

	token := strings.Repeat("b", 32)
	writeConfig(t, "admin_token: "+token+"\nadmin_allow_cidrs: [127.0.0.1]\n")
	c, err := Load()
	if err != nil || c.AdminToken != token {
		t.Fatalf("explicit admin_token should take precedence: %v", err)
	}
}

func TestInvalidConfig(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tc := range []struct{ data, want string }{
		{"admin_token: [", "parse config.yml"},
		{"admin_token: short\nadmin_allow_cidrs: [127.0.0.1]", "admin_token"},
		{"admin_token: " + strings.Repeat("x", 32), "admin_allow_cidrs"},
		{"admin_allow_cidrs: [invalid]", "invalid entry"},
	} {
		writeConfig(t, tc.data)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("expected %q, got %v", tc.want, err)
		}
	}
	if _, err := os.Stat("admin.token"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid config should not create admin.token: %v", err)
	}
}
