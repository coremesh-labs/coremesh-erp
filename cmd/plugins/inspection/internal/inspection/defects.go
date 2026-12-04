package inspection

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// --- Mängel (seit 0.3.0) -----------------------------------------------------------------
//
// Ein Mangel gehört zu einem Raum und meist zu einem Bauteil; ein Bauteil kann mehrere
// haben. Er hat einen Text, eine Verantwortung und eine Frist. Vorschläge dazu kommen aus
// den Katalogen: Textbausteine (nach Mängelkategorie), Verantwortung (Frist in Tagen, im
// Vorgang verfolgen). Text, Verantwortung und Frist bleiben je Mangel änderbar – das
// Protokoll hält fest, was vereinbart wurde, auch wenn sich der Katalog später ändert.

// gap: Stelle im Textbaustein, die vor Ort auszufüllen ist („… Dübellöcher“).
const gap = "…"

// stepBase: Nummern der Schritte zu den Mängeln – hinter den Schritten der Vorgangsart.
const stepBase = 1000

func (m *Module) defect() *crud.Entity {
	e := m.lineEntity("InspectionDefect", "Mängel", "defect", []string{"line_no"}, "company_code, protocol_id, line_no", []crud.Field{
		{Key: "line_no", Label: "Nr.", Type: tNum, ReadOnly: true, Listable: true},
		{Key: "item_line", Label: "Raum und Bauteil im Protokoll", Help: "Füllt Raum und Bauteil. Leer = Raum und Bauteil von Hand eintragen", Short: "Zeile", Type: tNum,
			Lookup: &metamodel.Lookup{Object: "InspectionItem", ValueField: "line_no", LabelFields: []string{"room_name", "component_name"}, Columns: []string{"room_name", "component_name", "description"}, Filters: match()}},
		{Key: "room_name", Label: "Raum", Type: tText, Listable: true},
		{Key: "component_name", Label: "Bauteil / Ausstattung", Short: "Bauteil", Type: tText, Listable: true},
		{Key: "category", Label: "Mängelkategorie", Help: "Leer = aus dem Textbaustein", Short: "Kategorie", Type: tText, Listable: true, Lookup: catalogLookup("InspectionDefectCategory")},
		{Key: "text_code", Label: "Textbaustein", Help: "Füllt Text, Verantwortung und Frist, soweit sie leer sind", Short: "Baustein", Type: tText,
			Lookup: &metamodel.Lookup{Object: "InspectionDefectText", ValueField: "code", LabelFields: []string{"name"}, Columns: []string{"category", "name", "text", "responsible"}, Filters: ccFilter}},
		{Key: "text", Label: "Beschreibung des Mangels", Help: "Leer = Text des Bausteins. Stellen mit „…“ vor dem Abschluss ausfüllen", Short: "Mangel", Type: tArea, Listable: true, Wide: true},
		{Key: "responsible", Label: "Verantwortung", Help: "Leer = laut Textbaustein", Short: "Verantwortung", Type: tText, Listable: true, Lookup: catalogLookup("InspectionResponsible")},
		{Key: "due_on", Label: "Frist", Help: "Leer = Datum des Protokolls und die Tage laut Textbaustein, sonst laut Verantwortung", Short: "Frist", Type: tDate, Listable: true},
		{Key: "photos", Label: "Fotos (Nummern)", Help: "Nummern der Fotos aus der App, durch Komma. Sie stehen so im Protokoll; die Bilder liegen unter „Fotos und Dokumente“", Short: "Fotos", Type: tText},
		{Key: "note", Label: "Interne Bemerkung", Help: "Steht nicht im Protokoll, aber im Vorgang", Short: "Intern", Type: tArea},
	}, m.checkDefect)
	e.Search = []string{"text", "room_name", "component_name"}
	e.Filters = append(e.Filters, "category", "responsible")
	return e
}

type defectText struct {
	category, text, responsible string
	dueDays                     any
}

// defectText: Textbaustein; nil, wenn es ihn nicht gibt.
func (m *Module) defectText(ctx context.Context, cc, code string) (*defectText, error) {
	if code == "" {
		return nil, nil
	}
	res, err := m.db.Query(ctx, "SELECT category, text, COALESCE(responsible, ''), due_days FROM inspection__defect_text WHERE company_code = ? AND code = ?", cc, code)
	if err != nil || len(res.Rows) == 0 {
		return nil, err
	}
	r := res.Rows[0]
	return &defectText{crud.Str(r[0]), crud.Str(r[1]), crud.Str(r[2]), r[3]}, nil
}

func (m *Module) checkDefect(ctx context.Context, rec, old crud.Record) error {
	cc, id := crud.Str(rec["company_code"]), crud.Str(rec["protocol_id"])
	if old == nil {
		n, err := m.nextLine(ctx, "defect", cc, id)
		if err != nil {
			return err
		}
		rec["line_no"] = n
	}
	changed := func(key string) bool { return old == nil || crud.Str(old[key]) != crud.Str(rec[key]) }
	trim := func(key string) string { return strings.TrimSpace(crud.Str(rec[key])) }
	for _, k := range []string{"category", "text_code", "responsible"} {
		rec[k] = nilIfEmpty(trimUpper(rec[k]))
	}
	// Raum und Bauteil aus der Zeile des Protokolls
	if crud.Str(rec["item_line"]) != "" {
		res, err := m.db.Query(ctx, "SELECT room_name, COALESCE(component_name, '') FROM inspection__item WHERE company_code = ? AND protocol_id = ? AND line_no = ?", cc, id, toInt(rec["item_line"]))
		if err != nil {
			return err
		}
		if len(res.Rows) == 0 {
			return crud.Invalid("Zeile %s gibt es unter „Räume und Bauteile“ nicht", crud.Str(rec["item_line"]))
		}
		if changed("item_line") {
			rec["room_name"], rec["component_name"] = crud.Str(res.Rows[0][0]), nilIfEmpty(crud.Str(res.Rows[0][1]))
		}
	}
	if trim("room_name") == "" {
		return crud.Invalid("Raum fehlt")
	}
	// Textbaustein: Vorschläge, soweit noch nichts eingetragen ist. Wird der Baustein
	// gewechselt, weicht ein unveränderter Vorschlag des alten.
	tx, err := m.defectText(ctx, cc, crud.Str(rec["text_code"]))
	if err != nil {
		return err
	}
	if tx == nil && crud.Str(rec["text_code"]) != "" {
		return crud.Invalid("Textbaustein %q gibt es nicht – Einstellungen → Textbausteine für Mängel", crud.Str(rec["text_code"]))
	}
	if old != nil && changed("text_code") && !fromApp(ctx) {
		prev, err := m.defectText(ctx, cc, crud.Str(old["text_code"]))
		if err != nil {
			return err
		}
		if prev != nil {
			if trim("text") == strings.TrimSpace(prev.text) {
				rec["text"] = nil
			}
			if crud.Str(rec["category"]) == prev.category {
				rec["category"] = nil
			}
			if !changed("responsible") && crud.Str(rec["responsible"]) == prev.responsible {
				rec["responsible"] = nil
				if !changed("due_on") {
					rec["due_on"] = nil
				}
			}
		}
	}
	if tx != nil {
		if trim("text") == "" {
			rec["text"] = tx.text
		}
		if crud.Str(rec["category"]) == "" {
			rec["category"] = tx.category
		}
		if crud.Str(rec["responsible"]) == "" && !fromApp(ctx) {
			rec["responsible"] = nilIfEmpty(tx.responsible)
		}
	}
	if trim("text") == "" {
		return crud.Invalid("Beschreibung oder Textbaustein fehlt")
	}
	rec["text"] = trim("text")
	if c := crud.Str(rec["category"]); c != "" {
		if ok, err := m.exists(ctx, "defect_category", cc, c); err != nil {
			return err
		} else if !ok {
			return crud.Invalid("Mängelkategorie %q gibt es nicht – Einstellungen → Mängelkategorien", c)
		}
	}
	var days any
	if r := crud.Str(rec["responsible"]); r != "" {
		res, err := m.db.Query(ctx, "SELECT due_days FROM inspection__responsible WHERE company_code = ? AND code = ?", cc, r)
		if err != nil {
			return err
		}
		if len(res.Rows) == 0 {
			return crud.Invalid("Verantwortung %q gibt es nicht – Einstellungen → Verantwortung", r)
		}
		days = res.Rows[0][0]
		// die Tage des Bausteins gelten für seine eigene Verantwortung
		if tx != nil && tx.dueDays != nil && tx.responsible == r {
			days = tx.dueDays
		}
	}
	day, err := m.one(ctx, "SELECT protocol_date FROM inspection__protocol WHERE company_code = ? AND protocol_id = ?", cc, id)
	if err != nil {
		return err
	}
	day = date(day)
	due := trim("due_on")
	if due == "" && days != nil && !fromApp(ctx) && (old == nil || changed("responsible") || changed("text_code")) {
		if t, err := time.Parse("2006-01-02", day); err == nil {
			due = t.AddDate(0, 0, int(toInt(days))).Format("2006-01-02")
		}
	}
	if due != "" {
		if due, err = crud.ParseDate(due); err != nil {
			return err
		}
		if due < day {
			return crud.Invalid("Frist %s liegt vor dem Datum des Protokolls (%s)", germanDate(due), germanDate(day))
		}
	}
	rec["due_on"] = nilIfEmpty(due)
	return nil
}

// defectRow: Mangel für Druck und Vorgang.
type defectRow struct {
	no                                                               int
	room, component, condition, text, responsible, due, note, photos string
	track                                                            bool // im Vorgang verfolgen
}

func (d defectRow) place() string {
	if d.component != "" {
		return d.room + ", " + d.component
	}
	return d.room
}

// line: „Flur, Türen: beschädigt / defekt – Schloss klemmt (Vermieter, bis 30.01.2027)“.
func (d defectRow) line() string {
	what := d.text
	if d.condition != "" {
		what = strings.TrimSuffix(d.condition+" – "+d.text, " – ")
	}
	s := d.place() + ": " + what
	if d.photos != "" {
		s += " [Foto " + d.photos + "]"
	}
	var who []string
	if d.responsible != "" {
		who = append(who, d.responsible)
	}
	if d.due != "" {
		who = append(who, "bis "+germanDate(d.due))
	}
	if len(who) > 0 {
		s += " (" + strings.Join(who, ", ") + ")"
	}
	return s
}

// defectRows: erfasste Mängel; dazu Bauteile mit einem Zustand „Mangel“, zu denen keiner
// erfasst ist – sie gehen ohne Verantwortung und Frist mit.
func (m *Module) defectRows(ctx context.Context, p *protocolRec) ([]defectRow, error) {
	res, err := m.db.Query(ctx, `SELECT d.room_name, COALESCE(d.component_name, ''), d.text, COALESCE(r.name, d.responsible, ''), COALESCE(d.due_on, ''), COALESCE(d.note, ''),
		COALESCE(r.with_process, ?), d.item_line, COALESCE(d.photos, '') FROM inspection__defect d
		LEFT JOIN inspection__responsible r ON r.company_code = d.company_code AND r.code = d.responsible
		WHERE d.company_code = ? AND d.protocol_id = ? ORDER BY d.line_no`, true, p.cc, p.id)
	if err != nil {
		return nil, err
	}
	var out []defectRow
	covered := map[int64]bool{}
	for _, r := range res.Rows {
		out = append(out, defectRow{no: len(out) + 1, room: crud.Str(r[0]), component: crud.Str(r[1]), text: crud.Str(r[2]),
			responsible: crud.Str(r[3]), due: date(r[4]), note: crud.Str(r[5]), track: crud.AsBool(r[6]), photos: crud.Str(r[8])})
		if r[7] != nil {
			covered[toInt(r[7])] = true
		}
	}
	items, err := m.db.Query(ctx, `SELECT i.line_no, i.room_name, COALESCE(i.component_name, ''), COALESCE(c.name, ''), COALESCE(i.remark, ''), COALESCE(i.photos, '')
		FROM inspection__item i LEFT JOIN inspection__condition c ON c.company_code = i.company_code AND c.code = i.condition
		WHERE i.company_code = ? AND i.protocol_id = ? AND i.is_defect = ? ORDER BY i.sort_order, i.line_no`, p.cc, p.id, true)
	if err != nil {
		return nil, err
	}
	for _, r := range items.Rows {
		if !covered[toInt(r[0])] {
			out = append(out, defectRow{no: len(out) + 1, room: crud.Str(r[1]), component: crud.Str(r[2]), condition: crud.Str(r[3]), text: crud.Str(r[4]), photos: crud.Str(r[5]), track: true})
		}
	}
	return out, nil
}

// defectProcess: Vorgang zu den Mängeln, die verfolgt werden – je Mangel ein Schritt mit
// Frist und Verantwortung. Die Nummer steht sofort am Protokoll: ein zweiter Abschluss legt
// keinen weiteren Vorgang an.
func (m *Module) defectProcess(ctx context.Context, p *protocolRec, t *protocolType, rows []defectRow) (string, error) {
	var track []defectRow
	lines := []string{}
	for _, d := range rows {
		if d.track {
			track = append(track, d)
			lines = append(lines, fmt.Sprintf("%d. %s", d.no, d.line()))
		}
	}
	if len(track) == 0 {
		return "", nil
	}
	resp, err := m.services.Call(ctx, "Process", "create", map[string]any{"data": map[string]any{"company_code": p.cc, "process_type": t.defectType,
		"subject":     fmt.Sprintf("Mängel aus %s %s", t.name, p.id),
		"description": "Mängel laut " + t.name + " " + p.id + " vom " + germanDate(p.day) + ":\n" + strings.Join(lines, "\n"),
		"object_id":   p.object, "contract_id": nilIfEmpty(p.contract), "partner_id": nilIfEmpty(p.partner), "event_date": p.day}})
	if err != nil {
		return "", crud.Invalid("Vorgang zu den Mängeln: %v", err)
	}
	var pr struct {
		ID string `json:"process_id"`
	}
	_ = sdk.Decode(resp.Payload, &pr)
	if _, err := m.db.Exec(ctx, "UPDATE inspection__protocol SET process_id = ? WHERE company_code = ? AND protocol_id = ?", nilIfEmpty(pr.ID), p.cc, p.id); err != nil {
		return "", err
	}
	p.process = pr.ID
	done := fmt.Sprintf("%d Mängel als Vorgang %s", len(track), pr.ID)
	for _, d := range track {
		if _, err := m.services.Call(ctx, "ProcessStep", "create", map[string]any{"data": map[string]any{"company_code": p.cc, "process_id": pr.ID, "step_no": stepBase + d.no*10,
			"name": short(fmt.Sprintf("Mangel %d: %s", d.no, d.place()+" – "+strings.TrimSpace(d.condition+" "+d.text)), 160), "due_date": nilIfEmpty(d.due),
			"role_hint": nilIfEmpty(d.responsible), "note": nilIfEmpty(d.note), "required": true}}); err != nil {
			// der Vorgang steht mit allen Mängeln in der Beschreibung; fehlende Schritte von Hand
			return done + fmt.Sprintf(" (Schritt zu Mangel %d nicht angelegt: %v)", d.no, err), nil
		}
	}
	return done, nil
}

// short: auf n Zeichen gekürzt.
func short(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// openGaps: Mängel, in deren Text noch eine Lücke „…“ steht.
func openGaps(rows []defectRow) []string {
	var out []string
	for _, d := range rows {
		if strings.Contains(d.text, gap) {
			out = append(out, fmt.Sprintf("Mangel %d (%s)", d.no, d.place()))
		}
	}
	return out
}
