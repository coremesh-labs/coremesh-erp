package dms

import (
	"context"
	"errors"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Ablage vorab ermitteln (seit 0.49.0, Service DmsDocument.storeAccount): dieselbe
// Ablagefindung wie DmsDocument.store, ohne etwas zu speichern – z. B. warnt der
// Posteingang schon beim Vormerken, wenn sich keine Ablage ergibt.
//
//	{company_code, doc_type, account_doc_type, partner_id, file_account, refs} →
//	{account, name} (account leer = keine Ablage)
//
// Das Dokument entsteht nur in einer Transaktion, die immer zurückgenommen wird. Die
// Bezüge schreibt sie direkt (nicht über DmsDocumentRef), damit kein Suchtext entsteht.

var errProbe = errors.New("Probe der Ablagefindung")

func (m *Module) storeAccountAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in storeRequest
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc := strings.TrimSpace(in.CompanyCode)
	if cc == "" {
		return sdk.Response{}, crud.Invalid("Buchungskreis fehlt")
	}
	if err := requireWrite(ctx, docObject, "file", cc); err != nil {
		return sdk.Response{}, err
	}
	dt := strings.ToUpper(strings.TrimSpace(in.DocType))
	category, typeAccount, err := m.typeFiling(ctx, dt)
	if err != nil {
		return sdk.Response{}, err
	}
	account := strings.TrimSpace(in.FileAccount)
	if account == "" {
		err := m.db.InTx(ctx, nil, func(ctx context.Context) error {
			id := crud.NewID()
			if _, err := m.db.Exec(ctx, `INSERT INTO dms__document (id, company_code, title, doc_category, doc_type, partner_id, doc_date, file_name,
				content_type, size, sha256, source_sha256, status, received_via, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				id, cc, "Probe", nilIfEmpty(category), dt, nilIfEmpty(strings.TrimSpace(in.Partner)), nil, "probe", "application/octet-stream", 0, id, id,
				stInbox, viaGenerated, now()); err != nil {
				return err
			}
			for i, r := range in.Refs {
				object := strings.TrimSpace(r.Object)
				if err := m.checkRefObject(ctx, object); err != nil {
					return err
				}
				key, err := m.resolveRef(ctx, cc, object, r.Key)
				if err != nil {
					return err
				}
				if _, err := m.db.Exec(ctx, `INSERT INTO dms__document_ref (document_id, line_no, company_code, object, object_key, is_active) VALUES (?, ?, ?, ?, ?, ?)`,
					id, i+1, cc, object, key, true); err != nil {
					return err
				}
				d, err := m.loadDoc(ctx, id)
				if err != nil {
					return err
				}
				if err := m.folderOnRef(ctx, d, object, key); err != nil {
					return err
				}
			}
			var err error
			if account, err = m.findAccount(ctx, id, dt, in.AccountDocType, typeAccount, false); err != nil {
				return err
			}
			return errProbe
		})
		if err != nil && !errors.Is(err, errProbe) {
			return sdk.Response{}, err
		}
	}
	name := ""
	if account != "" {
		res, err := m.db.Query(ctx, `SELECT a.name FROM dms__account a JOIN dms__company c ON c.plan = a.plan WHERE c.company_code = ? AND a.number = ?`, cc, account)
		if err != nil {
			return sdk.Response{}, err
		}
		if len(res.Rows) > 0 {
			name = crud.Str(res.Rows[0][0])
		}
	}
	return sdk.Response{Payload: map[string]any{"account": account, "name": name}}, nil
}

// typeFiling: Kategorie und Ablage einer aktiven Dokumentart.
func (m *Module) typeFiling(ctx context.Context, docType string) (category, account string, err error) {
	res, err := m.db.Query(ctx, `SELECT category, file_account FROM dms__doc_type WHERE code = ? AND is_active = ?`, docType, true)
	if err != nil {
		return "", "", err
	}
	if len(res.Rows) == 0 {
		return "", "", crud.Invalid("Dokumentart %q gibt es nicht", docType)
	}
	return crud.Str(res.Rows[0][0]), crud.Str(res.Rows[0][1]), nil
}

// findAccount: Ablage eines neuen Dokuments – über seine Bezüge (wie bei der Dokumentart
// accountDocType, wenn angegeben), sonst die Ablage der Dokumentart; leer = keine gefunden.
func (m *Module) findAccount(ctx context.Context, id, docType, accountDocType, typeAccount string, log bool) (string, error) {
	d, err := m.loadDoc(ctx, id)
	if err != nil {
		return "", err
	}
	if adt := strings.ToUpper(strings.TrimSpace(accountDocType)); adt != "" && adt != docType {
		category, account, err := m.typeFiling(ctx, adt)
		if err != nil {
			return "", err
		}
		d.DocType, d.Category = adt, category // nur für die Ablagefindung
		typeAccount = firstOf(account, typeAccount)
	}
	if note, err := m.takeover(ctx, d); err == nil && log {
		m.appendLog(ctx, id, "Übernahme: "+note)
	}
	if d, err = m.loadDoc(ctx, id); err != nil {
		return "", err
	}
	return firstOf(d.Account, typeAccount), nil
}
