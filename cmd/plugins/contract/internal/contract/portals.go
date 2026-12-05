package contract

import (
	"context"
	"net/url"
	"strings"

	"github.com/coremesh-labs/coremesh-erp/pkg/sealbox"
	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Webportale am Vertrag (seit 0.60.0): Kundenportal des Versorgers, Online-Banking,
// Portal der Hausverwaltung … – Adresse, Benutzername und Passwort. Mehrere je
// Vertrag (laufende Nummer).
//
//   - Das Passwort wird verschlüsselt gespeichert (pkg/sealbox, Hauptschlüssel in
//     data/keys/contract-master.key, Einstellung key_file – außerhalb der Datenbank
//     sichern!). Im Formular wird es nur geschrieben, nie angezeigt.
//   - „Zugangsdaten anzeigen“ zeigt Adresse, Benutzer und Passwort zum Kopieren –
//     nur wer Verträge ändern darf; jeder Abruf steht im Protokoll.

const portalObject = "ContractPortal"

const defaultKeyFile = "data/keys/contract-master.key"

var portalSection = metamodel.SectionDefinition{Key: "webportale", Title: "Webportale", Collapsed: true,
	Relation: &metamodel.Relation{Object: portalObject, ForeignKey: "contract_id", Match: match(),
		Columns: []string{"name", "url", "user_name", "has_password", "is_active"}}}

func (m *Module) portal() *crud.Entity {
	return &crud.Entity{
		Object: portalObject, Title: "Webportale", Icon: "icon-key", Table: "contract__portal", Section: "Verträge",
		Keys: []string{"company_code", "contract_id", "line_no"}, Order: "company_code, contract_id, line_no", TitleField: "name",
		StatusField: "is_active", Filters: []string{"company_code", "contract_id"}, Search: []string{"name", "url", "user_name"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "contract_id", Label: "Vertrag", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: contractLookup},
			{Key: "line_no", Label: "Nr.", Type: tNum, ReadOnly: true},
			{Key: "name", Label: "Bezeichnung", Help: "Z. B. Kundenportal, Online-Banking, Zählerstand melden", Type: tText, Required: true, Listable: true},
			{Key: "url", Label: "Adresse (URL)", Short: "Adresse", Help: "Anmeldeseite des Portals, z. B. https://kundenportal.example.de", Type: tText, Required: true, Listable: true},
			{Key: "user_name", Label: "Benutzername", Short: "Benutzer", Help: "Benutzername, Kundennummer oder Mailadresse für die Anmeldung", Type: tText, Listable: true, Group: "Zugang"},
			{Key: "password", Label: "Passwort", Help: "Wird verschlüsselt gespeichert und hier nicht wieder angezeigt; leer = unverändert.\n" +
				"Anzeigen über „Zugangsdaten anzeigen“.", Type: metamodel.TypePassword, Virtual: true, VirtualUpdate: true, Group: "Zugang"},
			{Key: "clear_password", Label: "Passwort löschen", Help: "Das gespeicherte Passwort entfernen", Type: tBool, Virtual: true, VirtualUpdate: true, Group: "Zugang"},
			{Key: "has_password", Label: "Passwort gespeichert", Short: "Passwort", Type: tBool, ReadOnly: true, Virtual: true, Listable: true, Group: "Zugang"},
			{Key: "login_hint", Label: "Hinweis zur Anmeldung", Short: "Hinweis", Help: "Z. B. zweiter Faktor per SMS an …, Kundennummer statt Mailadresse; keine Passwörter",
				Type: tArea, Group: "Zugang"},
			{Key: "note", Label: "Bemerkung", Type: tText},
			{Key: "changed_at", Label: "Geändert am", Type: tText, ReadOnly: true},
			{Key: "is_active", Label: "Aktiv", Type: tBool, ReadOnly: true, Listable: true},
		},
		Access: &crud.Access{Object: "Contract", Records: true, CompanyCode: "company_code"},
		CheckRecord: func(ctx context.Context, action string, rec crud.Record) error {
			return requireWrite(ctx, "Contract", action, crud.Str(rec["company_code"]))
		},
		Prepare:     m.preparePortal,
		Validate:    m.checkPortal,
		AfterCreate: m.storePortalSecret,
		AfterUpdate: m.storePortalSecret,
		Decorate: func(ctx context.Context, rec crud.Record) error {
			rec["password"], rec["clear_password"] = nil, nil
			rec["has_password"] = m.text(ctx, `SELECT 1 FROM contract__portal WHERE company_code = ? AND contract_id = ? AND line_no = ? AND secret IS NOT NULL`,
				rec["company_code"], rec["contract_id"], rec["line_no"]) != ""
			if u := crud.Str(rec["url"]); u != "" {
				links, _ := rec["_links"].(map[string]any)
				if links == nil {
					links = map[string]any{}
				}
				links["url"] = u
				rec["_links"] = links
			}
			return nil
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "showAccess", Label: "Zugangsdaten anzeigen", Icon: "icon-key", Record: true}, Handle: m.showPortalAccessAction},
		},
	}
}

func (m *Module) portalBox() *sealbox.Box {
	m.boxOnce.Do(func() {
		m.box = &sealbox.Box{Path: firstNonEmpty(m.cfg.KeyFile, defaultKeyFile), InUse: func() bool {
			return m.text(context.Background(), "SELECT 1 FROM contract__portal WHERE secret IS NOT NULL LIMIT 1") != ""
		}}
	})
	return m.box
}

func (m *Module) preparePortal(ctx context.Context, rec crud.Record) error {
	res, err := m.db.Query(ctx, `SELECT COALESCE(MAX(line_no), 0) + 1 FROM contract__portal WHERE company_code = ? AND contract_id = ?`,
		rec["company_code"], rec["contract_id"])
	if err != nil {
		return err
	}
	rec["line_no"] = toInt(res.Rows[0][0])
	return nil
}

func (m *Module) checkPortal(ctx context.Context, rec, _ crud.Record) error {
	if _, err := m.contractOf(ctx, crud.Str(rec["company_code"]), crud.Str(rec["contract_id"])); err != nil {
		return err
	}
	rec["name"] = strings.TrimSpace(crud.Str(rec["name"]))
	u := strings.TrimSpace(crud.Str(rec["url"]))
	if u != "" && !strings.Contains(u, "://") {
		u = "https://" + u
	}
	p, err := url.Parse(u)
	if err != nil || (p.Scheme != "https" && p.Scheme != "http") || p.Host == "" || strings.ContainsAny(u, " \"<>") {
		return crud.Invalid("Adresse: vollständige Webadresse erwartet, z. B. https://kundenportal.example.de")
	}
	rec["url"] = u
	rec["user_name"] = nilIfEmpty(strings.TrimSpace(crud.Str(rec["user_name"])))
	rec["changed_at"] = now()
	// Passwort: erst nach dem Schreiben des Datensatzes (storePortalSecret) – hier nur prüfen.
	if pw := crud.Str(rec["password"]); pw != "" && strings.TrimSpace(pw) == "" {
		return crud.Invalid("Passwort: nur Leerzeichen")
	}
	if crud.Str(rec["password"]) != "" && crud.AsBool(rec["clear_password"]) {
		return crud.Invalid("Passwort: entweder ein neues eintragen oder „Passwort löschen“ ankreuzen")
	}
	return nil
}

// storePortalSecret: neues Passwort verschlüsselt in die Spalte secret (nicht im
// Metamodell, die generischen Abfragen lesen sie nie), bzw. löschen.
func (m *Module) storePortalSecret(ctx context.Context, rec crud.Record) error {
	key := []any{rec["company_code"], rec["contract_id"], rec["line_no"]}
	switch pw := crud.Str(rec["password"]); {
	case pw != "":
		sealed, err := m.portalBox().Seal(pw)
		if err != nil {
			return err
		}
		_, err = m.db.Exec(ctx, `UPDATE contract__portal SET secret = ? WHERE company_code = ? AND contract_id = ? AND line_no = ?`, append([]any{sealed}, key...)...)
		return err
	case crud.AsBool(rec["clear_password"]):
		_, err := m.db.Exec(ctx, `UPDATE contract__portal SET secret = NULL WHERE company_code = ? AND contract_id = ? AND line_no = ?`, key...)
		return err
	}
	return nil
}

// showPortalAccessAction: Adresse, Benutzer und Passwort zum Kopieren.
func (m *Module) showPortalAccessAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	key, err := m.set.Entity(portalObject).ParseID(in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	cc, id := crud.Str(key["company_code"]), crud.Str(key["contract_id"])
	if err := requireWrite(ctx, "Contract", "update", cc); err != nil {
		return sdk.Response{}, err
	}
	res, err := m.db.Query(ctx, `SELECT name, url, user_name, secret FROM contract__portal WHERE company_code = ? AND contract_id = ? AND line_no = ?`,
		cc, id, key["line_no"])
	if err != nil {
		return sdk.Response{}, err
	}
	if len(res.Rows) == 0 {
		return sdk.Response{}, crud.Invalid("Webportal %s gibt es nicht", in.ID)
	}
	r := res.Rows[0]
	copies := []map[string]any{{"label": "Adresse", "value": crud.Str(r[1])}, {"label": "Benutzername", "value": crud.Str(r[2])}}
	msg := ""
	if s := crud.Str(r[3]); s != "" {
		pw, err := m.portalBox().Open(s)
		if err != nil {
			return sdk.Response{}, err
		}
		copies = append(copies, map[string]any{"label": "Passwort", "value": pw})
	} else {
		msg = "Kein Passwort gespeichert."
	}
	m.log.InfoContext(ctx, "Zugangsdaten angezeigt", "company_code", cc, "contract_id", id, "portal", crud.Str(r[0]),
		"user", sdk.CallFromContext(ctx).UserID)
	out := map[string]any{"copy": copies}
	if msg != "" {
		out["message"] = msg
	}
	return sdk.Response{Payload: out}, nil
}
