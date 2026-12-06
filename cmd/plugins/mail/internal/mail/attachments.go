package mail

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox"
)

// Anhänge aus dem DMS (seit 0.19.0): Am Entwurf im Postausgang wählt „Anhang aus dem
// DMS …“ abgelegte Dokumente – zum Ankreuzen die am Vorgang, am Vertrag und am Empfänger,
// sonst eines über die Suche. Gespeichert sind nur die Dokument-IDs (Spalte attachments,
// eine je Zeile); den Inhalt holt erst der Versand aus dem DMS. Die gesendete Mail im DMS
// (.eml) enthält die Anhänge, der Verlaufseintrag im Vorgang nennt sie.

const (
	actAttach = "attachDoc"
	actDetach = "detachDoc"
)

var lookupDocument = &metamodel.Lookup{Object: "DmsDocument", ValueField: "id", LabelFields: []string{"name", "title"},
	Columns: []string{"doc_date", "name", "title", "doc_type"}, Filters: map[string]string{"company_code": "company_code", "status": "=FILED"}}

var attachFields = []crud.Field{
	{Key: "anhaenge", Label: "Anhänge", Help: "Dokumente aus dem DMS, die beim Senden als Dateien mitgehen – „Anhang aus dem DMS …“ bzw. „Anhänge entfernen …“",
		Type: tArea, ReadOnly: true, Virtual: true, Wide: true},
	{Key: "attach_docs", Label: "Dokumente", Help: "Abgelegte Dokumente am Vorgang, am Vertrag und am Empfänger (Geschäftspartner) der Mail zum Ankreuzen",
		Type: metamodel.TypeSelect, ActionOnly: true, Multiple: true},
	{Key: "attach_doc", Label: "Weiteres Dokument", Help: "Ein abgelegtes Dokument, das nicht in der Liste steht – Suche nach Name oder Titel",
		Type: tText, ActionOnly: true, Lookup: lookupDocument},
	{Key: "detach_docs", Label: "Entfernen", Help: "Diese Anhänge gehen nicht mit; das Dokument im DMS bleibt", Type: metamodel.TypeSelect, ActionOnly: true, Multiple: true,
		Required: true},
}

func (m *Module) attachActions() []crud.Action {
	return []crud.Action{
		{ActionConfig: metamodel.ActionConfig{Name: actAttach, Label: "Anhang aus dem DMS …", Icon: "icon-paperclip", Record: true, FormState: true,
			Fields: []string{"attach_docs", "attach_doc"}}, Handle: m.attachAction},
		{ActionConfig: metamodel.ActionConfig{Name: actDetach, Label: "Anhänge entfernen …", Icon: "icon-x", Record: true, FormState: true,
			Fields: []string{"detach_docs"}}, Handle: m.detachAction},
	}
}

// attachIDs: gespeicherte Dokument-IDs des Entwurfs.
func attachIDs(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" && !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out
}

// docLabel: Name und Titel des Dokuments; ohne DMS bzw. gelöscht nur die ID.
func (m *Module) docLabel(ctx context.Context, id string) string {
	resp, err := m.services.Call(ctx, "DmsDocument", "get", map[string]any{"id": id})
	if err != nil {
		return id + " (nicht im DMS)"
	}
	var d map[string]any
	if sdk.Decode(resp.Payload, &d) != nil {
		return id
	}
	return docText(d, id)
}

func docText(d map[string]any, id string) string {
	name, title := crud.Str(d["name"]), crud.Str(d["title"])
	switch {
	case name != "" && title != "" && title != name:
		return name + " – " + title
	case name != "":
		return name
	case title != "":
		return title
	}
	return id
}

// attachCandidates: abgelegte Dokumente an Vorgang, Vertrag und Partner der Mail (ID → Text).
func (m *Module) attachCandidates(ctx context.Context, o *outRow) ([]string, map[string]string) {
	var order []string
	texts := map[string]string{}
	add := func(q map[string]any) {
		q["company_code"], q["status"] = o.CC, "FILED"
		resp, err := m.services.Call(ctx, "DmsDocument", "list", map[string]any{"query": q})
		if err != nil {
			return
		}
		for _, d := range listItems(resp.Payload) {
			id := crud.Str(d["id"])
			if id != "" && texts[id] == "" {
				order = append(order, id)
				texts[id] = docText(d, id)
			}
		}
	}
	if o.Process != "" {
		add(map[string]any{"ref": "Process|" + o.CC + "|" + o.Process})
	}
	if o.Contract != "" {
		add(map[string]any{"ref": "Contract|" + o.CC + "|" + o.Contract})
	}
	if o.Partner != "" {
		add(map[string]any{"partner_id": o.Partner})
	}
	return order, texts
}

func listItems(p any) []map[string]any {
	var r struct {
		Items []map[string]any `json:"items"`
	}
	_ = sdk.Decode(p, &r)
	return r.Items
}

// attachFormState: Dokumente zum Ankreuzen bzw. die Anhänge zum Entfernen.
func (m *Module) attachFormState(ctx context.Context, req metamodel.FormStateRequest, st *metamodel.FormState) {
	o, err := m.loadOutgoing(ctx, req.ID)
	if err != nil {
		st.Message = errText(err)
		return
	}
	have := o.Attach
	switch req.Action {
	case actAttach:
		order, texts := m.attachCandidates(ctx, o)
		var opts []metamodel.Option
		for _, id := range order {
			if !slices.Contains(have, id) {
				opts = append(opts, metamodel.Option{Value: id, Label: texts[id]})
			}
		}
		if len(opts) == 0 {
			st.Fields["attach_docs"] = metamodel.FieldState{Visible: ptr(false)}
			st.Message = "Am Vorgang, Vertrag und Empfänger liegen keine weiteren Dokumente – eines über „Weiteres Dokument“ suchen"
		} else {
			st.Fields["attach_docs"] = metamodel.FieldState{Options: opts}
		}
	case actDetach:
		opts := make([]metamodel.Option, len(have))
		for i, id := range have {
			opts[i] = metamodel.Option{Value: id, Label: m.docLabel(ctx, id)}
		}
		st.Fields["detach_docs"] = metamodel.FieldState{Options: opts}
		if len(have) == 0 {
			st.Message = "Die Mail hat keine Anhänge"
		}
	}
}

func (m *Module) draftForAttach(ctx context.Context, payload any) (*outRow, map[string]any, error) {
	var in struct {
		ID   string         `json:"id"`
		Data map[string]any `json:"data"`
	}
	if err := sdk.Decode(payload, &in); err != nil {
		return nil, nil, err
	}
	o, err := m.loadOutgoing(ctx, in.ID)
	if err != nil {
		return nil, nil, err
	}
	if err := requireWrite(ctx, outgoingObject, "update", o.CC); err != nil {
		return nil, nil, err
	}
	if o.Status == outSent {
		return nil, nil, crud.Invalid("Mail %s ist gesendet – „Als neuen Entwurf kopieren“", o.ID)
	}
	return o, in.Data, nil
}

func (m *Module) saveAttachIDs(ctx context.Context, o *outRow, ids []string) error {
	return m.updateRow(ctx, "mail__outgoing", map[string]any{"attachments": nilIfEmpty(strings.Join(ids, "\n")), "status": outDraft,
		"changed_at": m.stamp(), "changed_by": nilIfEmpty(userOf(ctx))}, "company_code = ? AND out_id = ?", o.CC, o.ID)
}

func (m *Module) attachAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	o, data, err := m.draftForAttach(ctx, req.Payload)
	if err != nil {
		return sdk.Response{}, err
	}
	pick := splitList(data["attach_docs"])
	if d := strings.TrimSpace(crud.Str(data["attach_doc"])); d != "" {
		pick = append(pick, d)
	}
	if len(pick) == 0 {
		return sdk.Response{}, crud.Invalid("Kein Dokument gewählt")
	}
	have := slices.Clone(o.Attach)
	var added []string
	for _, id := range pick {
		if slices.Contains(have, id) {
			continue
		}
		resp, err := m.services.Call(ctx, "DmsDocument", "get", map[string]any{"id": id})
		if err != nil {
			return sdk.Response{}, crud.Invalid("Dokument %s: %v", id, unavailableDMS(err))
		}
		var d map[string]any
		if err := sdk.Decode(resp.Payload, &d); err != nil {
			return sdk.Response{}, err
		}
		if cc := crud.Str(d["company_code"]); cc != "" && cc != o.CC {
			return sdk.Response{}, crud.Invalid("Dokument %s gehört zu Buchungskreis %s", docText(d, id), cc)
		}
		have = append(have, id)
		added = append(added, docText(d, id))
	}
	if len(added) == 0 {
		return sdk.Response{Payload: map[string]any{"message": "Schon angehängt"}}, nil
	}
	if err := m.saveAttachIDs(ctx, o, have); err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": "Angehängt: " + strings.Join(added, "; ")}}, nil
}

func (m *Module) detachAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	o, data, err := m.draftForAttach(ctx, req.Payload)
	if err != nil {
		return sdk.Response{}, err
	}
	drop := splitList(data["detach_docs"])
	have := o.Attach
	keep := slices.DeleteFunc(slices.Clone(have), func(id string) bool { return slices.Contains(drop, id) })
	if len(keep) == len(have) {
		return sdk.Response{}, crud.Invalid("Kein Anhang gewählt")
	}
	if err := m.saveAttachIDs(ctx, o, keep); err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": fmt.Sprintf("%d Anhang/Anhänge entfernt", len(have)-len(keep))}}, nil
}

func unavailableDMS(err error) error {
	if errors.Is(err, sdk.ErrUnimplemented) {
		return fmt.Errorf("DMS nicht verfügbar")
	}
	return err
}

// attachFiles: Inhalte der Anhänge aus dem DMS für den Versand; fehlt eines, wird nicht gesendet.
func (m *Module) attachFiles(ctx context.Context, o *outRow) ([]mailbox.File, []string, error) {
	var files []mailbox.File
	var names []string
	for _, id := range o.Attach {
		resp, err := m.services.Call(ctx, "DmsDocument", "content", map[string]any{"id": id})
		if err != nil {
			return nil, nil, crud.Invalid("Nicht gesendet – Anhang %s: %v (ggf. „Anhänge entfernen …“)", m.docLabel(ctx, id), unavailableDMS(err))
		}
		var c metamodel.Content
		if err := sdk.Decode(resp.Payload, &c); err != nil {
			return nil, nil, err
		}
		data, err := base64.StdEncoding.DecodeString(c.Content)
		if err != nil {
			return nil, nil, crud.Invalid("Anhang %s: Inhalt nicht lesbar", id)
		}
		name := attachName(c.FileName, id, names)
		files = append(files, mailbox.File{Name: name, ContentType: firstNonEmpty(c.ContentType, "application/octet-stream"), Data: data})
		names = append(names, name)
	}
	return files, names, nil
}

// attachName: Dateiname im Anhang – ohne die Doppelpunkte der DMS-Namen (Mailprogramme
// unter Windows), eindeutig in der Mail.
func attachName(name, id string, taken []string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		name = id
	}
	name = strings.NewReplacer(":", "_", "/", "_", "\\", "_").Replace(name)
	base, ext := name, ""
	if i := strings.LastIndex(name, "."); i > 0 {
		base, ext = name[:i], name[i:]
	}
	for n := 2; slices.Contains(taken, name); n++ {
		name = fmt.Sprintf("%s_%d%s", base, n, ext)
	}
	return name
}
