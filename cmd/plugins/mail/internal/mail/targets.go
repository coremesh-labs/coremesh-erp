package mail

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Zuordnungsziele (seit 0.3.0, Konzept 8, Katalog MailTarget): weitere Bezüge der Mail im
// DMS neben Vorgang und Vertrag – Object, Schlüsselfeld und Bezeichnung, z. B. Mietobjekt,
// Gebäude, Anlage, Zähler (vuv) bzw. Objekt (privat). Beim Zuordnen wählt der Anwender
// ein Ziel; die Maske bietet dann die Auswahl aus dessen Object an (FormState.Extra).
// Bezug im DMS: Object|Buchungskreis|Schlüssel (ohne Buchungskreis: Object|Schlüssel).

const targetObject = "MailTarget"

var fieldNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// targetExamples: Vorschläge für „Beispiele anlegen“ – nur Objects, die es gibt.
var targetExamples = []struct{ code, name, object, key string }{
	{"MIETOBJEKT", "Mietobjekt", "RentObject", "object_id"},
	{"GEBAEUDE", "Gebäude", "Building", "building_id"},
	{"WIRTSCHAFTSEINHEIT", "Wirtschaftseinheit", "BusinessEntity", "entity_id"},
	{"ANLAGE", "Anlage", "TechObject", "equipment_id"},
	{"ZAEHLER", "Zähler (Messpunkt)", "MeterPoint", "point_id"},
	{"OBJEKT", "Objekt (Wohnung, Auto, Person …)", "Asset", "asset_id"},
}

func (m *Module) target() *crud.Entity {
	return &crud.Entity{
		Object: targetObject, Customizing: true, Title: "Zuordnungsziele", Icon: "icon-target", Table: "mail__target", Section: "Einstellungen",
		Keys: []string{"code"}, Order: "sort_order, code", StatusField: "is_active", TitleField: "name", Search: []string{"code", "name", "object"},
		Fields: []crud.Field{
			{Key: "code", Label: "Schlüssel", Help: "z. B. MIETOBJEKT", Short: "Schlüssel", Type: tText, Required: true, Listable: true, Immutable: true},
			{Key: "name", Label: "Bezeichnung", Type: tText, Required: true, Listable: true},
			{Key: "object", Label: "Object", Help: "z. B. RentObject, Asset", Short: "Object", Type: tText, Required: true, Listable: true},
			{Key: "key_field", Label: "Schlüsselfeld des Objects", Help: "z. B. object_id", Short: "Schlüsselfeld", Type: tText, Required: true, Listable: true},
			{Key: "label_field", Label: "Feld mit der Bezeichnung", Help: "Leer = designation", Short: "Bezeichnung aus", Type: tText},
			{Key: "per_company", Label: "Je Buchungskreis", Help: "Bezug als Object|Buchungskreis|Schlüssel", Short: "Je BuKr", Type: tBool},
			{Key: "available", Label: "Modul vorhanden", Short: "Vorhanden", Type: tBool, ReadOnly: true, Virtual: true, Listable: true},
			{Key: "sort_order", Label: "Reihenfolge", Type: tNum},
			{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true},
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "examples", Label: "Beispiele anlegen", Icon: "icon-plus"}, Handle: m.targetExamplesAction},
		},
		Decorate: func(ctx context.Context, rec crud.Record) error {
			rec["available"] = m.available(ctx, crud.Str(rec["object"]))
			return nil
		},
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			rec["code"] = trimUpper(rec["code"])
			if old == nil && !codeRe.MatchString(crud.Str(rec["code"])) {
				return crud.Invalid("Schlüssel %q: Großbuchstaben, Ziffern und _ (höchstens 24 Zeichen)", crud.Str(rec["code"]))
			}
			rec["object"] = strings.TrimSpace(crud.Str(rec["object"]))
			if !objectNameRe.MatchString(crud.Str(rec["object"])) {
				return crud.Invalid("Object %q: Name eines Objects, z. B. RentObject", crud.Str(rec["object"]))
			}
			for _, k := range []string{"key_field", "label_field"} {
				v := strings.ToLower(strings.TrimSpace(crud.Str(rec[k])))
				if v != "" && !fieldNameRe.MatchString(v) {
					return crud.Invalid("%s %q: Feldname, z. B. object_id", k, v)
				}
				rec[k] = nilIfEmpty(v)
			}
			rec["changed_at"], rec["changed_by"] = m.stamp(), nilIfEmpty(userOf(ctx))
			return nil
		},
	}
}

func (m *Module) targetExamplesAction(ctx context.Context, _ sdk.Request) (sdk.Response, error) {
	if ok, err := sdk.CheckAccess(ctx, targetObject, "create", ""); err != nil || !ok {
		return sdk.Response{}, fmt.Errorf("%w: keine Berechtigung für %s.create", sdk.ErrPermissionDenied, targetObject)
	}
	var made, skipped []string
	for i, e := range targetExamples {
		if r, err := m.one(ctx, "SELECT code FROM mail__target WHERE code = ?", e.code); err != nil {
			return sdk.Response{}, err
		} else if r != nil {
			continue
		}
		if !m.available(ctx, e.object) {
			skipped = append(skipped, e.name)
			continue
		}
		if err := m.insertRow(ctx, "mail__target", map[string]any{"code": e.code, "name": e.name, "object": e.object, "key_field": e.key,
			"label_field": "designation", "per_company": true, "sort_order": (i + 1) * 10, "is_active": true, "changed_at": m.stamp(),
			"changed_by": nilIfEmpty(userOf(ctx))}); err != nil {
			return sdk.Response{}, err
		}
		made = append(made, e.name)
	}
	msg := fmt.Sprintf("%d Zuordnungsziele angelegt", len(made))
	if len(made) > 0 {
		msg += ": " + strings.Join(made, ", ")
	}
	if len(skipped) > 0 {
		msg += "; ohne Modul übersprungen: " + strings.Join(skipped, ", ")
	}
	return sdk.Response{Payload: map[string]any{"message": msg}}, nil
}

type mailTarget struct {
	Code, Name, Object, KeyField, LabelField string
	PerCompany                               bool
}

func (m *Module) targets(ctx context.Context) ([]mailTarget, error) {
	res, err := m.db.Query(ctx, "SELECT code, name, object, key_field, COALESCE(label_field, ''), per_company FROM mail__target WHERE is_active = ? ORDER BY sort_order, code", true)
	if err != nil {
		return nil, err
	}
	var out []mailTarget
	for _, r := range res.Rows {
		out = append(out, mailTarget{crud.Str(r[0]), crud.Str(r[1]), crud.Str(r[2]), crud.Str(r[3]), firstNonEmpty(crud.Str(r[4]), "designation"), toBool(r[5])})
	}
	return out, nil
}

func (m *Module) targetByCode(ctx context.Context, code string) (*mailTarget, error) {
	ts, err := m.targets(ctx)
	if err != nil {
		return nil, err
	}
	for i := range ts {
		if ts[i].Code == code {
			return &ts[i], nil
		}
	}
	return nil, crud.Invalid("Zuordnungsziel %s gibt es nicht (Einstellungen → Zuordnungsziele)", code)
}

// targetState: Auswahl der Ziele (nur vorhandene Module) und – wenn eines gewählt ist –
// das Feld für den Datensatz (FormState.Extra).
func (m *Module) targetState(ctx context.Context, st *metamodel.FormState, values map[string]string) {
	ts, _ := m.targets(ctx)
	var opts []metamodel.Option
	var chosen *mailTarget
	for i, t := range ts {
		if !m.available(ctx, t.Object) {
			continue
		}
		opts = append(opts, metamodel.Option{Value: t.Code, Label: t.Name})
		if values["sel_target"] == t.Code {
			chosen = &ts[i]
		}
	}
	if len(opts) == 0 {
		st.Fields["sel_target"] = metamodel.FieldState{Visible: ptr(false)}
		return
	}
	st.Fields["sel_target"] = metamodel.FieldState{Options: opts}
	if chosen == nil {
		return
	}
	lk := &metamodel.Lookup{Object: chosen.Object, ValueField: chosen.KeyField, LabelFields: []string{chosen.LabelField}}
	if chosen.PerCompany {
		lk.Filters = ccFilter
	}
	st.Extra = append(st.Extra, metamodel.FieldDefinition{Key: "sel_target_key", Label: chosen.Name, Type: metamodel.TypeText, Editable: true,
		Required: true, Lookup: lk})
}

// targetRef: Bezug aus der Auswahl (nil ohne Ziel).
func (m *Module) targetRef(ctx context.Context, cc string, d map[string]any) (*ref, error) {
	code := trimUpper(d["sel_target"])
	if code == "" {
		return nil, nil
	}
	t, err := m.targetByCode(ctx, code)
	if err != nil {
		return nil, err
	}
	key := strings.TrimSpace(crud.Str(d["sel_target_key"]))
	if key == "" {
		return nil, crud.Invalid("%s auswählen", t.Name)
	}
	if t.PerCompany {
		key = strings.TrimPrefix(key, cc+"|")
		return &ref{t.Object, cc + "|" + key, t.Object + " " + key}, nil
	}
	return &ref{t.Object, key, t.Object + " " + key}, nil
}
