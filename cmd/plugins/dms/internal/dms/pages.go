package dms

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// pagesCommand: Befehl des Katalogs für „Seiten behalten …“ (seit 0.52.0); {pages}
// kommt aus der Aktion. Welches Programm es tut, steht im Katalog (Einstellungen → Befehle).
const pagesCommand = "PDF_PAGES"

// pagesRe: Seitenangabe, z. B. 1-12, 1-3,5 oder 2-z (z = letzte Seite).
var pagesRe = regexp.MustCompile(`^[0-9z]+(-[0-9z]+)?(,[0-9z]+(-[0-9z]+)?)*$`)

// normPages: Leerzeichen heraus, „;“ wie „,“; leer oder unlesbar → Fehler.
func normPages(s string) (string, error) {
	p := strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(s), " ", ""), ";", ",")
	p = strings.ReplaceAll(strings.ReplaceAll(p, "–", "-"), "Z", "z")
	if p == "" || !pagesRe.MatchString(p) {
		return "", crud.Invalid("Seiten bitte wie 1-12 oder 1-3,5 angeben")
	}
	return p, nil
}

// keepPagesAction: Aktion „Seiten behalten …“ – nur die angegebenen Seiten bleiben in
// der Datei im Eingang (z. B. versehentlich mitgescannte Belege); danach Text neu.
func (m *Module) keepPagesAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		Data struct {
			Pages string `json:"keep_pages"`
		} `json:"data"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	pages, err := normPages(in.Data.Pages)
	if err != nil {
		return sdk.Response{}, err
	}
	d, err := m.writableDoc(ctx, req.Payload, "update")
	if err != nil {
		return sdk.Response{}, err
	}
	if d.Status != stInbox || d.InboxFile == "" {
		return sdk.Response{}, crud.Invalid("Seiten lassen sich nur bei Dokumenten im Eingang entfernen")
	}
	c, err := m.loadCommand(ctx, pagesCommand)
	if err != nil {
		return sdk.Response{}, err
	}
	if !c.fits(d.ContentType) {
		return sdk.Response{}, crud.Invalid("Seiten behalten geht nur bei PDF (Datei ist %s)", d.ContentType)
	}
	content, err := m.content(ctx, d)
	if err != nil {
		return sdk.Response{}, err
	}
	_, file, _, err := m.runOnFile(ctx, d.ID, d.FileName, content, c, "", map[string]string{"{pages}": pages})
	if err != nil {
		return sdk.Response{}, err
	}
	if len(file) == 0 {
		return sdk.Response{}, crud.Invalid("Befehl %s hat keine Datei geschrieben", c.Code)
	}
	if err := m.replaceContent(ctx, d, file); err != nil {
		return sdk.Response{}, err
	}
	msg := fmt.Sprintf("Seiten %s behalten", pages)
	if resp, err := m.recognizeAction(ctx, sdk.Request{Payload: map[string]any{"id": d.ID}}); err == nil {
		var r struct {
			Message string `json:"message"`
		}
		if sdk.Decode(resp.Payload, &r) == nil && r.Message != "" {
			msg += " – " + r.Message
		}
	} else {
		msg += " – Text nicht neu erkannt: " + err.Error()
	}
	m.refreshSearch(ctx, d.ID)
	m.appendLog(ctx, d.ID, msg)
	return sdk.Response{Payload: map[string]any{"id": d.ID, "message": msg}}, nil
}
