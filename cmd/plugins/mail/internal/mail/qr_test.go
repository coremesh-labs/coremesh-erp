package mail

import (
	"fmt"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox"
	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox/mailtest"
)

// TestComposeQR (0.9.0): MailOutgoing.compose legt die Mail mit QR-Code an und sendet sie;
// der QR-Code steht als eingebettetes Bild im HTML, im Klartext als Link.
func TestComposeQR(t *testing.T) {
	w := newWorld(t, 10)
	smtpSrv := mailtest.NewSMTP("faust@faust.example", strings.ReplaceAll(pass, " ", ""))
	smtpSrv.Box = w.srv
	port, err := smtpSrv.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer smtpSrv.Close()
	mb := w.must(mailboxObject, "get", map[string]any{"id": "2000|FAUST"})
	mb["smtp_host"], mb["smtp_port"] = "127.0.0.1", port
	delete(mb, "password")
	w.must(mailboxObject, "update", map[string]any{"id": "2000|FAUST", "data": mb})

	if _, err := w.call(outgoingObject, "compose", map[string]any{"company_code": "2000", "partner_id": "BP-OHNE", "subject": "x", "body": "y"}); err == nil {
		t.Fatal("ohne Mailadresse angelegt")
	}
	r := w.must(outgoingObject, "compose", map[string]any{"company_code": "2000", "recipients": "Marthe <marthe@example.org>",
		"subject": "Einladung zur App", "body": "Guten Tag,\n\nbitte öffnen Sie den Link.",
		"qr": []any{map[string]any{"text": "https://app.example/#inv:abc", "caption": "Einladungslink"}}, "send": true})
	if r["status"] != outSent {
		t.Fatalf("nicht gesendet: %v", r)
	}
	o := w.must(outgoingObject, "get", map[string]any{"id": r["id"]})
	if !strings.Contains(o["qr_info"].(string), "#inv:abc") {
		t.Fatalf("QR-Info: %v", o["qr_info"])
	}
	raw, err := gunzipB64(w.str("SELECT raw_gz FROM mail__outgoing WHERE out_id = ?", r["out_id"]))
	if err != nil {
		t.Fatal(err)
	}
	pm, err := mailbox.Parse(raw, mailbox.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(pm.Parts) != 1 || pm.Parts[0].ContentType != "image/png" || pm.Parts[0].ContentID != "qr1@coremesh" {
		t.Fatalf("Teile: %+v", pm.Parts)
	}
	if !strings.Contains(pm.Text, "Einladungslink:\nhttps://app.example/#inv:abc") || strings.Contains(pm.Text, "CMQRMARK") {
		t.Fatalf("Klartext: %q", pm.Text)
	}
	if !strings.Contains(strings.ReplaceAll(string(raw), "=\r\n", ""), "cid:qr1@coremesh") {
		t.Fatal("HTML ohne cid-Verweis")
	}
	if v := mailbox.HTMLView(raw); !strings.Contains(v, "data:image/png;base64,") || strings.Contains(v, "cid:") {
		t.Fatalf("Ansicht der gesendeten Mail: %s", v)
	}
	// Vorschau mit data:-Bild
	pv := w.must(outgoingObject, "mdPreview", map[string]any{"values": map[string]any{"out_id": r["out_id"], "body": "Hallo"}})
	if !strings.Contains(pv["html"].(string), "data:image/png;base64,") {
		t.Fatal("Vorschau ohne QR-Code")
	}
}

// TestComposeBcc (0.13.0): mehrere Geschäftspartner als Blindkopie – „An“ ist das eigene
// Postfach, die Partner stehen in „Blindkopie an“; ohne Adresse eines Partners: Fehler mit Namen.
func TestComposeBcc(t *testing.T) {
	w := newWorld(t, 10)
	mb := w.must(mailboxObject, "get", map[string]any{"id": "2000|FAUST"})
	mb["smtp_host"] = "127.0.0.1"
	delete(mb, "password")
	w.must(mailboxObject, "update", map[string]any{"id": "2000|FAUST", "data": mb})
	if _, err := w.call(outgoingObject, "compose", map[string]any{"company_code": "2000", "partner_ids": []any{"BP-OHNE"}, "bcc": true,
		"subject": "x", "body": "y"}); err == nil || !strings.Contains(err.Error(), "Keine Mailadresse") {
		t.Fatalf("ohne Adresse: %v", err)
	}
	// mehrere: Partner ohne Adresse fehlen und werden genannt (0.13.1)
	if r := w.must(outgoingObject, "compose", map[string]any{"company_code": "2000", "partner_ids": []any{"BP-MARTHE", "BP-OHNE"}, "bcc": true,
		"subject": "x", "body": "y"}); fmt.Sprint(r["missing"]) != "[BP-OHNE]" || !strings.Contains(fmt.Sprint(r["message"]), "nicht dabei") {
		t.Fatalf("ohne Adresse übersprungen: %v", r)
	}
	r := w.must(outgoingObject, "compose", map[string]any{"company_code": "2000", "partner_ids": "BP-MARTHE", "recipients": "Wagner <wagner@example.org>", "bcc": true,
		"subject": "Wasser abgestellt", "body": "Guten Tag,\n\nam Montag wird das Wasser abgestellt."})
	o := w.must(outgoingObject, "get", map[string]any{"id": r["id"]})
	bcc, to := fmt.Sprint(o["bcc"]), fmt.Sprint(o["recipients"])
	if !strings.Contains(bcc, "marthe@example.org") || !strings.Contains(bcc, "wagner@example.org") || strings.Contains(to, "example.org") || o["partner_id"] != "BP-MARTHE" {
		t.Fatalf("an %q, bcc %q, partner %v", to, bcc, o["partner_id"])
	}
	// ohne Blindkopie: alle unter „An“, ein Partner bleibt Empfänger
	r = w.must(outgoingObject, "compose", map[string]any{"company_code": "2000", "partner_ids": []any{"BP-MARTHE"}, "subject": "x", "body": "y"})
	o = w.must(outgoingObject, "get", map[string]any{"id": r["id"]})
	if !strings.Contains(fmt.Sprint(o["recipients"]), "marthe@example.org") || o["partner_id"] != "BP-MARTHE" || o["bcc"] != nil {
		t.Fatalf("ein Empfänger: %v", o)
	}
}
