package mail

import (
	"context"
	"fmt"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox"
)

// Regeln des Posteingangs (seit 0.3.0, Konzept 4, Katalog MailRule): Merkmal (Absender,
// Domain, seit 0.17.0 Empfänger, Betreff enthält, Newsletter) → Ergebnis (relevant, irrelevant, irrelevant und
// löschen). Die erste passende Regel in der Reihenfolge gilt, vor dem Partner. Regeln
// mit „irrelevant“ wirken beim Abruf: Die Mail kommt nicht in die Liste und steht nur
// im Gedächtnis (mit der Regel); „löschen“ merkt sie zusätzlich zum Löschen vor – wenn
// das Postfach Löschen erlaubt. „Immer so“ an einer Mail legt eine Regel an.
//
// Empfänger (seit 0.17.0): genaue Adresse in An oder Kopie, auch mit Zusatz
// (name+rechnung@…) – so sortiert eine eigene Adresse je Zweck vor. „relevant“ kann dazu ein
// Verfahren für die Anhänge setzen (handling, z. B. der Workflow für Rechnungen); es geht
// den Mustern der Verfahren vor.

const ruleObject = "MailRule"

const (
	critSender     = "SENDER"
	critDomain     = "DOMAIN"
	critRecipient  = "RECIPIENT"
	critSubject    = "SUBJECT"
	critNewsletter = "NEWSLETTER"

	resRelevant   = "RELEVANT"
	resIrrelevant = "IRRELEVANT"
	resDelete     = "DELETE"
)

var critOptions = []metamodel.Option{
	{Value: critSender, Label: "Absender (Mailadresse)"},
	{Value: critDomain, Label: "Domain des Absenders (z. B. newsletter.example.org)"},
	{Value: critRecipient, Label: "Empfänger (Mailadresse in An oder Kopie)"},
	{Value: critSubject, Label: "Betreff enthält"},
	{Value: critNewsletter, Label: "Newsletter (Abmeldelink in der Mail)"},
}

var resultOptions = []metamodel.Option{
	{Value: resRelevant, Label: "relevant", Tone: metamodel.ToneSuccess},
	{Value: resIrrelevant, Label: "irrelevant", Tone: metamodel.ToneMuted},
	{Value: resDelete, Label: "irrelevant und löschen", Tone: metamodel.ToneAttention},
}

var roleOptions = []metamodel.Option{{Value: mailbox.RoleInbox, Label: "nur Posteingang"}, {Value: mailbox.RoleSent, Label: "nur Gesendet"}}

func (m *Module) rule() *crud.Entity {
	return &crud.Entity{
		// seit 0.5.5 keine Einstellung: wer den Posteingang bearbeitet, pflegt die Regeln (auch Personen ohne Einstellungen im Menü)
		Object: ruleObject, Title: "Regeln des Posteingangs", Icon: "icon-filter", Table: "mail__rule", Section: "Regeln",
		Keys: []string{"company_code", "code"}, Order: "company_code, sort_order, code", StatusField: "is_active", TitleField: "name",
		Filters: []string{"company_code", "criterion", "result", "proposal"}, Search: []string{"code", "name", "value"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "code", Label: "Schlüssel", Help: "Leer = automatisch", Short: "Schlüssel", Type: tText, Listable: true, Immutable: true},
			{Key: "name", Label: "Bezeichnung", Help: "Leer = aus Merkmal und Wert", Short: "Bezeichnung", Type: tText, Listable: true},
			{Key: "criterion", Label: "Merkmal", Type: tSel, Required: true, Listable: true, Options: critOptions, Trigger: true},
			{Key: "value", Label: "Wert", Help: "Mailadresse, Domain bzw. Text im Betreff – je nach Merkmal. Empfänger: genaue Adresse, auch mit Zusatz, z. B. name+rechnung@example.org", Short: "Wert", Type: tText, Listable: true,
				RequiredIf: &metamodel.Condition{Field: "criterion", Values: []string{critSender, critDomain, critRecipient, critSubject}}},
			{Key: "result", Label: "Ergebnis", Type: tSel, Required: true, Listable: true, Options: resultOptions},
			{Key: "handling", Label: "Verfahren für Anhänge", Help: "Wird an den Anhängen passender Mails vorgemerkt, z. B. der Workflow für Rechnungen; geht dem Vorschlag nach Dateinamen vor. Leer = Vorschlag nach Dateinamen",
				Short: "Anhänge", Type: tText, Listable: true, Lookup: lookupHandling, ShowIf: &metamodel.Condition{Field: "result", Values: []string{resRelevant}}},
			{Key: "mailbox", Label: "Nur Postfach", Help: "Leer = alle", Short: "Postfach", Type: tText, Lookup: lookupMailbox},
			{Key: "folder_role", Label: "Nur Ordner", Help: "Leer = Posteingang und Gesendet", Short: "Ordner", Type: tSel, Options: roleOptions},
			{Key: "sort_order", Label: "Reihenfolge", Help: "Die erste passende Regel gilt", Short: "Reihenfolge", Type: tNum, Listable: true},
			{Key: "hits", Label: "Angewandt (Mails)", Short: "Treffer", Type: tNum, ReadOnly: true, Listable: true},
			{Key: "last_hit_at", Label: "Zuletzt angewandt", Type: tText, ReadOnly: true},
			{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true},
			// seit 0.3.1: Vorschläge
			{Key: "proposal", Label: "Vorschlag", Type: tSel, ReadOnly: true, Listable: true, Options: proposalOptions},
			{Key: "proposal_reason", Label: "Begründung des Vorschlags", Short: "Begründung", Type: tText, ReadOnly: true, Listable: true, Wide: true},
			{Key: "sg_company", Label: "Buchungskreis", Type: tText, ActionOnly: true, Required: true, Lookup: lookupCC},
			{Key: "sg_min", Label: "Vorschlag ab … Mails", Help: "Leer = 3", Type: tNum, ActionOnly: true},
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "suggest", Label: "Regeln vorschlagen …", Icon: "icon-zap", Fields: []string{"sg_company", "sg_min"}},
				Handle: m.suggestAction},
			{ActionConfig: metamodel.ActionConfig{Name: "accept", Label: "Übernehmen", Icon: "icon-check", Record: true, Bulk: true}, Handle: m.acceptAction},
			{ActionConfig: metamodel.ActionConfig{Name: "reject", Label: "Verwerfen", Icon: "icon-x", Record: true, Bulk: true}, Handle: m.rejectAction},
			{ActionConfig: metamodel.ActionConfig{Name: "apply", Label: "Auf die Liste anwenden", Icon: "icon-check", Record: true,
				Confirm: "Regel auf die offenen Mails in der Liste anwenden?"}, Handle: m.applyRuleAction},
		},
		Decorate: func(ctx context.Context, rec crud.Record) error {
			if crud.Str(rec["proposal"]) != propOpen {
				rec["_hidden_actions"] = []any{"accept", "reject"}
			}
			return nil
		},
		Access: access(),
		CheckRecord: func(ctx context.Context, action string, rec crud.Record) error {
			return requireWrite(ctx, ruleObject, action, crud.Str(rec["company_code"]))
		},
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			return m.checkRule(ctx, rec, old)
		},
	}
}

func (m *Module) checkRule(ctx context.Context, rec, old crud.Record) error {
	cc := crud.Str(rec["company_code"])
	rec["criterion"], rec["result"] = trimUpper(rec["criterion"]), trimUpper(rec["result"])
	v := strings.TrimSpace(crud.Str(rec["value"]))
	switch rec["criterion"] {
	case critSender, critRecipient:
		v = strings.ToLower(v)
		if l, err := mailbox.ParseAddresses(v); err != nil || len(l) != 1 {
			return crud.Invalid("%s: genau eine Mailadresse", map[any]string{critSender: "Absender", critRecipient: "Empfänger"}[rec["criterion"]])
		} else {
			v = l[0].Email
		}
	case critDomain:
		v = strings.TrimPrefix(strings.ToLower(v), "@")
		if v == "" || strings.ContainsAny(v, " @,") || !strings.Contains(v, ".") {
			return crud.Invalid("Domain: z. B. example.org")
		}
	case critSubject:
		if v == "" {
			return crud.Invalid("Betreff enthält: Text fehlt")
		}
	case critNewsletter:
		v = ""
	default:
		return crud.Invalid("Merkmal %q gibt es nicht", crud.Str(rec["criterion"]))
	}
	rec["value"] = nilIfEmpty(v)
	if rec["result"] != resRelevant && rec["result"] != resIrrelevant && rec["result"] != resDelete {
		return crud.Invalid("Ergebnis %q gibt es nicht", crud.Str(rec["result"]))
	}
	h := crud.Str(trimUpper(rec["handling"]))
	if rec["result"] != resRelevant {
		h = "" // aussortierte Mails haben keine Anhänge in der Liste
	}
	if h != "" {
		by, _, err := m.handlings(ctx, cc)
		if err != nil {
			return err
		}
		if by[h] == nil {
			return crud.Invalid("Verfahren %s gibt es im Buchungskreis %s nicht (Verfahren für Anhänge)", h, cc)
		}
	}
	rec["handling"] = nilIfEmpty(h)
	rec["mailbox"], rec["folder_role"] = nilIfEmpty(trimUpper(rec["mailbox"])), nilIfEmpty(trimUpper(rec["folder_role"]))
	if old == nil {
		code := trimUpper(rec["code"])
		if code == "" {
			code = m.newRuleCode(ctx, cc)
		}
		if !codeRe.MatchString(code) {
			return crud.Invalid("Schlüssel %q: Großbuchstaben, Ziffern und _ (höchstens 24 Zeichen)", code)
		}
		rec["code"] = code
	}
	if strings.TrimSpace(crud.Str(rec["name"])) == "" {
		rec["name"] = ruleName(crud.Str(rec["criterion"]), v, crud.Str(rec["result"]))
	}
	if crud.Str(rec["sort_order"]) == "" {
		rec["sort_order"] = 100
	}
	rec["changed_at"], rec["changed_by"] = m.stamp(), nilIfEmpty(userOf(ctx))
	return nil
}

func ruleName(crit, value, result string) string {
	label := func(opts []metamodel.Option, v string) string {
		for _, o := range opts {
			if o.Value == v {
				return o.Label
			}
		}
		return v
	}
	c := strings.SplitN(label(critOptions, crit), " (", 2)[0]
	if value != "" {
		c += " " + value
	}
	return c + " → " + label(resultOptions, result)
}

func (m *Module) newRuleCode(ctx context.Context, cc string) string {
	n := 0
	if res, err := m.db.Query(ctx, "SELECT code FROM mail__rule WHERE company_code = ? AND code LIKE 'R%'", cc); err == nil {
		for _, r := range res.Rows {
			var k int
			if _, err := fmt.Sscanf(crud.Str(r[0]), "R%d", &k); err == nil && k > n {
				n = k
			}
		}
	}
	return fmt.Sprintf("R%04d", n+1)
}

// mailRule: eine aktive Regel.
type mailRule struct {
	Code, Name, Criterion, Value, Result, Mailbox, Role string
	Handling                                            string // seit 0.17.0: Verfahren für die Anhänge (nur relevant)
}

// rules: aktive Regeln des Buchungskreises in der Reihenfolge.
func (m *Module) rules(ctx context.Context, cc string) ([]mailRule, error) {
	res, err := m.db.Query(ctx, `SELECT code, name, criterion, COALESCE(value, ''), result, COALESCE(mailbox, ''), COALESCE(folder_role, ''), COALESCE(handling, '')
		FROM mail__rule WHERE company_code = ? AND is_active = ? AND proposal IS NULL ORDER BY sort_order, code`, cc, true)
	if err != nil {
		return nil, err
	}
	var out []mailRule
	for _, r := range res.Rows {
		out = append(out, mailRule{crud.Str(r[0]), crud.Str(r[1]), crud.Str(r[2]), crud.Str(r[3]), crud.Str(r[4]), crud.Str(r[5]), crud.Str(r[6]), crud.Str(r[7])})
	}
	return out, nil
}

// match: erste passende Regel (nil = keine). Gesendet: Absender bzw. Domain der Empfänger.
func matchRule(rules []mailRule, mbox, role string, pm *mailbox.Mail) *mailRule {
	addrs := []mailbox.Address{pm.From}
	if role == mailbox.RoleSent {
		addrs = append(append([]mailbox.Address{}, pm.To...), pm.Cc...)
	}
	for i := range rules {
		r := &rules[i]
		if (r.Mailbox != "" && r.Mailbox != mbox) || (r.Role != "" && r.Role != role) {
			continue
		}
		ok := false
		switch r.Criterion {
		case critSender:
			for _, a := range addrs {
				ok = ok || strings.EqualFold(a.Email, r.Value)
			}
		case critDomain:
			for _, a := range addrs {
				_, d, _ := strings.Cut(strings.ToLower(a.Email), "@")
				ok = ok || d == r.Value || strings.HasSuffix(d, "."+r.Value)
			}
		case critRecipient:
			for _, l := range [][]mailbox.Address{pm.To, pm.Cc} {
				for _, a := range l {
					ok = ok || strings.EqualFold(a.Email, r.Value)
				}
			}
		case critSubject:
			ok = r.Value != "" && strings.Contains(strings.ToLower(pm.Subject), strings.ToLower(r.Value))
		case critNewsletter:
			ok = pm.Newsletter
		}
		if ok {
			return r
		}
	}
	return nil
}

func (m *Module) ruleHit(ctx context.Context, cc, code string) {
	_, _ = m.db.Exec(ctx, "UPDATE mail__rule SET hits = COALESCE(hits, 0) + 1, last_hit_at = ? WHERE company_code = ? AND code = ?", m.stamp(), cc, code)
}

// applyRuleAction: Regel auf die offenen Mails der Liste (nur äußere Mails).
func (m *Module) applyRuleAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, code, err := splitKey(in.ID, "Regel")
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, messageObject, "irrelevant", cc); err != nil {
		return sdk.Response{}, err
	}
	all, err := m.rules(ctx, cc)
	if err != nil {
		return sdk.Response{}, err
	}
	var r *mailRule
	for i := range all {
		if all[i].Code == code {
			r = &all[i]
		}
	}
	if r == nil {
		return sdk.Response{}, crud.Invalid("Regel %s ist nicht aktiv", code)
	}
	n, err := m.applyRule(ctx, cc, *r, "")
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": fmt.Sprintf("Regel %s: %d Mail(s) in der Liste", r.Name, n)}}, nil
}

// applyRule: Regel auf die offenen äußeren Mails der Liste anwenden (except: diese Mail
// nicht – über sie entscheidet der Aufrufer).
func (m *Module) applyRule(ctx context.Context, cc string, r mailRule, except string) (int, error) {
	res, err := m.db.Query(ctx, `SELECT msg_id, mailbox, COALESCE(folder_role, ''), COALESCE(sender_email, ''), COALESCE(recipients, ''), COALESCE(cc, ''),
		COALESCE(subject, ''), newsletter FROM mail__message WHERE company_code = ? AND parent_id IS NULL AND plan_action IS NULL`, cc)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, row := range res.Rows {
		id := crud.Str(row[0])
		if id == except {
			continue
		}
		pm := &mailbox.Mail{From: mailbox.Address{Email: crud.Str(row[3])}, Subject: crud.Str(row[6]), Newsletter: toBool(row[7])}
		to, _ := mailbox.ParseAddresses(crud.Str(row[4]))
		ccs, _ := mailbox.ParseAddresses(crud.Str(row[5]))
		pm.To, pm.Cc = to, ccs
		if matchRule([]mailRule{r}, crud.Str(row[1]), crud.Str(row[2]), pm) == nil {
			continue
		}
		msg, err := m.loadMessage(ctx, cc+"|"+id)
		if err != nil {
			continue
		}
		if err := m.ruleDecide(ctx, msg, r); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// ruleDecide: Entscheidung einer Regel für eine Mail der Liste.
func (m *Module) ruleDecide(ctx context.Context, row *msgRow, r mailRule) error {
	defer m.ruleHit(ctx, row.CC, r.Code)
	if r.Result == resRelevant {
		_, err := m.db.Exec(ctx, "UPDATE mail__message SET status = ?, reason = ? WHERE company_code = ? AND msg_id = ?", stRelevant, "Regel "+r.Name, row.CC, row.ID)
		if err != nil {
			return err
		}
		return m.ruleHandling(ctx, row.CC, row.ID, r)
	}
	upd := map[string]any{"decision": decIrrelevant, "reason": "Regel " + r.Name}
	if r.Result == resDelete {
		upd["delete_status"], upd["delete_reason"] = delMarked, "Regel "+r.Name
	}
	return m.closeSeen(ctx, row, upd)
}

// ruleHandling: Verfahren der Regel an den Anhängen vormerken, die ins DMS sollen (ohne
// eingebettete Bilder und abgewählte Anhänge). Ein inzwischen beendetes Verfahren bleibt weg.
func (m *Module) ruleHandling(ctx context.Context, cc, msgID string, r mailRule) error {
	if r.Handling == "" {
		return nil
	}
	by, _, err := m.handlings(ctx, cc)
	if err != nil {
		return err
	}
	h := by[r.Handling]
	if h == nil {
		return nil
	}
	_, err = m.db.Exec(ctx, "UPDATE mail__part SET handling = ?, take = ? WHERE company_code = ? AND msg_id = ? AND inline = ? AND take = ?",
		h.Code, h.Kind != hdSkip, cc, msgID, false, true)
	return err
}

// alwaysAction (MailMessage „Immer so …“): Regel aus der Mail – Absender bzw. Domain →
// Ergebnis; auf diese Mail und die übrigen offenen der Liste angewandt.
func (m *Module) alwaysAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	row, err := m.loadMessage(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, ruleObject, "create", row.CC); err != nil {
		return sdk.Response{}, err
	}
	d := in.Data
	crit, result := trimUpper(d["rule_criterion"]), trimUpper(d["rule_result"])
	email := strings.ToLower(row.SenderEmail)
	if row.Dir == dirOut {
		if l, _ := mailbox.ParseAddresses(row.Recipients); len(l) > 0 {
			email = l[0].Email
		}
	}
	value := ""
	switch crit {
	case critSender:
		value = email
	case critDomain:
		_, value, _ = strings.Cut(email, "@")
	case critSubject:
		value = strings.TrimSpace(crud.Str(d["rule_value"]))
	}
	rec := crud.Record{"company_code": row.CC, "criterion": crit, "value": value, "result": result, "is_active": true}
	if toBool(d["rule_this_box"]) {
		rec["mailbox"] = row.Mailbox
	}
	if err := m.checkRule(ctx, rec, nil); err != nil {
		return sdk.Response{}, err
	}
	if err := m.insertRow(ctx, "mail__rule", rec); err != nil {
		return sdk.Response{}, err
	}
	r := mailRule{Code: crud.Str(rec["code"]), Name: crud.Str(rec["name"]), Criterion: crit, Value: crud.Str(rec["value"]), Result: result, Mailbox: crud.Str(rec["mailbox"])}
	msg := "Regel " + r.Code + " angelegt: " + r.Name
	if row.Parent == "" {
		if err := m.ruleDecide(ctx, row, r); err != nil {
			return sdk.Response{}, err
		}
	}
	n, err := m.applyRule(ctx, row.CC, r, row.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if n > 0 {
		msg += fmt.Sprintf("; außerdem %d weitere Mail(s) der Liste", n)
	}
	return sdk.Response{Payload: map[string]any{"message": msg}}, nil
}
