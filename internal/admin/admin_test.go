package admin

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"honeyhit/internal/health"
	"honeyhit/internal/model"
	"honeyhit/internal/store"
)

const token = "0123456789abcdef0123456789abcdef"

type env struct {
	srv   *httptest.Server
	store *store.Store
	now   time.Time
}

func newEnv(t *testing.T) *env {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &env{store: st, now: time.Date(2026, 10, 1, 8, 30, 12, 345_000_000, time.UTC)}
	a := &Server{
		Store: st, Health: health.New(), Token: token, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Surfaces: NewSurfaces([]string{"x.example", "2001:db8::10"}, []string{"203.0.113.10", "ssh.example"}, 2222),
		Now:      func() time.Time { return e.now },
	}
	e.srv = httptest.NewServer(a.Handler())
	t.Cleanup(e.srv.Close)
	return e
}

func (e *env) do(t *testing.T, method, path, body string, auth bool) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
	if auth {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("%s %s: content-type %q", method, path, ct)
	}
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("%s %s: decode: %v", method, path, err)
	}
	return resp.StatusCode, out
}

func errCode(m map[string]any) string {
	e, _ := m["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

var tsRE = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$`)

func TestAuth(t *testing.T) {
	e := newEnv(t)
	if code, body := e.do(t, "GET", "/api/v1/info", "", false); code != 401 || errCode(body) != "unauthorized" {
		t.Fatalf("no token: %d %v", code, body)
	}
	req, _ := http.NewRequest("GET", e.srv.URL+"/api/v1/info", nil)
	req.Header.Set("Authorization", "Bearer "+token+"x")
	resp, _ := http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("wrong token: %d", resp.StatusCode)
	}
	if code, body := e.do(t, "GET", "/api/v1/healthz", "", false); code != 200 || body["ok"] != true {
		t.Fatalf("healthz needs no token: %d %v", code, body)
	}
	if code, body := e.do(t, "GET", "/api/v1/nope", "", true); code != 404 || errCode(body) != "not_found" {
		t.Fatalf("unknown path: %d %v", code, body)
	}
}

func TestDisabledSurfaces(t *testing.T) {
	s := NewSurfaces(nil, nil, 22)
	if s.SSH.Host != "" || s.SSH.Port != 0 || s.SSH.Hosts == nil || len(s.SSH.Hosts) != 0 ||
		s.HTTP.BaseURLs == nil || len(s.HTTP.BaseURLs) != 0 {
		t.Fatalf("disabled surfaces: %#v", s)
	}
}

func TestInfo(t *testing.T) {
	e := newEnv(t)
	code, body := e.do(t, "GET", "/api/v1/info", "", true)
	if code != 200 || body["service"] != "honeyhit" || body["now"] != "2026-10-01T08:30:12.345Z" {
		t.Fatalf("info: %d %v", code, body)
	}
	if id, _ := body["instance_id"].(string); len(id) != 8 {
		t.Fatalf("instance_id: %v", body["instance_id"])
	}
	ssh := body["surfaces"].(map[string]any)["ssh"].(map[string]any)
	if ssh["host"] != "203.0.113.10" || ssh["port"] != float64(2222) {
		t.Fatalf("surfaces: %v", body["surfaces"])
	}
	hosts, ok := ssh["hosts"].([]any)
	if !ok || len(hosts) != 2 || hosts[0] != ssh["host"] || hosts[1] != "ssh.example" {
		t.Fatalf("ssh hosts: %v", ssh)
	}
	urls := body["surfaces"].(map[string]any)["http"].(map[string]any)["base_urls"].([]any)
	if len(urls) != 2 || urls[0] != "https://x.example" || urls[1] != "https://[2001:db8::10]" {
		t.Fatalf("http base URLs: %v", urls)
	}
	for _, k := range []string{"baits_total", "hits_total", "unmatched_ssh_attempts_today", "unmatched_http_requests_today", "suppressed_total"} {
		if _, ok := body["counters"].(map[string]any)[k]; !ok {
			t.Errorf("counter %s missing", k)
		}
	}
}

const batch = `{"baits":[
 {"bait_id":"b_A","kind":"ssh_password","value":"Nginx@2026xk7"},
 {"bait_id":"b_B","kind":"api_key","value":"sk-3f9c0123456789abcdef0123456789abcdef0123456789ab"},
 {"bait_id":"b_C","kind":"url_token","value":"q7Hn2xV9cK4mP1sT8wZ3bA"}]}`

func TestRegisterBaits(t *testing.T) {
	e := newEnv(t)
	code, body := e.do(t, "POST", "/api/v1/baits", batch, true)
	if code != 200 {
		t.Fatalf("register: %d %v", code, body)
	}
	baits := body["baits"].([]any)
	first := baits[0].(map[string]any)
	if len(baits) != 3 || first["created"] != true || first["kind"] != "ssh_password" || first["created_at"] != "2026-10-01T08:30:12.345Z" {
		t.Fatalf("register body: %v", body)
	}

	// Idempotent retry later: created=false, created_at unchanged.
	e.now = e.now.Add(time.Hour)
	code, body = e.do(t, "POST", "/api/v1/baits", batch, true)
	first = body["baits"].([]any)[0].(map[string]any)
	if code != 200 || first["created"] != false || first["created_at"] != "2026-10-01T08:30:12.345Z" {
		t.Fatalf("retry: %d %v", code, body)
	}

	// Conflict rolls back the whole batch.
	code, body = e.do(t, "POST", "/api/v1/baits", `{"baits":[
	 {"bait_id":"b_new","kind":"url_token","value":"AAAAAAAAAAAAAAAAAAAAAA"},
	 {"bait_id":"b_A","kind":"ssh_password","value":"Other@2026xk7"}]}`, true)
	if code != 409 || errCode(body) != "bait_conflict" {
		t.Fatalf("conflict: %d %v", code, body)
	}
	if code, _ := e.do(t, "GET", "/api/v1/baits/b_new", "", true); code != 404 {
		t.Fatalf("b_new must not exist after failed batch: %d", code)
	}

	// Value already taken by another bait_id.
	if code, body := e.do(t, "POST", "/api/v1/baits", `{"baits":[{"bait_id":"b_Z","kind":"url_token","value":"q7Hn2xV9cK4mP1sT8wZ3bA"}]}`, true); code != 409 {
		t.Fatalf("value conflict: %d %v", code, body)
	}
	// Duplicated value inside one batch.
	if code, _ := e.do(t, "POST", "/api/v1/baits", `{"baits":[
	 {"bait_id":"b_X","kind":"url_token","value":"BBBBBBBBBBBBBBBBBBBBBB"},
	 {"bait_id":"b_Y","kind":"url_token","value":"BBBBBBBBBBBBBBBBBBBBBB"}]}`, true); code != 409 {
		t.Fatalf("intra-batch conflict: %d", code)
	}

	for name, body := range map[string]string{
		"short password": `{"baits":[{"bait_id":"b1","kind":"ssh_password","value":"short"}]}`,
		"space in key":   `{"baits":[{"bait_id":"b1","kind":"api_key","value":"sk-0123456789 abcdef0123"}]}`,
		"bad token char": `{"baits":[{"bait_id":"b1","kind":"url_token","value":"q7Hn2xV9cK4mP1sT8w.3bA"}]}`,
		"bad bait_id":    `{"baits":[{"bait_id":"b 1","kind":"url_token","value":"q7Hn2xV9cK4mP1sT8wZ3bQ"}]}`,
		"unknown kind":   `{"baits":[{"bait_id":"b1","kind":"cookie","value":"q7Hn2xV9cK4mP1sT8wZ3bQ"}]}`,
		"missing value":  `{"baits":[{"bait_id":"b1","kind":"url_token"}]}`,
		"empty":          `{"baits":[]}`,
		"not json":       `nope`,
	} {
		if code, resp := e.do(t, "POST", "/api/v1/baits", body, true); code != 400 || errCode(resp) != "invalid_request" {
			t.Errorf("%s: %d %v", name, code, resp)
		}
	}

	var many []string
	for i := 0; i < 101; i++ {
		many = append(many, `{"bait_id":"m`+strings.Repeat("x", i%5)+string(rune('a'+i%26))+`","kind":"url_token","value":"q7Hn2xV9cK4mP1sT8wZ3bA"}`)
	}
	if code, resp := e.do(t, "POST", "/api/v1/baits", `{"baits":[`+strings.Join(many, ",")+`]}`, true); code != 413 || errCode(resp) != "too_many_items" {
		t.Fatalf("101 items: %d %v", code, resp)
	}
}

func TestGetBaitAndHits(t *testing.T) {
	e := newEnv(t)
	if code, _ := e.do(t, "POST", "/api/v1/baits", batch, true); code != 200 {
		t.Fatal("register failed")
	}
	code, body := e.do(t, "GET", "/api/v1/baits/b_A", "", true)
	if ip, ok := body["last_hit_ip"]; code != 200 || body["hit_count"] != float64(0) || body["last_hit_at"] != nil || !ok || ip != nil {
		t.Fatalf("get bait: %d %v", code, body)
	}
	if _, ok := body["value"]; ok {
		t.Fatal("value must not be echoed")
	}

	code, body = e.do(t, "GET", "/api/v1/hits?after=0", "", true)
	if code != 200 || len(body["hits"].([]any)) != 0 || body["next_after"] != float64(0) || body["has_more"] != false {
		t.Fatalf("empty hits: %d %v", code, body)
	}

	ctx := context.Background()
	for i, ip := range []string{"198.51.100.1", "198.51.100.2", "198.51.100.3"} {
		h := &model.Hit{
			BaitID: "b_A", Kind: model.KindSSHPassword, Channel: model.ChannelSSH,
			ObservedAt: model.Time(e.now.Add(time.Duration(i) * time.Second)), SourceIP: ip, SourcePort: 51544,
			SSH: &model.SSHDetail{Username: "root", ClientVersion: "SSH-2.0-libssh2_1.10.0", AttemptInConn: 1},
		}
		if ok, err := e.store.RecordHit(ctx, h); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}

	code, body = e.do(t, "GET", "/api/v1/hits?after=0&limit=2", "", true)
	hits := body["hits"].([]any)
	if code != 200 || len(hits) != 2 || body["has_more"] != true {
		t.Fatalf("page1: %d %v", code, body)
	}
	h0 := hits[0].(map[string]any)
	if !tsRE.MatchString(h0["observed_at"].(string)) || h0["channel"] != "ssh" || h0["ssh"].(map[string]any)["attempt_in_conn"] != float64(1) {
		t.Fatalf("hit shape: %v", h0)
	}
	if _, ok := h0["http"]; ok {
		t.Fatal("ssh hit must not carry http detail")
	}
	next := body["next_after"].(float64)
	code, body = e.do(t, "GET", "/api/v1/hits?after="+jsonNum(next)+"&limit=2", "", true)
	if code != 200 || len(body["hits"].([]any)) != 1 || body["has_more"] != false {
		t.Fatalf("page2: %d %v", code, body)
	}

	code, body = e.do(t, "GET", "/api/v1/baits/b_A", "", true)
	if body["hit_count"] != float64(3) || body["last_hit_at"] != "2026-10-01T08:30:14.345Z" || body["last_hit_ip"] != "198.51.100.3" {
		t.Fatalf("bait after hits: %v", body)
	}

	for _, q := range []string{"limit=0", "limit=1001", "after=-1", "after=x"} {
		if code, _ := e.do(t, "GET", "/api/v1/hits?"+q, "", true); code != 400 {
			t.Errorf("%s: %d", q, code)
		}
	}
	if code, body := e.do(t, "GET", "/api/v1/baits/missing", "", true); code != 404 || errCode(body) != "not_found" {
		t.Fatalf("missing bait: %d %v", code, body)
	}
}

func jsonNum(f float64) string { b, _ := json.Marshal(f); return string(b) }

func TestHealthzReportsListenerFailure(t *testing.T) {
	e := newEnv(t)
	st, _ := store.Open(filepath.Join(t.TempDir(), "h.db"))
	defer st.Close()
	hl := health.New()
	hl.Fail("ssh", io.ErrUnexpectedEOF)
	srv := httptest.NewServer((&Server{Store: st, Health: hl, Token: token, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).Handler())
	defer srv.Close()
	e.srv = srv
	if code, body := e.do(t, "GET", "/api/v1/healthz", "", false); code != 503 || body["ok"] != false {
		t.Fatalf("healthz: %d %v", code, body)
	}
}

func TestAllowListenerDropsBeforeResponse(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := &AllowListener{Listener: inner, Allow: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}
	defer l.Close()
	go l.Accept() //nolint:errcheck // never returns a conn from 127.0.0.1

	c, err := net.Dial("tcp", inner.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(2 * time.Second))
	io.WriteString(c, "GET /api/v1/healthz HTTP/1.1\r\nHost: x\r\n\r\n")
	n, err := c.Read(make([]byte, 1))
	if n != 0 || err == nil || strings.Contains(err.Error(), "timeout") {
		t.Fatalf("expected the connection to be closed without data, got n=%d err=%v", n, err)
	}
}

func TestListBaits(t *testing.T) {
	e := newEnv(t)
	const path = "/api/v1/baits"
	if code, _ := e.do(t, "GET", path, "", false); code != 401 {
		t.Fatal("list must require authentication")
	}
	if code, body := e.do(t, "GET", path, "", true); code != 200 || len(body["baits"].([]any)) != 0 {
		t.Fatal(code, body)
	}
	if code, body := e.do(t, "POST", path, batch, true); code != 200 {
		t.Fatal(code, body)
	}
	// The second hit wins the timestamp tie, even if an older hit arrives later.
	for _, h := range []struct {
		ip string
		at time.Time
	}{
		{"192.0.2.1", e.now},
		{"2001:db8::2", e.now},
		{"192.0.2.3", e.now.Add(-time.Second)},
	} {
		hit := &model.Hit{
			BaitID: "b_B", Kind: model.KindAPIKey, Channel: model.ChannelHTTP,
			ObservedAt: model.Time(h.at), SourceIP: h.ip, HTTP: &model.HTTPDetail{},
		}
		if ok, err := e.store.RecordHit(t.Context(), hit); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	code, body := e.do(t, "GET", path+"?limit=1&offset=1", "", true)
	if code != 200 || body["has_more"] != true {
		t.Fatal(code, body)
	}
	b := body["baits"].([]any)[0].(map[string]any)
	if _, ok := b["value"]; ok || b["bait_id"] != "b_B" || b["hit_count"] != float64(3) ||
		b["last_hit_at"] != model.FormatTime(e.now) || b["last_hit_ip"] != "2001:db8::2" {
		t.Fatal(b)
	}
	for q, want := range map[string]int{
		"kind=url_token": 1, "q=b_A": 1, "q=_": 3, "q=b_a": 0, "q=b_A&kind=api_key": 0, "offset=2": 1,
		"has_hits=true&limit=1": 1, "has_hits=false": 2, "has_hits=false&offset=1": 1,
		"has_hits=true&kind=url_token": 0, "has_hits=true&q=b_B": 1, "has_hits=false&q=b_B": 0,
	} {
		code, body = e.do(t, "GET", path+"?"+q, "", true)
		if code != 200 || len(body["baits"].([]any)) != want || body["has_more"] != false {
			t.Errorf("%s: %v", q, body)
		}
	}
	for _, q := range []string{"limit=0", "limit=1001", "offset=-1", "kind=bad", "q=!", "has_hits=bad"} {
		if code, _ := e.do(t, "GET", path+"?"+q, "", true); code != 400 {
			t.Errorf("%s: %d", q, code)
		}
	}
}

func TestListBaitHits(t *testing.T) {
	e := newEnv(t)
	const path = "/api/v1/baits/b_B/hits"
	if code, _ := e.do(t, "GET", path, "", false); code != 401 {
		t.Fatal(code)
	}
	if code, body := e.do(t, "POST", "/api/v1/baits", batch, true); code != 200 {
		t.Fatal(code, body)
	}
	if code, body := e.do(t, "GET", path, "", true); code != 200 || len(body["hits"].([]any)) != 0 || body["has_more"] != false {
		t.Fatal(code, body)
	}
	record := func(h *model.Hit) {
		t.Helper()
		if ok, err := e.store.RecordHit(t.Context(), h); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	for i, ip := range []string{"192.0.2.1", "2001:db8::2", "192.0.2.3"} {
		record(&model.Hit{
			BaitID: "b_B", Kind: model.KindAPIKey, Channel: model.ChannelHTTP,
			ObservedAt: model.Time(e.now.Add(-time.Duration(i/2) * time.Second)), SourceIP: ip, SourcePort: 1234,
			HTTP: &model.HTTPDetail{Method: "GET", Path: "/example"},
		})
	}
	record(&model.Hit{
		BaitID: "b_A", Kind: model.KindSSHPassword, Channel: model.ChannelSSH,
		ObservedAt: model.Time(e.now), SSH: &model.SSHDetail{Username: "test"},
	})
	code, body := e.do(t, "GET", path+"?limit=1", "", true)
	hits := body["hits"].([]any)
	if code != 200 || len(hits) != 1 || body["has_more"] != true {
		t.Fatal(code, body)
	}
	first := hits[0].(map[string]any)
	if first["source_ip"] != "2001:db8::2" || first["source_port"] != float64(1234) || first["http"].(map[string]any)["path"] != "/example" {
		t.Fatal(first)
	}
	record(&model.Hit{
		BaitID: "b_B", Kind: model.KindAPIKey, Channel: model.ChannelHTTP,
		ObservedAt: model.Time(e.now.Add(time.Second)), SourceIP: "192.0.2.4", HTTP: &model.HTTPDetail{},
	})
	code, body = e.do(t, "GET", path+"?limit=2&before="+jsonNum(first["hit_id"].(float64)), "", true)
	hits = body["hits"].([]any)
	if code != 200 || body["has_more"] != false || len(hits) != 2 ||
		hits[0].(map[string]any)["source_ip"] != "192.0.2.1" || hits[1].(map[string]any)["source_ip"] != "192.0.2.3" {
		t.Fatal(code, body)
	}
	for _, q := range []string{"limit=0", "limit=1001", "before=-1", "before=bad"} {
		if code, _ := e.do(t, "GET", path+"?"+q, "", true); code != 400 {
			t.Errorf("%s: %d", q, code)
		}
	}
}
