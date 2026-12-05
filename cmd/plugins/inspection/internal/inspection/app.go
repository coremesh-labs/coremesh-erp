package inspection

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// --- Erfassen mit der App (seit 0.3.0, Modul „Übergabe“ der App CoreMesh Connect) ---------
//
// Der Export ruft über die Nachrichtenarten UEBERGABE und UEBERGABE_FOTO:
//
//	appRound     Stand für die App: offene Protokolle mit Räumen, Zählern, Prüfliste,
//	             Teilnehmern und Mängeln, dazu die Kataloge (Zustände, Mängelkategorien,
//	             Textbausteine, Verantwortung) – damit geht die Erfassung ohne Netz.
//	appProtocol  was in der App erfasst wurde; nur Berührtes kommt, der Rest bleibt. Eine
//	             ältere Fassung nach einer neueren wird übergangen.
//	appPhoto     ein Foto je Nachricht; es geht ins DMS, verknüpft mit dem Protokoll. Die
//	             Nummer steht am Mangel, Bauteil oder Zähler („Foto 3, 4“).
//	appFollowUp  was aus der Nachricht geworden ist (Eingang aus der App).
//
// Textbausteine sind in der App Vorschläge: Was dort geändert wird, steht nur am Mangel.

type appKey struct{}

// fromApp: Angaben aus der App gelten, wie sie sind – leer heißt leer, nicht „Vorschlag“.
func fromApp(ctx context.Context) bool { return ctx.Value(appKey{}) != nil }

func (m *Module) appRoundAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		CompanyCode string `json:"company_code"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc := strings.TrimSpace(in.CompanyCode)
	if ok, err := sdk.CheckAccess(ctx, "InspectionProtocol", "read", cc); err != nil {
		return sdk.Response{}, err
	} else if !ok {
		return sdk.Response{}, fmt.Errorf("%w: keine Berechtigung im Buchungskreis %s", sdk.ErrPermissionDenied, cc)
	}
	stand := map[string]any{}
	for _, c := range []struct {
		key, table, cols string
		names            []string
	}{
		{"zustaende", "condition", "code, name, is_defect, is_rest", []string{"code", "name", "mangel", "rest"}},
		{"kategorien", "defect_category", "code, name, component_types", []string{"code", "name", "bauteile"}},
		{"verantwortung", "responsible", "code, name, due_days", []string{"code", "name", "tage"}},
		{"texte", "defect_text", "code, name, category, text, responsible, due_days, protocol_types", []string{"code", "name", "kategorie", "text", "verantwortung", "tage", "arten"}},
	} {
		rows, err := m.appRows(ctx, "SELECT "+c.cols+" FROM inspection__"+c.table+" WHERE company_code = ? AND is_active = ? ORDER BY sort_order, code", c.names, cc, true)
		if err != nil {
			return sdk.Response{}, err
		}
		for _, r := range rows {
			for _, k := range []string{"bauteile", "arten"} { // Liste statt Text
				if s := crud.Str(r[k]); s != "" {
					r[k] = splitCodes(s)
				}
			}
		}
		stand[c.key] = rows
	}
	res, err := m.db.Query(ctx, `SELECT p.protocol_id, p.protocol_type, COALESCE(t.name, p.protocol_type), p.title, p.protocol_date, p.object_id, COALESCE(p.partner_id, ''),
		COALESCE(p.note, ''), COALESCE(p.app_version, ''), COALESCE(p.photo_last, 0), COALESCE(t.photo_doc_type, ''),
		COALESCE(p.contract_id, ''), COALESCE(p.place, ''), COALESCE(t.intro, ''), COALESCE(t.closing, '') FROM inspection__protocol p
		LEFT JOIN inspection__protocol_type t ON t.company_code = p.company_code AND t.code = p.protocol_type
		WHERE p.company_code = ? AND p.status = ? ORDER BY p.protocol_date, p.protocol_id`, cc, statusOpen)
	if err != nil {
		return sdk.Response{}, err
	}
	list := []any{}
	for _, r := range res.Rows {
		id := crud.Str(r[0])
		p := map[string]any{"id": id, "art": crud.Str(r[1]), "art_name": crud.Str(r[2]), "titel": crud.Str(r[3]), "datum": date(r[4]), "objekt": crud.Str(r[5]),
			"bemerkungen": crud.Str(r[7]), "uebernommen": crud.Str(r[8]), "foto_nr": toInt(r[9]), "foto": crud.Str(r[10]) != ""}
		if n := m.partnerName(ctx, crud.Str(r[6])); n != "" {
			p["mieter"] = n
		}
		// nur für den Ausdruck aus der App (seit 0.3.1)
		kopf := []any{}
		if n, _ := m.rentObject(ctx, cc, crud.Str(r[5])); n != "" {
			kopf = append(kopf, []string{"Mietobjekt", n})
		}
		if c := crud.Str(r[11]); c != "" {
			if ci, err := m.contract(ctx, cc, c); err == nil {
				c = strings.TrimSpace(c + " " + ci.Designation)
			}
			kopf = append(kopf, []string{"Vertrag", c})
		}
		p["kopf"] = kopf
		for i, k := range []string{"ort", "einleitung", "schluss"} {
			if v := crud.Str(r[12+i]); v != "" {
				p[k] = v
			}
		}
		for _, l := range []struct {
			key, sql string
			names    []string
		}{
			{"zeilen", `SELECT line_no, room_name, component_name, component_type, description, condition, remark, photos FROM inspection__item
				WHERE company_code = ? AND protocol_id = ? ORDER BY sort_order, line_no`,
				[]string{"zeile", "raum", "bauteil", "bauteilart", "beschreibung", "zustand", "bemerkung", "fotos"}},
			{"zaehler", `SELECT point_id, register_code, designation, meter_number, location, unit, last_value, last_read_on, value, note, photos, number_kind, new_number, swapped_on, type_id FROM inspection__meter
				WHERE company_code = ? AND protocol_id = ? ORDER BY sort_order, point_id, register_code`,
				[]string{"punkt", "zaehlwerk", "name", "nummer", "ort", "einheit", "letzter", "letzter_am", "stand", "bemerkung", "fotos", "nummer_art", "neue_nummer", "getauscht_am", "typ"}},
			{"pruefpunkte", `SELECT item_code, name, kind, hint, value, note FROM inspection__check
				WHERE company_code = ? AND protocol_id = ? ORDER BY sort_order, item_code`,
				[]string{"code", "name", "art", "hinweis", "wert", "bemerkung"}},
			{"teilnehmer", `SELECT x.line_no, x.name, COALESCE(r.name, x.role), x.present, x.signs, x.note FROM inspection__participant x
				LEFT JOIN inspection__participant_role r ON r.company_code = x.company_code AND r.code = x.role
				WHERE x.company_code = ? AND x.protocol_id = ? ORDER BY x.line_no`,
				[]string{"zeile", "name", "rolle", "anwesend", "unterschreibt", "hinweis"}},
			{"maengel", `SELECT line_no, app_id, item_line, room_name, component_name, category, text_code, text, responsible, due_on, note, photos FROM inspection__defect
				WHERE company_code = ? AND protocol_id = ? ORDER BY line_no`,
				[]string{"nr", "id", "zeile", "raum", "bauteil", "kategorie", "baustein", "text", "verantwortung", "frist", "intern", "fotos"}},
		} {
			rows, err := m.appRows(ctx, l.sql, l.names, cc, id)
			if err != nil {
				return sdk.Response{}, err
			}
			for _, row := range rows {
				if v, ok := row["fotos"]; ok {
					row["fotos"] = photoNumbers(crud.Str(v))
				}
				if l.key == "maengel" {
					if crud.Str(row["id"]) == "" {
						row["id"] = lineID(row["nr"])
					}
					delete(row, "nr")
				}
				for _, k := range []string{"frist", "letzter_am"} {
					if v, ok := row[k]; ok {
						row[k] = date(v)
					}
				}
			}
			p[l.key] = rows
		}
		list = append(list, p)
	}
	stand["protokolle"] = list
	stand["zaehlerarten"] = m.appMeterTypes(ctx, cc)
	return sdk.Response{Payload: map[string]any{"stand": stand, "meldungen": []any{}}}, nil
}

// appRows: Zeilen als Objekte; Leeres bleibt weg – der Stand steht in der Startdatei.
func (m *Module) appRows(ctx context.Context, q string, names []string, args ...any) ([]map[string]any, error) {
	res, err := m.db.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(res.Rows))
	for _, r := range res.Rows {
		row := map[string]any{}
		for i, n := range names {
			switch n {
			case "mangel", "rest", "anwesend", "unterschreibt":
				row[n] = crud.AsBool(r[i])
			default:
				if b, ok := r[i].([]byte); ok {
					r[i] = string(b)
				}
				if r[i] != nil && r[i] != "" {
					row[n] = r[i]
				}
			}
		}
		out = append(out, row)
	}
	return out, nil
}

// lineID: Kennung eines im Programm erfassten Mangels für die App.
func lineID(no any) string { return "z" + strconv.FormatInt(toInt(no), 10) }

// photoNumbers / photoText: „3, 4“ ↔ [3, 4].
func photoNumbers(s string) []int {
	var out []int
	for _, p := range strings.Split(s, ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(p)); err == nil && n > 0 {
			out = append(out, n)
		}
	}
	return out
}

func photoText(list []int) any {
	list = slices.Clone(list)
	slices.Sort(list)
	var out []string
	for _, n := range slices.Compact(list) {
		if n > 0 {
			out = append(out, strconv.Itoa(n))
		}
	}
	return nilIfEmpty(strings.Join(out, ", "))
}

// --- Empfang ------------------------------------------------------------------------------

type appInput struct {
	CompanyCode string `json:"company_code"`
	ObjectID    string `json:"object_id"` // Protokoll
	Author      string `json:"author"`
	Ref         string `json:"ref"`
	Data        struct {
		Stand  string `json:"stand"` // Zeitpunkt der Fassung laut Gerät (ISO, UTC)
		Zeilen []struct {
			Zeile     int64  `json:"zeile"`
			Zustand   string `json:"zustand"`
			Bemerkung string `json:"bemerkung"`
			Fotos     []int  `json:"fotos"`
		} `json:"zeilen"`
		Zaehler []struct {
			Punkt     string   `json:"punkt"`
			Zaehlwerk string   `json:"zaehlwerk"`
			Stand     *float64 `json:"stand"`
			Bemerkung string   `json:"bemerkung"`
			Fotos     []int    `json:"fotos"`
			// seit Modul 1.2.0: neue Nummer bzw. ergänzter Zähler
			NummerArt   *string `json:"nummer_art"`
			NeueNummer  string  `json:"neue_nummer"`
			GetauschtAm string  `json:"getauscht_am"`
			Typ         string  `json:"typ"`
			Name        string  `json:"name"`
			Ort         string  `json:"ort"`
			Einheit     string  `json:"einheit"`
		} `json:"zaehler"`
		WegZaehler  []string `json:"weg_zaehler"` // wieder entfernte ergänzte Zähler (Messpunkt)
		Pruefpunkte []struct {
			Code      string `json:"code"`
			Wert      string `json:"wert"`
			Bemerkung string `json:"bemerkung"`
		} `json:"pruefpunkte"`
		Teilnehmer []struct {
			Zeile    int64 `json:"zeile"`
			Anwesend bool  `json:"anwesend"`
		} `json:"teilnehmer"`
		Maengel     []appDefect `json:"maengel"`
		Weg         []string    `json:"weg"` // gelöschte Mängel
		Bemerkungen *string     `json:"bemerkungen"`
		// UEBERGABE_FOTO
		Nr          int    `json:"nr"`
		Ort         string `json:"ort"`
		Typ         string `json:"typ"`
		Inhalt      string `json:"inhalt"` // Base64
		Aufgenommen string `json:"aufgenommen"`
	} `json:"data"`
}

type appDefect struct {
	ID            string `json:"id"`
	Zeile         int64  `json:"zeile"` // 0 = Raum ohne Zeile im Protokoll
	Raum          string `json:"raum"`
	Bauteil       string `json:"bauteil"`
	Kategorie     string `json:"kategorie"`
	Baustein      string `json:"baustein"`
	Text          string `json:"text"`
	Verantwortung string `json:"verantwortung"`
	Frist         string `json:"frist"`
	Intern        string `json:"intern"`
	Fotos         []int  `json:"fotos"`
}

func (m *Module) appInput(ctx context.Context, req sdk.Request) (*appInput, *protocolRec, *protocolType, error) {
	var in appInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return nil, nil, nil, crud.Invalid("Nachricht nicht lesbar: %v", err)
	}
	in.CompanyCode, in.ObjectID = strings.TrimSpace(in.CompanyCode), strings.TrimSpace(in.ObjectID)
	if err := requireWrite(ctx, "InspectionProtocol", "update", in.CompanyCode); err != nil {
		return nil, nil, nil, err
	}
	p, t, err := m.loadProtocol(ctx, in.CompanyCode+"|"+in.ObjectID)
	return &in, p, t, err
}

func (m *Module) appProtocolAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	in, p, _, err := m.appInput(ctx, req)
	if err != nil {
		return sdk.Response{}, err
	}
	if _, err := time.Parse(time.RFC3339, in.Data.Stand); err != nil {
		return sdk.Response{}, crud.Invalid("Nachricht ohne Zeitpunkt")
	}
	last, err := m.one(ctx, "SELECT COALESCE(app_version, '') FROM inspection__protocol WHERE company_code = ? AND protocol_id = ?", p.cc, p.id)
	if err != nil {
		return sdk.Response{}, err
	}
	if last == in.Data.Stand {
		return sdk.Response{Payload: map[string]any{"message": "Protokoll " + p.id + ": schon übernommen"}}, nil
	}
	if last > in.Data.Stand {
		return sdk.Response{Payload: map[string]any{"message": "Protokoll " + p.id + ": durch eine neuere Fassung aus der App überholt"}}, nil
	}
	if err := m.openProtocol(ctx, p.cc, p.id); err != nil {
		return sdk.Response{}, err
	}
	update := func(ctx context.Context, object string, key any, data map[string]any) error {
		_, err := m.set.Entity(object).Update(ctx, map[string]any{"id": fmt.Sprintf("%s|%s|%v", p.cc, p.id, key), "data": data})
		return err
	}
	d := &in.Data
	err = m.db.InTx(context.WithValue(ctx, appKey{}, true), nil, func(ctx context.Context) error {
		for _, z := range d.Zeilen {
			if err := update(ctx, "InspectionItem", z.Zeile, map[string]any{"condition": z.Zustand, "remark": strings.TrimSpace(z.Bemerkung), "photos": photoText(z.Fotos)}); err != nil {
				return fmt.Errorf("Zeile %d: %w", z.Zeile, err)
			}
		}
		for _, z := range d.Zaehler {
			data := map[string]any{"value": nil, "note": strings.TrimSpace(z.Bemerkung), "photos": photoText(z.Fotos)}
			if z.Stand != nil {
				data["value"] = *z.Stand
			}
			if z.NummerArt != nil {
				data["number_kind"], data["new_number"], data["swapped_on"] = *z.NummerArt, z.NeueNummer, z.GetauschtAm
				if *z.NummerArt == meterNew {
					if err := m.takeAppMeter(ctx, p, z.Punkt, z.Zaehlwerk, map[string]any{"type_id": z.Typ, "designation": z.Name, "location": z.Ort, "unit": z.Einheit}, data); err != nil {
						return fmt.Errorf("Zähler %s: %w", z.Name, err)
					}
					continue
				}
			}
			if err := update(ctx, "InspectionMeter", z.Punkt+"|"+z.Zaehlwerk, data); err != nil {
				return fmt.Errorf("Zähler %s: %w", z.Punkt, err)
			}
		}
		for _, point := range d.WegZaehler {
			if _, err := m.db.Exec(ctx, "DELETE FROM inspection__meter WHERE company_code = ? AND protocol_id = ? AND point_id = ? AND number_kind = ? AND number_written = ?", p.cc, p.id, point, meterNew, false); err != nil {
				return err
			}
		}
		for _, c := range d.Pruefpunkte {
			if err := update(ctx, "InspectionCheck", c.Code, map[string]any{"value": c.Wert, "note": strings.TrimSpace(c.Bemerkung)}); err != nil {
				return err
			}
		}
		for _, x := range d.Teilnehmer {
			if err := update(ctx, "InspectionParticipant", x.Zeile, map[string]any{"present": x.Anwesend}); err != nil {
				return err
			}
		}
		for _, id := range d.Weg {
			line, err := m.defectLine(ctx, p, id)
			if err != nil {
				return err
			}
			if line == 0 {
				continue
			}
			if _, err := m.db.Exec(ctx, "DELETE FROM inspection__defect WHERE company_code = ? AND protocol_id = ? AND line_no = ?", p.cc, p.id, line); err != nil {
				return err
			}
		}
		for _, x := range d.Maengel {
			if err := m.takeDefect(ctx, p, x, update); err != nil {
				return fmt.Errorf("Mangel %s: %w", x.Raum, err)
			}
		}
		if d.Bemerkungen != nil {
			if _, err := m.db.Exec(ctx, "UPDATE inspection__protocol SET note = ? WHERE company_code = ? AND protocol_id = ?", nilIfEmpty(strings.TrimSpace(*d.Bemerkungen)), p.cc, p.id); err != nil {
				return err
			}
		}
		_, err := m.db.Exec(ctx, "UPDATE inspection__protocol SET app_version = ?, app_by = ?, changed_at = ? WHERE company_code = ? AND protocol_id = ?", d.Stand, nilIfEmpty(in.Author), now(), p.cc, p.id)
		return err
	})
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": fmt.Sprintf("Protokoll %s: %d Bauteile, %d Zählwerke, %d Prüfpunkte und %d Mängel aus der App übernommen",
		p.id, len(d.Zeilen), len(d.Zaehler), len(d.Pruefpunkte), len(d.Maengel))}}, nil
}

// defectLine: Zeile eines Mangels nach der Kennung der App; 0 = gibt es nicht.
func (m *Module) defectLine(ctx context.Context, p *protocolRec, id string) (int64, error) {
	v, err := m.one(ctx, "SELECT line_no FROM inspection__defect WHERE company_code = ? AND protocol_id = ? AND app_id = ?", p.cc, p.id, id)
	if err != nil || v != "" {
		return toInt(v), err
	}
	n, err := strconv.ParseInt(strings.TrimPrefix(id, "z"), 10, 64)
	if err != nil || !strings.HasPrefix(id, "z") {
		return 0, nil
	}
	v, err = m.one(ctx, "SELECT line_no FROM inspection__defect WHERE company_code = ? AND protocol_id = ? AND line_no = ? AND app_id IS NULL", p.cc, p.id, n)
	return toInt(v), err
}

func (m *Module) takeDefect(ctx context.Context, p *protocolRec, x appDefect, update func(context.Context, string, any, map[string]any) error) error {
	if x.ID == "" {
		return crud.Invalid("ohne Kennung")
	}
	data := map[string]any{"item_line": nil, "room_name": x.Raum, "component_name": x.Bauteil, "category": x.Kategorie, "text_code": x.Baustein, "text": x.Text,
		"responsible": x.Verantwortung, "due_on": nilIfEmpty(x.Frist), "note": strings.TrimSpace(x.Intern), "photos": photoText(x.Fotos)}
	if x.Zeile > 0 {
		data["item_line"] = x.Zeile
	}
	line, err := m.defectLine(ctx, p, x.ID)
	if err != nil {
		return err
	}
	if line > 0 {
		return update(ctx, "InspectionDefect", line, data)
	}
	if strings.HasPrefix(x.ID, "z") {
		return nil // im Programm gelöscht: bleibt gelöscht
	}
	data["company_code"], data["protocol_id"] = p.cc, p.id
	resp, err := m.set.Entity("InspectionDefect").Create(ctx, map[string]any{"data": data})
	if err != nil {
		return err
	}
	var rec struct {
		Line any `json:"line_no"`
	}
	if err := sdk.Decode(resp.Payload, &rec); err != nil {
		return err
	}
	_, err = m.db.Exec(ctx, "UPDATE inspection__defect SET app_id = ? WHERE company_code = ? AND protocol_id = ? AND line_no = ?", x.ID, p.cc, p.id, toInt(rec.Line))
	return err
}

// appPhotoAction: Foto ins DMS. Auch nach dem Abschluss (die unterschriebenen Seiten kommen
// danach). Wiederholen schadet nicht, gleiche Dateien erkennt das DMS.
func (m *Module) appPhotoAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	in, p, t, err := m.appInput(ctx, req)
	if err != nil {
		return sdk.Response{}, err
	}
	d := &in.Data
	if d.Nr <= 0 || !strings.HasPrefix(d.Typ, "image/") {
		return sdk.Response{}, crud.Invalid("Foto ohne Nummer bzw. kein Bild (%s)", d.Typ)
	}
	if b, err := base64.StdEncoding.DecodeString(d.Inhalt); err != nil || len(b) == 0 {
		return sdk.Response{}, crud.Invalid("Foto %d nicht lesbar", d.Nr)
	}
	if t.photoType == "" {
		// kein ErrInvalidArgument: die Nachricht bleibt im Eingang, bis die Dokumentart eingetragen ist
		return sdk.Response{}, fmt.Errorf("Dokumentart für Fotos fehlt an der Protokollart %s (Einstellungen → Protokollarten)", t.name)
	}
	note := "Foto aus der App von " + in.Author
	if at, err := time.Parse("2006-01-02T15:04", d.Aufgenommen); err == nil {
		note += ", aufgenommen am " + at.Format("02.01.2006 15:04") + " (laut Gerät)"
	}
	name, err := m.store(ctx, p, t, t.photoType, map[string]any{"content": d.Inhalt, "file_name": fmt.Sprintf("%s-Foto-%03d.jpg", p.id, d.Nr), "content_type": d.Typ,
		"title": short(fmt.Sprintf("Foto %d – %s – %s", d.Nr, strings.TrimSpace(d.Ort), p.title), 200), "note": note})
	if err != nil {
		return sdk.Response{}, fmt.Errorf("Foto %d nicht im DMS abgelegt: %s", d.Nr, strings.TrimPrefix(err.Error(), sdk.ErrInvalidArgument.Error()+": "))
	}
	if _, err := m.db.Exec(ctx, "UPDATE inspection__protocol SET photo_last = ? WHERE company_code = ? AND protocol_id = ? AND COALESCE(photo_last, 0) < ?", d.Nr, p.cc, p.id, d.Nr); err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": fmt.Sprintf("Protokoll %s: Foto %d (%s) im DMS als %s", p.id, d.Nr, d.Ort, name)}}, nil
}

func (m *Module) appFollowUpAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		CompanyCode string `json:"company_code"`
		ObjectID    string `json:"object_id"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	empty := sdk.Response{Payload: map[string]any{}}
	if ok, err := sdk.CheckAccess(ctx, "InspectionProtocol", "read", in.CompanyCode); err != nil || !ok {
		return empty, err
	}
	res, err := m.db.Query(ctx, "SELECT title, status, COALESCE(document, '') FROM inspection__protocol WHERE company_code = ? AND protocol_id = ?", in.CompanyCode, in.ObjectID)
	if err != nil || len(res.Rows) == 0 {
		return empty, err
	}
	r := res.Rows[0]
	text, tone := in.ObjectID+" "+crud.Str(r[0])+": offen", metamodel.ToneInfo
	if crud.Str(r[1]) == statusDone {
		text, tone = strings.TrimSpace(in.ObjectID+" "+crud.Str(r[0])+": abgeschlossen "+crud.Str(r[2])), metamodel.ToneSuccess
	}
	return sdk.Response{Payload: map[string]any{"text": text, "tone": tone}}, nil
}

// --- Ablage im DMS ------------------------------------------------------------------------

// store: Dokument zum Protokoll ablegen (Bezug Protokoll, Mietobjekt, Vertrag); Ergebnis: Name.
func (m *Module) store(ctx context.Context, p *protocolRec, t *protocolType, docType string, data map[string]any) (string, error) {
	if err := m.ensureDmsObject(ctx, docType); err != nil {
		return "", err
	}
	refs := []any{map[string]any{"object": "InspectionProtocol", "key": p.cc + "|" + p.id}, map[string]any{"object": "RentObject", "key": p.cc + "|" + p.object}}
	if p.contract != "" {
		refs = append(refs, map[string]any{"object": "Contract", "key": p.cc + "|" + p.contract})
	}
	data["company_code"], data["doc_type"], data["doc_date"], data["partner_id"], data["refs"] = p.cc, docType, p.day, p.partner, refs
	if t.fileAccount != "" {
		data["file_account"] = t.fileAccount
	}
	resp, err := m.services.Call(ctx, "DmsDocument", "store", data)
	if err != nil {
		return "", err
	}
	var d struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	_ = sdk.Decode(resp.Payload, &d)
	if d.Name != "" {
		return d.Name, nil
	}
	return d.ID, nil
}

// ensureDmsObject: Das DMS nimmt Bezüge nur auf Objects an, die es kennt – das Protokoll bei
// der Kategorie der Dokumentart anmelden, falls noch nicht geschehen.
func (m *Module) ensureDmsObject(ctx context.Context, docType string) error {
	resp, err := m.services.Call(ctx, "DmsDocType", "get", map[string]any{"id": docType})
	if errors.Is(err, sdk.ErrUnimplemented) || errors.Is(err, sdk.ErrUnavailable) {
		return nil // ohne DMS nichts anzumelden
	} else if err != nil {
		return err
	}
	var dt struct {
		Category string `json:"category"`
	}
	_ = sdk.Decode(resp.Payload, &dt)
	if dt.Category == "" {
		return nil
	}
	list, err := m.list(ctx, "DmsCategoryObject", map[string]any{"object": "InspectionProtocol"})
	if err != nil || len(list) > 0 {
		return err
	}
	if _, err := m.services.Call(ctx, "DmsCategoryObject", "create", map[string]any{"data": map[string]any{"category": dt.Category, "object": "InspectionProtocol",
		"label": "Protokoll", "list_action": "list", "partner_field": "partner_id", "title_field": "title", "can_create": false, "sort_order": 80}}); err != nil {
		return fmt.Errorf("Protokoll im DMS anmelden (Dokumentkategorie %s): %w", dt.Category, err)
	}
	return nil
}
