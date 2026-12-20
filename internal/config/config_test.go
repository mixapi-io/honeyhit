package config

import (
	"errors"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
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

func TestLegacyDefaults(t *testing.T) {
	t.Chdir(t.TempDir())
	writeConfig(t, "admin_token: "+strings.Repeat("x", 32)+"\nadmin_allow_cidrs: [127.0.0.1]\n")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Database.Path != "/data/honeyhit.db" || c.Baits.SSH.Listen != ":22" || c.Baits.HTTP.Listen != "127.0.0.1:8080" || c.Admin.Listen != ":8443" {
		t.Fatal("unexpected default path or listener")
	}
	if len(c.Baits.SSH.AdvertisedHosts) != 0 || len(c.Baits.HTTP.AdvertisedHosts) != 0 {
		t.Fatal("unconfigured bait listeners should be disabled")
	}
	if len(c.RealIPFrom) != 2 || !c.RealIPFrom[0].Contains(netip.MustParseAddr("127.0.0.1")) || !c.RealIPFrom[1].Contains(netip.IPv6Loopback()) {
		t.Fatalf("default trusted proxies: %v", c.RealIPFrom)
	}
}

func TestNestedConfig(t *testing.T) {
	t.Chdir(t.TempDir())
	writeConfig(t, `
database:
  path: ./test.db
admin:
  listen: "10.0.0.1:8443"
  allow: [10.0.0.2, "2001:db8::/64"]
  token: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
baits:
  http:
    listen: "10.0.0.1:8081"
    advertised_hosts: [api.example.com, cdn.example.com]
    real_ip_from: [10.0.0.3, "192.0.2.0/24"]
  ssh:
    listen: ":2222"
    advertised_hosts: [ssh.example.com, 203.0.113.10, "2001:db8::1"]
`)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Database.Path != "./test.db" || c.Admin.Listen != "10.0.0.1:8443" || c.Admin.Token != strings.Repeat("a", 32) {
		t.Fatal("unexpected database or admin settings")
	}
	if !slices.Equal(c.AdminAllow, []netip.Prefix{netip.MustParsePrefix("10.0.0.2/32"), netip.MustParsePrefix("2001:db8::/64")}) ||
		!slices.Equal(c.RealIPFrom, []netip.Prefix{netip.MustParsePrefix("10.0.0.3/32"), netip.MustParsePrefix("192.0.2.0/24")}) {
		t.Fatalf("allow %v, real_ip_from %v", c.AdminAllow, c.RealIPFrom)
	}
	web, ssh := c.Baits.HTTP, c.Baits.SSH
	if web.Listen != "10.0.0.1:8081" || !slices.Equal(web.AdvertisedHosts, []string{"api.example.com", "cdn.example.com"}) ||
		ssh.Listen != ":2222" || !slices.Equal(ssh.AdvertisedHosts, []string{"ssh.example.com", "203.0.113.10", "2001:db8::1"}) {
		t.Fatalf("unexpected baits: %+v", c.Baits)
	}
}

func TestLegacyMigration(t *testing.T) {
	t.Chdir(t.TempDir())
	writeConfig(t, `
db_path: ./old.db
admin_listen: "10.0.0.1:8443"
admin_allow_cidrs: [10.0.0.2]
admin_token: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
public_hosts: [api.example.com]
http_listen: "10.0.0.1:8081"
trusted_proxies: [10.0.0.3]
public_ssh_host: ssh.example.com
ssh_listen: ":2222"
`)
	old, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	writeConfig(t, `
database: {path: ./old.db}
admin:
  listen: "10.0.0.1:8443"
  allow: [10.0.0.2]
  token: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
baits:
  http:
    advertised_hosts: [api.example.com]
    listen: "10.0.0.1:8081"
    real_ip_from: [10.0.0.3]
  ssh:
    advertised_hosts: [ssh.example.com]
    listen: ":2222"
`)
	current, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(old, current) {
		t.Fatal("migrating an explicit configuration changed its settings")
	}
}

func TestDisabledBaits(t *testing.T) {
	t.Chdir(t.TempDir())
	writeConfig(t, "baits: {http: {advertised_hosts: [], real_ip_from: []}}")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Baits.HTTP.AdvertisedHosts) != 0 || len(c.Baits.SSH.AdvertisedHosts) != 0 {
		t.Fatal("expected both baits disabled")
	}
	if len(c.RealIPFrom) != 2 || c.Baits.HTTP.Listen != "127.0.0.1:8080" || c.Baits.SSH.Listen != ":22" {
		t.Fatal("unexpected HTTP or SSH defaults")
	}
}

func TestExampleConfig(t *testing.T) {
	data, err := os.ReadFile("../../app.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	if err := os.WriteFile("app.yaml", data, 0600); err != nil {
		t.Fatal(err)
	}
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Admin.Listen != "0.0.0.0:8443" {
		t.Fatalf("unexpected example listen address: %s", c.Admin.Listen)
	}
	if !slices.Equal(c.AdminAllow, []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0"), netip.MustParsePrefix("::/0")}) {
		t.Fatalf("expected all IPv4 and IPv6 sources, got %v", c.AdminAllow)
	}
	if c.Database.Path != "./honeyhit.db" || len(c.Baits.HTTP.AdvertisedHosts) != 0 || len(c.Baits.SSH.AdvertisedHosts) != 0 {
		t.Fatal("unexpected example settings")
	}
	if len(c.Admin.Token) != 64 {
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
	if err != nil || strings.TrimSpace(string(saved)) != c.Admin.Token {
		t.Fatalf("reading generated token: %v", err)
	}

	reloaded, err := Load()
	if err != nil || reloaded.Admin.Token != c.Admin.Token {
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
	if err != nil || c.Admin.Token != token {
		t.Fatalf("explicit admin_token should take precedence: %v", err)
	}
}

func TestInvalidConfig(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tc := range []struct{ data, want string }{
		{"admin_token: [", "parse config.yml"},
		{"admin: {token: short}", "admin.token"},
		{"admin: {allow: []}", "admin.allow"},
		{"admin: {allow: [invalid]}", "admin.allow"},
		{"admin: {listen: invalid}", "admin.listen"},
		{"baits: {ssh: {advertised_hosts: [ok, 'ssh.example:22']}}", "baits.ssh.advertised_hosts[1]"},
		{"baits: {http: {advertised_hosts: ['https://host']}}", "baits.http.advertised_hosts"},
		{"baits: {http: {real_ip_from: [bad]}}", "baits.http.real_ip_from"},
		{"baits: {http: {advertised_host: [typo]}}", "advertised_host"},
		{"baits: {ssh: {advertised_hosts: example.com}}", "cannot unmarshal"},
		{"baits: {}\nadmin_allow_cidrs: [127.0.0.1]", "cannot mix"},
		{"baits: {}\n---\nadmin: {}", "single YAML document"},
		{"admin_token: short\nadmin_allow_cidrs: [127.0.0.1]", "admin_token"},
		{"admin_allow_cidrs: []", "admin.allow"},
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

func TestAppOnlyAcceptsBootstrapSettings(t *testing.T) {
	t.Chdir(t.TempDir())
	writeConfig(t, "admin: {token: invalid}")
	for _, input := range []string{
		"admin: {token: invalid}", "admin: {allow: [invalid]}", "admin: {allow: []}",
		"baits: {}", "db_path: ./legacy.db", "database: {}\n---\nadmin: {}",
		"admin: {listen: '127.0.0.1:65536'}",
	} {
		if err := os.WriteFile("app.yaml", []byte(input), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "app.yaml") {
			t.Errorf("%s: %v", input, err)
		}
	}
	if err := os.WriteFile("app.yaml", []byte("admin: {listen: '127.0.0.1:18080'}\ndatabase: {path: ./new.db}"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Admin.Listen != "127.0.0.1:18080" || cfg.Database.Path != "./new.db" {
		t.Fatal("app.yaml should take priority")
	}
}

func TestAdminAllowDefaults(t *testing.T) {
	for _, tc := range []struct {
		file, data string
		want       []string
	}{
		{"app.yaml", "database: {}", []string{"0.0.0.0/0", "::/0"}},
		{"app.yaml", "admin: {allow: [192.0.2.1]}", []string{"192.0.2.1"}},
		{"config.yml", "admin: {}", []string{"0.0.0.0/0", "::/0"}},
		{"config.yml", "admin_listen: ':8443'", []string{"0.0.0.0/0", "::/0"}},
	} {
		t.Run(tc.data, func(t *testing.T) {
			t.Chdir(t.TempDir())
			if err := os.WriteFile(tc.file, []byte(tc.data), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load()
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(cfg.Admin.Allow, tc.want) {
				t.Fatalf("got %v, want %v", cfg.Admin.Allow, tc.want)
			}
		})
	}
}

func TestAppConsoleCredentials(t *testing.T) {
	for _, input := range []string{"password: example", "username: admin, password: '  '", "username: admin, password_hash: unsupported", "username: owner, password: " + strings.Repeat("x", 73)} {
		if _, err := decodeApp([]byte("admin: {" + input + "}")); err == nil {
			t.Fatal("unexpected success")
		}
	}
	c, err := decodeApp([]byte("admin: {username: owner, password: '012345'}"))
	if err != nil || c.WebUsername != "owner" || bcrypt.CompareHashAndPassword(c.WebPasswordHash, []byte("012345")) != nil {
		t.Fatal("password config", err)
	}
}
