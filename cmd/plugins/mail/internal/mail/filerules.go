package mail

import (
	"context"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Ablage gesendeter Mails nach Empfänger (seit 0.8.0, Katalog MailFileRule je Buchungskreis):
// Rolle des Geschäftspartners (heute, z. B. TENANT „Mieter“) → Ablage. Die erste passende Regel
// (Reihenfolge) gilt; Postfach leer = alle Postfächer. Mails mit Vorgang legt weiter das DMS ab
// (Ordner des Vorgangs), außer „Auch mit Vorgang“. Ohne passende Regel: Ablagefindung des DMS,
// dann „Ablage gesendeter Mails“ am Postfach.

const fileRuleObject = "MailFileRule"

var lookupRoleType = &metamodel.Lookup{Object: "PartnerRoleType", ValueField: "code", LabelFields: []string{"description"}}

func (m *Module) fileRule() *crud.Entity {
	return &crud.Entity{
		Object: fileRuleObject, Title: "Ablage gesendeter Mails", Icon: "icon-folder", Table: "mail__file_rule", Section: "Regeln",
		Keys: []string{"company_code", "code"}, Order: "company_code, sort_order, code", StatusField: "is_active", TitleField: "name",
		Filters: []string{"company_code", "mailbox"}, Search: []string{"code", "name"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "code", Label: "Schlüssel", Help: "z. B. MIETER", Short: "Schlüssel", Type: tText, Required: true, Listable: true, Immutable: true},
			{Key: "name", Label: "Bezeichnung", Help: "z. B. Schriftwechsel mit Mietern", Short: "Bezeichnung", Type: tText, Required: true, Listable: true},
			{Key: "mailbox", Label: "Postfach", Help: "Leer = alle Postfächer des Buchungskreises", Short: "Postfach", Type: tText, Listable: true, Lookup: lookupMailbox},
			{Key: "role_code", Label: "Rolle des Empfängers", Help: "Rolle des Geschäftspartners der Mail (heute gültig), z. B. Mieter", Short: "Rolle",
				Type: tText, Required: true, Listable: true, Lookup: lookupRoleType},
			{Key: "file_account", Label: "Ablage", Help: "Hierhin kommt die gesendete Mail im DMS", Short: "Ablage", Type: tText, Required: true, Listable: true, Lookup: lookupFileAccount},
			{Key: "with_process", Label: "Auch mit Vorgang", Help: "Sonst legt das DMS Mails mit Vorgang wie bisher ab (z. B. in den Ordner des Vorgangs)", Short: "mit Vorgang", Type: tBool, Listable: true},
			{Key: "sort_order", Label: "Reihenfolge", Help: "Die erste passende Regel gilt – wichtig, wenn ein Partner mehrere Rollen hat", Short: "Reihenfolge", Type: tNum, Listable: true},
			{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true},
		},
		Access: access(),
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			rec["code"] = trimUpper(rec["code"])
			if old == nil && !codeRe.MatchString(crud.Str(rec["code"])) {
				return crud.Invalid("Schlüssel %q: Großbuchstaben, Ziffern und _ (höchstens 24 Zeichen)", crud.Str(rec["code"]))
			}
			rec["mailbox"] = nilIfEmpty(crud.Str(trimUpper(rec["mailbox"])))
			rec["role_code"] = trimUpper(rec["role_code"])
			rec["file_account"] = strings.TrimSpace(crud.Str(rec["file_account"]))
			rec["changed_at"], rec["changed_by"] = m.stamp(), nilIfEmpty(userOf(ctx))
			return nil
		},
	}
}

// recipientAccount: Ablage nach der Rolle des Empfängers; "" = keine Regel passt.
func (m *Module) recipientAccount(ctx context.Context, o *outRow) (account, why string, err error) {
	if o.Partner == "" {
		return "", "", nil
	}
	res, err := m.db.Query(ctx, `SELECT role_code, file_account, with_process, name FROM mail__file_rule
		WHERE company_code = ? AND is_active = ? AND (mailbox IS NULL OR mailbox = ?) ORDER BY sort_order, code`, o.CC, true, o.Mailbox)
	if err != nil || len(res.Rows) == 0 {
		return "", "", err
	}
	resp, err := m.services.Call(ctx, "BusinessPartner", "get", map[string]any{"id": o.Partner})
	if err != nil {
		return "", "", nil // ohne Partner-Modul bzw. Partner: keine Regel
	}
	var bp struct {
		Roles string `json:"roles"`
	}
	if err := sdk.Decode(resp.Payload, &bp); err != nil {
		return "", "", err
	}
	roles := map[string]bool{}
	for _, r := range strings.Split(bp.Roles, ",") {
		roles[strings.ToUpper(strings.TrimSpace(r))] = true
	}
	for _, r := range res.Rows {
		if o.Process != "" && !toBool(r[2]) {
			continue
		}
		if roles[crud.Str(r[0])] {
			return crud.Str(r[1]), crud.Str(r[3]), nil
		}
	}
	return "", "", nil
}
