package mailbox

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"strconv"
	"time"
)

// Sender: Versand über SMTP (Gmail: smtp.gmail.com, Port 465 mit TLS bzw. 587 mit
// STARTTLS; Anmeldung mit App-Passwort oder XOAUTH2 wie beim Abruf).
type Sender struct {
	Host    string
	Port    int  // leer = 465 bei TLS, sonst 25 (nur localhost)
	TLS     bool // 465: TLS von Anfang an; jeder andere Port: STARTTLS ist Pflicht
	User    string
	Auth    string // AuthPassword, AuthOAuth2
	Secret  string // Passwort bzw. Zugriffstoken (nie ins Log)
	Timeout time.Duration
}

// Send: Nachricht (Outgoing.Build) an die Empfänger des Umschlags.
func (s Sender) Send(ctx context.Context, from string, rcpts []string, raw []byte) error {
	if len(rcpts) == 0 {
		return errors.New("kein Empfänger")
	}
	port := s.Port
	if port == 0 {
		port = 25
		if s.TLS {
			port = 465
		}
	}
	if !s.TLS && !isLocal(s.Host) {
		return fmt.Errorf("SMTP ohne TLS nur für localhost – %s", s.Host)
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	addr := net.JoinHostPort(s.Host, strconv.Itoa(port))
	d := &net.Dialer{Timeout: timeout}
	cfg := &tls.Config{ServerName: s.Host, MinVersion: tls.VersionTLS12}
	var conn net.Conn
	var err error
	implicit := s.TLS && port == 465
	if implicit {
		conn, err = (&tls.Dialer{NetDialer: d, Config: cfg}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = d.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("SMTP %s nicht erreichbar: %w", addr, err)
	}
	defer conn.Close()
	deadline := time.Now().Add(timeout + time.Duration(len(raw)/50_000)*time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = conn.SetDeadline(deadline)
	c, err := smtp.NewClient(conn, s.Host)
	if err != nil {
		return fmt.Errorf("SMTP: %w", err)
	}
	defer c.Close()
	if err := c.Hello("localhost"); err != nil {
		return fmt.Errorf("SMTP EHLO: %w", err)
	}
	if !implicit && s.TLS {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errors.New("SMTP: Server bietet kein STARTTLS – Passwort ginge unverschlüsselt über das Netz")
		}
		if err := c.StartTLS(cfg); err != nil {
			return fmt.Errorf("SMTP STARTTLS: %w", err)
		}
	}
	if s.User != "" {
		var a smtp.Auth
		switch s.Auth {
		case AuthOAuth2:
			a = xoauth2Auth{user: s.User, token: s.Secret}
		default:
			a = plainAuth{user: s.User, pass: s.Secret, host: s.Host}
		}
		if err := c.Auth(a); err != nil {
			return fmt.Errorf("%w: SMTP-Anmeldung als %s abgelehnt: %v", ErrAuth, s.User, err)
		}
	}
	if err := c.Mail(from); err != nil {
		return fmt.Errorf("SMTP MAIL FROM: %w", err)
	}
	for _, r := range rcpts {
		if err := c.Rcpt(r); err != nil {
			return fmt.Errorf("SMTP Empfänger %s abgelehnt: %w", r, err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("SMTP DATA: %w", err)
	}
	if _, err := w.Write(raw); err != nil {
		return fmt.Errorf("SMTP senden: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("SMTP nicht angenommen: %w", err)
	}
	return c.Quit()
}

// plainAuth: AUTH PLAIN – auch gegen den Testserver auf localhost ohne TLS
// (net/smtp.PlainAuth verlangt dort TLS bzw. den Namen localhost).
type plainAuth struct{ user, pass, host string }

func (a plainAuth) Start(si *smtp.ServerInfo) (string, []byte, error) {
	if !si.TLS && !isLocal(a.host) {
		return "", nil, errors.New("unverschlüsselte Verbindung")
	}
	return "PLAIN", []byte("\x00" + a.user + "\x00" + a.pass), nil
}

func (a plainAuth) Next(_ []byte, more bool) ([]byte, error) {
	if more {
		return nil, errors.New("unerwartete Rückfrage des Servers")
	}
	return nil, nil
}

// xoauth2Auth: SASL XOAUTH2 (Google).
type xoauth2Auth struct{ user, token string }

func (a xoauth2Auth) Start(*smtp.ServerInfo) (string, []byte, error) {
	return "XOAUTH2", []byte("user=" + a.user + "\x01auth=Bearer " + a.token + "\x01\x01"), nil
}

func (a xoauth2Auth) Next(challenge []byte, more bool) ([]byte, error) {
	if more {
		return []byte{}, nil // Fehlerbeschreibung (JSON) – leere Antwort, Server meldet dann den Fehler
	}
	return nil, nil
}
