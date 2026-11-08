package process

import (
	"context"
	"fmt"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Teilvorgang anlegen (seit 0.15.0): der Vorgang dient als Vorlage – Maske
// vorbelegt mit Art, Betreff, Beschreibung, Verantwortlichem, Partner und
// Fristen; Bezüge (checkParent), Schritte und Partner in Rollen werden übernommen.

const actSubProcess = "subProcess"

var subFields = []crud.Field{
	{Key: "sub_type", Label: "Vorgangsart", Type: tText, ActionOnly: true, Required: true, Lookup: catalogLookup("ProcessType"),
		Help: "Vorbelegt mit der Art dieses Vorgangs. Bei einer anderen Art kommen die Schritte aus deren Schrittvorlage."},
	{Key: "sub_subject", Label: "Betreff", Type: tText, ActionOnly: true, Required: true, Wide: true,
		Help: "Vorbelegt mit dem Betreff dieses Vorgangs – um das Gewerk bzw. den Teil ergänzen, z. B. „… – Elektro“."},
	{Key: "sub_short_name", Label: "Kurzbezeichnung", Type: tText, ActionOnly: true,
		Help: "Ordner im DMS neben der Nummer; leer = aus dem Betreff."},
	{Key: "sub_description", Label: "Beschreibung", Type: tArea, ActionOnly: true,
		Help: "Vorbelegt mit der Beschreibung dieses Vorgangs – nur anpassen, was für den Teilvorgang anders ist."},
	{Key: "sub_assignee", Label: "Verantwortlich", Type: tText, ActionOnly: true, Lookup: crud.LookupUser,
		Help: "Vorbelegt wie hier; leer = ich."},
	{Key: "sub_partner", Label: "Partner", Type: tText, ActionOnly: true, Lookup: lookupPartner,
		Help: "Hauptpartner des Teilvorgangs, z. B. der Handwerker des Gewerks. Vorbelegt mit dem Partner dieses Vorgangs."},
	{Key: "sub_follow_up", Label: "Wiedervorlage", Type: tDate, ActionOnly: true,
		Help: "Vorbelegt wie hier; Pflicht, solange der Teilvorgang offen ist."},
	{Key: "sub_answer_due", Label: "Erledigung bis", Type: tDate, ActionOnly: true, Help: "Vorbelegt wie hier."},
	{Key: "sub_no_steps", Label: "Schritte nicht übernehmen", Type: tBool, ActionOnly: true,
		Help: "Ohne Häkchen bekommt der Teilvorgang die offenen Schritte dieses Vorgangs (Fristen neu ab heute), bei gleicher Vorgangsart statt der Schrittvorlage. Mit Häkchen gilt die Schrittvorlage der Vorgangsart."},
	{Key: "sub_no_partners", Label: "Partner in Rollen nicht übernehmen", Type: tBool, ActionOnly: true,
		Help: "Ohne Häkchen bekommt der Teilvorgang die Partner in Rollen dieses Vorgangs (z. B. Architekt, Eigentümer)."},
}

var subFieldKeys = func() []string {
	k := make([]string, len(subFields))
	for i, f := range subFields {
		k[i] = f.Key
	}
	return k
}()

// subFormState: Maske aus dem Vorgang vorbelegen (nur beim ersten Öffnen).
func (m *Module) subFormState(ctx context.Context, req metamodel.FormStateRequest) (metamodel.FormState, error) {
	st := metamodel.FormState{Fields: map[string]metamodel.FieldState{}}
	if req.Values["sub_subject"] != "" || req.Values["sub_type"] != "" {
		return st, nil
	}
	cc, id, err := processKey(req.ID)
	if err != nil {
		return st, nil
	}
	row, err := m.one(ctx, `SELECT process_type, subject, COALESCE(description, ''), COALESCE(assignee, ''), COALESCE(partner_id, ''),
		COALESCE(follow_up, ''), COALESCE(answer_due, '') FROM process__process WHERE company_code = ? AND process_id = ?`, cc, id)
	if err != nil || row == nil {
		return st, err
	}
	for i, k := range []string{"sub_type", "sub_subject", "sub_description", "sub_assignee", "sub_partner", "sub_follow_up", "sub_answer_due"} {
		v := crud.Str(row[i])
		if k == "sub_follow_up" || k == "sub_answer_due" {
			v = dateStr(row[i])
		}
		if v != "" {
			st.Fields[k] = metamodel.FieldState{Value: &v}
		}
	}
	st.Message = "Vorbelegt aus " + id + " – Betreff und Beschreibung anpassen."
	return st, nil
}

// subProcessAction: Process.subProcess {id, data {sub_*}} – Teilvorgang aus diesem Vorgang.
func (m *Module) subProcessAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, parent, err := processKey(in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, processObject, "create", cc); err != nil {
		return sdk.Response{}, err
	}
	row, err := m.one(ctx, `SELECT process_type, COALESCE(priority, ''), COALESCE(deputy, ''), event_date FROM process__process
		WHERE company_code = ? AND process_id = ?`, cc, parent)
	if err != nil {
		return sdk.Response{}, err
	}
	if row == nil {
		return sdk.Response{}, crud.Invalid("Vorgang %s gibt es nicht", parent)
	}
	d := in.Data
	typ := firstNonEmpty(trimUpper(d["sub_type"]), crud.Str(row[0]))
	subject := strings.TrimSpace(crud.Str(d["sub_subject"]))
	if subject == "" {
		return sdk.Response{}, crud.Invalid("Betreff fehlt")
	}
	data := map[string]any{"company_code": cc, "process_type": typ, "subject": subject, "parent_id": parent,
		"short_name": nilIfEmpty(strings.TrimSpace(crud.Str(d["sub_short_name"]))), "description": nilIfEmpty(crud.Str(d["sub_description"])),
		"assignee": nilIfEmpty(crud.Str(d["sub_assignee"])), "partner_id": nilIfEmpty(crud.Str(d["sub_partner"])),
		"follow_up": nilIfEmpty(dateStr(d["sub_follow_up"])), "answer_due": nilIfEmpty(dateStr(d["sub_answer_due"])),
		"priority": nilIfEmpty(crud.Str(row[1])), "deputy": nilIfEmpty(crud.Str(row[2])), "event_date": nilIfEmpty(dateStr(row[3]))}
	for k, v := range data {
		if v == nil {
			delete(data, k)
		}
	}
	resp, err := m.set.Entity(processObject).Create(ctx, map[string]any{"data": data})
	if err != nil {
		return sdk.Response{}, err
	}
	pid := createdID(resp)
	if pid == "" {
		return sdk.Response{}, fmt.Errorf("Teilvorgang angelegt, aber ohne Nummer")
	}
	var extra []string
	if !crud.AsBool(d["sub_no_steps"]) && typ == crud.Str(row[0]) {
		n, err := m.copySteps(ctx, cc, parent, pid)
		if err != nil {
			return sdk.Response{}, err
		}
		extra = append(extra, fmt.Sprintf("%d Schritte", n))
	}
	if !crud.AsBool(d["sub_no_partners"]) {
		n, err := m.copyPartners(ctx, cc, parent, pid)
		if err != nil {
			return sdk.Response{}, err
		}
		extra = append(extra, fmt.Sprintf("%d Partner", n))
	}
	if err := m.refresh(ctx, cc, pid); err != nil {
		return sdk.Response{}, err
	}
	msg := fmt.Sprintf("Teilvorgang %s „%s“ angelegt", pid, subject)
	if len(extra) > 0 {
		msg += " (übernommen: " + strings.Join(extra, ", ") + ")"
	}
	return sdk.Response{Payload: map[string]any{"message": msg, "process_id": pid}}, nil
}

func createdID(resp sdk.Response) string {
	if rec, ok := resp.Payload.(crud.Record); ok {
		return crud.Str(rec["process_id"])
	}
	if mm, ok := resp.Payload.(map[string]any); ok {
		return crud.Str(mm["process_id"])
	}
	return ""
}

// copySteps: offene Schritte des Vorgangs ersetzen die aus der Schrittvorlage; Fristen neu ab heute.
func (m *Module) copySteps(ctx context.Context, cc, from, to string) (int, error) {
	res, err := m.db.Query(ctx, `SELECT name, COALESCE(checklist, ''), COALESCE(role_hint, ''), due_basis, due_days, required, step_no FROM process__step
		WHERE company_code = ? AND process_id = ? AND status = ? ORDER BY step_no`, cc, from, stepOpen)
	if err != nil {
		return 0, err
	}
	if len(res.Rows) == 0 {
		return 0, nil
	}
	if _, err := m.db.Exec(ctx, "DELETE FROM process__step WHERE company_code = ? AND process_id = ?", cc, to); err != nil {
		return 0, err
	}
	ev, err := m.one(ctx, "SELECT COALESCE(opened_on, ''), event_date FROM process__process WHERE company_code = ? AND process_id = ?", cc, to)
	if err != nil || ev == nil {
		return 0, err
	}
	opened, event := dateStr(ev[0]), dateStr(ev[1])
	for i, r := range res.Rows {
		basis := crud.Str(r[3])
		due := stepDue(basis, r[4], opened, event, "")
		if basis == basisPrev && i == 0 {
			due = stepDue(basisOpen, r[4], opened, event, "")
		}
		if err := m.insertRow(ctx, "step", map[string]any{"company_code": cc, "process_id": to, "step_no": r[6], "name": r[0],
			"checklist": nilIfEmpty(crud.Str(r[1])), "role_hint": nilIfEmpty(crud.Str(r[2])), "due_basis": basis, "due_days": r[4],
			"required": crud.AsBool(r[5]), "due_date": nilIfEmpty(due), "status": stepOpen}); err != nil {
			return 0, err
		}
	}
	return len(res.Rows), nil
}

// copyPartners: Partner in Rollen übernehmen (vorhandene bleiben).
func (m *Module) copyPartners(ctx context.Context, cc, from, to string) (int, error) {
	r, err := m.db.Exec(ctx, `INSERT INTO process__partner (company_code, process_id, role_code, partner_id, note)
		SELECT company_code, ?, role_code, partner_id, note FROM process__partner p WHERE company_code = ? AND process_id = ?
		AND NOT EXISTS (SELECT 1 FROM process__partner q WHERE q.company_code = p.company_code AND q.process_id = ?
		AND q.role_code = p.role_code AND q.partner_id = p.partner_id)`, to, cc, from, to)
	if err != nil {
		return 0, err
	}
	return int(r.RowsAffected), nil
}
