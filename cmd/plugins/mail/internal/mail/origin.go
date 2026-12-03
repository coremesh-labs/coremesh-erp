package mail

import (
	"context"
	"encoding/json"

	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Rückmeldung an das Modul, das die Mail über MailOutgoing.compose angelegt hat (seit 0.18.0):
// Beim Senden und beim Verwerfen ruft der Postausgang <Object>.mailResult mit
//
//	{company_code, out_id, result: SENT|DISCARDED, document_name, data}
//
// So vermerkt z. B. die Ablesemitteilung „Gemeldet am“ erst, wenn die Mail wirklich raus ist.
type origin struct {
	Object string `json:"object"`
	Data   any    `json:"data"`
}

const (
	originSent      = "SENT"
	originDiscarded = "DISCARDED"
)

func (m *Module) notifyOrigin(ctx context.Context, cc, outID, result, docName string) error {
	r, err := m.one(ctx, "SELECT COALESCE(origin_object, ''), COALESCE(origin_data, '') FROM mail__outgoing WHERE company_code = ? AND out_id = ?", cc, outID)
	if err != nil || r == nil || crud.Str(r[0]) == "" {
		return err
	}
	var data any
	_ = json.Unmarshal([]byte(crud.Str(r[1])), &data)
	_, err = m.services.Call(ctx, crud.Str(r[0]), "mailResult", map[string]any{"company_code": cc, "out_id": outID, "result": result, "document_name": docName, "data": data})
	return err
}
