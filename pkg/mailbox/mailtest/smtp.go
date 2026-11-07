package mailtest

import (
	"bufio"
	"encoding/base64"
	"net"
	"strconv"
	"strings"
	"sync"
)

// Sent: eine angenommene Nachricht.
type Sent struct {
	From string
	To   []string
	Raw  []byte
}

// SMTP: kleiner SMTP-Server im Speicher (ohne TLS, nur 127.0.0.1; AUTH PLAIN und
// XOAUTH2). Optional legt er jede Nachricht wie Gmail im Ordner Gesendet von Box ab.
type SMTP struct {
	User, Pass string
	Tokens     map[string]string // XOAUTH2: Token → Benutzer
	Box        *Server           // Kopie in Gesendet (wie Gmail), nil = keine
	mu         sync.Mutex
	ln         net.Listener
	sent       []Sent
}

// NewSMTP: Server mit Benutzer und Passwort.
func NewSMTP(user, pass string) *SMTP {
	return &SMTP{User: user, Pass: pass, Tokens: map[string]string{}}
}

// Start: lauscht auf 127.0.0.1 und liefert den Port.
func (s *SMTP) Start() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	s.ln = ln
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// Close beendet den Server.
func (s *SMTP) Close() {
	if s.ln != nil {
		s.ln.Close()
	}
}

// Sent: bisher angenommene Nachrichten.
func (s *SMTP) Sent() []Sent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Sent(nil), s.sent...)
}

func (s *SMTP) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	w := func(l string) { c.Write([]byte(l + "\r\n")) }
	w("220 mailtest ESMTP")
	authed := s.User == ""
	var cur Sent
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		cmd := strings.ToUpper(strings.SplitN(line, " ", 2)[0])
		arg := strings.TrimSpace(strings.TrimPrefix(line, strings.SplitN(line, " ", 2)[0]))
		switch cmd {
		case "EHLO", "HELO":
			w("250-mailtest")
			w("250-AUTH PLAIN XOAUTH2")
			w("250 8BITMIME")
		case "AUTH":
			parts := strings.Fields(arg)
			if len(parts) < 2 {
				w("501 Syntax")
				continue
			}
			dec, _ := base64.StdEncoding.DecodeString(parts[1])
			switch strings.ToUpper(parts[0]) {
			case "PLAIN":
				f := strings.Split(string(dec), "\x00")
				if len(f) == 3 && f[1] == s.User && f[2] == s.Pass {
					authed = true
					w("235 ok")
				} else {
					w("535 5.7.8 Username and Password not accepted")
				}
			case "XOAUTH2":
				var user, tok string
				for _, kv := range strings.Split(string(dec), "\x01") {
					if v, ok := strings.CutPrefix(kv, "user="); ok {
						user = v
					}
					if v, ok := strings.CutPrefix(kv, "auth=Bearer "); ok {
						tok = v
					}
				}
				if u, ok := s.Tokens[tok]; ok && u == user {
					authed = true
					w("235 ok")
				} else {
					w("535 5.7.8 invalid token")
				}
			default:
				w("504 unsupported")
			}
		case "MAIL":
			if !authed {
				w("530 5.7.0 Authentication Required")
				continue
			}
			cur = Sent{From: addrArg(arg)}
			w("250 ok")
		case "RCPT":
			cur.To = append(cur.To, addrArg(arg))
			w("250 ok")
		case "DATA":
			w("354 go ahead")
			var b strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" || l == ".\n" {
					break
				}
				b.WriteString(strings.TrimPrefix(l, "."))
			}
			cur.Raw = []byte(b.String())
			s.mu.Lock()
			s.sent = append(s.sent, cur)
			n := len(s.sent)
			s.mu.Unlock()
			if s.Box != nil {
				s.Box.AddSent(cur.Raw)
			}
			w("250 ok " + strconv.Itoa(n))
		case "RSET", "NOOP":
			w("250 ok")
		case "QUIT":
			w("221 bye")
			return
		default:
			w("502 unknown")
		}
	}
}

func addrArg(a string) string {
	if i := strings.Index(a, "<"); i >= 0 {
		if j := strings.Index(a[i:], ">"); j > 0 {
			return strings.ToLower(a[i+1 : i+j])
		}
	}
	return ""
}
