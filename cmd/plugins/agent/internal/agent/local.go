package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Stufe NUR_LOKAL: ein fester Ablauf übernimmt die Rolle des Planers – suchen, die besten
// Treffer lokal lesen, lokal antworten. Nichts verlässt das Haus.

const localRead = 3 // so viele Treffer werden gelesen

var localSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"antwort": map[string]any{"type": "string"},
		"offen":   map[string]any{"type": "string"},
	},
	"required": []string{"antwort", "offen"},
}

func (m *Module) localFlow(ctx context.Context, r *run) (*result, error) {
	w, err := m.loadWorld(ctx, r.P)
	if err != nil {
		return nil, err
	}
	r.know(w)
	r.stage = 1
	t0 := time.Now()
	self := m.aboutText(ctx, r, w, true) // bleibt im Haus
	list, hits, err := m.toolSearch(ctx, w, strings.TrimSpace(r.Question+" "+r.About.Label), 6)
	m.logStep(ctx, r, step{Actor: actorSystem, Kind: "SUCHEN", Domain: "ftss", Title: clip(r.Question, 200), Output: firstOf(list, errText(err)), Dur: time.Since(t0)})
	if err != nil {
		return nil, err
	}
	if len(hits) == 0 && self == "" {
		return &result{Kind: kindAnswer, Text: "Dazu habe ich in den Unterlagen nichts gefunden."}, nil
	}
	var task strings.Builder
	fmt.Fprintf(&task, "Frage: %s\n\nUnterlagen:\n", r.Question)
	if self != "" {
		r.addSource(source{Object: r.About.Object, ID: r.About.ID, Title: r.About.Label, Note: "Datensatz des Gesprächs", Checked: true})
		fmt.Fprintf(&task, "\n[%d] Die Frage gilt diesem Datensatz: %s\n", len(r.sources), self)
	}
	read := 0
	for _, h := range hits {
		obj, id := h.Object, h.ID
		if obj == "" || id == "" {
			obj, id = ftssObject, h.Ftss
		}
		if read < localRead && h.Ftss != "" {
			t1 := time.Now()
			text, err := m.toolShow(ctx, w, nil, ftssObject, h.Ftss, r.P.Excerpt)
			m.logStep(ctx, r, step{Actor: actorSystem, Kind: "LESEN", Domain: "ftss", Title: clip(h.Title, 200), Output: firstOf(text, errText(err)), Dur: time.Since(t1)})
			if err != nil {
				continue
			}
			read++
			r.addSource(source{Object: obj, ID: id, Title: h.Title, Note: "gelesen", Checked: true})
			fmt.Fprintf(&task, "\n[%d] %s (%s)\n%s\n", len(r.sources), h.Title, h.Date, text)
			continue
		}
		r.addSource(source{Object: obj, ID: id, Title: h.Title, Note: "weiterer Treffer (nicht gelesen)", Checked: true})
	}
	task.WriteString("\nBeantworte die Frage nur aus diesen Unterlagen, kurz (Markdown). Belege jede Aussage mit der Nummer der Unterlage in eckigen Klammern, z. B. [1]. offen: was die Unterlagen nicht beantworten, sonst \"\". Erfinde nichts.")
	t2 := time.Now()
	js, raw, tokens, err := m.localJSON(ctx, r, "Du beantwortest in CoreMesh Fragen aus Unterlagen einer Hausverwaltung. Antworte mit JSON.",
		[]map[string]any{{"role": "user", "content": task.String()}}, localSchema, 1200)
	m.logStep(ctx, r, step{Actor: actorExecutor, Kind: closeResult, Title: "Antwort aus den gelesenen Unterlagen", Input: task.String(),
		Output: firstOf(raw, errText(err)), In: tokens, Dur: time.Since(t2)})
	if err != nil {
		return &result{Kind: kindSources, Text: "Antwort nicht erstellt (" + err.Error() + ") – die Fundstellen unten passen zur Frage."}, nil
	}
	var c struct {
		Answer  string `json:"antwort"`
		Missing string `json:"offen"`
	}
	_ = json.Unmarshal(js, &c)
	return &result{Kind: kindAnswer, Text: c.Answer, Missing: c.Missing}, nil
}
