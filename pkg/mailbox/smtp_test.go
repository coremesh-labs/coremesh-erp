package mailbox_test

import (
	"context"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox"
	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox/mailtest"
)

func TestBuildAndSend(t *testing.T) {
	srv := mailtest.NewSMTP("faust@example.org", "pudel")
	port, err := srv.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	o := &mailbox.Outgoing{
		From:    mailbox.Address{Name: "Heinrich Faust", Email: "faust@example.org"},
		To:      []mailbox.Address{{Name: "Margarete Schwerdtlein", Email: "gretchen@example.org"}},
		Bcc:     []mailbox.Address{{Email: "marthe@example.org"}},
		Subject: "Schlüssel für Wohnung 3 – Übergabe", Text: "Sehr geehrte Frau Schwerdtlein,\n\nder Schlüssel liegt bereit.\n.\nEnde",
		HTML: "<p>Sehr geehrte Frau Schwerdtlein,</p>", InReplyTo: "abc@example.org",
		Files: []mailbox.File{{Name: "Übergabe.pdf", ContentType: "application/pdf", Data: []byte("%PDF-1.4 test")}},
	}
	raw, err := o.Build()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "marthe@") {
		t.Error("Bcc im Kopf")
	}
	snd := mailbox.Sender{Host: "127.0.0.1", Port: port, User: "faust@example.org", Auth: mailbox.AuthPassword, Secret: "pudel"}
	if err := snd.Send(context.Background(), o.From.Email, o.Recipients(), raw); err != nil {
		t.Fatal(err)
	}
	got := srv.Sent()
	if len(got) != 1 || len(got[0].To) != 2 || got[0].From != "faust@example.org" {
		t.Fatalf("gesendet: %+v", got)
	}
	m, err := mailbox.Parse(got[0].Raw, mailbox.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if m.Subject != o.Subject || m.MessageID != o.MessageID || m.InReplyTo != "abc@example.org" || len(m.Parts) != 1 || m.Parts[0].Name != "Übergabe.pdf" ||
		!strings.Contains(m.Text, "liegt bereit.\n.\nEnde") || m.To[0].Name != "Margarete Schwerdtlein" {
		t.Errorf("zurückgelesen: %+v / %q", m, m.Text)
	}
	snd.Secret = "falsch"
	if err := snd.Send(context.Background(), o.From.Email, o.Recipients(), raw); err == nil {
		t.Error("falsches Passwort angenommen")
	}
	snd.Host = "smtp.example.org"
	if err := snd.Send(context.Background(), o.From.Email, o.Recipients(), raw); err == nil || !strings.Contains(err.Error(), "ohne TLS") {
		t.Errorf("ohne TLS: %v", err)
	}
}

func TestParseAddresses(t *testing.T) {
	l, err := mailbox.ParseAddresses("Faust <Faust@Example.org>; wagner@example.org\nmephisto")
	if err == nil || len(l) != 2 || l[0].Email != "faust@example.org" || l[0].Name != "Faust" {
		t.Errorf("%v %+v", err, l)
	}
}
