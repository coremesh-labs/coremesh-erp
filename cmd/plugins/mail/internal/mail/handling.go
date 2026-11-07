package mail

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Verfahren für Anhänge (seit 0.4.0, Katalog MailHandling je Buchungskreis): wie ein
// Anhang beim Zuordnen ins DMS kommt –
//
//   - STORE: direkt ablegen, mit Dokumentart (leer = wie die Mail) und Ablage: fest, „wie bei
//     Dokumentart …“ (z. B. eine Vollmacht in die Ablage des Mietvertrags: Dokumentart
//     Sonstiges, Ablage wie Vertrag) oder vom DMS ermittelt; Bezüge der Mail (Vorgang,
//     Vertrag) und des Anhangs; „nur mit Vertrag“ bzw. „nur mit Vorgang“ (seit 0.4.1) verlangt ihn;
//   - WORKFLOW: in einen DMS-Eingang (Workflow des Eingangs, z. B. SCANS oder PDF);
//   - SKIP: nicht übernehmen.
//
// Muster (z. B. *.pdf) schlagen das Verfahren beim Abruf vor; ohne Verfahren gilt wie bisher
// „Übernehmen“ und „Workflow“ am Anhang.

const handlingObject = "MailHandling"

const (
	hdStore    = "STORE"
	hdWorkflow = "WORKFLOW"
	hdSkip     = "SKIP"
)

var handlingKinds = []metamodel.Option{
	{Value: hdStore, Label: "direkt ins DMS ablegen"},
	{Value: hdWorkflow, Label: "über einen DMS-Eingang (Workflow)"},
	{Value: hdSkip, Label: "nicht übernehmen"},
}

var lookupHandling = &metamodel.Lookup{Object: handlingObject, ValueField: "code", LabelFields: []string{"name"}, Filters: ccFilter}

func (m *Module) handling() *crud.Entity {
	return &crud.Entity{
		// seit 0.5.5 keine Einstellung (wie die Regeln)
		Object: handlingObject, Title: "Verfahren für Anhänge", Icon: "icon-paperclip", Table: "mail__handling", Section: "Regeln",
		Keys: []string{"company_code", "code"}, Order: "company_code, sort_order, code", StatusField: "is_active", TitleField: "name",
		Filters: []string{"company_code", "kind"}, Search: []string{"code", "name"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "code", Label: "Schlüssel", Help: "z. B. VERTRAG", Short: "Schlüssel", Type: tText, Required: true, Listable: true, Immutable: true},
			{Key: "name", Label: "Bezeichnung", Help: "z. B. Zum Mietvertrag", Short: "Bezeichnung", Type: tText, Required: true, Listable: true},
			{Key: "kind", Label: "Verfahren", Type: tSel, Required: true, Listable: true, Options: handlingKinds},
			{Key: "doc_type", Label: "Dokumentart", Help: "Leer = wie die Mail", Short: "Dokumentart", Type: tText, Listable: true, Lookup: lookupDocType,
				ShowIf: &metamodel.Condition{Field: "kind", Values: []string{hdStore}}},
			{Key: "account_doc_type", Label: "Ablage wie bei Dokumentart", Help: "z. B. Vertrag: in die Ablage des Vertrags; leer = nach der Dokumentart",
				Short: "Ablage wie", Type: tText, Listable: true, Lookup: lookupDocType, ShowIf: &metamodel.Condition{Field: "kind", Values: []string{hdStore}}},
			{Key: "file_account", Label: "Feste Ablage", Help: "Leer = ermitteln", Short: "Ablage", Type: tText, Lookup: lookupFileAccount,
				ShowIf: &metamodel.Condition{Field: "kind", Values: []string{hdStore}}},
			{Key: "need_contract", Label: "Nur mit Vertrag", Help: "Vertrag der Mail bzw. des Anhangs; er wird Bezug am Dokument", Short: "Vertrag nötig", Type: tBool, Listable: true,
				ShowIf: &metamodel.Condition{Field: "kind", Values: []string{hdStore}}},
			{Key: "need_process", Label: "Nur mit Vorgang", Help: "Vorgang der Mail; er wird Bezug am Dokument, bei einer Ablage mit Ordner je Vorgang kommt das Dokument in dessen Ordner", Short: "Vorgang nötig",
				Type: tBool, Listable: true, ShowIf: &metamodel.Condition{Field: "kind", Values: []string{hdStore}}},
			{Key: "dms_inbox", Label: "DMS-Eingang", Help: "Der Workflow dieses Eingangs verarbeitet den Anhang", Short: "DMS-Eingang", Type: tText, Listable: true, Lookup: lookupDmsInbox,
				ShowIf: &metamodel.Condition{Field: "kind", Values: []string{hdWorkflow}}},
			{Key: "match", Label: "Vorschlagen für Dateien", Help: "Beim Abruf vorgeschlagen für passende Dateinamen. Muster durch Komma, z. B. *.pdf, Rechnung*; leer = nie", Short: "Vorschlag für", Type: tText, Listable: true},
			{Key: "sort_order", Label: "Reihenfolge", Help: "Das erste passende Muster gilt", Short: "Reihenfolge", Type: tNum},
			{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true},
			{Key: "hx_company", Label: "Buchungskreis", Type: tText, ActionOnly: true, Required: true, Lookup: lookupCC},
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "examples", Label: "Vorschläge anlegen …", Icon: "icon-plus", Fields: []string{"hx_company"}},
				Handle: m.handlingExamplesAction},
		},
		Access: access(),
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			rec["code"] = trimUpper(rec["code"])
			if old == nil && !codeRe.MatchString(crud.Str(rec["code"])) {
				return crud.Invalid("Schlüssel %q: Großbuchstaben, Ziffern und _ (höchstens 24 Zeichen)", crud.Str(rec["code"]))
			}
			for _, k := range []string{"doc_type", "account_doc_type", "dms_inbox"} {
				rec[k] = nilIfEmpty(crud.Str(trimUpper(rec[k])))
			}
			rec["file_account"] = nilIfEmpty(strings.TrimSpace(crud.Str(rec["file_account"])))
			for _, p := range patterns(crud.Str(rec["match"])) {
				if _, err := path.Match(p, "x"); err != nil {
					return crud.Invalid("Muster %q ist ungültig", p)
				}
			}
			if crud.Str(rec["kind"]) == hdWorkflow && rec["dms_inbox"] == nil {
				return crud.Invalid("Für den Workflow den DMS-Eingang angeben")
			}
			rec["changed_at"], rec["changed_by"] = m.stamp(), nilIfEmpty(userOf(ctx))
			return nil
		},
	}
}

var lookupFileAccount = &metamodel.Lookup{Object: "DmsFileAccount", ValueField: "number", LabelFields: []string{"name"}, Columns: []string{"plan", "number", "name", "is_leaf"}}

func patterns(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.ToLower(strings.TrimSpace(p)); p != "" {
			out = append(out, p)
		}
	}
	return out
}

type mailHandling struct {
	Code, Name, Kind, DocType, AccountDocType, FileAccount, Inbox string
	NeedContract, NeedProcess                                     bool
	Match                                                         []string
}

func (m *Module) handlings(ctx context.Context, cc string) (map[string]*mailHandling, []*mailHandling, error) {
	res, err := m.db.Query(ctx, `SELECT code, name, kind, COALESCE(doc_type, ''), COALESCE(account_doc_type, ''), COALESCE(file_account, ''),
		COALESCE(dms_inbox, ''), need_contract, COALESCE(match, ''), need_process FROM mail__handling WHERE company_code = ? AND is_active = ? ORDER BY sort_order, code`, cc, true)
	if err != nil {
		return nil, nil, err
	}
	by := map[string]*mailHandling{}
	var order []*mailHandling
	for _, r := range res.Rows {
		h := &mailHandling{crud.Str(r[0]), crud.Str(r[1]), crud.Str(r[2]), crud.Str(r[3]), crud.Str(r[4]), crud.Str(r[5]), crud.Str(r[6]), toBool(r[7]), toBool(r[9]), patterns(crud.Str(r[8]))}
		by[h.Code] = h
		order = append(order, h)
	}
	return by, order, nil
}

// proposeHandling: erstes Verfahren, dessen Muster zum Dateinamen passt.
func proposeHandling(order []*mailHandling, name string) string {
	n := strings.ToLower(name)
	for _, h := range order {
		for _, p := range h.Match {
			if ok, _ := path.Match(p, n); ok {
				return h.Code
			}
		}
	}
	return ""
}

// handlingExamplesAction: Ins DMS, Zum Vertrag (Ablage des Vertrags), Nicht übernehmen und
// je aktivem DMS-Eingang ein Workflow – nur, was es noch nicht gibt.
func (m *Module) handlingExamplesAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		Data map[string]any `json:"data"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc := strings.TrimSpace(crud.Str(in.Data["hx_company"]))
	if cc == "" {
		return sdk.Response{}, crud.Invalid("Buchungskreis angeben")
	}
	if err := requireWrite(ctx, mailboxObject, "update", cc); err != nil {
		return sdk.Response{}, err
	}
	type ex struct {
		code, name, kind, accountDocType, inbox, match, account string
		needContract, needProcess                               bool
	}
	list := []ex{{code: "DMS", name: "Ins DMS (Dokumentart wie die Mail)", kind: hdStore}}
	if m.docTypeExists(ctx, "CONTRACT") {
		list = append(list, ex{code: "VERTRAG", name: "Zum Vertrag (in die Ablage des Vertrags)", kind: hdStore, accountDocType: "CONTRACT", needContract: true})
	}
	// Ablage mit Ordner je Vorgang (z. B. 0.9.0 Vorgänge in Bearbeitung)
	// (DmsFileAccount.list filtert nicht nach folder_object – hier auswählen)
	if accs, err := m.list(ctx, "DmsFileAccount", map[string]any{}, 5000); err == nil {
		for _, a := range accs {
			if crud.Str(a["folder_object"]) == "Process" {
				list = append(list, ex{code: "VORGANG", name: "Zum Vorgang (Ordner des Vorgangs in " + crud.Str(a["number"]) + " " + crud.Str(a["name"]) + ")",
					kind: hdStore, account: crud.Str(a["number"]), needProcess: true})
				break
			}
		}
	}
	if inboxes, err := m.list(ctx, "DmsInbox", map[string]any{"company_code": cc}, 200); err == nil {
		for _, ib := range inboxes {
			if !toBool(ib["is_active"]) {
				continue
			}
			code := crud.Str(ib["code"])
			wc := "WF_" + code
			if len(wc) > 24 {
				wc = wc[:24]
			}
			list = append(list, ex{code: wc, name: "Workflow " + firstNonEmpty(crud.Str(ib["name"]), code), kind: hdWorkflow, inbox: code})
		}
	}
	list = append(list, ex{code: "OHNE", name: "Nicht übernehmen", kind: hdSkip})
	var made []string
	for i, e := range list {
		if r, err := m.one(ctx, "SELECT code FROM mail__handling WHERE company_code = ? AND code = ?", cc, e.code); err != nil {
			return sdk.Response{}, err
		} else if r != nil {
			continue
		}
		if err := m.insertRow(ctx, "mail__handling", map[string]any{"company_code": cc, "code": e.code, "name": e.name, "kind": e.kind,
			"account_doc_type": nilIfEmpty(e.accountDocType), "dms_inbox": nilIfEmpty(e.inbox), "need_contract": e.needContract, "need_process": e.needProcess,
			"file_account": nilIfEmpty(e.account), "match": nilIfEmpty(e.match),
			"sort_order": (i + 1) * 10, "is_active": true, "changed_at": m.stamp(), "changed_by": nilIfEmpty(userOf(ctx))}); err != nil {
			return sdk.Response{}, err
		}
		made = append(made, e.name)
	}
	msg := fmt.Sprintf("%d Verfahren angelegt", len(made))
	if len(made) > 0 {
		msg += ": " + strings.Join(made, ", ")
	}
	return sdk.Response{Payload: map[string]any{"message": msg + " – Muster für Vorschläge beim Abruf am Verfahren eintragen"}}, nil
}

func (m *Module) docTypeExists(ctx context.Context, code string) bool {
	_, err := m.services.Call(ctx, "DmsDocType", "get", map[string]any{"id": code})
	return err == nil
}

// handlingAllAction: ein Verfahren für alle Anhänge der Mail (ohne eingebettete Bilder).
func (m *Module) handlingAllAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID   string         `json:"id"`
		Data map[string]any `json:"data"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	row, err := m.loadMessage(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, messageObject, "assign", row.CC); err != nil {
		return sdk.Response{}, err
	}
	code := trimUpper(in.Data["sel_handling"])
	by, _, err := m.handlings(ctx, row.CC)
	if err != nil {
		return sdk.Response{}, err
	}
	h := by[crud.Str(code)]
	if h == nil {
		return sdk.Response{}, crud.Invalid("Verfahren %v gibt es im Buchungskreis %s nicht (Einstellungen → Verfahren für Anhänge)", code, row.CC)
	}
	res, err := m.db.Exec(ctx, "UPDATE mail__part SET handling = ?, take = ? WHERE company_code = ? AND msg_id = ? AND inline = ?", h.Code, h.Kind != hdSkip, row.CC, row.ID, false)
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": fmt.Sprintf("%d Anhang/Anhänge: %s", res.RowsAffected, h.Name)}}, nil
}
