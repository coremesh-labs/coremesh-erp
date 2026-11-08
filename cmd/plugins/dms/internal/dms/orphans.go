package dms

import (
	"context"
	"fmt"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Dokumente ohne Bezug (seit 0.38.0): Entfernt jemand einen Verweis im Abschnitt
// Dokumente (Plugin document, Event Documents.detach), löst das DMS seinen Bezug.
// Hat das Dokument danach keinen Bezug mehr und nennt seine Dokumentart eine
// „Ablagefrist ohne Bezug“, gilt diese ab heute (nur wenn sie kürzer ist).
// „Abgelaufene Dokumente ohne Bezug löschen“ am Buchungskreis räumt dann auf.

// onVerweisDetached: Bezüge mit diesem Verweis (Plugin document) beenden.
func (m *Module) onVerweisDetached(ctx context.Context, refID string) (int, error) {
	res, err := m.db.Query(ctx, `SELECT document_id, line_no, object, object_key FROM dms__document_ref WHERE doc_ref_id = ? AND is_active = ?`,
		refID, true)
	if err != nil {
		return 0, err
	}
	for _, r := range res.Rows {
		doc := crud.Str(r[0])
		if _, err := m.db.Exec(ctx, `UPDATE dms__document_ref SET is_active = ?, doc_ref_id = NULL WHERE document_id = ? AND line_no = ?`,
			false, doc, r[1]); err != nil {
			return 0, err
		}
		m.appendLog(ctx, doc, "Bezug "+crud.Str(r[2])+" "+crud.Str(r[3])+" entfernt (Abschnitt Dokumente)")
		m.refreshSearch(ctx, doc)
		m.afterRefRemoved(ctx, doc, crud.Str(r[2])+" "+crud.Str(r[3]))
	}
	return len(res.Rows), nil
}

// afterRefRemoved: ohne Bezug → Ablagefrist ohne Bezug der Dokumentart ab heute.
func (m *Module) afterRefRemoved(ctx context.Context, docID, what string) {
	if err := m.applyOrphanRetention(ctx, docID); err != nil {
		m.log.WarnContext(ctx, "Frist ohne Bezug nicht gesetzt", "document", docID, "ref", what, "err", err.Error())
	}
}

func (m *Module) applyOrphanRetention(ctx context.Context, docID string) error {
	res, err := m.db.Query(ctx, `SELECT d.status, COALESCE(t.orphan_retention, ''), COALESCE(d.retain_until, ''),
		(SELECT COUNT(*) FROM dms__document_ref r WHERE r.document_id = d.id AND r.is_active = ?)
		FROM dms__document d LEFT JOIN dms__doc_type t ON t.code = d.doc_type WHERE d.id = ?`, true, docID)
	if err != nil || len(res.Rows) == 0 {
		return err
	}
	r := res.Rows[0]
	code := crud.Str(r[1])
	if crud.Str(r[0]) != stFiled || code == "" || toInt(r[3]) > 0 {
		return nil
	}
	until, err := m.retainUntil(ctx, code, today())
	if err != nil || until == "" {
		return err
	}
	if cur := dateOf(r[2]); cur != "" && cur <= until {
		return nil // läuft ohnehin früher ab
	}
	if _, err := m.db.Exec(ctx, `UPDATE dms__document SET retain_until = ? WHERE id = ?`, until, docID); err != nil {
		return err
	}
	m.appendLog(ctx, docID, "ohne Bezug: aufbewahren bis "+until+" (Ablagefrist ohne Bezug "+code+")")
	return nil
}

// removeOrphansAction: DmsCompany.removeOrphans {id} – abgelegte Dokumente ohne Bezug
// mit abgelaufener Frist löschen (wie „Nach Fristablauf löschen“, Recht remove).
func (m *Module) removeOrphansAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc := strings.TrimSpace(in.ID)
	if err := requireWrite(ctx, docObject, "remove", cc); err != nil {
		return sdk.Response{}, err
	}
	res, err := m.db.Query(ctx, `SELECT `+docCols+` FROM dms__document d WHERE company_code = ? AND status = ?
		AND retain_until IS NOT NULL AND retain_until <> '' AND retain_until < ?
		AND NOT EXISTS (SELECT 1 FROM dms__document_ref r WHERE r.document_id = d.id AND r.is_active = ?) ORDER BY name`,
		cc, stFiled, today(), true)
	if err != nil {
		return sdk.Response{}, err
	}
	var names, failed []string
	for _, row := range res.Rows {
		d := scanDoc(row)
		if err := m.removeFiled(ctx, d); err != nil {
			failed = append(failed, d.Name+": "+err.Error())
			continue
		}
		names = append(names, d.Name)
	}
	msg := fmt.Sprintf("Buchungskreis %s: %d Dokumente ohne Bezug gelöscht", cc, len(names))
	if len(failed) > 0 {
		msg += fmt.Sprintf("; %d nicht: %s", len(failed), strings.Join(failed, "; "))
	}
	return sdk.Response{Payload: map[string]any{"removed": names, "failed": failed, "message": msg}}, nil
}
