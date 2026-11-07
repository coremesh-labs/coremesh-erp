package mail

import (
	"context"
	"strconv"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Partner aus der Mail (seit 0.3.0, Konzept 5): neuen Geschäftspartner mit der
// Mailadresse anlegen bzw. die Adresse an einen bestehenden Partner hängen. Danach gelten
// alle offenen Mails dieser Adresse in der Liste als relevant (Partner).

var partnerTypeOptions = []metamodel.Option{{Value: "PERSON", Label: "natürliche Person"}, {Value: "ORGANIZATION", Label: "Organisation (Firma, Behörde …)"}}

var (
	lookupPartnerGroup = &metamodel.Lookup{Object: "PartnerGroup", ValueField: "code", LabelFields: []string{"description"}}
	lookupCommType     = &metamodel.Lookup{Object: "PartnerCommType", ValueField: "code", LabelFields: []string{"description"}}
)

// mailAddress: Adresse der Gegenseite (Eingang: Absender; Gesendet: erster Empfänger).
func mailAddress(row *msgRow) (name, email string) {
	if row.Dir == dirOut {
		for _, part := range strings.Split(row.Recipients, ",") {
			if strings.Contains(part, "@") {
				n, e, ok := strings.Cut(part, "<")
				if !ok {
					return "", strings.ToLower(strings.TrimSpace(part))
				}
				return strings.Trim(strings.TrimSpace(n), `"`), strings.ToLower(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(e), ">")))
			}
		}
		return "", ""
	}
	return row.SenderName, strings.ToLower(row.SenderEmail)
}

// emailCommType: erster Kommunikationstyp der Kategorie EMAIL.
func (m *Module) emailCommType(ctx context.Context) string {
	types, err := m.list(ctx, "PartnerCommType", map[string]any{}, 1000)
	if err != nil {
		return ""
	}
	for _, t := range types {
		if strings.EqualFold(crud.Str(t["category_code"]), "EMAIL") {
			return crud.Str(t["code"])
		}
	}
	return ""
}

// partnerFormState: Vorschläge aus der Mail (Name, Art, Kommunikationstyp).
func (m *Module) partnerFormState(ctx context.Context, row *msgRow, st *metamodel.FormState, values map[string]string, action string) {
	set := func(k, v string) {
		if v != "" && values[k] == "" {
			st.Fields[k] = metamodel.FieldState{Value: ptr(v)}
		}
	}
	name, email := mailAddress(row)
	set("pn_comm_type", m.emailCommType(ctx))
	if action == "partnerNew" {
		set("pn_type", "PERSON")
		first, last := "", strings.TrimSpace(name)
		if i := strings.LastIndex(last, " "); i > 0 {
			first, last = strings.TrimSpace(last[:i]), strings.TrimSpace(last[i+1:])
		}
		if strings.Contains(last, ",") { // „Nachname, Vorname“
			l, f, _ := strings.Cut(name, ",")
			first, last = strings.TrimSpace(f), strings.TrimSpace(l)
		}
		if last == "" {
			last, _, _ = strings.Cut(email, "@")
		}
		set("pn_name1", last)
		set("pn_name2", first)
	}
	if email != "" {
		st.Message = "Mailadresse: " + email
	}
}

func (m *Module) partnerFromMailAction(create bool) func(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	return func(ctx context.Context, req sdk.Request) (sdk.Response, error) {
		var in recordInput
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
		d := in.Data
		_, email := mailAddress(row)
		if email == "" {
			return sdk.Response{}, crud.Invalid("Die Mail hat keine Mailadresse der Gegenseite")
		}
		comm := firstNonEmpty(trimUpper(d["pn_comm_type"]), m.emailCommType(ctx))
		if comm == "" {
			return sdk.Response{}, crud.Invalid("Kommunikationstyp für E-Mail fehlt (Geschäftspartner → Kommunikationstypen, Kategorie EMAIL)")
		}
		partner, msg := "", ""
		if create {
			data := map[string]any{"type": firstNonEmpty(trimUpper(d["pn_type"]), "PERSON"), "name1": strings.TrimSpace(crud.Str(d["pn_name1"])),
				"name2": strings.TrimSpace(crud.Str(d["pn_name2"]))}
			if g := trimUpper(d["pn_group"]); g != "" {
				data["group_code"] = g
			}
			if crud.Str(data["name1"]) == "" {
				return sdk.Response{}, crud.Invalid("Name 1 (Nachname bzw. Firma) fehlt")
			}
			resp, err := m.services.Call(ctx, "BusinessPartner", "create", map[string]any{"data": data})
			if err != nil {
				return sdk.Response{}, err
			}
			partner = crud.Str(field(resp.Payload, "id"))
			if partner == "" {
				return sdk.Response{}, crud.Invalid("Geschäftspartner angelegt, aber ohne Nummer in der Antwort")
			}
			msg = "Geschäftspartner " + partner + " angelegt"
		} else {
			partner = strings.TrimSpace(crud.Str(d["sel_partner"]))
			if partner == "" {
				return sdk.Response{}, crud.Invalid("Geschäftspartner auswählen")
			}
			if known := m.partnerIndex(ctx)[email]; known == partner {
				return sdk.Response{}, crud.Invalid("%s ist schon am Geschäftspartner %s", email, partner)
			}
			msg = "Geschäftspartner " + partner
		}
		if _, err := m.services.Call(ctx, "PartnerContact", "create", map[string]any{"data": map[string]any{"bp_id": partner, "comm_type_code": comm, "value": email}}); err != nil {
			return sdk.Response{}, crud.Invalid("%s – Mailadresse nicht ergänzt: %v", msg, err)
		}
		msg += ": Mailadresse " + email + " ergänzt"
		n, err := m.markPartner(ctx, row.CC, email, partner)
		if err != nil {
			return sdk.Response{}, err
		}
		if n > 0 {
			msg += "; " + strconv.Itoa(n) + " Mail(s) der Liste jetzt relevant"
		}
		return sdk.Response{Payload: map[string]any{"message": msg}}, nil
	}
}

// markPartner: offene Mails der Adresse in der Liste → relevant (Partner).
func (m *Module) markPartner(ctx context.Context, cc, email, partner string) (int, error) {
	res, err := m.db.Exec(ctx, `UPDATE mail__message SET partner_id = ?, status = ?, reason = ? WHERE company_code = ? AND partner_id IS NULL
		AND (LOWER(sender_email) = ? AND direction = ?)`, partner, stRelevant, "Absender "+email+" ist Geschäftspartner", cc, email, dirIn)
	if err != nil {
		return 0, err
	}
	return int(res.RowsAffected), nil
}

func field(payload any, key string) any {
	var m map[string]any
	if sdk.Decode(payload, &m) != nil {
		return nil
	}
	return m[key]
}
