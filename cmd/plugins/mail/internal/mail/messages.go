package mail

import (
	"context"
	"encoding/base64"
	"fmt"
	"mime"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox"
)

var msgStatus = []metamodel.Option{
	{Value: stOpen, Label: "offen", Tone: metamodel.ToneInfo},
	{Value: stRelevant, Label: "relevant (Partner)", Tone: metamodel.ToneSuccess},
}

// Stand einer Mail in der Liste (seit 0.20.0): wie der Status, aber mit „vorgemerkt“ – dann
// fehlt nur noch „Ablegen“, und die Zeile ist hinterlegt.
const stPlanned = "PLANNED"

var stageOptions = append([]metamodel.Option{{Value: stPlanned, Label: "vorgemerkt", Tone: metamodel.ToneAttention}}, msgStatus...)

var dirOptions = []metamodel.Option{{Value: dirIn, Label: "Eingang"}, {Value: dirOut, Label: "Gesendet"}}

var fwdOptions = []metamodel.Option{{Value: "ATTACHED", Label: "als Anhang weitergeleitet"}, {Value: "INLINE", Label: "im Text weitergeleitet"}}

// Felder der Aktionen (Zuordnen …).
var (
	assignFields  = []string{"sel_process", "sel_contract", "sel_target", "sel_partner", "sel_handling", "sel_file_account", "sel_delete", "sel_note"}
	diaryFields   = []string{"sel_contract", "sel_target", "sel_partner", "sel_handling", "sel_file_account", "sel_delete", "sel_note"}
	newProcFields = []string{"sel_type", "sel_subject", "sel_contract", "sel_target", "sel_partner", "sel_handling", "sel_file_account", "sel_delete", "sel_note"}
	dmsFields     = []string{"sel_contract", "sel_target", "sel_partner", "sel_handling", "sel_file_account", "sel_delete", "sel_note"}
	// seit 0.3.0
	alwaysFields     = []string{"rule_criterion", "rule_value", "rule_result", "rule_this_box"}
	partnerNewFields = []string{"pn_type", "pn_name1", "pn_name2", "pn_group", "pn_comm_type"}
	partnerAddFields = []string{"sel_partner", "pn_comm_type"}
)

var alwaysCritOptions = []metamodel.Option{
	{Value: critSender, Label: "dieser Absender (bei Gesendet: dieser Empfänger)"},
	{Value: critDomain, Label: "diese Domain"},
	{Value: critSubject, Label: "Betreff enthält …"},
}

func (m *Module) message() *crud.Entity {
	return &crud.Entity{
		Object: messageObject, Title: "Posteingang", Icon: "icon-mail", Table: "mail__message", Section: "Posteingang", ReadOnly: true,
		Keys: []string{"company_code", "msg_id"}, Order: "company_code, mail_date DESC, msg_id", TitleField: "subject",
		Filters: []string{"company_code", "mailbox", "folder", "status", "planned", "direction", "partner_id", "parent_id", "seen_id"},
		FilterExpr: map[string]func(v any) (string, []any){"planned": func(v any) (string, []any) {
			if toBool(v) {
				return "COALESCE(plan_label, '') <> ''", nil
			}
			return "COALESCE(plan_label, '') = ''", nil
		}},
		// seit 0.20.0: mehrzeilig – Stand und Aktionen stehen ohne Blättern neben der Mail
		ListLayout: &metamodel.ListLayout{Lead: []string{"stage", "datum"},
			Lines:  [][]string{{"von", "direction"}, {"subject", "parts"}, {"plan_label"}, {"partner_id"}},
			Labels: []string{"parts", "plan_label", "partner_id"}},
		Search: []string{"subject", "sender_name", "sender_email", "recipients", "body"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, ReadOnly: true, Lookup: lookupCC},
			{Key: "msg_id", Label: "ID", Type: tText, ReadOnly: true},
			{Key: "datum", Label: "Datum", Type: tText, ReadOnly: true, Virtual: true, Listable: true},
			{Key: "stage", Label: "Stand", Help: "Vorgemerkt: die Ablage steht fest, „Ablegen“ führt sie aus", Type: tSel, ReadOnly: true, Virtual: true, Listable: true, Options: stageOptions},
			{Key: "planned", Label: "Vorgemerkt", Type: tBool, Virtual: true, FilterOnly: true},
			{Key: "direction", Label: "Richtung", Type: tSel, ReadOnly: true, Listable: true, Options: dirOptions},
			// seit 0.3.3: Name und Adresse zusammen; bei gesendeten Mails der Empfänger
			{Key: "von", Label: "Von / an", Type: tText, ReadOnly: true, Virtual: true, Listable: true},
			{Key: "sender_name", Label: "Name des Absenders", Type: tText, ReadOnly: true},
			{Key: "sender_email", Label: "Adresse des Absenders", Type: tText, ReadOnly: true},
			{Key: "recipients", Label: "An", Type: tText, ReadOnly: true},
			{Key: "cc", Label: "Kopie an", Type: tText, ReadOnly: true},
			{Key: "subject", Label: "Betreff", Type: tText, ReadOnly: true, Listable: true, Wide: true},
			{Key: "status", Label: "Status", Type: tSel, ReadOnly: true, Options: msgStatus},
			{Key: "partner_id", Label: "Geschäftspartner", Short: "Partner", Type: tText, ReadOnly: true, Listable: true, Lookup: lookupPartner},
			{Key: "plan_label", Label: "Ablage", Short: "Ablage", Help: "Vorgemerkt\nMit „Vorgang zuordnen …“, „Ins Tagebuch …“, „Neuer Vorgang …“ oder „Nur ins DMS …“ vorgemerkt; „Ablegen“ legt die Mail so ab und nimmt sie aus der Liste", Type: tText, ReadOnly: true, Listable: true, Wide: true},
			{Key: "plan_process", Label: "Vorgang", Help: "Vorgemerkt", Type: tText, ReadOnly: true, Lookup: lookupProcess},
			{Key: "plan_contract", Label: "Vertrag", Help: "Vorgemerkt\nGewählt oder aus dem Vorgang", Type: tText, ReadOnly: true, Lookup: lookupContract},
			{Key: "reason", Label: "Begründung", Type: tText, ReadOnly: true},
			{Key: "body", Label: "Text", Type: tArea, ReadOnly: true, Wide: true},
			{Key: "parts", Label: "Anhänge und Bilder", Short: "Teile", Type: tNum, ReadOnly: true, Listable: true},
			{Key: "forwarded", Label: "Weitergeleitete Mails darin", Short: "Weitergel.", Type: tNum, ReadOnly: true},
			{Key: "forward_kind", Label: "Weitergeleitet", Type: tSel, ReadOnly: true, Options: fwdOptions},
			{Key: "parent_id", Label: "Weitergeleitet in der Mail", Type: tText, ReadOnly: true, Lookup: &metamodel.Lookup{Object: messageObject, ValueField: "msg_id", LabelFields: []string{"subject"}, Filters: ccFilter}},
			{Key: "mailbox", Label: "Postfach", Type: tText, ReadOnly: true, Lookup: lookupMailbox},
			{Key: "folder", Label: "Ordner", Type: tText, ReadOnly: true},
			{Key: "mail_date", Label: "Datum (UTC)", Type: tText, ReadOnly: true},
			{Key: "size", Label: "Größe (Bytes)", Type: tNum, ReadOnly: true},
			{Key: "from_html", Label: "Text aus HTML", Type: tBool, ReadOnly: true},
			{Key: "newsletter", Label: "Newsletter (Abmeldelink)", Type: tBool, ReadOnly: true},
			{Key: "message_ident", Label: "Message-ID", Type: tText, ReadOnly: true},
			{Key: "in_reply_to", Label: "Antwort auf (Message-ID)", Type: tText, ReadOnly: true},
			{Key: "seen_id", Label: "Gedächtnis", Type: tText, ReadOnly: true},
			// Felder der Aktionen
			{Key: "sel_process", Label: "Vorgang", Help: "Vertrag und Geschäftspartner kommen aus dem Vorgang, wenn sie leer sind", Type: tText, ActionOnly: true, Lookup: lookupProcess, Trigger: true},
			{Key: "sel_type", Label: "Vorgangsart", Type: tText, ActionOnly: true, Lookup: lookupProcessType},
			{Key: "sel_subject", Label: "Betreff des Vorgangs", Type: tText, ActionOnly: true, Wide: true},
			{Key: "sel_contract", Label: "Vertrag", Type: tText, ActionOnly: true, Lookup: lookupContract},
			{Key: "sel_partner", Label: "Geschäftspartner", Type: tText, ActionOnly: true, Lookup: lookupPartner},
			{Key: "sel_handling", Label: "Verfahren für alle Anhänge", Type: tText, ActionOnly: true, Lookup: lookupHandling,
				Help: "Gilt für alle Anhänge der Mail außer eingebetteten Bildern und technischen Anhängen (Signaturen).\nLeer = wie an den Anhängen vorgemerkt"},
			{Key: "sel_file_account", Label: "Ersatzablage", Help: "Nur wenn das DMS keine Ablage findet: hierhin kommen dann die Mail und ihre direkt abgelegten Anhänge.\nLeer = „Ablage empfangener Mails“ am Postfach", Type: tText, ActionOnly: true, Lookup: lookupFileAccount},
			{Key: "sel_delete", Label: "Danach im Postfach löschen", Help: "Vormerken", Type: tBool, ActionOnly: true},
			{Key: "sel_note", Label: "Bemerkung (im DMS)", Type: tText, ActionOnly: true, Wide: true},
			{Key: "sel_target", Label: "Weiterer Bezug (Zuordnungsziel)", Short: "Ziel", Type: tSel, ActionOnly: true, Trigger: true},
			// „Immer so“ (seit 0.3.0)
			{Key: "rule_criterion", Label: "Merkmal", Type: tSel, ActionOnly: true, Required: true, Options: alwaysCritOptions},
			{Key: "rule_value", Label: "Text im Betreff", Help: "Nur bei „Betreff enthält“", Type: tText, ActionOnly: true, Wide: true,
				ShowIf: &metamodel.Condition{Field: "rule_criterion", Values: []string{critSubject}}, RequiredIf: &metamodel.Condition{Field: "rule_criterion", Values: []string{critSubject}}},
			{Key: "rule_result", Label: "Ergebnis", Type: tSel, ActionOnly: true, Required: true, Options: resultOptions},
			{Key: "rule_this_box", Label: "Nur für dieses Postfach", Type: tBool, ActionOnly: true},
			// Partner aus der Mail (seit 0.3.0)
			{Key: "pn_type", Label: "Art", Type: tSel, ActionOnly: true, Required: true, Options: partnerTypeOptions},
			{Key: "pn_name1", Label: "Name 1", Help: "Nachname bzw. Firma", Type: tText, ActionOnly: true, Required: true},
			{Key: "pn_name2", Label: "Name 2", Help: "Vorname bzw. Zusatz", Type: tText, ActionOnly: true},
			{Key: "pn_group", Label: "Partnergruppe", Help: "Leer = Vorgabe", Type: tText, ActionOnly: true, Lookup: lookupPartnerGroup},
			{Key: "pn_comm_type", Label: "Kommunikationstyp der Mailadresse", Type: tText, ActionOnly: true, Required: true, Lookup: lookupCommType},
		},
		Sections: []metamodel.SectionDefinition{
			{Key: "teile", Title: "Anhänge und Bilder", Relation: &metamodel.Relation{Object: partObject, ForeignKey: "msg_id",
				Match: map[string]string{"company_code": "company_code", "msg_id": "msg_id"}, Columns: []string{"part_no", "name", "size", "inline", "handling", "take", "doc_type", "contract_id"}}},
			{Key: "weitergeleitet", Title: "Weitergeleitete Mails", Relation: &metamodel.Relation{Object: messageObject, ForeignKey: "parent_id",
				Match: map[string]string{"company_code": "company_code", "parent_id": "msg_id"}, Columns: []string{"datum", "von", "subject", "status", "partner_id"}}},
		},
		Actions: []crud.Action{
			// seit 0.6.0: vorgemerkte Ablage ausführen; steht vorn, nur bei vorgemerkten Mails
			{ActionConfig: metamodel.ActionConfig{Name: "file", Label: "Ablegen", Icon: "icon-archive", Record: true, Bulk: true}, Handle: m.fileAction},
			{ActionConfig: metamodel.ActionConfig{Name: "assign", Label: "Vorgang zuordnen …", Icon: "icon-link", Record: true, FormState: true, Fields: assignFields,
				Requires: []string{"Process"}, Bulk: true}, Handle: m.planAction(actAssign)},
			// seit 0.5.6 vorn: ohne „Weitere ▾“ sichtbar
			{ActionConfig: metamodel.ActionConfig{Name: "reply", Label: "Antworten …", Icon: "icon-reply", Record: true}, Handle: m.replyAction},
			{ActionConfig: metamodel.ActionConfig{Name: "diary", Label: "Ins Tagebuch …", Icon: "icon-book", Record: true, FormState: true, Fields: diaryFields,
				Requires: []string{"Process", "Contract"}, Bulk: true}, Handle: m.planAction(actDiary)},
			{ActionConfig: metamodel.ActionConfig{Name: "newProcess", Label: "Neuer Vorgang …", Icon: "icon-plus", Record: true, FormState: true, Fields: newProcFields,
				Requires: []string{"Process"}}, Handle: m.planAction(actNew)},
			{ActionConfig: metamodel.ActionConfig{Name: "dmsOnly", Label: "Nur ins DMS …", Icon: "icon-file", Record: true, FormState: true, Fields: dmsFields, Bulk: true},
				Handle: m.planAction(actDMS)},
			{ActionConfig: metamodel.ActionConfig{Name: "unplan", Label: "Vormerkung aufheben", Icon: "icon-x", Record: true, Bulk: true}, Handle: m.unplanAction},
			{ActionConfig: metamodel.ActionConfig{Name: "irrelevant", Label: "Irrelevant", Icon: "icon-x", Record: true, Bulk: true},
				Handle: m.decideAction(actIrrelevant)},
			{ActionConfig: metamodel.ActionConfig{Name: "irrelevantDelete", Label: "Irrelevant und löschen", Icon: "icon-trash", Record: true, Bulk: true,
				Confirm: "Aus der Liste nehmen und zum Löschen im Postfach vormerken? Gelöscht (in den Papierkorb) wird erst mit „Vorgemerkte im Postfach löschen“."},
				Handle: m.decideAction(actIrrelevantDelete)},
			// seit 0.3.1: an der Liste
			{ActionConfig: metamodel.ActionConfig{Name: "refresh", Label: "Aktualisieren", Icon: "icon-refresh"}, Handle: m.refreshAction},
			{ActionConfig: metamodel.ActionConfig{Name: "trashAll", Label: "Vorgemerkte im Postfach löschen", Icon: "icon-trash",
				Confirm: "Alle zum Löschen vorgemerkten Mails in den Papierkorb des Postfachs verschieben (nur Postfächer, die Löschen erlauben)? Dort lassen sie sich noch zurückholen."},
				Handle: m.trashAllAction},
			{ActionConfig: metamodel.ActionConfig{Name: "always", Label: "Immer so …", Icon: "icon-filter", Record: true, FormState: true, Fields: alwaysFields},
				Handle: m.alwaysAction},
			{ActionConfig: metamodel.ActionConfig{Name: "partnerNew", Label: "Partner anlegen …", Icon: "icon-user-plus", Record: true, FormState: true, Fields: partnerNewFields,
				Requires: []string{"BusinessPartner"}}, Handle: m.partnerFromMailAction(true)},
			{ActionConfig: metamodel.ActionConfig{Name: "partnerAdd", Label: "Adresse an Partner …", Icon: "icon-user", Record: true, FormState: true, Fields: partnerAddFields,
				Requires: []string{"BusinessPartner"}}, Handle: m.partnerFromMailAction(false)},
			{ActionConfig: metamodel.ActionConfig{Name: "handlingAll", Label: "Verfahren für Anhänge …", Icon: "icon-paperclip", Record: true, Bulk: true, Fields: []string{"sel_handling"}},
				Handle: m.handlingAllAction},
			{ActionConfig: metamodel.ActionConfig{Name: "original", Label: "Original herunterladen (.eml)", Icon: "icon-download", Record: true}, Handle: m.originalAction},
		},
		Decorate: func(ctx context.Context, rec crud.Record) error {
			if t, err := time.Parse(time.RFC3339, crud.Str(rec["mail_date"])); err == nil {
				rec["datum"] = germanTime(t)
			}
			rec["von"] = fromLabel(rec)
			// seit 0.20.0: nur die Aktionen, die zum Stand passen
			if crud.Str(rec["plan_label"]) != "" {
				rec["stage"] = stPlanned
			} else {
				rec["stage"] = rec["status"]
				rec["_hidden_actions"] = []any{"file", "unplan"}
			}
			return nil
		},
		FormState: m.messageFormState,
		Access:    access(),
	}
}

func (m *Module) part() *crud.Entity {
	return &crud.Entity{
		Object: partObject, Title: "Anhänge und Bilder", Icon: "icon-paperclip", Table: "mail__part", Section: "Posteingang", NoCreate: true,
		Keys: []string{"company_code", "msg_id", "part_no"}, Order: "company_code, msg_id, part_no", TitleField: "name",
		Filters: []string{"company_code", "msg_id"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, ReadOnly: true, Lookup: lookupCC},
			{Key: "msg_id", Label: "Mail", Type: tText, ReadOnly: true, Lookup: &metamodel.Lookup{Object: messageObject, ValueField: "msg_id", LabelFields: []string{"subject"}, Filters: ccFilter}},
			{Key: "part_no", Label: "Nr.", Type: tNum, ReadOnly: true, Listable: true},
			{Key: "name", Label: "Datei", Type: tText, ReadOnly: true, Listable: true},
			{Key: "content_type", Label: "Art", Type: tText, ReadOnly: true, Listable: true},
			{Key: "size_label", Label: "Größe", Type: tText, ReadOnly: true, Virtual: true, Listable: true},
			{Key: "size", Label: "Größe (Bytes)", Type: tNum, ReadOnly: true},
			{Key: "inline", Label: "Eingebettet", Type: tBool, ReadOnly: true, Listable: true},
			{Key: "handling", Label: "Verfahren", Help: "Leer = „Übernehmen“ bzw. „Über den DMS-Eingang“ wie unten", Short: "Verfahren", Type: tText, Listable: true, Lookup: lookupHandling},
			{Key: "take", Label: "Beim Zuordnen ins DMS übernehmen", Short: "Übernehmen", Type: tBool, Listable: true},
			{Key: "workflow", Label: "Über den DMS-Eingang", Help: "Workflow (Erkennung, Rechnung, Buchung) statt direkt ablegen", Short: "Workflow", Type: tBool, Listable: true},
			{Key: "doc_type", Label: "Dokumentart", Help: "Beim direkten Ablegen; leer = wie die Mail", Short: "Dokumentart", Type: tText, Listable: true, Lookup: lookupDocType},
			{Key: "contract_id", Label: "Weiterer Bezug: Vertrag", Short: "Vertrag", Type: tText, Lookup: lookupContract, Group: "Eigene Bezüge (zusätzlich zu denen der Mail)"},
			{Key: "equipment_id", Label: "Weiterer Bezug: Anlage", Short: "Anlage", Type: tText, Lookup: lookupEquipment, Group: "Eigene Bezüge (zusätzlich zu denen der Mail)"},
			{Key: "point_id", Label: "Weiterer Bezug: Zähler (Messpunkt)", Short: "Zähler", Type: tText, Lookup: lookupPoint, Group: "Eigene Bezüge (zusätzlich zu denen der Mail)"},
			{Key: "asset_id", Label: "Weiterer Bezug: Objekt", Short: "Objekt", Type: tText, Lookup: lookupAsset, Group: "Eigene Bezüge (zusätzlich zu denen der Mail)"},
			{Key: "note", Label: "Bemerkung (im DMS)", Type: tText, Wide: true},
			{Key: "content_id", Label: "Content-ID", Type: tText, ReadOnly: true},
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "show", Label: "Herunterladen", Icon: "icon-download", Record: true}, Handle: m.partShowAction},
		},
		// seit 0.3.2: Bilder, PDF und Text gleich in der Detailansicht (Viewer), ohne Herunterladen
		Sections: []metamodel.SectionDefinition{
			{Key: "ansicht", Title: "Ansicht", Viewer: true},
			{Key: "datei", Title: "Datei", Fields: []string{"company_code", "msg_id", "part_no", "name", "content_type", "size_label", "inline", "content_id"}},
			{Key: "ablage", Title: "Ablage im DMS", Fields: []string{"handling", "take", "workflow", "doc_type", "note"}},
			{Key: "bezuege", Title: "Eigene Bezüge (zusätzlich zu denen der Mail)", Fields: []string{"contract_id", "equipment_id", "point_id", "asset_id"}},
		},
		Routes: map[string]module.HandlerFunc{metamodel.ContentAction: m.partContentAction},
		Decorate: func(ctx context.Context, rec crud.Record) error {
			rec["size_label"] = germanSize(toInt(rec["size"]))
			return nil
		},
		FormState: m.partFormState,
		Access:    access(),
		CheckRecord: func(ctx context.Context, action string, rec crud.Record) error {
			return requireWrite(ctx, messageObject, "assign", crud.Str(rec["company_code"]))
		},
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			for _, k := range []string{"doc_type", "contract_id", "equipment_id", "point_id", "asset_id"} {
				rec[k] = nilIfEmpty(strings.TrimSpace(crud.Str(rec[k])))
			}
			if rec["doc_type"] != nil {
				rec["doc_type"] = trimUpper(rec["doc_type"])
			}
			return nil
		},
	}
}

// --- Masken ------------------------------------------------------------------------

var processNoRe = regexp.MustCompile(`\b[A-Z]{2,4}-\d{4}-\d{4}\b`)

func (m *Module) messageFormState(ctx context.Context, req metamodel.FormStateRequest) (metamodel.FormState, error) {
	st := metamodel.FormState{Fields: map[string]metamodel.FieldState{}}
	if req.Mode != "action" || req.ID == "" {
		return st, nil
	}
	row, err := m.loadMessage(ctx, req.ID)
	if err != nil {
		st.Message = err.Error()
		return st, nil
	}
	b, err := m.loadBox(ctx, row.CC, row.Mailbox, false)
	if err != nil {
		st.Message = err.Error()
		return st, nil
	}
	set := func(k, v string) {
		if v != "" && req.Values[k] == "" {
			st.Fields[k] = metamodel.FieldState{Value: ptr(v)}
		}
	}
	var hints []string
	switch req.Action {
	case "always":
		set("rule_criterion", critSender)
		set("rule_result", resIrrelevant)
		if _, email := mailAddress(row); email != "" {
			st.Message = "Absender: " + email
		}
		return st, nil
	case "partnerNew", "partnerAdd":
		m.partnerFormState(ctx, row, &st, req.Values, req.Action)
		if req.Action == "partnerAdd" {
			st.Fields["sel_partner"] = metamodel.FieldState{Required: ptr(true)}
		}
		return st, nil
	}
	partner := row.Partner
	if partner == "" { // Partner bzw. Adresse inzwischen angelegt
		partner = rowPartner(b, row, m.partnerIdx(ctx))
	}
	set("sel_partner", partner)
	m.targetState(ctx, &st, req.Values)
	switch req.Action {
	case "assign":
		st.Fields["sel_process"] = metamodel.FieldState{Required: ptr(true)}
		pid := req.Values["sel_process"]
		if pv, _ := m.planValues(ctx, row, req.Action); pid == "" {
			pid = pv["sel_process"]
		}
		if id, why := m.suggestProcess(ctx, row); id != "" {
			set("sel_process", id)
			hints = append(hints, why)
			if pid == "" {
				pid = id
			}
		}
		// seit 0.6.1: Vertrag und Partner aus dem Vorgang (nur leere Felder)
		if pid != "" {
			contract, partner := m.processRefs(ctx, row.CC, pid)
			if c := req.Values["sel_contract"]; c != "" {
				contract = c
			}
			if partner == "" {
				partner = m.contractPartner(ctx, row.CC, contract)
			}
			set("sel_contract", contract)
			set("sel_partner", partner)
		}
	case "diary":
		st.Fields["sel_contract"] = metamodel.FieldState{Required: ptr(true)}
		if b.DiaryType == "" {
			hints = append(hints, "Am Postfach fehlt die Vorgangsart des Tagebuchs")
		}
	case "newProcess":
		st.Fields["sel_type"] = metamodel.FieldState{Required: ptr(true)}
		set("sel_type", b.ProcessType)
		set("sel_subject", row.Subject)
	}
	if row.Parent != "" {
		st.Fields["sel_delete"] = metamodel.FieldState{Visible: ptr(false)}
	}
	if !m.available(ctx, "Contract") {
		st.Fields["sel_contract"] = metamodel.FieldState{Visible: ptr(false)}
	}
	if !m.available(ctx, "BusinessPartner") {
		st.Fields["sel_partner"] = metamodel.FieldState{Visible: ptr(false)}
	}
	if row.Reason != "" {
		hints = append(hints, row.Reason)
	}
	if n, _ := m.openInner(ctx, row); n > 0 && row.Parent == "" && req.Action != "irrelevant" {
		hints = append(hints, fmt.Sprintf("%d weitergeleitete Mail(s) darin noch offen – bitte zuerst entscheiden", n))
	}
	if takes, _ := m.partSummary(ctx, row); takes != "" {
		hints = append(hints, takes)
	}
	// seit 0.6.0: vorgemerkte Ablage derselben Aktion vorbelegen (vor den Vorschlägen)
	planned, planLabel := m.planValues(ctx, row, req.Action)
	for k, v := range planned {
		if v == "" || req.Values[k] != "" {
			continue
		}
		fs := st.Fields[k]
		fs.Value = ptr(v)
		st.Fields[k] = fs
	}
	// seit 0.23.0: Ablage schon hier zeigen bzw. verlangen
	if h := m.handlingSummary(ctx, row); h != "" {
		hints = append(hints, h)
	}
	if a, ok := planOf(req.Action); ok && (a == actAssign || a == actDMS) {
		d := map[string]any{}
		for _, k := range []string{"sel_process", "sel_contract", "sel_target", "sel_partner", "sel_file_account", "sel_handling", "sel_target_key"} {
			v := req.Values[k]
			if fs := st.Fields[k]; v == "" && fs.Value != nil {
				v = *fs.Value
			}
			if v != "" {
				d[k] = v
			}
		}
		if f, err := m.checkFiling(ctx, b, row, a, d); err == nil {
			if len(f.Missing) > 0 {
				fs := st.Fields["sel_file_account"]
				fs.Required = ptr(true)
				st.Fields["sel_file_account"] = fs
				hints = append([]string{"Keine Ablage gefunden für " + strings.Join(f.Missing, ", ") + " – bitte eine Ersatzablage wählen"}, hints...)
			} else if f.Account != "" {
				hints = append(hints, "Ablage der Mail: "+f.Account)
			}
		}
	}
	if planLabel != "" {
		hints = append([]string{"Vorgemerkt: " + planLabel}, hints...)
	}
	st.Message = strings.Join(hints, " · ")
	return st, nil
}

// suggestProcess: Vorgangsnummer im Betreff bzw. Antwort auf eine schon zugeordnete Mail.
func (m *Module) suggestProcess(ctx context.Context, row *msgRow) (string, string) {
	for _, id := range processNoRe.FindAllString(row.Subject, -1) {
		if _, err := m.services.Call(ctx, "Process", "get", map[string]any{"id": row.CC + "|" + id}); err == nil {
			return id, "Vorgang " + id + " steht im Betreff"
		}
	}
	if row.InReplyTo != "" {
		// Antwort auf eine Mail aus dem Postausgang
		if r, err := m.one(ctx, "SELECT process_id FROM mail__outgoing WHERE company_code = ? AND message_ident = ? AND process_id IS NOT NULL", row.CC, row.InReplyTo); err == nil && r != nil {
			id := crud.Str(r[0])
			return id, "Antwort auf die gesendete Mail im Vorgang " + id
		}
		r, err := m.one(ctx, "SELECT refs FROM mail__seen WHERE company_code = ? AND mailbox = ? AND message_ident = ? AND decision = ?", row.CC, row.Mailbox, row.InReplyTo, decDone)
		if err == nil && r != nil {
			for _, ref := range strings.Split(crud.Str(r[0]), ", ") {
				if id, ok := strings.CutPrefix(ref, "Process "); ok {
					return id, "Antwort auf eine Mail im Vorgang " + id
				}
			}
		}
	}
	return "", ""
}

func (m *Module) partFormState(ctx context.Context, req metamodel.FormStateRequest) (metamodel.FormState, error) {
	st := metamodel.FormState{Fields: map[string]metamodel.FieldState{}}
	for k, obj := range map[string]string{"contract_id": "Contract", "equipment_id": "TechObject", "point_id": "MeterPoint", "asset_id": "Asset"} {
		if !m.available(ctx, obj) {
			st.Fields[k] = metamodel.FieldState{Visible: ptr(false)}
		}
	}
	return st, nil
}

// --- Mail im Fenster ---------------------------------------------------------------

type msgRow struct {
	CC, ID, Seen, Mailbox, Folder, Parent, Path, Dir, Status    string
	Subject, SenderName, SenderEmail, Recipients, Partner, Body string
	Reason, InReplyTo, Kind                                     string
	Date                                                        time.Time
}

func (m *Module) loadMessage(ctx context.Context, id string) (*msgRow, error) {
	cc, mid, err := splitKey(id, "Mail")
	if err != nil {
		return nil, err
	}
	r, err := m.one(ctx, `SELECT seen_id, mailbox, folder, COALESCE(parent_id, ''), COALESCE(fwd_path, ''), direction, status, COALESCE(subject, ''),
		COALESCE(sender_name, ''), COALESCE(sender_email, ''), COALESCE(recipients, ''), COALESCE(partner_id, ''), COALESCE(body, ''), COALESCE(reason, ''),
		COALESCE(in_reply_to, ''), COALESCE(forward_kind, ''), COALESCE(mail_date, '') FROM mail__message WHERE company_code = ? AND msg_id = ?`, cc, mid)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, crud.Invalid("Mail %s ist nicht (mehr) in der Liste", mid)
	}
	row := &msgRow{CC: cc, ID: mid}
	for i, p := range []*string{&row.Seen, &row.Mailbox, &row.Folder, &row.Parent, &row.Path, &row.Dir, &row.Status, &row.Subject, &row.SenderName,
		&row.SenderEmail, &row.Recipients, &row.Partner, &row.Body, &row.Reason, &row.InReplyTo, &row.Kind} {
		*p = crud.Str(r[i])
	}
	row.Date, _ = time.Parse(time.RFC3339, crud.Str(r[16]))
	return row, nil
}

func (m *Module) openInner(ctx context.Context, row *msgRow) (int, error) {
	r, err := m.one(ctx, "SELECT COUNT(*) FROM mail__message WHERE company_code = ? AND parent_id = ?", row.CC, row.ID)
	if err != nil || r == nil {
		return 0, err
	}
	return toInt(r[0]), nil
}

// parsed: die Mail (bzw. die weitergeleitete) aus dem Original der äußeren Mail; outer =
// Original der äußeren Mail.
func (m *Module) parsed(ctx context.Context, row *msgRow) (*mailbox.Mail, []byte, error) {
	r, err := m.one(ctx, "SELECT raw_gz FROM mail__message WHERE company_code = ? AND seen_id = ? AND parent_id IS NULL", row.CC, row.Seen)
	if err != nil {
		return nil, nil, err
	}
	if r == nil || crud.Str(r[0]) == "" {
		return nil, nil, crud.Invalid("Original der Mail fehlt")
	}
	raw, err := gunzipB64(crud.Str(r[0]))
	if err != nil {
		return nil, nil, err
	}
	pm, err := mailbox.Parse(raw, mailbox.Options{})
	if err != nil {
		return nil, raw, crud.Invalid("Mail nicht lesbar: %v", err)
	}
	if row.Path == "" {
		return pm, raw, nil
	}
	for _, s := range strings.Split(row.Path, ".") {
		i, _ := strconv.Atoi(s)
		if i < 0 || i >= len(pm.Forwarded) {
			return nil, raw, crud.Invalid("weitergeleitete Mail %s nicht gefunden", row.Path)
		}
		pm = pm.Forwarded[i]
	}
	return pm, raw, nil
}

func (m *Module) originalAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	row, err := m.loadMessage(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if ok, err := sdk.CheckAccess(ctx, mailboxObject, "read", row.CC); err != nil || !ok {
		return sdk.Response{}, fmt.Errorf("%w: Posteingang im Buchungskreis %s", sdk.ErrPermissionDenied, row.CC)
	}
	pm, raw, err := m.parsed(ctx, row)
	if err != nil {
		return sdk.Response{}, err
	}
	eml := raw
	if pm.Raw != nil && !pm.Inline {
		eml = pm.Raw
	}
	return sdk.Response{Payload: map[string]any{"message": "Original der Mail",
		"download": metamodel.Content{Content: base64.StdEncoding.EncodeToString(eml), ContentType: "message/rfc822", FileName: emlName(pm.Subject, row.Date)}}}, nil
}

func (m *Module) partShowAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	c, err := m.partContent(ctx, req)
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": c.FileName, "download": c}}, nil
}

// partContentAction: Inhalt eines Anhangs für den Viewer (metamodel.ContentAction).
func (m *Module) partContentAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	c, err := m.partContent(ctx, req)
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: c}, nil
}

func (m *Module) partContent(ctx context.Context, req sdk.Request) (metamodel.Content, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return metamodel.Content{}, err
	}
	parts := strings.Split(in.ID, "|")
	if len(parts) != 3 {
		return metamodel.Content{}, crud.Invalid("Teil %q: Buchungskreis|Mail|Nr. erwartet", in.ID)
	}
	row, err := m.loadMessage(ctx, parts[0]+"|"+parts[1])
	if err != nil {
		return metamodel.Content{}, err
	}
	if ok, err := sdk.CheckAccess(ctx, mailboxObject, "read", row.CC); err != nil || !ok {
		return metamodel.Content{}, fmt.Errorf("%w: Posteingang im Buchungskreis %s", sdk.ErrPermissionDenied, row.CC)
	}
	pm, _, err := m.parsed(ctx, row)
	if err != nil {
		return metamodel.Content{}, err
	}
	no, _ := strconv.Atoi(parts[2])
	for _, p := range pm.Parts {
		if p.No == no {
			return metamodel.Content{Content: base64.StdEncoding.EncodeToString(p.Data), ContentType: partType(p.ContentType, p.Name, p.Data), FileName: p.Name}, nil
		}
	}
	return metamodel.Content{}, crud.Invalid("Teil %d nicht gefunden", no)
}

// partType: Art eines Anhangs; fehlt sie oder ist sie allgemein (application/octet-stream),
// nach Dateiendung bzw. Inhalt – damit z. B. ein als octet-stream geschicktes Foto im
// Viewer erscheint.
func partType(ct, name string, data []byte) string {
	t, _, _ := mime.ParseMediaType(ct)
	if t != "" && t != "application/octet-stream" {
		return ct
	}
	if byExt := mime.TypeByExtension(strings.ToLower(filepath.Ext(name))); byExt != "" {
		return byExt
	}
	if len(data) > 0 {
		return http.DetectContentType(data)
	}
	return ct
}

var unsafeName = regexp.MustCompile(`[^\p{L}\p{N} ._-]+`)

func emlName(subject string, d time.Time) string {
	s := strings.TrimSpace(unsafeName.ReplaceAllString(subject, ""))
	if r := []rune(s); len(r) > 60 {
		s = strings.TrimSpace(string(r[:60]))
	}
	if s == "" {
		s = "mail"
	}
	if !d.IsZero() {
		s = d.In(time.Local).Format("2006-01-02") + " " + s
	}
	return s + ".eml"
}

// fromLabel: Spalte „Von / an“ – Name und Adresse des Absenders (die Adresse allein,
// wenn die Mail keinen Namen mitbringt oder der Name die Adresse ist); bei gesendeten
// Mails „an “ und die Empfänger.
func fromLabel(rec crud.Record) string {
	if crud.Str(rec["direction"]) == dirOut {
		if to := strings.TrimSpace(crud.Str(rec["recipients"])); to != "" {
			return "an " + to
		}
	}
	return nameAddress(crud.Str(rec["sender_name"]), crud.Str(rec["sender_email"]))
}

func nameAddress(name, email string) string {
	name, email = strings.TrimSpace(name), strings.TrimSpace(email)
	switch {
	case name == "" || strings.EqualFold(name, email):
		return email
	case email == "":
		return name
	}
	return name + " <" + email + ">"
}
