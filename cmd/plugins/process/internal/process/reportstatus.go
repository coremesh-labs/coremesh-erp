package process

import (
	"context"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Stand der Meldungen für die App (seit 0.24.0): Der Export fragt beim Veröffentlichen je
// Teilnehmer (Nachrichtenart MELDUNG, „Stand für die App“) und legt die Antwort in die
// Startdatei; das Modul „Melden“ zeigt sie und räumt Abgeschlossenes weg.
//
//	ProcessReport.appStatus {company_code, participant_id, objects: [Vorgänge, die er in der App sieht]}
//	→ {stand: {archiv_tage, meldungen: [{id, betreff, erstellt, status, am, text, vorgang, selbst}]},
//	   meldungen: [{id, titel, text}]}        (Push, je Kennung einmal)
//
// status: NEU, VORGANG (in Bearbeitung), ERLEDIGT, VERWORFEN. vorgang nur, wenn der Teilnehmer
// ihn in der App sieht. Die Liste ist vollständig: was fehlt, ist länger als archiv_tage
// abgeschlossen. Bemerkung und Inhalte des Vorgangs gehen nicht hinaus.

const (
	reportArchiveDays = 30
	closedByApp       = "app"

	appNew       = "NEU"
	appProcess   = "VORGANG"
	appDone      = "ERLEDIGT"
	appDiscarded = "VERWORFEN"
)

func (m *Module) reportStatusAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		CompanyCode   string   `json:"company_code"`
		ParticipantID string   `json:"participant_id"`
		Objects       []string `json:"objects"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	if in.CompanyCode == "" || in.ParticipantID == "" {
		return sdk.Response{}, crud.Invalid("Stand der Meldungen: Buchungskreis und Teilnehmer nötig")
	}
	// ohne Recht ein Fehler, keine leere Liste: die App hielte sonst alles für abgeschlossen
	if ok, err := sdk.CheckAccess(ctx, processObject, "read", in.CompanyCode); err != nil {
		return sdk.Response{}, err
	} else if !ok {
		return sdk.Response{}, sdk.ErrPermissionDenied
	}
	visible := map[string]bool{}
	for _, o := range in.Objects {
		visible[o] = true
	}
	cfg, err := m.one(ctx, "SELECT archive_days FROM process__report_setting WHERE company_code = ?", in.CompanyCode)
	if err != nil {
		return sdk.Response{}, err
	}
	days := reportArchiveDays
	if cfg != nil && toInt(cfg[0]) > 0 {
		days = toInt(cfg[0])
	}
	today, err := time.Parse("2006-01-02", m.today())
	if err != nil {
		return sdk.Response{}, err
	}
	limit := today.AddDate(0, 0, -days).Format("2006-01-02")
	res, err := m.db.Query(ctx, `SELECT r.report_id, r.subject, COALESCE(r.created_at, r.received_at), r.status, COALESCE(r.closed_at, r.changed_at, r.received_at),
		COALESCE(r.reply, ''), COALESCE(r.closed_by, ''), COALESCE(r.process_id, ''), p.process_id, COALESCE(s.kind, ''), p.closed_on
		FROM process__report r LEFT JOIN process__process p ON p.company_code = r.company_code AND p.process_id = r.process_id
		LEFT JOIN process__status s ON s.company_code = p.company_code AND s.code = p.status
		WHERE r.company_code = ? AND r.participant_id = ? ORDER BY r.received_at DESC, r.report_id`, in.CompanyCode, in.ParticipantID)
	if err != nil {
		return sdk.Response{}, err
	}
	list, push := []any{}, []any{}
	for _, r := range res.Rows {
		id, subject, at, text := crud.Str(r[0]), crud.Str(r[1]), dateText(r[4]), crud.Str(r[5])
		it := map[string]any{"id": id, "betreff": subject, "erstellt": crud.Str(r[2])}
		self := false
		status, title := appNew, ""
		switch crud.Str(r[3]) {
		case reportDone:
			self = crud.Str(r[6]) == closedByApp
			status, title = appDone, "Erledigt: "+subject
		case reportDiscarded:
			status, title = appDiscarded, "Nicht weiter verfolgt: "+subject
		case reportAssigned:
			status, title = appProcess, "In Bearbeitung: "+subject
			if pid := crud.Str(r[7]); visible[pid] {
				it["vorgang"] = pid
			}
			if r[8] == nil || crud.Str(r[9]) == kindClosed { // abgeschlossen bzw. gelöscht
				status, title = appDone, "Erledigt: "+subject
				if d := dateText(r[10]); d != "" {
					at = d
				}
			}
		}
		it["status"] = status
		if status == appDone || status == appDiscarded {
			if at < limit {
				continue
			}
			it["am"] = at
		}
		if text != "" {
			it["text"] = text
		}
		if self {
			it["selbst"] = true
		}
		list = append(list, it)
		if title != "" && !self {
			push = append(push, map[string]any{"id": id + ":" + status, "titel": title, "text": strings.TrimSpace(text)})
		}
	}
	return sdk.Response{Payload: map[string]any{"stand": map[string]any{"archiv_tage": days, "meldungen": list}, "meldungen": push}}, nil
}
