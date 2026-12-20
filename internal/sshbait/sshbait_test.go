package sshbait

import (
	"context"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"honeyhit/internal/model"
	"honeyhit/internal/store"
)

const password = "Nginx@2026xk7"

func TestSSHBait(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.RegisterBaits(ctx, []store.BaitInput{{BaitID: "b_ssh", Kind: model.KindSSHPassword, Value: password}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	keys, err := LoadOrCreateHostKeys(ctx, st)
	if err != nil || len(keys) != 3 {
		t.Fatalf("host keys: %v %d", err, len(keys))
	}
	again, _ := LoadOrCreateHostKeys(ctx, st)
	if string(again[0].PublicKey().Marshal()) != string(keys[0].PublicKey().Marshal()) {
		t.Fatal("host key must persist")
	}

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	srv := &Server{Store: st, HostKeys: keys, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Delay: func() time.Duration { return 0 }}
	go srv.Serve(l)

	tries := 0
	cfg := &ssh.ClientConfig{
		User:          "ubuntu",
		ClientVersion: "SSH-2.0-libssh2_1.10.0",
		// Wrong password first, then the bait: the hit is attempt 2.
		Auth: []ssh.AuthMethod{ssh.RetryableAuthMethod(ssh.PasswordCallback(func() (string, error) {
			tries++
			if tries == 1 {
				return "wrongpassword", nil
			}
			return password, nil
		}), 2)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	}

	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	conn, _, _, err := ssh.NewClientConn(c, l.Addr().String(), cfg)
	if err == nil {
		conn.Close()
		t.Fatal("authentication must always fail")
	}

	hits, _, err := st.ListHits(ctx, 0, 10)
	if err != nil || len(hits) != 1 {
		t.Fatalf("hits: %v %+v", err, hits)
	}
	h := hits[0]
	if h.BaitID != "b_ssh" || h.Channel != "ssh" || h.SSH.Username != "ubuntu" ||
		h.SSH.ClientVersion != "SSH-2.0-libssh2_1.10.0" || h.SSH.AttemptInConn != 2 || h.SourceIP != "127.0.0.1" {
		t.Fatalf("hit: %+v %+v", h, h.SSH)
	}
	counters, _ := st.Counters(ctx, time.Now())
	if counters.UnmatchedSSHAttemptsToday != 1 {
		t.Fatalf("unmatched: %+v", counters)
	}
}

func TestBanner(t *testing.T) {
	ctx := context.Background()
	st, _ := store.Open(filepath.Join(t.TempDir(), "b.db"))
	defer st.Close()
	keys, _ := LoadOrCreateHostKeys(ctx, st)
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	defer l.Close()
	go (&Server{Store: st, HostKeys: keys, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).Serve(l)

	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, len(Banner)+2)
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != Banner+"\r\n" {
		t.Fatalf("banner %q", buf)
	}
}
