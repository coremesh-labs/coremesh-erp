package bank

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Kontoauszüge aus dem DMS (seit 0.17.0): Wer keine CSV-Datei von der Bank bekommt,
// legt die Auszüge als PDF im DMS ab (Bezug: das Bankkonto). „Auszüge aus dem DMS
// einlesen …“ am Bankkonto bietet die noch nicht eingelesenen zum Ankreuzen an und
// liest ihren erkannten Text (DmsDocument.text) mit einem Importformat der Art Text –
// je Auszug eine Einlesung mit Verweis auf das Dokument, Summenprüfung über Anfangs-
// und Endbestand.

const actImportDMS = "importDms"

// dmsStatements: abgelegte Dokumente mit Bezug auf das Bankkonto, ohne Einlesung (ID → Text), nach Datum.
func (m *Module) dmsStatements(ctx context.Context, a *accountRow) ([]map[string]any, error) {
	resp, err := m.services.Call(ctx, "DmsDocument", "list", map[string]any{"query": map[string]any{
		"company_code": a.CC, "status": "FILED", "ref": accountObject + "|" + a.CC + "|" + a.ID}})
	if err != nil {
		return nil, err
	}
	var r struct {
		Items []map[string]any `json:"items"`
	}
	if err := sdk.Decode(resp.Payload, &r); err != nil {
		return nil, err
	}
	res, err := m.db.Query(ctx, `SELECT document_id FROM bank__import WHERE company_code = ? AND account_id = ? AND document_id IS NOT NULL`, a.CC, a.ID)
	if err != nil {
		return nil, err
	}
	done := map[string]bool{}
	for _, row := range res.Rows {
		done[crud.Str(row[0])] = true
	}
	var out []map[string]any
	for _, d := range r.Items {
		if id := crud.Str(d["id"]); id != "" && !done[id] {
			out = append(out, d)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return docDate(out[i]) < docDate(out[j]) })
	return out, nil
}

func docDate(d map[string]any) string {
	v, _ := crud.ParseDate(d["doc_date"])
	return v
}

func docLabel(d map[string]any) string {
	l := strings.TrimSpace(crud.Str(d["title"]))
	if l == "" {
		l = crud.Str(d["name"])
	}
	if dd := docDate(d); dd != "" {
		l = dd[8:10] + "." + dd[5:7] + "." + dd[:4] + " – " + l
	}
	return l
}

// accountFormState: Auszüge zum Ankreuzen; Format-Vorschlag des Kontos.
func (m *Module) accountFormState(ctx context.Context, req metamodel.FormStateRequest) (metamodel.FormState, error) {
	st := metamodel.FormState{Fields: map[string]metamodel.FieldState{}}
	if req.Action != actImportDMS {
		return st, nil
	}
	a, _, err := m.accountOfRequest(ctx, map[string]any{"id": req.ID})
	if err != nil {
		st.Message = err.Error()
		return st, nil
	}
	if strings.TrimSpace(req.Values["import_format"]) == "" && a.Format != "" {
		f := a.Format
		st.Fields["import_format"] = metamodel.FieldState{Value: &f}
	}
	docs, err := m.dmsStatements(ctx, a)
	if errors.Is(err, sdk.ErrUnimplemented) {
		st.Message = "Das DMS ist nicht gestartet"
		return st, nil
	}
	if err != nil {
		st.Message = err.Error()
		return st, nil
	}
	opts := make([]metamodel.Option, 0, len(docs))
	for _, d := range docs {
		opts = append(opts, metamodel.Option{Value: crud.Str(d["id"]), Label: docLabel(d)})
	}
	st.Fields["dms_docs"] = metamodel.FieldState{Options: opts}
	if len(opts) == 0 {
		st.Message = "Keine neuen Auszüge im DMS – Auszüge mit Bezug auf das Bankkonto " + a.ID + " ablegen"
	}
	return st, nil
}

// importDMSAction: die gewählten Auszüge nacheinander (nach Dokumentdatum) einlesen.
func (m *Module) importDMSAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	a, data, err := m.accountOfRequest(ctx, req.Payload)
	if err != nil {
		return sdk.Response{}, err
	}
	pick := splitIDs(data["dms_docs"])
	if len(pick) == 0 {
		return sdk.Response{}, crud.Invalid("Kontoauszüge wählen")
	}
	docs, err := m.dmsStatements(ctx, a)
	if err != nil {
		return sdk.Response{}, err
	}
	format := trimUpper(data["import_format"])
	var lines []string
	newRows := 0
	for _, d := range docs {
		id := crud.Str(d["id"])
		if !slices.Contains(pick, id) {
			continue
		}
		resp, err := m.services.Call(ctx, "DmsDocument", "text", map[string]any{"id": id})
		if err != nil {
			return sdk.Response{}, fmt.Errorf("%s: %w", docLabel(d), err)
		}
		var t struct {
			Text string `json:"text"`
		}
		if err := sdk.Decode(resp.Payload, &t); err != nil {
			return sdk.Response{}, err
		}
		if strings.TrimSpace(t.Text) == "" { // noch nicht erkannt: jetzt (Text-Ebene des PDF bzw. Texterkennung)
			if _, err := m.services.Call(ctx, "DmsDocument", "recognize", map[string]any{"id": id}); err == nil {
				if resp, err := m.services.Call(ctx, "DmsDocument", "text", map[string]any{"id": id}); err == nil {
					_ = sdk.Decode(resp.Payload, &t)
				}
			}
		}
		if strings.TrimSpace(t.Text) == "" {
			return sdk.Response{}, crud.Invalid("%s: kein Text erkannt – im DMS „Text erkennen“", docLabel(d))
		}
		out, err := m.importTexts(ctx, a, format, crud.Str(d["name"]), []string{t.Text}, id)
		if err != nil {
			msg := fmt.Sprintf("%s: %v", docLabel(d), err)
			if len(lines) > 0 {
				msg += " – davor eingelesen: " + strings.Join(lines, "; ")
			}
			return sdk.Response{}, crud.Invalid("%s", msg)
		}
		p, _ := out.Payload.(map[string]any)
		newRows += int(toInt(p["rows_new"]))
		lines = append(lines, fmt.Sprintf("%s: %d neu", docLabel(d), toInt(p["rows_new"])))
	}
	if len(lines) == 0 {
		return sdk.Response{}, crud.Invalid("Die gewählten Auszüge sind schon eingelesen")
	}
	return sdk.Response{Payload: map[string]any{"rows_new": newRows,
		"message": fmt.Sprintf("%d Auszüge eingelesen, %d neue Umsätze: %s", len(lines), newRows, strings.Join(lines, "; "))}}, nil
}

// splitIDs: Mehrfachauswahl (Liste oder Text mit Komma bzw. Zeilen).
func splitIDs(v any) []string {
	var parts []string
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			parts = append(parts, crud.Str(e))
		}
	case []string:
		parts = x
	case string:
		parts = strings.FieldsFunc(x, func(r rune) bool { return r == ',' || r == '\n' })
	}
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}
