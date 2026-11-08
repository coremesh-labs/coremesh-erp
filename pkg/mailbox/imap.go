package mailbox

// IMAP-Adapter (RFC 3501, IMAP4rev1): nur der Teil, den der Posteingang braucht –
// LOGIN, CAPABILITY, LIST (SPECIAL-USE), EXAMINE/SELECT, UID SEARCH, UID FETCH
// (UID, INTERNALDATE, RFC822.SIZE, Gmail X-GM-MSGID, BODY.PEEK[]), UID MOVE bzw.
// UID COPY + STORE \Deleted (+ UID EXPUNGE mit UIDPLUS), LOGOUT.
//
// Eigener kleiner Client statt einer Bibliothek: Er liest nur, verschiebt nur in
// den Papierkorb und ist mit dem Test-Server (mailtest) vollständig geprüft.

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

func init() { Register("IMAP", dialIMAP) }

type imapSession struct {
	c        net.Conn
	r        *bufio.Reader
	w        *bufio.Writer
	tag      int
	caps     map[string]bool
	selected string
	writable bool
	timeout  time.Duration
	// challenge: letzte SASL-Fortsetzung (Begründung einer abgelehnten Anmeldung)
	challenge string
}

// imapVal: Wert einer Antwort – Atom, Zeichenkette (quoted bzw. Literal), Liste, NIL.
type imapVal struct {
	kind byte // 'a' Atom, 's' Zeichenkette, 'l' Liste, 'n' NIL
	s    string
	list []imapVal
}

type imapResp struct {
	Tag  string // "*", "+" oder das Tag des Befehls
	Name string // OK, NO, BAD, BYE, PREAUTH, CAPABILITY, LIST, SEARCH, FETCH, EXISTS …
	Num  uint32 // * <n> FETCH / EXISTS
	Text string // Text bei Statusantworten
	Vals []imapVal
}

func isLocal(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func dialIMAP(ctx context.Context, a Account) (Session, error) {
	port := a.Port
	if port == 0 {
		port = 993
		if !a.TLS {
			port = 143
		}
	}
	if !a.TLS && !isLocal(a.Host) {
		return nil, fmt.Errorf("IMAP ohne TLS nur für localhost – %s", a.Host)
	}
	addr := net.JoinHostPort(a.Host, strconv.Itoa(port))
	d := &net.Dialer{Timeout: a.Timeout}
	var c net.Conn
	var err error
	if a.TLS {
		c, err = (&tls.Dialer{NetDialer: d, Config: &tls.Config{ServerName: a.Host, MinVersion: tls.VersionTLS12}}).DialContext(ctx, "tcp", addr)
	} else {
		c, err = d.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return nil, fmt.Errorf("Verbindung zu %s: %w", addr, err)
	}
	s := &imapSession{c: c, r: bufio.NewReader(c), w: bufio.NewWriter(c), caps: map[string]bool{}, timeout: a.Timeout}
	if err := s.start(a); err != nil {
		c.Close()
		return nil, err
	}
	return s, nil
}

func (s *imapSession) start(a Account) error {
	s.deadline()
	g, err := s.read()
	if err != nil {
		return fmt.Errorf("Begrüßung: %w", err)
	}
	if g.Tag != "*" || (g.Name != "OK" && g.Name != "PREAUTH") {
		return fmt.Errorf("Begrüßung: %s %s", g.Name, g.Text)
	}
	if g.Name == "OK" {
		if !s.caps["IMAP4REV1"] {
			if err := s.capability(); err != nil {
				return err
			}
		}
		if a.Auth == AuthOAuth2 {
			return s.xoauth2(a)
		}
		if s.caps["LOGINDISABLED"] {
			return errors.New("Server erlaubt LOGIN nicht")
		}
		u, err := quote(a.User)
		if err != nil {
			return err
		}
		p, err := quote(a.Secret)
		if err != nil {
			return errors.New("Passwort: nur ASCII-Zeichen möglich")
		}
		if err := s.cmd("LOGIN "+u+" "+p, nil); err != nil {
			return fmt.Errorf("%w: %v", ErrAuth, err)
		}
	}
	return s.capability() // nach der Anmeldung kommen weitere Fähigkeiten dazu (Gmail X-GM-EXT-1)
}

// xoauth2: Anmeldung mit Zugriffstoken (SASL XOAUTH2, Gmail und Microsoft). Lehnt der
// Server ab, schickt er eine Fortsetzung mit Begründung (Base64-JSON) – leere Zeile senden,
// dann kommt NO.
func (s *imapSession) xoauth2(a Account) error {
	if !s.caps["AUTH=XOAUTH2"] {
		return errors.New("Server bietet keine Anmeldung mit OAuth 2.0 (AUTH=XOAUTH2)")
	}
	if strings.ContainsAny(a.User+a.Secret, "\x01\r\n") {
		return errors.New("OAuth: ungültige Zeichen in Benutzer bzw. Token")
	}
	ir := base64.StdEncoding.EncodeToString([]byte("user=" + a.User + "\x01auth=Bearer " + a.Secret + "\x01\x01"))
	if err := s.cmd("AUTHENTICATE XOAUTH2 "+ir, nil); err != nil {
		if why := s.challenge; why != "" {
			return fmt.Errorf("%w: %v (%s)", ErrAuth, err, why)
		}
		return fmt.Errorf("%w: %v", ErrAuth, err)
	}
	return s.capability()
}

func (s *imapSession) deadline() {
	if s.timeout > 0 {
		s.c.SetDeadline(time.Now().Add(s.timeout))
	}
}

func (s *imapSession) capability() error {
	return s.cmd("CAPABILITY", func(r imapResp) {
		if r.Name == "CAPABILITY" {
			s.setCaps(r.Vals)
		}
	})
}

func (s *imapSession) setCaps(vals []imapVal) {
	s.caps = map[string]bool{}
	for _, v := range vals {
		s.caps[strings.ToUpper(v.s)] = true
	}
}

// cmd: Befehl senden, ungetaggte Antworten an h, Ergebnis des Tags.
func (s *imapSession) cmd(command string, h func(imapResp)) error {
	s.deadline()
	s.tag++
	tag := fmt.Sprintf("c%d", s.tag)
	if _, err := s.w.WriteString(tag + " " + command + "\r\n"); err != nil {
		return err
	}
	if err := s.w.Flush(); err != nil {
		return err
	}
	for {
		r, err := s.read()
		if err != nil {
			return err
		}
		switch {
		case r.Tag == tag:
			if r.Name != "OK" {
				return fmt.Errorf("%s %s", r.Name, r.Text)
			}
			return nil
		case r.Tag == "+": // SASL: Begründung der Ablehnung; mit leerer Zeile abbrechen
			if b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(r.Text)); err == nil {
				s.challenge = string(b)
			} else {
				s.challenge = r.Text
			}
			if _, err := s.w.WriteString("\r\n"); err != nil {
				return err
			}
			if err := s.w.Flush(); err != nil {
				return err
			}
		case r.Tag == "*" && r.Name == "BYE":
			return fmt.Errorf("Server beendet die Verbindung: %s", r.Text)
		case r.Tag == "*" && h != nil:
			h(r)
		}
	}
}

// --- Antworten lesen --------------------------------------------------------------------------

func (s *imapSession) read() (imapResp, error) {
	var r imapResp
	tag, err := s.atom()
	if err != nil {
		return r, err
	}
	r.Tag = tag
	if tag == "+" {
		r.Text, err = s.rest()
		return r, err
	}
	if err := s.space(); err != nil {
		return r, err
	}
	name, err := s.atom()
	if err != nil {
		return r, err
	}
	if n, err := strconv.ParseUint(name, 10, 32); err == nil && tag == "*" {
		r.Num = uint32(n)
		if err := s.space(); err != nil {
			return r, err
		}
		if name, err = s.atom(); err != nil {
			return r, err
		}
	}
	r.Name = strings.ToUpper(name)
	switch r.Name {
	case "OK", "NO", "BAD", "BYE", "PREAUTH":
		text, err := s.rest()
		r.Text = strings.TrimSpace(text)
		if strings.HasPrefix(r.Text, "[CAPABILITY ") {
			if end := strings.Index(r.Text, "]"); end > 0 {
				var vals []imapVal
				for _, f := range strings.Fields(r.Text[12:end]) {
					vals = append(vals, imapVal{kind: 'a', s: f})
				}
				s.setCaps(vals)
			}
		}
		return r, err
	}
	r.Vals, err = s.values(false)
	return r, err
}

func (s *imapSession) space() error {
	b, err := s.r.ReadByte()
	if err != nil {
		return err
	}
	if b != ' ' {
		s.r.UnreadByte()
	}
	return nil
}

// rest: Rest der Zeile als Text (ohne CRLF).
func (s *imapSession) rest() (string, error) {
	line, err := s.r.ReadString('\n')
	return strings.TrimRight(line, "\r\n"), err
}

func (s *imapSession) atom() (string, error) {
	var b strings.Builder
	for {
		c, err := s.r.ReadByte()
		if err != nil {
			return b.String(), err
		}
		if c == ' ' || c == '(' || c == ')' || c == '\r' || c == '\n' {
			s.r.UnreadByte()
			return b.String(), nil
		}
		b.WriteByte(c)
	}
}

// values: Werte bis zum Zeilenende (bzw. bis „)“ in einer Liste).
func (s *imapSession) values(inList bool) ([]imapVal, error) {
	var out []imapVal
	for {
		c, err := s.r.ReadByte()
		if err != nil {
			return out, err
		}
		switch c {
		case ' ':
			continue
		case '\r':
			continue
		case '\n':
			if inList {
				return out, errors.New("IMAP: Liste nicht geschlossen")
			}
			return out, nil
		case ')':
			if inList {
				return out, nil
			}
			continue
		case '(':
			l, err := s.values(true)
			if err != nil {
				return out, err
			}
			out = append(out, imapVal{kind: 'l', list: l})
		case '"':
			str, err := s.quoted()
			if err != nil {
				return out, err
			}
			out = append(out, imapVal{kind: 's', s: str})
		case '{':
			str, err := s.literal()
			if err != nil {
				return out, err
			}
			out = append(out, imapVal{kind: 's', s: str})
		default:
			s.r.UnreadByte()
			a, err := s.atom()
			if err != nil {
				return out, err
			}
			if strings.EqualFold(a, "NIL") {
				out = append(out, imapVal{kind: 'n'})
			} else {
				out = append(out, imapVal{kind: 'a', s: a})
			}
		}
	}
}

func (s *imapSession) quoted() (string, error) {
	var b strings.Builder
	for {
		c, err := s.r.ReadByte()
		if err != nil {
			return "", err
		}
		switch c {
		case '\\':
			n, err := s.r.ReadByte()
			if err != nil {
				return "", err
			}
			b.WriteByte(n)
		case '"':
			return b.String(), nil
		case '\r', '\n':
			return "", errors.New("IMAP: Zeichenkette nicht geschlossen")
		default:
			b.WriteByte(c)
		}
	}
}

const maxLiteral = 64 << 20 // 64 MB (Gmail: Nachrichten bis 25 MB, Base64 größer)

func (s *imapSession) literal() (string, error) {
	num, err := s.r.ReadString('}')
	if err != nil {
		return "", err
	}
	n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimSuffix(num, "}"), "+"))
	if err != nil || n < 0 || n > maxLiteral {
		return "", fmt.Errorf("IMAP: Literal %q", num)
	}
	if _, err := s.r.ReadString('\n'); err != nil {
		return "", err
	}
	s.deadline() // große Nachrichten: Zeit je Literal
	buf := make([]byte, n)
	if _, err := io.ReadFull(s.r, buf); err != nil {
		return "", err
	}
	return string(buf), nil
}

// quote: Zeichenkette für einen Befehl (nur ASCII ohne Zeilenumbruch).
func quote(v string) (string, error) {
	for _, r := range v {
		if r > 126 || r == '\r' || r == '\n' || r == 0 {
			return "", errors.New("IMAP: Zeichen nicht möglich")
		}
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v) + `"`, nil
}

// --- Session ----------------------------------------------------------------------------------

func (s *imapSession) Folders(context.Context) ([]Folder, error) {
	command := `LIST "" "*"`
	if s.caps["SPECIAL-USE"] {
		command += " RETURN (SPECIAL-USE)"
	}
	var out []Folder
	err := s.cmd(command, func(r imapResp) {
		if r.Name != "LIST" || len(r.Vals) < 3 {
			return
		}
		f := Folder{Name: r.Vals[2].s}
		f.Display = decodeUTF7(f.Name)
		noSelect := false
		for _, at := range r.Vals[0].list {
			switch strings.ToLower(at.s) {
			case `\sent`:
				f.Role = RoleSent
			case `\trash`:
				f.Role = RoleTrash
			case `\all`:
				f.Role = RoleAll
			case `\noselect`, `\nonexistent`:
				noSelect = true
			}
		}
		if strings.EqualFold(f.Name, "INBOX") {
			f.Role = RoleInbox
		}
		if !noSelect {
			out = append(out, f)
		}
	})
	return out, err
}

func (s *imapSession) open(folder string, writable bool) (State, error) {
	var st State
	q, err := quote(folder)
	if err != nil {
		return st, fmt.Errorf("Ordner %q: %w", folder, err)
	}
	verb := "EXAMINE"
	if writable {
		verb = "SELECT"
	}
	err = s.cmd(verb+" "+q, func(r imapResp) {
		switch {
		case r.Name == "EXISTS":
			st.Count = int(r.Num)
		case r.Name == "OK" && strings.HasPrefix(r.Text, "[UIDVALIDITY "):
			if end := strings.Index(r.Text, "]"); end > 13 {
				n, _ := strconv.ParseUint(r.Text[13:end], 10, 32)
				st.Validity = uint32(n)
			}
		}
	})
	if err != nil {
		s.selected = ""
		return st, fmt.Errorf("Ordner %s: %w", decodeUTF7(folder), err)
	}
	s.selected, s.writable = folder, writable
	return st, nil
}

func (s *imapSession) Open(_ context.Context, folder string) (State, error) {
	return s.open(folder, false)
}

func (s *imapSession) UIDs(_ context.Context, since time.Time) ([]uint32, error) {
	crit := "ALL"
	if !since.IsZero() {
		crit = "SINCE " + since.Format("2-Jan-2006")
	}
	var out []uint32
	err := s.cmd("UID SEARCH "+crit, func(r imapResp) {
		if r.Name != "SEARCH" {
			return
		}
		for _, v := range r.Vals {
			if n, err := strconv.ParseUint(v.s, 10, 32); err == nil {
				out = append(out, uint32(n))
			}
		}
	})
	sortUIDs(out)
	return out, err
}

func (s *imapSession) Items(_ context.Context, uids []uint32) ([]Item, error) {
	if len(uids) == 0 {
		return nil, nil
	}
	attrs := "UID INTERNALDATE RFC822.SIZE"
	if s.caps["X-GM-EXT-1"] {
		attrs += " X-GM-MSGID"
	}
	var out []Item
	err := s.cmd("UID FETCH "+uidSet(uids)+" ("+attrs+")", func(r imapResp) {
		if r.Name != "FETCH" || len(r.Vals) == 0 {
			return
		}
		var it Item
		kv := r.Vals[0].list
		for i := 0; i+1 < len(kv); i += 2 {
			v := kv[i+1].s
			switch strings.ToUpper(kv[i].s) {
			case "UID":
				n, _ := strconv.ParseUint(v, 10, 32)
				it.UID = uint32(n)
			case "INTERNALDATE":
				it.Date, _ = time.Parse("2-Jan-2006 15:04:05 -0700", strings.TrimSpace(v))
			case "RFC822.SIZE":
				it.Size, _ = strconv.Atoi(v)
			case "X-GM-MSGID":
				it.ProviderID = "gm:" + v
			}
		}
		if it.UID != 0 {
			out = append(out, it)
		}
	})
	return out, err
}

func (s *imapSession) Fetch(_ context.Context, uid uint32) ([]byte, error) {
	var body []byte
	found := false
	err := s.cmd(fmt.Sprintf("UID FETCH %d (UID BODY.PEEK[])", uid), func(r imapResp) {
		if r.Name != "FETCH" || len(r.Vals) == 0 {
			return
		}
		kv := r.Vals[0].list
		var got uint32
		var b string
		has := false
		for i := 0; i+1 < len(kv); i += 2 {
			switch strings.ToUpper(kv[i].s) {
			case "UID":
				n, _ := strconv.ParseUint(kv[i+1].s, 10, 32)
				got = uint32(n)
			case "BODY[]":
				b, has = kv[i+1].s, true
			}
		}
		if has && (got == uid || got == 0) {
			body, found = []byte(b), true
		}
	})
	if err == nil && !found {
		err = fmt.Errorf("Nachricht %d nicht mehr im Ordner", uid)
	}
	return body, err
}

func (s *imapSession) Trash(ctx context.Context, folder string, uids []uint32) error {
	if len(uids) == 0 {
		return nil
	}
	fs, err := s.Folders(ctx)
	if err != nil {
		return err
	}
	trash, ok := FolderByRole(fs, RoleTrash)
	if !ok {
		return errors.New("Papierkorb des Postfachs nicht gefunden (Ordner mit \\Trash)")
	}
	if trash.Name == folder {
		return nil // liegt schon im Papierkorb
	}
	return s.moveTo(folder, uids, trash.Name)
}

// Move: in den Ordner target (bei Gmail ein Label; fehlt er, legt CREATE ihn an).
func (s *imapSession) Move(ctx context.Context, folder string, uids []uint32, target string) error {
	target = strings.TrimSpace(target)
	if len(uids) == 0 || target == "" || target == folder {
		return nil
	}
	q, err := quote(target)
	if err != nil {
		return fmt.Errorf("Ordner %q: nur Buchstaben ohne Umlaute, Ziffern und Satzzeichen möglich", target)
	}
	fs, err := s.Folders(ctx)
	if err != nil {
		return err
	}
	found := false
	for _, f := range fs {
		found = found || f.Name == target
	}
	if !found {
		if err := s.cmd("CREATE "+q, nil); err != nil {
			return fmt.Errorf("Ordner %s anlegen: %w", target, err)
		}
	}
	return s.moveTo(folder, uids, target)
}

// moveTo: UID MOVE, sonst COPY + \Deleted + EXPUNGE.
func (s *imapSession) moveTo(folder string, uids []uint32, target string) error {
	if _, err := s.open(folder, true); err != nil {
		return err
	}
	set := uidSet(uids)
	q, err := quote(target)
	if err != nil {
		return err
	}
	if s.caps["MOVE"] {
		return s.cmd("UID MOVE "+set+" "+q, nil)
	}
	if err := s.cmd("UID COPY "+set+" "+q, nil); err != nil {
		return err
	}
	if err := s.cmd("UID STORE "+set+` +FLAGS.SILENT (\Deleted)`, nil); err != nil {
		return err
	}
	if s.caps["UIDPLUS"] {
		return s.cmd("UID EXPUNGE "+set, nil)
	}
	return nil
}

func (s *imapSession) Close() error {
	_ = s.cmd("LOGOUT", nil)
	return s.c.Close()
}

// --- Hilfen -----------------------------------------------------------------------------------

func sortUIDs(u []uint32) {
	for i := 1; i < len(u); i++ {
		for j := i; j > 0 && u[j] < u[j-1]; j-- {
			u[j], u[j-1] = u[j-1], u[j]
		}
	}
}

// uidSet: „1:3,7,9:10“.
func uidSet(uids []uint32) string {
	u := append([]uint32(nil), uids...)
	sortUIDs(u)
	var b strings.Builder
	for i := 0; i < len(u); {
		j := i
		for j+1 < len(u) && u[j+1] <= u[j]+1 {
			j++
		}
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		if j > i {
			fmt.Fprintf(&b, "%d:%d", u[i], u[j])
		} else {
			fmt.Fprintf(&b, "%d", u[i])
		}
		i = j + 1
	}
	return b.String()
}

// decodeUTF7: Ordnernamen in modified UTF-7 (RFC 3501 5.1.3) lesbar machen.
func decodeUTF7(s string) string {
	if !strings.Contains(s, "&") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '&' {
			b.WriteByte(s[i])
			continue
		}
		end := strings.IndexByte(s[i:], '-')
		if end < 0 {
			b.WriteString(s[i:])
			break
		}
		enc := s[i+1 : i+end]
		i += end
		if enc == "" {
			b.WriteByte('&')
			continue
		}
		raw, err := b64mod(enc)
		if err != nil || len(raw)%2 != 0 {
			b.WriteString("&" + enc + "-")
			continue
		}
		u := make([]uint16, len(raw)/2)
		for k := range u {
			u[k] = uint16(raw[2*k])<<8 | uint16(raw[2*k+1])
		}
		b.WriteString(string(utf16.Decode(u)))
	}
	return b.String()
}

func b64mod(s string) ([]byte, error) {
	const alpha = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+,"
	var out []byte
	var acc, bits uint
	for _, c := range []byte(s) {
		i := strings.IndexByte(alpha, c)
		if i < 0 {
			return nil, errors.New("utf7")
		}
		acc = acc<<6 | uint(i)
		bits += 6
		if bits >= 8 {
			bits -= 8
			out = append(out, byte(acc>>bits))
		}
	}
	return out, nil
}
