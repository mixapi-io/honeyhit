package admin

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestConsoleLogin(t *testing.T) {
	initApp(t)
	if err := os.WriteFile("app.yaml", []byte("admin: {username: owner, password: 'test-password'}"), 0600); err != nil {
		t.Fatal(err)
	}
	e, m := managed(t)
	var cookie *http.Cookie
	call := func(method, path, body, auth, origin string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "https://console.example"+path, strings.NewReader(body))
		r.Header.Set("X-HoneyHit-Console", "1")
		r.RemoteAddr = "127.0.0.1:1234"
		if auth != "" {
			r.Header.Set("Authorization", "Bearer "+auth)
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		e.srv.Config.Handler.ServeHTTP(w, r)
		if w.Code != want || strings.Contains(w.Body.String(), string(m.console.hash)) || strings.Contains(w.Body.String(), token) || strings.Contains(w.Body.String(), "test-password") {
			t.Fatalf("%s %s status=%d want=%d or secret in response", method, path, w.Code, want)
		}
		return w
	}
	const login = "/console/login"
	const settings = "/console/api/v1/settings"
	const valid = `{"username":"owner","password":"test-password"}`
	page := call("GET", "/", "", "", "", 200).Body.String()
	if !strings.Contains(page, `name="username"`) || strings.Contains(page, `id="app"`) {
		t.Fatal("unexpected login page")
	}
	call("GET", "/console/", "", token, "", 303)
	call("GET", "/console/app.js", "", "", "", 401)
	call("GET", settings, "", token, "", 401)
	call("POST", login, valid, "", "https://other.example", 403)
	call("POST", login, valid, token, "", 403)
	call("POST", login, `{"username":"wrong","password":"test-password"}`, "", "", 401)
	call("POST", login, `{"username":"owner","password":"wrong"}`, "", "", 401)
	res := call("POST", login, valid, "", "https://console.example", 200).Result()
	defer res.Body.Close()
	cookie = res.Cookies()[0]
	if !cookie.HttpOnly || !cookie.Secure || cookie.Path != "/console/" || cookie.SameSite != http.SameSiteStrictMode || cookie.MaxAge != int(sessionTTL.Seconds()) {
		t.Fatal("invalid cookie settings")
	}
	if !m.console.valid(cookie.Value, time.Now()) || m.console.valid(cookie.Value, time.Now().Add(sessionTTL)) {
		t.Fatal("unexpected session lifetime")
	}
	call("GET", "/console/", "", "", "", 200)
	call("GET", "/console/app.js", "", "", "", 200)
	call("GET", settings, "", "", "", 200)
	call("GET", "/api/v1/settings", "", "", "", 401)
	call("GET", "/api/v1/info", "", token, "", 200)
	call("PUT", "/console/api/v1/namespaces/merchant", `{"label":"商户"}`, "", "", 200)
	const reveal = "/console/api/v1/baits/b_A/reveal"
	const decoys = `{"baits":[
		{"bait_id":"b_A","kind":"ssh_password","value":"demo-decoy-password"},
		{"bait_id":"b_B","kind":"api_key","value":"demo-decoy-api-key-1234"},
		{"bait_id":"b_C","kind":"url_token","value":"demo_decoy_link_01"}]}`
	call("POST", "/console/api/v1/baits?namespace=merchant", decoys, "", "", 200)
	call("POST", reveal, "", "", "", 404)
	call("POST", reveal+"?namespace=merchant", "", "", "https://other.example", 403)
	call("POST", "/api/v1/baits/b_A/reveal?namespace=merchant", "", token, "", 403)
	for id, value := range map[string]string{
		"b_A": "demo-decoy-password",
		"b_B": "demo-decoy-api-key-1234",
		"b_C": "demo_decoy_link_01",
	} {
		path := "/console/api/v1/baits/" + id
		res := call("POST", path+"/reveal?namespace=merchant", "", "", "", 200)
		if strings.TrimSpace(res.Body.String()) != `{"value":"`+value+`"}` || res.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected reveal response for %s", id)
		}
		if strings.Contains(call("GET", path+"?namespace=merchant", "", "", "", 200).Body.String(), value) {
			t.Fatalf("bait summary included value for %s", id)
		}
	}
	const copyPath = "/console/api/v1/namespaces/merchant/token/copy"
	issued := call("POST", "/console/api/v1/namespaces/merchant/token", "", "", "", 200)
	if !strings.Contains(issued.Body.String(), "hhb_") {
		t.Fatal("missing token")
	}
	list := call("GET", "/console/api/v1/namespaces", "", "", "", 200)
	if strings.Contains(list.Body.String(), "hhb_") || !strings.Contains(list.Body.String(), `"token_copyable":true`) {
		t.Fatal("invalid list")
	}
	call("POST", copyPath, "", "", "https://other.example", 403)
	call("PUT", settings+"/token", `{"token":"`+strings.Repeat("b", 40)+`"}`, "", "", 200)
	call("GET", "/api/v1/info", "", token, "", 401)
	call("GET", settings, "", "", "", 200)
	call("POST", "/console/logout", "", "", "", 200)
	call("POST", reveal+"?namespace=merchant", "", "", "", 401)
	call("GET", settings, "", "", "", 401)
	call("GET", "/console/", "", "", "", 303)
	call("POST", copyPath, "", "", "", 401)
	cookie = call("POST", login, valid, "", "", 200).Result().Cookies()[0]
	copied := call("POST", copyPath, "", "", "", 200)
	if copied.Body.String() != issued.Body.String() || copied.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("copy after login")
	}
}

func TestConsoleDisabledAndRateLimit(t *testing.T) {
	initApp(t)
	e, m := managed(t)
	request := func(want int, header bool) {
		t.Helper()
		req, _ := http.NewRequestWithContext(t.Context(), "POST", e.srv.URL+"/console/login", strings.NewReader(`{"username":"admin","password":"bad"}`))
		if header {
			req.Header.Set("X-HoneyHit-Console", "1")
		}
		res, err := e.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		io.Copy(io.Discard, res.Body)
		if res.StatusCode != want || len(res.Cookies()) != 0 {
			t.Fatal("unexpected login", res.StatusCode)
		}
	}
	request(403, true)
	request(403, false)
	now := time.Now()
	for range 5 {
		if !m.console.reserve("127.0.0.1", now) {
			t.Fatal("blocked early")
		}
	}
	if m.console.reserve("127.0.0.1", now) || !m.console.reserve("::1", now) || !m.console.reserve("127.0.0.1", now.Add(5*time.Minute)) {
		t.Fatal("bad limiter")
	}
}
