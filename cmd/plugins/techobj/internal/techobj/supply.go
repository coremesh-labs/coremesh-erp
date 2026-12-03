package techobj

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// --- Vertrag eines Messpunkts (seit 0.10.0) ----------------------------------------------
//
// Der Liefervertrag hängt als Verknüpfung am Messpunkt, nicht am Gerät: Ein Zählertausch
// ändert nichts daran, ein Versorgerwechsel beendet die alte Verknüpfung und beginnt eine neue.
// Welche Zähler einen Vertrag brauchen und in welcher Rolle, sagt der Katalog „Eigentum /
// Betrieb“; welche Vertragsarten zur Rolle passen, der Katalog „Rollen der Verknüpfung“.

const contractService = "Contract"

var contractFields = []crud.Field{
	{Key: "ct_role", Label: "Rolle", Help: "Leer = laut „Eigentum / Betrieb“ des Geräts, sonst Lieferant", Type: tText, ActionOnly: true, Trigger: true, Lookup: catalogLookup("TechLinkRole")},
	{Key: "ct_contract", Label: "Vertrag", Help: "Zur Auswahl stehen die Vertragsarten der Rolle", Type: tSel, ActionOnly: true, Required: true},
	{Key: "ct_from", Label: "Gültig ab", Help: "Leer = Beginn des Vertrags. Ein bisheriger Vertrag endet am Tag davor.", Type: tDate, ActionOnly: true},
}

func (m *Module) contractAction() crud.Action {
	return crud.Action{ActionConfig: metamodel.ActionConfig{Name: "assignContract", Label: "Vertrag zuordnen …", Icon: "icon-link", Record: true, Bulk: true, FormState: true,
		Fields: []string{"ct_role", "ct_contract", "ct_from"}}, Handle: m.assignContract}
}

// requiredRole: Rolle, in der das am Tag eingebaute Gerät einen Vertrag braucht ("" = keiner).
func (m *Module) requiredRole(ctx context.Context, cc, point, day string) (string, error) {
	return m.one(ctx, `SELECT COALESCE(o.contract_role, '') FROM techobj__installation i
		JOIN techobj__equipment e ON e.company_code = i.company_code AND e.equipment_id = i.equipment_id
		JOIN techobj__ownership o ON o.company_code = e.company_code AND o.code = e.ownership
		WHERE i.company_code = ? AND i.point_id = ? AND i.valid_from <= ? AND i.valid_to >= ?`, cc, point, day, day)
}

// contractRole: Rolle des Messpunkts, sonst die erste mit Vertragsarten (Lieferant).
func (m *Module) contractRole(ctx context.Context, cc, point string) (string, error) {
	if role, err := m.requiredRole(ctx, cc, point, crud.Today()); err != nil || role != "" {
		return role, err
	}
	return m.one(ctx, "SELECT code FROM techobj__link_role WHERE company_code = ? AND is_active = ? AND COALESCE(contract_types, '') <> '' ORDER BY sort_order, code", cc, true)
}

// contractText: Vertrag des Messpunkts am Tag; ein Unterzähler ohne eigenen nennt den Hauptzähler.
func (m *Module) contractText(ctx context.Context, cc, point, day string) (string, error) {
	role, err := m.contractRole(ctx, cc, point)
	if err != nil || role == "" {
		return "", err
	}
	if t, err := m.linkText(ctx, cc, "MeterPoint", point, role, day); err != nil || t != "" {
		return t, err
	}
	res, err := m.db.Query(ctx, `SELECT r.parent_id, p.designation FROM techobj__point_relation r
		JOIN techobj__point p ON p.company_code = r.company_code AND p.point_id = r.parent_id
		JOIN techobj__relation_type t ON t.company_code = r.company_code AND t.code = r.relation_type AND t.is_contained = ?
		WHERE r.company_code = ? AND r.child_id = ? AND r.valid_from <= ? AND r.valid_to >= ?`, true, cc, point, day, day)
	if err != nil || len(res.Rows) == 0 {
		return "", err
	}
	return "über " + crud.Str(res.Rows[0][0]) + " " + crud.Str(res.Rows[0][1]), nil
}

// contractFormState: Verträge der zur Rolle passenden Arten.
func (m *Module) contractFormState(ctx context.Context, req metamodel.FormStateRequest) (metamodel.FormState, error) {
	st := metamodel.FormState{Fields: map[string]metamodel.FieldState{}}
	cc, point, _ := strings.Cut(req.ID, "|")
	if cc == "" {
		return st, nil
	}
	role := trimUpper(req.Values["ct_role"])
	if role == "" {
		var err error
		if role, err = m.contractRole(ctx, cc, point); err != nil {
			return st, err
		}
	}
	typ, err := m.contractObjectType(ctx, cc)
	if err != nil {
		return st, err
	}
	opts, err := m.targetOptions(ctx, cc, typ, role)
	if err != nil {
		return st, err
	}
	st.Fields["ct_contract"] = metamodel.FieldState{Options: opts}
	if now, err := m.contractText(ctx, cc, point, crud.Today()); err != nil {
		return st, err
	} else if now != "" {
		st.Message = point + " bisher: " + now
	}
	return st, nil
}

// contractObjectType: Schlüssel des Vertrags im Katalog „Verknüpfbare Objekte“.
func (m *Module) contractObjectType(ctx context.Context, cc string) (string, error) {
	typ, err := m.one(ctx, "SELECT code FROM techobj__link_object WHERE company_code = ? AND service_object = ? AND is_active = ? ORDER BY sort_order", cc, contractService, true)
	if err == nil && typ == "" {
		err = crud.Invalid("Verträge sind nicht verknüpfbar – Einstellungen → Verknüpfbare Objekte (Object %s)", contractService)
	}
	return typ, err
}

func (m *Module) assignContract(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID   string `json:"id"`
		Data struct {
			Role     string `json:"ct_role"`
			Contract string `json:"ct_contract"`
			From     string `json:"ct_from"`
		} `json:"data"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, point, ok := strings.Cut(in.ID, "|")
	if !ok {
		return sdk.Response{}, crud.Invalid("Messpunkt: id <BuKr>|<Messpunkt>")
	}
	if err := requireWrite(ctx, "TechLink", "create", cc); err != nil {
		return sdk.Response{}, err
	}
	contract := strings.TrimSpace(in.Data.Contract)
	if contract == "" {
		return sdk.Response{}, crud.Invalid("Vertrag fehlt")
	}
	role := trimUpper(in.Data.Role)
	var err error
	if role == "" {
		if role, err = m.contractRole(ctx, cc, point); err != nil {
			return sdk.Response{}, err
		}
	}
	rr, err := m.db.Query(ctx, "SELECT name, is_exclusive FROM techobj__link_role WHERE company_code = ? AND code = ? AND is_active = ?", cc, role, true)
	if err != nil {
		return sdk.Response{}, err
	}
	if len(rr.Rows) == 0 {
		return sdk.Response{}, crud.Invalid("Rolle angeben (Einstellungen → Rollen der Verknüpfung)")
	}
	roleName, exclusive := crud.Str(rr.Rows[0][0]), crud.AsBool(rr.Rows[0][1])
	typ, err := m.contractObjectType(ctx, cc)
	if err != nil {
		return sdk.Response{}, err
	}
	k, err := m.target(ctx, cc, typ, contract)
	if err != nil {
		return sdk.Response{}, err
	}
	from, to := date(k["valid_from"]), date(k["valid_to"])
	if strings.TrimSpace(in.Data.From) != "" {
		if from, err = crud.ParseDate(in.Data.From); err != nil {
			return sdk.Response{}, err
		}
	}
	if from == "" {
		from = crud.Today()
	}
	if to == "" {
		to = crud.DateMax
	}
	if to < from {
		return sdk.Response{}, crud.Invalid("Vertrag %s endet schon am %s", contract, germanDate(to))
	}
	msg := fmt.Sprintf("%s: %s %s ab %s", point, roleName, strings.TrimSpace(contract+" "+m.targetLabel(ctx, cc, typ, contract)), germanDate(from))
	err = m.db.InTx(ctx, nil, func(ctx context.Context) error {
		cur, err := m.db.Query(ctx, `SELECT object_type, object_id, valid_from FROM techobj__link WHERE company_code = ? AND source_kind = ? AND source_id = ? AND role_code = ?
			AND valid_from <= ? AND valid_to >= ? ORDER BY valid_from`, cc, "MeterPoint", point, role, from, from)
		if err != nil {
			return err
		}
		for _, r := range cur.Rows {
			oldType, old, since := crud.Str(r[0]), crud.Str(r[1]), date(r[2])
			if oldType == typ && old == contract {
				return crud.Invalid("%s ist %s seit %s schon zugeordnet", contract, point, germanDate(since))
			}
			if !exclusive {
				continue
			}
			if since == from {
				return crud.Invalid("%s: ab %s gilt schon %s – ein späteres Datum angeben oder die Verknüpfung am Messpunkt berichtigen", point, germanDate(from), old)
			}
			if _, err := m.set.Entity("TechLink").Update(ctx, map[string]any{"id": strings.Join([]string{cc, "MeterPoint", point, role, oldType, old, since}, "|"),
				"data": map[string]any{"valid_to": dayBefore(from)}}); err != nil {
				return err
			}
			msg += fmt.Sprintf(", bisher %s bis %s", old, germanDate(dayBefore(from)))
		}
		_, err = m.create(ctx, "TechLink", map[string]any{"data": map[string]any{"company_code": cc, "source_kind": "MeterPoint", "source_id": point, "role_code": role,
			"object_type": typ, "object_id": contract, "valid_from": from, "valid_to": to}})
		return err
	})
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": msg}}, nil
}

// contractGap: was am Vertrag des Messpunkts fehlt (Übersicht der Fälligkeiten) – Tag und Text,
// leer = in Ordnung oder kein Vertrag nötig.
func (m *Module) contractGap(ctx context.Context, cc, point, day, until string) (string, string, error) {
	role, err := m.requiredRole(ctx, cc, point, day)
	if err != nil || role == "" {
		return "", "", err
	}
	res, err := m.db.Query(ctx, `SELECT object_type, object_id, valid_to FROM techobj__link WHERE company_code = ? AND source_kind = ? AND source_id = ? AND role_code = ?
		AND valid_to >= ? ORDER BY valid_to DESC LIMIT 1`, cc, "MeterPoint", point, role, day)
	if err != nil {
		return "", "", err
	}
	if len(res.Rows) == 0 {
		return day, "kein Vertrag zugeordnet – „Vertrag zuordnen …“ am Messpunkt", nil
	}
	typ, id, end := crud.Str(res.Rows[0][0]), crud.Str(res.Rows[0][1]), date(res.Rows[0][2])
	if o, err := m.target(ctx, cc, typ, id); err == nil {
		if e := date(o["valid_to"]); e != "" && e < end {
			end = e
		}
	}
	if end > until {
		return "", "", nil
	}
	text := "Vertrag " + strings.TrimSpace(id+" "+m.targetLabel(ctx, cc, typ, id))
	if end < day {
		return end, text + " ist am " + germanDate(end) + " beendet – neuen Vertrag zuordnen", nil
	}
	return end, text + " endet am " + germanDate(end), nil
}

// referenceOf: Kunden- bzw. Vertragsnummer – das erste gefüllte der Nummernfelder.
func referenceOf(rec map[string]any, fields string) string {
	for _, f := range strings.Split(fields, ",") {
		if f = strings.TrimSpace(f); f != "" {
			if v := strings.TrimSpace(crud.Str(rec[f])); v != "" {
				return v
			}
		}
	}
	return ""
}

// fitsRole: Verträge nur der Arten, die die Rolle nennt; alles andere passt immer.
func fitsRole(item map[string]any, types []string) bool {
	t := crud.Str(item["contract_type"])
	return len(types) == 0 || t == "" || slices.Contains(types, t)
}
