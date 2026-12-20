// Package sshbait implements the SSH password bait (docs/api.md §1.1): every
// password is rejected, and passwords matching a registered bait are recorded.
package sshbait

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"log/slog"
	"math/big"
	"net"
	"net/netip"
	"time"

	"golang.org/x/crypto/ssh"

	"honeyhit/internal/model"
	"honeyhit/internal/store"
)

const (
	Banner       = "SSH-2.0-OpenSSH_8.9p1 Ubuntu-3ubuntu0.10"
	maxAuthTries = 6
	connDeadline = 2 * time.Minute
	maxConns     = 1024
)

var errDenied = errors.New("permission denied")

type Server struct {
	Store    *store.Store
	HostKeys []ssh.Signer
	Logger   *slog.Logger
	// Delay returns the pause before each failure; defaults to 0.5–2s.
	Delay func() time.Duration
	Now   func() time.Time
}

// Serve accepts connections on l until it is closed.
func (s *Server) Serve(l net.Listener) error {
	// Closing the listener must also retire already accepted connections.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sem := make(chan struct{}, maxConns)
	for {
		c, err := l.Accept()
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			return err
		}
		select {
		case sem <- struct{}{}:
			go func() {
				defer func() { <-sem }()
				stop := context.AfterFunc(ctx, func() { c.Close() })
				defer stop()
				s.handle(c)
			}()
		default:
			c.Close()
		}
	}
}

func (s *Server) handle(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(connDeadline))
	ip, port := remote(c.RemoteAddr())

	attempts := 0
	cfg := &ssh.ServerConfig{
		ServerVersion: Banner,
		MaxAuthTries:  maxAuthTries,
		// Only password auth is offered; publickey and keyboard-interactive
		// are rejected because their callbacks are nil.
		PasswordCallback: func(meta ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			attempts++
			s.observe(meta, string(pw), attempts, ip, port)
			time.Sleep(s.delay())
			return nil, errDenied
		},
	}
	for _, k := range s.HostKeys {
		cfg.AddHostKey(k)
	}
	if conn, _, _, err := ssh.NewServerConn(c, cfg); err == nil {
		conn.Close() // unreachable: no credential is ever accepted
	}
}

func (s *Server) observe(meta ssh.ConnMetadata, pw string, attempt int, ip string, port int) {
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	observed := now()
	ctx := context.Background()

	var baitID string
	if model.ValidValue(model.KindSSHPassword, pw) {
		id, ok, err := s.Store.LookupBait(ctx, model.KindSSHPassword, pw)
		if err != nil {
			s.Logger.Error("ssh: bait lookup failed", "err", err)
			return
		}
		if ok {
			baitID = id
		}
	}
	if baitID == "" {
		s.Store.IncUnmatched(model.ChannelSSH, observed)
		return
	}

	hit := &model.Hit{
		BaitID:     baitID,
		Kind:       model.KindSSHPassword,
		Channel:    model.ChannelSSH,
		ObservedAt: model.Time(observed),
		SourceIP:   ip,
		SourcePort: port,
		SSH: &model.SSHDetail{
			Username:      meta.User(),
			ClientVersion: string(meta.ClientVersion()),
			AttemptInConn: attempt,
		},
	}
	recorded, err := s.Store.RecordHit(ctx, hit)
	if err != nil {
		s.Logger.Error("ssh: record hit failed", "bait_id", baitID, "err", err)
		return
	}
	if recorded {
		s.Logger.Info("bait hit", "hit_id", hit.HitID, "bait_id", baitID, "kind", model.KindSSHPassword,
			"channel", model.ChannelSSH, "source_ip", ip, "username", meta.User())
	}
}

func (s *Server) delay() time.Duration {
	if s.Delay != nil {
		return s.Delay()
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1500))
	if err != nil {
		return time.Second
	}
	return 500*time.Millisecond + time.Duration(n.Int64())*time.Millisecond
}

func remote(a net.Addr) (string, int) {
	ap, err := netip.ParseAddrPort(a.String())
	if err != nil {
		return a.String(), 0
	}
	return ap.Addr().Unmap().String(), int(ap.Port())
}

// LoadOrCreateHostKeys returns persistent ed25519, ECDSA P-256 and RSA-3072
// host keys, generating them on first start, like a stock OpenSSH install.
func LoadOrCreateHostKeys(ctx context.Context, st *store.Store) ([]ssh.Signer, error) {
	gens := []struct {
		name string
		gen  func() (any, error)
	}{
		{"ssh_host_ed25519_key", func() (any, error) { _, k, err := ed25519.GenerateKey(rand.Reader); return k, err }},
		{"ssh_host_ecdsa_key", func() (any, error) { return ecdsa.GenerateKey(elliptic.P256(), rand.Reader) }},
		{"ssh_host_rsa_key", func() (any, error) { return rsa.GenerateKey(rand.Reader, 3072) }},
	}
	var signers []ssh.Signer
	for _, g := range gens {
		pemBytes, err := st.MetaOrCreate(ctx, g.name, func() ([]byte, error) {
			k, err := g.gen()
			if err != nil {
				return nil, err
			}
			der, err := x509.MarshalPKCS8PrivateKey(k)
			if err != nil {
				return nil, err
			}
			return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
		})
		if err != nil {
			return nil, err
		}
		signer, err := ssh.ParsePrivateKey(pemBytes)
		if err != nil {
			return nil, err
		}
		signers = append(signers, signer)
	}
	return signers, nil
}
