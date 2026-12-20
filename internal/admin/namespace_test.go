package admin

import (
	"encoding/json/v2"
	"net/http"
	"strings"
	"testing"

	"honeyhit/internal/model"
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
	secret := call(token, "PUT", "namespaces/merchant", `{"label":"商户"}`, 200)["token"].(string)
	if !strings.HasPrefix(secret, "hhb_") {
		t.Fatal("missing business token")
	}
	renamed := call(token, "PUT", "namespaces/merchant", `{"label":"商户诱饵"}`, 200)
	if _, ok := renamed["token"]; ok || renamed["label"] != "商户诱饵" {
		t.Fatal("rename should update only the label")
	}
	call(secret, "DELETE", "namespaces/merchant", "", 403)
	call(token, "DELETE", "namespaces/renwang", "", 409)
	call(token, "POST", "namespaces/merchant/token/copy", "", 403)
	call(secret, "POST", "namespaces/merchant/token/copy", "", 403)
	const body = `{"baits":[{"bait_id":"b1","kind":"url_token","value":"1234567890abcdef"}]}`
	call(secret, "POST", "baits", body, 200)
	call(token, "DELETE", "namespaces/merchant", "", 409)
	call(secret, "POST", "baits", body, 200)
	call(token, "POST", "baits", body, 409)
	call(token, "POST", "baits", strings.Replace(body, "b1", "b2", 1), 409)
	call(token, "GET", "baits/b1", "", 404)
	call(token, "GET", "baits/b1?namespace=merchant", "", 200)
	call(secret, "GET", "baits/b1", "", 200)
	call(secret, "POST", "baits/b1/reveal", "", 403)
	call(secret, "GET", "namespaces", "", 403)
	call(secret, "PUT", "settings/token", "{}", 403)
	call(secret, "POST", "namespaces/renwang/token", "", 403)
	call(secret, "GET", "hits?namespace=renwang", "", 403)
	hit := &model.Hit{
		BaitID: "b1", Kind: model.KindURLToken, Channel: model.ChannelHTTP,
		ObservedAt: model.Time(e.now), SourceIP: "192.0.2.1", HTTP: &model.HTTPDetail{MatchedIn: "path"},
	}
	if ok, err := e.store.RecordHit(t.Context(), hit); err != nil || !ok {
		t.Fatal(ok, err)
	}
	call(secret, "GET", "baits/b1/hits?namespace=renwang", "", 403)
	if rows := call(token, "GET", "baits/b1/hits", "", 200)["hits"].([]any); len(rows) != 0 {
		t.Fatal(rows)
	}
	if rows := call(secret, "GET", "baits/b1/hits", "", 200)["hits"].([]any); len(rows) != 1 {
		t.Fatal(rows)
	}
	if rows := call(token, "GET", "baits", "", 200)["baits"].([]any); len(rows) != 0 {
		t.Fatal(rows)
	}
	if rows := call(secret, "GET", "baits", "", 200)["baits"].([]any); len(rows) != 1 {
		t.Fatal(rows)
	}
	if res := call(secret, "GET", "info", "", 200); res["namespace"] != "merchant" || res["business_token"] != true || len(res["counters"].(map[string]any)) != 2 {
		t.Fatal(res)
	}
	next := call(token, "POST", "namespaces/merchant/token", "", 200)["token"].(string)
	call(secret, "GET", "info", "", 401)
	call(next, "GET", "info", "", 200)
	call(token, "DELETE", "namespaces/merchant/token", "", 200)
	call(next, "GET", "info", "", 401)
	reissued := call(token, "PUT", "namespaces/merchant", `{"label":"商户"}`, 200)["token"].(string)
	call(reissued, "GET", "baits/b1", "", 200)
	call(next, "GET", "info", "", 401)

	temporary := call(token, "PUT", "namespaces/temp", `{"label":"临时"}`, 200)["token"].(string)
	call(temporary, "GET", "info", "", 200)
	call(token, "DELETE", "namespaces/temp", "", 200)
	call(temporary, "GET", "info", "", 401)
	call(token, "DELETE", "namespaces/temp", "", 404)
	call(token, "GET", "baits?namespace=temp", "", 404)
	call(reissued, "GET", "baits/b1", "", 200)
}
