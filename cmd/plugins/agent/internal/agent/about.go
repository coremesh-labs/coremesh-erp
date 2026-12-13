package agent

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// „Agent fragen …“ an einem Datensatz (seit 0.5.0): Die Weboberfläche bietet die Aktion an
// den Datensätzen aller anderen Module an (Router.RecordAction) und öffnet „Neues Gespräch …“
// mit id = „<Object>/<id>“. Das Gespräch merkt sich den Datensatz; jede Runde beginnt mit
// seinem heutigen Stand – die Suche danach entfällt.

// about: der Datensatz, dem ein Gespräch gilt.
type about struct {
	Object, ID, Label string // Label: „Vorgänge AF-2026-0004 · Umstellung …“
}

func (a about) empty() bool { return a.Object == "" || a.ID == "" }

func (a about) ref() []msgRef {
	if a.empty() {
		return nil
	}
	return []msgRef{{Object: a.Object, ID: a.ID, Label: firstOf(clip(a.Label, 80), a.ID)}}
}

// loadAbout: Datensatz aus der id der Aktion – vorhanden, für die Person lesbar und für den
// Agenten nicht gesperrt (Freigaben).
func (m *Module) loadAbout(ctx context.Context, id string) (about, error) {
	obj, key, ok := strings.Cut(strings.TrimSpace(id), "/")
	if !ok || key == "" || !objectRe.MatchString(obj) {
		return about{}, fmt.Errorf("%w: Datensatz %q", sdk.ErrInvalidArgument, id)
	}
	resp, err := m.services.Call(ctx, catalog, "GetDefinition", map[string]any{"object": obj})
	if err != nil {
		return about{}, err
	}
	var def struct {
		Definition metamodel.ObjectDefinition `json:"definition"`
		Module     string                     `json:"ui_module"`
	}
	if err := sdk.Decode(resp.Payload, &def); err != nil {
		return about{}, err
	}
	blocked, err := m.blockedRules(ctx)
	if err != nil {
		return about{}, err
	}
	if (&world{blocked: blocked}).isBlocked(def.Module, obj) {
		return about{}, fmt.Errorf("%w: %s sind für den Agenten gesperrt (Agent → Freigaben)", sdk.ErrInvalidArgument, def.Definition.Title)
	}
	rec, err := m.readRecord(ctx, obj, key)
	if err != nil {
		return about{}, err
	}
	return about{Object: obj, ID: key, Label: strings.TrimSpace(def.Definition.Title + " " + recordLabel(rec, def.Definition.TitleField, key))}, nil
}

func (m *Module) blockedRules(ctx context.Context) ([]ruleRow, error) {
	res, err := m.db.Query(ctx, `SELECT module, object FROM agent__rule WHERE is_active = ? AND effect = ?`, true, effectBlocked)
	if err != nil {
		return nil, err
	}
	var out []ruleRow
	for _, r := range res.Rows {
		out = append(out, ruleRow{Module: crud.Str(r[0]), Object: crud.Str(r[1])})
	}
	return out, nil
}

// readRecord: Datensatz lesen (Aktion get, im Namen der Person).
func (m *Module) readRecord(ctx context.Context, object, id string) (map[string]any, error) {
	resp, err := m.services.Call(ctx, object, "get", map[string]any{"id": id})
	if err != nil {
		return nil, err
	}
	var rec map[string]any
	if err := sdk.Decode(resp.Payload, &rec); err != nil {
		return nil, err
	}
	if x, ok := rec["record"].(map[string]any); ok {
		rec = x
	}
	return rec, nil
}

// aboutText: der Datensatz des Gesprächs für den Planer bzw. das lokale Modell – mit seinen
// heutigen Werten, wenn sie hinausgehen dürfen (full), sonst nur Nummer und Bezeichnung.
// Vertrauliche Felder sind entfernt; was inzwischen gesperrt ist, entfällt.
func (m *Module) aboutText(ctx context.Context, r *run, w *world, full bool) string {
	a := r.About
	if a.empty() || w.isBlocked(w.moduleOf[a.Object], a.Object) {
		return ""
	}
	w.see(a.Object, a.ID, a.Label)
	text := fmt.Sprintf("%s/%s – %s", a.Object, a.ID, a.Label)
	if !full {
		return text
	}
	rec, err := m.readRecord(ctx, a.Object, a.ID)
	if err != nil {
		return text + " (nicht lesbar: " + err.Error() + ")"
	}
	return text + "\nHeutige Werte: " + clip(compact(w, rec, nil, 60, 400), 4000)
}

// chatForm: Maske von „Neues Gespräch …“ bzw. „Agent fragen …“ – zeigt, worum es geht.
func (m *Module) chatForm(ctx context.Context, req metamodel.FormStateRequest) (metamodel.FormState, error) {
	if req.Mode != "action" || req.Action != startAction || strings.TrimSpace(req.ID) == "" {
		return metamodel.FormState{}, nil
	}
	a, err := m.loadAbout(ctx, req.ID)
	if err != nil {
		return metamodel.FormState{Message: "Dazu kann der Agent nicht gefragt werden: " + err.Error()}, nil
	}
	return metamodel.FormState{Message: "Ihre Frage gilt: " + a.Label + ". Der Agent kennt diesen Datensatz schon, Sie müssen ihn nicht nennen."}, nil
}

// decorateChat: „Anhalten“ nur, solange der Agent arbeitet; „Antworten …“ nur, wenn nicht.
func decorateChat(_ context.Context, rec crud.Record) error {
	if crud.Str(rec["status"]) == chatBusy {
		rec["_hidden_actions"] = []any{"say", removeAction}
	} else {
		rec["_hidden_actions"] = []any{"stop"}
	}
	if !crud.AsBool(rec["guided"]) {
		rec["_hidden_sections"] = []any{"dokument"}
	}
	return nil
}

// hashRe: Schlüssel ohne Aussage (z. B. Dokumente im DMS) – als Bezeichnung dient der Titel.
var (
	letterRe = regexp.MustCompile(`[A-Za-z]`)
	hashRe   = regexp.MustCompile(`^[0-9a-f]{8}-?[0-9a-f-]{8,}$`)
)
