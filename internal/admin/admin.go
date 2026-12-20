// Package admin implements the management API under /api/v1 (docs/api.md §3).
package admin

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"honeyhit/internal/health"
	"honeyhit/internal/model"
	"honeyhit/internal/store"
)

// Version is reported by /info; release builds override it with
// -ldflags "-X honeyhit/internal/admin.Version=<tag>".
var Version = "1.0.0"

const (
	maxBatch      = 100
	maxBodyBytes  = 1 << 20
	defaultLimit  = 500
	maxLimit      = 1000
	healthTimeout = 3 * time.Second
)

// Surfaces is what /info reports as the public bait surfaces.
type Surfaces struct {
	SSH  SSHSurface  `json:"ssh"`
	HTTP HTTPSurface `json:"http"`
}

type SSHSurface struct {
	Host  string   `json:"host"` // First entry for clients predating hosts.
	Hosts []string `json:"hosts"`
	Port  int      `json:"port"`
}

type HTTPSurface struct {
	BaseURLs []string `json:"base_urls"`
}

// NewSurfaces preserves the configured order and reports disabled lists as [].
func NewSurfaces(httpHosts, sshHosts []string, sshPort int) Surfaces {
	s := Surfaces{
		HTTP: HTTPSurface{BaseURLs: make([]string, len(httpHosts))},
		SSH:  SSHSurface{Hosts: []string{}},
	}
	for i, host := range httpHosts {
		if strings.Contains(host, ":") { // Bare IPv6 address.
			host = "[" + host + "]"
		}
		s.HTTP.BaseURLs[i] = "https://" + host
	}
	if len(sshHosts) > 0 {
		s.SSH = SSHSurface{Host: sshHosts[0], Hosts: sshHosts, Port: sshPort}
	}
	return s
}

type Server struct {
	Manager  *Manager
	Store    *store.Store
	Health   *health.Status
	Token    string
	Surfaces Surfaces
	Logger   *slog.Logger
	Now      func() time.Time
}

// Handler returns the HTTP handler for the admin API.
func (s *Server) Handler() http.Handler {
	if s.Now == nil {
		s.Now = time.Now
	}
	tokenSum := sha256.Sum256([]byte(s.Token))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/info", s.info)
	mux.HandleFunc("POST /api/v1/baits", s.registerBaits)
	mux.HandleFunc("GET /api/v1/baits", s.listBaits)
	admin := http.NewServeMux()
	admin.HandleFunc("POST /api/v1/baits/{bait_id}/reveal", s.revealBait)
	admin.HandleFunc("GET /api/v1/namespaces", s.namespaces)
	admin.HandleFunc("PUT /api/v1/namespaces/{id}", s.saveNamespace)
	admin.HandleFunc("DELETE /api/v1/namespaces/{id}", s.deleteNamespace)
	admin.HandleFunc("POST /api/v1/namespaces/{id}/token", s.namespaceToken)
	admin.HandleFunc("DELETE /api/v1/namespaces/{id}/token", s.namespaceToken)
	admin.HandleFunc("POST /api/v1/namespaces/{id}/token/copy", s.copyNamespaceToken)
	if s.Manager != nil {
		admin.HandleFunc("GET /api/v1/settings", s.settings)
		admin.HandleFunc("PUT /api/v1/settings/services/{name}", s.updateService)
		admin.HandleFunc("PUT /api/v1/settings/allow", s.updateAllow)
		admin.HandleFunc("PUT /api/v1/settings/token", s.updateToken)
	}
	mux.HandleFunc("GET /api/v1/baits/{bait_id}", s.getBait)
	mux.HandleFunc("GET /api/v1/baits/{bait_id}/hits", s.listBaitHits)
	mux.HandleFunc("GET /api/v1/hits", s.listHits)
	mux.HandleFunc("GET /api/v1/healthz", s.healthz)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if isBusiness(r.Context()) {
			writeError(w, 403, "forbidden", "需要管理令牌")
			return
		}
		admin.ServeHTTP(w, r)
	})
	admin.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})

	var console *console
	if s.Manager != nil {
		console = s.Manager.console
	}
	webHandler := console.handler(mux, s)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		sum := tokenSum
		if s.Manager != nil {
			a := s.Manager.access.Load()
			// Recheck keep-alive connections after the allowlist changes.
			if !allowedRemote(r.RemoteAddr, a.prefixes) {
				writeError(w, http.StatusForbidden, "forbidden", "source address denied")
				return
			}
			sum = a.token
		}
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			webHandler.ServeHTTP(w, r)
			return
		}
		if r.URL.Path != "/api/v1/healthz" {
			r = s.scopedRequest(w, r, authorized(r, sum))
			if r == nil {
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

// authorized compares SHA-256 digests in constant time so neither the
// content nor the length of the token leaks through timing.
func authorized(r *http.Request, tokenSum [32]byte) bool {
	auth := r.Header.Get("Authorization")
	const prefix = "bearer "
	if len(auth) < len(prefix) || !strings.EqualFold(auth[:len(prefix)], prefix) {
		return false
	}
	got := sha256.Sum256([]byte(strings.TrimSpace(auth[len(prefix):])))
	return subtle.ConstantTimeCompare(got[:], tokenSum[:]) == 1
}

func (s *Server) info(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := s.Now()
	id, err := s.Store.InstanceID(ctx)
	if err != nil {
		s.internal(w, "instance_id", err)
		return
	}
	counters, err := s.Store.Counters(ctx, now)
	if err != nil {
		s.internal(w, "counters", err)
		return
	}
	var stats any = counters
	if isBusiness(ctx) {
		stats = map[string]int64{"baits_total": counters.BaitsTotal, "hits_total": counters.HitsTotal}
	}
	surfaces := s.Surfaces
	if s.Manager != nil {
		surfaces = s.Manager.surfaces()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"service":        "honeyhit",
		"version":        Version,
		"instance_id":    id,
		"now":            model.FormatTime(now),
		"surfaces":       surfaces,
		"counters":       stats,
		"namespace":      store.NamespaceID(ctx),
		"business_token": isBusiness(ctx),
	})
}

type baitReq struct {
	BaitID *string `json:"bait_id"`
	Kind   *string `json:"kind"`
	Value  *string `json:"value"`
}

type baitResp struct {
	BaitID    string     `json:"bait_id"`
	Kind      string     `json:"kind"`
	Created   bool       `json:"created"`
	CreatedAt model.Time `json:"created_at"`
}

func (s *Server) registerBaits(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Baits []baitReq `json:"baits"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "malformed JSON body")
		return
	}
	if len(req.Baits) == 0 {
		writeError(w, http.StatusBadRequest, "invalid_request", "baits must be a non-empty array")
		return
	}
	if len(req.Baits) > maxBatch {
		writeError(w, http.StatusRequestEntityTooLarge, "too_many_items", "at most 100 baits per request")
		return
	}

	in := make([]store.BaitInput, 0, len(req.Baits))
	byID := make(map[string]store.BaitInput)
	byValue := make(map[[2]string]string)
	for i, b := range req.Baits {
		switch {
		case b.BaitID == nil || b.Kind == nil || b.Value == nil:
			writeError(w, http.StatusBadRequest, "invalid_request", "baits["+strconv.Itoa(i)+"]: bait_id, kind and value are required")
			return
		case !model.ValidBaitID(*b.BaitID):
			writeError(w, http.StatusBadRequest, "invalid_request", "baits["+strconv.Itoa(i)+"]: invalid bait_id")
			return
		case !model.ValidKind(*b.Kind):
			writeError(w, http.StatusBadRequest, "invalid_request", "baits["+strconv.Itoa(i)+"]: unknown kind")
			return
		case !model.ValidValue(*b.Kind, *b.Value):
			writeError(w, http.StatusBadRequest, "invalid_request", "baits["+strconv.Itoa(i)+"]: value does not match format for kind "+*b.Kind)
			return
		}
		bi := store.BaitInput{BaitID: *b.BaitID, Kind: *b.Kind, Value: *b.Value}
		// Collisions inside the batch are conflicts too.
		if prev, ok := byID[bi.BaitID]; ok && prev != bi {
			writeError(w, http.StatusConflict, "bait_conflict", "bait_id "+bi.BaitID+" appears twice with different content")
			return
		}
		vk := [2]string{bi.Kind, bi.Value}
		if prev, ok := byValue[vk]; ok && prev != bi.BaitID {
			writeError(w, http.StatusConflict, "bait_conflict", "bait_id "+bi.BaitID+" duplicates the value of "+prev)
			return
		}
		byID[bi.BaitID], byValue[vk] = bi, bi.BaitID
		in = append(in, bi)
	}

	res, err := s.Store.RegisterBaits(r.Context(), in, s.Now())
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "业务不存在")
		return
	}
	if conflict, ok := errors.AsType[*store.ConflictError](err); ok {
		writeError(w, http.StatusConflict, "bait_conflict", conflict.Msg)
		return
	}
	if err != nil {
		s.internal(w, "register baits", err)
		return
	}
	out := make([]baitResp, len(res))
	for i, b := range res {
		out[i] = baitResp{BaitID: b.BaitID, Kind: b.Kind, Created: b.Created, CreatedAt: model.Time(b.CreatedAt)}
	}
	writeJSON(w, http.StatusOK, map[string]any{"namespace": store.NamespaceID(r.Context()), "baits": out})
}

func (s *Server) getBait(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("bait_id")
	if !model.ValidBaitID(id) {
		writeError(w, http.StatusNotFound, "not_found", "bait not found")
		return
	}
	b, err := s.Store.GetBait(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "bait not found")
		return
	}
	if err != nil {
		s.internal(w, "get bait", err)
		return
	}
	writeJSON(w, http.StatusOK, baitSummaryOf(*b))
}

func (s *Server) revealBait(w http.ResponseWriter, r *http.Request) {
	if !isConsole(r.Context()) {
		writeError(w, http.StatusForbidden, "forbidden", "请登录管理后台查看诱饵值")
		return
	}
	id := r.PathValue("bait_id")
	if !model.ValidBaitID(id) {
		writeError(w, http.StatusNotFound, "not_found", "诱饵不存在")
		return
	}
	value, err := s.Store.BaitValue(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "诱饵不存在")
	case err != nil:
		s.internal(w, "read bait value", err)
	default:
		writeJSON(w, http.StatusOK, map[string]string{"value": value})
	}
}

type baitSummary struct {
	BaitID    string      `json:"bait_id"`
	Kind      string      `json:"kind"`
	CreatedAt model.Time  `json:"created_at"`
	HitCount  int64       `json:"hit_count"`
	LastHitAt *model.Time `json:"last_hit_at"`
	LastHitIP *string     `json:"last_hit_ip"`
}

func baitSummaryOf(b store.BaitInfo) baitSummary {
	return baitSummary{b.BaitID, b.Kind, model.Time(b.CreatedAt), b.HitCount, (*model.Time)(b.LastHitAt), b.LastHitIP}
}

func (s *Server) listBaits(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	search, kind := q.Get("q"), q.Get("kind")
	var hasHits *bool
	switch q.Get("has_hits") {
	case "true":
		hasHits = new(true)
	case "false":
		hasHits = new(false)
	case "":
	default:
		writeError(w, http.StatusBadRequest, "invalid_request", "has_hits must be true or false")
		return
	}
	limit, errLimit := strconv.Atoi(cmp.Or(q.Get("limit"), "25"))
	offset, errOffset := strconv.Atoi(cmp.Or(q.Get("offset"), "0"))
	if errLimit != nil || limit < 1 || limit > maxLimit || errOffset != nil || offset < 0 ||
		(search != "" && !model.ValidBaitID(search)) || (kind != "" && !model.ValidKind(kind)) {
		writeError(w, http.StatusBadRequest, "invalid_request", "请检查诱饵编号、类型和分页参数")
		return
	}
	rows, more, err := s.Store.ListBaits(r.Context(), search, kind, hasHits, limit, offset)
	if err != nil {
		s.internal(w, "list baits", err)
		return
	}
	out := make([]baitSummary, len(rows))
	for i, b := range rows {
		out[i] = baitSummaryOf(b)
	}
	writeJSON(w, http.StatusOK, map[string]any{"namespace": store.NamespaceID(r.Context()), "baits": out, "has_more": more})
}

func (s *Server) listBaitHits(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("bait_id")
	q := r.URL.Query()
	before, errBefore := strconv.ParseInt(cmp.Or(q.Get("before"), "0"), 10, 64)
	limit, errLimit := strconv.Atoi(cmp.Or(q.Get("limit"), "25"))
	if !model.ValidBaitID(id) || errBefore != nil || before < 0 || errLimit != nil || limit < 1 || limit > maxLimit {
		writeError(w, http.StatusBadRequest, "invalid_request", "请检查诱饵编号和分页参数")
		return
	}
	hits, more, err := s.Store.ListBaitHits(r.Context(), id, before, limit)
	if err != nil {
		s.internal(w, "list bait hits", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"namespace": store.NamespaceID(r.Context()), "hits": hits, "has_more": more})
}

func (s *Server) listHits(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	after := int64(0)
	if v := q.Get("after"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "invalid_request", "after must be a non-negative integer")
			return
		}
		after = n
	}
	limit := defaultLimit
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxLimit {
			writeError(w, http.StatusBadRequest, "invalid_request", "limit must be an integer in 1..1000")
			return
		}
		limit = n
	}
	hits, hasMore, err := s.Store.ListHits(r.Context(), after, limit)
	if err != nil {
		s.internal(w, "list hits", err)
		return
	}
	next := after
	if len(hits) > 0 {
		next = hits[len(hits)-1].HitID
	}
	writeJSON(w, http.StatusOK, map[string]any{"namespace": store.NamespaceID(r.Context()), "hits": hits, "next_after": next, "has_more": hasMore})
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	problems := s.Health.Problems()
	ctx, cancel := context.WithTimeout(r.Context(), healthTimeout)
	defer cancel()
	if err := s.Store.ProbeWrite(ctx); err != nil {
		problems = append(problems, "sqlite: "+err.Error())
	}
	if len(problems) > 0 {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "problems": problems})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) internal(w http.ResponseWriter, what string, err error) {
	s.Logger.Error("admin: internal error", "op", what, "err", err)
	writeError(w, http.StatusInternalServerError, "internal", "internal error, retry later")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": msg}})
}

// AllowListener closes, before any TLS or HTTP bytes are exchanged, every
// connection whose source address is outside the allowed prefixes.
type AllowListener struct {
	Manager *Manager
	net.Listener
	Allow  []netip.Prefix
	Logger *slog.Logger
}

func (l *AllowListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		prefixes := l.Allow
		if l.Manager != nil {
			prefixes = l.Manager.access.Load().prefixes
		}
		if allowedRemote(c.RemoteAddr().String(), prefixes) {
			return c, nil
		}
		if l.Logger != nil {
			l.Logger.Warn("admin: rejected connection from non-allowlisted address", "remote", c.RemoteAddr().String())
		}
		c.Close()
	}
}
