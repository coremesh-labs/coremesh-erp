package mail

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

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
// Muster (z. B. *.pdf) und seit 0.23.0 die Rolle des Absenders (z. B. Kreditor) schlagen das
// Verfahren beim Abruf vor; ohne Verfahren gilt wie bisher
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
			{Key: "match", Label: "Vorschlagen für Dateien", Help: "Beim Abruf vorgeschlagen für passende Dateinamen. Muster durch Komma, z. B. *.pdf, Rechnung*; leer = nie (mit Rolle: alle)", Short: "Vorschlag für", Type: tText, Listable: true},
			// seit 0.23.0
			{Key: "roles", Label: "Nur für Absender mit Rolle", Help: "Rolle des Geschäftspartners (heute gültig), z. B. Kreditor: Dateien von Lieferanten bekommen dieses Verfahren. Gilt für empfangene Mails; „Vorschlagen für Dateien“ leer = alle Dateien dieser Absender.\nOhne Rolle = alle Absender",
				Short: "Absender", Type: tSel, Multiple: true, Listable: true},
			{Key: "sort_order", Label: "Reihenfolge", Help: "Das erste passende Verfahren gilt", Short: "Reihenfolge", Type: tNum},
			{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true},
			{Key: "hx_company", Label: "Buchungskreis", Type: tText, ActionOnly: true, Required: true, Lookup: lookupCC},
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "examples", Label: "Vorschläge anlegen …", Icon: "icon-plus", Fields: []string{"hx_company"}},
				Handle: m.handlingExamplesAction},
		},
		FormState: m.handlingFormState,
		Access:    access(),
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			rec["code"] = trimUpper(rec["code"])
			if old == nil && !codeRe.MatchString(crud.Str(rec["code"])) {
				return crud.Invalid("Schlüssel %q: Großbuchstaben, Ziffern und _ (höchstens 24 Zeichen)", crud.Str(rec["code"]))
			}
			for _, k := range []string{"doc_type", "account_doc_type", "dms_inbox"} {
				rec[k] = nilIfEmpty(crud.Str(trimUpper(rec[k])))
			}
			rec["file_account"] = nilIfEmpty(strings.TrimSpace(crud.Str(rec["file_account"])))
			if err := checkPatterns(crud.Str(rec["match"])); err != nil {
				return err
			}
			if err := m.checkRoles(ctx, rec, old); err != nil {
				return err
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

// matchFile: passt der Dateiname zum Muster? Namen dürfen / enthalten (RE_2026/1363.pdf) –
// path.Match ließe * davor enden.
func matchFile(pattern, name string) bool {
	flat := func(s string) string { return strings.ReplaceAll(strings.ToLower(s), "/", "_") }
	ok, _ := path.Match(flat(pattern), flat(name))
	return ok
}

// skipFile (seit 0.23.0): technischer Anhang (z. B. Signatur) nach den Mustern des Postfachs –
// Muster mit / gelten auch für den Inhaltstyp.
func (b *box) skipFile(name, contentType string) bool {
	ct, _, _ := strings.Cut(contentType, ";")
	for _, p := range b.SkipFiles {
		if matchFile(p, name) || (strings.Contains(p, "/") && matchFile(p, strings.TrimSpace(ct))) {
			return true
		}
	}
	return false
}

func checkPatterns(s string) error {
	for _, p := range patterns(s) {
		if _, err := path.Match(p, "x"); err != nil {
			return crud.Invalid("Muster %q ist ungültig", p)
		}
	}
	return nil
}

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
	Match, Roles                                                  []string
}

func (m *Module) handlings(ctx context.Context, cc string) (map[string]*mailHandling, []*mailHandling, error) {
	res, err := m.db.Query(ctx, `SELECT code, name, kind, COALESCE(doc_type, ''), COALESCE(account_doc_type, ''), COALESCE(file_account, ''),
		COALESCE(dms_inbox, ''), need_contract, COALESCE(match, ''), need_process, COALESCE(roles, '') FROM mail__handling WHERE company_code = ? AND is_active = ? ORDER BY sort_order, code`, cc, true)
	if err != nil {
		return nil, nil, err
	}
	by := map[string]*mailHandling{}
	var order []*mailHandling
	for _, r := range res.Rows {
		h := &mailHandling{crud.Str(r[0]), crud.Str(r[1]), crud.Str(r[2]), crud.Str(r[3]), crud.Str(r[4]), crud.Str(r[5]), crud.Str(r[6]), toBool(r[7]), toBool(r[9]), patterns(crud.Str(r[8])), splitList(trimUpper(r[10]))}
		by[h.Code] = h
		order = append(order, h)
	}
	return by, order, nil
}

// proposeHandling: erstes Verfahren, dessen Muster zum Dateinamen passt; hat es Rollen (seit
// 0.23.0), muss der Absender eine davon haben, ohne Muster gelten dann alle Dateien.
func proposeHandling(order []*mailHandling, name string, roles map[string]bool) *mailHandling {
	for _, h := range order {
		if len(h.Roles) > 0 && !slices.ContainsFunc(h.Roles, func(r string) bool { return roles[r] }) {
			continue
		}
		if len(h.Roles) > 0 && len(h.Match) == 0 {
			return h
		}
		if slices.ContainsFunc(h.Match, func(p string) bool { return matchFile(p, name) }) {
			return h
		}
	}
	return nil
}

// partnerRoles: heute gültige Rollen eines Geschäftspartners (leer ohne Partner bzw. Modul).
func (m *Module) partnerRoles(ctx context.Context, partner string) map[string]bool {
	out := map[string]bool{}
	if partner == "" {
		return out
	}
	resp, err := m.services.Call(ctx, "BusinessPartner", "get", map[string]any{"id": partner})
	if err != nil {
		return out
	}
	var bp struct {
		Roles string `json:"roles"`
	}
	if sdk.Decode(resp.Payload, &bp) != nil {
		return out
	}
	for _, r := range splitList(strings.ToUpper(bp.Roles)) {
		out[r] = true
	}
	return out
}

// senderRoles: Rollen des Absenders für die Vorschläge – nur bei empfangenen Mails und nur,
// wenn ein Verfahren Rollen nennt.
func (m *Module) senderRoles(ctx context.Context, order []*mailHandling, dir, partner string) map[string]bool {
	if dir == dirOut || !slices.ContainsFunc(order, func(h *mailHandling) bool { return len(h.Roles) > 0 }) {
		return nil
	}
	return m.partnerRoles(ctx, partner)
}

// proposeParts (seit 0.23.0): Vorschlag für eine Mail der Liste, deren Partner erst jetzt
// feststeht – nur Anhänge zum Übernehmen, die noch kein Verfahren haben.
func (m *Module) proposeParts(ctx context.Context, order []*mailHandling, cc, msgID, dir, partner string) error {
	roles := m.senderRoles(ctx, order, dir, partner)
	if len(roles) == 0 {
		return nil
	}
	res, err := m.db.Query(ctx, "SELECT part_no, name FROM mail__part WHERE company_code = ? AND msg_id = ? AND inline = ? AND take = ? AND handling IS NULL", cc, msgID, false, true)
	if err != nil {
		return err
	}
	for _, r := range res.Rows {
		h := proposeHandling(order, crud.Str(r[1]), roles)
		if h == nil {
			continue
		}
		if _, err := m.db.Exec(ctx, "UPDATE mail__part SET handling = ?, take = ? WHERE company_code = ? AND msg_id = ? AND part_no = ?", h.Code, h.Kind != hdSkip, cc, msgID, r[0]); err != nil {
			return err
		}
	}
	return nil
}

// roleOptions: heute gültige Rollen aus dem Partnermodul; ok = false ohne das Modul.
func (m *Module) roleOptions(ctx context.Context) (opts []metamodel.Option, ok bool) {
	list, err := m.list(ctx, "PartnerRoleType", map[string]any{}, 500)
	if err != nil {
		return nil, false
	}
	today := m.now().Format(time.DateOnly)
	for _, r := range list {
		if to := crud.Str(r["valid_to"]); len(to) >= len(today) && to[:len(today)] < today {
			continue
		}
		opts = append(opts, metamodel.Option{Value: crud.Str(r["code"]), Label: firstNonEmpty(crud.Str(r["description"]), crud.Str(r["code"]))})
	}
	return opts, true
}

func (m *Module) handlingFormState(ctx context.Context, req metamodel.FormStateRequest) (metamodel.FormState, error) {
	st := metamodel.FormState{Fields: map[string]metamodel.FieldState{}}
	if req.Mode == "action" {
		return st, nil
	}
	if opts, ok := m.roleOptions(ctx); ok {
		have := map[string]bool{}
		for _, o := range opts {
			have[o.Value] = true
		}
		for _, r := range splitList(req.Values["roles"]) { // beendete Rolle bleibt sichtbar
			if !have[r] {
				opts = append(opts, metamodel.Option{Value: r, Label: r})
			}
		}
		st.Fields["roles"] = metamodel.FieldState{Options: opts}
	} else {
		st.Fields["roles"] = metamodel.FieldState{Visible: ptr(false)}
	}
	return st, nil
}

// checkRoles: neue Rollen müssen im Partnermodul gültig sein; schon gespeicherte bleiben.
func (m *Module) checkRoles(ctx context.Context, rec, old crud.Record) error {
	roles := splitList(rec["roles"])
	for i := range roles {
		roles[i] = strings.ToUpper(roles[i])
	}
	rec["roles"] = nilIfEmpty(strings.Join(roles, ","))
	if len(roles) == 0 || (old != nil && crud.Str(old["roles"]) == crud.Str(rec["roles"])) {
		return nil
	}
	opts, ok := m.roleOptions(ctx)
	if !ok {
		return crud.Invalid("Rollen brauchen das Modul Geschäftspartner")
	}
	for _, r := range roles {
		if !slices.ContainsFunc(opts, func(o metamodel.Option) bool { return o.Value == r }) {
			return crud.Invalid("Rolle %q gibt es nicht (mehr)", r)
		}
	}
	return nil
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
		return sdk.Response{}, crud.Invalid("Verfahren %q gibt es im Buchungskreis %s nicht (Einstellungen → Verfahren für Anhänge)", crud.Str(code), row.CC)
	}
	b, err := m.loadBox(ctx, row.CC, row.Mailbox, false)
	if err != nil {
		return sdk.Response{}, err
	}
	n, skipped, err := m.setHandling(ctx, b, row, h)
	if err != nil {
		return sdk.Response{}, err
	}
	msg := fmt.Sprintf("%d Anhang/Anhänge: %s", n, h.Name)
	if len(skipped) > 0 {
		msg += " – nicht übernommen: " + strings.Join(skipped, ", ")
	}
	return sdk.Response{Payload: map[string]any{"message": msg}}, nil
}

// setHandling: Verfahren an allen Anhängen (ohne eingebettete Bilder); technische Anhänge
// (seit 0.23.0, z. B. Signaturen) werden nicht übernommen.
func (m *Module) setHandling(ctx context.Context, b *box, row *msgRow, h *mailHandling) (n int, skipped []string, err error) {
	res, err := m.db.Query(ctx, "SELECT part_no, name, COALESCE(content_type, '') FROM mail__part WHERE company_code = ? AND msg_id = ? AND inline = ? ORDER BY part_no", row.CC, row.ID, false)
	if err != nil {
		return 0, nil, err
	}
	err = m.db.InTx(ctx, nil, func(ctx context.Context) error {
		for _, r := range res.Rows {
			code, take := any(h.Code), h.Kind != hdSkip
			if b.skipFile(crud.Str(r[1]), crud.Str(r[2])) {
				code, take = nil, false
				skipped = append(skipped, crud.Str(r[1]))
			} else {
				n++
			}
			if _, err := m.db.Exec(ctx, "UPDATE mail__part SET handling = ?, take = ? WHERE company_code = ? AND msg_id = ? AND part_no = ?", code, take, row.CC, row.ID, r[0]); err != nil {
				return err
			}
		}
		return nil
	})
	return n, skipped, err
}
