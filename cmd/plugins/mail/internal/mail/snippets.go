package mail

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"

	"github.com/coremesh-labs/coremesh-erp/pkg/reportapi"
)

// Textbausteine des Mail-Editors (seit 0.3.0, Katalog MailSnippet): Bezeichnung, Object
// (aus dem der Anwender zuerst wählt, z. B. Geschäftspartner; leer = ohne Auswahl) und
// Vorlage mit Platzhaltern {feld}. Die Felder sind die des gewählten Datensatzes
// (Geschäftspartner: Name, Anrede, Anschrift und Kommunikation wie in Schreiben),
// dazu {heute}. Zeilen, deren Platzhalter alle leer bleiben, entfallen (z. B. Land).

const snippetObject = "MailSnippet"

var placeholderRe = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_.]*)\}`)

// snippetExamples: Vorschläge für „Beispiele anlegen“ (nur fehlende Schlüssel).
var snippetExamples = []struct{ code, label, object, template string }{
	{"ANSCHRIFT", "Kontakte", "BusinessPartner", "{title}\n{name}\n{street}\n{zip} {city}\nTel. {contact.PHONE}\nE-Mail {contact.EMAIL}"},
	{"ANREDE", "Briefanrede", "", "{letter_salutation},"}, // Verweis (ref)
	{"VORGANG", "Vorgang", "Process", "Vorgang {process_id}: {subject}"},
	{"VERTRAG", "Vertrag", "Contract", "Vertrag {contract_id} – {designation}"},
	{"HEUTE", "Datum heute", "", "{heute}"},
}

func (m *Module) snippet() *crud.Entity {
	return &crud.Entity{
		Object: snippetObject, Customizing: true, Title: "Textbausteine", Icon: "icon-file-text", Table: "mail__snippet", Section: "Einstellungen",
		Keys: []string{"code"}, Order: "sort_order, code", StatusField: "is_active", TitleField: "label", Search: []string{"code", "label"},
		Fields: []crud.Field{
			{Key: "code", Label: "Schlüssel", Help: "z. B. ANSCHRIFT", Short: "Schlüssel", Type: tText, Required: true, Listable: true, Immutable: true},
			{Key: "label", Label: "Bezeichnung", Help: "Text des Knopfs im Editor", Short: "Bezeichnung", Type: tText, Required: true, Listable: true},
			{Key: "object", Label: "Auswahl aus", Help: "Object, z. B. BusinessPartner, Process, Contract; leer = ohne Auswahl", Short: "Auswahl aus", Type: tText, Listable: true},
			{Key: "template", Label: "Vorlage", Type: tArea, Required: true, Wide: true,
				Help: "Platzhalter {feld} – die Felder des gewählten Datensatzes, z. B. {name}, {street}, {zip} {city}, {letter_salutation}, {contact.EMAIL}; " +
					"Vorgang: {process_id}, {subject}; Vertrag: {contract_id}, {designation}; immer: {heute}. Eine Zeile, deren Platzhalter alle leer sind, entfällt."},
			{Key: "ref", Label: "Als Verweis einfügen", Help: "Im Text steht {{SCHLÜSSEL}}; beim Senden gefüllt aus dem Empfänger (Geschäftspartner der Mail). „Auswahl aus“ bleibt leer",
				Short: "Verweis", Type: tBool, Listable: true},
			{Key: "sort_order", Label: "Reihenfolge", Type: tNum},
			{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true},
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "examples", Label: "Beispiele anlegen", Icon: "icon-plus"}, Handle: m.snippetExamplesAction},
		},
		// Text eines Bausteins für den Editor (Webserver, ohne Schaltfläche)
		Routes: map[string]module.HandlerFunc{metamodel.SnippetAction: m.snippetAction},
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			rec["code"] = trimUpper(rec["code"])
			if old == nil && !codeRe.MatchString(crud.Str(rec["code"])) {
				return crud.Invalid("Schlüssel %q: Großbuchstaben, Ziffern und _ (höchstens 24 Zeichen)", crud.Str(rec["code"]))
			}
			obj := strings.TrimSpace(crud.Str(rec["object"]))
			if obj != "" && !objectNameRe.MatchString(obj) {
				return crud.Invalid("Auswahl aus %q: Name eines Objects, z. B. BusinessPartner", obj)
			}
			rec["object"] = nilIfEmpty(obj)
			if toBool(rec["ref"]) && obj != "" {
				return crud.Invalid("Ein Verweis wird aus dem Empfänger der Mail gefüllt – „Auswahl aus“ leer lassen")
			}
			rec["changed_at"], rec["changed_by"] = m.stamp(), nilIfEmpty(userOf(ctx))
			return nil
		},
	}
}

var objectNameRe = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`)

func (m *Module) snippetExamplesAction(ctx context.Context, _ sdk.Request) (sdk.Response, error) {
	if ok, err := sdk.CheckAccess(ctx, snippetObject, "create", ""); err != nil || !ok {
		return sdk.Response{}, fmt.Errorf("%w: keine Berechtigung für %s.create", sdk.ErrPermissionDenied, snippetObject)
	}
	n := 0
	for i, e := range snippetExamples {
		if r, err := m.one(ctx, "SELECT code FROM mail__snippet WHERE code = ?", e.code); err != nil {
			return sdk.Response{}, err
		} else if r != nil {
			continue
		}
		if err := m.insertRow(ctx, "mail__snippet", map[string]any{"code": e.code, "label": e.label, "object": nilIfEmpty(e.object), "template": e.template,
			"ref":        e.code == "ANREDE",
			"sort_order": (i + 1) * 10, "is_active": true, "changed_at": m.stamp(), "changed_by": nilIfEmpty(userOf(ctx))}); err != nil {
			return sdk.Response{}, err
		}
		n++
	}
	return sdk.Response{Payload: map[string]any{"message": fmt.Sprintf("%d Textbausteine angelegt", n)}}, nil
}

// snippetAction (metamodel.SnippetAction): {"code", "key", "values"} → {"text"}.
func (m *Module) snippetAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		Code   string            `json:"code"`
		Key    string            `json:"key"`
		Values map[string]string `json:"values"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	r, err := m.one(ctx, "SELECT COALESCE(object, ''), template, ref FROM mail__snippet WHERE code = ? AND is_active = ?", strings.ToUpper(strings.TrimSpace(in.Code)), true)
	if err != nil {
		return sdk.Response{}, err
	}
	if r == nil {
		return sdk.Response{}, crud.Invalid("Textbaustein %s gibt es nicht", in.Code)
	}
	obj, tmpl := crud.Str(r[0]), crud.Str(r[1])
	if toBool(r[2]) { // Verweis: gefüllt beim Senden
		return sdk.Response{Payload: map[string]any{"text": "{{" + strings.ToUpper(strings.TrimSpace(in.Code)) + "}}"}}, nil
	}
	data := map[string]any{}
	if obj != "" {
		if strings.TrimSpace(in.Key) == "" {
			return sdk.Response{}, crud.Invalid("Textbaustein %s: zuerst einen Datensatz wählen", in.Code)
		}
		if data, err = m.snippetData(ctx, obj, in.Key); err != nil {
			return sdk.Response{}, err
		}
	}
	data["heute"] = m.now().In(time.Local).Format("02.01.2006")
	return sdk.Response{Payload: map[string]any{"text": fillTemplate(tmpl, data)}}, nil
}

// snippetData: Felder des gewählten Datensatzes; beim Geschäftspartner wie in Schreiben
// (reportapi.Partner: Name, Anrede, Anschrift, Kommunikation).
func (m *Module) snippetData(ctx context.Context, object, key string) (map[string]any, error) {
	if object == "BusinessPartner" {
		if p := reportapi.Partner(ctx, m.services, key); p != nil {
			return p, nil
		}
		return nil, crud.Invalid("Geschäftspartner %s nicht gefunden", key)
	}
	resp, err := m.services.Call(ctx, object, "get", map[string]any{"id": key})
	if err != nil {
		return nil, err
	}
	rec, _ := resp.Payload.(map[string]any)
	if rec == nil {
		var out map[string]any
		if err := sdk.Decode(resp.Payload, &out); err != nil {
			return nil, err
		}
		rec = out
	}
	// lesbare Texte der Verweise als <feld>_label
	if labels, ok := rec["_labels"].(map[string]any); ok {
		for k, v := range labels {
			rec[k+"_label"] = v
		}
	}
	return rec, nil
}

// fillTemplate: Platzhalter {feld} bzw. {feld.unterfeld}; Zeilen, deren Platzhalter alle
// leer sind, entfallen.
func fillTemplate(tmpl string, data map[string]any) string {
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(tmpl, "\r\n", "\n"), "\n") {
		found, filled := 0, 0
		res := placeholderRe.ReplaceAllStringFunc(line, func(t string) string {
			found++
			v := lookupPath(data, placeholderRe.FindStringSubmatch(t)[1])
			if strings.TrimSpace(v) != "" {
				filled++
			}
			return v
		})
		if found > 0 && filled == 0 {
			continue
		}
		out = append(out, strings.TrimRight(res, " "))
	}
	return strings.Join(out, "\n")
}

func lookupPath(data map[string]any, path string) string {
	var cur any = data
	for _, p := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = m[p]
	}
	switch v := cur.(type) {
	case nil:
		return ""
	case map[string]any, []any:
		return ""
	case string:
		if d, err := crud.ParseDate(v); err == nil && len(v) == 10 && strings.Count(v, "-") == 2 {
			return d[8:10] + "." + d[5:7] + "." + d[0:4]
		}
		return v
	}
	return crud.Str(cur)
}

// Verweise im Text (seit 0.4.3): {{SCHLÜSSEL}} eines Textbausteins mit „Als Verweis“ –
// beim Senden (und in der Vorschau) mit den Feldern des Empfängers gefüllt.
var refRe = regexp.MustCompile(`\{\{([A-Z][A-Z0-9_]*)\}\}`)

func (m *Module) resolveRefs(ctx context.Context, text, partner string) (string, error) {
	codes := refRe.FindAllStringSubmatch(text, -1)
	if len(codes) == 0 {
		return text, nil
	}
	var data map[string]any
	var errs []string
	out := refRe.ReplaceAllStringFunc(text, func(t string) string {
		code := refRe.FindStringSubmatch(t)[1]
		r, err := m.one(ctx, "SELECT template FROM mail__snippet WHERE code = ? AND is_active = ? AND ref = ?", code, true, true)
		if err != nil || r == nil {
			errs = append(errs, "Verweis "+t+": kein Textbaustein mit „Als Verweis“")
			return t
		}
		if partner == "" {
			errs = append(errs, "Verweis "+t+": Empfänger (Geschäftspartner) wählen")
			return t
		}
		if data == nil {
			d, err := m.snippetData(ctx, "BusinessPartner", partner)
			if err != nil {
				errs = append(errs, "Verweis "+t+": "+err.Error())
				return t
			}
			data = d
			data["heute"] = m.now().In(time.Local).Format("02.01.2006")
		}
		return fillTemplate(crud.Str(r[0]), data)
	})
	if len(errs) > 0 {
		return out, crud.Invalid("%s", strings.Join(errs, "; "))
	}
	return out, nil
}
