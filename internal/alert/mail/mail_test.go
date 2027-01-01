// SPDX-License-Identifier: AGPL-3.0-or-later

package mail

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime/quotedprintable"
	"net"
	"net/http/httptest"
	"net/mail"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/alert"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

const password = "orange-Kettle-41"

// server is a small mail server. Its certificate is for example.com and 127.0.0.1.
type server struct {
	noTLS  bool
	auth   string            // such as "PLAIN LOGIN"
	answer map[string]string // by command, in place of the usual answer; "hang" and "cut" too

	mu       sync.Mutex
	lines    []string // what the client sent, without the message
	message  string
	messages int
	port     int
	roots    *x509.CertPool
}

func (s *server) start(t *testing.T) *server {
	t.Helper()
	web := httptest.NewTLSServer(nil) // for its certificate
	t.Cleanup(web.Close)
	s.roots = x509.NewCertPool()
	s.roots.AddCert(web.Certificate())
	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.port = listener.Addr().(*net.TCPAddr).Port
	var open sync.WaitGroup
	t.Cleanup(func() { _ = listener.Close(); open.Wait() })
	open.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			open.Go(func() {
				defer func() { _ = conn.Close() }()
				s.talk(conn, &tls.Config{Certificates: web.TLS.Certificates, MinVersion: tls.VersionTLS12})
			})
		}
	})
	return s
}

func (s *server) talk(conn net.Conn, encryption *tls.Config) {
	in := bufio.NewReader(conn)
	secure := false
	say := func(text string) { _, _ = fmt.Fprint(conn, text+"\r\n") }
	// reply returns false if the connection is over.
	reply := func(command, usual string) bool {
		switch text := s.answer[command]; text {
		case "hang":
			_, _ = io.Copy(io.Discard, in)
			return false
		case "cut":
			return false
		case "":
			say(usual)
		default:
			say(text)
		}
		return true
	}
	read := func() (string, bool) {
		line, err := in.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		s.mu.Lock()
		defer s.mu.Unlock()
		if err == nil {
			s.lines = append(s.lines, line)
		}
		return line, err == nil
	}
	if !reply("connect", "220 mail") {
		return
	}
	for {
		line, ok := read()
		if !ok {
			return
		}
		command, _, _ := strings.Cut(strings.ToUpper(line), " ")
		usual := "250 ok"
		switch command {
		case "EHLO":
			usual = "250-mail"
			if !secure && !s.noTLS {
				usual += "\r\n250-STARTTLS"
			}
			if s.auth != "" {
				usual += "\r\n250-AUTH " + s.auth
			}
			usual += "\r\n250 8BITMIME"
		case "STARTTLS":
			if !reply(command, "220 go") {
				return
			}
			upgraded := tls.Server(conn, encryption)
			conn, in, secure = upgraded, bufio.NewReader(upgraded), true
			continue
		case "AUTH":
			usual = "235 ok"
			if strings.EqualFold(line, "AUTH LOGIN") {
				say("334 " + base64.StdEncoding.EncodeToString([]byte("Username:")))
				_, _ = read()
				say("334 " + base64.StdEncoding.EncodeToString([]byte("Password:")))
				_, _ = read()
			}
		case "RCPT":
			if text := s.answer[line]; text != "" {
				say(text)
				continue
			}
		case "DATA":
			if !reply(command, "354 go") {
				return
			}
			if s.answer[command] != "" {
				continue
			}
			var text strings.Builder
			for {
				line, err := in.ReadString('\n')
				if err != nil {
					return
				}
				if line == ".\r\n" {
					break
				}
				text.WriteString(strings.TrimPrefix(line, "."))
			}
			s.mu.Lock()
			s.message, s.messages = text.String(), s.messages+1
			s.mu.Unlock()
			command = "END"
		case "QUIT":
			say("221 bye")
			return
		}
		if !reply(command, usual) {
			return
		}
	}
}

func (s *server) got() ([]string, string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.lines), s.message, s.messages
}

func (s *server) sender() *Sender {
	return &Sender{Host: "127.0.0.1", Port: s.port, From: "e@district.example", To: []string{"a@district.example", "b@district.example"}, Roots: s.roots}
}

func message() alert.Message {
	w := alert.Writer{Dashboard: "https://e.district.example", Zone: time.UTC}
	return w.Write(time.Date(2027, 3, 8, 12, 0, 0, 0, time.UTC), alert.Due{New: []alert.Problem{{Kind: alert.PlanWaits, Plan: 7, Changes: 1234}}}, nil)
}

func TestSend(t *testing.T) {
	s := (&server{}).start(t)
	m := message()
	if err := s.sender().Send(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	lines, text, _ := s.got()
	want := []string{"EHLO district.example", "STARTTLS", "EHLO district.example", "MAIL FROM:<e@district.example> BODY=8BITMIME", "RCPT TO:<a@district.example>", "RCPT TO:<b@district.example>", "DATA"}
	if len(lines) < len(want) || !slices.Equal(lines[:len(want)], want) {
		t.Errorf("the client said %q", lines)
	}
	got, err := mail.ReadMessage(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"From": "Enrollwright <e@district.example>", "To": "a@district.example, b@district.example", "Subject": "Enrollwright: " + m.Title,
		"Message-Id": "<" + m.ID + "@district.example>", "Date": "Mon, 08 Mar 2027 12:00:00 +0000", "Auto-Submitted": "auto-generated",
	} {
		if got.Header.Get(name) != want {
			t.Errorf("%s is %q, want %q", name, got.Header.Get(name), want)
		}
	}
	plain, err := io.ReadAll(quotedprintable.NewReader(got.Body))
	if err != nil || strings.ReplaceAll(string(plain), "\r\n", "\n") != m.Text() {
		t.Errorf("the text is %q, %v", plain, err)
	}
}

func TestSignIn(t *testing.T) {
	for _, auth := range []string{"PLAIN LOGIN", "LOGIN", "XOAUTH2"} {
		t.Run(auth, func(t *testing.T) {
			s := (&server{auth: auth}).start(t)
			sender := s.sender()
			sender.Username, sender.Password = "robot", core.NewSecret(password)
			err := sender.Check(t.Context())
			lines, _, messages := s.got()
			if messages != 0 {
				t.Error("the check sent a message")
			}
			if auth == "XOAUTH2" {
				if err == nil || !strings.Contains(err.Error(), "alerts.email.username") {
					t.Errorf("got %v", err)
				}
				return
			}
			want := base64.StdEncoding.EncodeToString([]byte("\x00robot\x00" + password))
			if auth == "LOGIN" {
				want = base64.StdEncoding.EncodeToString([]byte(password))
			}
			if err != nil || !slices.ContainsFunc(lines, func(l string) bool { return strings.HasSuffix(l, want) }) {
				t.Errorf("got %v after %q", err, lines)
			}
		})
	}
}

// The password never leaves without encryption.
func TestEncryption(t *testing.T) {
	for name, s := range map[string]*server{
		"not offered": {noTLS: true, auth: "PLAIN"},
		"refused":     {auth: "PLAIN", answer: map[string]string{"STARTTLS": "454 no"}},
		"wrong name":  {auth: "PLAIN"},
		"not trusted": {auth: "PLAIN"},
	} {
		t.Run(name, func(t *testing.T) {
			s.start(t)
			sender := s.sender()
			sender.Username, sender.Password = "robot", core.NewSecret(password)
			switch name {
			case "wrong name":
				sender.Host = "localhost"
			case "not trusted":
				sender.Roots = x509.NewCertPool()
			}
			if err := sender.Send(t.Context(), message()); err == nil {
				t.Error("it was sent")
			}
			lines, _, messages := s.got()
			if messages != 0 || slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, "AUTH") || strings.HasPrefix(l, "MAIL") }) {
				t.Errorf("the client said %q", lines)
			}
		})
	}
}

func TestFailures(t *testing.T) {
	secret := base64.StdEncoding.EncodeToString([]byte("\x00robot\x00" + password))
	for name, tt := range map[string]struct {
		answer map[string]string
		want   string
		unsure bool
	}{
		"password refused":  {map[string]string{"AUTH": "535 no " + secret + " " + password}, "code 535", false},
		"sender refused":    {map[string]string{"MAIL": "550 no"}, "alerts.email.from", false},
		"all refused":       {map[string]string{"RCPT": "550 no relay"}, "every address in alerts.email.to: 550 \"no relay\"", false},
		"one refused":       {map[string]string{"RCPT TO:<b@district.example>": "550 gone"}, "refused b@district.example: 550 \"gone\"", true},
		"message refused":   {map[string]string{"END": "554 spam"}, "refused the message: 554 \"spam\"", false},
		"data refused":      {map[string]string{"DATA": "451 later"}, "refused the message: 451 \"later\"", false},
		"cut at the end":    {map[string]string{"END": "cut"}, "did not confirm", true},
		"cut before":        {map[string]string{"DATA": "cut"}, "", false},
		"cut at recipients": {map[string]string{"RCPT": "cut"}, "broke", false},
	} {
		t.Run(name, func(t *testing.T) {
			s := (&server{auth: "PLAIN", answer: tt.answer}).start(t)
			sender := s.sender()
			sender.Username, sender.Password = "robot", core.NewSecret(password)
			err := sender.Send(t.Context(), message())
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("got %v", err)
			}
			if _, unsure := errors.AsType[*alert.Unsure](err); unsure != tt.unsure {
				t.Errorf("unsure is %v", unsure)
			}
			if strings.Contains(err.Error(), password) || strings.Contains(err.Error(), secret) {
				t.Errorf("the error has the password: %v", err)
			}
		})
	}
}

// A server that stops answering doesn't hold the sender up.
func TestHangs(t *testing.T) {
	for _, at := range []string{"connect", "EHLO", "MAIL", "END"} {
		t.Run(at, func(t *testing.T) {
			s := (&server{answer: map[string]string{at: "hang"}}).start(t)
			ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
			defer cancel()
			began := time.Now()
			err := s.sender().Send(ctx, message())
			if err == nil || time.Since(began) > 5*time.Second {
				t.Errorf("got %v after %s", err, time.Since(began))
			}
			if _, unsure := errors.AsType[*alert.Unsure](err); unsure != (at == "END") {
				t.Errorf("unsure is %v: %v", unsure, err)
			}
		})
	}
}
