package techobj

import (
	"context"
	"fmt"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Dienste für andere Module, die vor Ort Zähler erfassen (seit 0.12.0, z. B. die Wohnungsübergabe):
// Zählerarten zur Auswahl und ein Zähler, dessen Nummer nicht stimmt oder der noch fehlt.

// Was mit der neuen Nummer geschehen soll (takeMeter).
const (
	meterNew       = "NEW"       // Zähler fehlt im Bestand
	meterReplaced  = "REPLACED"  // anderer Zähler eingebaut
	meterCorrected = "CORRECTED" // gleicher Zähler, Nummer war falsch eingetragen
)

// meterTypes: TechObjectSetup.meterTypes {company_code} – Gerätetypen von Zählern im
// Standardstatus („in Betrieb“) mit ihren Zählwerken.
func (m *Module) meterTypes(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		CompanyCode string `json:"company_code"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc := strings.TrimSpace(in.CompanyCode)
	if ok, err := sdk.CheckAccess(ctx, "TechObject", "read", cc); err != nil {
		return sdk.Response{}, err
	} else if !ok {
		return sdk.Response{}, fmt.Errorf("%w: keine Berechtigung im Buchungskreis %s", sdk.ErrPermissionDenied, cc)
	}
	res, err := m.db.Query(ctx, `SELECT t.type_id, t.designation, t.medium, COALESCE(md.name, t.medium), md.register_code, COALESCE(NULLIF(u.symbol, ''), u.name, md.unit)
		FROM techobj__equipment_type t JOIN techobj__object_class c ON c.company_code = t.company_code AND c.code = t.object_class AND c.is_meter = ?
		JOIN techobj__medium md ON md.company_code = t.company_code AND md.code = t.medium
		LEFT JOIN techobj__unit u ON u.company_code = md.company_code AND u.code = md.unit
		LEFT JOIN techobj__status s ON s.company_code = t.company_code AND s.code = t.status
		WHERE t.company_code = ? AND COALESCE(s.is_default, ?) = ? ORDER BY md.sort_order, t.type_id`, true, cc, true, true)
	if err != nil {
		return sdk.Response{}, err
	}
	items := []any{}
	for _, r := range res.Rows {
		regs, err := m.db.Query(ctx, `SELECT g.register_code, g.designation, COALESCE(NULLIF(u.symbol, ''), u.name, g.unit) FROM techobj__type_register g
			LEFT JOIN techobj__unit u ON u.company_code = g.company_code AND u.code = g.unit
			WHERE g.company_code = ? AND g.type_id = ? ORDER BY g.register_code`, cc, r[0])
		if err != nil {
			return sdk.Response{}, err
		}
		var rs []any
		for _, g := range regs.Rows {
			rs = append(rs, map[string]any{"register_code": g[0], "designation": g[1], "unit": g[2]})
		}
		if len(rs) == 0 {
			if crud.Str(r[4]) == "" {
				continue // ohne Zählwerk lässt sich nichts ablesen
			}
			rs = append(rs, map[string]any{"register_code": r[4], "designation": r[3], "unit": r[5]})
		}
		items = append(items, map[string]any{"type_id": r[0], "designation": r[1], "medium": r[2], "medium_name": r[3], "registers": rs})
	}
	return sdk.Response{Payload: map[string]any{"items": items}}, nil
}

type takeMeterInput struct {
	CompanyCode string `json:"company_code"`
	Object      string `json:"object"` // Object des anderen Moduls, z. B. RentObject
	ID          string `json:"id"`
	Date        string `json:"date"` // Tag der Erfassung
	Kind        string `json:"kind"` // NEW, REPLACED, CORRECTED
	PointID     string `json:"point_id"`
	OldNumber   string `json:"old_number"`
	Number      string `json:"number"`
	// NEW
	TypeID      string `json:"type_id"`
	Designation string `json:"designation"`
	Position    string `json:"position"`
	// REPLACED: Tag des Tauschs; leer = Tag der Erfassung, dann sind values die Anfangsstände
	SwappedOn   string `json:"swapped_on"`
	Values      string `json:"values"` // wie bei MeterPoint.replace
	ReadingType string `json:"reading_type"`
	Reader      string `json:"reader"`
	Source      string `json:"source"`
}

// takeMeter: TechObjectSetup.takeMeter – Ergebnis {point_id, equipment_id, recorded, message};
// recorded = die Stände sind mit dem Einbau schon als Ablesung gespeichert.
func (m *Module) takeMeter(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in takeMeterInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, number, point := strings.TrimSpace(in.CompanyCode), strings.TrimSpace(in.Number), strings.TrimSpace(in.PointID)
	if err := requireWrite(ctx, "MeterPoint", "update", cc); err != nil {
		return sdk.Response{}, err
	}
	if number == "" {
		return sdk.Response{}, crud.Invalid("Zählernummer fehlt")
	}
	day, err := crud.ParseDate(in.Date)
	if err != nil || day == "" {
		return sdk.Response{}, crud.Invalid("Datum fehlt")
	}
	out := map[string]any{"point_id": point, "recorded": false}
	err = m.db.InTx(ctx, nil, func(ctx context.Context) error {
		var eq, msg string
		var err error
		switch trimUpper(in.Kind) {
		case meterNew:
			point, eq, msg, err = m.newMeter(ctx, cc, day, number, &in)
			out["point_id"] = point
		case meterCorrected:
			eq, msg, err = m.correctNumber(ctx, cc, point, day, number, &in)
		case meterReplaced:
			swap := meterSwap{cc: cc, point: point, day: day, number: number, oldUnknown: true, newValues: in.Values, readingType: in.ReadingType,
				reading: map[string]any{"reader": in.Reader, "source": in.Source}}
			if strings.TrimSpace(in.SwappedOn) != "" {
				on, err := crud.ParseDate(in.SwappedOn)
				if err != nil {
					return err
				}
				if on > day {
					return crud.Invalid("Tauschdatum %s liegt nach dem %s", germanDate(on), germanDate(day))
				}
				if on < day { // Anfangsstand 0 am Tauschtag, die Ablesung folgt gesondert
					swap.day, swap.newValues, swap.readingType = on, "", ""
				}
			}
			if swap.day == day && strings.TrimSpace(in.Values) == "" {
				return crud.Invalid("Stand des neuen Zählers %s fehlt", number)
			}
			out["recorded"] = swap.day == day
			eq, msg, err = m.replaceMeter(ctx, swap)
		default:
			return crud.Invalid("Zähler %s: getauscht oder Nummer berichtigt?", number)
		}
		out["equipment_id"], out["message"] = eq, msg
		return err
	})
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: out}, nil
}

// correctNumber: falsch eingetragene Nummer am eingebauten Gerät ersetzen; Art bleibt.
func (m *Module) correctNumber(ctx context.Context, cc, point, day, number string, in *takeMeterInput) (string, string, error) {
	eq, err := m.installedID(ctx, cc, point, day)
	if err != nil {
		return "", "", err
	}
	if eq == "" {
		return "", "", crud.Invalid("In %s ist am %s kein Gerät eingebaut", point, germanDate(day))
	}
	if same, err := m.hasNumber(ctx, cc, eq, number); err != nil || same {
		return eq, eq + " hat die Nummer " + number + " schon", err
	}
	if other, err := m.byNumber(ctx, cc, number); err != nil {
		return "", "", err
	} else if other != "" {
		return "", "", crud.Invalid("Nummer %s gehört schon zu %s – dann ist der Zähler getauscht", number, other)
	}
	res, err := m.db.Query(ctx, `SELECT n.number_type, n.number FROM techobj__equipment_number n
		LEFT JOIN techobj__number_type t ON t.company_code = n.company_code AND t.code = n.number_type
		WHERE n.company_code = ? AND n.equipment_id = ? ORDER BY t.sort_order, n.number_type, n.number`, cc, eq)
	if err != nil {
		return "", "", err
	}
	typ, old := "", ""
	for _, r := range res.Rows {
		if len(res.Rows) == 1 || sameNumber(crud.Str(r[1]), in.OldNumber) {
			typ, old = crud.Str(r[0]), crud.Str(r[1])
			break
		}
	}
	if typ == "" {
		if typ, err = m.numberTypeFor(ctx, cc, ""); err != nil {
			return "", "", err
		}
	}
	msg := fmt.Sprintf("%s: Nummer %s eingetragen", eq, number)
	var note any
	if old != "" {
		if _, err := m.db.Exec(ctx, "DELETE FROM techobj__equipment_number WHERE company_code = ? AND equipment_id = ? AND number_type = ? AND number = ?", cc, eq, typ, old); err != nil {
			return "", "", err
		}
		note = strings.TrimSuffix(fmt.Sprintf("berichtigt am %s, vorher %s, %s", germanDate(day), old, in.Source), ", ")
		msg = fmt.Sprintf("%s: Nummer %s statt %s", eq, number, old)
	}
	_, err = m.create(ctx, "TechObjectNumber", map[string]any{"data": map[string]any{"company_code": cc, "equipment_id": eq, "number_type": typ, "number": number, "note": note}})
	return eq, msg, err
}

// newMeter: Messpunkt „misst für“ das Objekt, Gerät mit Nummer und Einbau ab dem Tag. Die Lage ist
// die der übrigen Messpunkte des Objekts. Ein vorhandenes, nicht eingebautes Gerät wird genommen.
func (m *Module) newMeter(ctx context.Context, cc, day, number string, in *takeMeterInput) (string, string, string, error) {
	typ := strings.TrimSpace(in.TypeID)
	res, err := m.db.Query(ctx, `SELECT t.object_class, t.medium, t.designation FROM techobj__equipment_type t WHERE t.company_code = ? AND t.type_id = ?`, cc, typ)
	if err != nil {
		return "", "", "", err
	}
	if len(res.Rows) == 0 || crud.Str(res.Rows[0][1]) == "" {
		return "", "", "", crud.Invalid("Zähler %s: Zählerart (Gerätetyp) fehlt oder hat keine Sparte", number)
	}
	class, medium := crud.Str(res.Rows[0][0]), crud.Str(res.Rows[0][1])
	name := strings.TrimSpace(in.Designation)
	if name == "" {
		name = crud.Str(res.Rows[0][2])
	}
	linkType, err := m.one(ctx, "SELECT code FROM techobj__link_object WHERE company_code = ? AND service_object = ? AND is_active = ? ORDER BY sort_order, code", cc, strings.TrimSpace(in.Object), true)
	if err != nil {
		return "", "", "", err
	}
	if linkType == "" {
		return "", "", "", crud.Invalid("%s ist nicht verknüpfbar – Einstellungen → Verknüpfbare Objekte", in.Object)
	}
	eq, err := m.byNumber(ctx, cc, number)
	if err != nil {
		return "", "", "", err
	}
	if eq != "" {
		at, err := m.one(ctx, "SELECT point_id FROM techobj__installation WHERE company_code = ? AND equipment_id = ? AND valid_to >= ? ORDER BY valid_from", cc, eq, day)
		if err != nil {
			return "", "", "", err
		}
		if at != "" {
			return "", "", "", crud.Invalid("Zähler %s (%s) ist schon in %s eingebaut", number, eq, at)
		}
	}
	location, err := m.one(ctx, `SELECT pl.location_id FROM techobj__link l JOIN techobj__point_location pl ON pl.company_code = l.company_code AND pl.point_id = l.source_id
		AND pl.valid_from <= ? AND pl.valid_to >= ? WHERE l.company_code = ? AND l.source_kind = ? AND l.object_type = ? AND l.object_id = ?
		GROUP BY pl.location_id ORDER BY COUNT(*) DESC, pl.location_id LIMIT 1`, day, day, cc, "MeterPoint", linkType, strings.TrimSpace(in.ID))
	if err != nil {
		return "", "", "", err
	}
	mk := func(object, key string, data map[string]any) (string, error) {
		data["company_code"] = cc
		resp, err := m.create(ctx, object, map[string]any{"data": data})
		if err != nil {
			return "", err
		}
		var rec map[string]any
		err = sdk.Decode(resp.Payload, &rec)
		return crud.Str(rec[key]), err
	}
	note := strings.TrimSpace("Vor Ort erfasst, Einbaudatum unbekannt. " + in.Source)
	point, err := mk("MeterPoint", "point_id", map[string]any{"designation": name, "medium": medium, "object_class": class, "valid_from": day, "valid_to": crud.DateMax,
		"measures_type": linkType, "measures_id": strings.TrimSpace(in.ID), "note": note})
	if err != nil {
		return "", "", "", err
	}
	if location != "" {
		if _, err := mk("MeterPointLocation", "point_id", map[string]any{"point_id": point, "location_id": location, "position": nilIfEmpty(strings.TrimSpace(in.Position)),
			"valid_from": day, "valid_to": crud.DateMax}); err != nil {
			return "", "", "", err
		}
	}
	if eq == "" {
		if eq, err = mk("TechObject", "equipment_id", map[string]any{"type_id": typ, "designation": name, "valid_from": day, "valid_to": crud.DateMax}); err != nil {
			return "", "", "", err
		}
		numberType, err := m.numberTypeFor(ctx, cc, typ)
		if err != nil {
			return "", "", "", err
		}
		if _, err := mk("TechObjectNumber", "number", map[string]any{"equipment_id": eq, "number_type": numberType, "number": number}); err != nil {
			return "", "", "", err
		}
	}
	if _, err := mk("MeterInstallation", "equipment_id", map[string]any{"point_id": point, "equipment_id": eq, "valid_from": day, "valid_to": crud.DateMax, "note": note}); err != nil {
		return "", "", "", err
	}
	return point, eq, fmt.Sprintf("Messpunkt %s %s mit Zähler %s (%s) angelegt", point, name, number, eq), nil
}

// byNumber: Zähler mit dieser Nummer (Schreibweise egal); leer = keiner.
func (m *Module) byNumber(ctx context.Context, cc, number string) (string, error) {
	res, err := m.db.Query(ctx, `SELECT n.equipment_id, n.number FROM techobj__equipment_number n
		JOIN techobj__equipment e ON e.company_code = n.company_code AND e.equipment_id = n.equipment_id
		JOIN techobj__object_class c ON c.company_code = e.company_code AND c.code = e.object_class AND c.is_meter = ?
		WHERE n.company_code = ? ORDER BY n.equipment_id`, true, cc)
	if err != nil {
		return "", err
	}
	for _, r := range res.Rows {
		if sameNumber(crud.Str(r[1]), number) {
			return crud.Str(r[0]), nil
		}
	}
	return "", nil
}

// numberTypeFor: Nummernart, die Geräte dieses Typs (sonst alle Zähler) meistens haben; ohne
// Vorbild die erste im Katalog.
func (m *Module) numberTypeFor(ctx context.Context, cc, typ string) (string, error) {
	const usual = `SELECT n.number_type FROM techobj__equipment_number n JOIN techobj__equipment e ON e.company_code = n.company_code AND e.equipment_id = n.equipment_id
		JOIN techobj__object_class c ON c.company_code = e.company_code AND c.code = e.object_class AND c.is_meter = ? WHERE n.company_code = ?`
	const order = " GROUP BY n.number_type ORDER BY COUNT(*) DESC, n.number_type LIMIT 1"
	if typ != "" {
		if v, err := m.one(ctx, usual+" AND e.type_id = ?"+order, true, cc, typ); err != nil || v != "" {
			return v, err
		}
	}
	if v, err := m.one(ctx, usual+order, true, cc); err != nil || v != "" {
		return v, err
	}
	return m.one(ctx, "SELECT code FROM techobj__number_type WHERE company_code = ? AND is_active = ? ORDER BY sort_order, code", cc, true)
}
