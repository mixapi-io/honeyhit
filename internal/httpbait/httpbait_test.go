package httpbait

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"honeyhit/internal/model"
	"honeyhit/internal/store"
)

const (
	apiKey = "sk-3f9c0123456789abcdef0123456789abcdef0123456789ab"
	token  = "q7Hn2xV9cK4mP1sT8wZ3bA"
)

func setup(t *testing.T, trusted ...netip.Prefix) (*store.Store, *httptest.Server) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "h.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	st.DedupeWindow = 0 // each request in these tests should land
	_, err = st.RegisterBaits(context.Background(), []store.BaitInput{
		{BaitID: "b_key", Kind: model.KindAPIKey, Value: apiKey},
		{BaitID: "b_url", Kind: model.KindURLToken, Value: token},
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&Handler{Store: st, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), TrustedProxies: trusted})
	t.Cleanup(srv.Close)
	return st, srv
}

func send(t *testing.T, srv *httptest.Server, method, path string, hdr map[string]string, body string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func allHits(t *testing.T, st *store.Store) []model.Hit {
	t.Helper()
	hits, _, err := st.ListHits(context.Background(), 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return hits
}

func TestAPIKeyLocations(t *testing.T) {
	cases := []struct {
		name, path string
		hdr        map[string]string
		matchedIn  string
	}{
		{"bearer", "/v1/chat/completions", map[string]string{"Authorization": "Bearer " + apiKey}, "authorization"},
		{"x-api-key", "/v1/messages", map[string]string{"X-Api-Key": apiKey}, "x-api-key"},
		{"api-key", "/v1/x", map[string]string{"Api-Key": apiKey}, "api-key"},
		{"goog", "/v1/models", map[string]string{"X-Goog-Api-Key": apiKey}, "x-goog-api-key"},
		{"query", "/v1/models?alt=json&key=" + apiKey, nil, "query_key"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st, srv := setup(t)
			resp, body := send(t, srv, "POST", c.path, c.hdr, "")
			if resp.StatusCode != 401 || resp.Header.Get("Server") != "nginx" || body != apiKeyResponse {
				t.Fatalf("response: %d %q %q", resp.StatusCode, resp.Header.Get("Server"), body)
			}
			hits := allHits(t, st)
			if len(hits) != 1 || hits[0].BaitID != "b_key" || hits[0].HTTP.MatchedIn != c.matchedIn {
				t.Fatalf("hits: %+v", hits)
			}
			d := hits[0].HTTP
			if _, ok := d.Headers[c.matchedIn]; ok {
				t.Errorf("matched header %s must be stripped", c.matchedIn)
			}
			if strings.Contains(d.Query, apiKey) {
				t.Errorf("query still contains the bait: %q", d.Query)
			}
			if c.matchedIn == "query_key" && d.Query != "alt=json" {
				t.Errorf("query = %q", d.Query)
			}
		})
	}
}

func TestUnmatchedAndNonAPIPath(t *testing.T) {
	st, srv := setup(t)
	// Unknown key: same 401, no hit.
	resp, body := send(t, srv, "GET", "/v1/models", map[string]string{"Authorization": "Bearer sk-unknown0000000000000000"}, "")
	if resp.StatusCode != 401 || body != apiKeyResponse {
		t.Fatalf("unknown key: %d %q", resp.StatusCode, body)
	}
	// An API key outside /v1/ is not an API-key bait.
	resp, body = send(t, srv, "GET", "/models", map[string]string{"Authorization": "Bearer " + apiKey}, "")
	if resp.StatusCode != 404 || body != notFoundPage || resp.Header.Get("Server") != "nginx" {
		t.Fatalf("non-api: %d %q", resp.StatusCode, body)
	}
	if hits := allHits(t, st); len(hits) != 0 {
		t.Fatalf("unexpected hits: %+v", hits)
	}
	c, _ := st.Counters(context.Background(), time.Now())
	if c.UnmatchedHTTPRequestsToday != 2 {
		t.Fatalf("unmatched counter: %+v", c)
	}
}

func TestURLTokenAndBoth(t *testing.T) {
	st, srv := setup(t)
	resp, body := send(t, srv, "GET", "/share/"+token+"/config.yml", map[string]string{"Cookie": "a=b", "User-Agent": "curl/8"}, "")
	if resp.StatusCode != 404 || body != notFoundPage {
		t.Fatalf("url bait response: %d", resp.StatusCode)
	}
	// A token that is only a substring of a segment does not match.
	send(t, srv, "GET", "/x"+token, nil, "")

	// Both bait kinds in one request: one hit each.
	send(t, srv, "POST", "/v1/"+token, map[string]string{"X-Api-Key": apiKey}, "")

	hits := allHits(t, st)
	if len(hits) != 3 {
		t.Fatalf("want 3 hits, got %+v", hits)
	}
	d := hits[0].HTTP
	if hits[0].BaitID != "b_url" || d.MatchedIn != "path" || d.UserAgent != "curl/8" || d.Path != "/share/"+token+"/config.yml" {
		t.Fatalf("url hit: %+v %+v", hits[0], d)
	}
	if _, ok := d.Headers["cookie"]; ok {
		t.Fatal("cookie must be stripped")
	}
	if d.Headers["user-agent"] != "curl/8" {
		t.Fatalf("headers: %v", d.Headers)
	}
	got := map[string]string{hits[1].BaitID: hits[1].HTTP.MatchedIn, hits[2].BaitID: hits[2].HTTP.MatchedIn}
	if got["b_key"] != "x-api-key" || got["b_url"] != "path" {
		t.Fatalf("combined hits: %v", got)
	}
	// The api-key bait must not leak into the url-token hit of the same request.
	for _, h := range hits[1:] {
		if _, ok := h.HTTP.Headers["x-api-key"]; ok {
			t.Fatalf("%s hit leaks the api key header: %v", h.BaitID, h.HTTP.Headers)
		}
	}
	if hits[0].SourceIP != "127.0.0.1" || hits[0].SourcePort == 0 {
		t.Fatalf("source: %s:%d", hits[0].SourceIP, hits[0].SourcePort)
	}
}

func TestBodyCapture(t *testing.T) {
	st, srv := setup(t)
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	send(t, srv, "POST", "/v1/chat/completions", map[string]string{"Authorization": "Bearer " + apiKey, "Content-Type": "application/json"}, body)
	d := allHits(t, st)[0].HTTP
	sum := sha256.Sum256([]byte(body))
	if d.BodySize != int64(len(body)) || d.BodySHA256 != hex.EncodeToString(sum[:]) || d.BodyPreview != body {
		t.Fatalf("body capture: %+v", d)
	}
	if d.Headers["content-type"] != "application/json" {
		t.Fatalf("headers: %v", d.Headers)
	}
}

func TestBodyPreview(t *testing.T) {
	// "é" is 2 bytes; cutting through it must drop the half rune.
	b := []byte(strings.Repeat("a", previewBytes-1) + "é")[:previewBytes]
	if got := bodyPreview(b, true); got != strings.Repeat("a", previewBytes-1) {
		t.Fatalf("truncated utf-8: len %d", len(got))
	}
	if got := bodyPreview([]byte("héllo"), false); got != "héllo" {
		t.Fatalf("utf-8: %q", got)
	}
	if got := bodyPreview([]byte{0xff, 0x00, 0x01}, false); got != "base64:/wAB" {
		t.Fatalf("binary: %q", got)
	}
	if got := bodyPreview(nil, false); got != "" {
		t.Fatalf("empty: %q", got)
	}
}

func TestTrustedProxyClientAddress(t *testing.T) {
	proxyHdr := map[string]string{"X-Real-IP": "203.0.113.9", "X-Real-Port": "4242", "X-Api-Key": apiKey}

	// From a trusted proxy: X-Real-IP/X-Real-Port are the source and are not kept as headers.
	st, srv := setup(t, netip.MustParsePrefix("127.0.0.1/32"))
	send(t, srv, "GET", "/v1/models", proxyHdr, "")
	h := allHits(t, st)[0]
	if h.SourceIP != "203.0.113.9" || h.SourcePort != 4242 {
		t.Fatalf("trusted proxy source: %s:%d", h.SourceIP, h.SourcePort)
	}
	if _, ok := h.HTTP.Headers["x-real-ip"]; ok {
		t.Fatalf("proxy headers must be stripped: %v", h.HTTP.Headers)
	}

	// From an untrusted peer the headers are client-supplied: ignored for the
	// source, kept as evidence.
	st, srv = setup(t, netip.MustParsePrefix("10.0.0.0/8"))
	send(t, srv, "GET", "/v1/models", proxyHdr, "")
	h = allHits(t, st)[0]
	if h.SourceIP != "127.0.0.1" || h.SourcePort == 4242 {
		t.Fatalf("untrusted peer must not set the source: %s:%d", h.SourceIP, h.SourcePort)
	}
	if h.HTTP.Headers["x-real-ip"] != "203.0.113.9" {
		t.Fatalf("spoofed header should be recorded: %v", h.HTTP.Headers)
	}
}

func TestQueryKeyScrubbedFromOtherHits(t *testing.T) {
	st, srv := setup(t)
	send(t, srv, "GET", "/v1/"+token+"?alt=json&key="+apiKey, nil, "")
	hits := allHits(t, st)
	if len(hits) != 2 {
		t.Fatalf("want 2 hits, got %+v", hits)
	}
	for _, h := range hits {
		if h.HTTP.Query != "alt=json" {
			t.Fatalf("%s hit query = %q, want the key removed", h.BaitID, h.HTTP.Query)
		}
	}
}

func TestSameBaitInTwoPlaces(t *testing.T) {
	st, srv := setup(t)
	send(t, srv, "GET", "/v1/models?alt=json&key="+apiKey, map[string]string{"Api-Key": apiKey}, "")
	hits := allHits(t, st)
	if len(hits) != 1 {
		t.Fatalf("one bait must give one hit, got %+v", hits)
	}
	d := hits[0].HTTP
	if d.MatchedIn != "api-key" {
		t.Fatalf("matched_in = %q, want the first location", d.MatchedIn)
	}
	if _, ok := d.Headers["api-key"]; ok || d.Query != "alt=json" {
		t.Fatalf("bait left in detail: query=%q headers=%v", d.Query, d.Headers)
	}
}

func TestMixedNamespacesOmitSharedPayload(t *testing.T) {
	st, srv := setup(t)
	other := store.WithNamespace(t.Context(), "merchant")
	if _, err := st.SaveNamespace(other, "merchant", "商户"); err != nil {
		t.Fatal(err)
	}
	const otherToken = "merchant_test_only"
	if _, err := st.RegisterBaits(other, []store.BaitInput{{BaitID: "b_other", Kind: model.KindURLToken, Value: otherToken}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	send(t, srv, "POST", "/v1/"+otherToken+"?q=private", map[string]string{"X-Api-Key": apiKey, "X-Test": "private"}, "private")
	for _, ctx := range []context.Context{t.Context(), other} {
		hits, _, err := st.ListHits(ctx, 0, 10)
		if err != nil || len(hits) != 1 {
			t.Fatalf("hits: %v %v", hits, err)
		}
		d := hits[0].HTTP
		if d.MatchedIn == "" || d.Path != "" || d.Query != "" || len(d.Headers) != 0 || d.BodyPreview != "" || d.BodySHA256 != "" {
			t.Fatalf("unexpected shared details: %+v", d)
		}
	}
}
