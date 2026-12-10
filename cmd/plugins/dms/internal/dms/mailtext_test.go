package dms

import (
	"strings"
	"testing"
)

func TestMailText(t *testing.T) {
	raw := "From: Gretchen <gretchen@example.org>\r\nTo: Faust <faust@example.org>\r\nDate: Tue, 03 Nov 2026 10:00:00 +0100\r\n" +
		"Subject: =?UTF-8?Q?Gr=C3=BC=C3=9Fe?=\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n" +
		"Diesen Weg k=C3=B6nnen wir nur miteinander gehen.\r\n"
	got, err := mailText([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Von: Gretchen <gretchen@example.org>", "An: Faust <faust@example.org>", "Betreff: Grüße", "Datum: 03.11.2026", "können wir nur miteinander"} {
		if !strings.Contains(got, want) {
			t.Errorf("fehlt %q in\n%s", want, got)
		}
	}
}
