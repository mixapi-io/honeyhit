package admin

import (
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"honeyhit/internal/config"
)

type serviceStatus struct {
	config.Service
	Running bool   `json:"running"`
	Error   string `json:"error,omitempty"`
}

func (m *Manager) status(name string) serviceStatus {
	svc := m.cfg.Services[name]
	if svc.AdvertisedHosts == nil {
		svc.AdvertisedHosts = []string{}
	}
	return serviceStatus{svc, m.live[name] != nil, m.failed[name]}
}

func (s *Server) settings(w http.ResponseWriter, r *http.Request) {
	m := s.Manager
	m.mu.Lock()
	out := map[string]any{"allow": m.cfg.Allow, "http": m.status("http"), "ssh": m.status("ssh")}
	m.mu.Unlock()
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) updateService(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name != "http" && name != "ssh" {
		writeError(w, http.StatusNotFound, "not_found", "unknown service")
		return
	}
	var svc config.Service
	if !readSettings(w, r, &svc) {
		return
	}
	if err := svc.Validate(name); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	status, err := s.Manager.apply(r.Context(), name, svc)
	if err != nil {
		if op, ok := errors.AsType[*net.OpError](err); ok && op.Op == "listen" {
			writeError(w, http.StatusConflict, "listen_failed", "监听失败，原设置已保留。"+op.Error())
			return
		}
		s.internal(w, "update service", err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) updateAllow(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Allow []string `json:"allow"`
	}
	if !readSettings(w, r, &req) {
		return
	}
	prefixes, err := config.Allow(req.Allow)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if !allowedRemote(r.RemoteAddr, prefixes) {
		writeError(w, http.StatusBadRequest, "invalid_request", "请保留当前连接的来源 IP，以免无法访问后台")
		return
	}
	m := s.Manager
	m.mu.Lock()
	cfg := m.cfg
	cfg.Allow = req.Allow
	err = m.save(r.Context(), cfg)
	if err == nil {
		m.cfg = cfg
		m.access.Store(&access{prefixes, m.access.Load().token})
	}
	m.mu.Unlock()
	if err != nil {
		s.internal(w, "update allow", err)
		return
	}
	writeJSON(w, http.StatusOK, req)
}

func (s *Server) updateToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
	}
	if !readSettings(w, r, &req) {
		return
	}
	if strings.HasPrefix(req.Token, "hhb_") {
		writeError(w, 400, "invalid_request", "管理令牌不能使用业务令牌前缀")
		return
	}
	if !config.ValidToken(req.Token) {
		writeError(w, http.StatusBadRequest, "invalid_request", "管理令牌至少需要 32 个可打印 ASCII 字符，不能包含空格")
		return
	}
	m := s.Manager
	m.mu.Lock()
	current := m.access.Load()
	if !isConsole(r.Context()) && !authorized(r, current.token) {
		m.mu.Unlock()
		writeError(w, http.StatusUnauthorized, "unauthorized", "管理令牌已更新，请重新登录")
		return
	}
	err := config.ReplaceToken(req.Token)
	if err == nil {
		m.access.Store(&access{current.prefixes, sha256.Sum256([]byte(req.Token))})
	}
	m.mu.Unlock()
	if err != nil {
		s.internal(w, "update token", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func readSettings(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.UnmarshalRead(http.MaxBytesReader(w, r.Body, 64<<10), v, json.RejectUnknownMembers(true)); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "配置格式错误，请检查字段和数据类型")
		return false
	}
	return true
}

func allowedRemote(remote string, prefixes []netip.Prefix) bool {
	ap, err := netip.ParseAddrPort(remote)
	if err != nil {
		return false
	}
	for _, p := range prefixes {
		if p.Contains(ap.Addr().Unmap()) {
			return true
		}
	}
	return false
}
