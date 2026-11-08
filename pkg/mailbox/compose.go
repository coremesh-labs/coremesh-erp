package mailbox

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/textproto"
	"strings"
	"time"
)

// Outgoing: eine zu sendende Nachricht.
type Outgoing struct {
	From       Address
	To, Cc     []Address
	Bcc        []Address // nur Umschlag, nicht im Kopf
	ReplyTo    []Address
	NotifyTo   []Address // Lesebestätigung anfordern (Disposition-Notification-To, RFC 8098)
	Subject    string
	Text       string // Klartext (Pflicht)
	HTML       string // HTML-Fassung (leer = nur Text)
	InReplyTo  string // Message-ID ohne <>
	References []string
	MessageID  string    // ohne <>; leer = NewMessageID(From)
	Date       time.Time // leer = jetzt
	Files      []File
	Inline     []File // seit mail 0.9.0: Bilder im HTML (cid:<ContentID>), als multipart/related
}

// File: Anhang.
type File struct {
	Name        string
	ContentType string
	Data        []byte
	ContentID   string // nur Inline: ohne <>, im HTML als cid:<ContentID>
}

// NewMessageID: weltweit eindeutige Kennung mit der Domain des Absenders.
func NewMessageID(from string) string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	domain := "coremesh.local"
	if _, d, ok := strings.Cut(from, "@"); ok && d != "" {
		domain = d
	}
	return fmt.Sprintf("%d.%s@%s", time.Now().UnixNano(), hex.EncodeToString(b), domain)
}

// Recipients: alle Empfänger für den Umschlag (To, Cc, Bcc), ohne doppelte.
func (o *Outgoing) Recipients() []string {
	seen := map[string]bool{}
	var out []string
	for _, l := range [][]Address{o.To, o.Cc, o.Bcc} {
		for _, a := range l {
			e := strings.ToLower(strings.TrimSpace(a.Email))
			if e != "" && !seen[e] {
				seen[e] = true
				out = append(out, e)
			}
		}
	}
	return out
}

// Build: die Nachricht im Format RFC 5322 (UTF-8; Text und HTML als
// multipart/alternative, mit Anhängen in multipart/mixed). Setzt MessageID und Date.
func (o *Outgoing) Build() ([]byte, error) {
	if strings.TrimSpace(o.From.Email) == "" {
		return nil, fmt.Errorf("Absender fehlt")
	}
	if len(o.Recipients()) == 0 {
		return nil, fmt.Errorf("Empfänger fehlt")
	}
	for _, l := range [][]Address{{o.From}, o.To, o.Cc, o.Bcc, o.ReplyTo} {
		for _, a := range l {
			if strings.ContainsAny(a.Email, "\r\n<>, ") || !emailRe.MatchString(a.Email) {
				return nil, fmt.Errorf("Mailadresse %q ungültig", a.Email)
			}
		}
	}
	if o.MessageID == "" {
		o.MessageID = NewMessageID(o.From.Email)
	}
	if o.Date.IsZero() {
		o.Date = time.Now()
	}
	var b bytes.Buffer
	h := func(k, v string) {
		if v != "" {
			b.WriteString(k + ": " + v + "\r\n")
		}
	}
	h("From", formatAddr(o.From))
	h("To", formatList(o.To))
	h("Cc", formatList(o.Cc))
	h("Reply-To", formatList(o.ReplyTo))
	h("Disposition-Notification-To", formatList(o.NotifyTo))
	h("Subject", mime.QEncoding.Encode("utf-8", oneLine(o.Subject)))
	h("Date", o.Date.Format(time.RFC1123Z))
	h("Message-ID", "<"+o.MessageID+">")
	if o.InReplyTo != "" {
		h("In-Reply-To", "<"+trimID(o.InReplyTo)+">")
	}
	if len(o.References) > 0 {
		var refs []string
		for _, r := range o.References {
			if r = trimID(r); r != "" {
				refs = append(refs, "<"+r+">")
			}
		}
		h("References", strings.Join(refs, " "))
	}
	h("MIME-Version", "1.0")

	body := func(w *multipart.Writer) error {
		if err := writeText(w, "text/plain", o.Text); err != nil {
			return err
		}
		if o.HTML != "" {
			return o.writeHTML(w)
		}
		return nil
	}
	switch {
	case len(o.Files) == 0 && o.HTML == "":
		h("Content-Type", "text/plain; charset=utf-8")
		h("Content-Transfer-Encoding", "quoted-printable")
		b.WriteString("\r\n")
		if err := writeQP(&b, o.Text); err != nil {
			return nil, err
		}
	case len(o.Files) == 0:
		w := multipart.NewWriter(&b)
		h("Content-Type", "multipart/alternative; boundary="+w.Boundary())
		b.WriteString("\r\n")
		if err := body(w); err != nil {
			return nil, err
		}
		if err := w.Close(); err != nil {
			return nil, err
		}
	default:
		mixed := multipart.NewWriter(&b)
		h("Content-Type", "multipart/mixed; boundary="+mixed.Boundary())
		b.WriteString("\r\n")
		if o.HTML == "" {
			if err := writeText(mixed, "text/plain", o.Text); err != nil {
				return nil, err
			}
		} else {
			var alt bytes.Buffer
			aw := multipart.NewWriter(&alt)
			if err := body(aw); err != nil {
				return nil, err
			}
			if err := aw.Close(); err != nil {
				return nil, err
			}
			pw, err := mixed.CreatePart(textproto.MIMEHeader{"Content-Type": {"multipart/alternative; boundary=" + aw.Boundary()}})
			if err != nil {
				return nil, err
			}
			if _, err := pw.Write(alt.Bytes()); err != nil {
				return nil, err
			}
		}
		for _, f := range o.Files {
			if err := writeFile(mixed, f, "attachment"); err != nil {
				return nil, err
			}
		}
		if err := mixed.Close(); err != nil {
			return nil, err
		}
	}
	return b.Bytes(), nil
}

// writeHTML: HTML-Teil; mit Inline-Bildern als multipart/related (HTML, dann die Bilder).
func (o *Outgoing) writeHTML(w *multipart.Writer) error {
	if len(o.Inline) == 0 {
		return writeText(w, "text/html", o.HTML)
	}
	var rel bytes.Buffer
	rw := multipart.NewWriter(&rel)
	if err := writeText(rw, "text/html", o.HTML); err != nil {
		return err
	}
	for _, f := range o.Inline {
		if err := writeFile(rw, f, "inline"); err != nil {
			return err
		}
	}
	if err := rw.Close(); err != nil {
		return err
	}
	pw, err := w.CreatePart(textproto.MIMEHeader{"Content-Type": {`multipart/related; type="text/html"; boundary=` + rw.Boundary()}})
	if err != nil {
		return err
	}
	_, err = pw.Write(rel.Bytes())
	return err
}

// writeFile: Anhang bzw. Inline-Bild (Base64, Zeilen zu 76 Zeichen).
func writeFile(w *multipart.Writer, f File, disposition string) error {
	ct := firstNonEmpty(f.ContentType, "application/octet-stream")
	name := oneLine(firstNonEmpty(f.Name, "anhang"))
	hdr := textproto.MIMEHeader{
		"Content-Type":              {mime.FormatMediaType(ct, map[string]string{"name": name})},
		"Content-Disposition":       {mime.FormatMediaType(disposition, map[string]string{"filename": name})},
		"Content-Transfer-Encoding": {"base64"},
	}
	if f.ContentID != "" {
		hdr.Set("Content-ID", "<"+trimID(f.ContentID)+">")
	}
	pw, err := w.CreatePart(hdr)
	if err != nil {
		return err
	}
	enc := base64.StdEncoding.EncodeToString(f.Data)
	for len(enc) > 76 {
		if _, err := pw.Write([]byte(enc[:76] + "\r\n")); err != nil {
			return err
		}
		enc = enc[76:]
	}
	_, err = pw.Write([]byte(enc + "\r\n"))
	return err
}

func writeText(w *multipart.Writer, media, text string) error {
	pw, err := w.CreatePart(textproto.MIMEHeader{"Content-Type": {media + "; charset=utf-8"}, "Content-Transfer-Encoding": {"quoted-printable"}})
	if err != nil {
		return err
	}
	return writeQP(pw, text)
}

func writeQP(w interface{ Write([]byte) (int, error) }, text string) error {
	qp := quotedprintable.NewWriter(w)
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\n", "\r\n")
	if _, err := qp.Write([]byte(text)); err != nil {
		return err
	}
	return qp.Close()
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(strings.NewReplacer("\r", " ", "\n", " ").Replace(s)), " ")
}

func formatAddr(a Address) string {
	n := oneLine(a.Name)
	if n == "" {
		return a.Email
	}
	return mime.QEncoding.Encode("utf-8", n) + " <" + a.Email + ">"
}

func formatList(l []Address) string {
	var out []string
	for _, a := range l {
		out = append(out, formatAddr(a))
	}
	return strings.Join(out, ", ")
}

// ParseAddresses: Liste „Name <a@b>, c@d; …“ (Komma, Semikolon oder Zeilen); ungültige
// Einträge werden gemeldet.
func ParseAddresses(s string) ([]Address, error) {
	s = strings.NewReplacer(";", ",", "\n", ",", "\r", "").Replace(s)
	var out []Address
	var bad []string
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		l := addresses(part)
		if len(l) != 1 || !emailRe.MatchString(l[0].Email) || strings.ContainsAny(l[0].Email, " <>") {
			bad = append(bad, part)
			continue
		}
		out = append(out, l[0])
	}
	if len(bad) > 0 {
		return out, fmt.Errorf("keine gültige Mailadresse: %s", strings.Join(bad, ", "))
	}
	return out, nil
}
