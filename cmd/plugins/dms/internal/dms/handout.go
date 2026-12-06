package dms

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// handOutAction (seit 0.43.0): ein abgelegtes Dokument, das nicht ins Archiv
// gehört (z. B. Unterlagen eines Kunden), herausgeben – die Datei zieht aus dem
// Archiv in ein Weiterleitungsziel, die Verweise an Objekten und Verträgen
// entfallen, das Dokument bleibt als „weitergeleitet“ nachvollziehbar.
func (m *Module) handOutAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		Data struct {
			Target string `json:"forward_target"`
		} `json:"data"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	d, err := m.writableDoc(ctx, req.Payload, "discard")
	if err != nil {
		return sdk.Response{}, err
	}
	if d.Status != stFiled {
		return sdk.Response{}, crud.Invalid("Nur abgelegte Dokumente lassen sich herausgeben")
	}
	code := trimUpper(in.Data.Target)
	res, err := m.db.Query(ctx, `SELECT name, path, is_active FROM dms__forward WHERE company_code = ? AND code = ?`, d.CC, code)
	if err != nil {
		return sdk.Response{}, err
	}
	if len(res.Rows) == 0 {
		return sdk.Response{}, crud.Invalid("Weiterleitungsziel %s gibt es im Buchungskreis %s nicht", code, d.CC)
	}
	if !crud.AsBool(res.Rows[0][2]) {
		return sdk.Response{}, crud.Invalid("Weiterleitungsziel %s ist inaktiv", code)
	}
	name, dir := crud.Str(res.Rows[0][0]), crud.Str(res.Rows[0][1])
	a, err := m.archiveByCode(ctx, d.Archive)
	if err != nil {
		return sdk.Response{}, err
	}
	content, err := a.Load(d.Location)
	if err != nil {
		return sdk.Response{}, crud.Invalid("Datei im Archiv nicht lesbar: %v", err)
	}
	file := d.FileName
	if file == "" {
		file = filepath.Base(d.Location)
	}
	p, err := writeNew(dir, safeFileName(filepath.Base(file)), content)
	if err != nil {
		return sdk.Response{}, crud.Invalid("Weiterleitungsziel %s: %v", code, err)
	}
	if err := a.Remove(d.Location); err != nil {
		return sdk.Response{}, err
	}
	call := sdk.CallFromContext(ctx)
	if _, err := m.db.Exec(ctx, `UPDATE dms__document SET status = ?, removed_at = ?, removed_by = ?, forwarded_to = ? WHERE id = ? AND status = ?`,
		stForwarded, now(), nilIfEmpty(call.UserID), p, d.ID, stFiled); err != nil {
		return sdk.Response{}, err
	}
	refs, err := m.activeRefs(ctx, d.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	for _, r := range refs {
		m.detachRef(ctx, r)
	}
	for _, t := range []string{"dms__document_text", "dms__document_search"} {
		if _, err := m.db.Exec(ctx, `DELETE FROM `+t+` WHERE document_id = ?`, d.ID); err != nil {
			return sdk.Response{}, err
		}
	}
	line := fmt.Sprintf("Aus dem Archiv herausgegeben an %s %s: %s (war %s)", code, name, p, d.Location)
	m.appendLog(ctx, d.ID, line)
	return sdk.Response{Payload: map[string]any{"message": line}}, nil
}
