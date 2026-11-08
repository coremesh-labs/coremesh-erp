package mailbox

import (
	"strings"
	"testing"
)

// Inline-Bilder (seit mail 0.9.0): HTML mit cid:-Verweis, Bild als multipart/related.
func TestBuildInline(t *testing.T) {
	o := &Outgoing{From: Address{Name: "Faust", Email: "faust@faust.example"}, To: []Address{{Email: "gretchen@example.org"}},
		Subject: "Einladung", Text: "Link: https://app.example/#inv:x", HTML: `<p><img src="cid:qr1@cm"></p>`,
		Inline: []File{{Name: "qr1.png", ContentType: "image/png", Data: []byte("\x89PNG...."), ContentID: "qr1@cm"}}}
	raw, err := o.Build()
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, want := range []string{"multipart/alternative", `multipart/related; type="text/html"`, "Content-Id: <qr1@cm>", "inline; filename=qr1.png"} {
		if !strings.Contains(s, want) {
			t.Fatalf("fehlt %q in\n%s", want, s)
		}
	}
	m, err := Parse(raw, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Parts) != 1 || !m.Parts[0].Inline || m.Parts[0].ContentID != "qr1@cm" {
		t.Fatalf("Teile: %+v", m.Parts)
	}
	if !strings.Contains(m.Text, "#inv:x") {
		t.Fatalf("Text: %q", m.Text)
	}
}
