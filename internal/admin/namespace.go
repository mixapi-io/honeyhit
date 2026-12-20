package admin

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"honeyhit/internal/store"
)

var namespacePattern = regexp.MustCompile("^[a-z][a-z0-9_-]{0,47}$")

type businessTokenKey struct{}

func isBusiness(ctx context.Context) bool { return ctx.Value(businessTokenKey{}) == true }

// An administrator without an explicit selector always uses the legacy scope.
// A business token cannot change its scope, even on the admin listener.
func (s *Server) scopedRequest(w http.ResponseWriter, r *http.Request, admin bool) *http.Request {
	ctx := r.Context()
	id := r.URL.Query().Get("namespace")
	if !admin {
		scheme, secret, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		secret = strings.TrimSpace(secret)
		if !strings.EqualFold(scheme, "Bearer") || !strings.HasPrefix(secret, "hhb_") {
			writeError(w, 401, "unauthorized", "invalid or missing bearer token")
			return nil
		}
		owner, err := s.Store.NamespaceByToken(ctx, secret)
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, 401, "unauthorized", "invalid or missing bearer token")
			return nil
		}
		if err != nil {
			s.internal(w, "resolve namespace", err)
			return nil
		}
		if id != "" && id != owner {
			writeError(w, 403, "forbidden", "namespace mismatch")
			return nil
		}
		ctx = context.WithValue(ctx, businessTokenKey{}, true)
		id = owner
	} else if id != "" {
		found, err := s.Store.HasNamespace(ctx, id)
		if err != nil {
			s.internal(w, "get namespace", err)
			return nil
		}
		if !found {
			writeError(w, 404, "not_found", "业务不存在")
			return nil
		}
	}
	return r.WithContext(store.WithNamespace(ctx, cmp.Or(id, store.DefaultNamespace)))
}

func (s *Server) namespaces(w http.ResponseWriter, r *http.Request) {
	items, err := s.Store.Namespaces(r.Context())
	if err != nil {
		s.internal(w, "list namespaces", err)
		return
	}
	writeJSON(w, 200, map[string]any{"namespaces": items})
}

func (s *Server) saveNamespace(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Label string `json:"label"`
	}
	if !readSettings(w, r, &req) {
		return
	}
	id := r.PathValue("id")
	label := strings.TrimSpace(req.Label)
	if !namespacePattern.MatchString(id) || label == "" || utf8.RuneCountInString(label) > 64 || strings.IndexFunc(label, unicode.IsControl) >= 0 {
		writeError(w, 400, "invalid_request", "请检查业务标识和名称")
		return
	}
	token, err := s.Store.SaveNamespace(r.Context(), id, label)
	if err != nil {
		s.internal(w, "save namespace", err)
		return
	}
	result := map[string]string{"namespace": id, "label": label}
	if token != "" {
		result["token"] = token
	}
	writeJSON(w, 200, result)
}

func (s *Server) deleteNamespace(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := s.Store.DeleteNamespace(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrDefaultNamespace):
		writeError(w, 409, "default_namespace", "默认业务不能删除。")
	case errors.Is(err, store.ErrNamespaceNotEmpty):
		writeError(w, 409, "namespace_not_empty", "业务已有诱饵或命中记录，不能删除。")
	case errors.Is(err, store.ErrNotFound):
		writeError(w, 404, "not_found", "业务不存在")
	case err != nil:
		s.internal(w, "delete namespace", err)
	default:
		writeJSON(w, 200, map[string]string{"namespace": id})
	}
}

func (s *Server) namespaceToken(w http.ResponseWriter, r *http.Request) {
	token, err := s.Store.RotateNamespaceToken(r.Context(), r.PathValue("id"), r.Method == http.MethodDelete)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, 404, "not_found", "业务不存在")
		return
	}
	if err != nil {
		s.internal(w, "change namespace token", err)
		return
	}
	writeJSON(w, 200, map[string]string{"token": token})
}

func (s *Server) copyNamespaceToken(w http.ResponseWriter, r *http.Request) {
	if !isConsole(r.Context()) {
		writeError(w, http.StatusForbidden, "forbidden", "请登录管理后台复制业务令牌")
		return
	}
	token, err := s.Store.NamespaceToken(r.Context(), r.PathValue("id"))
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, 404, "not_found", "业务不存在")
	case errors.Is(err, store.ErrTokenUnavailable):
		writeError(w, 409, "token_unavailable", "没有可复制的令牌，请刷新业务列表。")
	case err != nil:
		s.internal(w, "read encrypted namespace token", err)
	default:
		writeJSON(w, 200, map[string]string{"token": token})
	}
}
