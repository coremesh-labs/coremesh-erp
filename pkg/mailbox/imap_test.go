package mailbox_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox"
	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox/mailtest"
)

func msg(from, subj, body string) []byte {
	return []byte("From: " + from + "\r\nTo: Faust <faust@example.org>\r\nSubject: " + subj +
		"\r\nMessage-ID: <" + strings.ReplaceAll(subj, " ", ".") + "@example.org>\r\nDate: Mon, 2 Nov 2026 10:00:00 +0100\r\n\r\n" + body + "\r\n")
}

func dial(t *testing.T, srv *mailtest.Server, pass string) (mailbox.Session, error) {
	t.Helper()
	host, port, err := srv.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	return mailbox.Dial(context.Background(), mailbox.Account{Protocol: "IMAP", Host: host, Port: port, User: "faust",
		Auth: mailbox.AuthPassword, Secret: pass, Timeout: 5 * time.Second})
}

func TestIMAPWrongPassword(t *testing.T) {
	srv := mailtest.New("faust", "gretchen", true)
	_, err := dial(t, srv, "falsch")
	if !errors.Is(err, mailbox.ErrAuth) {
		t.Fatalf("erwartet ErrAuth, bekam %v", err)
	}
}

func TestIMAPNoTLSRemote(t *testing.T) {
	_, err := mailbox.Dial(context.Background(), mailbox.Account{Protocol: "IMAP", Host: "imap.example.org", User: "x",
		Auth: mailbox.AuthPassword, Secret: "y"})
	if err == nil || !strings.Contains(err.Error(), "TLS") {
		t.Fatalf("ohne TLS abzulehnen: %v", err)
	}
}

func TestIMAPSession(t *testing.T) {
	srv := mailtest.New("faust", "gretchen", true)
	srv.AddFolder("Wagner \"Labor\"", "")
	d1 := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	d2 := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	u1, _ := srv.Add("INBOX", msg("Mephisto <mephisto@hoelle.example>", "Wette", "Topp!"), d1)
	u2, gm2 := srv.Add("INBOX", msg("Marthe Schwerdtlein <marthe@example.org>", "Nachbarin", "Hallo"), d2)
	srv.Label("[Gmail]/Gesendet", gm2)
	s, err := dial(t, srv, "gretchen")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	fs, err := s.Folders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if f, ok := mailbox.FolderByRole(fs, mailbox.RoleSent); !ok || f.Name != "[Gmail]/Gesendet" {
		t.Fatalf("Gesendet: %+v", fs)
	}
	if f, ok := mailbox.FolderByRole(fs, mailbox.RoleTrash); !ok || f.Name != "[Gmail]/Papierkorb" {
		t.Fatalf("Papierkorb: %+v", fs)
	}
	st, err := s.Open(ctx, "INBOX")
	if err != nil || st.Count != 2 || st.Validity == 0 {
		t.Fatalf("Open: %+v %v", st, err)
	}
	all, err := s.UIDs(ctx, time.Time{})
	if err != nil || len(all) != 2 {
		t.Fatalf("UIDs: %v %v", all, err)
	}
	since, _ := s.UIDs(ctx, time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
	if len(since) != 1 || since[0] != u2 {
		t.Fatalf("SINCE: %v", since)
	}
	items, err := s.Items(ctx, all)
	if err != nil || len(items) != 2 {
		t.Fatalf("Items: %v %v", items, err)
	}
	for _, it := range items {
		if !strings.HasPrefix(it.ProviderID, "gm:") || it.Size == 0 || it.Date.IsZero() {
			t.Fatalf("Item: %+v", it)
		}
	}
	raw, err := s.Fetch(ctx, u1)
	if err != nil || !strings.Contains(string(raw), "Topp!") {
		t.Fatalf("Fetch: %q %v", raw, err)
	}
	if err := s.Trash(ctx, "INBOX", []uint32{u2}); err != nil {
		t.Fatal(err)
	}
	if got := srv.UIDs("INBOX"); len(got) != 1 || got[0] != u1 {
		t.Fatalf("INBOX nach Papierkorb: %v", got)
	}
	if got := srv.UIDs("[Gmail]/Gesendet"); len(got) != 0 {
		t.Fatalf("Gesendet nach Papierkorb: %v", got)
	}
	if got := srv.UIDs("[Gmail]/Papierkorb"); len(got) != 1 {
		t.Fatalf("Papierkorb: %v", got)
	}
	// Wieder lesbar nach Trash (Ordner offen)
	if _, err := s.Open(ctx, "INBOX"); err != nil {
		t.Fatal(err)
	}
	for _, c := range srv.Commands {
		if strings.Contains(c, "gretchen") {
			t.Fatal("Passwort im Befehlsprotokoll")
		}
	}
}

func TestIMAPTrashWithoutMove(t *testing.T) {
	srv := mailtest.New("faust", "gretchen", false)
	u, _ := srv.Add("INBOX", msg("wagner@example.org", "Homunculus", "Glas"), time.Now())
	s, err := dial(t, srv, "gretchen")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Trash(context.Background(), "INBOX", []uint32{u}); err != nil {
		t.Fatal(err)
	}
	if got := srv.UIDs("[Gmail]/Papierkorb"); len(got) != 1 {
		t.Fatalf("Papierkorb ohne MOVE: %v (%v)", got, srv.Commands)
	}
}

func TestIMAPXOAuth2(t *testing.T) {
	srv := mailtest.New("faust", "gretchen", true)
	srv.Tokens["ya29.gut"] = "faust@faust.example"
	host, port, err := srv.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	acc := mailbox.Account{Protocol: "IMAP", Host: host, Port: port, User: "faust@faust.example", Auth: mailbox.AuthOAuth2, Secret: "ya29.gut", Timeout: 5 * time.Second}
	s, err := mailbox.Dial(context.Background(), acc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open(context.Background(), "INBOX"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	acc.Secret = "ya29.abgelaufen"
	_, err = mailbox.Dial(context.Background(), acc)
	if !errors.Is(err, mailbox.ErrAuth) || !strings.Contains(err.Error(), "401") {
		t.Fatalf("abgelaufenes Token: %v", err)
	}
	for _, c := range srv.Commands {
		if strings.Contains(c, "ya29") {
			t.Fatal("Token im Protokoll")
		}
	}
}
