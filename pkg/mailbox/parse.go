package mailbox

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"regexp"
	"strings"
	"time"

	"golang.org/x/text/encoding/htmlindex"
)

// Address: Name und Mailadresse.
type Address struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email"`
}

func (a Address) String() string {
	if a.Name == "" {
		return a.Email
	}
	return a.Name + " <" + a.Email + ">"
}

// Part: Anhang bzw. eingebettetes Bild.
type Part struct {
	No          int    // 1, 2, … in der Reihenfolge der Nachricht
	Name        string // Dateiname (bzw. erzeugt)
	ContentType string
	Size        int
	Inline      bool   // eingebettet (Content-ID bzw. inline)
	ContentID   string // ohne <>
	Data        []byte
}

// Mail: zerlegte Nachricht.
type Mail struct {
	MessageID  string // ohne <>
	InReplyTo  string
	References []string
	From       Address
	To, Cc     []Address
	Date       time.Time
	Subject    string
	Text       string // Absätze und Zeilenumbrüche erhalten
	FromHTML   bool   // Text aus HTML gewonnen
	Newsletter bool   // List-Unsubscribe bzw. List-Id
	Parts      []Part
	// Forwarded: weitergeleitete Mails – als Anhang (message/rfc822, Raw gesetzt) bzw.
	// im Text (Inline, Kopf aus den Zeilen „Von:“, „Datum:“ …).
	Forwarded []*Mail
	Inline    bool
	Raw       []byte
}

// Options: Einstellungen beim Zerlegen.
type Options struct {
	// ForwardMarkers: Zeilen, die eine weitergeleitete Nachricht im Text einleiten
	// (ohne Striche, Groß-/Kleinschreibung egal); leer = DefaultForwardMarkers.
	ForwardMarkers []string
}

// DefaultForwardMarkers: Gmail (deutsch und englisch), Apple Mail, Thunderbird.
var DefaultForwardMarkers = []string{"forwarded message", "weitergeleitete nachricht", "begin forwarded message:",
	"anfang der weitergeleiteten nachricht:"}

const maxDepth = 4

var wordDec = &mime.WordDecoder{CharsetReader: charsetReader}

func charsetReader(charset string, in io.Reader) (io.Reader, error) {
	enc, err := htmlindex.Get(charset)
	if err != nil {
		return nil, err
	}
	return enc.NewDecoder().Reader(in), nil
}

// Parse zerlegt eine Nachricht (RFC 822).
func Parse(raw []byte, o Options) (*Mail, error) { return parse(raw, o, 0) }

func parse(raw []byte, o Options, depth int) (*Mail, error) {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("Nachricht nicht lesbar: %w", err)
	}
	h := msg.Header
	m := &Mail{Raw: raw}
	m.MessageID = trimID(h.Get("Message-Id"))
	m.InReplyTo = trimID(h.Get("In-Reply-To"))
	for _, r := range strings.Fields(h.Get("References")) {
		if id := trimID(r); id != "" {
			m.References = append(m.References, id)
		}
	}
	m.Subject = decodeHeader(h.Get("Subject"))
	if a := addresses(h.Get("From")); len(a) > 0 {
		m.From = a[0]
	}
	m.To, m.Cc = addresses(h.Get("To")), addresses(h.Get("Cc"))
	if d, err := h.Date(); err == nil {
		m.Date = d
	}
	m.Newsletter = h.Get("List-Unsubscribe") != "" || h.Get("List-Id") != ""
	w := &walker{o: o, depth: depth, m: m}
	w.walk(textproto.MIMEHeader(h), msg.Body, 0)
	switch {
	case len(w.plain) > 0:
		m.Text = cleanText(strings.Join(w.plain, "\n\n"))
	case len(w.html) > 0:
		m.Text, m.FromHTML = cleanText(HTMLToText(strings.Join(w.html, "\n"))), true
	}
	if depth < maxDepth {
		markers := o.ForwardMarkers
		if len(markers) == 0 {
			markers = DefaultForwardMarkers
		}
		var inner []*Mail
		m.Text, inner = splitForwarded(m.Text, markers, depth)
		m.Forwarded = append(m.Forwarded, inner...)
	}
	return m, nil
}

type walker struct {
	o           Options
	depth       int
	m           *Mail
	plain, html []string
}

func (w *walker) walk(h textproto.MIMEHeader, body io.Reader, level int) {
	ct := h.Get("Content-Type")
	if ct == "" {
		ct = "text/plain; charset=us-ascii"
	}
	media, params, err := mime.ParseMediaType(ct)
	if err != nil {
		media, params = "application/octet-stream", map[string]string{}
	}
	media = strings.ToLower(media)
	disp, dparams, _ := mime.ParseMediaType(h.Get("Content-Disposition"))
	name := decodeHeader(firstNonEmpty(dparams["filename"], params["name"]))
	if strings.HasPrefix(media, "multipart/") && level < 20 {
		mr := multipart.NewReader(body, params["boundary"])
		for {
			p, err := mr.NextPart()
			if err != nil {
				return
			}
			w.walk(p.Header, p, level+1)
		}
	}
	data, err := io.ReadAll(decodeCTE(h.Get("Content-Transfer-Encoding"), body))
	if err != nil && len(data) == 0 {
		return
	}
	attachment := strings.EqualFold(disp, "attachment") || name != ""
	switch {
	case media == "message/rfc822":
		if w.depth < maxDepth {
			if inner, err := parse(data, w.o, w.depth+1); err == nil {
				w.m.Forwarded = append(w.m.Forwarded, inner)
			}
		}
		w.addPart(firstNonEmpty(name, "weitergeleitet.eml"), media, data, false, "")
	case (media == "text/plain" || media == "text/html") && !attachment:
		text := decodeCharset(params["charset"], data)
		if media == "text/plain" {
			w.plain = append(w.plain, text)
		} else {
			w.html = append(w.html, text)
		}
	default:
		cid := trimID(h.Get("Content-Id"))
		inline := strings.EqualFold(disp, "inline") || (cid != "" && !strings.EqualFold(disp, "attachment"))
		w.addPart(name, media, data, inline, cid)
	}
}

func (w *walker) addPart(name, media string, data []byte, inline bool, cid string) {
	no := len(w.m.Parts) + 1
	if name == "" {
		ext := commonExt[media]
		if exts, _ := mime.ExtensionsByType(media); ext == "" && len(exts) > 0 {
			ext = exts[0]
		}
		name = fmt.Sprintf("teil-%d%s", no, ext)
	}
	w.m.Parts = append(w.m.Parts, Part{No: no, Name: name, ContentType: media, Size: len(data), Inline: inline, ContentID: cid, Data: data})
}

// commonExt: übliche Endung (mime liefert für image/jpeg z. B. .jfif).
var commonExt = map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/gif": ".gif", "image/heic": ".heic",
	"application/pdf": ".pdf", "text/plain": ".txt", "text/html": ".html", "text/calendar": ".ics", "message/rfc822": ".eml"}

func decodeCTE(cte string, r io.Reader) io.Reader {
	switch strings.ToLower(strings.TrimSpace(cte)) {
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, &stripSpace{r: r})
	case "quoted-printable":
		return quotedprintable.NewReader(r)
	}
	return r
}

// stripSpace: Base64 mit Zeilenumbrüchen lesen.
type stripSpace struct{ r io.Reader }

func (s *stripSpace) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	j := 0
	for i := 0; i < n; i++ {
		if c := p[i]; c != '\r' && c != '\n' && c != ' ' && c != '\t' {
			p[j] = c
			j++
		}
	}
	if j == 0 && n > 0 && err == nil {
		return s.Read(p)
	}
	return j, err
}

func decodeCharset(charset string, b []byte) string {
	cs := strings.ToLower(strings.TrimSpace(charset))
	if cs == "" || cs == "utf-8" || cs == "us-ascii" || cs == "utf8" {
		return string(bytes.ToValidUTF8(b, []byte("�")))
	}
	enc, err := htmlindex.Get(cs)
	if err != nil {
		return string(bytes.ToValidUTF8(b, []byte("�")))
	}
	out, err := enc.NewDecoder().Bytes(b)
	if err != nil {
		return string(bytes.ToValidUTF8(b, []byte("�")))
	}
	return string(out)
}

func decodeHeader(s string) string {
	if d, err := wordDec.DecodeHeader(s); err == nil {
		return strings.TrimSpace(d)
	}
	return strings.TrimSpace(s)
}

var emailRe = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)

func addresses(s string) []Address {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	p := mail.AddressParser{WordDecoder: wordDec}
	if list, err := p.ParseList(s); err == nil {
		out := make([]Address, 0, len(list))
		for _, a := range list {
			out = append(out, Address{Name: a.Name, Email: strings.ToLower(a.Address)})
		}
		return out
	}
	var out []Address
	for _, e := range emailRe.FindAllString(s, -1) {
		out = append(out, Address{Email: strings.ToLower(e)})
	}
	return out
}

func trimID(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "<")
	s = strings.TrimSuffix(s, ">")
	return strings.TrimSpace(s)
}

var blankLines = regexp.MustCompile(`\n{3,}`)

// cleanText: Zeilenenden vereinheitlichen, Leerzeichen am Zeilenende weg, höchstens
// eine Leerzeile zwischen Absätzen.
func cleanText(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t ")
	}
	return strings.TrimSpace(blankLines.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"))
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}
