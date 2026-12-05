package inspection

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Zählerstände des Protokolls; seit 0.4.0 auch abweichende Zählernummern und Zähler, die im
// Bestand fehlen. Beim Abschluss übernimmt sie das Modul techobj (TechObjectSetup.takeMeter).

const (
	meterNew       = "NEW"
	meterReplaced  = "REPLACED"
	meterCorrected = "CORRECTED"
)

func (m *Module) meter() *crud.Entity {
	e := m.lineEntity("InspectionMeter", "Zählerstände", "meter", []string{"point_id", "register_code"}, "company_code, protocol_id, sort_order, point_id, register_code", []crud.Field{
		{Key: "point_id", Label: "Messpunkt", Help: "Leer = Zähler, der im Bestand noch fehlt. Er wird beim Abschluss des Protokolls angelegt", Type: tText, Listable: true, Immutable: true},
		{Key: "register_code", Label: "Zählwerk", Help: "Leer = das erste der Zählerart", Type: tText, Immutable: true},
		{Key: "type_id", Label: "Zählerart", Help: "Gerätetyp, nur für einen fehlenden Zähler", Type: tText,
			Lookup: &metamodel.Lookup{Object: "TechObjectType", ValueField: "type_id", LabelFields: []string{"designation"}, Filters: ccFilter}},
		{Key: "designation", Label: "Zähler", Help: "Leer = aus Zählerart und Lage", Type: tText, Listable: true},
		{Key: "equipment_id", Label: "Gerät (technisches Objekt)", Short: "Gerät", Type: tText},
		{Key: "meter_number", Label: "Zählernummer", Short: "Zähler-Nr.", Type: tText, Listable: true},
		{Key: "number_kind", Label: "Nummer stimmt nicht", Help: "Was vor Ort festgestellt wurde. Beim Abschluss wird der Zähler getauscht, seine Nummer berichtigt oder der fehlende Zähler angelegt", Short: "Abweichung", Type: tSel,
			Options: []metamodel.Option{{Value: meterReplaced, Label: "Zähler wurde getauscht"}, {Value: meterCorrected, Label: "Nummer war falsch eingetragen"}, {Value: meterNew, Label: "Zähler fehlt im Bestand"}}},
		{Key: "new_number", Label: "Neue Zählernummer", Help: "Nummer, wie sie auf dem Zähler steht", Short: "Neue Nr.", Type: tText, Listable: true},
		{Key: "swapped_on", Label: "Getauscht am", Help: "Leer = am Tag des Protokolls; der Stand ist dann der Anfangsstand. Mit Datum beginnt der neue Zähler an diesem Tag bei 0", Type: tDate},
		{Key: "location", Label: "Lage", Type: tText},
		{Key: "unit", Label: "Einheit", Type: tText},
		{Key: "last_value", Label: "Letzter bekannter Stand", Short: "Letzter Stand", Type: tNum, Listable: true, ReadOnly: true},
		{Key: "last_read_on", Label: "Letzte Ablesung am", Short: "Letzte am", Type: tDate, ReadOnly: true},
		{Key: "value", Label: "Stand bei der Übergabe", Short: "Stand", Type: tNum, Listable: true},
		{Key: "note", Label: "Bemerkung", Help: "Ohne Stand: warum nicht abgelesen, z. B. „nicht zugänglich“. Dann lässt sich das Protokoll trotzdem abschließen", Short: "Bemerkung", Type: tText},
		{Key: "photos", Label: "Fotos (Nummern)", Help: "Nummern der Fotos aus der App, durch Komma. Sie stehen so im Protokoll; die Bilder liegen unter „Fotos und Dokumente“", Short: "Fotos", Type: tText},
		{Key: "reading_written", Label: "Als Ablesung gebucht", Short: "Gebucht", Type: tBool, ReadOnly: true, Listable: true},
		{Key: "number_written", Label: "Nummer übernommen", Type: tBool, ReadOnly: true},
		{Key: "sort_order", Label: "Reihenfolge", Type: tNum},
	}, func(ctx context.Context, rec, old crud.Record) error {
		if old != nil && crud.AsBool(old["reading_written"]) && toFloat(rec["value"]) != toFloat(old["value"]) {
			return crud.Invalid("Stand ist schon als Ablesung gebucht – Korrektur in den technischen Objekten")
		}
		if v := crud.Str(rec["value"]); v != "" && toFloat(v) < 0 {
			return crud.Invalid("Stand darf nicht negativ sein")
		}
		kind := trimUpper(rec["number_kind"])
		number, swapped := strings.TrimSpace(crud.Str(rec["new_number"])), date(rec["swapped_on"])
		if old != nil && crud.AsBool(old["number_written"]) && (kind != crud.Str(old["number_kind"]) || number != crud.Str(old["new_number"])) {
			return crud.Invalid("Die neue Nummer ist schon übernommen – Korrektur in den technischen Objekten")
		}
		if old != nil && (kind == meterNew) != (crud.Str(old["number_kind"]) == meterNew) {
			return crud.Invalid("%s: „Zähler fehlt im Bestand“ gilt nur für ergänzte Zähler", crud.Str(rec["designation"]))
		}
		switch kind {
		case "":
			number, swapped = "", ""
		case meterReplaced:
		case meterCorrected, meterNew:
			swapped = ""
		default:
			return crud.Invalid("Nummer stimmt nicht: %q gibt es nicht", kind)
		}
		rec["number_kind"], rec["new_number"], rec["swapped_on"] = nilIfEmpty(kind), nilIfEmpty(number), nilIfEmpty(swapped)
		return nil
	})
	e.Prepare = m.prepareMeter
	return e
}

type meterType struct {
	ID         string `json:"type_id"`
	Name       string `json:"designation"`
	MediumName string `json:"medium_name"`
	Registers  []struct {
		Code string `json:"register_code"`
		Name string `json:"designation"`
		Unit string `json:"unit"`
	} `json:"registers"`
}

func (m *Module) meterTypes(ctx context.Context, cc string) ([]meterType, error) {
	resp, err := m.services.Call(ctx, "TechObjectSetup", "meterTypes", map[string]any{"company_code": cc})
	if err != nil {
		return nil, err
	}
	var res struct {
		Items []meterType `json:"items"`
	}
	err = sdk.Decode(resp.Payload, &res)
	return res.Items, err
}

// prepareMeter: ergänzter Zähler – Platzhalter für den Messpunkt, Vorschläge aus der Zählerart.
func (m *Module) prepareMeter(ctx context.Context, rec crud.Record) error {
	cc, id := crud.Str(rec["company_code"]), crud.Str(rec["protocol_id"])
	if strings.TrimSpace(crud.Str(rec["point_id"])) == "" {
		for n := 1; ; n++ {
			point := fmt.Sprintf("NEU%d", n)
			used, err := m.one(ctx, "SELECT 1 FROM inspection__meter WHERE company_code = ? AND protocol_id = ? AND point_id = ?", cc, id, point)
			if err != nil {
				return err
			}
			if used == "" {
				rec["point_id"], rec["number_kind"] = point, meterNew
				break
			}
		}
		if crud.Str(rec["new_number"]) == "" {
			rec["new_number"], rec["meter_number"] = rec["meter_number"], nil
		}
	}
	if trimUpper(rec["number_kind"]) != meterNew {
		if crud.Str(rec["register_code"]) == "" || crud.Str(rec["designation"]) == "" {
			return crud.Invalid("Zählwerk und Bezeichnung des Zählers angeben")
		}
		return nil
	}
	if strings.Contains(crud.Str(rec["point_id"]), "|") {
		return crud.Invalid("Messpunkt ohne „|“")
	}
	types, err := m.meterTypes(ctx, cc)
	if err != nil {
		return crud.Invalid("Zählerarten: %v", err)
	}
	typ := strings.TrimSpace(crud.Str(rec["type_id"]))
	for _, t := range types {
		if t.ID != typ || len(t.Registers) == 0 {
			continue
		}
		reg := t.Registers[0]
		for _, r := range t.Registers {
			if r.Code == crud.Str(rec["register_code"]) {
				reg = r
			}
		}
		for k, v := range map[string]string{"register_code": reg.Code, "unit": reg.Unit, "designation": strings.TrimSpace(t.MediumName + " " + crud.Str(rec["location"]))} {
			if strings.TrimSpace(crud.Str(rec[k])) == "" {
				rec[k] = v
			}
		}
		return nil
	}
	return crud.Invalid("Zählerart fehlt oder ist nicht in Betrieb (%s) – Technische Objekte → Gerätetypen", typ)
}

// needsValue: Beim Tausch am Tag des Protokolls ist der Stand der Anfangsstand und damit Pflicht.
func needsValue(kind, swapped string) bool { return kind == meterReplaced && swapped == "" }

// numberText: Zählernummer für den Druck mit dem, was vor Ort festgestellt wurde.
func numberText(old, kind, number, swapped string) string {
	var what string
	switch kind {
	case meterNew:
		return number + " (neu erfasst)"
	case meterReplaced:
		what = "getauscht"
		if d := date(swapped); len(d) == 10 {
			what += " am " + d[8:] + "." + d[5:7] + "." + d[:4]
		}
	case meterCorrected:
		what = "berichtigt"
	default:
		return old
	}
	if old != "" {
		what += ", bisher " + old
	}
	return number + " (" + what + ")"
}

// takeMeters: neue Nummern und ergänzte Zähler in die technischen Objekte übernehmen; eine Nummer
// gilt für alle Zählwerke des Messpunkts. Danach zeigen die Zeilen auf Messpunkt und Gerät.
func (m *Module) takeMeters(ctx context.Context, p *protocolRec, t *protocolType) ([]string, error) {
	res, err := m.db.Query(ctx, `SELECT point_id, register_code, number_kind, new_number, COALESCE(swapped_on, ''), COALESCE(type_id, ''), designation, COALESCE(location, ''), COALESCE(meter_number, ''), value
		FROM inspection__meter WHERE company_code = ? AND protocol_id = ? AND COALESCE(number_kind, '') <> '' AND number_written = ? ORDER BY sort_order, point_id, register_code`, p.cc, p.id, false)
	if err != nil {
		return nil, err
	}
	var points []string
	calls := map[string]map[string]any{}
	values := map[string][]string{}
	for _, r := range res.Rows {
		point := crud.Str(r[0])
		if calls[point] == nil {
			points = append(points, point)
			calls[point] = map[string]any{"company_code": p.cc, "object": "RentObject", "id": p.object, "date": p.day, "kind": crud.Str(r[2]), "point_id": point,
				"number": crud.Str(r[3]), "swapped_on": date(r[4]), "type_id": crud.Str(r[5]), "designation": crud.Str(r[6]) + " " + p.object, "position": crud.Str(r[7]),
				"old_number": crud.Str(r[8]), "reading_type": t.readingType, "reader": t.name, "source": "Protokoll " + p.id}
		}
		if r[9] != nil {
			values[point] = append(values[point], crud.Str(r[1])+"="+strconv.FormatFloat(toFloat(r[9]), 'f', -1, 64))
		}
	}
	var done []string
	for _, point := range points {
		in := calls[point]
		if in["kind"] == meterNew {
			in["point_id"] = ""
		}
		in["values"] = strings.Join(values[point], "; ")
		resp, err := m.services.Call(ctx, "TechObjectSetup", "takeMeter", in)
		if err != nil {
			return done, crud.Invalid("Zähler %s: %s", crud.Str(in["number"]), strings.TrimPrefix(err.Error(), sdk.ErrInvalidArgument.Error()+": "))
		}
		var out struct {
			Point     string `json:"point_id"`
			Equipment string `json:"equipment_id"`
			Recorded  bool   `json:"recorded"`
			Message   string `json:"message"`
		}
		if err := sdk.Decode(resp.Payload, &out); err != nil {
			return done, err
		}
		if _, err := m.db.Exec(ctx, "UPDATE inspection__meter SET point_id = ?, equipment_id = ?, number_written = ?, reading_written = ? WHERE company_code = ? AND protocol_id = ? AND point_id = ?",
			out.Point, out.Equipment, true, out.Recorded, p.cc, p.id, point); err != nil {
			return done, err
		}
		done = append(done, out.Message)
	}
	return done, nil
}

// takeAppMeter: in der App ergänzter Zähler – anlegen oder ändern.
func (m *Module) takeAppMeter(ctx context.Context, p *protocolRec, point, register string, head, data map[string]any) error {
	exists, err := m.one(ctx, "SELECT 1 FROM inspection__meter WHERE company_code = ? AND protocol_id = ? AND point_id = ? AND register_code = ?", p.cc, p.id, point, register)
	if err != nil {
		return err
	}
	if exists != "" {
		_, err := m.set.Entity("InspectionMeter").Update(ctx, map[string]any{"id": strings.Join([]string{p.cc, p.id, point, register}, "|"), "data": data})
		return err
	}
	last, err := m.one(ctx, "SELECT COALESCE(MAX(sort_order), 0) FROM inspection__meter WHERE company_code = ? AND protocol_id = ?", p.cc, p.id)
	if err != nil {
		return err
	}
	for k, v := range head {
		data[k] = v
	}
	data["company_code"], data["protocol_id"], data["point_id"], data["register_code"], data["sort_order"] = p.cc, p.id, point, register, toInt(last)+10
	_, err = m.set.Entity("InspectionMeter").Create(ctx, map[string]any{"data": data})
	return err
}

// appMeterTypes: Zählerarten zur Auswahl in der App; ohne das Modul techobj keine.
func (m *Module) appMeterTypes(ctx context.Context, cc string) []any {
	out := []any{}
	types, err := m.meterTypes(ctx, cc)
	if err != nil {
		m.log.WarnContext(ctx, "Zählerarten für die App", "err", err.Error())
	}
	for _, t := range types {
		var regs []any
		for _, r := range t.Registers {
			regs = append(regs, map[string]any{"code": r.Code, "name": r.Name, "einheit": r.Unit})
		}
		out = append(out, map[string]any{"code": t.ID, "name": t.Name, "sparte": t.MediumName, "zaehlwerke": regs})
	}
	return out
}
