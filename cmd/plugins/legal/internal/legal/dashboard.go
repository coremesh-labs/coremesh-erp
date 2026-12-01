package legal

import (
	"context"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"

	"github.com/coremesh-labs/coremesh-erp/pkg/dashkit"
)

// Dashboard: je Beschlusssammlung Entwürfe (noch einzutragen), eingetragene und angefochtene
// Beschlüsse; dazu die Beschlussvorschläge in Arbeit und die abstimmungsreifen.

const dashboardObject = "LegalDashboard"

// dashboardTexts: Beschriftungen des Dashboards (Übersetzungsschlüssel → deutscher Text).
var dashboardTexts = map[string]string{
	Name + ".dashboard.drafts":         "Entwürfe, noch einzutragen",
	Name + ".dashboard.entered":        "eingetragen",
	Name + ".dashboard.challenged":     "angefochten",
	Name + ".dashboard.proposals":      "Beschlussvorschläge",
	Name + ".dashboard.proposal_open":  "in Arbeit",
	Name + ".dashboard.proposal_ready": "abstimmungsreif",
	Name + ".dashboard.sum_proposals":  "Beschlussvorschläge in Arbeit",
}

var dashboardSpec = dashkit.Spec{Module: Name, Texts: dashboardTexts, Object: resolutionObject, AccessObject: collectionObject, GroupParam: "collection_id", Icon: "icon-book",
	Figures: []dashkit.Figure{
		{Key: "drafts", Tone: metamodel.ToneAttention, Query: map[string]string{"status_kind": kindDraft}},
		{Key: "entered", Query: map[string]string{"status_kind": kindValid + "," + kindChallenged + "," + kindVoid + "," + kindDone}},
		{Key: "challenged", Tone: metamodel.ToneDanger, Query: map[string]string{"status_kind": kindChallenged}},
	}}

func (m *Module) dashboardAction(ctx context.Context, _ sdk.Request) (sdk.Response, error) {
	colls, err := m.db.Query(ctx, `SELECT company_code, collection_id, designation FROM legal__collection WHERE is_active = ?`, true)
	if err != nil {
		return sdk.Response{}, err
	}
	var rows []dashkit.Row
	for _, r := range colls.Rows {
		rows = append(rows, dashkit.Row{CC: crud.Str(r[0]), Group: crud.Str(r[1]), GroupName: crud.Str(r[2])})
	}
	res, err := m.db.Query(ctx, `SELECT r.company_code, r.collection_id, COALESCE(MAX(c.designation), ''), s.kind, COUNT(*)
		FROM legal__resolution r JOIN legal__resolution_status s ON s.company_code = r.company_code AND s.code = r.status
		LEFT JOIN legal__collection c ON c.company_code = r.company_code AND c.collection_id = r.collection_id
		GROUP BY 1, 2, 4`)
	if err != nil {
		return sdk.Response{}, err
	}
	for _, r := range res.Rows {
		var figures []string
		switch crud.Str(r[3]) {
		case kindDraft:
			figures = []string{"drafts"}
		case kindChallenged:
			figures = []string{"entered", "challenged"}
		default:
			figures = []string{"entered"}
		}
		rows = append(rows, dashkit.Row{CC: crud.Str(r[0]), Group: crud.Str(r[1]), GroupName: crud.Str(r[2]), Figures: figures, N: toInt(r[4])})
	}
	out, err := dashboardSpec.Build(ctx, rows)
	if err != nil {
		return sdk.Response{}, err
	}
	// Beschlussvorschläge
	pres, err := m.db.Query(ctx, `SELECT p.company_code, s.kind, COUNT(*) FROM legal__proposal p
		JOIN legal__proposal_status s ON s.company_code = p.company_code AND s.code = p.status GROUP BY 1, 2`)
	if err != nil {
		return sdk.Response{}, err
	}
	acc := dashkit.NewAccess(ctx)
	n := map[string]int64{}
	for _, r := range pres.Rows {
		if acc.Read(collectionObject, crud.Str(r[0])) {
			n[crud.Str(r[1])] += toInt(r[2])
		}
	}
	if acc.Err != nil {
		return sdk.Response{}, acc.Err
	}
	s := dashboardSpec
	title, titleKey := s.Label("proposals")
	q := func(kind string) map[string]string { return map[string]string{"status_kind": kind} }
	out.Tiles = append(out.Tiles, metamodel.DashboardTile{Key: "_proposals", Title: title, TitleKey: titleKey, Icon: "icon-edit", Object: proposalObject,
		Figures: []metamodel.DashboardFigure{
			s.NewFigure("proposal_open", n[propOpen], metamodel.ToneAttention, proposalObject, q(propOpen)),
			s.NewFigure("proposal_ready", n[propReady], metamodel.ToneInfo, proposalObject, q(propReady))}})
	out.Summary = append(out.Summary, s.NewFigure("sum_proposals", n[propOpen], metamodel.ToneAttention, proposalObject, q(propOpen)))
	return sdk.Response{Payload: out}, nil
}
