package techobj

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// --- Ablesemitteilung per Mail (seit 0.11.0) -----------------------------------------------
//
// Die Mitteilung liegt als Entwurf im Postausgang; gesendet wird dort. Die Ablesungen merken
// sich den Entwurf (report_mail). Der Postausgang meldet zurück (mailResult): gesendet →
// gemeldet an/am und Dokument, verworfen → Vormerkung weg.

const (
	channelLetter = "LETTER"
	channelMail   = "MAIL"
)

var noticeChannels = []metamodel.Option{{Value: channelLetter, Label: "Brief"}, {Value: channelMail, Label: "Mail (Entwurf im Postausgang)"}}

type mailNotice struct {
	cc, day, partner, contract, subject, body, reported string
	points                                              []*noticePoint
	skipped                                             []string
}

func noticeMailText(frame, body string) string {
	if strings.TrimSpace(frame) == "" {
		return body
	}
	return strings.ReplaceAll(frame, "{text}", body)
}

func (m *Module) noticeMail(ctx context.Context, n mailNotice) (sdk.Response, error) {
	open := func(outID, msg string) sdk.Response {
		return sdk.Response{Payload: map[string]any{"message": msg, "out_id": outID, "navigate": map[string]any{"object": "MailOutgoing", "id": n.cc + "|" + outID}}}
	}
	var keys [][]any
	var before string
	for _, p := range n.points {
		for _, r := range p.readings {
			key := []any{n.cc, r.equipment, r.register, n.day, r.readingType}
			res, err := m.db.Query(ctx, "SELECT COALESCE(report_mail, ''), reported_on FROM techobj__reading WHERE "+readingKey, key...)
			if err != nil {
				return sdk.Response{}, err
			}
			if len(res.Rows) == 0 {
				continue
			}
			keys = append(keys, key)
			if d := date(res.Rows[0][1]); d != "" {
				before = d
				continue
			}
			// ein Entwurf je Mitteilung, auch wenn mehrere Messpunkte des Vertrags gewählt sind
			if id := crud.Str(res.Rows[0][0]); id != "" {
				return open(id, "Entwurf "+id+" liegt schon im Postausgang – bei geänderten Ständen dort verwerfen und neu anlegen"), nil
			}
		}
	}
	resp, err := m.services.Call(ctx, "MailOutgoing", "compose", map[string]any{"company_code": n.cc, "partner_id": n.partner, "contract_id": n.contract,
		"subject": strings.TrimSpace(n.subject), "body": n.body,
		"origin": map[string]any{"object": "MeterReading", "data": map[string]any{"reported_to": n.reported}}})
	if errors.Is(err, sdk.ErrUnimplemented) {
		return sdk.Response{}, crud.Invalid("Mail nicht möglich: Modul Posteingang fehlt – Versandweg „Brief“ wählen")
	}
	if err != nil {
		return sdk.Response{}, crud.Invalid("Mail nicht angelegt: %v", err)
	}
	var out struct {
		OutID string `json:"out_id"`
	}
	if err := sdk.Decode(resp.Payload, &out); err != nil || out.OutID == "" {
		return sdk.Response{}, crud.Invalid("Mail nicht angelegt: keine Nummer aus dem Postausgang")
	}
	for _, key := range keys {
		if _, err := m.db.Exec(ctx, "UPDATE techobj__reading SET report_mail = ? WHERE "+readingKey, append([]any{out.OutID}, key...)...); err != nil {
			return sdk.Response{}, err
		}
	}
	msg := fmt.Sprintf("Entwurf %s im Postausgang: Stände vom %s an %s", out.OutID, germanDate(n.day), n.reported)
	if before != "" {
		msg += " – schon gemeldet am " + germanDate(before)
	}
	if len(n.skipped) > 0 {
		msg += " – ohne Ablesung am Tag: " + strings.Join(n.skipped, ", ")
	}
	return open(out.OutID, msg), nil
}

const readingKey = "company_code = ? AND equipment_id = ? AND register_code = ? AND read_on = ? AND reading_type = ?"

// mailResultAction: MeterReading.mailResult – Rückmeldung des Postausgangs.
func (m *Module) mailResultAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		CC       string `json:"company_code"`
		OutID    string `json:"out_id"`
		Result   string `json:"result"`
		Document string `json:"document_name"`
		Data     struct {
			ReportedTo string `json:"reported_to"`
		} `json:"data"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	if in.CC == "" || in.OutID == "" {
		return sdk.Response{}, crud.Invalid("company_code und out_id sind Pflicht")
	}
	if err := requireWrite(ctx, "MeterReading", "update", in.CC); err != nil {
		return sdk.Response{}, err
	}
	var err error
	switch in.Result {
	case "SENT":
		_, err = m.db.Exec(ctx, "UPDATE techobj__reading SET reported_to = ?, reported_on = ?, report_document = ? WHERE company_code = ? AND report_mail = ?",
			nilIfEmpty(in.Data.ReportedTo), crud.Today(), nilIfEmpty(in.Document), in.CC, in.OutID)
	case "DISCARDED":
		_, err = m.db.Exec(ctx, "UPDATE techobj__reading SET report_mail = NULL WHERE company_code = ? AND report_mail = ?", in.CC, in.OutID)
	default:
		err = crud.Invalid("result: SENT oder DISCARDED")
	}
	return sdk.Response{Payload: map[string]any{}}, err
}
