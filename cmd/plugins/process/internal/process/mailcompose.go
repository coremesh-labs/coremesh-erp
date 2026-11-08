package process

import (
	"context"
	"fmt"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// E-Mail schreiben (seit 0.15.0): Entwurf im Postausgang (MailOutgoing.compose) mit
// Bezug zum Vorgang – Betreff mit Nummer, unter dem Text alle Bezüge. Gesendet legt
// das Postfach die Mail zum Vorgang ab, Antworten darauf ebenso (mail 0.10.0).

const actMail = "mail"

var mailFields = []crud.Field{
	{Key: "mail_partner", Label: "An", Type: tText, ActionOnly: true, Lookup: lookupPartner,
		Help: "Empfänger als Geschäftspartner (Adresse aus dessen Kommunikation E-Mail). Vorbelegt mit dem Partner des Vorgangs."},
	{Key: "mail_recipients", Label: "An (Adresse)", Type: tText, ActionOnly: true,
		Help: "Nur ohne Geschäftspartner bzw. für eine andere Adresse, z. B. Name <adresse@example.org>; mehrere mit Komma."},
	{Key: "mail_subject", Label: "Betreff", Type: tText, ActionOnly: true, Required: true, Wide: true,
		Help: "Vorbelegt mit Nummer und Betreff des Vorgangs."},
	{Key: "mail_body", Label: "Text", Type: tArea, ActionOnly: true,
		Help: "Markdown. Vorbelegt mit den Bezügen des Vorgangs (Vorgang, übergeordneter Vorgang, Mietobjekt, Vertrag, WE, Gebäude, Objekt). " +
			"Der Entwurf öffnet sich im Postausgang – dort Text fertig schreiben, Textbausteine einfügen und senden."},
}

var mailFieldKeys = []string{"mail_partner", "mail_recipients", "mail_subject", "mail_body"}

// mailFormState: Empfänger, Betreff und Bezüge vorbelegen.
func (m *Module) mailFormState(ctx context.Context, req metamodel.FormStateRequest) (metamodel.FormState, error) {
	st := metamodel.FormState{Fields: map[string]metamodel.FieldState{}}
	if req.Values["mail_subject"] != "" {
		return st, nil
	}
	cc, id, err := processKey(req.ID)
	if err != nil {
		return st, nil
	}
	partner, subject, body, err := m.mailDefaults(ctx, cc, id)
	if err != nil || subject == "" {
		return st, err
	}
	set := func(k, v string) {
		if v != "" {
			st.Fields[k] = metamodel.FieldState{Value: &v}
		}
	}
	set("mail_partner", partner)
	set("mail_subject", subject)
	set("mail_body", body)
	return st, nil
}

// mailDefaults: Partner, Betreff und Text mit den Bezügen.
func (m *Module) mailDefaults(ctx context.Context, cc, id string) (partner, subject, body string, err error) {
	row, err := m.one(ctx, `SELECT subject, COALESCE(partner_id, ''), COALESCE(parent_id, ''), COALESCE(contract_id, ''), COALESCE(object_id, ''),
		COALESCE(entity_id, ''), COALESCE(building_id, ''), COALESCE(asset_id, '') FROM process__process WHERE company_code = ? AND process_id = ?`, cc, id)
	if err != nil || row == nil {
		return "", "", "", err
	}
	subject = id + " " + crud.Str(row[0])
	lines := []string{"Vorgang: " + id + " „" + crud.Str(row[0]) + "“"}
	if p := crud.Str(row[2]); p != "" {
		if r, _ := m.one(ctx, "SELECT subject FROM process__process WHERE company_code = ? AND process_id = ?", cc, p); r != nil {
			lines = append(lines, "Teil von: "+p+" „"+crud.Str(r[0])+"“")
		}
	}
	for i, ref := range []struct {
		key string
		lk  *metamodel.Lookup
	}{{"contract_id", lookupContract}, {"object_id", lookupRentObject}, {"entity_id", lookupEntity}, {"building_id", lookupBuilding}, {"asset_id", lookupAsset}} {
		if v := crud.Str(row[3+i]); v != "" {
			lines = append(lines, m.fieldShort(ref.key)+": "+m.refLabel(ctx, ref.lk, cc, v))
		}
	}
	body = "Guten Tag,\n\n\n\n---\n" + strings.Join(lines, "  \n")
	return crud.Str(row[1]), subject, body, nil
}

// refLabel: Bezeichnung eines Bezugs („Bezeichnung (Nummer)“), sonst die Nummer.
func (m *Module) refLabel(ctx context.Context, lk *metamodel.Lookup, cc, v string) string {
	resp, err := m.services.Call(ctx, lk.Object, "get", map[string]any{"id": cc + "|" + v})
	if err != nil {
		return v
	}
	var rec map[string]any
	if sdk.Decode(resp.Payload, &rec) != nil {
		return v
	}
	var parts []string
	for _, f := range lk.LabelFields {
		if s := strings.TrimSpace(crud.Str(rec[f])); s != "" {
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 {
		return v
	}
	return strings.Join(parts, " ") + " (" + v + ")"
}

// mailAction: Process.mail {id, data {mail_*}} – Entwurf im Postausgang, dann dorthin.
func (m *Module) mailAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, id, err := processKey(in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, processObject, "note", cc); err != nil {
		return sdk.Response{}, err
	}
	row, err := m.one(ctx, "SELECT COALESCE(contract_id, '') FROM process__process WHERE company_code = ? AND process_id = ?", cc, id)
	if err != nil {
		return sdk.Response{}, err
	}
	if row == nil {
		return sdk.Response{}, crud.Invalid("Vorgang %s gibt es nicht", id)
	}
	d := in.Data
	partner, to := strings.TrimSpace(crud.Str(d["mail_partner"])), strings.TrimSpace(crud.Str(d["mail_recipients"]))
	if partner == "" && to == "" {
		return sdk.Response{}, crud.Invalid("Empfänger fehlt – Geschäftspartner oder Adresse angeben")
	}
	subject := strings.TrimSpace(crud.Str(d["mail_subject"]))
	if subject == "" {
		return sdk.Response{}, crud.Invalid("Betreff fehlt")
	}
	resp, err := m.services.Call(ctx, "MailOutgoing", "compose", map[string]any{"company_code": cc, "partner_id": partner, "recipients": to,
		"subject": subject, "body": crud.Str(d["mail_body"]), "process_id": id, "contract_id": crud.Str(row[0])})
	if err != nil {
		return sdk.Response{}, fmt.Errorf("Entwurf im Postausgang: %w", err)
	}
	var out struct {
		ID    string `json:"id"`
		OutID string `json:"out_id"`
	}
	if err := sdk.Decode(resp.Payload, &out); err != nil || out.ID == "" {
		return sdk.Response{}, fmt.Errorf("Entwurf im Postausgang ohne Nummer")
	}
	return sdk.Response{Payload: map[string]any{"message": "Entwurf " + out.OutID + " im Postausgang – fertig schreiben und senden; " +
		"gesendet und Antworten darauf kommen zum Vorgang " + id,
		"navigate": map[string]any{"object": "MailOutgoing", "id": out.ID}}}, nil
}
