package process

import (
	"context"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Aushänge (seit 0.7.0; Mieter_Modul_Konzept.txt): Vorgänge einer Vorgangsart mit
// „Aushang in der Mieter-App“ am Gebäude bzw. an der Wirtschaftseinheit. Betreff und
// Beschreibung gehen an die Mieter des Hauses, im Zeitraum „Aushang von/bis“; ein
// abgeschlossener Vorgang zieht den Aushang zurück.
//
//   - Process.notices {company_code, objects: [Gebäude, Wirtschaftseinheit …], date}
//     → {items: [{id, art {code, name}, titel, text, von, bis, betrifft {art, id}}], stand}
//     – Systemaufruf der Immobilienverwaltung für objekt.json (property/1).

// noticeLayouts: Eingabeformen für „Aushang von/bis“; gespeichert wird JJJJ-MM-TTTHH:MM.
var noticeLayouts = []string{"2006-01-02T15:04", "2006-01-02 15:04", "02.01.2006 15:04", "2.1.2006 15:04", "2006-01-02", "02.01.2006", "2.1.2006"}

func parseNoticeTime(v any, endOfDay bool) (any, error) {
	s := strings.TrimSpace(crud.Str(v))
	if s == "" {
		return nil, nil
	}
	if len(s) > 16 && s[10] == 'T' {
		s = s[:16] // Sekunden bzw. Zone weglassen
	}
	for _, l := range noticeLayouts {
		t, err := time.Parse(l, s)
		if err != nil {
			continue
		}
		if !strings.Contains(l, "15") && endOfDay {
			t = t.Add(23*time.Hour + 59*time.Minute)
		}
		return t.Format("2006-01-02T15:04"), nil
	}
	return nil, crud.Invalid("Aushang %q: TT.MM.JJJJ HH:MM erwartet (z. B. 12.11.2026 08:00)", s)
}

// checkNoticeTimes: „Aushang von/bis“ einheitlich speichern; bis nicht vor von.
func checkNoticeTimes(rec crud.Record) error {
	from, err := parseNoticeTime(rec["notice_from"], false)
	if err != nil {
		return err
	}
	to, err := parseNoticeTime(rec["notice_to"], true)
	if err != nil {
		return err
	}
	if from != nil && to != nil && to.(string) < from.(string) {
		return crud.Invalid("Aushang bis (%s) liegt vor Aushang von (%s)", to, from)
	}
	rec["notice_from"], rec["notice_to"] = from, to
	return nil
}

func (m *Module) noticesAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		CompanyCode string   `json:"company_code"`
		Objects     []string `json:"objects"`
		Date        string   `json:"date"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc := strings.TrimSpace(in.CompanyCode)
	if err := m.checkNoticeRead(ctx, cc); err != nil {
		return sdk.Response{}, err
	}
	items, stand, err := m.noticeItems(ctx, cc, in.Objects, in.Date)
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"items": items, "stand": stand}}, nil
}

func (m *Module) checkNoticeRead(ctx context.Context, cc string) error {
	if ok, err := sdk.CheckAccess(ctx, processObject, "read", cc); err != nil || !ok {
		return crud.Invalid("Vorgänge im Buchungskreis %s: keine Berechtigung", cc)
	}
	return nil
}

// noticeItems: laufende und angekündigte Aushänge an den Objekten (Gebäude, Wirtschaftseinheit) am Tag.
func (m *Module) noticeItems(ctx context.Context, cc string, objects []string, day string) ([]any, string, error) {
	var ids []any
	for _, o := range objects {
		if o = strings.TrimSpace(o); o != "" {
			ids = append(ids, o)
		}
	}
	items := []any{}
	if len(ids) == 0 {
		return items, "", nil
	}
	day = strings.TrimSpace(day)
	if day == "" {
		day = m.today()
	}
	ph := strings.TrimSuffix(strings.Repeat("?, ", len(ids)), ", ")
	args := []any{cc, true, kindClosed, day}
	args = append(append(args, ids...), ids...)
	res, err := m.db.Query(ctx, `SELECT p.process_id, p.process_type, t.name, p.subject, COALESCE(p.description, ''), COALESCE(p.notice_from, ''),
		COALESCE(p.notice_to, ''), COALESCE(p.building_id, ''), COALESCE(p.entity_id, ''), COALESCE(p.changed_at, ''), p.opened_on
		FROM process__process p JOIN process__type t ON t.company_code = p.company_code AND t.code = p.process_type
		LEFT JOIN process__status s ON s.company_code = p.company_code AND s.code = p.status
		WHERE p.company_code = ? AND t.tenant_notice = ? AND COALESCE(s.kind, '') <> ? AND (p.notice_to IS NULL OR p.notice_to >= ?)
		AND (p.building_id IN (`+ph+`) OR p.entity_id IN (`+ph+`))
		ORDER BY COALESCE(p.notice_from, ''), p.process_id`, args...)
	if err != nil {
		return nil, "", err
	}
	stand := ""
	for _, r := range res.Rows {
		it := map[string]any{"id": crud.Str(r[0]), "art": map[string]any{"code": crud.Str(r[1]), "name": crud.Str(r[2])},
			"titel": crud.Str(r[3])}
		if s := strings.TrimSpace(crud.Str(r[4])); s != "" {
			it["text"] = s
		}
		if s := crud.Str(r[5]); s != "" {
			it["von"] = s
		}
		if s := crud.Str(r[6]); s != "" {
			it["bis"] = s
		}
		if b := crud.Str(r[7]); b != "" {
			it["betrifft"] = map[string]any{"art": "GEBAEUDE", "id": b}
		} else {
			it["betrifft"] = map[string]any{"art": "WIRTSCHAFTSEINHEIT", "id": crud.Str(r[8])}
		}
		for _, d := range []string{crud.Str(r[9]), dateText(r[10])} {
			if d > stand {
				stand = d
			}
		}
		items = append(items, it)
	}
	return items, stand, nil
}

func dateText(v any) string {
	d, _ := crud.ParseDate(v)
	return d
}
