package process

import (
	"context"
	"fmt"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Verbleib einer Nachricht aus der App (seit 0.19.0): Der Eingang aus der App (Sichten) fragt,
// was aus einer verarbeiteten Nachricht geworden ist – Nachrichtenart mit „Verbleib“
// Process.appFollowUp (Anmerkung zu einem Vorgang) bzw. ProcessReport.appFollowUp (Meldung).
//
//	Aufruf:  {company_code, object_id, ref}   object_id = Vorgang bzw. Kennung der Meldung, ref = Nachrichten-ID
//	Antwort: {text, process_id, tone}         leer, wenn der Benutzer die Vorgänge nicht lesen darf
//
// So sieht man im Eingang den heutigen Stand: Meldung neu, im Vorgang (welcher, mit Status)
// oder verworfen.

type followUpInput struct {
	CompanyCode string `json:"company_code"`
	ObjectID    string `json:"object_id"`
	Ref         string `json:"ref"`
}

func (in *followUpInput) decode(ctx context.Context, req sdk.Request) (bool, error) {
	if err := sdk.Decode(req.Payload, in); err != nil {
		return false, err
	}
	in.CompanyCode, in.ObjectID, in.Ref = strings.TrimSpace(in.CompanyCode), strings.TrimSpace(in.ObjectID), strings.TrimSpace(in.Ref)
	if in.CompanyCode == "" || in.ObjectID == "" {
		return false, nil
	}
	return sdk.CheckAccess(ctx, processObject, "read", in.CompanyCode)
}

// processLine: „Vorgang RN-2026-0013 Bad erneuern (in Arbeit)“ und die Farbe nach der Art des Status.
func (m *Module) processLine(ctx context.Context, cc, id string) (string, string, error) {
	row, err := m.one(ctx, `SELECT p.subject, COALESCE(s.name, p.status), COALESCE(s.kind, '') FROM process__process p
		LEFT JOIN process__status s ON s.company_code = p.company_code AND s.code = p.status
		WHERE p.company_code = ? AND p.process_id = ?`, cc, id)
	if err != nil {
		return "", "", err
	}
	if row == nil {
		return fmt.Sprintf("Vorgang %s gibt es nicht mehr", id), metamodel.ToneDanger, nil
	}
	tone := metamodel.ToneInfo
	if crud.Str(row[2]) == kindClosed {
		tone = metamodel.ToneSuccess
	}
	return fmt.Sprintf("Vorgang %s %s (%s)", id, crud.Str(row[0]), crud.Str(row[1])), tone, nil
}

// appFollowUpAction: Process.appFollowUp – Verbleib einer Anmerkung zu einem Vorgang.
func (m *Module) appFollowUpAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in followUpInput
	if ok, err := in.decode(ctx, req); err != nil || !ok {
		return sdk.Response{Payload: map[string]any{}}, err
	}
	line, tone, err := m.processLine(ctx, in.CompanyCode, in.ObjectID)
	if err != nil {
		return sdk.Response{}, err
	}
	if in.Ref != "" {
		e, err := m.one(ctx, "SELECT entry_no FROM process__entry WHERE company_code = ? AND process_id = ? AND source_ref = ?", in.CompanyCode, in.ObjectID, in.Ref)
		if err != nil {
			return sdk.Response{}, err
		}
		if e != nil {
			line += fmt.Sprintf(" – Anmerkung im Verlauf (Eintrag %d)", toInt(e[0]))
		}
	}
	return sdk.Response{Payload: map[string]any{"text": line, "process_id": in.ObjectID, "tone": tone}}, nil
}

// reportFollowUpAction: ProcessReport.appFollowUp – Verbleib einer Meldung (Anliegen).
func (m *Module) reportFollowUpAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in followUpInput
	if ok, err := in.decode(ctx, req); err != nil || !ok {
		return sdk.Response{Payload: map[string]any{}}, err
	}
	row, err := m.one(ctx, "SELECT status, COALESCE(subject, ''), COALESCE(process_id, ''), COALESCE(note, '') FROM process__report WHERE company_code = ? AND report_id = ?",
		in.CompanyCode, in.ObjectID)
	if err != nil {
		return sdk.Response{}, err
	}
	if row == nil {
		return sdk.Response{Payload: map[string]any{"text": "Meldung gibt es nicht mehr", "tone": metamodel.ToneDanger}}, nil
	}
	subject, pid := crud.Str(row[1]), crud.Str(row[2])
	out := map[string]any{}
	switch crud.Str(row[0]) {
	case reportAssigned:
		line, tone, err := m.processLine(ctx, in.CompanyCode, pid)
		if err != nil {
			return sdk.Response{}, err
		}
		out["text"], out["process_id"], out["tone"] = line, pid, tone
	case reportDone:
		text := fmt.Sprintf("Meldung „%s“ erledigt", subject)
		if note := crud.Str(row[3]); note != "" {
			text += ": " + note
		}
		out["text"], out["tone"] = text, metamodel.ToneSuccess
	case reportDiscarded:
		text := fmt.Sprintf("Meldung „%s“ verworfen", subject)
		if note := crud.Str(row[3]); note != "" {
			text += ": " + note
		}
		out["text"], out["tone"] = text, metamodel.ToneMuted
	default:
		out["text"], out["tone"] = fmt.Sprintf("Meldung „%s“ ist neu – noch kein Vorgang (Vorgänge → Meldungen aus der App)", subject), metamodel.ToneAttention
	}
	return sdk.Response{Payload: out}, nil
}
