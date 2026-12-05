package bank

import (
	"context"
	"fmt"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// undoImportAction (seit 0.15.0): Einlesung zurücknehmen – die Umsätze der
// Einlesung werden gelöscht, solange keiner gebucht ist (z. B. nach einem
// falsch eingerichteten Importformat). Die Einlesung selbst bleibt mit dem
// Vermerk stehen (Nachvollziehbarkeit, fortlaufende Nummern).
func (m *Module) undoImportAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	key, err := m.set.Entity(importObject).ParseID(in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	cc, id := crud.Str(key["company_code"]), crud.Str(key["import_id"])
	if err := requireWrite(ctx, accountObject, "importFile", cc); err != nil {
		return sdk.Response{}, err
	}
	res, err := m.db.Query(ctx, `SELECT COUNT(*), COALESCE(SUM(CASE WHEN status IN (?, ?) THEN 1 ELSE 0 END), 0)
		FROM bank__transaction WHERE company_code = ? AND import_id = ?`, stPosted, stIgnoredPosted, cc, id)
	if err != nil {
		return sdk.Response{}, err
	}
	n, posted := toInt(res.Rows[0][0]), toInt(res.Rows[0][1])
	if posted > 0 {
		return sdk.Response{}, crud.Invalid("Einlesung %s: %d Umsätze sind gebucht – erst die Buchungen stornieren", id, posted)
	}
	msg := fmt.Sprintf("Zurückgenommen am %s: %d Umsätze gelöscht", time.Now().Format("02.01.2006 15:04"), n)
	err = m.db.InTx(ctx, nil, func(ctx context.Context) error {
		if _, err := m.db.Exec(ctx, `DELETE FROM bank__transaction WHERE company_code = ? AND import_id = ?`, cc, id); err != nil {
			return err
		}
		_, err := m.db.Exec(ctx, `UPDATE bank__import SET rows_new = 0, message = ? WHERE company_code = ? AND import_id = ?`, msg, cc, id)
		return err
	})
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": "Einlesung " + id + ": " + msg}}, nil
}
