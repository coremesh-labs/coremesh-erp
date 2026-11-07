package export

import (
	"context"
	"encoding/base64"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Nachverfolgung von Mails (seit 0.12.0) – Dienste für das Plugin mail an einer Ablage
// (Ziel OBJECTSTORE). Der Worker vor dem Bucket (deploy/r2-worker) liefert
//
//	GET  /t/<id>.png   das Signaturbild der Mail (bzw. ein unsichtbares Pixel) und legt
//	                   e/<ms>-<id>-open ab – nur, wenn k/<id> existiert;
//	POST /c/<id>       Empfangsbestätigung von der Seite app/receipt.html → e/<ms>-<id>-confirm.
//
// trackPut: {company_code, code, path, content (Base64), content_type} – nur die Pfade
// k/<id> (Kennung einer gesendeten Mail), s/<sha256>.<png|jpg|gif> (Signaturbild) und
// app/receipt.html (Bestätigungsseite). Antwort {"public_url"}.
// trackEvents: {company_code, code} – Ereignisse e/… lesen und in der Ablage löschen.
// Antwort {"items": [{"path", "body"}], "public_url"}.

var trackPathRe = regexp.MustCompile(`^(k/[A-Za-z0-9_-]{16,64}|s/[0-9a-f]{64}\.(png|jpg|gif)|app/receipt\.html)$`)

const trackEventPrefix = "e/"

func (m *Module) trackTarget(ctx context.Context, cc, code string) (*storeTgt, storeWriter, string, error) {
	if userOf(ctx) != "" { // Benutzer: Ziel lesen dürfen (Zeitgeber ohne Benutzer)
		if ok, err := sdk.CheckAccess(ctx, targetObject, "get", cc); err != nil || !ok {
			return nil, nil, "", fmt.Errorf("%w: Ziel %s im Buchungskreis %s", sdk.ErrPermissionDenied, code, cc)
		}
	}
	t, err := m.storeTarget(ctx, cc, code)
	if err != nil {
		return nil, nil, "", err
	}
	w, err := t.writer()
	if err != nil {
		return nil, nil, "", err
	}
	r, err := m.db.Query(ctx, "SELECT COALESCE(public_url, '') FROM export__target WHERE company_code = ? AND code = ?", cc, code)
	if err != nil {
		return nil, nil, "", err
	}
	pub := ""
	if len(r.Rows) > 0 {
		pub = crud.Str(r.Rows[0][0])
	}
	if pub != "" && !strings.HasSuffix(pub, "/") {
		pub += "/"
	}
	return t, w, pub, nil
}

func (m *Module) trackPutAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		CC          string `json:"company_code"`
		Code        string `json:"code"`
		Path        string `json:"path"`
		Content     string `json:"content"`
		ContentType string `json:"content_type"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	if !trackPathRe.MatchString(in.Path) {
		return sdk.Response{}, crud.Invalid("Pfad %q ist für die Nachverfolgung nicht erlaubt", in.Path)
	}
	b, err := base64.StdEncoding.DecodeString(in.Content)
	if err != nil || len(b) > 512*1024 {
		return sdk.Response{}, crud.Invalid("Inhalt: Base64 bis 512 KB erwartet")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	_, w, pub, err := m.trackTarget(ctx, in.CC, in.Code)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := w.put(in.Path, b); err != nil {
		return sdk.Response{}, fmt.Errorf("Ablage %s: %s schreiben: %w", in.Code, in.Path, err)
	}
	return sdk.Response{Payload: map[string]any{"public_url": pub}}, nil
}

func (m *Module) trackEventsAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		CC   string `json:"company_code"`
		Code string `json:"code"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	_, w, pub, err := m.trackTarget(ctx, in.CC, in.Code)
	if err != nil {
		return sdk.Response{}, err
	}
	paths, err := w.list(trackEventPrefix)
	if err != nil {
		return sdk.Response{}, err
	}
	sort.Strings(paths)
	items := []any{}
	for _, p := range paths {
		if len(items) >= 500 {
			break
		}
		body, err := w.get(p)
		if err != nil {
			m.log.Warn("Nachverfolgung: Ereignis nicht lesbar", "path", p, "error", err)
			continue
		}
		items = append(items, map[string]any{"path": p, "body": string(body)})
		if err := w.remove(p); err != nil {
			m.log.Warn("Nachverfolgung: Ereignis nicht gelöscht", "path", p, "error", err)
		}
	}
	return sdk.Response{Payload: map[string]any{"items": items, "public_url": pub}}, nil
}
