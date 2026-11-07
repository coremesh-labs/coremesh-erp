package mailbox_test

import (
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox"
)

const multi = "From: =?ISO-8859-1?Q?Marthe_Schwerdtlein?= <Marthe@Example.org>\r\n" +
	"To: faust@example.org, \"Wagner\" <wagner@example.org>\r\n" +
	"Subject: =?UTF-8?Q?Z=C3=A4hlerstand_Wohnung_3?=\r\n" +
	"Message-ID: <abc@example.org>\r\n" +
	"Date: Tue, 3 Nov 2026 08:15:00 +0100\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: multipart/mixed; boundary=\"aa\"\r\n\r\n" +
	"--aa\r\nContent-Type: multipart/related; boundary=\"bb\"\r\n\r\n" +
	"--bb\r\nContent-Type: text/html; charset=iso-8859-1\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n" +
	"<html><head><style>p{}</style></head><body><p>Guten Tag,</p><p>anbei der Z=E4hlerstand.<br>Gr=FC=DFe</p>" +
	"<ul><li>Kaltwasser</li><li>Warmwasser</li></ul><img src=\"cid:img1\" alt=\"Foto\"><script>x()</script></body></html>\r\n" +
	"--bb\r\nContent-Type: image/jpeg\r\nContent-ID: <img1>\r\nContent-Transfer-Encoding: base64\r\n\r\n/9j/4AAQ\r\nSkZJRg==\r\n" +
	"--bb--\r\n" +
	"--aa\r\nContent-Type: application/pdf; name=\"Wartung.pdf\"\r\nContent-Disposition: attachment; filename=\"Wartung.pdf\"\r\n" +
	"Content-Transfer-Encoding: base64\r\n\r\nJVBERi0xLjQK\r\n" +
	"--aa\r\nContent-Type: message/rfc822\r\n\r\n" +
	"From: Mephisto <mephisto@hoelle.example>\r\nSubject: Rechnung\r\nDate: Sun, 1 Nov 2026 12:00:00 +0100\r\n\r\nBitte zahlen.\r\n" +
	"--aa--\r\n"

func TestParseMultipart(t *testing.T) {
	m, err := mailbox.Parse([]byte(multi), mailbox.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if m.From.Email != "marthe@example.org" || m.From.Name != "Marthe Schwerdtlein" {
		t.Fatalf("From: %+v", m.From)
	}
	if m.Subject != "Zählerstand Wohnung 3" || m.MessageID != "abc@example.org" || len(m.To) != 2 {
		t.Fatalf("Kopf: %q %q %v", m.Subject, m.MessageID, m.To)
	}
	want := "Guten Tag,\n\nanbei der Zählerstand.\nGrüße\n\n- Kaltwasser\n- Warmwasser\n\n[Bild: Foto]"
	if !m.FromHTML || m.Text != want {
		t.Fatalf("Text:\n%q\nerwartet\n%q", m.Text, want)
	}
	if len(m.Parts) != 3 {
		t.Fatalf("Teile: %+v", m.Parts)
	}
	img, pdf := m.Parts[0], m.Parts[1]
	if !img.Inline || img.ContentID != "img1" || img.Size != 10 || !strings.HasPrefix(img.Name, "teil-1") {
		t.Fatalf("Bild: %+v", img)
	}
	if pdf.Inline || pdf.Name != "Wartung.pdf" || string(pdf.Data) != "%PDF-1.4\n" {
		t.Fatalf("PDF: %+v", pdf)
	}
	if len(m.Forwarded) != 1 || m.Forwarded[0].Subject != "Rechnung" || m.Forwarded[0].Text != "Bitte zahlen." || m.Forwarded[0].Raw == nil {
		t.Fatalf("Weitergeleitet: %+v", m.Forwarded)
	}
}

const gmailFwd = "From: faust@example.org\r\nSubject: Fwd: Heizung\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" +
	"Zur Info.\r\n\r\n---------- Weitergeleitete Nachricht ---------\r\n" +
	"Von: Wagner <wagner@example.org>\r\nDate: Di., 3. Nov. 2026 um 14:05 Uhr\r\nSubject: Heizung fällt aus\r\nTo: <faust@example.org>\r\n\r\n" +
	"Die Heizung im Studierzimmer ist kalt.\r\n\r\nGruß Wagner\r\n"

func TestParseInlineForward(t *testing.T) {
	m, err := mailbox.Parse([]byte(gmailFwd), mailbox.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if m.Text != "Zur Info." || len(m.Forwarded) != 1 {
		t.Fatalf("außen: %q %d", m.Text, len(m.Forwarded))
	}
	f := m.Forwarded[0]
	if !f.Inline || f.From.Email != "wagner@example.org" || f.From.Name != "Wagner" || f.Subject != "Heizung fällt aus" {
		t.Fatalf("innen: %+v", f)
	}
	if f.Date.Year() != 2026 || f.Date.Month() != 11 || f.Date.Day() != 3 || f.Date.Hour() != 14 || f.Date.Minute() != 5 {
		t.Fatalf("Datum: %v", f.Date)
	}
	if f.Text != "Die Heizung im Studierzimmer ist kalt.\n\nGruß Wagner" {
		t.Fatalf("Text: %q", f.Text)
	}
}

func TestParseEnglishForward(t *testing.T) {
	raw := "From: a@example.org\r\nSubject: Fwd\r\n\r\n---------- Forwarded message ---------\r\n" +
		"From: Helena <helena@sparta.example>\r\nDate: Tue, Nov 3, 2026 at 2:05 PM\r\nSubject: Troja\r\n\r\nText\r\n"
	m, err := mailbox.Parse([]byte(raw), mailbox.Options{})
	if err != nil || len(m.Forwarded) != 1 {
		t.Fatalf("%v %+v", err, m)
	}
	f := m.Forwarded[0]
	if f.Date.Hour() != 14 || f.Date.Day() != 3 || f.Subject != "Troja" || f.Text != "Text" {
		t.Fatalf("%+v", f)
	}
}
