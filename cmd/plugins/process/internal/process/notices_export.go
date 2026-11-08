package process

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Aushänge je Haus für das App-Modul „Aushang“ (seit 0.12.0; Sichtart AUSHANG im Export):
//
//   - Process.exportNotices {id: BuKr|Gebäude, umfang, dokumente} – aushang.json (notices/1):
//     das Haus und seine laufenden bzw. angekündigten Aushänge (am Gebäude oder an seiner
//     Wirtschaftseinheit) mit ihren Dokumenten ("ref":"doc:<id>", der Export setzt den Pfad ein).
//   - Process.noticeDocuments {company_code, key: Gebäude} – Dokumente dieser Aushänge
//     (im DMS mit dem Vorgang verknüpft) als {items} wie DmsDocument.list (Regel der Sichtart).
//
// Deterministisch: kein Erzeugungszeitpunkt; stand = letzte Änderung der Aushänge.

const (
	noticesContentType = "application/vnd.coremesh.notices+json;v=1"
	noticesSchema      = "notices/1"
	noticesFile        = "aushang.json"
)

// noticeBuilding: Bezeichnung, Anschrift und Wirtschaftseinheit des Gebäudes.
func (m *Module) noticeBuilding(ctx context.Context, cc, id string) (map[string]any, string, error) {
	resp, err := m.services.Call(ctx, "Building", "get", map[string]any{"id": cc + "|" + id})
	if err != nil {
		return nil, "", fmt.Errorf("Gebäude %s: %w", id, err)
	}
	var rec map[string]any
	if err := sdk.Decode(resp.Payload, &rec); err != nil {
		return nil, "", err
	}
	g := map[string]any{"id": id, "name": firstNonEmpty(strings.TrimSpace(crud.Str(rec["designation"])), id)}
	a := map[string]any{}
	for k, f := range map[string]string{"strasse": "street", "plz": "zip", "ort": "city"} {
		if v := strings.TrimSpace(crud.Str(rec[f])); v != "" {
			a[k] = v
		}
	}
	if len(a) > 0 {
		g["anschrift"] = a
	}
	return g, strings.TrimSpace(crud.Str(rec["entity_id"])), nil
}

func (m *Module) noticeDay(ctx context.Context) string {
	if d := crud.KeyDate(ctx); len(d) >= 10 {
		return d[:10]
	}
	return m.today()
}

// noticeDocs: im DMS mit dem Vorgang verknüpfte, abgelegte Dokumente (sortiert nach Datum, Nummer).
func (m *Module) noticeDocs(ctx context.Context, cc, process string) ([]map[string]any, error) {
	resp, err := m.services.Call(ctx, "DmsDocument", "list", map[string]any{"query": map[string]any{"company_code": cc, "status": "FILED",
		"ref": processObject + "|" + cc + "|" + process}})
	if err != nil {
		return nil, fmt.Errorf("Dokumente zu %s: %w", process, err)
	}
	var out struct {
		Items []map[string]any `json:"items"`
	}
	if err := sdk.Decode(resp.Payload, &out); err != nil {
		return nil, err
	}
	sort.SliceStable(out.Items, func(i, j int) bool {
		a, b := dateText(out.Items[i]["doc_date"]), dateText(out.Items[j]["doc_date"])
		if a != b {
			return a < b
		}
		return crud.Str(out.Items[i]["id"]) < crud.Str(out.Items[j]["id"])
	})
	return out.Items, nil
}

func (m *Module) exportNoticesAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID        string           `json:"id"`
		Dokumente []map[string]any `json:"dokumente"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, id, ok := strings.Cut(in.ID, "|")
	if !ok || id == "" {
		return sdk.Response{}, crud.Invalid("Gebäude %q: <Buchungskreis>|<Gebäude> erwartet", in.ID)
	}
	if err := m.checkNoticeRead(ctx, cc); err != nil {
		return sdk.Response{}, err
	}
	g, entity, err := m.noticeBuilding(ctx, cc, id)
	if err != nil {
		return sdk.Response{}, err
	}
	items, stand, err := m.noticeItems(ctx, cc, []string{id, entity}, m.noticeDay(ctx))
	if err != nil {
		return sdk.Response{}, err
	}
	known := map[string]map[string]any{} // Dokumente des Datasets
	for _, d := range in.Dokumente {
		if k := crud.Str(d["doc_id"]); k != "" {
			known[k] = d
		}
	}
	for _, x := range items {
		it := x.(map[string]any)
		docs, err := m.noticeDocs(ctx, cc, crud.Str(it["id"]))
		if err != nil {
			return sdk.Response{}, err
		}
		var list []any
		for _, d := range docs {
			did := crud.Str(d["id"])
			if _, ok := known[did]; !ok {
				continue // (noch) nicht im Dataset
			}
			e := map[string]any{"ref": "doc:" + did, "titel": firstNonEmpty(crud.Str(d["title"]), crud.Str(d["file_name"]), did)}
			if dt := dateText(d["doc_date"]); dt != "" {
				e["datum"] = dt
			}
			list = append(list, e)
		}
		if len(list) > 0 {
			it["dokumente"] = list
		}
	}
	if stand == "" {
		stand = "1970-01-01"
	}
	if len(stand) == 10 {
		stand += "T00:00:00Z"
	}
	data := map[string]any{"schema": noticesSchema, "sprache": "de", "gebaeude": g, "aushaenge": items, "stand": stand,
		"quelle": map[string]any{"system": "coremesh", "buchungskreis": map[string]any{"code": cc}}}
	name := crud.Str(g["name"])
	return sdk.Response{Payload: map[string]any{"content_type": noticesContentType, "name": noticesFile, "titel": "Aushänge " + name,
		"datum": stand[:10], "stand": stand, "data": data, "meldungen": noticeMessages(items, name)}}, nil
}

// noticeMessages: je Aushang eine Meldung für Push (seit 0.13.0); der Export schickt nur
// Kennungen, die im letzten Abbild noch nicht vorkamen – also neue Aushänge.
func noticeMessages(items []any, building string) []any {
	out := []any{}
	for _, x := range items {
		it := x.(map[string]any)
		text := building
		if v := crud.Str(it["von"]); v != "" {
			text += " · ab " + germanDate(v)
		}
		if b := crud.Str(it["bis"]); b != "" {
			text += " bis " + germanDate(b)
		}
		out = append(out, map[string]any{"id": crud.Str(it["id"]), "titel": "Neuer Aushang: " + crud.Str(it["titel"]), "text": text})
	}
	return out
}

func germanDate(iso string) string {
	if len(iso) >= 10 && iso[4] == '-' && iso[7] == '-' {
		return iso[8:10] + "." + iso[5:7] + "." + iso[0:4]
	}
	return iso
}

func (m *Module) noticeDocumentsAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		CompanyCode string `json:"company_code"`
		Key         string `json:"key"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc := strings.TrimSpace(in.CompanyCode)
	id := strings.TrimPrefix(strings.TrimSpace(in.Key), cc+"|")
	if err := m.checkNoticeRead(ctx, cc); err != nil {
		return sdk.Response{}, err
	}
	items := []any{}
	if id == "" {
		return sdk.Response{Payload: map[string]any{"items": items}}, nil
	}
	_, entity, err := m.noticeBuilding(ctx, cc, id)
	if err != nil {
		return sdk.Response{}, err
	}
	ns, _, err := m.noticeItems(ctx, cc, []string{id, entity}, m.noticeDay(ctx))
	if err != nil {
		return sdk.Response{}, err
	}
	seen := map[string]bool{}
	for _, x := range ns {
		docs, err := m.noticeDocs(ctx, cc, crud.Str(x.(map[string]any)["id"]))
		if err != nil {
			return sdk.Response{}, err
		}
		for _, d := range docs {
			if k := crud.Str(d["id"]); k != "" && !seen[k] {
				seen[k] = true
				items = append(items, d)
			}
		}
	}
	return sdk.Response{Payload: map[string]any{"items": items}}, nil
}
