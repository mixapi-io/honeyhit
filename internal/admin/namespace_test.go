package admin

import (
	"encoding/json/v2"
	"net/http"
	"strings"
	"testing"
)

func TestBusinessScope(t *testing.T) {
	e := newEnv(t)
	call := func(secret, method, path, body string, want int) map[string]any {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, e.srv.URL+"/api/v1/"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+secret)
		resp, err := e.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		if err := json.UnmarshalRead(resp.Body, &out); err != nil || resp.StatusCode != want {
			t.Fatalf("%s %s: %d want %d %v", method, path, resp.StatusCode, want, err)
		}
		return out
	}
	call(token, "PUT", "namespaces/merchant", `{"label":"商户"}`, 200)
	issue := func() string { return call(token, "POST", "namespaces/merchant/token", "", 200)["token"].(string) }
	secret := issue()
	call(token, "POST", "namespaces/merchant/token/copy", "", 403)
	call(secret, "POST", "namespaces/merchant/token/copy", "", 403)
	const body = `{"baits":[{"bait_id":"b1","kind":"url_token","value":"1234567890abcdef"}]}`
	call(secret, "POST", "baits", body, 200)
	call(secret, "POST", "baits", body, 200)
	call(token, "POST", "baits", body, 409)
	call(token, "POST", "baits", strings.Replace(body, "b1", "b2", 1), 409)
	call(token, "GET", "baits/b1", "", 404)
	call(token, "GET", "baits/b1?namespace=merchant", "", 200)
	call(secret, "GET", "baits/b1", "", 200)
	call(secret, "GET", "namespaces", "", 403)
	call(secret, "PUT", "settings/token", "{}", 403)
	call(secret, "POST", "namespaces/renwang/token", "", 403)
	call(secret, "GET", "hits?namespace=renwang", "", 403)
	if rows := call(token, "GET", "baits", "", 200)["baits"].([]any); len(rows) != 0 {
		t.Fatal(rows)
	}
	if rows := call(secret, "GET", "baits", "", 200)["baits"].([]any); len(rows) != 1 {
		t.Fatal(rows)
	}
	if res := call(secret, "GET", "info", "", 200); res["namespace"] != "merchant" || res["business_token"] != true || len(res["counters"].(map[string]any)) != 2 {
		t.Fatal(res)
	}
	next := issue()
	call(secret, "GET", "info", "", 401)
	call(next, "GET", "info", "", 200)
	call(token, "DELETE", "namespaces/merchant/token", "", 200)
	call(next, "GET", "info", "", 401)
}
