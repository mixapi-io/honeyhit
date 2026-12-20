package admin

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"honeyhit/internal/config"
	"honeyhit/internal/health"
	"honeyhit/internal/httpbait"
	"honeyhit/internal/sshbait"
	"honeyhit/internal/store"
)

const settingsKey = "admin_settings_v1"

type settings struct {
	Allow    []string                  `json:"allow"`
	Services map[string]config.Service `json:"services"`
}

type access struct {
	prefixes []netip.Prefix
	token    [32]byte
}

type listener struct {
	net.Listener
	serve   func(net.Listener) error
	web     *http.Server
	handler atomic.Pointer[httpbait.Handler]
}

func (l *listener) stop() {
	// Serve may not yet have registered the listener with http.Server.
	l.Close()
	if l.web != nil {
		l.web.Close()
	}
}

// Manager serializes configuration changes. Requests use immutable snapshots
// for access checks and proxy handling, even while a new port is being bound.
type Manager struct {
	st      *store.Store
	health  *health.Status
	log     *slog.Logger
	access  atomic.Pointer[access]
	console *console

	mu     sync.Mutex
	cfg    settings
	live   map[string]*listener
	failed map[string]string
	closed bool
}

func NewManager(ctx context.Context, c *config.Config, st *store.Store, hl *health.Status, logger *slog.Logger) (*Manager, error) {
	m := &Manager{
		st: st, health: hl, log: logger,
		console: newConsole(c.WebUsername, c.WebPasswordHash),
		live:    make(map[string]*listener), failed: make(map[string]string),
	}
	data, err := st.GetMeta(ctx, settingsKey)
	var token string
	switch {
	case errors.Is(err, store.ErrNotFound):
		m.cfg = settings{Allow: c.Admin.Allow, Services: c.Services()}
		token, err = config.AdminToken(c.Admin.Token)
		if err == nil {
			err = m.save(ctx, m.cfg)
		}
	case err == nil:
		if err = json.Unmarshal(data, &m.cfg, json.RejectUnknownMembers(true)); err == nil {
			token, err = config.AdminToken("")
		}
	}
	if err != nil {
		return nil, fmt.Errorf("load admin settings: %w", err)
	}
	prefixes, err := config.Allow(m.cfg.Allow)
	if err != nil {
		return nil, err
	}
	m.access.Store(&access{prefixes, sha256.Sum256([]byte(token))})

	m.mu.Lock()
	defer m.mu.Unlock()
	for _, name := range []string{"http", "ssh"} {
		svc := m.cfg.Services[name]
		if err := svc.Validate(name); err != nil {
			return nil, err
		}
	}
	for name, svc := range m.cfg.Services {
		if !svc.Enabled {
			continue
		}
		l, err := m.prepare(ctx, name, svc)
		if err != nil {
			m.fail(name, err)
			continue
		}
		m.start(name, l)
	}
	return m, nil
}

func (m *Manager) save(ctx context.Context, cfg settings) error {
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return m.st.PutMeta(ctx, settingsKey, data)
}

// Bind before committing, and retire the previous
// listener only once the replacement settings have been persisted.
func (m *Manager) apply(ctx context.Context, name string, svc config.Service) (serviceStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return serviceStatus{}, http.ErrServerClosed
	}
	old := m.live[name]
	reuse := svc.Enabled && old != nil && svc.Listen == m.cfg.Services[name].Listen
	var next *listener
	if svc.Enabled && !reuse {
		var err error
		next, err = m.prepare(ctx, name, svc)
		if err != nil {
			return serviceStatus{}, err
		}
	}
	cfg := m.cfg
	cfg.Services = maps.Clone(cfg.Services)
	cfg.Services[name] = svc
	if err := m.save(ctx, cfg); err != nil {
		if next != nil {
			next.stop()
		}
		return serviceStatus{}, err
	}
	m.cfg = cfg
	delete(m.failed, name)
	m.health.Clear(name)
	if reuse {
		if name == "http" {
			m.setHandler(old, svc)
		}
	} else {
		if old != nil {
			delete(m.live, name)
			old.stop()
		}
		if next != nil {
			m.start(name, next)
		}
	}
	return m.status(name), nil
}

func (m *Manager) prepare(ctx context.Context, name string, svc config.Service) (*listener, error) {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", svc.Listen)
	if err != nil {
		return nil, err
	}
	l := &listener{Listener: ln}
	switch name {
	case "http":
		m.setHandler(l, svc)
		l.web = &http.Server{
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				l.handler.Load().ServeHTTP(w, r)
			}),
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       60 * time.Second,
			WriteTimeout:      60 * time.Second,
			IdleTimeout:       60 * time.Second,
			MaxHeaderBytes:    64 << 10,
			ErrorLog:          log.New(io.Discard, "", 0),
		}
		l.serve = l.web.Serve
	case "ssh":
		keys, err := sshbait.LoadOrCreateHostKeys(ctx, m.st)
		if err != nil {
			ln.Close()
			return nil, fmt.Errorf("ssh host keys: %w", err)
		}
		l.serve = (&sshbait.Server{Store: m.st, HostKeys: keys, Logger: m.log}).Serve
	default:
		ln.Close()
		return nil, errors.New("unknown service")
	}
	return l, nil
}

func (m *Manager) setHandler(l *listener, svc config.Service) {
	proxies, _ := svc.Proxies() // already validated
	l.handler.Store(&httpbait.Handler{Store: m.st, Logger: m.log, TrustedProxies: proxies})
}

func (m *Manager) fail(name string, err error) {
	m.log.Error("listener failed", "listener", name, "err", err)
	m.failed[name] = err.Error()
	m.health.Fail(name, err)
}

func (m *Manager) start(name string, l *listener) {
	m.live[name] = l
	m.log.Info("listening", "listener", name, "addr", l.Addr().String())
	go func() {
		err := l.serve(l.Listener)
		m.mu.Lock()
		defer m.mu.Unlock()
		// Superseded listeners must never mark their replacements unhealthy.
		if m.live[name] != l {
			return
		}
		delete(m.live, name)
		l.stop()
		if err == nil {
			err = errors.New("listener exited")
		}
		m.fail(name, err)
	}()
}

func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	for name, l := range m.live {
		delete(m.live, name)
		l.stop()
	}
}

func (m *Manager) surfaces() Surfaces {
	m.mu.Lock()
	defer m.mu.Unlock()
	var web, ssh []string
	var port int
	if m.live["http"] != nil {
		web = m.cfg.Services["http"].AdvertisedHosts
	}
	if l := m.live["ssh"]; l != nil {
		ssh = m.cfg.Services["ssh"].AdvertisedHosts
		_, p, _ := net.SplitHostPort(l.Addr().String())
		port, _ = strconv.Atoi(p)
	}
	return NewSurfaces(web, ssh, port)
}
