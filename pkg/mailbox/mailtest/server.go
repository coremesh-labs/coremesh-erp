// Package mailtest: kleiner IMAP-Server im Speicher für Tests des Posteingangs
// (ohne TLS, nur 127.0.0.1). Er spricht so viel IMAP, wie der Adapter in
// pkg/mailbox braucht, und verhält sich bei Bedarf wie Gmail (X-GM-EXT-1,
// SPECIAL-USE, MOVE, Ordner [Gmail]/…, gleiche Nachricht in mehreren Labels).
package mailtest

import (
	"bufio"
	"encoding/base64"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Msg: eine Nachricht in einem Ordner.
type Msg struct {
	UID  uint32
	Date time.Time
	Raw  []byte
	GMID uint64
}

// Folder: ein Ordner mit Kennzeichen (z. B. `\Sent`).
type Folder struct {
	Name     string
	Attr     string
	Validity uint32
	next     uint32
	Msgs     []*Msg
}

// Server: IMAP im Speicher.
type Server struct {
	User, Pass string
	Gmail      bool // X-GM-EXT-1, SPECIAL-USE, MOVE
	mu         sync.Mutex
	folders    map[string]*Folder
	order      []string
	gmid       uint64
	ln         net.Listener
	Logins     int
	Tokens     map[string]string // OAuth: Zugriffstoken → Benutzer (AUTHENTICATE XOAUTH2)
	Commands   []string          // Befehle ohne Tag (LOGIN ohne Passwort)
}

// New: Server mit INBOX, Gesendet und Papierkorb (Gmail-Namen).
func New(user, pass string, gmail bool) *Server {
	s := &Server{User: user, Pass: pass, Gmail: gmail, folders: map[string]*Folder{}, Tokens: map[string]string{}}
	s.AddFolder("INBOX", "")
	s.AddFolder("[Gmail]/Gesendet", `\Sent`)
	s.AddFolder("[Gmail]/Papierkorb", `\Trash`)
	return s
}

// AddFolder legt einen Ordner an.
func (s *Server) AddFolder(name, attr string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.folders[name] = &Folder{Name: name, Attr: attr, Validity: uint32(len(s.order) + 1), next: 1}
	s.order = append(s.order, name)
}

// Add legt eine Nachricht in den Ordner; liefert UID und Gmail-Kennung.
func (s *Server) Add(folder string, raw []byte, date time.Time) (uint32, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gmid++
	return s.addLocked(folder, raw, date, s.gmid), s.gmid
}

// Label: dieselbe Nachricht (gleiche Gmail-Kennung) zusätzlich in einen Ordner.
func (s *Server) Label(folder string, gmid uint64) uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range s.folders {
		for _, m := range f.Msgs {
			if m.GMID == gmid {
				return s.addLocked(folder, m.Raw, m.Date, gmid)
			}
		}
	}
	return 0
}

func (s *Server) addLocked(folder string, raw []byte, date time.Time, gmid uint64) uint32 {
	f := s.folders[folder]
	m := &Msg{UID: f.next, Date: date, Raw: raw, GMID: gmid}
	f.next++
	f.Msgs = append(f.Msgs, m)
	return m.UID
}

// UIDs: Kennungen im Ordner.
func (s *Server) UIDs(folder string) []uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []uint32
	for _, m := range s.folders[folder].Msgs {
		out = append(out, m.UID)
	}
	return out
}

// Start lauscht auf 127.0.0.1 (freier Port).
func (s *Server) Start() (string, int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", 0, err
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
	a := ln.Addr().(*net.TCPAddr)
	return "127.0.0.1", a.Port, nil
}

// Close beendet den Server.
func (s *Server) Close() {
	if s.ln != nil {
		s.ln.Close()
	}
}

func (s *Server) caps() string {
	c := "IMAP4rev1 UIDPLUS"
	if s.Gmail {
		c += " X-GM-EXT-1 SPECIAL-USE MOVE AUTH=XOAUTH2 SASL-IR"
	}
	return c
}

func (s *Server) serve(c net.Conn) {
	defer c.Close()
	r, w := bufio.NewReader(c), bufio.NewWriter(c)
	out := func(format string, a ...any) { fmt.Fprintf(w, format+"\r\n", a...) }
	out("* OK mailtest bereit")
	w.Flush()
	authed := false
	var sel *Folder
	writable := false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		args := tokens(strings.TrimRight(line, "\r\n"))
		if len(args) < 2 {
			out("* BAD leer")
			w.Flush()
			continue
		}
		tag, verb := args[0], strings.ToUpper(args[1])
		args = args[2:]
		if verb == "UID" && len(args) > 0 {
			verb = "UID " + strings.ToUpper(args[0])
			args = args[1:]
		}
		s.mu.Lock()
		logged := verb + " " + strings.Join(args, " ")
		if verb == "LOGIN" {
			logged = "LOGIN"
		}
		s.Commands = append(s.Commands, strings.TrimSpace(logged))
		s.mu.Unlock()
		ok := func() { out("%s OK fertig", tag) }
		switch {
		case verb == "CAPABILITY":
			out("* CAPABILITY %s", s.caps())
			ok()
		case verb == "LOGIN":
			if len(args) == 2 && args[0] == s.User && args[1] == s.Pass {
				authed = true
				s.mu.Lock()
				s.Logins++
				s.mu.Unlock()
				ok()
			} else {
				out("%s NO [AUTHENTICATIONFAILED] Invalid credentials", tag)
			}
		case verb == "AUTHENTICATE" && len(args) == 2 && strings.EqualFold(args[0], "XOAUTH2"):
			b, _ := base64.StdEncoding.DecodeString(args[1])
			parts := strings.Split(string(b), "\x01")
			user := strings.TrimPrefix(parts[0], "user=")
			tok := ""
			if len(parts) > 1 {
				tok = strings.TrimPrefix(parts[1], "auth=Bearer ")
			}
			s.mu.Lock()
			okTok := s.Tokens[tok] == user && user != ""
			s.mu.Unlock()
			if okTok {
				authed = true
				ok()
				break
			}
			out("+ %s", base64.StdEncoding.EncodeToString([]byte(`{"status":"401","schemes":"Bearer","scope":"https://mail.google.com/"}`)))
			w.Flush()
			if _, err := r.ReadString('\n'); err != nil {
				return
			}
			out("%s NO [AUTHENTICATIONFAILED] Invalid credentials", tag)
		case verb == "LOGOUT":
			out("* BYE bis bald")
			ok()
			w.Flush()
			return
		case !authed:
			out("%s NO erst anmelden", tag)
		case verb == "LIST":
			s.mu.Lock()
			for _, n := range s.order {
				f := s.folders[n]
				attr := `\HasNoChildren`
				if f.Attr != "" {
					attr += " " + f.Attr
				}
				out(`* LIST (%s) "/" "%s"`, attr, n)
			}
			s.mu.Unlock()
			ok()
		case verb == "CREATE":
			if n := arg(args, 0); n != "" {
				s.mu.Lock()
				exists := s.folders[n] != nil
				s.mu.Unlock()
				if !exists {
					s.AddFolder(n, "")
				}
			}
			ok()
		case verb == "EXAMINE" || verb == "SELECT":
			s.mu.Lock()
			f := s.folders[arg(args, 0)]
			if f == nil {
				s.mu.Unlock()
				out("%s NO Ordner unbekannt", tag)
				break
			}
			sel, writable = f, verb == "SELECT"
			out("* %d EXISTS", len(f.Msgs))
			out("* OK [UIDVALIDITY %d] UIDs gültig", f.Validity)
			s.mu.Unlock()
			ok()
		case sel == nil:
			out("%s NO kein Ordner", tag)
		case verb == "UID SEARCH":
			var since time.Time
			if len(args) >= 2 && strings.EqualFold(args[0], "SINCE") {
				since, _ = time.Parse("2-Jan-2006", args[1])
			}
			s.mu.Lock()
			var ids []string
			for _, m := range sel.Msgs {
				if since.IsZero() || !m.Date.Before(since) {
					ids = append(ids, strconv.Itoa(int(m.UID)))
				}
			}
			s.mu.Unlock()
			out("* SEARCH %s", strings.Join(ids, " "))
			ok()
		case verb == "UID FETCH":
			set := parseSet(arg(args, 0))
			what := strings.ToUpper(strings.Join(args[1:], " "))
			s.mu.Lock()
			for i, m := range sel.Msgs {
				if !set(m.UID) {
					continue
				}
				parts := []string{fmt.Sprintf("UID %d", m.UID)}
				if strings.Contains(what, "INTERNALDATE") {
					parts = append(parts, fmt.Sprintf(`INTERNALDATE "%s"`, m.Date.Format("02-Jan-2006 15:04:05 -0700")))
				}
				if strings.Contains(what, "RFC822.SIZE") {
					parts = append(parts, fmt.Sprintf("RFC822.SIZE %d", len(m.Raw)))
				}
				if strings.Contains(what, "X-GM-MSGID") && s.Gmail {
					parts = append(parts, fmt.Sprintf("X-GM-MSGID %d", m.GMID))
				}
				if strings.Contains(what, "BODY.PEEK[]") {
					fmt.Fprintf(w, "* %d FETCH (%s BODY[] {%d}\r\n", i+1, strings.Join(parts, " "), len(m.Raw))
					w.Write(m.Raw)
					w.WriteString(")\r\n")
					continue
				}
				out("* %d FETCH (%s)", i+1, strings.Join(parts, " "))
			}
			s.mu.Unlock()
			ok()
		case verb == "UID MOVE" || verb == "UID COPY":
			if !writable {
				out("%s NO nur lesend geöffnet", tag)
				break
			}
			if verb == "UID MOVE" && !s.Gmail {
				out("%s BAD MOVE unbekannt", tag)
				break
			}
			set := parseSet(arg(args, 0))
			s.mu.Lock()
			dst := s.folders[arg(args, 1)]
			if dst == nil {
				s.mu.Unlock()
				out("%s NO Ziel unbekannt", tag)
				break
			}
			var keep []*Msg
			for _, m := range sel.Msgs {
				if set(m.UID) {
					s.addLocked(dst.Name, m.Raw, m.Date, m.GMID)
					if verb == "UID COPY" {
						keep = append(keep, m)
					}
					if s.Gmail && dst.Attr == `\Trash` { // Gmail: Papierkorb nimmt die Nachricht aus allen Labels
						s.dropGMID(m.GMID, dst)
					}
				} else {
					keep = append(keep, m)
				}
			}
			sel.Msgs = keep
			s.mu.Unlock()
			ok()
		case verb == "UID STORE" || verb == "UID EXPUNGE":
			ok() // Kennzeichen: für die Tests ohne Bedeutung
		default:
			out("%s BAD unbekannt: %s", tag, verb)
		}
		w.Flush()
	}
}

func (s *Server) dropGMID(gmid uint64, except *Folder) {
	for _, f := range s.folders {
		if f == except {
			continue
		}
		var keep []*Msg
		for _, m := range f.Msgs {
			if m.GMID != gmid {
				keep = append(keep, m)
			}
		}
		f.Msgs = keep
	}
}

func arg(a []string, i int) string {
	if i < len(a) {
		return a[i]
	}
	return ""
}

// tokens: Befehlszeile in Wörter, "…" zusammen (ohne Anführungszeichen, \ entwertet).
func tokens(line string) []string {
	var out []string
	var b strings.Builder
	inQ, has := false, false
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case inQ && c == '\\' && i+1 < len(line):
			i++
			b.WriteByte(line[i])
		case c == '"':
			inQ, has = !inQ, true
		case c == ' ' && !inQ:
			if has || b.Len() > 0 {
				out = append(out, b.String())
			}
			b.Reset()
			has = false
		default:
			b.WriteByte(c)
		}
	}
	if has || b.Len() > 0 {
		out = append(out, b.String())
	}
	return out
}

func parseSet(s string) func(uint32) bool {
	type rng struct{ a, b uint32 }
	var rs []rng
	for _, p := range strings.Split(s, ",") {
		a, b, ok := strings.Cut(p, ":")
		x, _ := strconv.ParseUint(a, 10, 32)
		y := x
		if ok {
			if b == "*" {
				y = 1<<32 - 1
			} else {
				y, _ = strconv.ParseUint(b, 10, 32)
			}
		}
		rs = append(rs, rng{uint32(x), uint32(y)})
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i].a < rs[j].a })
	return func(u uint32) bool {
		for _, r := range rs {
			if u >= r.a && u <= r.b {
				return true
			}
		}
		return false
	}
}

// AddSent: Nachricht in den Ordner mit dem Kennzeichen \Sent (wie Gmail nach dem Versand).
func (s *Server) AddSent(raw []byte) {
	s.mu.Lock()
	name := ""
	for _, n := range s.order {
		if s.folders[n].Attr == `\Sent` {
			name = n
		}
	}
	s.mu.Unlock()
	if name != "" {
		s.Add(name, raw, time.Now())
	}
}

// Remove: Nachricht aus dem Ordner entfernen (z. B. in Gmail gelöscht bzw. archiviert).
func (s *Server) Remove(folder string, uid uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.folders[folder]
	for i, m := range f.Msgs {
		if m.UID == uid {
			f.Msgs = append(f.Msgs[:i], f.Msgs[i+1:]...)
			return
		}
	}
}
