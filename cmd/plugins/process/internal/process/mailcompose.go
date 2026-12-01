package process

import (
	"context"
	"fmt"
	"slices"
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
	{Key: "mail_partners", Label: "Empfänger", Type: metamodel.TypeSelect, ActionOnly: true, Multiple: true,
		Help: "Partner des Vorgangs und Mieter der laufenden Mietverhältnisse im Gebäude des Vorgangs (bzw. des Mietobjekts) zum Ankreuzen. " +
			"Bei mehreren Empfängern gibt es keine persönlichen Verweise wie {{ANREDE}}."},
	{Key: "mail_tenants", Label: "Alle Mieter ankreuzen", Type: tBool, ActionOnly: true, Trigger: true,
		Help: "Kreuzt alle Mieter des Gebäudes an und schaltet die Blindkopie ein."},
	{Key: "mail_partner", Label: "Weiterer Empfänger", Type: tText, ActionOnly: true, Lookup: lookupPartner,
		Help: "Ein Geschäftspartner, der nicht in der Liste steht (Adresse aus dessen Kommunikation E-Mail)."},
	{Key: "mail_recipients", Label: "An (Adresse)", Type: tText, ActionOnly: true,
		Help: "Nur ohne Geschäftspartner bzw. für eine andere Adresse, z. B. Name <adresse@example.org>; mehrere mit Komma."},
	{Key: "mail_bcc", Label: "Als Blindkopie (BCC)", Type: tBool, ActionOnly: true,
		Help: "Jeder Empfänger sieht nur sich selbst; „An“ ist das eigene Postfach. Für Rundschreiben an mehrere Mieter."},
	{Key: "mail_subject", Label: "Betreff", Type: tText, ActionOnly: true, Required: true, Wide: true,
		Help: "Vorbelegt mit Nummer und Betreff des Vorgangs."},
	{Key: "mail_body", Label: "Text", Type: tArea, ActionOnly: true,
		Help: "Markdown. Vorbelegt mit den Bezügen des Vorgangs (Vorgang, übergeordneter Vorgang, Mietobjekt, Vertrag, WE, Gebäude, Objekt). " +
			"Der Entwurf öffnet sich im Postausgang – dort Text fertig schreiben, Textbausteine einfügen und senden."},
}

var mailFieldKeys = []string{"mail_partners", "mail_tenants", "mail_partner", "mail_recipients", "mail_bcc", "mail_subject", "mail_body"}

// mailFormState: Empfänger zum Ankreuzen (seit 0.20.0: Partner des Vorgangs und Mieter des
// Gebäudes), Betreff und Bezüge vorbelegen.
func (m *Module) mailFormState(ctx context.Context, req metamodel.FormStateRequest) (metamodel.FormState, error) {
	st := metamodel.FormState{Fields: map[string]metamodel.FieldState{}}
	cc, id, err := processKey(req.ID)
	if err != nil {
		return st, nil
	}
	partner, subject, body, err := m.mailDefaults(ctx, cc, id)
	if err != nil || subject == "" {
		return st, err
	}
	tenants, building, _ := m.buildingTenants(ctx, cc, id) // ohne Gebäude: nur der Partner des Vorgangs
	var cands []string
	for _, p := range append([]string{partner}, tenants...) {
		if p != "" && !slices.Contains(cands, p) {
			cands = append(cands, p)
		}
	}
	opts := make([]metamodel.Option, len(cands))
	for i, p := range cands {
		label := m.partnerName(ctx, p)
		if slices.Contains(tenants, p) {
			label += " – Mieter"
		}
		opts[i] = metamodel.Option{Value: p, Label: strings.TrimSpace(label)}
	}
	fs := metamodel.FieldState{Options: opts}
	if len(opts) == 0 {
		no := false
		fs.Visible = &no
	}
	if len(tenants) == 0 {
		no := false
		st.Fields["mail_tenants"] = metamodel.FieldState{Visible: &no}
	}
	chosen := splitList(req.Values["mail_partners"])
	switch {
	case crud.AsBool(req.Values["mail_tenants"]) && len(tenants) > 0:
		for _, t := range tenants {
			if !slices.Contains(chosen, t) {
				chosen = append(chosen, t)
			}
		}
		yes := "true"
		st.Fields["mail_bcc"] = metamodel.FieldState{Value: &yes}
		st.Message = fmt.Sprintf("%d Mieter im Gebäude %s angekreuzt – als Blindkopie", len(tenants), building)
	case req.Values["mail_subject"] == "" && partner != "":
		chosen = []string{partner}
	}
	if v := strings.Join(chosen, ","); v != "" {
		fs.Value = &v
	}
	st.Fields["mail_partners"] = fs
	if req.Values["mail_subject"] != "" {
		return st, nil
	}
	set := func(k, v string) {
		if v != "" {
			st.Fields[k] = metamodel.FieldState{Value: &v}
		}
	}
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
	partners, to := splitAny(d["mail_partners"]), strings.TrimSpace(crud.Str(d["mail_recipients"]))
	if p := strings.TrimSpace(crud.Str(d["mail_partner"])); p != "" && !slices.Contains(partners, p) {
		partners = append(partners, p)
	}
	if len(partners) == 0 && to == "" {
		return sdk.Response{}, crud.Invalid("Empfänger fehlt – Geschäftspartner oder Adresse angeben")
	}
	subject := strings.TrimSpace(crud.Str(d["mail_subject"]))
	if subject == "" {
		return sdk.Response{}, crud.Invalid("Betreff fehlt")
	}
	resp, err := m.services.Call(ctx, "MailOutgoing", "compose", map[string]any{"company_code": cc, "partner_ids": partners, "bcc": crud.AsBool(d["mail_bcc"]), "recipients": to,
		"subject": subject, "body": crud.Str(d["mail_body"]), "process_id": id, "contract_id": crud.Str(row[0])})
	if err != nil {
		return sdk.Response{}, fmt.Errorf("Entwurf im Postausgang: %w", err)
	}
	var out struct {
		ID      string   `json:"id"`
		OutID   string   `json:"out_id"`
		Missing []string `json:"missing"` // mail 0.13.1: Partner ohne Mailadresse
	}
	if err := sdk.Decode(resp.Payload, &out); err != nil || out.ID == "" {
		return sdk.Response{}, fmt.Errorf("Entwurf im Postausgang ohne Nummer")
	}
	msg := "Entwurf " + out.OutID + " im Postausgang – fertig schreiben und senden; gesendet und Antworten darauf kommen zum Vorgang " + id
	if len(out.Missing) > 0 {
		msg += ". Ohne Mailadresse, nicht dabei: " + strings.Join(out.Missing, ", ")
	}
	return sdk.Response{Payload: map[string]any{"message": msg,
		"navigate": map[string]any{"object": "MailOutgoing", "id": out.ID}}}, nil
}

// buildingTenants (seit 0.20.0): Partner der laufenden Mietverhältnisse im Gebäude des
// Vorgangs – Gebäude des Vorgangs, sonst das des Mietobjekts (Contract.buildingTenants).
func (m *Module) buildingTenants(ctx context.Context, cc, id string) ([]string, string, error) {
	row, err := m.one(ctx, "SELECT COALESCE(building_id, ''), COALESCE(object_id, '') FROM process__process WHERE company_code = ? AND process_id = ?", cc, id)
	if err != nil || row == nil {
		return nil, "", err
	}
	building := crud.Str(row[0])
	if building == "" && crud.Str(row[1]) != "" {
		if resp, err := m.services.Call(ctx, "RentObject", "get", map[string]any{"id": cc + "|" + crud.Str(row[1])}); err == nil {
			var ro struct {
				Building string `json:"building_id"`
			}
			if sdk.Decode(resp.Payload, &ro) == nil {
				building = ro.Building
			}
		}
	}
	if building == "" {
		return nil, "", crud.Invalid("Der Vorgang hat kein Gebäude (bzw. Mietobjekt) – Mieter einzeln als „Weiterer Empfänger“ wählen")
	}
	resp, err := m.services.Call(ctx, "Contract", "buildingTenants", map[string]any{"id": cc + "|" + building})
	if err != nil {
		return nil, building, fmt.Errorf("Mieter des Gebäudes %s: %w", building, err)
	}
	var out struct {
		Items []struct {
			Partner string `json:"partner_id"`
		} `json:"items"`
	}
	if err := sdk.Decode(resp.Payload, &out); err != nil {
		return nil, building, err
	}
	var ids []string
	for _, it := range out.Items {
		if it.Partner != "" && !slices.Contains(ids, it.Partner) {
			ids = append(ids, it.Partner)
		}
	}
	return ids, building, nil
}

// splitList: Werte durch Komma.
func splitList(s string) []string { return splitAny(s) }

// splitAny: Werte als Liste oder Text mit Komma, ohne leere und doppelte.
func splitAny(v any) []string {
	var parts []string
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			parts = append(parts, crud.Str(e))
		}
	case []string:
		parts = x
	case string:
		parts = strings.Split(x, ",")
	}
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}
