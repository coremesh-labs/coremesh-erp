package ftss

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

// Fragen in natürlicher Sprache (seit 0.2.4)
//
// „Mails, in denen Frau Schubert auf das Miteinander eingeht“ findet im Volltext nichts,
// weil nicht jedes Wort im Text steht („Mails“, „eingeht“). Ab rewrite_min_terms
// Begriffen fragt die Suche deshalb das Sprachmodell (Llm.chat, Antwort als JSON) nach
// den eigentlichen Suchbegriffen und gleichbedeutenden Fachbegriffen und sucht damit
// zusätzlich. Die Antwort wird je Anfrage gemerkt (auch für die Auszüge). Genaue
// Suchen (+, -, "…") bleiben, wie sie sind; ohne Chat-Modell bleibt es beim Volltext.

const defaultRewritePrompt = `Du formulierst Suchanfragen für die Volltextsuche einer Immobilienverwaltung ` +
	`(Dokumente, Mails, Vorgänge, Verträge, Beschlüsse). Gib aus der Frage die Suchbegriffe zurück, ` +
	`die im gesuchten Text stehen würden: Namen, Orte, Fachbegriffe, Zahlen – in der Grundform. ` +
	`Lass Füllwörter weg und Wörter, die nur die Art der Suche beschreiben (Mail, Dokument, Schreiben, ` +
	`finden, suchen, eingehen, erwähnen). Nenne außerdem bis zu vier gleichbedeutende Fach- oder ` +
	`Alltagsbegriffe für die wichtigsten Begriffe (z. B. Hausgeldabrechnung: Jahresabrechnung, Einzelabrechnung).`

var rewriteSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"begriffe": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "maxItems": 6},
		"synonyme": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "maxItems": 4},
	},
	"required": []string{"begriffe", "synonyme"},
}

type rewritten struct {
	Terms    []string
	Synonyms []string
}

type rwState struct {
	mu    sync.Mutex
	cache map[string]*rewritten // nil-Wert: kein Ergebnis (nicht wieder fragen)
	order []string
	off   time.Time // Sprachmodell fehlt/nicht bereit: bis dahin nicht fragen
}

func (m *Module) rewriteOn() bool { return m.cfg.Rewrite == nil || *m.cfg.Rewrite }

// rewriteOf: gemerkte Suchbegriffe einer Anfrage (nil = keine).
func (m *Module) rewriteOf(q string) *rewritten {
	m.rw.mu.Lock()
	defer m.rw.mu.Unlock()
	return m.rw.cache[q]
}

// rewrite: Suchbegriffe vom Sprachmodell für eine Frage in natürlicher Sprache.
func (m *Module) rewrite(ctx context.Context, q string) *rewritten {
	if !m.rewriteOn() || exactQuery(q) || len(terms(q)) < m.cfg.RewriteMinTerms {
		return nil
	}
	m.rw.mu.Lock()
	if r, ok := m.rw.cache[q]; ok {
		m.rw.mu.Unlock()
		return r
	}
	if time.Now().Before(m.rw.off) {
		m.rw.mu.Unlock()
		return nil
	}
	m.rw.mu.Unlock()

	cctx, cancel := context.WithTimeout(systemCtx(), time.Duration(m.cfg.RewriteSeconds)*time.Second)
	defer cancel()
	resp, err := m.services.Call(cctx, llmObject, "chat", map[string]any{
		"model": m.cfg.RewriteModel, "system": m.cfg.RewritePrompt, "prompt": "Frage: " + q,
		"json_schema": rewriteSchema, "max_tokens": 200, "temperature": 0,
	})
	var r *rewritten
	if err == nil {
		var out struct {
			Result struct {
				Begriffe []string `json:"begriffe"`
				Synonyme []string `json:"synonyme"`
			} `json:"result"`
		}
		if err = sdk.Decode(resp.Payload, &out); err == nil {
			r = &rewritten{Terms: cleanTerms(out.Result.Begriffe), Synonyms: cleanTerms(out.Result.Synonyme)}
			if len(r.Terms) == 0 {
				r = nil
			}
		}
	}
	m.rw.mu.Lock()
	defer m.rw.mu.Unlock()
	if err != nil {
		if errors.Is(err, sdk.ErrUnimplemented) || errors.Is(err, sdk.ErrUnavailable) || errors.Is(err, sdk.ErrNotFound) ||
			errors.Is(err, sdk.ErrInvalidArgument) {
			m.rw.off = time.Now().Add(5 * time.Minute) // z. B. kein Chat-Modell aktiv
		}
		m.log.Debug("Suche: Suchbegriffe vom Sprachmodell", "err", err.Error())
		return nil
	}
	if m.rw.cache == nil {
		m.rw.cache = map[string]*rewritten{}
	}
	if _, ok := m.rw.cache[q]; !ok {
		m.rw.order = append(m.rw.order, q)
	}
	m.rw.cache[q] = r
	for len(m.rw.order) > 200 {
		delete(m.rw.cache, m.rw.order[0])
		m.rw.order = m.rw.order[1:]
	}
	return r
}

// cleanTerms: Begriffe ohne Operatoren und Anführungszeichen, ohne Doppelte.
func cleanTerms(xs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range xs {
		x = strings.TrimSpace(strings.Map(func(r rune) rune {
			if strings.ContainsRune(`"„“”+-*()`, r) {
				return ' '
			}
			return r
		}, x))
		k := fold(x)
		if x == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, x)
	}
	return out
}
