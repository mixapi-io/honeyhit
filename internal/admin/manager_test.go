package admin

import (
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"honeyhit/internal/config"
	"honeyhit/internal/health"
	"honeyhit/internal/store"
)

func managed(t *testing.T) (*env, *Manager) {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(cfg.Database.Path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	hl := health.New()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	manager, err := NewManager(t.Context(), cfg, db, hl, logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	srv := httptest.NewServer((&Server{Store: db, Health: hl, Manager: manager, Logger: logger}).Handler())
	t.Cleanup(srv.Close)
	return &env{srv: srv, store: db}, manager
}

func initApp(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	if err := os.WriteFile("app.yaml", []byte("admin: {}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("admin.token", []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
}

func reserve(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln
}

func serviceBody(addr string, enabled bool) string {
	return fmt.Sprintf(`{"listen":%q,"enabled":%t,"advertised_hosts":["one.example","2001:db8::2"]}`, addr, enabled)
}

func checkPort(t *testing.T, addr string, open bool) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if c != nil {
		c.Close()
	}
	if (err == nil) != open {
		t.Fatalf("expected %s open=%t, got %v", addr, open, err)
	}
}

func TestLiveServices(t *testing.T) {
	initApp(t)
	e, m := managed(t)
	const url = "/api/v1/settings/services/"
	for _, tc := range []struct{ name, body string }{
		{"http", `{"listen":":0"}`}, {"http", `{"listen":":8080","enabled":true}`},
		{"http", `{"listen":":8080","real_ip_from":["bad"]}`}, {"http", `{"listen":":8080","unknown":true}`},
		{"ssh", `{"listen":":2222","advertised_hosts":["ssh.example:22"]}`},
	} {
		if code, body := e.do(t, "PUT", url+tc.name, tc.body, true); code != 400 {
			t.Fatal(code, body)
		}
	}
	for _, name := range []string{"http", "ssh"} {
		free, busy := reserve(t), reserve(t)
		addr, second := free.Addr().String(), busy.Addr().String()
		free.Close()
		put := func(listen string, enable bool, want int) {
			t.Helper()
			code, result := e.do(t, "PUT", url+name, serviceBody(listen, enable), true)
			if code != want || code == 200 && result["running"] != enable {
				t.Fatalf("%s %s: %d %v", name, listen, code, result)
			}
		}
		put(addr, false, 200)
		checkPort(t, addr, false)
		put(addr, true, 200)
		checkPort(t, addr, true)
		put(second, true, 409)
		checkPort(t, addr, true)
		info := m.surfaces()
		if name == "http" && (len(info.HTTP.BaseURLs) != 2 || info.HTTP.BaseURLs[1] != "https://[2001:db8::2]") {
			t.Fatal(info)
		}
		if name == "ssh" && (info.SSH.Host != "one.example" || !strings.HasSuffix(addr, fmt.Sprintf(":%d", info.SSH.Port))) {
			t.Fatal(info)
		}
		busy.Close()
		put(second, true, 200)
		checkPort(t, addr, false)
		checkPort(t, second, true)
		put(second, false, 200)
		checkPort(t, second, false)
		if got := m.surfaces(); len(got.HTTP.BaseURLs) != 0 || got.SSH.Port != 0 {
			t.Fatal(got)
		}
	}
	if code, body := e.do(t, "GET", "/api/v1/healthz", "", false); code != 200 {
		t.Fatal(code, body)
	}
}

func TestLegacyImportAndRestart(t *testing.T) {
	t.Chdir(t.TempDir())
	occupied := reserve(t)
	addr := occupied.Addr().String()
	legacy := fmt.Sprintf("admin: {token: '%s'}\nbaits: {http: {listen: '%s', advertised_hosts: [old.example]}}", token, addr)
	if err := os.WriteFile("config.yml", []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	e, m := managed(t)
	if code, body := e.do(t, "GET", "/api/v1/healthz", "", false); code != 503 || len(m.surfaces().HTTP.BaseURLs) != 0 {
		t.Fatal(code, body)
	}
	if code, body := e.do(t, "GET", "/api/v1/settings", "", true); code != 200 || body["http"].(map[string]any)["error"] == nil {
		t.Fatal(code, body)
	}
	occupied.Close()
	if code, body := e.do(t, "PUT", "/api/v1/settings/services/http", serviceBody(addr, true), true); code != 200 {
		t.Fatal(code, body)
	}
	if code, body := e.do(t, "GET", "/api/v1/healthz", "", false); code != 200 {
		t.Fatal(code, body)
	}
	e.srv.Close()
	m.Close()
	e.store.Close()
	for i := range 2 {
		if i == 1 {
			if err := os.WriteFile("app.yaml", []byte("database: {path: ./honeyhit.db}"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		e, m = managed(t)
		checkPort(t, addr, true)
		if urls := m.surfaces().HTTP.BaseURLs; len(urls) != 2 || urls[0] != "https://one.example" {
			t.Fatalf("settings overwritten on restart: %v", urls)
		}
		e.srv.Close()
		m.Close()
		e.store.Close()
	}
}

func TestWebAndAccessControl(t *testing.T) {
	initApp(t)
	e, m := managed(t)
	for _, path := range []string{"/", "/login.js", "/app.css"} {
		res, err := e.srv.Client().Get(e.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != 200 || len(data) == 0 || strings.Contains(string(data), token) {
			t.Fatal(path, err)
		}
	}
	const api = "/api/v1/settings"
	for _, path := range []string{"/services/http", "/allow", "/token"} {
		if code, _ := e.do(t, "PUT", api+path, "{}", false); code != 401 {
			t.Fatal(path, code)
		}
	}
	if code, body := e.do(t, "GET", api, "", false); code != 401 {
		t.Fatal(code, body)
	}
	for _, allow := range []string{`[]`, `["invalid"]`, `["192.0.2.2"]`} {
		if code, body := e.do(t, "PUT", api+"/allow", `{"allow":`+allow+"}", true); code != 400 {
			t.Fatal(code, body)
		}
	}
	if code, body := e.do(t, "PUT", api+"/allow", `{"allow":["127.0.0.1","::1"]}`, true); code != 200 {
		t.Fatal(code, body)
	}
	if !allowedRemote("[::1]:443", m.access.Load().prefixes) {
		t.Fatal("new IP not allowed")
	}
	if code, _ := e.do(t, "PUT", api+"/token", `{"token":"short"}`, true); code != 400 {
		t.Fatal(code)
	}
	next := strings.Repeat("b", 40)
	if code, body := e.do(t, "PUT", api+"/token", `{"token":"`+next+`"}`, true); code != 200 {
		t.Fatal(code, body)
	}
	if code, _ := e.do(t, "GET", api, "", true); code != 401 {
		t.Fatal("old token still valid")
	}
	req, _ := http.NewRequestWithContext(t.Context(), "GET", e.srv.URL+api, nil)
	req.Header.Set("Authorization", "Bearer "+next)
	res, err := e.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != 200 || strings.Contains(string(data), next) {
		t.Fatal("unexpected settings response")
	}
	if got, err := config.AdminToken(""); err != nil || got != next {
		t.Fatal("token not persisted", err)
	}
}

func TestDefaultAccessAndSavedAllowlist(t *testing.T) {
	initApp(t)
	e, m := managed(t)
	check := func(want int) {
		t.Helper()
		for _, remote := range []string{"192.0.2.12:3210", "[2001:db8::12]:3210"} {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/settings", nil)
			req.RemoteAddr = remote
			w := httptest.NewRecorder()
			e.srv.Config.Handler.ServeHTTP(w, req)
			if w.Code != want {
				t.Fatalf("%s: got %d, want %d", remote, w.Code, want)
			}
		}
	}
	// Both address families reach token authentication by default.
	check(http.StatusUnauthorized)
	if code, body := e.do(t, "PUT", "/api/v1/settings/allow", `{"allow":["127.0.0.1"]}`, true); code != 200 {
		t.Fatal(code, body)
	}
	check(http.StatusForbidden)
	e.srv.Close()
	m.Close()
	e.store.Close()
	e, _ = managed(t)
	check(http.StatusForbidden)
}
