// Package mailer sends email through SMTP behind an asynchronous retrying queue.
// It never logs recipient addresses, subjects or bodies.
package mailer

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Message is one email. Body is the plain text part. When HTML is set the mail is sent as
// multipart/alternative with both parts, so clients that cannot show HTML still read the text.
type Message struct{ To, Subject, Body, HTML string }

type Sender interface {
	Send(ctx context.Context, m Message) error
}

type SMTPConfig struct {
	Host, Username, Password, From, TLSMode string // TLSMode: none | starttls | tls
	Port                                    int
	// RootCAs optionally replaces the system roots (private CA, tests). Verification stays on.
	RootCAs *x509.CertPool
}

type SMTP struct{ cfg SMTPConfig }

func NewSMTP(c SMTPConfig) *SMTP { return &SMTP{cfg: c} }

func clean(s string) string { return strings.NewReplacer("\r", "", "\n", "").Replace(s) }

func (s *SMTP) Send(ctx context.Context, m Message) error {
	from, err := mail.ParseAddress(s.cfg.From)
	if err != nil {
		return errors.New("smtp: invalid from address")
	}
	to, err := mail.ParseAddress(m.To)
	if err != nil {
		return errors.New("smtp: invalid recipient")
	}
	addr := net.JoinHostPort(s.cfg.Host, strconv.Itoa(s.cfg.Port))
	d := net.Dialer{Timeout: 10 * time.Second}
	tlsCfg := &tls.Config{ServerName: s.cfg.Host, MinVersion: tls.VersionTLS12, RootCAs: s.cfg.RootCAs} // verification stays on

	var conn net.Conn
	if s.cfg.TLSMode == "tls" {
		conn, err = (&tls.Dialer{NetDialer: &d, Config: tlsCfg}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = d.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return errors.New("smtp: connect failed")
	}
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	c, err := smtp.NewClient(conn, s.cfg.Host)
	if err != nil {
		_ = conn.Close()
		return errors.New("smtp: handshake failed")
	}
	defer c.Close()
	if s.cfg.TLSMode == "starttls" {
		if err := c.StartTLS(tlsCfg); err != nil {
			return errors.New("smtp: starttls failed")
		}
	}
	if s.cfg.Username != "" {
		if err := c.Auth(smtp.PlainAuth("", s.cfg.Username, s.cfg.Password, s.cfg.Host)); err != nil {
			return errors.New("smtp: auth failed")
		}
	}
	if err := c.Mail(from.Address); err != nil {
		return errors.New("smtp: sender rejected")
	}
	if err := c.Rcpt(to.Address); err != nil {
		return errors.New("smtp: recipient rejected")
	}
	w, err := c.Data()
	if err != nil {
		return errors.New("smtp: data failed")
	}
	if _, err := w.Write(buildMessage(from, to, m)); err != nil {
		return errors.New("smtp: write failed")
	}
	if err := w.Close(); err != nil {
		return errors.New("smtp: send failed")
	}
	_ = c.Quit()
	return nil
}

func buildMessage(from, to *mail.Address, m Message) []byte {
	var b strings.Builder
	h := func(k, v string) { b.WriteString(k + ": " + clean(v) + "\r\n") }
	h("From", from.String())
	h("To", to.String())
	h("Subject", mime.QEncoding.Encode("utf-8", clean(m.Subject)))
	h("Date", time.Now().UTC().Format(time.RFC1123Z))
	h("MIME-Version", "1.0")
	if m.HTML == "" {
		h("Content-Type", `text/plain; charset="utf-8"`)
		h("Content-Transfer-Encoding", "base64")
		b.WriteString("\r\n")
		writeBase64(&b, m.Body)
		return []byte(b.String())
	}
	rb := make([]byte, 12)
	_, _ = rand.Read(rb)
	boundary := "zw-" + hex.EncodeToString(rb)
	h("Content-Type", `multipart/alternative; boundary="`+boundary+`"`)
	b.WriteString("\r\n")
	for _, part := range []struct{ typ, body string }{{"text/plain", m.Body}, {"text/html", m.HTML}} {
		b.WriteString("--" + boundary + "\r\n")
		b.WriteString("Content-Type: " + part.typ + "; charset=\"utf-8\"\r\n")
		b.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
		writeBase64(&b, part.body)
	}
	b.WriteString("--" + boundary + "--\r\n")
	return []byte(b.String())
}

func writeBase64(b *strings.Builder, body string) {
	enc := base64.StdEncoding.EncodeToString([]byte(body))
	for len(enc) > 76 {
		b.WriteString(enc[:76] + "\r\n")
		enc = enc[76:]
	}
	b.WriteString(enc + "\r\n")
}

// Queue sends messages in the background with retry and backoff.
type Queue struct {
	sender    Sender
	log       *slog.Logger
	allow     map[string]bool
	ch        chan Message
	wg        sync.WaitGroup
	mu        sync.RWMutex
	closed    bool
	backoffs  []time.Duration
	sendCtx   context.Context
	cancelAll context.CancelFunc
}

// NewQueue starts workers. allowlist (lowercase addresses) restricts recipients when non-empty,
// used in dev so a real provider can only mail the developers.
func NewQueue(s Sender, log *slog.Logger, allowlist []string, workers, size int) *Queue {
	q := &Queue{sender: s, log: log, allow: map[string]bool{}, ch: make(chan Message, size),
		backoffs: []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}}
	for _, a := range allowlist {
		q.allow[strings.ToLower(a)] = true
	}
	q.sendCtx, q.cancelAll = context.WithCancel(context.Background())
	for i := 0; i < workers; i++ {
		q.wg.Add(1)
		go q.work()
	}
	return q
}

// Enqueue never blocks. It reports false when the message was dropped.
func (q *Queue) Enqueue(m Message) bool {
	if len(q.allow) > 0 && !q.allow[strings.ToLower(m.To)] {
		q.log.Warn("mail dropped: recipient not in allowlist")
		return false
	}
	q.mu.RLock()
	defer q.mu.RUnlock()
	if q.closed {
		return false
	}
	select {
	case q.ch <- m:
		return true
	default:
		q.log.Error("mail dropped: queue full")
		return false
	}
}

func (q *Queue) work() {
	defer q.wg.Done()
	for m := range q.ch {
		var err error
		for attempt := 0; attempt <= len(q.backoffs); attempt++ {
			if err = q.sender.Send(q.sendCtx, m); err == nil {
				break
			}
			if attempt == len(q.backoffs) || q.sendCtx.Err() != nil {
				break
			}
			select {
			case <-time.After(q.backoffs[attempt]):
			case <-q.sendCtx.Done():
			}
		}
		if err != nil {
			q.log.Error("mail failed", "reason", err.Error())
		}
	}
}

// Shutdown stops accepting mail and drains the queue until ctx ends.
func (q *Queue) Shutdown(ctx context.Context) error {
	q.mu.Lock()
	if !q.closed {
		q.closed = true
		close(q.ch)
	}
	q.mu.Unlock()
	done := make(chan struct{})
	go func() { q.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		q.cancelAll()
		return fmt.Errorf("mail queue did not drain: %w", ctx.Err())
	}
}
