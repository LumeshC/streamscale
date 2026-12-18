package mail

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeServer is a minimal SMTP server: it records one message per connection.
type fakeServer struct {
	ln       net.Listener
	starttls bool
	mu       sync.Mutex
	got      []string // DATA of each message
	rcpt     []string
}

func newFakeServer(t *testing.T, starttls bool) *fakeServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeServer{ln: ln, starttls: starttls}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	return s
}

func (s *fakeServer) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	w := func(line string) { _, _ = c.Write([]byte(line + "\r\n")) }
	w("220 fake ESMTP")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.ToUpper(strings.TrimSpace(line))
		switch {
		case strings.HasPrefix(cmd, "EHLO"):
			if s.starttls {
				w("250-fake")
				w("250 STARTTLS")
			} else {
				w("250 fake")
			}
		case strings.HasPrefix(cmd, "MAIL FROM"):
			w("250 ok")
		case strings.HasPrefix(cmd, "RCPT TO"):
			s.mu.Lock()
			s.rcpt = append(s.rcpt, strings.TrimSpace(line[len("RCPT TO:"):]))
			s.mu.Unlock()
			w("250 ok")
		case cmd == "DATA":
			w("354 go on")
			var b bytes.Buffer
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				b.WriteString(l)
			}
			s.mu.Lock()
			s.got = append(s.got, b.String())
			s.mu.Unlock()
			w("250 queued")
		case cmd == "QUIT":
			w("221 bye")
			return
		default:
			w("502 no")
		}
	}
}

func TestSMTPSendsAPlainTextMessage(t *testing.T) {
	srv := newFakeServer(t, false)
	s := &SMTP{Addr: srv.ln.Addr().String(), From: "no-reply@example.com", TLS: TLSNone, Timeout: 5 * time.Second}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	err := s.Send(context.Background(), Message{To: "ada@example.com", Subject: "Grüße\r\nBcc: x@evil.example",
		Text: "line one\n.starts with a dot\nhttps://app.example.com/reset?token=abc"})
	if err != nil {
		t.Fatal(err)
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.got) != 1 || srv.rcpt[0] != "<ada@example.com>" {
		t.Fatalf("got %d messages, rcpt %v", len(srv.got), srv.rcpt)
	}
	m := srv.got[0]
	for _, want := range []string{"From: <no-reply@example.com>\r\n", "To: ada@example.com\r\n",
		"Content-Type: text/plain; charset=utf-8\r\n", "\r\n\r\nline one\r\n", "..starts with a dot\r\n",
		"token=abc\r\n"} {
		if !strings.Contains(m, want) {
			t.Fatalf("message lacks %q:\n%s", want, m)
		}
	}
	if strings.Contains(m, "\r\nBcc:") {
		t.Fatalf("subject injected a header:\n%s", m)
	}
}

func TestSMTPRefusesToSendWithoutTheTLSItWasToldToUse(t *testing.T) {
	srv := newFakeServer(t, false)
	s := &SMTP{Addr: srv.ln.Addr().String(), From: "no-reply@example.com", TLS: TLSStartTLS, Timeout: 5 * time.Second}
	err := s.Send(context.Background(), Message{To: "ada@example.com", Subject: "s", Text: "t"})
	if err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("err = %v", err)
	}
	if len(srv.got) != 0 {
		t.Fatal("sent in the clear")
	}
}

func TestValidate(t *testing.T) {
	for _, c := range []SMTP{
		{Addr: "mail", From: "a@b.c", TLS: TLSNone},
		{Addr: "mail:25", From: "nobody", TLS: TLSNone},
		{Addr: "mail:25", From: "a@b.c", TLS: "maybe"},
		{Addr: "mail:25", From: "a@b.c", TLS: TLSNone, Username: "u"},
	} {
		if err := c.Validate(); err == nil {
			t.Errorf("%+v: no error", c)
		}
	}
	if err := (&SMTP{Addr: "smtp.example.com:587", From: "StreamScale <no-reply@example.com>", TLS: TLSStartTLS,
		Username: "u", Password: "p"}).Validate(); err != nil {
		t.Errorf("valid settings: %v", err)
	}
}

type flaky struct {
	mu    sync.Mutex
	fails int
	calls int
	done  chan struct{}
}

func (f *flaky) Send(context.Context, Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.calls <= f.fails {
		return errors.New("server busy")
	}
	close(f.done)
	return nil
}

func TestQueueRetries(t *testing.T) {
	var logs bytes.Buffer
	f := &flaky{fails: 2, done: make(chan struct{})}
	q := NewQueue(f, slog.New(slog.NewTextHandler(&logs, nil)), 4)
	q.Backoff = time.Millisecond
	results := make(chan bool, 1)
	q.OnResult = func(ok bool) { results <- ok }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.Run(ctx)
	q.Enqueue(Message{To: "ada@example.com", Subject: "s", Text: "secret-link", Ref: "reset user 1234"})
	select {
	case ok := <-results:
		if !ok || f.calls != 3 {
			t.Fatalf("ok=%v calls=%d", ok, f.calls)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("not sent")
	}
	if strings.Contains(logs.String(), "secret-link") || strings.Contains(logs.String(), "ada@example.com") {
		t.Fatalf("logged the text or the address:\n%s", logs.String())
	}
}

func TestQueueDropsWhenFull(t *testing.T) {
	q := NewQueue(&flaky{done: make(chan struct{})}, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), 1)
	if !q.Enqueue(Message{Ref: "a"}) || q.Enqueue(Message{Ref: "b"}) {
		t.Fatal("a queue of one took two or none")
	}
}
