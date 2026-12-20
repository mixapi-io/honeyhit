// Package httpbait implements the public HTTP bait surface (docs/api.md §1.2):
// API-key baits under /v1/* and URL-token baits in any path segment.
package httpbait

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"honeyhit/internal/model"
	"honeyhit/internal/store"
)

const (
	previewBytes = 4 << 10
	// maxBodyRead bounds how much of a matched request body is hashed and
	// counted; body_size saturates here.
	maxBodyRead = 16 << 20
)

const apiKeyResponse = `{"error":{"message":"Incorrect API key provided.","type":"invalid_request_error","param":null,"code":"invalid_api_key"}}` + "\n"

const notFoundPage = `<html>
<head><title>404 Not Found</title></head>
<body>
<center><h1>404 Not Found</h1></center>
<hr><center>nginx</center>
</body>
</html>
`

// Header locations an API key is taken from, in matching order. The names are
// also the matched_in values.
var keyHeaders = []string{"x-api-key", "api-key", "x-goog-api-key"}

type Handler struct {
	Store  *store.Store
	Logger *slog.Logger
	// TrustedProxies are the peers (the nginx in front) whose X-Real-IP and
	// X-Real-Port headers give the client address; from anyone else those
	// headers are ignored so a client cannot forge its source.
	TrustedProxies []netip.Prefix
	Now            func() time.Time
}

type match struct {
	namespace string
	baitID    string
	kind      string
	matchedIn string
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	now := time.Now
	if h.Now != nil {
		now = h.Now
	}
	observed := now()
	ctx := r.Context()

	isAPI := strings.HasPrefix(r.URL.Path, "/v1/")
	var matches []match
	if isAPI {
		matches = append(matches, h.matchAPIKey(ctx, r)...)
	}
	matches = append(matches, h.matchURLToken(ctx, r)...)

	if len(matches) == 0 {
		h.Store.IncUnmatched(model.ChannelHTTP, observed)
	} else {
		h.record(r, observed, matches)
	}

	w.Header().Set("Server", "nginx")
	if isAPI {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, apiKeyResponse)
		return
	}
	w.Header().Set("Content-Type", "text/html")
	w.WriteHeader(http.StatusNotFound)
	io.WriteString(w, notFoundPage)
}

func (h *Handler) matchAPIKey(ctx context.Context, r *http.Request) []match {
	type cand struct{ value, where string }
	var cands []cand
	for _, v := range r.Header.Values("Authorization") {
		const prefix = "bearer "
		if len(v) > len(prefix) && strings.EqualFold(v[:len(prefix)], prefix) {
			cands = append(cands, cand{strings.TrimSpace(v[len(prefix):]), "authorization"})
		}
	}
	for _, name := range keyHeaders {
		for _, v := range r.Header.Values(name) {
			cands = append(cands, cand{strings.TrimSpace(v), name})
		}
	}
	for _, v := range r.URL.Query()["key"] {
		cands = append(cands, cand{v, "query_key"})
	}

	// Every location is returned, even when the same bait appears twice, so
	// record can scrub all of them; it records one hit per bait.
	var out []match
	for _, c := range cands {
		if !model.ValidValue(model.KindAPIKey, c.value) {
			continue
		}
		if id, owner, ok := h.lookup(ctx, model.KindAPIKey, c.value); ok {
			out = append(out, match{owner, id, model.KindAPIKey, c.where})
		}
	}
	return out
}

func (h *Handler) matchURLToken(ctx context.Context, r *http.Request) []match {
	var out []match
	seen := map[string]bool{}
	for seg := range strings.SplitSeq(r.URL.Path, "/") {
		if !model.ValidValue(model.KindURLToken, seg) {
			continue
		}
		id, owner, ok := h.lookup(ctx, model.KindURLToken, seg)
		if ok && !seen[id] {
			seen[id] = true
			out = append(out, match{owner, id, model.KindURLToken, "path"})
		}
	}
	return out
}

func (h *Handler) lookup(ctx context.Context, kind, value string) (string, string, bool) {
	id, owner, ok, err := h.Store.LookupBaitOwner(ctx, kind, value)
	if err != nil {
		h.Logger.Error("http: bait lookup failed", "err", err)
		return "", "", false
	}
	return id, owner, ok
}

func (h *Handler) record(r *http.Request, observed time.Time, matches []match) {
	ip, port, proxied := h.client(r)

	// Every location that carried a bait in this request is scrubbed from all
	// of its records, so one bait's value never shows up in another's hit.
	mixed := false
	scrub := make(map[string]bool, len(matches))
	for _, m := range matches {
		mixed = mixed || m.namespace != matches[0].namespace
		scrub[m.matchedIn] = true
	}

	// A shared path or body could expose another business's token. For a
	// mixed request keep only the location of each match, never the payload.
	var common model.HTTPDetail
	if !mixed {
		size, sum, preview := readBody(r)
		common = model.HTTPDetail{
			Host: r.Host, Method: r.Method, Path: r.URL.Path, Query: query(r.URL.RawQuery, scrub["query_key"]),
			UserAgent: r.UserAgent(), Headers: headers(r.Header, scrub, proxied),
			BodySize: size, BodySHA256: sum, BodyPreview: preview,
		}
	}
	recordedBait := make(map[string]bool, len(matches))
	for _, m := range matches {
		if recordedBait[m.baitID] {
			continue // one hit per bait; matched_in is its first location
		}
		recordedBait[m.baitID] = true
		detail := common
		detail.MatchedIn = m.matchedIn
		hit := &model.Hit{
			BaitID:     m.baitID,
			Kind:       m.kind,
			Channel:    model.ChannelHTTP,
			ObservedAt: model.Time(observed),
			SourceIP:   ip,
			SourcePort: port,
			HTTP:       &detail,
		}
		// Recording must not be cut short by the client hanging up.
		recorded, err := h.Store.RecordHit(context.WithoutCancel(r.Context()), hit)
		if err != nil {
			h.Logger.Error("http: record hit failed", "bait_id", m.baitID, "err", err)
			continue
		}
		if recorded {
			h.Logger.Info("bait hit", "hit_id", hit.HitID, "bait_id", m.baitID, "kind", m.kind,
				"channel", model.ChannelHTTP, "source_ip", ip, "matched_in", m.matchedIn)
		}
	}
}

// readBody streams the body through SHA-256, keeping only the preview prefix.
func readBody(r *http.Request) (size int64, sum string, preview string) {
	h := sha256.New()
	head := &prefixWriter{max: previewBytes}
	size, _ = io.Copy(io.MultiWriter(h, head), io.LimitReader(r.Body, maxBodyRead))
	return size, hex.EncodeToString(h.Sum(nil)), bodyPreview(head.buf, size > int64(len(head.buf)))
}

type prefixWriter struct {
	buf []byte
	max int
}

func (p *prefixWriter) Write(b []byte) (int, error) {
	if room := p.max - len(p.buf); room > 0 {
		p.buf = append(p.buf, b[:min(len(b), room)]...)
	}
	return len(b), nil
}

// bodyPreview renders the body prefix as text when it is UTF-8 (dropping a
// rune cut in half by truncation), otherwise as "base64:"-prefixed base64.
func bodyPreview(b []byte, truncated bool) string {
	t := b
	if truncated && len(t) > 0 {
		if i := lastRuneStart(t); !utf8.FullRune(t[i:]) {
			t = t[:i]
		}
	}
	if utf8.Valid(t) {
		return string(t)
	}
	return "base64:" + base64.StdEncoding.EncodeToString(b)
}

// lastRuneStart returns the index of the first byte of the final, possibly
// incomplete, UTF-8 sequence in b.
func lastRuneStart(b []byte) int {
	i := len(b) - 1
	for i > 0 && i > len(b)-utf8.UTFMax && !utf8.RuneStart(b[i]) {
		i--
	}
	return i
}

// headers flattens h with lower-case names, dropping credentials, the
// headers a bait was found in, and the address headers added by a trusted
// proxy.
func headers(h http.Header, scrub map[string]bool, proxied bool) map[string]string {
	out := make(map[string]string, len(h))
	for name, vals := range h {
		lname := strings.ToLower(name)
		if lname == "authorization" || lname == "cookie" || scrub[lname] {
			continue
		}
		if proxied && (lname == "x-real-ip" || lname == "x-real-port") {
			continue
		}
		out[lname] = strings.Join(vals, ", ")
	}
	return out
}

// query drops the key= parameters when a bait was found there, so the bait
// value is not repeated in the hit detail.
func query(raw string, strip bool) string {
	if !strip || raw == "" {
		return raw
	}
	parts := strings.Split(raw, "&")
	kept := parts[:0]
	for _, p := range parts {
		if p == "key" || strings.HasPrefix(p, "key=") {
			continue
		}
		kept = append(kept, p)
	}
	return strings.Join(kept, "&")
}

// client returns the client address: the TCP peer, or X-Real-IP/X-Real-Port
// when the peer is a trusted proxy.
func (h *Handler) client(r *http.Request) (ip string, port int, proxied bool) {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr, 0, false
	}
	peer := ap.Addr().Unmap()
	if !slices.ContainsFunc(h.TrustedProxies, func(p netip.Prefix) bool { return p.Contains(peer) }) {
		return peer.String(), int(ap.Port()), false
	}
	real, err := netip.ParseAddr(strings.TrimSpace(r.Header.Get("X-Real-IP")))
	if err != nil {
		h.Logger.Warn("http: request from trusted proxy without valid X-Real-IP", "peer", peer.String())
		return peer.String(), int(ap.Port()), true
	}
	p, err := strconv.ParseUint(strings.TrimSpace(r.Header.Get("X-Real-Port")), 10, 16)
	if err != nil {
		p = 0
	}
	return real.Unmap().String(), int(p), true
}
