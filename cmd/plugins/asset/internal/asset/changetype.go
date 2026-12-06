package asset

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// changeTypeAction (seit 0.5.0): Objektart eines Objekts nachträglich ändern,
// z. B. eine als „Sonstiges“ erfasste Skulptur wird Kunstwerk. Die Objekt-ID
// bleibt (Buchungen, Verträge und Dokumente verweisen auf sie); das Kürzel der
// neuen Art gilt nur für neue Objekte. Bestandteile müssen zur neuen Art passen.
func (m *Module) changeTypeAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID   string         `json:"id"`
		Data map[string]any `json:"data"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, id, ok := strings.Cut(in.ID, "|")
	if !ok || cc == "" || id == "" {
		return sdk.Response{}, crud.Invalid("Objekt-ID %q: erwartet Buchungskreis|Objekt", in.ID)
	}
	if err := requireWrite(ctx, "Asset", "update", cc); err != nil {
		return sdk.Response{}, err
	}
	a, err := m.assetOf(ctx, cc, id)
	if err != nil {
		return sdk.Response{}, err
	}
	typ := trimUpper(in.Data["new_type"])
	if typ == "" {
		return sdk.Response{}, crud.Invalid("Bitte die neue Objektart wählen")
	}
	if typ == a.Type {
		return sdk.Response{}, crud.Invalid("%s ist schon von der Objektart %s", id, typ)
	}
	if _, err := m.typePrefix(ctx, cc, typ); err != nil {
		return sdk.Response{}, err
	}
	allowed, err := m.partTypes(ctx, cc, typ)
	if err != nil {
		return sdk.Response{}, err
	}
	// Eigene Bestandteile müssen zur neuen Art passen …
	res, err := m.db.Query(ctx, `SELECT DISTINCT a.asset_id, a.asset_type FROM asset__part p
		JOIN asset__asset a ON a.company_code = p.company_code AND a.asset_id = p.part_id
		WHERE p.company_code = ? AND p.asset_id = ?`, cc, id)
	if err != nil {
		return sdk.Response{}, err
	}
	for _, r := range res.Rows {
		if !slices.Contains(allowed, crud.Str(r[1])) {
			return sdk.Response{}, crud.Invalid("Objektart %s erlaubt keine Bestandteile der Art %s (%s) – erst den Bestandteil beenden oder die Objektart einstellen",
				typ, crud.Str(r[1]), crud.Str(r[0]))
		}
	}
	// … und die neue Art muss im übergeordneten Objekt erlaubt sein.
	res, err = m.db.Query(ctx, `SELECT DISTINCT a.asset_id, a.asset_type FROM asset__part p
		JOIN asset__asset a ON a.company_code = p.company_code AND a.asset_id = p.asset_id
		WHERE p.company_code = ? AND p.part_id = ?`, cc, id)
	if err != nil {
		return sdk.Response{}, err
	}
	for _, r := range res.Rows {
		pt, err := m.partTypes(ctx, cc, crud.Str(r[1]))
		if err != nil {
			return sdk.Response{}, err
		}
		if !slices.Contains(pt, typ) {
			return sdk.Response{}, crud.Invalid("%s ist Bestandteil von %s; dessen Objektart %s erlaubt keine Bestandteile der Art %s",
				id, crud.Str(r[0]), crud.Str(r[1]), typ)
		}
	}
	if _, err := m.db.Exec(ctx, `UPDATE asset__asset SET asset_type = ?, changed_at = ?, changed_by = ? WHERE company_code = ? AND asset_id = ?`,
		typ, time.Now().UTC().Format(time.RFC3339), nilIfEmpty(sdk.CallFromContext(ctx).UserID), cc, id); err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"id": in.ID, "asset_type": typ,
		"message": "Objektart von " + id + " geändert: " + a.Type + " → " + typ + " (ID bleibt)"}}, nil
}

func (m *Module) partTypes(ctx context.Context, cc, typ string) ([]string, error) {
	res, err := m.db.Query(ctx, "SELECT part_types FROM asset__asset_type WHERE company_code = ? AND code = ?", cc, typ)
	if err != nil || len(res.Rows) == 0 {
		return nil, err
	}
	return splitCodes(crud.Str(res.Rows[0][0])), nil
}
