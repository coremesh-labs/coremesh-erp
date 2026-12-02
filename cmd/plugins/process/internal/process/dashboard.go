package process

import (
	"context"
	"sort"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Dashboard (seit 0.18.0): Status der Vorgänge für die Startseite und die Übersicht
// des Moduls. Gezählt werden nicht abgeschlossene Vorgänge der Buchungskreise, die der
// Benutzer lesen darf – nach der Art des Status (offen, wartet), fällig (nächste Frist
// heute oder früher) und mit neuem Eingang. Die Übersicht hat eine Kachel je Vorgangsart.
//
// Die Zahlen führen in die Vorgangsliste: Filter status_kind (Art des Status) und due.

const (
	dashboardObject = "ProcessDashboard"

	dueNow = "DUE" // Filter due: nächste Frist heute oder früher, nicht abgeschlossen
)

var dueOptions = []metamodel.Option{{Value: dueNow, Label: "fällig (Frist heute oder früher)"}}

// dashboardTexts: Beschriftungen des Dashboards (Übersetzungsschlüssel → deutscher Text).
var dashboardTexts = map[string]string{
	Name + ".dashboard.open":     "offen",
	Name + ".dashboard.waiting":  "wartet",
	Name + ".dashboard.due":      "fällig",
	Name + ".dashboard.reaction": "neuer Eingang",
	// seit 0.19.0: Meldungen aus der App (Anliegen der Teilnehmer)
	Name + ".dashboard.reports":          "Meldungen aus der App",
	Name + ".dashboard.report_new":       "neu – noch kein Vorgang",
	Name + ".dashboard.report_assigned":  "im Vorgang",
	Name + ".dashboard.report_done":      "erledigt",
	Name + ".dashboard.report_discarded": "verworfen",
	Name + ".dashboard.sum_report_new":   "Meldungen aus der App neu",
}

func dashFigure(key string, n int64, tone string, query map[string]string) metamodel.DashboardFigure {
	k := Name + ".dashboard." + key
	return metamodel.DashboardFigure{Label: dashboardTexts[k], LabelKey: k, Count: n, Tone: tone, Object: processObject, Query: query}
}

// statusKindFilter: Filter status_kind – eine oder mehrere Arten des Status (Komma).
func statusKindFilter(v any) (string, []any) {
	kinds := splitCodes(crud.Str(v))
	if len(kinds) == 0 {
		return "1 = 1", nil
	}
	return "status IN (SELECT s.code FROM process__status s WHERE s.company_code = process__process.company_code AND s.kind IN (" +
		marks(len(kinds)) + "))", anys(kinds)
}

// dueFilter: Filter due – nicht abgeschlossene Vorgänge, deren nächste Frist erreicht ist.
func (m *Module) dueFilter(_ context.Context, v any) (string, []any, error) {
	if trimUpper(v) != dueNow {
		return "", nil, crud.Invalid("Filter Frist: %s unbekannt", crud.Str(v))
	}
	return "next_due IS NOT NULL AND next_due <= ? AND status IN (SELECT s.code FROM process__status s WHERE s.company_code = process__process.company_code AND s.kind <> ?)",
		[]any{m.today(), kindClosed}, nil
}

// dashCount: Zahlen einer Vorgangsart.
type dashCount struct {
	code, name                  string
	sort                        int64
	open, waiting, due, reacted int64
}

func (m *Module) dashboardAction(ctx context.Context, _ sdk.Request) (sdk.Response, error) {
	res, err := m.db.Query(ctx, `SELECT p.company_code, p.process_type, COALESCE(t.name, p.process_type), COALESCE(t.sort_order, 0), s.kind,
			CASE WHEN p.next_due IS NOT NULL AND p.next_due <= ? THEN 1 ELSE 0 END,
			CASE WHEN p.reaction_new = ? THEN 1 ELSE 0 END, COUNT(*)
		FROM process__process p
		JOIN process__status s ON s.company_code = p.company_code AND s.code = p.status
		LEFT JOIN process__type t ON t.company_code = p.company_code AND t.code = p.process_type
		WHERE s.kind <> ?
		GROUP BY 1, 2, 3, 4, 5, 6, 7`, m.today(), true, kindClosed)
	if err != nil {
		return sdk.Response{}, err
	}
	allowed := map[string]bool{}
	types := map[string]*dashCount{}
	var total dashCount
	for _, r := range res.Rows {
		cc := crud.Str(r[0])
		ok, seen := allowed[cc]
		if !seen {
			ok, err = sdk.CheckAccess(ctx, processObject, "read", cc)
			if err != nil {
				return sdk.Response{}, err
			}
			allowed[cc] = ok
		}
		if !ok {
			continue
		}
		code, n := crud.Str(r[1]), int64(toInt(r[7]))
		c := types[code]
		if c == nil {
			c = &dashCount{code: code, name: crud.Str(r[2]), sort: int64(toInt(r[3]))}
			types[code] = c
		}
		for _, d := range []*dashCount{c, &total} {
			if crud.Str(r[4]) == kindWaiting {
				d.waiting += n
			} else {
				d.open += n
			}
			if toInt(r[5]) == 1 {
				d.due += n
			}
			if toInt(r[6]) == 1 {
				d.reacted += n
			}
		}
	}
	figures := func(c dashCount, typ string) []metamodel.DashboardFigure {
		q := func(kv ...string) map[string]string {
			out := map[string]string{}
			if typ != "" {
				out["process_type"] = typ
			}
			for i := 0; i+1 < len(kv); i += 2 {
				out[kv[i]] = kv[i+1]
			}
			return out
		}
		news := dashFigure("reaction", c.reacted, metamodel.ToneAttention, q("reaction_new", "true", "status_kind", kindOpen+","+kindWaiting))
		news.First = typ == "" // auf den Kacheln der Personen ganz vorn
		return []metamodel.DashboardFigure{
			news,
			dashFigure("open", c.open, "", q("status_kind", kindOpen)),
			dashFigure("waiting", c.waiting, "", q("status_kind", kindWaiting)),
			dashFigure("due", c.due, metamodel.ToneDanger, q("due", dueNow)),
		}
	}
	out := metamodel.DashboardResponse{Summary: figures(total, "")}
	list := make([]*dashCount, 0, len(types))
	for _, c := range types {
		list = append(list, c)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].sort != list[j].sort {
			return list[i].sort < list[j].sort
		}
		return strings.ToLower(list[i].name) < strings.ToLower(list[j].name)
	})
	for _, c := range list {
		out.Tiles = append(out.Tiles, metamodel.DashboardTile{Key: c.code, Title: c.name, Icon: "icon-inbox", Object: processObject,
			Query: map[string]string{"process_type": c.code, "status_kind": kindOpen + "," + kindWaiting}, Figures: figures(*c, c.code)})
	}
	// Meldungen aus der App (seit 0.19.0): was aus den Anliegen der Teilnehmer geworden ist
	rres, err := m.db.Query(ctx, `SELECT company_code, status, COUNT(*) FROM process__report GROUP BY 1, 2`)
	if err != nil {
		return sdk.Response{}, err
	}
	reports := map[string]int64{}
	for _, r := range rres.Rows {
		if allowed[crud.Str(r[0])] {
			reports[crud.Str(r[1])] += int64(toInt(r[2]))
		} else if _, seen := allowed[crud.Str(r[0])]; !seen {
			ok, err := sdk.CheckAccess(ctx, processObject, "read", crud.Str(r[0]))
			if err != nil {
				return sdk.Response{}, err
			}
			if allowed[crud.Str(r[0])] = ok; ok {
				reports[crud.Str(r[1])] += int64(toInt(r[2]))
			}
		}
	}
	rf := func(key, status, tone string) metamodel.DashboardFigure {
		f := dashFigure(key, reports[status], tone, map[string]string{"status": status})
		f.Object = reportObject
		return f
	}
	out.Tiles = append(out.Tiles, metamodel.DashboardTile{Key: "_reports", Title: dashboardTexts[Name+".dashboard.reports"], TitleKey: Name + ".dashboard.reports",
		Icon: "icon-message-circle", Object: reportObject,
		Figures: []metamodel.DashboardFigure{rf("report_new", reportNew, metamodel.ToneAttention), rf("report_assigned", reportAssigned, ""), rf("report_done", reportDone, ""), rf("report_discarded", reportDiscarded, "")}})
	out.Summary = append(out.Summary, rf("sum_report_new", reportNew, metamodel.ToneAttention))
	return sdk.Response{Payload: out}, nil
}
