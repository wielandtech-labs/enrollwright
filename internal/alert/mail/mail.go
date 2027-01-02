// SPDX-License-Identifier: AGPL-3.0-or-later

// Package mail sends alerts by email, over SMTP with TLS.
package mail

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/smtp"
	"net/textproto"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/alert"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// timeout is for the whole conversation with the server.
const timeout = 30 * time.Second

// implicitTLS is the port where TLS starts at once. On every other port the server
// has to offer STARTTLS.
const implicitTLS = 465

// Sender sends email. All addresses must be plain ASCII without line breaks, as the
// settings loader makes sure.
type Sender struct {
	Host     string
	Port     int
	From     string
	To       []string
	Username string // empty for no sign-in
	Password core.Secret
	Roots    *x509.CertPool // nil for those of the system
}

var _ alert.Sender = (*Sender)(nil)

// Check connects and signs in, but sends nothing.
func (s *Sender) Check(ctx context.Context) error {
	return s.talk(ctx, func(c *smtp.Client) error { return c.Quit() })
}

// Send sends the message to everyone.
func (s *Sender) Send(ctx context.Context, m alert.Message) error {
	return s.talk(ctx, func(c *smtp.Client) error { return s.send(c, m) })
}

func (s *Sender) send(c *smtp.Client, m alert.Message) error {
	if err := c.Mail(s.From); err != nil {
		return fmt.Errorf("the mail server refused the address in alerts.email.from: %w", err)
	}
	var refused []string
	var refusal error
	for _, to := range s.To {
		if err := c.Rcpt(to); err != nil {
			if _, answered := errors.AsType[*textproto.Error](err); !answered {
				return fmt.Errorf("the connection to the mail server broke: %w", err)
			}
			refused, refusal = append(refused, to), err
		}
	}
	if len(refused) == len(s.To) {
		return fmt.Errorf("the mail server refused every address in alerts.email.to: %w", refusal)
	}
	body, err := c.Data()
	if err != nil {
		return fmt.Errorf("the mail server refused the message: %w", err)
	}
	if _, err := body.Write(s.format(m)); err != nil {
		return fmt.Errorf("the connection to the mail server broke: %w", err) // without its end, the message doesn't count
	}
	if err := body.Close(); err != nil {
		if _, answered := errors.AsType[*textproto.Error](err); answered {
			return fmt.Errorf("the mail server refused the message: %w", err)
		}
		return &alert.Unsure{Err: fmt.Errorf("the mail server did not confirm the message: %w", err)}
	}
	_ = c.Quit() // the message is delivered
	if len(refused) > 0 {
		return &alert.Unsure{Err: fmt.Errorf("the mail server refused %s: %w", strings.Join(refused, ", "), refusal)}
	}
	return nil
}

// talk connects, turns on TLS and signs in.
func (s *Sender) talk(ctx context.Context, do func(*smtp.Client) error) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	address := net.JoinHostPort(s.Host, strconv.Itoa(s.Port))
	conn, err := new(net.Dialer).DialContext(ctx, "tcp", address)
	if err != nil {
		return fmt.Errorf("connect to the mail server: %w", err)
	}
	// Closing the connection ends whatever waits for the server.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	defer func() { _ = conn.Close() }()

	encryption := &tls.Config{ServerName: s.Host, RootCAs: s.Roots, MinVersion: tls.VersionTLS12}
	if s.Port == implicitTLS {
		secure := tls.Client(conn, encryption)
		if err := secure.HandshakeContext(ctx); err != nil {
			return fmt.Errorf("start TLS with the mail server: %w", err)
		}
		conn = secure
	}
	c, err := smtp.NewClient(conn, s.Host)
	if err != nil {
		return fmt.Errorf("talk to the mail server: %w", err)
	}
	// Relays such as Google's look for one of the district's domains here, and refuse
	// "localhost", which is what Go says otherwise.
	_, domain, _ := strings.Cut(s.From, "@")
	if err := c.Hello(domain); err != nil {
		return fmt.Errorf("talk to the mail server: %w", err)
	}
	if s.Port != implicitTLS {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errors.New("the mail server offers no encryption (STARTTLS), so nothing was sent")
		}
		if err := c.StartTLS(encryption); err != nil {
			return fmt.Errorf("start TLS with the mail server: %w", err)
		}
	}
	if s.Username != "" {
		if err := s.signIn(c); err != nil {
			return err
		}
	}
	return do(c)
}

func (s *Sender) signIn(c *smtp.Client) error {
	ok, offered := c.Extension("AUTH")
	methods := strings.Fields(strings.ToUpper(offered))
	var auth smtp.Auth
	switch {
	case ok && slices.Contains(methods, "PLAIN"):
		auth = smtp.PlainAuth("", s.Username, s.Password.Reveal(), s.Host)
	case ok && slices.Contains(methods, "LOGIN"):
		auth = &login{s.Username, s.Password}
	default:
		return errors.New("the mail server doesn't take a password here. If it knows this server by its address, remove alerts.email.username")
	}
	if err := c.Auth(auth); err != nil {
		if answer, answered := errors.AsType[*textproto.Error](err); answered {
			// The rest of the answer could repeat what was sent.
			return fmt.Errorf("the mail server refused the username or the password (code %d)", answer.Code)
		}
		return errors.New("signing in to the mail server failed")
	}
	return nil
}

// login is the older way to send a password, which some Exchange servers need. It is
// used only after TLS has started.
type login struct {
	username string
	password core.Secret
}

func (l *login) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS {
		return "", nil, errors.New("no encryption")
	}
	return "LOGIN", nil, nil
}

func (l *login) Next(question []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	switch strings.ToLower(strings.TrimSuffix(string(question), ":")) {
	case "username", "user name":
		return []byte(l.username), nil
	case "password":
		return []byte(l.password.Reveal()), nil
	}
	return nil, errors.New("the mail server asked something unknown")
}

func (s *Sender) format(m alert.Message) []byte {
	_, domain, _ := strings.Cut(s.From, "@")
	var b bytes.Buffer
	for _, header := range [][2]string{
		{"From", "Enrollwright <" + s.From + ">"},
		{"To", strings.Join(s.To, ",\r\n ")},
		{"Subject", mime.QEncoding.Encode("utf-8", "Enrollwright: "+m.Title)},
		{"Date", m.At.Format(time.RFC1123Z)},
		{"Message-ID", "<" + m.ID + "@" + domain + ">"},
		{"Auto-Submitted", "auto-generated"}, // no answers from people who are away
		{"MIME-Version", "1.0"},
		{"Content-Type", "text/plain; charset=utf-8"},
		{"Content-Transfer-Encoding", "quoted-printable"},
	} {
		b.WriteString(header[0] + ": " + header[1] + "\r\n")
	}
	b.WriteString("\r\n")
	text := quotedprintable.NewWriter(&b)
	_, _ = text.Write([]byte(m.Text())) // writing to memory can't fail
	_ = text.Close()
	return b.Bytes()
}
