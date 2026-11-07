package mail

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox/mailtest"
)

// fakeGoogle: Token-Endpunkt mit PKCE-Prüfung; Codes werden einmal eingelöst.
type fakeGoogle struct {
	mu        sync.Mutex
	challenge string // vom Test aus der Anmeldeadresse
	issued    int
	refreshes int
	revoked   bool
}

func (g *fakeGoogle) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	_ = r.ParseForm()
	fail := func(e string) { w.WriteHeader(400); fmt.Fprintf(w, `{"error":%q,"error_description":"Test"}`, e) }
	if r.Form.Get("client_id") != "faust.apps.example" || r.Form.Get("client_secret") != "pudel-kern" {
		fail("invalid_client")
		return
	}
	switch r.Form.Get("grant_type") {
	case "authorization_code":
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if r.Form.Get("code") != "4/osterspaziergang" || base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge || r.Form.Get("redirect_uri") != "http://localhost" {
			fail("invalid_grant")
			return
		}
		g.issued++
		fmt.Fprintf(w, `{"access_token":"ya29.tok%d","refresh_token":"1//erneuern","expires_in":3599}`, g.issued)
	case "refresh_token":
		if g.revoked || r.Form.Get("refresh_token") != "1//erneuern" {
			fail("invalid_grant")
			return
		}
		g.refreshes++
		g.issued++
		fmt.Fprintf(w, `{"access_token":"ya29.tok%d","expires_in":3599}`, g.issued)
	default:
		fail("unsupported_grant_type")
	}
}

func TestOAuthFlow(t *testing.T) {
	e := setup(t)
	g := &fakeGoogle{}
	ts := httptest.NewServer(g)
	defer ts.Close()
	srv := mailtest.New("x", "y", true)
	srv.Add("INBOX", mailText("Wagner <wagner@example.org>", "faust@faust.example", "Homunculus", "Mon, 2 Nov 2026 10:00:00 +0100", "Es wird!"), time.Now())
	host, port, err := srv.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	// Maske schlägt die Google-Adressen vor
	st, err := e.m.mailboxFormState(e.ctx, metaReq("create", map[string]string{"company_code": "2000", "auth": "OAUTH2"}))
	if err != nil || *st.Fields["oauth_scope"].Value != "https://mail.google.com/" {
		t.Fatalf("Vorschlag: %v %v", st, err)
	}
	_, err = e.call(mailboxObject, "create", map[string]any{"data": map[string]any{"company_code": "2000", "code": "FAUST", "name": "Faust", "protocol": "IMAP",
		"host": host, "port": port, "tls": false, "user_name": "faust@faust.example", "auth": "OAUTH2", "mail_doc_type": "LETTER"}})
	expect(t, err, sdk.ErrInvalidArgument, "ohne Client-ID")
	e.must(mailboxObject, "create", map[string]any{"data": map[string]any{"company_code": "2000", "code": "FAUST", "name": "Faust", "protocol": "IMAP",
		"host": host, "port": port, "tls": false, "user_name": "faust@faust.example", "auth": "OAUTH2", "mail_doc_type": "LETTER",
		"oauth_client_id": "faust.apps.example", "oauth_client_secret": "pudel-kern", "oauth_auth_url": "https://accounts.example/auth",
		"oauth_token_url": ts.URL, "oauth_scope": "https://mail.google.com/", "oauth_redirect": "http://localhost"}})
	if s := e.str("SELECT client_secret FROM mail__oauth"); !strings.HasPrefix(s, "x1:") {
		t.Fatalf("Clientschlüssel unverschlüsselt: %q", s)
	}
	_, err = e.call(mailboxObject, "check", map[string]any{"id": "2000|FAUST"})
	if err == nil || !strings.Contains(err.Error(), "noch nicht bei Google angemeldet") {
		t.Fatalf("ohne Anmeldung: %v", err)
	}
	r := e.must(mailboxObject, "oauthStart", map[string]any{"id": "2000|FAUST"})
	u, _ := url.Parse(fmt.Sprint(r["copy"].([]any)[0].(map[string]any)["value"]))
	q := u.Query()
	if q.Get("access_type") != "offline" || q.Get("code_challenge_method") != "S256" || q.Get("login_hint") != "faust@faust.example" {
		t.Fatalf("Anmeldeadresse: %s", u)
	}
	g.challenge = q.Get("code_challenge")
	mb := e.must(mailboxObject, "get", map[string]any{"id": "2000|FAUST"})
	if links, _ := mb["_links"].(map[string]any); links["oauth_link"] != u.String() || mb["oauth_link"] != "Bei Google anmelden" {
		t.Fatalf("Link: %v", mb["_links"])
	}
	// fremder state wird abgelehnt
	_, err = e.call(mailboxObject, "oauthFinish", map[string]any{"id": "2000|FAUST", "data": map[string]any{"oauth_response": "http://localhost/?state=falsch&code=4/osterspaziergang"}})
	expect(t, err, sdk.ErrInvalidArgument, "fremder state")
	back := "http://localhost/?state=" + url.QueryEscape(q.Get("state")) + "&code=4/osterspaziergang&scope=https://mail.google.com/"
	e.must(mailboxObject, "oauthFinish", map[string]any{"id": "2000|FAUST", "data": map[string]any{"oauth_response": back}})
	if s := e.str("SELECT refresh_token FROM mail__oauth"); !strings.HasPrefix(s, "x1:") || strings.Contains(s, "erneuern") {
		t.Fatalf("Erneuerungstoken: %q", s)
	}
	srv.Tokens["ya29.tok1"] = "faust@faust.example"
	if r := e.must(mailboxObject, "check", map[string]any{"id": "2000|FAUST"}); !strings.Contains(fmt.Sprint(r["message"]), "INBOX: 1 Mails") {
		t.Fatalf("Prüfen: %v", r)
	}
	// Token abgelaufen: neu holen mit dem Erneuerungstoken
	e.m.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	srv.Tokens["ya29.tok2"] = "faust@faust.example"
	e.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	if g.refreshes != 1 || e.count("SELECT COUNT(*) FROM mail__message") != 1 {
		t.Fatalf("Erneuern: %d, Mails %d", g.refreshes, e.count("SELECT COUNT(*) FROM mail__message"))
	}
	// widerrufen: verständliche Meldung
	e.m.now = func() time.Time { return time.Now().Add(4 * time.Hour) }
	g.revoked = true
	_, err = e.call(mailboxObject, "check", map[string]any{"id": "2000|FAUST"})
	if err == nil || !strings.Contains(err.Error(), "neu anmelden") {
		t.Fatalf("widerrufen: %v", err)
	}
}
