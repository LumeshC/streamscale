// Package mail sends the account emails (P0-1): the link that verifies an address, the link that
// resets a password, and notices. Messages carry single-use links, so their text is never logged.
package mail

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net"
	netmail "net/mail"
	"net/smtp"
	"strings"
	"time"
)

// Message is one plain-text email.
type Message struct {
	To      string
	Subject string
	Text    string
	// Ref names the message in logs (e.g. "verify user 1234…"); never the address or the text.
	Ref string
}

// Sender delivers one message.
type Sender interface {
	Send(ctx context.Context, m Message) error
}

// TLS modes of the SMTP connection.
const (
	TLSStartTLS = "starttls" // plain connection upgraded with STARTTLS (port 587); required, not optional
	TLSImplicit = "tls"      // TLS from the start (port 465)
	TLSNone     = "none"     // no TLS: only for a local mail catcher
)

// SMTP sends through one SMTP server.
type SMTP struct {
	Addr     string // host:port
	Username string // empty: no login
	Password string
	From     string // the sender address
	TLS      string // TLSStartTLS, TLSImplicit or TLSNone
	Timeout  time.Duration
}

// Validate checks the settings without connecting.
func (s *SMTP) Validate() error {
	host, port, err := net.SplitHostPort(s.Addr)
	if err != nil || host == "" || port == "" {
		return fmt.Errorf("SMTP address must be host:port")
	}
	if _, err := sender(s.From); err != nil {
		return err
	}
	switch s.TLS {
	case TLSStartTLS, TLSImplicit:
	case TLSNone:
		if s.Username != "" {
			return errors.New("an SMTP login needs TLS")
		}
	default:
		return fmt.Errorf("SMTP TLS must be starttls, tls or none")
	}
	return nil
}

// sender parses From ("StreamScale <no-reply@example.com>" or a bare address).
func sender(from string) (*netmail.Address, error) {
	a, err := netmail.ParseAddress(from)
	if err != nil || !validAddress(a.Address) {
		return nil, fmt.Errorf("sender address is not an email address")
	}
	return a, nil
}

func validAddress(a string) bool {
	at := strings.LastIndexByte(a, '@')
	return at > 0 && at < len(a)-1 && !strings.ContainsAny(a, " \r\n<>,;")
}

// Send delivers m. The whole exchange is bounded by Timeout (default 20 s).
func (s *SMTP) Send(ctx context.Context, m Message) error {
	if !validAddress(m.To) {
		return errors.New("recipient is not an email address")
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	from, err := sender(s.From)
	if err != nil {
		return err
	}
	host, _, _ := net.SplitHostPort(s.Addr)
	d := net.Dialer{}
	var conn net.Conn
	if s.TLS == TLSImplicit {
		conn, err = (&tls.Dialer{NetDialer: &d, Config: &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}}).
			DialContext(ctx, "tcp", s.Addr)
	} else {
		conn, err = d.DialContext(ctx, "tcp", s.Addr)
	}
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("greeting: %w", err)
	}
	defer func() { _ = c.Close() }()
	if s.TLS == TLSStartTLS {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errors.New("the server does not offer STARTTLS")
		}
		if err := c.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
			return fmt.Errorf("starttls: %w", err)
		}
	}
	if s.Username != "" {
		if err := c.Auth(smtp.PlainAuth("", s.Username, s.Password, host)); err != nil {
			return fmt.Errorf("login: %w", err)
		}
	}
	if err := c.Mail(from.Address); err != nil {
		return fmt.Errorf("sender: %w", err)
	}
	if err := c.Rcpt(m.To); err != nil {
		return fmt.Errorf("recipient: %w", err)
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("data: %w", err)
	}
	if _, err := w.Write(Compose(from.String(), m, time.Now())); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("data end: %w", err)
	}
	return c.Quit()
}

// Compose builds the RFC 5322 message: UTF-8 plain text, CRLF line ends.
func Compose(from string, m Message, at time.Time) []byte {
	var b strings.Builder
	header := func(k, v string) { b.WriteString(k + ": " + v + "\r\n") }
	header("From", from)
	header("To", m.To)
	header("Subject", mime.QEncoding.Encode("utf-8", oneLine(m.Subject)))
	header("Date", at.UTC().Format(time.RFC1123Z))
	header("MIME-Version", "1.0")
	header("Content-Type", "text/plain; charset=utf-8")
	header("Content-Transfer-Encoding", "8bit")
	header("Auto-Submitted", "auto-generated")
	b.WriteString("\r\n")
	text := strings.ReplaceAll(strings.ReplaceAll(m.Text, "\r\n", "\n"), "\r", "\n")
	for _, line := range strings.Split(text, "\n") { // net/smtp's data writer does the dot-stuffing
		b.WriteString(line)
		b.WriteString("\r\n")
	}
	return []byte(b.String())
}

func oneLine(s string) string { return strings.NewReplacer("\r", " ", "\n", " ").Replace(s) }

// Queue sends messages in the background so a request never waits for the mail server, and the
// time a request takes does not tell whether an account exists. Messages are kept in memory only:
// if the process stops first, the person asks for a new link.
type Queue struct {
	Sender   Sender
	Log      *slog.Logger
	Attempts int           // default 3
	Backoff  time.Duration // before the second attempt; doubles (default 5 s)
	OnResult func(ok bool) // metrics; may be nil
	ch       chan Message
}

// NewQueue makes a queue that holds at most size messages.
func NewQueue(s Sender, log *slog.Logger, size int) *Queue {
	return &Queue{Sender: s, Log: log, ch: make(chan Message, size)}
}

// Enqueue adds m; false when the queue is full (the message is dropped and logged).
func (q *Queue) Enqueue(m Message) bool {
	select {
	case q.ch <- m:
		return true
	default:
		q.Log.Error("email dropped: queue full", "ref", m.Ref)
		if q.OnResult != nil {
			q.OnResult(false)
		}
		return false
	}
}

// Run sends until ctx ends.
func (q *Queue) Run(ctx context.Context) {
	attempts, backoff := q.Attempts, q.Backoff
	if attempts <= 0 {
		attempts = 3
	}
	if backoff <= 0 {
		backoff = 5 * time.Second
	}
	for {
		select {
		case <-ctx.Done():
			return
		case m := <-q.ch:
			q.send(ctx, m, attempts, backoff)
		}
	}
}

func (q *Queue) send(ctx context.Context, m Message, attempts int, backoff time.Duration) {
	wait := backoff
	for i := 1; ; i++ {
		err := q.Sender.Send(ctx, m)
		if err == nil {
			q.Log.Info("email sent", "ref", m.Ref, "attempts", i)
			if q.OnResult != nil {
				q.OnResult(true)
			}
			return
		}
		if i >= attempts || ctx.Err() != nil {
			q.Log.Error("email not sent", "ref", m.Ref, "attempts", i, "err", err)
			if q.OnResult != nil {
				q.OnResult(false)
			}
			return
		}
		q.Log.Warn("email failed; trying again", "ref", m.Ref, "attempt", i, "err", err)
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			q.Log.Error("email not sent: shutting down", "ref", m.Ref)
			return
		case <-t.C:
		}
		wait *= 2
	}
}
