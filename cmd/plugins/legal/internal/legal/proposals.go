package legal

import (
	"context"
	"fmt"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Beschlussvorschläge: eine Idee systematisch aufbauen – Anlass, Ziel, Entwurf des
// Wortlauts, Begründung, Kosten und Finanzierung, erforderliche Mehrheit, offene Punkte.
// „Als Beschluss übernehmen …“ legt daraus einen Beschluss im Entwurf an (Gegenstand,
// Wortlaut, Mehrheit, Rechtsquellen) und setzt den Vorschlag auf den ersten Status der Art „übernommen“.

func (m *Module) proposal() *crud.Entity {
	const gBuild, gPlan = "Ausarbeitung", "Planung"
	return &crud.Entity{
		Object: proposalObject, Title: "Beschlussvorschläge", Icon: "icon-edit", Table: "legal__proposal", Section: secCollection,
		Keys: []string{"company_code", "collection_id", "proposal_no"}, Order: "company_code, collection_id, proposal_no DESC", TitleField: "title",
		Filters:    []string{"company_code", "collection_id", "status", "meeting_no", "status_kind"},
		FilterExpr: map[string]func(any) (string, []any){"status_kind": proposalKindFilter},
		Search:     []string{"title", "occasion", "draft_text"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Immutable: true, Lookup: lookupCC},
			{Key: "collection_id", Label: "Beschlusssammlung", Short: "Sammlung", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCollection},
			{Key: "proposal_no", Label: "Nummer", Short: "Nr.", Type: tNum, Listable: true, ReadOnly: true},
			{Key: "title", Label: "Thema", Type: tText, Required: true, Listable: true, Wide: true, Help: "Worum es geht, in einem Satz."},
			{Key: "status", Label: "Status", Type: tText, Listable: true, Lookup: catalogLookup("LegalProposalStatus"), Help: "Leer beim Anlegen = erster Status „in Arbeit“."},
			{Key: "occasion", Label: "1. Anlass", Type: tMD, Wide: true, Group: gBuild,
				Help: "Was ist das Problem oder der Anlass? Was ist bisher geschehen?"},
			{Key: "goal", Label: "2. Ziel", Type: tMD, Wide: true, Group: gBuild,
				Help: "Was soll nach dem Beschluss anders sein? Woran erkennt man, dass es erreicht ist?"},
			{Key: "draft_text", Label: "3. Entwurf des Wortlauts", Short: "Wortlaut", Type: tArea, Wide: true, Group: gBuild,
				Help: "Der Beschluss, wie er verkündet werden soll: bestimmt, vollständig, aus sich heraus verständlich (wer, was, bis wann, zu welchen Kosten)."},
			{Key: "reasoning", Label: "4. Begründung", Type: tMD, Wide: true, Group: gBuild, Help: "Warum dieser Weg; Alternativen und warum sie ausscheiden."},
			{Key: "costs", Label: "5. Kosten und Finanzierung", Short: "Kosten", Type: tMD, Wide: true, Group: gBuild,
				Help: "Betrag bzw. Obergrenze, Angebote, Finanzierung (Rücklage, Sonderumlage), Verteilung auf die Eigentümer."},
			{Key: "majority", Label: "6. Erforderliche Mehrheit", Short: "Mehrheit", Type: tText, Group: gBuild, Lookup: catalogLookup("LegalMajority")},
			{Key: "open_points", Label: "7. Offene Punkte", Type: tMD, Wide: true, Group: gBuild, Help: "Was noch zu klären ist, bevor der Antrag abstimmungsreif ist."},
			{Key: "meeting_no", Label: "Geplant für Versammlung", Short: "Versammlung", Type: tText, Listable: true, Group: gPlan, Lookup: lookupMeeting},
			{Key: "resolution_no", Label: "Übernommen als Beschluss (interne Nummer)", Short: "Beschluss", Type: tNum, Listable: true, ReadOnly: true, Group: gPlan},
			{Key: "note", Label: "Bemerkung", Type: tArea, Group: gPlan},
			{Key: "changed_at", Label: "Geändert am", Type: tText, ReadOnly: true, Group: gPlan},
			{Key: "changed_by", Label: "Geändert von", Type: tText, ReadOnly: true, Group: gPlan, Lookup: crud.LookupUser},
			{Key: "status_kind", Label: "Art des Status", Type: tSel, Virtual: true, FilterOnly: true, Options: proposalKinds, Help: "Mehrere durch Komma, z. B. OPEN,READY"},
			// Eingaben von „Als Beschluss übernehmen …“
			{Key: "adopt_meeting", Label: "Versammlung", Type: tText, ActionOnly: true, Lookup: lookupMeeting, Help: "Leer = die geplante Versammlung des Vorschlags."},
			{Key: "adopt_date", Label: "Datum des Beschlusses", Type: tDate, ActionOnly: true, Help: "Leer = Datum der Versammlung."},
			{Key: "adopt_kind", Label: "Beschlussart", Type: tText, ActionOnly: true, Lookup: catalogLookup("LegalResolutionKind")},
		},
		Sections: []metamodel.SectionDefinition{
			{Key: "vorschlag", Title: "Beschlussvorschlag", Fields: []string{"collection_id", "proposal_no", "title", "status"}},
			{Key: "ausarbeitung", Title: "Ausarbeitung", Fields: []string{"occasion", "goal", "draft_text", "reasoning", "costs", "majority", "open_points"}},
			{Key: "planung", Title: "Planung", Fields: []string{"meeting_no", "resolution_no", "note", "changed_at", "changed_by"}},
			sourceSection("proposal_no"),
			{Key: "dokumente", Title: "Dokumente", Collapsed: true, Documents: true},
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "adopt", Label: "Als Beschluss übernehmen …", Icon: "icon-check-square", Record: true,
				Fields: []string{"adopt_meeting", "adopt_date", "adopt_kind"}}, Handle: m.adoptAction},
		},
		Access:      access(),
		CheckRecord: checkWrite(proposalObject),
		Prepare: func(ctx context.Context, rec crud.Record) error {
			no, err := m.nextNo(ctx, "legal__proposal", "proposal_no", crud.Str(rec["company_code"]), trimUpper(rec["collection_id"]))
			rec["proposal_no"] = no
			return err
		},
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			cc := crud.Str(rec["company_code"])
			if old == nil {
				rec["collection_id"] = trimUpper(rec["collection_id"])
				if err := m.requireCollection(ctx, cc, crud.Str(rec["collection_id"])); err != nil {
					return err
				}
			}
			if crud.Str(rec["status"]) == "" {
				st, err := m.firstStatus(ctx, "proposal_status", cc, propOpen)
				if err != nil {
					return err
				}
				rec["status"] = st
			}
			rec["status"], rec["majority"] = trimUpper(rec["status"]), nilIfEmpty(trimUpper(rec["majority"]))
			if err := m.requireCatalog(ctx, "proposal_status", "Status", cc, rec["status"]); err != nil {
				return err
			}
			if err := m.requireCatalog(ctx, "majority", "Erforderliche Mehrheit", cc, rec["majority"]); err != nil {
				return err
			}
			if mn := strings.TrimSpace(crud.Str(rec["meeting_no"])); mn != "" && mn != "0" {
				row, err := m.one(ctx, "SELECT 1 FROM legal__meeting WHERE company_code = ? AND collection_id = ? AND meeting_no = ?", cc, rec["collection_id"], toInt(mn))
				if err != nil {
					return err
				}
				if row == nil {
					return crud.Invalid("Versammlung %s gibt es in der Beschlusssammlung %s nicht", mn, crud.Str(rec["collection_id"]))
				}
				rec["meeting_no"] = toInt(mn)
			} else {
				rec["meeting_no"] = nil
			}
			rec["changed_at"], rec["changed_by"] = m.stamp(), nilIfEmpty(userOf(ctx))
			return nil
		},
		Decorate: func(_ context.Context, rec crud.Record) error {
			if toInt(rec["resolution_no"]) != 0 {
				rec["_hidden_actions"] = []any{"adopt"}
			}
			return nil
		},
	}
}

// proposalKindFilter: Filter status_kind der Beschlussvorschläge.
func proposalKindFilter(v any) (string, []any) {
	var args []any
	for _, k := range strings.Split(strings.ToUpper(crud.Str(v)), ",") {
		if k = strings.TrimSpace(k); k != "" {
			args = append(args, k)
		}
	}
	if len(args) == 0 {
		return "1 = 1", nil
	}
	return "status IN (SELECT s.code FROM legal__proposal_status s WHERE s.company_code = legal__proposal.company_code AND s.kind IN (" +
		strings.TrimSuffix(strings.Repeat("?, ", len(args)), ", ") + "))", args
}

// adoptAction: LegalProposal.adopt – aus dem Vorschlag einen Beschluss im Entwurf anlegen.
func (m *Module) adoptAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	pe := m.set.Entity(proposalObject)
	key, err := pe.ParseID(in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	prop, err := pe.Load(ctx, key)
	if err != nil {
		return sdk.Response{}, err
	}
	cc, col := crud.Str(prop["company_code"]), crud.Str(prop["collection_id"])
	if err := requireWrite(ctx, proposalObject, "adopt", cc); err != nil {
		return sdk.Response{}, err
	}
	if toInt(prop["resolution_no"]) != 0 {
		return sdk.Response{}, crud.Invalid("Der Vorschlag ist schon als Beschluss %d übernommen", toInt(prop["resolution_no"]))
	}
	if strings.TrimSpace(crud.Str(prop["draft_text"])) == "" {
		return sdk.Response{}, crud.Invalid("Der Entwurf des Wortlauts fehlt noch (Ausarbeitung, Punkt 3)")
	}
	kind := trimUpper(in.Data["adopt_kind"])
	if kind == "" {
		return sdk.Response{}, crud.Invalid("Beschlussart angeben")
	}
	meeting := strings.TrimSpace(crud.Str(in.Data["adopt_meeting"]))
	if meeting == "" {
		meeting = crud.Str(prop["meeting_no"])
	}
	decided, err := m.firstStatus(ctx, "proposal_status", cc, propDecided)
	if err != nil {
		return sdk.Response{}, err
	}
	// Der Beschluss entsteht über das Fachobjekt (Prüfungen, Nummer) und bekommt dann den Verweis.
	resp, err := m.set.Entity(resolutionObject).Create(ctx, map[string]any{"data": map[string]any{
		"company_code": cc, "collection_id": col, "meeting_no": meeting, "resolution_date": crud.Str(in.Data["adopt_date"]), "kind": kind,
		"title": prop["title"], "text": prop["draft_text"], "majority": prop["majority"]}})
	if err != nil {
		return sdk.Response{}, err
	}
	res, _ := resp.Payload.(crud.Record)
	no := toInt(res["resolution_no"])
	err = m.db.InTx(ctx, nil, func(ctx context.Context) error {
		if _, err := m.db.Exec(ctx, "UPDATE legal__resolution SET proposal_no = ? WHERE company_code = ? AND collection_id = ? AND resolution_no = ?",
			prop["proposal_no"], cc, col, no); err != nil {
			return err
		}
		if err := m.copyLinks(ctx, cc, col, prop["proposal_no"], no); err != nil {
			return err
		}
		_, err := m.db.Exec(ctx, "UPDATE legal__proposal SET resolution_no = ?, status = ?, changed_at = ?, changed_by = ? WHERE company_code = ? AND collection_id = ? AND proposal_no = ?",
			no, decided, m.stamp(), nilIfEmpty(userOf(ctx)), cc, col, prop["proposal_no"])
		return err
	})
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"id": in.ID, "resolution_no": no,
		"message": fmt.Sprintf("Beschluss im Entwurf angelegt (interne Nummer %d) – Stimmverhältnis und Ergebnis ergänzen, dann „Eintragen“.", no),
		"open":    map[string]any{"object": resolutionObject, "id": m.set.Entity(resolutionObject).RecordID(res)}}}, nil
}
