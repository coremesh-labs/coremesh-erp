package legal

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Kataloge je Buchungskreis. Die Vorschlagswerte (catalogDefaults) entstehen mit
// legal:setup-company bzw. beim Anlegen der ersten Beschlusssammlung, soweit sie fehlen.

var codeRe = regexp.MustCompile(`^[A-Z0-9_]{1,12}$`)

// Arten eines Status – daran hängt das Verhalten, nicht am Schlüssel des Katalogs.
const (
	kindDraft      = "DRAFT"      // Entwurf: änderbar, nicht in der Sammlung
	kindValid      = "VALID"      // eingetragen
	kindChallenged = "CHALLENGED" // angefochten
	kindVoid       = "VOID"       // aufgehoben, ungültig
	kindDone       = "DONE"       // erledigt, überholt

	propOpen    = "OPEN"    // in Arbeit
	propReady   = "READY"   // abstimmungsreif
	propDecided = "DECIDED" // als Beschluss übernommen
	propDropped = "DROPPED" // verworfen
)

var (
	resolutionKinds = []metamodel.Option{
		{Value: kindDraft, Label: "Entwurf (änderbar)", Tone: metamodel.ToneAttention}, {Value: kindValid, Label: "eingetragen", Tone: metamodel.ToneSuccess},
		{Value: kindChallenged, Label: "angefochten", Tone: metamodel.ToneDanger}, {Value: kindVoid, Label: "aufgehoben / ungültig", Tone: metamodel.ToneMuted},
		{Value: kindDone, Label: "erledigt / überholt", Tone: metamodel.ToneMuted}}
	proposalKinds = []metamodel.Option{
		{Value: propOpen, Label: "in Arbeit", Tone: metamodel.ToneAttention}, {Value: propReady, Label: "abstimmungsreif", Tone: metamodel.ToneInfo},
		{Value: propDecided, Label: "als Beschluss übernommen", Tone: metamodel.ToneSuccess}, {Value: propDropped, Label: "verworfen", Tone: metamodel.ToneMuted}}
)

func (m *Module) catalogEntities() []*crud.Entity {
	out := make([]*crud.Entity, 0, len(catalogTables))
	for _, c := range catalogTables {
		out = append(out, m.catalogEntity(c))
	}
	return out
}

func (m *Module) catalogEntity(c catalogTable) *crud.Entity {
	fields := []crud.Field{
		{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
		{Key: "code", Label: "Schlüssel", Type: tText, Required: true, Listable: true, Immutable: true},
		{Key: "name", Label: "Bezeichnung", Type: tText, Required: true, Listable: true},
	}
	var kinds []metamodel.Option
	switch c.Table {
	case "resolution_status":
		kinds = resolutionKinds
		fields = append(fields, crud.Field{Key: "kind", Label: "Art", Type: tSel, Required: true, Listable: true, Options: resolutionKinds,
			Help: "Bestimmt das Verhalten: Ein Entwurf ist änderbar; alle anderen Arten gelten als eingetragen (unveränderlich, nur Berichtigung und Vermerk)."})
	case "proposal_status":
		kinds = proposalKinds
		fields = append(fields, crud.Field{Key: "kind", Label: "Art", Type: tSel, Required: true, Listable: true, Options: proposalKinds,
			Help: "„Als Beschluss übernehmen …“ setzt den ersten Status der Art „als Beschluss übernommen“."})
	case "result":
		fields = append(fields, crud.Field{Key: "accepted", Label: "Beschluss zustande gekommen", Short: "Angenommen", Type: tBool, Listable: true})
	case "source_kind":
		fields = append(fields,
			crud.Field{Key: "is_decision", Label: "Gerichtliche Entscheidung", Short: "Entscheidung", Type: tBool, Listable: true,
				Help: "Die Maske fragt dann nach Gericht, Datum und Aktenzeichen."},
			crud.Field{Key: "max_text", Label: "Höchste Länge des Wortlauts (Zeichen)", Short: "Max. Zeichen", Type: tNum, Listable: true,
				Help: "Für urheberrechtlich geschützte Texte, aus denen nur kurz zitiert wird. 0 = beliebig."})
	}
	fields = append(fields,
		crud.Field{Key: "sort_order", Label: "Reihenfolge", Type: tNum},
		crud.Field{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true})
	return &crud.Entity{
		Object: c.Object, Customizing: true, Title: c.Title, Icon: "icon-tag", Table: "legal__" + c.Table, Section: secSettings,
		Keys: []string{"company_code", "code"}, Order: "company_code, sort_order, code", StatusField: "is_active", TitleField: "name",
		Filters: []string{"company_code"}, Search: []string{"code", "name"},
		Fields:      fields,
		Access:      &crud.Access{Records: true, CompanyCode: "company_code"},
		CheckRecord: checkWrite(c.Object),
		Validate: func(_ context.Context, rec, old crud.Record) error {
			if old == nil {
				rec["code"] = trimUpper(rec["code"])
				if !codeRe.MatchString(crud.Str(rec["code"])) {
					return crud.Invalid("Schlüssel %q: A–Z, 0–9, _ (höchstens 12 Zeichen)", crud.Str(rec["code"]))
				}
			}
			if kinds != nil {
				k := trimUpper(rec["kind"])
				ok := false
				for _, o := range kinds {
					ok = ok || o.Value == k
				}
				if !ok {
					return crud.Invalid("Art %q unbekannt", crud.Str(rec["kind"]))
				}
				rec["kind"] = k
			}
			return nil
		},
	}
}

// catalogName: Bezeichnung eines Katalogeintrags ("" = unbekannt).
func (m *Module) catalogName(ctx context.Context, table, cc, code string) string {
	if code == "" {
		return ""
	}
	row, err := m.one(ctx, "SELECT name FROM legal__"+table+" WHERE company_code = ? AND code = ?", cc, code)
	if err != nil || row == nil {
		return ""
	}
	return crud.Str(row[0])
}

// requireCatalog: leerer Wert ist erlaubt, sonst muss er aktiv im Katalog stehen.
func (m *Module) requireCatalog(ctx context.Context, table, label, cc string, v any) error {
	code := crud.Str(v)
	if code == "" {
		return nil
	}
	row, err := m.one(ctx, "SELECT 1 FROM legal__"+table+" WHERE company_code = ? AND code = ? AND is_active = ?", cc, code, true)
	if err != nil {
		return err
	}
	if row == nil {
		return crud.Invalid("%s %q gibt es im Buchungskreis %s nicht (oder inaktiv) – Kataloge unter Recht → Einstellungen", label, code, cc)
	}
	return nil
}

// statusKind: Art eines Status der Beschlüsse bzw. Vorschläge ("" = unbekannt).
func (m *Module) statusKind(ctx context.Context, table, cc, code string) string {
	row, err := m.one(ctx, "SELECT kind FROM legal__"+table+" WHERE company_code = ? AND code = ?", cc, code)
	if err != nil || row == nil {
		return ""
	}
	return crud.Str(row[0])
}

// firstStatus: erster aktiver Status einer Art (Reihenfolge des Katalogs).
func (m *Module) firstStatus(ctx context.Context, table, cc, kind string) (string, error) {
	row, err := m.one(ctx, "SELECT code FROM legal__"+table+" WHERE company_code = ? AND kind = ? AND is_active = ? ORDER BY sort_order, code", cc, kind, true)
	if err != nil {
		return "", err
	}
	if row == nil {
		label := map[string]string{"resolution_status": "Status der Beschlüsse", "proposal_status": "Status der Beschlussvorschläge"}[table]
		return "", crud.Invalid("Im Katalog „%s“ fehlt ein aktiver Status der Art %s (Recht → Einstellungen; Vorschlagswerte mit „Buchungskreis einrichten“)", label, kind)
	}
	return crud.Str(row[0]), nil
}

// catalogDefaults: Vorschlagswerte je Katalog (Schlüssel, Bezeichnung, Zusatzspalten).
var catalogDefaults = map[string][]map[string]any{
	"meeting_type": {
		{"code": "ORDENTLICH", "name": "Ordentliche Eigentümerversammlung"},
		{"code": "AUSSERORD", "name": "Außerordentliche Eigentümerversammlung"},
		{"code": "UMLAUF", "name": "Umlaufverfahren (ohne Versammlung)"},
		{"code": "ONLINE", "name": "Virtuelle Eigentümerversammlung"},
	},
	"resolution_kind": {
		{"code": "VORORT", "name": "Beschluss in der Versammlung"},
		{"code": "UMLAUF", "name": "Umlaufbeschluss"},
		{"code": "GERICHT", "name": "Gerichtliche Entscheidung"},
	},
	"resolution_status": {
		{"code": "ENTWURF", "name": "Entwurf", "kind": kindDraft},
		{"code": "EINGETRAGEN", "name": "eingetragen", "kind": kindValid},
		{"code": "ANGEFOCHTEN", "name": "angefochten", "kind": kindChallenged},
		{"code": "AUFGEHOBEN", "name": "aufgehoben", "kind": kindVoid},
		{"code": "ERLEDIGT", "name": "erledigt / überholt", "kind": kindDone},
	},
	"proposal_status": {
		{"code": "IDEE", "name": "Idee", "kind": propOpen},
		{"code": "IN_ARBEIT", "name": "in Arbeit", "kind": propOpen},
		{"code": "REIF", "name": "abstimmungsreif", "kind": propReady},
		{"code": "BESCHLOSSEN", "name": "als Beschluss übernommen", "kind": propDecided},
		{"code": "VERWORFEN", "name": "verworfen", "kind": propDropped},
	},
	"vote_basis": {
		{"code": "KOPF", "name": "nach Köpfen"},
		{"code": "MEA", "name": "nach Miteigentumsanteilen"},
		{"code": "EINHEIT", "name": "nach Einheiten (Objektprinzip)"},
	},
	"majority": {
		{"code": "EINFACH", "name": "einfache Mehrheit"},
		{"code": "QUALIFIZIERT", "name": "qualifizierte Mehrheit (mehr als 2/3 der Stimmen und die Hälfte der Anteile)"},
		{"code": "ALLSTIMMIG", "name": "Zustimmung aller Eigentümer"},
	},
	"result": {
		{"code": "ANGENOMMEN", "name": "angenommen", "accepted": true},
		{"code": "ABGELEHNT", "name": "abgelehnt", "accepted": false},
		{"code": "VERTAGT", "name": "vertagt / nicht abgestimmt", "accepted": false},
	},
	"source_kind": {
		{"code": "GESETZ", "name": "Gesetz / Verordnung"},
		{"code": "URTEIL", "name": "Urteil / Gerichtsbeschluss", "is_decision": true},
		{"code": "KOMMENTAR", "name": "Kommentar", "max_text": 500},
		{"code": "AUFSATZ", "name": "Aufsatz / Fachbeitrag", "max_text": 500},
		{"code": "SONSTIGES", "name": "Sonstige Quelle"},
	},
}

// setupCatalogs legt fehlende Vorschlagswerte und die Einstellungen im Buchungskreis an
// und liefert die Zahl der neuen Einträge.
func (m *Module) setupCatalogs(ctx context.Context, cc string) (int, error) {
	n := 0
	for _, c := range catalogTables {
		for i, row := range catalogDefaults[c.Table] {
			ex, err := m.one(ctx, "SELECT 1 FROM legal__"+c.Table+" WHERE company_code = ? AND code = ?", cc, row["code"])
			if err != nil {
				return 0, err
			}
			if ex != nil {
				continue
			}
			cols := []string{"company_code", "sort_order", "is_active"}
			args := []any{cc, (i + 1) * 10, true}
			for _, k := range []string{"code", "name", "kind", "accepted", "is_decision", "max_text"} {
				if v, ok := row[k]; ok {
					cols, args = append(cols, k), append(args, v)
				}
			}
			if _, err := m.db.Exec(ctx, "INSERT INTO legal__"+c.Table+" ("+strings.Join(cols, ", ")+") VALUES ("+
				strings.TrimSuffix(strings.Repeat("?, ", len(cols)), ", ")+")", args...); err != nil {
				return 0, err
			}
			n++
		}
	}
	ex, err := m.one(ctx, "SELECT 1 FROM legal__setting WHERE company_code = ?", cc)
	if err != nil {
		return 0, err
	}
	if ex == nil {
		if _, err := m.db.Exec(ctx, "INSERT INTO legal__setting (company_code, ai_request, ai_with_drafts, ai_with_proposals) VALUES (?, ?, ?, ?)",
			cc, aiRequestCode, true, false); err != nil {
			return 0, err
		}
		n++
	}
	return n, nil
}

// setupCompanyAction: LegalSetup.setupCompany {company} (Konsole legal:setup-company).
func (m *Module) setupCompanyAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		Company     string `json:"company"`
		CompanyCode string `json:"company_code"`
		Data        struct {
			CompanyCode string `json:"company_code"`
		} `json:"data"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc := strings.TrimSpace(in.Company + in.CompanyCode + in.Data.CompanyCode)
	if cc == "" {
		return sdk.Response{}, crud.Invalid("Buchungskreis (company) ist Pflicht")
	}
	if err := requireWrite(ctx, "LegalMeetingType", "create", cc); err != nil {
		return sdk.Response{}, err
	}
	var n int
	err := m.db.InTx(ctx, nil, func(ctx context.Context) error {
		var err error
		n, err = m.setupCatalogs(ctx, cc)
		return err
	})
	if err != nil {
		return sdk.Response{}, err
	}
	msg := fmt.Sprintf("Buchungskreis %s: %d Einträge des Moduls Recht angelegt", cc, n)
	if note := m.setupAI(ctx); note != "" {
		msg += " – " + note
	}
	return sdk.Response{Payload: map[string]any{"company_code": cc, "created": n, "message": msg}}, nil
}

// withCatalogLabels: Felder mit Katalog-Lookup zeigen die Bezeichnung aus dem
// Katalog des Buchungskreises (statt des Schlüssels).
func (m *Module) withCatalogLabels(e *crud.Entity) {
	tables := map[string]string{}
	for _, c := range catalogTables {
		tables[c.Object] = c.Table
	}
	fields := map[string]string{} // Feld → Katalogtabelle
	for _, f := range e.Fields {
		if f.Lookup != nil && tables[f.Lookup.Object] != "" && !f.ActionOnly {
			fields[f.Key] = tables[f.Lookup.Object]
		}
	}
	if len(fields) == 0 {
		return
	}
	decorate := e.Decorate
	e.Decorate = func(ctx context.Context, rec crud.Record) error {
		if decorate != nil {
			if err := decorate(ctx, rec); err != nil {
				return err
			}
		}
		cc := crud.Str(rec["company_code"])
		for key, table := range fields {
			if name := m.catalogName(ctx, table, cc, crud.Str(rec[key])); name != "" {
				setLabel(rec, key, name)
			}
		}
		return nil
	}
}

func setLabel(rec crud.Record, key, label string) {
	labels, _ := rec["_labels"].(map[string]any)
	if labels == nil {
		labels = map[string]any{}
		rec["_labels"] = labels
	}
	labels[key] = label
}
