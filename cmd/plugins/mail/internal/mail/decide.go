package mail

import (
	"context"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox"
)

// Entscheiden (Konzept 5): Zuordnen (Vorgang, Tagebuch, neuer Vorgang, nur DMS) legt die
// Mail als .eml ins DMS – mit den Bezügen Vorgang, Vertrag und dem Partner –, schreibt
// einen Verlaufseintrag in den Vorgang (Zeitpunkt = Datum der Mail) und legt die
// ausgewählten Anhänge einzeln ab (direkt mit Dokumentart oder über den DMS-Eingang),
// jeder mit den Bezügen der Mail und seinen eigenen. Danach steht die Entscheidung im
// Gedächtnis und die Mail verlässt die Liste. Eine weitergeleitete Mail wird für sich
// entschieden; die äußere erst, wenn keine weitergeleitete mehr offen ist.

type action int

const (
	actAssign action = iota
	actDiary
	actNew
	actDMS
	actIrrelevant
	actIrrelevantDelete
)

const entryTextMax = 6000 // Zeichen der Mail im Verlaufseintrag (vollständig im DMS)

type ref struct{ Object, Key, Label string }

func (m *Module) decideAction(a action) func(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	return func(ctx context.Context, req sdk.Request) (sdk.Response, error) {
		var in recordInput
		if err := sdk.Decode(req.Payload, &in); err != nil {
			return sdk.Response{}, err
		}
		row, err := m.loadMessage(ctx, in.ID)
		if err != nil {
			return sdk.Response{}, err
		}
		name := map[action]string{actAssign: "assign", actDiary: "assign", actNew: "assign", actDMS: "assign", actIrrelevant: "irrelevant", actIrrelevantDelete: "irrelevant"}[a]
		if err := requireWrite(ctx, messageObject, name, row.CC); err != nil {
			return sdk.Response{}, err
		}
		b, err := m.loadBox(ctx, row.CC, row.Mailbox, false)
		if err != nil {
			return sdk.Response{}, err
		}
		d := in.Data
		if d == nil {
			d = map[string]any{}
		}
		var msg string
		switch a {
		case actIrrelevant, actIrrelevantDelete:
			msg, err = m.irrelevant(ctx, b, row, a == actIrrelevantDelete)
		default:
			msg, err = m.assign(ctx, b, row, a, d)
		}
		if err != nil {
			return sdk.Response{}, err
		}
		return sdk.Response{Payload: map[string]any{"message": msg}}, nil
	}
}

func (m *Module) irrelevant(ctx context.Context, b *box, row *msgRow, del bool) (string, error) {
	whole := ""
	if row.Parent != "" {
		if !del {
			return "Weitergeleitete Mail aus der Liste genommen", m.removeRows(ctx, row.CC, row.ID)
		}
		// seit 0.24.1: Löschen gilt der ganzen Mail – an einer weitergeleiteten Mail gilt es
		// der äußeren mit, solange darin keine andere weitergeleitete Mail mehr offen ist.
		r, err := m.one(ctx, "SELECT COUNT(*) FROM mail__message WHERE company_code = ? AND seen_id = ? AND parent_id IS NOT NULL AND fwd_path <> ? AND fwd_path NOT LIKE ?",
			row.CC, row.Seen, row.Path, row.Path+".%")
		if err != nil {
			return "", err
		}
		if n := toInt(r[0]); n > 0 {
			return "", crud.Invalid("Löschen gilt der ganzen Mail – darin sind noch %d andere weitergeleitete Mail(s) offen; diese zuerst entscheiden, dann „Irrelevant und löschen“ an der äußeren Mail", n)
		}
		whole = " (die ganze Mail mit der weitergeleiteten)"
	}
	upd := map[string]any{"decision": decIrrelevant, "reason": "von Hand"}
	msg := "Irrelevant – aus der Liste genommen, im Postfach unverändert"
	if del {
		// Vormerken geht immer; gelöscht wird erst mit „Vorgemerkte im Postfach löschen“
		// und nur, wenn das Postfach Löschen erlaubt (seit 0.3.1).
		upd["delete_status"], upd["delete_reason"] = delMarked, "irrelevant"
		msg = "Irrelevant – zum Löschen im Postfach vorgemerkt" + whole + deleteHint(b)
	}
	return msg, m.closeSeen(ctx, row, upd)
}

// closeSeen: Entscheidung ins Gedächtnis, Mail (mit weitergeleiteten) aus der Liste.
func (m *Module) closeSeen(ctx context.Context, row *msgRow, upd map[string]any) error {
	upd["decided_at"], upd["decided_by"] = m.stamp(), nilIfEmpty(userOf(ctx))
	return m.db.InTx(ctx, nil, func(ctx context.Context) error {
		var sets []string
		var args []any
		for _, k := range sortedKeys(upd) {
			sets = append(sets, k+" = ?")
			args = append(args, upd[k])
		}
		if _, err := m.db.Exec(ctx, "UPDATE mail__seen SET "+strings.Join(sets, ", ")+" WHERE company_code = ? AND seen_id = ?", append(args, row.CC, row.Seen)...); err != nil {
			return err
		}
		if _, err := m.db.Exec(ctx, "DELETE FROM mail__part WHERE company_code = ? AND msg_id IN (SELECT msg_id FROM mail__message WHERE company_code = ? AND seen_id = ?)", row.CC, row.CC, row.Seen); err != nil {
			return err
		}
		_, err := m.db.Exec(ctx, "DELETE FROM mail__message WHERE company_code = ? AND seen_id = ?", row.CC, row.Seen)
		return err
	})
}

// removeRows: eine weitergeleitete Mail (mit den darin weitergeleiteten) aus der Liste.
func (m *Module) removeRows(ctx context.Context, cc, id string) error {
	ids := []string{id}
	for i := 0; i < len(ids); i++ {
		res, err := m.db.Query(ctx, "SELECT msg_id FROM mail__message WHERE company_code = ? AND parent_id = ?", cc, ids[i])
		if err != nil {
			return err
		}
		for _, r := range res.Rows {
			ids = append(ids, crud.Str(r[0]))
		}
	}
	return m.db.InTx(ctx, nil, func(ctx context.Context) error {
		for i := len(ids) - 1; i >= 0; i-- {
			if _, err := m.db.Exec(ctx, "DELETE FROM mail__part WHERE company_code = ? AND msg_id = ?", cc, ids[i]); err != nil {
				return err
			}
			if _, err := m.db.Exec(ctx, "DELETE FROM mail__message WHERE company_code = ? AND msg_id = ?", cc, ids[i]); err != nil {
				return err
			}
		}
		return nil
	})
}

func (m *Module) assign(ctx context.Context, b *box, row *msgRow, a action, d map[string]any) (string, error) {
	if row.Parent == "" {
		if n, err := m.openInner(ctx, row); err != nil {
			return "", err
		} else if n > 0 {
			return "", crud.Invalid("In der Mail sind noch %d weitergeleitete Mail(s) offen – bitte zuerst diese zuordnen bzw. als irrelevant markieren", n)
		}
	}
	inbox := row.Parent == "" && row.Dir != dirOut // „Nach dem Ablegen“ nur für empfangene Mails
	del := (toBool(d["sel_delete"]) && row.Parent == "") || (b.AfterFile == afterMark && inbox)
	move := !del && b.AfterFile == afterMove && inbox
	if b.DocType == "" {
		return "", crud.Invalid("Postfach %s: Dokumentart der Mail im DMS fehlt (Einstellung am Postfach)", b.Code)
	}
	cc := row.CC
	contract := strings.TrimSpace(crud.Str(d["sel_contract"]))
	partner := firstNonEmpty(crud.Str(d["sel_partner"]), row.Partner)
	note := strings.TrimSpace(crud.Str(d["sel_note"]))
	tref, err := m.targetRef(ctx, cc, d) // vor dem Anlegen eines Vorgangs prüfen
	if err != nil {
		return "", err
	}
	process := ""
	var done []string
	switch a {
	case actAssign:
		process = strings.TrimSpace(crud.Str(d["sel_process"]))
		if process == "" {
			return "", crud.Invalid("Vorgang auswählen")
		}
		process = strings.TrimPrefix(process, cc+"|")
		if contract == "" { // seit 0.6.1: Vertrag des Vorgangs
			contract, _ = m.processRefs(ctx, cc, process)
		}
	case actDiary:
		if contract == "" {
			return "", crud.Invalid("Für das Tagebuch den Vertrag (Mietverhältnis) auswählen")
		}
		var created bool
		var err error
		if process, created, err = m.diary(ctx, b, contract, partner); err != nil {
			return "", err
		}
		if created {
			done = append(done, "Tagebuch "+process+" angelegt")
		}
	case actNew:
		pt := trimUpper(d["sel_type"])
		if pt == "" {
			return "", crud.Invalid("Vorgangsart auswählen")
		}
		subject := firstNonEmpty(crud.Str(d["sel_subject"]), row.Subject, "E-Mail")
		var err error
		if process, err = m.createProcess(ctx, cc, pt, subject, contract, partner); err != nil {
			return "", err
		}
		done = append(done, "Vorgang "+process+" angelegt")
	}
	pm, outerRaw, err := m.parsed(ctx, row)
	if err != nil {
		return "", err
	}
	var refs []ref
	if process != "" {
		refs = append(refs, ref{"Process", cc + "|" + process, "Process " + process})
	}
	if contract != "" {
		refs = append(refs, ref{"Contract", cc + "|" + strings.TrimPrefix(contract, cc+"|"), "Contract " + strings.TrimPrefix(contract, cc+"|")})
	}
	if tref != nil {
		refs = append(refs, *tref)
	}
	// 1. die Mail als .eml
	eml := outerRaw
	if pm.Raw != nil && !pm.Inline {
		eml = pm.Raw
	}
	title := firstNonEmpty(pm.Subject, "E-Mail")
	if row.Parent != "" {
		title = "Weitergeleitet: " + title
	}
	fallback := fallbackAccount(b, d) // seit 0.23.0
	docID, docName, err := withFallback(storeOpt{FileAccount: crud.Str(d[fileAccountKey])}, fallback, func(opt storeOpt) (string, string, error) {
		return m.storeDocWith(ctx, cc, eml, emlName(pm.Subject, row.Date), "message/rfc822", b.DocType, row.Date, title, partner, note, refs, opt)
	})
	if err != nil {
		return "", fmt.Errorf("Mail ins DMS: %w", err)
	}
	docs := []string{docID}
	done = append(done, "Mail im DMS ("+docName+")")
	// 2. Verlauf im Vorgang
	if process != "" {
		reaction := crud.Str(d[reactionKey])
		if reaction == "" && (a == actAssign || a == actDiary) && crud.Str(d[quietKey]) == "" {
			reaction = m.manualReaction(b, row)
		}
		resp, err := m.services.Call(ctx, "Process", "mailEntry", map[string]any{"company_code": cc, "object_id": process, "kind": b.EntryKind,
			"text": entryText(row, pm) + "\n\nIm DMS: " + docName, "author": firstNonEmpty(row.SenderName, row.SenderEmail), "ref": "mail:" + row.Seen + ":" + row.Path,
			"event_at": eventAt(row.Date), "document_id": docID, "reaction": reaction, "own": row.Dir == dirOut})
		if err != nil {
			return "", fmt.Errorf("Verlauf im Vorgang %s: %w", process, err)
		}
		var out struct {
			Message string `json:"message"`
		}
		_ = sdk.Decode(resp.Payload, &out)
		done = append(done, firstNonEmpty(out.Message, "Verlauf im Vorgang "+process))
	}
	// 3. Anhänge
	n, partDocs, err := m.storeParts(ctx, b, row, pm, partner, refs, fallback)
	if err != nil {
		return "", err
	}
	docs = append(docs, partDocs...)
	if n > 0 {
		done = append(done, fmt.Sprintf("%d Anhang/Anhänge im DMS", n))
	}
	// 4. Gedächtnis
	var labels []string
	for _, r := range refs {
		labels = append(labels, r.Label)
	}
	upd := map[string]any{"decision": decDone, "refs": nilIfEmpty(strings.Join(labels, ", ")), "documents": strings.Join(docs, ", ")}
	if crud.Str(d[reactionKey]) != "" { // selbst abgelegt: in „Zur Kenntnis“
		upd["ack_status"], upd["ack_process"] = ackNew, nilIfEmpty(process)
	}
	if del {
		upd["delete_status"], upd["delete_reason"] = delMarked, "verarbeitet"
		done = append(done, "zum Löschen im Postfach vorgemerkt"+deleteHint(b))
	} else if move {
		upd["delete_status"], upd["delete_reason"] = delMove, "abgelegt"
		done = append(done, "wird beim nächsten Abruf in den Ordner "+firstNonEmpty(b.FileFolder, "für Abgelegtes")+" verschoben")
	}
	if row.Parent != "" {
		// weitergeleitete Mail: nur sie verlässt die Liste; im Gedächtnis ergänzen
		if err := m.appendSeen(ctx, row, labels, docs); err != nil {
			return "", err
		}
		if err := m.removeRows(ctx, cc, row.ID); err != nil {
			return "", err
		}
	} else if err := m.closeSeen(ctx, row, upd); err != nil {
		return "", err
	}
	return strings.Join(done, "; "), nil
}

func (m *Module) appendSeen(ctx context.Context, row *msgRow, labels, docs []string) error {
	r, err := m.one(ctx, "SELECT COALESCE(refs, ''), COALESCE(documents, '') FROM mail__seen WHERE company_code = ? AND seen_id = ?", row.CC, row.Seen)
	if err != nil || r == nil {
		return err
	}
	join := func(a string, b []string) any {
		var all []string
		if a != "" {
			all = append(all, a)
		}
		all = append(all, b...)
		return nilIfEmpty(strings.Join(all, ", "))
	}
	_, err = m.db.Exec(ctx, "UPDATE mail__seen SET refs = ?, documents = ? WHERE company_code = ? AND seen_id = ?", join(crud.Str(r[0]), labels), join(crud.Str(r[1]), docs), row.CC, row.Seen)
	return err
}

// storeParts: ausgewählte Anhänge einzeln ins DMS – nach ihrem Verfahren (seit 0.4.0,
// MailHandling) bzw. ohne Verfahren direkt oder über den DMS-Eingang des Postfachs.
func (m *Module) storeParts(ctx context.Context, b *box, row *msgRow, pm *mailbox.Mail, partner string, mailRefs []ref, fallback string) (int, []string, error) {
	if pm.Inline {
		return 0, nil, nil
	}
	res, err := m.db.Query(ctx, `SELECT part_no, take, workflow, COALESCE(doc_type, ''), COALESCE(contract_id, ''), COALESCE(equipment_id, ''), COALESCE(point_id, ''),
		COALESCE(asset_id, ''), COALESCE(note, ''), COALESCE(handling, '') FROM mail__part WHERE company_code = ? AND msg_id = ?
		AND COALESCE(content_type, '') <> ? ORDER BY part_no`, row.CC, row.ID, ctMDN) // Lesebestätigung: technischer Teil, steckt in der .eml
	if err != nil {
		return 0, nil, err
	}
	handlings, _, err := m.handlings(ctx, row.CC)
	if err != nil {
		return 0, nil, err
	}
	n := 0
	var docs []string
	for _, r := range res.Rows {
		if !toBool(r[1]) {
			continue
		}
		var h *mailHandling
		if code := crud.Str(r[9]); code != "" {
			if h = handlings[code]; h == nil {
				return n, docs, crud.Invalid("Anhang %d: Verfahren %s gibt es nicht (mehr) – am Anhang ein anderes wählen", toInt(r[0]), code)
			}
			if h.Kind == hdSkip {
				continue
			}
		}
		no := toInt(r[0])
		var p *mailbox.Part
		for i := range pm.Parts {
			if pm.Parts[i].No == no {
				p = &pm.Parts[i]
			}
		}
		if p == nil || len(p.Data) == 0 {
			continue
		}
		refs := append([]ref{}, mailRefs...)
		for i, obj := range []string{"Contract", "TechObject", "MeterPoint", "Asset"} {
			if k := crud.Str(r[4+i]); k != "" {
				refs = append(refs, ref{obj, row.CC + "|" + strings.TrimPrefix(k, row.CC+"|"), obj + " " + k})
			}
		}
		workflow, inbox := toBool(r[2]), b.DmsInbox
		var opt storeOpt
		docType := firstNonEmpty(crud.Str(r[3]), b.DocType)
		if h != nil {
			workflow, inbox = h.Kind == hdWorkflow, h.Inbox
			docType = firstNonEmpty(crud.Str(r[3]), h.DocType, b.DocType)
			opt = storeOpt{AccountDocType: h.AccountDocType, FileAccount: h.FileAccount}
			if h.NeedContract && !slices.ContainsFunc(refs, func(x ref) bool { return x.Object == "Contract" }) {
				return n, docs, crud.Invalid("Anhang %s: Verfahren „%s“ braucht einen Vertrag – beim Zuordnen bzw. am Anhang den Vertrag wählen", p.Name, h.Name)
			}
			if h.NeedProcess && !slices.ContainsFunc(refs, func(x ref) bool { return x.Object == "Process" }) {
				return n, docs, crud.Invalid("Anhang %s: Verfahren „%s“ braucht einen Vorgang – mit „Vorgang zuordnen …“, „Neuer Vorgang …“ bzw. „Ins Tagebuch …“ zuordnen", p.Name, h.Name)
			}
		}
		var id string
		if workflow {
			if inbox == "" {
				return n, docs, crud.Invalid("Anhang %s: kein DMS-Eingang für den Workflow – am Anhang ein Verfahren mit DMS-Eingang wählen (Einstellungen → Verfahren für Anhänge) oder am Postfach den DMS-Eingang einstellen", p.Name)
			}
			if id, err = m.uploadDoc(ctx, row.CC, inbox, p, refs); err != nil {
				return n, docs, fmt.Errorf("Anhang %s in den DMS-Eingang %s: %w", p.Name, inbox, err)
			}
		} else {
			if id, _, err = withFallback(opt, fallback, func(opt storeOpt) (string, string, error) {
				return m.storeDocWith(ctx, row.CC, p.Data, p.Name, p.ContentType, docType, row.Date, p.Name, partner, crud.Str(r[8]), refs, opt)
			}); err != nil {
				return n, docs, fmt.Errorf("Anhang %s ins DMS: %w", p.Name, err)
			}
		}
		docs = append(docs, id)
		n++
	}
	return n, docs, nil
}

// storeOpt: Ablage des Dokuments (seit 0.4.0) – fest bzw. wie bei einer anderen Dokumentart.
type storeOpt struct{ AccountDocType, FileAccount string }

func (m *Module) storeDoc(ctx context.Context, cc string, data []byte, name, ctype, docType string, date time.Time, title, partner, note string, refs []ref) (string, string, error) {
	return m.storeDocWith(ctx, cc, data, name, ctype, docType, date, title, partner, note, refs, storeOpt{})
}

func (m *Module) storeDocWith(ctx context.Context, cc string, data []byte, name, ctype, docType string, date time.Time, title, partner, note string, refs []ref, opt storeOpt) (string, string, error) {
	var rs []any
	for _, r := range refs {
		rs = append(rs, map[string]any{"object": r.Object, "key": r.Key})
	}
	if date.IsZero() {
		date = m.now()
	}
	resp, err := m.services.Call(ctx, "DmsDocument", "store", map[string]any{"company_code": cc, "content": base64.StdEncoding.EncodeToString(data),
		"file_name": name, "content_type": ctype, "doc_type": docType, "doc_date": date.In(time.Local).Format(time.DateOnly), "title": title,
		"partner_id": partner, "note": note, "refs": rs, "account_doc_type": opt.AccountDocType, "file_account": opt.FileAccount})
	if err != nil {
		return "", "", err
	}
	var out struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		Duplicate bool   `json:"duplicate"`
	}
	if err := sdk.Decode(resp.Payload, &out); err != nil {
		return "", "", err
	}
	if out.Duplicate { // schon im DMS: Bezüge ergänzen
		m.addRefs(ctx, out.ID, refs)
	}
	return out.ID, firstNonEmpty(out.Name, out.ID), nil
}

func (m *Module) uploadDoc(ctx context.Context, cc, inbox string, p *mailbox.Part, refs []ref) (string, error) {
	resp, err := m.services.Call(ctx, "DmsInbox", "upload", map[string]any{"id": cc + "|" + inbox, "data": map[string]any{
		"file": base64.StdEncoding.EncodeToString(p.Data), "file_name": p.Name, "file_type": p.ContentType}})
	if err != nil {
		return "", err
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := sdk.Decode(resp.Payload, &out); err != nil {
		return "", err
	}
	m.addRefs(ctx, out.ID, refs)
	return out.ID, nil
}

// addRefs: Bezüge an ein Dokument (vorhandene meldet das DMS als Fehler – egal).
func (m *Module) addRefs(ctx context.Context, docID string, refs []ref) {
	for _, r := range refs {
		if _, err := m.services.Call(ctx, "DmsDocumentRef", "create", map[string]any{"data": map[string]any{"document_id": docID, "object": r.Object, "object_key": r.Key}}); err != nil {
			m.log.Debug("Bezug am Dokument", "document", docID, "object", r.Object, "error", err)
		}
	}
}

// diary: Tagebuch des Mietverhältnisses (Vorgangsart am Postfach) finden bzw. anlegen.
func (m *Module) diary(ctx context.Context, b *box, contract, partner string) (string, bool, error) {
	if b.DiaryType == "" {
		return "", false, crud.Invalid("Postfach %s: Vorgangsart des Tagebuchs fehlt (Einstellung am Postfach)", b.Code)
	}
	contract = strings.TrimPrefix(contract, b.CC+"|")
	items, err := m.list(ctx, "Process", map[string]any{"company_code": b.CC, "process_type": b.DiaryType, "contract_id": contract}, 10)
	if err != nil {
		return "", false, err
	}
	for _, it := range items {
		if crud.Str(it["contract_id"]) == contract {
			return crud.Str(it["process_id"]), false, nil
		}
	}
	subject := "Tagebuch " + contract
	if resp, err := m.services.Call(ctx, "Contract", "get", map[string]any{"id": b.CC + "|" + contract}); err == nil {
		var c struct {
			Designation string `json:"designation"`
		}
		if sdk.Decode(resp.Payload, &c) == nil && c.Designation != "" {
			subject = "Tagebuch " + c.Designation
		}
	}
	id, err := m.createProcess(ctx, b.CC, b.DiaryType, subject, contract, partner)
	return id, true, err
}

func (m *Module) createProcess(ctx context.Context, cc, ptype, subject, contract, partner string) (string, error) {
	data := map[string]any{"company_code": cc, "process_type": ptype, "subject": subject}
	if contract != "" {
		data["contract_id"] = strings.TrimPrefix(contract, cc+"|")
	}
	if partner != "" {
		data["partner_id"] = partner
	}
	resp, err := m.services.Call(ctx, "Process", "create", map[string]any{"data": data})
	if err != nil {
		return "", fmt.Errorf("Vorgang anlegen: %w", err)
	}
	var out struct {
		ProcessID string `json:"process_id"`
	}
	if err := sdk.Decode(resp.Payload, &out); err != nil || out.ProcessID == "" {
		return "", fmt.Errorf("Vorgang anlegen: keine Nummer erhalten")
	}
	return out.ProcessID, nil
}

// entryText: Kopf und Text der Mail für den Verlauf.
func entryText(row *msgRow, pm *mailbox.Mail) string {
	var b strings.Builder
	if row.Dir == dirOut {
		b.WriteString("E-Mail an " + firstNonEmpty(row.Recipients, "?"))
	} else {
		b.WriteString("E-Mail von " + firstNonEmpty(pm.From.String(), row.SenderEmail, "?"))
	}
	if row.Parent != "" {
		b.WriteString(" (weitergeleitet)")
	}
	if pm.Subject != "" {
		b.WriteString("\nBetreff: " + pm.Subject)
	}
	text := strings.TrimSpace(pm.Text)
	if r := []rune(text); len(r) > entryTextMax {
		text = string(r[:entryTextMax]) + " … (vollständig im DMS)"
	}
	if text != "" {
		b.WriteString("\n\n" + text)
	}
	return b.String()
}

func eventAt(d time.Time) string {
	if d.IsZero() {
		return ""
	}
	return d.UTC().Format(time.RFC3339)
}

// partSummary: Hinweis in der Maske, welche Teile übernommen werden.
func (m *Module) partSummary(ctx context.Context, row *msgRow) (string, error) {
	res, err := m.db.Query(ctx, "SELECT name, take FROM mail__part WHERE company_code = ? AND msg_id = ? ORDER BY part_no", row.CC, row.ID)
	if err != nil || len(res.Rows) == 0 {
		return "", err
	}
	var take []string
	skip := 0
	for _, r := range res.Rows {
		if toBool(r[1]) {
			take = append(take, crud.Str(r[0]))
		} else {
			skip++
		}
	}
	s := "Anhänge ins DMS: "
	if len(take) == 0 {
		s += "keine"
	} else {
		s += strings.Join(take, ", ")
	}
	if skip > 0 {
		s += fmt.Sprintf(" (%d nicht ausgewählt – unter „Anhänge und Bilder“ änderbar)", skip)
	}
	return s, nil
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// deleteHint: Hinweis zum zweiten Schritt des Löschens.
func deleteHint(b *box) string {
	if !b.DeleteAllowed {
		return " (gelöscht wird erst, wenn am Postfach „Löschen im Postfach erlaubt“ angekreuzt ist – dann „Vorgemerkte im Postfach löschen“)"
	}
	return " (in den Papierkorb mit „Vorgemerkte im Postfach löschen“)"
}
