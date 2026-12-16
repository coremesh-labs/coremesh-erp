package mail

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Zwei Schritte (seit 0.6.0): „Vorgang zuordnen …“, „Ins Tagebuch …“, „Neuer Vorgang …“
// und „Nur ins DMS …“ merken die Ablage an der Mail vor (plan_action, plan_data) – sie
// bleibt in der Liste, die Bezüge stehen an ihr (Spalte „Ablage“). „Ablegen“ führt die
// vorgemerkte Ablage aus (DMS, Verlauf, Anhänge) und nimmt die Mail aus der Liste;
// „Zuordnung aufheben“ verwirft sie. Seit 0.6.4 legt „Neuer Vorgang …“ den Vorgang sofort
// an und merkt die Mail ihm zugeordnet vor (er bleibt beim Aufheben bestehen).

var planNames = map[action]string{actAssign: "assign", actDiary: "diary", actNew: "newProcess", actDMS: "dmsOnly"}

func planOf(name string) (action, bool) {
	for a, n := range planNames {
		if n == name {
			return a, true
		}
	}
	return 0, false
}

// planAction: Ablage vormerken (Prüfung ohne Wirkung, Beschriftung mit Bezeichnungen).
func (m *Module) planAction(a action) func(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	return func(ctx context.Context, req sdk.Request) (sdk.Response, error) {
		var in recordInput
		if err := sdk.Decode(req.Payload, &in); err != nil {
			return sdk.Response{}, err
		}
		row, err := m.loadMessage(ctx, in.ID)
		if err != nil {
			return sdk.Response{}, err
		}
		if err := requireWrite(ctx, messageObject, "assign", row.CC); err != nil {
			return sdk.Response{}, err
		}
		b, err := m.loadBox(ctx, row.CC, row.Mailbox, false)
		if err != nil {
			return sdk.Response{}, err
		}
		d := map[string]any{}
		for k, v := range in.Data {
			if strings.HasPrefix(k, "sel_") && k != "sel_handling" {
				d[k] = v
			}
		}
		a := a // seit 0.6.4: „Neuer Vorgang …“ wird zu „Vorgang zuordnen“
		label, err := m.planLabel(ctx, b, row, a, d)
		if err != nil {
			return sdk.Response{}, err
		}
		// seit 0.23.0: Verfahren für alle Anhänge und Ersatzablage gleich mit; fehlt eine Ablage,
		// sagt es schon das Vormerken (neuer Vorgang und Tagebuch: erst beim Ablegen)
		var h *mailHandling
		if code := crud.Str(trimUpper(in.Data["sel_handling"])); code != "" {
			by, _, err := m.handlings(ctx, row.CC)
			if err != nil {
				return sdk.Response{}, err
			}
			if h = by[code]; h == nil {
				return sdk.Response{}, crud.Invalid("Verfahren %q gibt es im Buchungskreis %s nicht (Einstellungen → Verfahren für Anhänge)", code, row.CC)
			}
		}
		if a == actAssign || a == actDMS {
			f, err := m.checkFiling(ctx, b, row, a, in.Data)
			if err != nil {
				return sdk.Response{}, err
			}
			if len(f.Missing) > 0 {
				return sdk.Response{}, crud.Invalid("Keine Ablage gefunden für %s – bitte hier eine Ersatzablage wählen oder am Postfach %s „Ablage empfangener Mails“ eintragen",
					strings.Join(f.Missing, ", "), b.Code)
			}
		}
		created := ""
		if a == actNew {
			// seit 0.6.4: den Vorgang gleich anlegen – er ist sofort sichtbar und auswählbar;
			// die Mail wird ihm zugeordnet vorgemerkt
			cc := row.CC
			contract := strings.TrimPrefix(strings.TrimSpace(crud.Str(d["sel_contract"])), cc+"|")
			partner := firstNonEmpty(crud.Str(d["sel_partner"]), row.Partner)
			if partner == "" {
				partner = m.contractPartner(ctx, cc, contract)
			}
			subject := firstNonEmpty(crud.Str(d["sel_subject"]), row.Subject, "E-Mail")
			p, err := m.createProcess(ctx, cc, trimUpper(d["sel_type"]), subject, contract, partner)
			if err != nil {
				return sdk.Response{}, err
			}
			delete(d, "sel_type")
			delete(d, "sel_subject")
			d["sel_process"] = p
			a = actAssign
			if label, err = m.planLabel(ctx, b, row, a, d); err != nil {
				return sdk.Response{}, err
			}
			created = "Vorgang " + p + " angelegt · "
		}
		raw, _ := json.Marshal(d)
		// seit 0.6.2: Vorgang, Vertrag und Partner an der Mail – Vertrag und Partner, wenn leer,
		// aus dem Vorgang bzw. dem Vertrag
		cc := row.CC
		process := ""
		if a == actAssign {
			process = strings.TrimPrefix(strings.TrimSpace(crud.Str(d["sel_process"])), cc+"|")
		}
		contract := strings.TrimPrefix(strings.TrimSpace(crud.Str(d["sel_contract"])), cc+"|")
		partner := strings.TrimSpace(crud.Str(d["sel_partner"]))
		pc, pp := m.processRefs(ctx, cc, process)
		if contract == "" {
			contract = pc
		}
		if partner == "" && row.Partner == "" {
			partner = firstNonEmpty(pp, m.contractPartner(ctx, cc, contract))
		}
		if _, err := m.db.Exec(ctx, `UPDATE mail__message SET plan_action = ?, plan_data = ?, plan_label = ?, plan_process = ?, plan_contract = ?,
			partner_id = COALESCE(?, partner_id) WHERE company_code = ? AND msg_id = ?`, planNames[a], string(raw), label, nilIfEmpty(process), nilIfEmpty(contract),
			nilIfEmpty(partner), row.CC, row.ID); err != nil {
			return sdk.Response{}, err
		}
		if h != nil {
			if _, _, err := m.setHandling(ctx, b, row, h); err != nil {
				return sdk.Response{}, err
			}
		}
		return sdk.Response{Payload: map[string]any{"message": created + "Vorgemerkt: " + label + " – mit „Ablegen“ abschließen"}}, nil
	}
}

// planLabel prüft die Eingaben wie beim Ablegen (ohne etwas anzulegen) und beschreibt die Ablage.
func (m *Module) planLabel(ctx context.Context, b *box, row *msgRow, a action, d map[string]any) (string, error) {
	if b.DocType == "" {
		return "", crud.Invalid("Postfach %s: Dokumentart der Mail im DMS fehlt (Einstellung am Postfach)", b.Code)
	}
	cc := row.CC
	contract := strings.TrimPrefix(strings.TrimSpace(crud.Str(d["sel_contract"])), cc+"|")
	var parts []string
	switch a {
	case actAssign:
		process := strings.TrimPrefix(strings.TrimSpace(crud.Str(d["sel_process"])), cc+"|")
		if process == "" {
			return "", crud.Invalid("Vorgang auswählen")
		}
		parts = append(parts, "Vorgang "+m.title(ctx, "Process", cc+"|"+process, process, "subject"))
		if contract == "" { // seit 0.6.1: Vertrag des Vorgangs
			if c, _ := m.processRefs(ctx, cc, process); c != "" {
				parts = append(parts, "Vertrag "+m.title(ctx, "Contract", cc+"|"+c, c, "designation")+" (aus dem Vorgang)")
			}
		}
	case actDiary:
		if contract == "" {
			return "", crud.Invalid("Für das Tagebuch den Vertrag (Mietverhältnis) auswählen")
		}
		if b.DiaryType == "" {
			return "", crud.Invalid("Am Postfach fehlt die Vorgangsart des Tagebuchs")
		}
		parts = append(parts, "Tagebuch zum Vertrag "+m.title(ctx, "Contract", cc+"|"+contract, contract, "designation"))
		contract = ""
	case actNew:
		pt := trimUpper(d["sel_type"])
		if pt == "" {
			return "", crud.Invalid("Vorgangsart auswählen")
		}
		parts = append(parts, "neuer Vorgang ("+pt+"): "+firstNonEmpty(crud.Str(d["sel_subject"]), row.Subject, "E-Mail"))
	case actDMS:
		parts = append(parts, "nur DMS")
	}
	if contract != "" {
		parts = append(parts, "Vertrag "+m.title(ctx, "Contract", cc+"|"+contract, contract, "designation"))
	}
	tref, err := m.targetRef(ctx, cc, d)
	if err != nil {
		return "", err
	}
	if tref != nil {
		parts = append(parts, tref.Label)
	}
	if toBool(d["sel_delete"]) && row.Parent == "" {
		parts = append(parts, "danach löschen")
	}
	return strings.Join(parts, " · "), nil
}

// title: „Schlüssel Bezeichnung“ eines Datensatzes; gibt es ihn nicht, ein Fehler beim Ablegen
// – hier nur der Schlüssel.
func (m *Module) title(ctx context.Context, object, id, key, field string) string {
	resp, err := m.services.Call(ctx, object, "get", map[string]any{"id": id})
	if err != nil {
		return key
	}
	var rec map[string]any
	if sdk.Decode(resp.Payload, &rec) != nil {
		return key
	}
	if t := strings.TrimSpace(crud.Str(rec[field])); t != "" {
		return key + " " + t
	}
	return key
}

// fileAction: vorgemerkte Ablage ausführen („Ablegen“).
func (m *Module) fileAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	row, err := m.loadMessage(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, messageObject, "assign", row.CC); err != nil {
		return sdk.Response{}, err
	}
	r, err := m.one(ctx, "SELECT COALESCE(plan_action, ''), COALESCE(plan_data, '') FROM mail__message WHERE company_code = ? AND msg_id = ?", row.CC, row.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	a, ok := planOf(crud.Str(r[0]))
	if !ok {
		return sdk.Response{}, crud.Invalid("Noch nichts vorgemerkt – zuerst „Vorgang zuordnen …“, „Ins Tagebuch …“, „Neuer Vorgang …“ oder „Nur ins DMS …“")
	}
	d := map[string]any{}
	if s := crud.Str(r[1]); s != "" {
		if err := json.Unmarshal([]byte(s), &d); err != nil {
			return sdk.Response{}, err
		}
	}
	b, err := m.loadBox(ctx, row.CC, row.Mailbox, false)
	if err != nil {
		return sdk.Response{}, err
	}
	msg, err := m.assign(ctx, b, row, a, d)
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": msg}}, nil
}

// unplanAction: Vormerkung verwerfen.
func (m *Module) unplanAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	row, err := m.loadMessage(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, messageObject, "assign", row.CC); err != nil {
		return sdk.Response{}, err
	}
	if _, err := m.db.Exec(ctx, "UPDATE mail__message SET plan_action = NULL, plan_data = NULL, plan_label = NULL, plan_process = NULL, plan_contract = NULL WHERE company_code = ? AND msg_id = ?", row.CC, row.ID); err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": "Vormerkung aufgehoben"}}, nil
}

// planValues: Eingaben der vorgemerkten Ablage für die Maske derselben Aktion.
func (m *Module) planValues(ctx context.Context, row *msgRow, actionName string) (map[string]string, string) {
	r, err := m.one(ctx, "SELECT COALESCE(plan_action, ''), COALESCE(plan_data, ''), COALESCE(plan_label, '') FROM mail__message WHERE company_code = ? AND msg_id = ?", row.CC, row.ID)
	if err != nil || r == nil || crud.Str(r[0]) == "" {
		return nil, ""
	}
	label := crud.Str(r[2])
	if crud.Str(r[0]) != actionName {
		return nil, label
	}
	d := map[string]any{}
	_ = json.Unmarshal([]byte(crud.Str(r[1])), &d)
	out := map[string]string{}
	for k, v := range d {
		if b, ok := v.(bool); ok && !b {
			continue // Häkchen aus: kein Wert (sonst zeigt die Maske „false“ als gesetzt)
		}
		if s := crud.Str(v); s != "" && s != "false" {
			out[k] = s
		}
	}
	return out, label
}

// processRefs: Vertrag und Geschäftspartner eines Vorgangs (leer, wenn es ihn nicht gibt).
func (m *Module) processRefs(ctx context.Context, cc, process string) (contract, partner string) {
	process = strings.TrimPrefix(strings.TrimSpace(process), cc+"|")
	if process == "" {
		return "", ""
	}
	resp, err := m.services.Call(ctx, "Process", "get", map[string]any{"id": cc + "|" + process})
	if err != nil {
		return "", ""
	}
	var rec map[string]any
	if sdk.Decode(resp.Payload, &rec) != nil {
		return "", ""
	}
	return strings.TrimPrefix(strings.TrimSpace(crud.Str(rec["contract_id"])), cc+"|"), strings.TrimSpace(crud.Str(rec["partner_id"]))
}

// contractPartner: Geschäftspartner des Vertrags (Feld partner_id), leer ohne Vertrag.
func (m *Module) contractPartner(ctx context.Context, cc, contract string) string {
	contract = strings.TrimPrefix(strings.TrimSpace(contract), cc+"|")
	if contract == "" {
		return ""
	}
	resp, err := m.services.Call(ctx, "Contract", "get", map[string]any{"id": cc + "|" + contract})
	if err != nil {
		return ""
	}
	var rec map[string]any
	if sdk.Decode(resp.Payload, &rec) != nil {
		return ""
	}
	return strings.TrimSpace(crud.Str(rec["partner_id"]))
}
