package admin

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

//go:embed web/*
var web embed.FS

const (
	sessionName = "hh_console"
	sessionTTL  = 8 * time.Hour
)

type consoleKey struct{}

func isConsole(ctx context.Context) bool { return ctx.Value(consoleKey{}) == true }

type attempts struct {
	count int
	until time.Time
}

type console struct {
	username string
	hash     []byte
	slots    chan struct{}
	mu       sync.Mutex
	failures map[string]attempts
	sessions map[string]time.Time
}

func newConsole(username string, hash []byte) *console {
	return &console{username: username, hash: hash, slots: make(chan struct{}, 2),
		failures: make(map[string]attempts), sessions: make(map[string]time.Time)}
}

func asset(name, kind string) http.HandlerFunc {
	data := mustAsset(name)
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'; object-src 'none'")
		w.Header().Set("Content-Type", kind+"; charset=utf-8")
		w.Write(data)
	}
}

func mustAsset(name string) []byte {
	data, err := web.ReadFile("web/" + name)
	if err != nil {
		panic(err)
	}
	return data
}

// Keep browser sessions separate from the Bearer-only client API. No
// Authorization header can grant access to the console or its API proxy.
func (c *console) handler(api http.Handler, s *Server) http.Handler {
	public := http.NewServeMux()
	public.HandleFunc("GET /{$}", asset("login.html", "text/html"))
	public.HandleFunc("GET /login.js", asset("login.js", "text/javascript"))
	public.HandleFunc("GET /app.css", asset("app.css", "text/css"))
	protected := http.NewServeMux()
	protected.HandleFunc("GET /console/{$}", asset("index.html", "text/html"))
	protected.HandleFunc("GET /console/app.js", asset("app.js", "text/javascript"))
	backend := http.StripPrefix("/console", api)
	protected.HandleFunc("/console/api/v1/", func(w http.ResponseWriter, r *http.Request) {
		if !consoleRequest(w, r) {
			return
		}
		r = s.scopedRequest(w, r, true)
		if r != nil {
			backend.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), consoleKey{}, true)))
		}
	})
	public.HandleFunc("POST /console/login", func(w http.ResponseWriter, r *http.Request) {
		if !consoleRequest(w, r) {
			return
		}
		if c == nil || c.username == "" || len(c.hash) == 0 {
			writeError(w, 403, "login_disabled", "请在 app.yaml 中配置后台账号和密码并重启服务。")
			return
		}
		c.login(w, r, s.Now())
	})
	public.HandleFunc("/console/", func(w http.ResponseWriter, r *http.Request) {
		id := sessionID(r)
		if r.Method == "POST" && r.URL.Path == "/console/logout" {
			if !consoleRequest(w, r) {
				return
			}
			if c != nil {
				c.revoke(id)
			}
			setSession(w, r, "", -1)
			writeJSON(w, 200, map[string]bool{"ok": true})
			return
		}
		if c == nil || !c.valid(id, s.Now()) {
			if r.URL.Path == "/console/" && r.Method == "GET" {
				http.Redirect(w, r, "/", http.StatusSeeOther)
				return
			}
			writeError(w, 401, "unauthorized", "请重新登录。")
			return
		}
		protected.ServeHTTP(w, r)
	})
	return http.NewCrossOriginProtection().Handler(public)
}

func consoleRequest(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("X-HoneyHit-Console") != "1" || r.Header.Get("Authorization") != "" {
		writeError(w, 403, "forbidden", "请从后台页面发起请求。")
		return false
	}
	return true
}

func sessionID(r *http.Request) string {
	if cookie, err := r.Cookie(sessionName); err == nil {
		return cookie.Value
	}
	return ""
}

func setSession(w http.ResponseWriter, r *http.Request, id string, age int) {
	http.SetCookie(w, &http.Cookie{Name: sessionName, Value: id, Path: "/console/", HttpOnly: true,
		Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode, MaxAge: age})
}

func (c *console) valid(id string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return now.Before(c.sessions[id])
}

func (c *console) revoke(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.sessions, id)
}

func (c *console) login(w http.ResponseWriter, r *http.Request, now time.Time) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !readSettings(w, r, &in) {
		return
	}
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	default:
		writeError(w, 429, "busy", "登录繁忙，请稍后重试。")
		return
	}
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	if !c.reserve(ip, now) {
		writeError(w, 429, "rate_limit", "登录尝试过多，请 5 分钟后重试。")
		return
	}
	if len(in.Password) > 72 || bcrypt.CompareHashAndPassword(c.hash, []byte(in.Password)) != nil || strings.TrimSpace(in.Username) != c.username {
		writeError(w, 401, "unauthorized", "账号或密码错误。")
		return
	}
	var raw [32]byte
	rand.Read(raw[:])
	id := hex.EncodeToString(raw[:])
	c.mu.Lock()
	delete(c.failures, ip)
	delete(c.sessions, sessionID(r))
	for k, exp := range c.sessions {
		if !now.Before(exp) {
			delete(c.sessions, k)
		}
	}
	if len(c.sessions) >= 128 {
		c.mu.Unlock()
		writeError(w, 429, "busy", "登录会话已满，请稍后重试。")
		return
	}
	c.sessions[id] = now.Add(sessionTTL)
	c.mu.Unlock()
	setSession(w, r, id, int(sessionTTL.Seconds()))
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (c *console) reserve(ip string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, f := range c.failures {
		if !now.Before(f.until) {
			delete(c.failures, k)
		}
	}
	f := c.failures[ip]
	if f.count >= 5 || f.count == 0 && len(c.failures) >= 4096 {
		return false
	}
	f.count++
	f.until = now.Add(5 * time.Minute)
	c.failures[ip] = f
	return true
}
