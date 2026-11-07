package mail

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Anmeldung mit OAuth 2.0 (seit 0.2.0) – für Gmail, wenn App-Passwörter fehlen:
//
//  1. Am Postfach Anmeldung „OAuth 2.0“, Client-ID und Client-Secret aus der Google Cloud
//     Console (OAuth-Client „Desktop-App“); Adressen und Berechtigung schlägt die Maske vor.
//  2. „Anmeldung starten“: Link zur Anmeldeseite (mit PKCE und Prüfwert state).
//  3. Nach der Anmeldung leitet Google auf die Rückleitungsadresse (Vorgabe http://localhost);
//     die Adresse aus dem Browser (bzw. nur der Code) kommt in „Anmeldung abschließen …“.
//     Das Modul tauscht den Code gegen ein Erneuerungstoken, verschlüsselt gespeichert.
//  4. Beim Abruf holt das Modul damit ein Zugriffstoken (gilt etwa eine Stunde, im Speicher)
//     und meldet sich per SASL XOAUTH2 an.

// oauthSuggest: Vorschlag der Maske für Google (nur Vorbelegung, am Postfach änderbar).
var oauthSuggest = map[string]string{
	"oauth_auth_url":  "https://accounts.google.com/o/oauth2/v2/auth",
	"oauth_token_url": "https://oauth2.googleapis.com/token",
	"oauth_scope":     "https://mail.google.com/",
	"oauth_redirect":  "http://localhost",
}

type token struct {
	value string
	until time.Time
}

func (m *Module) oauthRow(ctx context.Context, cc, box string) (secret, refresh, verifier, state string, err error) {
	r, err := m.one(ctx, "SELECT COALESCE(client_secret, ''), COALESCE(refresh_token, ''), COALESCE(verifier, ''), COALESCE(state, '') FROM mail__oauth WHERE company_code = ? AND mailbox = ?", cc, box)
	if err != nil || r == nil {
		return "", "", "", "", err
	}
	return crud.Str(r[0]), crud.Str(r[1]), crud.Str(r[2]), crud.Str(r[3]), nil
}

// setOAuth: Spalten von mail__oauth setzen (Zeile bei Bedarf anlegen).
func (m *Module) setOAuth(ctx context.Context, cc, box string, cols map[string]any) error {
	if r, err := m.one(ctx, "SELECT 1 FROM mail__oauth WHERE company_code = ? AND mailbox = ?", cc, box); err != nil {
		return err
	} else if r == nil {
		if _, err := m.db.Exec(ctx, "INSERT INTO mail__oauth (company_code, mailbox) VALUES (?, ?)", cc, box); err != nil {
			return err
		}
	}
	var sets []string
	var args []any
	for _, k := range sortedKeys(cols) {
		sets = append(sets, k+" = ?")
		args = append(args, cols[k])
	}
	_, err := m.db.Exec(ctx, "UPDATE mail__oauth SET "+strings.Join(sets, ", ")+" WHERE company_code = ? AND mailbox = ?", append(args, cc, box)...)
	return err
}

func randomB64(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// authURL: Anmeldeseite mit PKCE (S256).
func authURL(b *box, verifier, state string) string {
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{"client_id": {b.OAuth.ClientID}, "redirect_uri": {b.OAuth.Redirect}, "response_type": {"code"}, "scope": {b.OAuth.Scope},
		"access_type": {"offline"}, "prompt": {"consent"}, "state": {state}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"}, "login_hint": {b.Account.User}}
	sep := "?"
	if strings.Contains(b.OAuth.AuthURL, "?") {
		sep = "&"
	}
	return b.OAuth.AuthURL + sep + q.Encode()
}

func (m *Module) oauthBox(ctx context.Context, id string) (*box, error) {
	cc, code, err := splitKey(id, "Postfach")
	if err != nil {
		return nil, err
	}
	if err := requireWrite(ctx, mailboxObject, "update", cc); err != nil {
		return nil, err
	}
	b, err := m.loadBox(ctx, cc, code, false)
	if err != nil {
		return nil, err
	}
	if b.Account.Auth != "OAUTH2" {
		return nil, crud.Invalid("Postfach %s meldet sich nicht mit OAuth 2.0 an (Anmeldung am Postfach umstellen)", code)
	}
	if b.OAuth.ClientID == "" || b.OAuth.AuthURL == "" || b.OAuth.TokenURL == "" || b.OAuth.Scope == "" || b.OAuth.Redirect == "" {
		return nil, crud.Invalid("Postfach %s: Client-ID, Adressen, Berechtigung bzw. Rückleitung für OAuth fehlen", code)
	}
	return b, nil
}

// oauthStartAction: MailMailbox.oauthStart – Anmeldeseite vorbereiten.
func (m *Module) oauthStartAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	b, err := m.oauthBox(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	verifier, state := randomB64(48), randomB64(18)
	if err := m.setOAuth(ctx, b.CC, b.Code, map[string]any{"verifier": verifier, "state": state, "started_at": m.stamp()}); err != nil {
		return sdk.Response{}, err
	}
	u := authURL(b, verifier, state)
	return sdk.Response{Payload: map[string]any{
		"message": "Anmeldung vorbereitet: Link „Bei Google anmelden“ am Postfach öffnen (oder die Adresse unten kopieren und im Browser öffnen), anmelden und zustimmen. " +
			"Danach steht im Browser eine Adresse mit „code=“ (die Seite selbst darf einen Fehler zeigen) – diese Adresse kopieren und in „Anmeldung abschließen …“ einfügen.",
		"copy": []any{map[string]any{"label": "Adresse der Anmeldeseite", "value": u}}}}, nil
}

// oauthFinishAction: MailMailbox.oauthFinish {data: {oauth_response}} – Code gegen Token tauschen.
func (m *Module) oauthFinishAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	b, err := m.oauthBox(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	sealedSecret, _, verifier, state, err := m.oauthRow(ctx, b.CC, b.Code)
	if err != nil {
		return sdk.Response{}, err
	}
	if verifier == "" {
		return sdk.Response{}, crud.Invalid("Erst „Anmeldung starten“")
	}
	resp := strings.TrimSpace(crud.Str(in.Data["oauth_response"]))
	code := resp
	if strings.Contains(resp, "code=") {
		u, err := url.Parse(resp)
		if err != nil {
			return sdk.Response{}, crud.Invalid("Adresse nicht lesbar: %v", err)
		}
		q := u.Query()
		if e := q.Get("error"); e != "" {
			return sdk.Response{}, crud.Invalid("Google meldet: %s – Anmeldung neu starten", e)
		}
		if q.Get("state") != state {
			return sdk.Response{}, crud.Invalid("Die Adresse gehört nicht zur zuletzt gestarteten Anmeldung – „Anmeldung starten“ und den neuen Link verwenden")
		}
		code = q.Get("code")
	}
	if code == "" {
		return sdk.Response{}, crud.Invalid("Adresse aus dem Browser nach der Anmeldung (mit „code=“) einfügen")
	}
	secret := ""
	if sealedSecret != "" {
		if secret, err = m.unseal(ctx, sealedSecret); err != nil {
			return sdk.Response{}, err
		}
	}
	tok, err := m.tokenRequest(ctx, b.OAuth.TokenURL, url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {b.OAuth.ClientID},
		"client_secret": {secret}, "redirect_uri": {b.OAuth.Redirect}, "code_verifier": {verifier}})
	if err != nil {
		return sdk.Response{}, err
	}
	if tok.Refresh == "" {
		return sdk.Response{}, crud.Invalid("Google hat kein Erneuerungstoken geliefert – Anmeldung neu starten (Zustimmung erneut geben)")
	}
	sealed, err := m.seal(ctx, tok.Refresh)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := m.setOAuth(ctx, b.CC, b.Code, map[string]any{"refresh_token": sealed, "verifier": nil, "state": nil, "token_at": m.stamp()}); err != nil {
		return sdk.Response{}, err
	}
	m.tokMu.Lock()
	m.tokens[b.CC+"|"+b.Code] = token{value: tok.Access, until: m.now().Add(time.Duration(tok.Expires-60) * time.Second)}
	m.tokMu.Unlock()
	return sdk.Response{Payload: map[string]any{"message": "Angemeldet – jetzt „Verbindung prüfen“"}}, nil
}

type tokenResp struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	Expires int    `json:"expires_in"`
	Error   string `json:"error"`
	Desc    string `json:"error_description"`
}

func (m *Module) tokenRequest(ctx context.Context, endpoint string, form url.Values) (tokenResp, error) {
	var out tokenResp
	if form.Get("client_secret") == "" {
		form.Del("client_secret")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return out, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := m.http.Do(req)
	if err != nil {
		return out, crud.Invalid("Anmeldedienst nicht erreichbar: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = json.Unmarshal(body, &out)
	if resp.StatusCode != http.StatusOK || out.Access == "" {
		why := firstNonEmpty(out.Desc, out.Error, resp.Status)
		if out.Error == "invalid_grant" {
			return out, crud.Invalid("Anmeldung abgelaufen bzw. widerrufen (%s) – am Postfach „Anmeldung starten“ und neu anmelden", why)
		}
		return out, crud.Invalid("Anmeldedienst lehnt ab: %s", why)
	}
	if out.Expires <= 60 {
		out.Expires = 3600
	}
	return out, nil
}

// accessToken: gültiges Zugriffstoken (aus dem Speicher bzw. mit dem Erneuerungstoken).
func (m *Module) accessToken(ctx context.Context, b *box) (string, error) {
	k := b.CC + "|" + b.Code
	m.tokMu.Lock()
	t, ok := m.tokens[k]
	m.tokMu.Unlock()
	if ok && m.now().Before(t.until) {
		return t.value, nil
	}
	sealedSecret, sealedRefresh, _, _, err := m.oauthRow(ctx, b.CC, b.Code)
	if err != nil {
		return "", err
	}
	if sealedRefresh == "" {
		return "", crud.Invalid("Postfach %s: noch nicht bei Google angemeldet – „Anmeldung starten“", b.Code)
	}
	refresh, err := m.unseal(ctx, sealedRefresh)
	if err != nil {
		return "", err
	}
	secret := ""
	if sealedSecret != "" {
		if secret, err = m.unseal(ctx, sealedSecret); err != nil {
			return "", err
		}
	}
	tok, err := m.tokenRequest(ctx, b.OAuth.TokenURL, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh},
		"client_id": {b.OAuth.ClientID}, "client_secret": {secret}})
	if err != nil {
		return "", err
	}
	m.tokMu.Lock()
	m.tokens[k] = token{value: tok.Access, until: m.now().Add(time.Duration(tok.Expires-60) * time.Second)}
	m.tokMu.Unlock()
	return tok.Access, nil
}

// oauthDecorate: Stand der Anmeldung und Link zur Anmeldeseite (nach „Anmeldung starten“).
func (m *Module) oauthDecorate(ctx context.Context, rec crud.Record) {
	rec["oauth_client_secret"], rec["oauth_link"] = nil, nil
	if crud.Str(rec["auth"]) != "OAUTH2" {
		return
	}
	cc, code := crud.Str(rec["company_code"]), crud.Str(rec["code"])
	sealedSecret, refresh, verifier, state, err := m.oauthRow(ctx, cc, code)
	if err != nil {
		return
	}
	rec["has_client_secret"] = sealedSecret != ""
	r, _ := m.one(ctx, "SELECT COALESCE(token_at, ''), COALESCE(started_at, '') FROM mail__oauth WHERE company_code = ? AND mailbox = ?", cc, code)
	switch {
	case refresh != "" && r != nil:
		rec["oauth_status"] = "angemeldet seit " + germanStamp(crud.Str(r[0]))
	case verifier != "":
		rec["oauth_status"] = "Anmeldung gestartet – Link öffnen, dann „Anmeldung abschließen …“"
	default:
		rec["oauth_status"] = "nicht angemeldet – „Anmeldung starten“"
	}
	if verifier != "" {
		if b, err := m.loadBox(ctx, cc, code, false); err == nil && b.OAuth.ClientID != "" {
			rec["oauth_link"] = "Bei Google anmelden"
			links, _ := rec["_links"].(map[string]any)
			if links == nil {
				links = map[string]any{}
			}
			links["oauth_link"] = authURL(b, verifier, state)
			rec["_links"] = links
		}
	}
}

func germanStamp(s string) string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return s
	}
	return germanTime(t)
}

// oauthFields: Felder am Postfach (Gruppe OAuth 2.0, nur bei dieser Anmeldung).
func oauthFields() []crud.Field {
	show := &metamodel.Condition{Field: "auth", Values: []string{"OAUTH2"}}
	g := "OAuth 2.0"
	return []crud.Field{
		{Key: "oauth_status", Label: "Anmeldung", Type: tText, ReadOnly: true, Virtual: true, Group: g, ShowIf: show},
		{Key: "oauth_link", Label: "Anmeldeseite", Help: "Erscheint nach „Anmeldung starten“", Type: tText, ReadOnly: true, Virtual: true, Group: g, ShowIf: show},
		{Key: "oauth_client_id", Label: "Client-ID", Help: "Google Cloud Console → APIs & Dienste → Anmeldedaten → OAuth-Client „Desktop-App“", Short: "Client-ID",
			Type: tText, Wide: true, Group: g, ShowIf: show},
		{Key: "oauth_client_secret", Label: "Clientschlüssel", Help: "Wird nur geschrieben und nicht wieder angezeigt; leer = unverändert", Short: "Clientschlüssel",
			Type: tPass, Virtual: true, VirtualUpdate: true, Group: g, ShowIf: show},
		{Key: "has_client_secret", Label: "Clientschlüssel gespeichert", Type: tBool, ReadOnly: true, Virtual: true, Group: g, ShowIf: show},
		{Key: "oauth_auth_url", Label: "Adresse der Anmeldeseite", Type: tText, Wide: true, Group: g, ShowIf: show},
		{Key: "oauth_token_url", Label: "Adresse für Token", Type: tText, Wide: true, Group: g, ShowIf: show},
		{Key: "oauth_scope", Label: "Berechtigung (Scope)", Type: tText, Wide: true, Group: g, ShowIf: show},
		{Key: "oauth_redirect", Label: "Rückleitung nach der Anmeldung", Help: "Wie beim OAuth-Client; Desktop-App: http://localhost", Short: "Rückleitung",
			Type: tText, Wide: true, Group: g, ShowIf: show},
		{Key: "oauth_response", Label: "Adresse aus dem Browser", Help: "Nach der Anmeldung die Adresse aus der Adresszeile kopieren (enthält „code=“)", Type: tText, Wide: true, ActionOnly: true},
	}
}

// validateOAuth: Felder prüfen, Clientschlüssel verschlüsselt speichern.
func (m *Module) validateOAuth(ctx context.Context, rec crud.Record) error {
	cc, code := crud.Str(rec["company_code"]), crud.Str(rec["code"])
	for _, k := range []string{"oauth_client_id", "oauth_auth_url", "oauth_token_url", "oauth_scope", "oauth_redirect"} {
		rec[k] = nilIfEmpty(strings.TrimSpace(crud.Str(rec[k])))
	}
	sec := strings.TrimSpace(crud.Str(rec["oauth_client_secret"]))
	delete(rec, "oauth_client_secret")
	if rec["auth"] != "OAUTH2" {
		return nil
	}
	if rec["oauth_client_id"] == nil {
		return crud.Invalid("OAuth 2.0: Client-ID fehlt (Google Cloud Console → Anmeldedaten)")
	}
	for _, k := range []string{"oauth_auth_url", "oauth_token_url"} {
		if u := crud.Str(rec[k]); !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://127.0.0.1") && !strings.HasPrefix(u, "http://localhost") {
			return crud.Invalid("OAuth 2.0: %s muss mit https:// beginnen (http nur für localhost)", k)
		}
	}
	if rec["oauth_scope"] == nil || rec["oauth_redirect"] == nil {
		return crud.Invalid("OAuth 2.0: Berechtigung und Rückleitung angeben")
	}
	if sec != "" {
		sealed, err := m.seal(ctx, sec)
		if err != nil {
			return err
		}
		return m.setOAuth(ctx, cc, code, map[string]any{"client_secret": sealed})
	}
	return nil
}
