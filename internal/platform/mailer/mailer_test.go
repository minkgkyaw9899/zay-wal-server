package mailer

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/mail"
	"strings"
	"sync"
	"testing"
	"time"
)

var discard = slog.New(slog.NewJSONHandler(io.Discard, nil))

// tlsServer is a minimal implicit-TLS SMTP server, the shape of smtp.resend.com:465.
type tlsServer struct {
	addr   net.Addr
	pool   *x509.CertPool
	mu     sync.Mutex
	auth   string
	rcpt   []string
	data   string
	closed chan struct{}
}

func newTLSServer(t *testing.T) *tlsServer {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		DNSNames: []string{"localhost"}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true}
	der, _ := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}})
	if err != nil {
		t.Fatal(err)
	}
	s := &tlsServer{addr: ln.Addr(), pool: pool, closed: make(chan struct{})}
	go func() {
		defer close(s.closed)
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r, w := bufio.NewReader(c), func(l string) { _, _ = c.Write([]byte(l + "\r\n")) }
		w("220 test ESMTP")
		inData := false
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			s.mu.Lock()
			switch {
			case inData:
				if line == "." {
					inData = false
					s.mu.Unlock()
					w("250 queued")
					continue
				}
				s.data += line + "\n"
			case strings.HasPrefix(line, "EHLO"):
				s.mu.Unlock()
				w("250-test")
				w("250 AUTH PLAIN")
				continue
			case strings.HasPrefix(line, "AUTH PLAIN"):
				s.auth = strings.TrimPrefix(line, "AUTH PLAIN ")
				s.mu.Unlock()
				w("235 ok")
				continue
			case strings.HasPrefix(line, "RCPT TO:"):
				s.rcpt = append(s.rcpt, line)
			case line == "DATA":
				inData = true
				s.mu.Unlock()
				w("354 go")
				continue
			case line == "QUIT":
				s.mu.Unlock()
				w("221 bye")
				return
			}
			s.mu.Unlock()
			w("250 ok")
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return s
}

func TestSMTPImplicitTLSWithAuthAndVerification(t *testing.T) {
	srv := newTLSServer(t)
	_, port, _ := net.SplitHostPort(srv.addr.String())
	p := 0
	for _, c := range port {
		p = p*10 + int(c-'0')
	}
	cfg := SMTPConfig{Host: "localhost", Port: p, Username: "resend", Password: "re_fake_key_for_test", From: "ZayWal <onboarding@resend.dev>", TLSMode: "tls", RootCAs: srv.pool}
	err := NewSMTP(cfg).Send(context.Background(), Message{To: "demo@example.com", Subject: "Your code", Body: "Code 123456\nမြန်မာ\n"})
	if err != nil {
		t.Fatal(err)
	}
	<-srv.closed
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if want := base64.StdEncoding.EncodeToString([]byte("\x00resend\x00re_fake_key_for_test")); srv.auth != want {
		t.Fatalf("AUTH PLAIN credentials not sent as expected: %q", srv.auth)
	}
	if len(srv.rcpt) != 1 || !strings.Contains(srv.rcpt[0], "demo@example.com") {
		t.Fatalf("rcpt %v", srv.rcpt)
	}
	for _, h := range []string{"From: ", "To: ", "Subject: ", "Content-Transfer-Encoding: base64", `charset="utf-8"`} {
		if !strings.Contains(srv.data, h) {
			t.Fatalf("message lacks %q:\n%s", h, srv.data)
		}
	}
}

func TestSMTPRefusesUntrustedCertificate(t *testing.T) {
	srv := newTLSServer(t)
	_, port, _ := net.SplitHostPort(srv.addr.String())
	p := 0
	for _, c := range port {
		p = p*10 + int(c-'0')
	}
	// No RootCAs: the test CA is unknown, so verification must fail. It must never fall back.
	err := NewSMTP(SMTPConfig{Host: "localhost", Port: p, From: "a@b.co", TLSMode: "tls"}).Send(context.Background(), Message{To: "demo@example.com", Subject: "x", Body: "y"})
	if err == nil {
		t.Fatal("connected to a server with an untrusted certificate")
	}
}

func TestMessageHeadersCannotBeInjected(t *testing.T) {
	from := mustAddr("ZayWal <a@b.co>")
	b := string(buildMessage(from, mustAddr("demo@example.com"), Message{Subject: "Hi\r\nBcc: evil@example.com", Body: "x"}))
	head := b[:strings.Index(b, "\r\n\r\n")]
	if strings.Contains(head, "\nBcc:") {
		t.Fatalf("header injection:\n%s", head)
	}
}

type flaky struct {
	mu    sync.Mutex
	fails int
	got   []Message
}

func (f *flaky) Send(_ context.Context, m Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fails > 0 {
		f.fails--
		return io.ErrUnexpectedEOF
	}
	f.got = append(f.got, m)
	return nil
}

func TestQueueRetriesAndDrains(t *testing.T) {
	f := &flaky{fails: 2}
	q := NewQueue(f, discard, nil, 1, 8)
	q.backoffs = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	q.Enqueue(Message{To: "demo@example.com", Subject: "s", Body: "b"})
	if err := q.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.got) != 1 {
		t.Fatalf("delivered %d, want 1 after two failures", len(f.got))
	}
	if q.Enqueue(Message{To: "demo@example.com"}) {
		t.Fatal("enqueue after shutdown must be refused")
	}
}

func TestQueueAllowlistDropsOthers(t *testing.T) {
	f := &flaky{}
	q := NewQueue(f, discard, []string{"Dev@Example.com"}, 1, 8)
	if !q.Enqueue(Message{To: "dev@example.com"}) {
		t.Fatal("allowed address refused")
	}
	if q.Enqueue(Message{To: "stranger@example.com"}) {
		t.Fatal("address outside the allowlist was accepted")
	}
	_ = q.Shutdown(context.Background())
	if len(f.got) != 1 || f.got[0].To != "dev@example.com" {
		t.Fatalf("delivered %+v", f.got)
	}
}

func TestQueueFullDropsWithoutBlocking(t *testing.T) {
	block := make(chan struct{})
	q := NewQueue(senderFunc(func(context.Context, Message) error { <-block; return nil }), discard, nil, 1, 1)
	defer close(block)
	dropped := 0
	for i := 0; i < 10; i++ {
		if !q.Enqueue(Message{To: "demo@example.com"}) {
			dropped++
		}
	}
	if dropped == 0 {
		t.Fatal("a full queue must drop, not block")
	}
}

type senderFunc func(context.Context, Message) error

func (f senderFunc) Send(ctx context.Context, m Message) error { return f(ctx, m) }

func mustAddr(s string) *mail.Address {
	a, err := mail.ParseAddress(s)
	if err != nil {
		panic(err)
	}
	return a
}

func TestHTMLMessageIsMultipartAlternative(t *testing.T) {
	from := mustAddr("ZayWal <noreply@example.com>")
	b := string(buildMessage(from, mustAddr("demo@example.com"), Message{Subject: "s", Body: "plain မြန်မာ", HTML: "<p>html</p>"}))
	for _, want := range []string{"multipart/alternative; boundary=", "Content-Type: text/plain; charset=\"utf-8\"", "Content-Type: text/html; charset=\"utf-8\""} {
		if !strings.Contains(b, want) {
			t.Fatalf("missing %q", want)
		}
	}
	if strings.Count(b, "--zw-") != 3 { // two part starts and the closing line
		t.Fatalf("boundary count wrong")
	}
}
