package techobj

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// --- Zähler ablesen mit der App (seit 0.9.0, Modul „Ablesen“ der App CoreMesh Connect) ---
//
// Der Export ruft über die Nachrichtenart ABLESUNG drei Aktionen an MeterReading:
//
//	appRound    Stand für die App: Gebäude → Messpunkte mit Gerät, Nummer, Weg, Zählwerken,
//	            letzten Ständen und üblichem Verbrauch – damit geht der Rundgang ohne Netz.
//	appReading  eine Nachricht je Gerät und Tag: Stände aller Zählwerke, dazu Fotos.
//	appFollowUp was aus der Nachricht geworden ist (Eingang aus der App).
//
// Welche Zähler im Rundgang stehen, sagt der Katalog „Eigentum / Betrieb“, welche
// Ablesearten wählbar sind und wohin die Fotos gehen, der Katalog „Ablesearten“.
//
// Welche Häuser ein Teilnehmer sieht und abliest, sagt die Zuordnung „Ableser“ (readers.go).
//
// Der Stand steht in der Startdatei des Teilnehmers und wird nur bei Änderung neu
// geschrieben – deshalb enthält er nichts, was vom heutigen Tag abhängt.

const (
	readingObject = "MeterReading"
	appSource     = "App CoreMesh Connect"
	appLastCount  = 5   // letzte Stände je Zählwerk: die App erkennt daran ihre übernommenen
	appYearDays   = 300 // ab hier gilt eine Zeitspanne als Jahr (jahreszeitabhängige Sparten)
	appMinDays    = 28  // kürzer lässt sich kein üblicher Verbrauch ableiten
)

// appPoint: Messpunkt im Rundgang.
type appPoint struct {
	building, path, position string
	data                     map[string]any
}

func (m *Module) appRoundAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		CompanyCode string `json:"company_code"`
		Participant string `json:"participant_id"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc := strings.TrimSpace(in.CompanyCode)
	// ohne Recht ein Fehler, keine leere Liste: sonst stünde die App ohne Zähler da
	if ok, err := sdk.CheckAccess(ctx, "TechObject", "read", cc); err != nil {
		return sdk.Response{}, err
	} else if !ok {
		return sdk.Response{}, fmt.Errorf("%w: keine Berechtigung im Buchungskreis %s", sdk.ErrPermissionDenied, cc)
	}
	types, err := m.db.Query(ctx, `SELECT code, name, COALESCE(photo_doc_type, '') FROM techobj__reading_type
		WHERE company_code = ? AND in_app = ? AND is_active = ? ORDER BY sort_order, code`, cc, true, true)
	if err != nil {
		return sdk.Response{}, err
	}
	arten := []any{}
	for _, t := range types.Rows {
		arten = append(arten, map[string]any{"code": crud.Str(t[0]), "name": crud.Str(t[1]), "foto": crud.Str(t[2]) != ""})
	}
	day := crud.Today()
	scope, err := m.readerScopeOf(ctx, cc, strings.TrimSpace(in.Participant), day, day)
	if err != nil {
		return sdk.Response{}, err
	}
	res, err := m.db.Query(ctx, `SELECT p.point_id, p.designation, COALESCE(md.name, p.medium), COALESCE(md.reading_days, 0), COALESCE(md.alert_percent, 0),
		COALESCE(md.is_seasonal, ?), e.equipment_id
		FROM techobj__point p
		JOIN techobj__installation i ON i.company_code = p.company_code AND i.point_id = p.point_id AND i.valid_from <= ? AND i.valid_to >= ?
		JOIN techobj__equipment e ON e.company_code = i.company_code AND e.equipment_id = i.equipment_id
		JOIN techobj__ownership o ON o.company_code = e.company_code AND o.code = e.ownership AND o.in_app = ? AND o.is_active = ?
		LEFT JOIN techobj__medium md ON md.company_code = p.company_code AND md.code = p.medium
		WHERE p.company_code = ? AND p.valid_from <= ? AND p.valid_to >= ? ORDER BY p.point_id`, false, day, day, true, true, cc, day, day)
	if err != nil {
		return sdk.Response{}, err
	}
	var points []appPoint
	for _, r := range res.Rows {
		id, eq := crud.Str(r[0]), crud.Str(r[6])
		loc, pos, err := m.pointLocationAt(ctx, cc, id, day)
		if err != nil {
			return sdk.Response{}, err
		}
		if !scope.covers(loc) {
			continue
		}
		regs, last, err := m.appRegisters(ctx, cc, eq, crud.AsBool(r[5]))
		if err != nil {
			return sdk.Response{}, err
		}
		if len(regs) == 0 {
			continue // ohne Zählwerk nichts abzulesen
		}
		d := map[string]any{"id": id, "name": crud.Str(r[1]), "sparte": crud.Str(r[2]), "geraet": eq, "zaehlwerke": regs}
		ap := appPoint{data: d, position: pos}
		if loc != "" {
			info, err := m.locationInfo(ctx, cc, loc)
			if err != nil {
				return sdk.Response{}, err
			}
			var below string
			ap.building, below, _ = strings.Cut(info.Path, " › ")
			ap.path = info.Path
			put(d, "ort", strings.Trim(below+", "+pos, ", "))
			put(d, "weg", info.Directions)
			put(d, "zugang", info.Access)
			put(d, "kontakt", info.Contact)
		}
		numbers, err := m.numbersText(ctx, cc, eq)
		if err != nil {
			return sdk.Response{}, err
		}
		put(d, "nummern", numbers)
		if pct := toInt(r[4]); pct > 0 {
			d["auffaellig"] = pct
		}
		if crud.AsBool(r[5]) {
			d["saison"] = true
		}
		if every := int(toInt(r[3])); every > 0 && last != "" {
			d["faellig"] = parseDay(last).AddDate(0, 0, every).Format("2006-01-02")
		}
		points = append(points, ap)
	}
	// Reihenfolge wie im Rundgang: Gebäude, Lage, Platz
	sort.SliceStable(points, func(i, j int) bool {
		a, b := points[i], points[j]
		if a.building != b.building {
			return a.building < b.building
		}
		if a.path != b.path {
			return a.path < b.path
		}
		return a.position < b.position
	})
	buildings := []any{}
	for i := 0; i < len(points); {
		j, list := i, []any{}
		for ; j < len(points) && points[j].building == points[i].building; j++ {
			list = append(list, points[j].data)
		}
		buildings = append(buildings, map[string]any{"name": points[i].building, "punkte": list})
		i = j
	}
	return sdk.Response{Payload: map[string]any{"stand": map[string]any{"arten": arten, "gebaeude": buildings}, "meldungen": []any{}}}, nil
}

// put: nur Angaben mit Inhalt – der Stand steht in der Startdatei jedes Teilnehmers.
func put(d map[string]any, key, v string) {
	if v = strings.TrimSpace(v); v != "" {
		d[key] = v
	}
}

// appRegisters: Zählwerke des Geräts mit den letzten Ständen (neueste zuerst) und dem
// üblichen Verbrauch je Tag; dazu der Tag der letzten Ablesung.
func (m *Module) appRegisters(ctx context.Context, cc, eq string, seasonal bool) ([]any, string, error) {
	regs, err := m.db.Query(ctx, `SELECT g.register_code, COALESCE(g.designation, g.register_code), COALESCE(NULLIF(u.symbol, ''), u.name, g.unit, ''),
		COALESCE(g.decimals, 0), COALESCE(g.overflow, 0) FROM techobj__register g
		LEFT JOIN techobj__unit u ON u.company_code = g.company_code AND u.code = g.unit
		WHERE g.company_code = ? AND g.equipment_id = ? ORDER BY g.register_code`, cc, eq)
	if err != nil {
		return nil, "", err
	}
	var out []any
	last := ""
	for _, g := range regs.Rows {
		reg := map[string]any{"code": crud.Str(g[0]), "name": crud.Str(g[1]), "einheit": crud.Str(g[2]), "stellen": toInt(g[3])}
		if o := toFloat(g[4]); o > 0 {
			reg["ueberlauf"] = o
		}
		rs, err := m.db.Query(ctx, `SELECT r.read_on, r.reading_type, r.value FROM techobj__reading r WHERE r.company_code = ? AND r.equipment_id = ? AND r.register_code = ?
			AND NOT EXISTS (SELECT 1 FROM techobj__reading_status s WHERE s.company_code = r.company_code AND s.code = r.status AND s.is_rejected)
			ORDER BY r.read_on DESC, r.value DESC, r.reading_type`, cc, eq, g[0])
		if err != nil {
			return nil, "", err
		}
		list := []any{}
		for i, r := range rs.Rows {
			if i == appLastCount {
				break
			}
			list = append(list, map[string]any{"am": date(r[0]), "art": crud.Str(r[1]), "stand": toFloat(r[2])})
		}
		reg["staende"] = list
		if len(rs.Rows) > 0 {
			newest := rs.Rows[0]
			if d := date(newest[0]); d > last {
				last = d
			}
			if perDay := usualPerDay(rs.Rows, seasonal); perDay > 0 {
				reg["je_tag"] = perDay
			}
		}
		out = append(out, reg)
	}
	return out, last, nil
}

// usualPerDay: Verbrauch je Tag bis zum neuesten Stand, möglichst über ein Jahr; bei
// jahreszeitabhängigen Sparten nur so. 0 = nicht ableitbar. rows: Tag, Art, Stand (neueste zuerst).
func usualPerDay(rows [][]any, seasonal bool) float64 {
	to, value := date(rows[0][0]), toFloat(rows[0][2])
	best, span := 0.0, 0
	for _, r := range rows[1:] {
		n := days(date(r[0]), to)
		if n < appMinDays {
			continue
		}
		d := value - toFloat(r[2])
		if d < 0 { // Überlauf: kein Vergleich
			break
		}
		best, span = d/float64(n), n
		if n >= appYearDays {
			break
		}
	}
	if seasonal && span < appYearDays {
		return 0
	}
	return best
}

// --- Empfang -----------------------------------------------------------------------------

type appReadingInput struct {
	CompanyCode string `json:"company_code"`
	ObjectID    string `json:"object_id"` // Gerät
	Author      string `json:"author"`
	Ref         string `json:"ref"`
	Participant string `json:"participant_id"` // Teilnehmer der App
	Data        struct {
		Datum     string     `json:"datum"`
		Zeit      string     `json:"zeit"`
		Art       string     `json:"art"`
		Bemerkung string     `json:"bemerkung"`
		Staende   []appValue `json:"staende"`
		// seit 0.9.3: das Gerät wurde getauscht – die Stände oben sind die des neuen
		Tausch *appSwap `json:"tausch"`
		Fotos  []struct {
			Name   string `json:"name"`
			Typ    string `json:"typ"`
			Inhalt string `json:"inhalt"` // Base64
			// seit 0.9.2: Zeitpunkt der Aufnahme laut Gerät (JJJJ-MM-TTTHH:MM)
			Aufgenommen string `json:"aufgenommen"`
		} `json:"fotos"`
	} `json:"data"`
}

// appSwap: Zählertausch, den der Ableser vor Ort feststellt. Ohne Ende = Endstand unbekannt,
// ohne Anfang = 0.
type appSwap struct {
	Nummer string     `json:"nummer"`
	Datum  string     `json:"datum"`
	Ende   []appValue `json:"ende"`
	Anfang []appValue `json:"anfang"`
}

type appValue struct {
	Zaehlwerk string  `json:"zaehlwerk"`
	Stand     float64 `json:"stand"`
}

// valuesText: Stände in der Schreibweise von recordValues („HT=1,5; NT=2“).
func valuesText(list []appValue) string {
	var out []string
	for _, v := range list {
		out = append(out, v.Zaehlwerk+"="+strings.Replace(strconv.FormatFloat(v.Stand, 'f', -1, 64), ".", ",", 1))
	}
	return strings.Join(out, "; ")
}

// takeSwap: den Tausch ausführen; Ergebnis: neues Gerät, Messpunkt, Text. Ist das Gerät mit der
// Nummer schon eingebaut (Wiederholung oder die Verwaltung war schneller), bleibt es dabei.
func (m *Module) takeSwap(ctx context.Context, in *appReadingInput, cc, oldEq, day string) (string, string, string, error) {
	s := in.Data.Tausch
	if err := requireWrite(ctx, "MeterPoint", "update", cc); err != nil {
		return "", "", "", err
	}
	on, err := crud.ParseDate(s.Datum)
	if err != nil || on == "" || on > day {
		return "", "", "", crud.Invalid("Tauschdatum fehlt oder liegt nach der Ablesung")
	}
	point, err := m.one(ctx, "SELECT point_id FROM techobj__installation WHERE company_code = ? AND equipment_id = ? ORDER BY valid_from DESC", cc, oldEq)
	if err != nil {
		return "", "", "", err
	}
	if point == "" {
		return "", "", "", crud.Invalid("%s ist in keinem Messpunkt eingebaut", oldEq)
	}
	now, err := m.installedID(ctx, cc, point, day)
	if err != nil {
		return "", "", "", err
	}
	if now != "" && now != oldEq {
		if same, err := m.hasNumber(ctx, cc, now, s.Nummer); err != nil {
			return "", "", "", err
		} else if !same {
			return "", "", "", crud.Invalid("%s: in %s ist inzwischen %s eingebaut, aber mit anderer Nummer als %s", oldEq, point, now, s.Nummer)
		}
		return now, point, "schon getauscht", nil
	}
	newEq, msg, err := m.replaceMeter(ctx, meterSwap{cc: cc, point: point, day: on, number: s.Nummer, oldValues: valuesText(s.Ende), oldUnknown: len(s.Ende) == 0,
		newValues: valuesText(s.Anfang), reading: map[string]any{"reader": in.Author, "source": appSource}})
	return newEq, point, msg, err
}

// appReadingAction: Stände übernehmen, dann die Fotos im DMS ablegen. Wiederholen schadet
// nicht: gleiche Stände bleiben, gleiche Fotos erkennt das DMS. Ein anderer Stand für
// denselben Tag korrigiert den aus der App, solange ihn niemand geprüft oder gemeldet hat.
func (m *Module) appReadingAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in appReadingInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, crud.Invalid("Ablesung nicht lesbar: %v", err)
	}
	cc, eq := strings.TrimSpace(in.CompanyCode), strings.TrimSpace(in.ObjectID)
	if err := requireWrite(ctx, readingObject, "create", cc); err != nil {
		return sdk.Response{}, err
	}
	if eq == "" || len(in.Data.Staende) == 0 {
		return sdk.Response{}, crud.Invalid("Ablesung ohne Gerät bzw. Stand")
	}
	name, err := m.one(ctx, `SELECT e.designation FROM techobj__equipment e
		JOIN techobj__ownership o ON o.company_code = e.company_code AND o.code = e.ownership AND o.in_app = ?
		WHERE e.company_code = ? AND e.equipment_id = ?`, true, cc, eq)
	if err != nil {
		return sdk.Response{}, err
	}
	if name == "" {
		return sdk.Response{}, crud.Invalid("Gerät %s steht nicht im Rundgang der App (Einstellungen → Eigentum / Betrieb)", eq)
	}
	typ := trimUpper(in.Data.Art)
	tr, err := m.db.Query(ctx, "SELECT COALESCE(photo_doc_type, '') FROM techobj__reading_type WHERE company_code = ? AND code = ? AND in_app = ?", cc, typ, true)
	if err != nil {
		return sdk.Response{}, err
	}
	if len(tr.Rows) == 0 {
		return sdk.Response{}, crud.Invalid("Ableseart %s ist in der App nicht wählbar (Einstellungen → Ablesearten)", typ)
	}
	docType := crud.Str(tr.Rows[0][0])
	if len(in.Data.Fotos) > 0 && docType == "" {
		// kein ErrInvalidArgument: die Nachricht bleibt im Eingang, bis die Dokumentart eingetragen ist
		return sdk.Response{}, fmt.Errorf("Dokumentart für Fotos fehlt an der Ableseart %s (Einstellungen → Ablesearten)", typ)
	}
	for _, f := range in.Data.Fotos {
		if !strings.HasPrefix(f.Typ, "image/") {
			return sdk.Response{}, crud.Invalid("Foto %s: kein Bild (%s)", f.Name, f.Typ)
		}
		if b, err := base64.StdEncoding.DecodeString(f.Inhalt); err != nil || len(b) == 0 {
			return sdk.Response{}, crud.Invalid("Foto %s nicht lesbar", f.Name)
		}
	}
	day, err := crud.ParseDate(in.Data.Datum)
	if err != nil || day == "" {
		return sdk.Response{}, crud.Invalid("Ablesedatum fehlt oder ist kein Datum")
	}
	if err := m.checkReaderOf(ctx, cc, strings.TrimSpace(in.Participant), eq, day); err != nil {
		return sdk.Response{}, err
	}
	var texts, keys []string
	var swapped string
	point, err := m.installedPoint(ctx, cc, eq, day)
	if err != nil {
		return sdk.Response{}, err
	}
	err = m.db.InTx(ctx, nil, func(ctx context.Context) error {
		if in.Data.Tausch != nil {
			var err error
			if eq, point, swapped, err = m.takeSwap(ctx, &in, cc, eq, day); err != nil {
				return err
			}
			in.ObjectID = eq
		} else if point == "" {
			return crud.Invalid("%s ist am %s nicht eingebaut – wurde der Zähler getauscht? In der App die Zähler aktualisieren", eq, germanDate(day))
		}
		for _, s := range in.Data.Staende {
			reg := trimUpper(s.Zaehlwerk)
			key := strings.Join([]string{cc, eq, reg, day, typ}, "|")
			what, err := m.takeAppReading(ctx, &in, key, reg, day, typ, s.Stand)
			if err != nil {
				return err
			}
			keys, texts = append(keys, key), append(texts, m.registerText(ctx, cc, eq, reg, s.Stand)+what)
		}
		return nil
	})
	if err != nil {
		return sdk.Response{}, err
	}
	msg := fmt.Sprintf("%s %s am %s: %s", eq, name, germanDate(day), strings.Join(texts, "; "))
	title := "Zählerstand " + msg
	if in.Data.Tausch != nil {
		title = "Zählertausch " + point + " – " + msg
		msg = "Zählertausch " + point + ": " + swapped + " – " + msg
	}
	if len(in.Data.Fotos) > 0 {
		refs := []any{}
		for _, k := range keys {
			refs = append(refs, map[string]any{"object": readingObject, "key": k})
		}
		refs = append(refs, map[string]any{"object": "MeterPoint", "key": cc + "|" + point})
		for _, f := range in.Data.Fotos {
			if _, err := m.services.Call(ctx, "DmsDocument", "store", map[string]any{"company_code": cc, "content": f.Inhalt, "file_name": f.Name,
				"content_type": f.Typ, "doc_type": docType, "doc_date": day, "title": title,
				"note": photoNote(in.Data.Bemerkung, in.Author, f.Aufgenommen), "refs": refs}); err != nil {
				// Stände sind übernommen; die Nachricht kommt wieder, bis das Foto abgelegt ist
				return sdk.Response{}, fmt.Errorf("Stände übernommen, Foto nicht im DMS abgelegt: %s", strings.TrimPrefix(err.Error(), sdk.ErrInvalidArgument.Error()+": "))
			}
		}
		msg += fmt.Sprintf(" – %d Foto(s) im DMS", len(in.Data.Fotos))
	}
	return sdk.Response{Payload: map[string]any{"message": msg}}, nil
}

// photoNote: Nachweis am Dokument – wer, wann aufgenommen (die verkleinerte Datei nennt es nicht mehr).
func photoNote(remark, author, taken string) string {
	n := "Foto aus der App von " + author
	if t, err := time.Parse("2006-01-02T15:04", taken); err == nil {
		n += ", aufgenommen am " + t.Format("02.01.2006 15:04") + " (laut Gerät)"
	}
	if r := strings.TrimSpace(remark); r != "" {
		n = r + " – " + n
	}
	return n
}

// takeAppReading: anlegen, unverändert lassen oder den eigenen Stand berichtigen.
func (m *Module) takeAppReading(ctx context.Context, in *appReadingInput, key, reg, day, typ string, value float64) (string, error) {
	cc, eq := strings.TrimSpace(in.CompanyCode), strings.TrimSpace(in.ObjectID)
	old, err := m.db.Query(ctx, `SELECT r.value, COALESCE(r.source, ''), COALESCE(r.reported_on, ''), COALESCE(s.is_default, ?) FROM techobj__reading r
		LEFT JOIN techobj__reading_status s ON s.company_code = r.company_code AND s.code = r.status
		WHERE r.company_code = ? AND r.equipment_id = ? AND r.register_code = ? AND r.read_on = ? AND r.reading_type = ?`, true, cc, eq, reg, day, typ)
	if err != nil {
		return "", err
	}
	if len(old.Rows) == 0 {
		_, err := m.create(ctx, readingObject, map[string]any{"data": map[string]any{"company_code": cc, "equipment_id": eq, "register_code": reg, "read_on": day,
			"reading_type": typ, "value": value, "read_time": in.Data.Zeit, "reader": in.Author, "source": appSource, "note": strings.TrimSpace(in.Data.Bemerkung)}})
		return "", err
	}
	r := old.Rows[0]
	before := toFloat(r[0])
	if before == value {
		return " (schon erfasst)", nil
	}
	if crud.Str(r[1]) != appSource || date(r[2]) != "" || !crud.AsBool(r[3]) {
		return "", crud.Invalid("%s Zählwerk %s: am %s ist schon %s erfasst und geprüft, gemeldet oder nicht aus der App – %s nicht übernommen",
			eq, reg, germanDate(day), fmtNum(before), fmtNum(value))
	}
	data := map[string]any{"value": value, "read_time": in.Data.Zeit, "reader": in.Author}
	if n := strings.TrimSpace(in.Data.Bemerkung); n != "" {
		data["note"] = n
	}
	if _, err := m.set.Entity(readingObject).Update(ctx, map[string]any{"id": key, "data": data}); err != nil {
		return "", err
	}
	return " (berichtigt, vorher " + fmtNum(before) + ")", nil
}

func (m *Module) installedPoint(ctx context.Context, cc, eq, day string) (string, error) {
	return m.one(ctx, "SELECT point_id FROM techobj__installation WHERE company_code = ? AND equipment_id = ? AND valid_from <= ? AND valid_to >= ?", cc, eq, day, day)
}

// registerText: „Arbeit 12.345,0 kWh“.
func (m *Module) registerText(ctx context.Context, cc, eq, reg string, v float64) string {
	res, err := m.db.Query(ctx, `SELECT COALESCE(g.designation, g.register_code), COALESCE(g.decimals, 0), COALESCE(NULLIF(u.symbol, ''), u.name, g.unit, '') FROM techobj__register g
		LEFT JOIN techobj__unit u ON u.company_code = g.company_code AND u.code = g.unit
		WHERE g.company_code = ? AND g.equipment_id = ? AND g.register_code = ?`, cc, eq, reg)
	if err != nil || len(res.Rows) == 0 {
		return reg + " " + fmtNum(v)
	}
	r := res.Rows[0]
	return strings.TrimSpace(crud.Str(r[0]) + " " + numberDE(v, int(toInt(r[1]))) + " " + crud.Str(r[2]))
}

// appFollowUpAction: Eingang aus der App, Spalte Verbleib – letzte Ablesung des Geräts aus der App.
func (m *Module) appFollowUpAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		CompanyCode string `json:"company_code"`
		ObjectID    string `json:"object_id"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	empty := sdk.Response{Payload: map[string]any{}}
	if in.CompanyCode == "" || in.ObjectID == "" {
		return empty, nil
	}
	if ok, err := sdk.CheckAccess(ctx, "TechObject", "read", in.CompanyCode); err != nil || !ok {
		return empty, err
	}
	// getauscht: der Nachfolger im selben Messpunkt sagt mehr als der alte Stand
	next, err := m.db.Query(ctx, `SELECT n.equipment_id, n.valid_from FROM techobj__installation o
		JOIN techobj__installation n ON n.company_code = o.company_code AND n.point_id = o.point_id AND n.valid_from > o.valid_to
		WHERE o.company_code = ? AND o.equipment_id = ? ORDER BY n.valid_from LIMIT 1`, in.CompanyCode, in.ObjectID)
	if err != nil {
		return empty, err
	}
	if len(next.Rows) > 0 {
		return sdk.Response{Payload: map[string]any{"text": fmt.Sprintf("%s am %s getauscht gegen %s", in.ObjectID, germanDate(date(next.Rows[0][1])), crud.Str(next.Rows[0][0])),
			"tone": metamodel.ToneSuccess}}, nil
	}
	res, err := m.db.Query(ctx, `SELECT e.designation, r.read_on, COALESCE(s.name, r.status, ''), COALESCE(r.reported_on, ''), COALESCE(s.is_rejected, ?)
		FROM techobj__equipment e JOIN techobj__reading r ON r.company_code = e.company_code AND r.equipment_id = e.equipment_id AND r.source = ?
		LEFT JOIN techobj__reading_status s ON s.company_code = r.company_code AND s.code = r.status
		WHERE e.company_code = ? AND e.equipment_id = ? ORDER BY r.read_on DESC LIMIT 1`, false, appSource, in.CompanyCode, in.ObjectID)
	if err != nil || len(res.Rows) == 0 {
		return empty, err
	}
	r := res.Rows[0]
	text := fmt.Sprintf("%s %s: zuletzt %s (%s)", in.ObjectID, crud.Str(r[0]), germanDate(date(r[1])), crud.Str(r[2]))
	tone := metamodel.ToneSuccess
	if crud.AsBool(r[4]) {
		tone = metamodel.ToneMuted
	}
	if d := date(r[3]); d != "" {
		text += ", gemeldet am " + germanDate(d)
	}
	return sdk.Response{Payload: map[string]any{"text": text, "tone": tone}}, nil
}

// --- Dokumentart der Fotos -------------------------------------------------------------------

// ensureDmsObjects: Das DMS nimmt Bezüge nur auf Objects an, die es kennt – Ablesung und
// Messpunkt bei der Kategorie der Dokumentart anmelden, falls noch nicht geschehen.
func (m *Module) ensureDmsObjects(ctx context.Context, docType string) error {
	if docType == "" {
		return nil
	}
	resp, err := m.services.Call(ctx, "DmsDocType", "get", map[string]any{"id": docType})
	if err != nil {
		if errors.Is(err, sdk.ErrUnimplemented) || errors.Is(err, sdk.ErrUnavailable) {
			return nil // ohne DMS nichts anzumelden
		}
		if errors.Is(err, sdk.ErrNotFound) {
			return crud.Invalid("Dokumentart %s gibt es nicht", docType)
		}
		return err
	}
	var dt struct {
		Category string `json:"category"`
	}
	_ = sdk.Decode(resp.Payload, &dt)
	if dt.Category == "" {
		return nil
	}
	for i, o := range []struct{ object, label, title string }{{"MeterPoint", "Messpunkt", "designation"}, {readingObject, "Ablesung", ""}} {
		resp, err := m.services.Call(ctx, "DmsCategoryObject", "list", map[string]any{"query": map[string]any{"object": o.object}})
		if err != nil {
			return err
		}
		var list struct {
			Items []map[string]any `json:"items"`
		}
		_ = sdk.Decode(resp.Payload, &list)
		if len(list.Items) > 0 {
			continue
		}
		if _, err := m.services.Call(ctx, "DmsCategoryObject", "create", map[string]any{"data": map[string]any{"category": dt.Category, "object": o.object,
			"label": o.label, "list_action": "list", "title_field": o.title, "can_create": false, "sort_order": 60 + 10*i}}); err != nil {
			return fmt.Errorf("%s im DMS anmelden (Dokumentkategorie %s): %w", o.label, dt.Category, err)
		}
	}
	return nil
}
