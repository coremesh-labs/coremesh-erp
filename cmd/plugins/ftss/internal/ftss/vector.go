package ftss

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

// Suche nach Bedeutung (Vektoren, seit 0.2.0)
//
// Jeder Eintrag wird in Abschnitte zerlegt (Titel + etwa chunk_words Wörter, mit
// Überlappung). Ein Hintergrundlauf lässt die Abschnitte vom Modul Sprachmodell
// (Llm.embed) in Vektoren umrechnen und legt sie in der Indexdatei ab (8 Bit je Zahl
// mit Maßstab – ein Viertel von float32, kaum Verlust). Für die Suche liegen alle
// Vektoren des aktuellen Modells im Speicher; eine Suche vergleicht den Vektor der
// Anfrage mit allen (Skalarprodukt, die Vektoren sind normiert).
//
// Ohne Modul Sprachmodell (oder solange es nicht bereit ist) bleibt es beim Volltext.
// Suchen mit +, - oder "Wortfolge" sind genaue Suchen: dort keine Vektoren.

const llmObject = "Llm"

func clipRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// quantize: normierter Vektor → Maßstab (float32) + int8 je Zahl.
func quantize(v []float32) []byte {
	var mx float32
	for _, x := range v {
		mx = max(mx, float32(math.Abs(float64(x))))
	}
	scale := mx / 127
	b := make([]byte, 4+len(v))
	binary.LittleEndian.PutUint32(b, math.Float32bits(scale))
	for i, x := range v {
		q := 0.0
		if scale > 0 {
			q = math.Round(float64(x / scale))
		}
		b[4+i] = byte(int8(max(-127, min(127, q))))
	}
	return b
}

// vecCache: alle Vektoren eines Modells im Speicher.
type vecCache struct {
	model  string
	dim    int
	chunk  []int64
	entry  []int64
	scale  []float32
	data   []int8 // len(chunk) * dim
	loaded time.Time
	gen    int64
}

// vecState: Zustand des Hintergrundlaufs.
type vecState struct {
	mu     sync.Mutex
	model  string // Modell der zuletzt gerechneten Vektoren
	note   string // Hinweis (z. B. Sprachmodell nicht bereit)
	gen    int64  // erhöht bei jeder Änderung der Vektoren
	cache  *vecCache
	recent map[string]map[int64]vecHit // Anfrage → Eintrag → bester Abschnitt (Auszug)
	order  []string
	// Volltexttreffer der letzten Anfragen (Art der Suche + Anfrage → Einträge), Spalte Fund
	words     map[string]map[int64]bool
	wordOrder []string
}

type vecHit struct {
	sim  float32
	text string
}

func (m *Module) vectorsOn() bool { return m.cfg.Vectors == nil || *m.cfg.Vectors }

// embed ruft das Modul Sprachmodell (als System, unabhängig von den Rechten des Benutzers –
// die Treffer prüft die Suche wie immer selbst).
func (m *Module) embed(ctx context.Context, texts []string, query bool) (string, [][]float32, error) {
	resp, err := m.services.Call(ctx, llmObject, "embed", map[string]any{"model": m.cfg.EmbedModel, "texts": texts, "query": query})
	if err != nil {
		return "", nil, err
	}
	var out struct {
		Model   string      `json:"model"`
		Vectors [][]float32 `json:"vectors"`
	}
	if err := sdk.Decode(resp.Payload, &out); err != nil {
		return "", nil, err
	}
	if len(out.Vectors) != len(texts) {
		return "", nil, fmt.Errorf("Llm.embed: %d Vektoren für %d Texte", len(out.Vectors), len(texts))
	}
	return out.Model, out.Vectors, nil
}

// makeChunks legt die Abschnitte für Einträge ohne Abschnitte an (neueste zuerst).
func (m *Module) makeChunks(ctx context.Context, ix *index, limit int) (int, error) {
	return m.chunkEntries(ctx, ix, `SELECT id, title, text FROM entry e
		WHERE NOT EXISTS (SELECT 1 FROM chunk c WHERE c.entry_id = e.id)
		ORDER BY doc_date DESC, id DESC LIMIT ?`, limit)
}

// rechunk zerlegt Einträge neu, deren Abschnitte aus einer anderen Zerlegung stammen
// (neues Verfahren oder geänderte Einstellungen) – nur wenige auf einmal, damit ihre
// alten Vektoren in Gebrauch bleiben, bis die neuen gerechnet werden.
func (m *Module) rechunk(ctx context.Context, ix *index, limit int) (int, error) {
	return m.chunkEntries(ctx, ix, `SELECT e.id, e.title, e.text FROM entry e
		WHERE e.id IN (SELECT entry_id FROM chunk WHERE ver <> ?)
		ORDER BY e.doc_date DESC, e.id DESC LIMIT ?`, m.chunk.key(), limit)
}

func (m *Module) chunkEntries(ctx context.Context, ix *index, query string, args ...any) (int, error) {
	rows, err := ix.db.QueryContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	type ent struct {
		id          int64
		title, text string
	}
	var es []ent
	for rows.Next() {
		var e ent
		if err := rows.Scan(&e.id, &e.title, &e.text); err != nil {
			rows.Close()
			return 0, err
		}
		es = append(es, e)
	}
	rows.Close()
	if len(es) == 0 {
		return 0, nil
	}
	key := m.chunk.key()
	ix.mu.Lock()
	defer ix.mu.Unlock()
	tx, err := ix.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	for _, e := range es {
		doc, cs := m.chunk.split(e.title, e.text)
		if len(cs) == 0 {
			cs = []string{"-"} // leerer Eintrag: Platzhalter, damit er nicht wieder auftaucht
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM chunk WHERE entry_id = ?`, e.id); err != nil {
			return 0, err
		}
		if doc != "" {
			if _, err := tx.ExecContext(ctx, `INSERT INTO chunk (entry_id, seq, text, ver) VALUES (?, -1, ?, ?)`, e.id, doc, key); err != nil {
				return 0, err
			}
		}
		for i, c := range cs {
			if _, err := tx.ExecContext(ctx, `INSERT INTO chunk (entry_id, seq, text, ver) VALUES (?, ?, ?, ?)`, e.id, i, c, key); err != nil {
				return 0, err
			}
		}
	}
	return len(es), tx.Commit()
}

// embedStep: einen Stapel Abschnitte ohne (aktuellen) Vektor rechnen lassen.
// Liefert die Zahl der gerechneten Abschnitte.
func (m *Module) embedStep(ctx context.Context) (int, error) {
	ix := m.index()
	if ix == nil {
		return 0, nil
	}
	if _, err := m.makeChunks(ctx, ix, 200); err != nil {
		return 0, err
	}
	cur := m.currentModel(ctx, ix)
	ids, texts, err := m.pending(ctx, ix, cur)
	if err == nil && len(ids) == 0 {
		// nichts offen: Einträge einer älteren Zerlegung erneuern (wenige auf einmal)
		var n int
		if n, err = m.rechunk(ctx, ix, 4); err == nil && n > 0 {
			ids, texts, err = m.pending(ctx, ix, cur)
		}
	}
	if err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	model, vecs, err := m.embed(ctx, texts, false)
	if errors.Is(err, sdk.ErrInvalidArgument) {
		// Ein Abschnitt passt nicht (z. B. zu lang): einzeln rechnen, was das Modell
		// ablehnt, auslassen (Platzhalter „-“) – sonst hinge der Lauf an dieser Stelle.
		vecs = make([][]float32, len(ids))
		for i := range ids {
			t := texts[i]
			mo, v, e := m.embed(ctx, []string{t}, false)
			for errors.Is(e, sdk.ErrInvalidArgument) && utf8.RuneCountInString(t) > 400 {
				// zu lang für das Modell (viele Zahlen = viele Tokens): kürzen und erneut
				t = clipRunes(t, utf8.RuneCountInString(t)*3/5)
				if mo, v, e = m.embed(ctx, []string{t}, false); e == nil {
					ix.mu.Lock()
					_, _ = ix.db.ExecContext(ctx, `UPDATE chunk SET text = ? WHERE id = ?`, t, ids[i])
					ix.mu.Unlock()
				}
			}
			switch {
			case e == nil:
				model, vecs[i] = mo, v[0]
			case errors.Is(e, sdk.ErrInvalidArgument):
				m.log.Warn("Suche: Abschnitt vom Sprachmodell abgelehnt, ausgelassen", "chunk", ids[i], "err", e.Error())
				ix.mu.Lock()
				_, _ = ix.db.ExecContext(ctx, `UPDATE chunk SET text = '-', v = NULL WHERE id = ?`, ids[i])
				ix.mu.Unlock()
			default:
				return 0, e
			}
		}
		err = nil
	}
	if err != nil {
		return 0, err
	}
	ix.mu.Lock()
	for i, id := range ids {
		if vecs[i] == nil {
			continue
		}
		if _, err := ix.db.ExecContext(ctx, `UPDATE chunk SET model = ?, v = ? WHERE id = ?`, model, quantize(vecs[i]), id); err != nil {
			ix.mu.Unlock()
			return 0, err
		}
	}
	ix.mu.Unlock()
	m.vec.mu.Lock()
	if m.vec.model != model && m.vec.model != "" {
		m.log.Info("Suche: Modell der Vektoren gewechselt, alle Abschnitte werden neu gerechnet", "alt", m.vec.model, "neu", model)
	}
	m.vec.model, m.vec.note = model, ""
	m.vec.gen++
	m.vec.mu.Unlock()
	return len(ids), nil
}

// pending: ein Stapel Abschnitte ohne (aktuellen) Vektor, neueste Einträge zuerst.
func (m *Module) pending(ctx context.Context, ix *index, model string) ([]int64, []string, error) {
	rows, err := ix.db.QueryContext(ctx, `SELECT c.id, c.text FROM chunk c JOIN entry e ON e.id = c.entry_id
		WHERE c.text <> '-' AND (c.v IS NULL OR c.model <> ?) ORDER BY e.doc_date DESC, c.entry_id DESC, c.seq LIMIT ?`, model, m.cfg.EmbedBatch)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var ids []int64
	var texts []string
	for rows.Next() {
		var id int64
		var t string
		if err := rows.Scan(&id, &t); err != nil {
			return nil, nil, err
		}
		ids, texts = append(ids, id), append(texts, t)
	}
	return ids, texts, rows.Err()
}

// embedAll: Hintergrund (bzw. Test): rechnen, bis nichts mehr offen ist.
func (m *Module) embedAll(ctx context.Context, stop <-chan struct{}) error {
	for {
		n, err := m.embedStep(ctx)
		if err != nil || n == 0 {
			return err
		}
		select {
		case <-stop:
			return nil
		default:
		}
	}
}

// startVectors: Hintergrundlauf – alle 15 s nachsehen, ob etwas zu rechnen ist; ohne
// Sprachmodell länger warten.
func (m *Module) startVectors() {
	if !m.vectorsOn() {
		return
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		wait := 15 * time.Second
		for {
			select {
			case <-m.stop:
				return
			case <-time.After(wait):
			}
			ctx := systemCtx()
			start := time.Now()
			err := m.embedAll(ctx, m.stop)
			wait = 15 * time.Second
			switch {
			case errors.Is(err, sdk.ErrUnimplemented):
				m.setNote("Modul Sprachmodell nicht installiert – nur Volltext")
				wait = 10 * time.Minute
			case errors.Is(err, sdk.ErrUnavailable):
				m.setNote("Sprachmodell noch nicht bereit")
				wait = time.Minute
			case err != nil:
				m.setNote("Fehler: " + err.Error())
				m.log.Warn("Suche: Vektoren", "err", err.Error())
				wait = time.Minute
			default:
				if d := time.Since(start); d > time.Minute {
					m.log.Info("Suche: Vektoren gerechnet", "dauer", d.Round(time.Second).String())
				}
			}
		}
	}()
}

func (m *Module) setNote(s string) {
	m.vec.mu.Lock()
	m.vec.note = s
	m.vec.mu.Unlock()
}

// vecProgress: gerechnete und alle Abschnitte einer Quelle (aktuelles Modell, aktuelle
// Zerlegung – Abschnitte einer älteren Zerlegung zählen als offen).
func (ix *index) vecProgress(ctx context.Context, source, model, key string) (done, total int64) {
	_ = ix.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(c.model = ? AND c.v IS NOT NULL AND c.ver = ?), 0)
		FROM chunk c JOIN entry e ON e.id = c.entry_id WHERE e.source_code = ? AND c.text <> '-'`, model, key, source).Scan(&total, &done)
	return done, total
}

// currentModel: Modell der zuletzt gerechneten Vektoren; nach dem Start das häufigste
// in der Datei ("" = noch keine).
func (m *Module) currentModel(ctx context.Context, ix *index) string {
	m.vec.mu.Lock()
	model := m.vec.model
	m.vec.mu.Unlock()
	if model != "" {
		return model
	}
	_ = ix.db.QueryRowContext(ctx, `SELECT model FROM chunk WHERE v IS NOT NULL GROUP BY model ORDER BY COUNT(*) DESC LIMIT 1`).Scan(&model)
	if model != "" {
		m.vec.mu.Lock()
		if m.vec.model == "" {
			m.vec.model = model
		}
		model = m.vec.model
		m.vec.mu.Unlock()
	}
	return model
}

// cache: Vektoren des aktuellen Modells (neu geladen, wenn sich etwas geändert hat,
// höchstens alle 30 s).
func (m *Module) cache(ctx context.Context, ix *index) (*vecCache, error) {
	model := m.currentModel(ctx, ix)
	if model == "" {
		return nil, nil
	}
	m.vec.mu.Lock()
	c, gen := m.vec.cache, m.vec.gen
	m.vec.mu.Unlock()
	if c != nil && c.model == model && (c.gen == gen || time.Since(c.loaded) < 30*time.Second) {
		return c, nil
	}
	rows, err := ix.db.QueryContext(ctx, `SELECT id, entry_id, v FROM chunk WHERE model = ? AND v IS NOT NULL`, model)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	n := &vecCache{model: model, loaded: time.Now(), gen: gen}
	for rows.Next() {
		var id, eid int64
		var b []byte
		if err := rows.Scan(&id, &eid, &b); err != nil {
			return nil, err
		}
		if len(b) < 5 {
			continue
		}
		if n.dim == 0 {
			n.dim = len(b) - 4
		}
		if len(b)-4 != n.dim {
			continue
		}
		n.chunk, n.entry = append(n.chunk, id), append(n.entry, eid)
		n.scale = append(n.scale, math.Float32frombits(binary.LittleEndian.Uint32(b)))
		for _, x := range b[4:] {
			n.data = append(n.data, int8(x))
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	m.vec.mu.Lock()
	m.vec.cache = n
	m.vec.mu.Unlock()
	return n, nil
}

// exactQuery: Suche mit +, - oder Anführungszeichen, oder nur aus Zahlen – dann genau
// (ohne Vektoren).
func exactQuery(q string) bool {
	if strings.ContainsAny(q, `"„“”`) {
		return true
	}
	for _, f := range strings.Fields(q) {
		if strings.HasPrefix(f, "+") || strings.HasPrefix(f, "-") {
			return true
		}
	}
	inc, _ := parseQuery(q)
	for _, t := range inc {
		if !lastIsNumber(t) {
			return false
		}
	}
	return true
}

// vecRank: ids der Einträge, deren Abschnitte der Anfrage am nächsten sind (mindestens
// min_similarity), bester zuerst. Fehler des Sprachmodells: leer (Volltext genügt).
func (m *Module) vecRank(ctx context.Context, ix *index, q string) []int64 {
	return m.vecRankOpt(ctx, ix, q, false)
}

// vecRankOpt: wie vecRank; always: auch bei genauen Anfragen (+, -, "…", Zahlen) –
// wenn ausdrücklich nach Bedeutung gesucht wird.
func (m *Module) vecRankOpt(ctx context.Context, ix *index, q string, always bool) []int64 {
	if !m.vectorsOn() || (exactQuery(q) && !always) || len([]rune(strings.TrimSpace(q))) < 3 {
		return nil
	}
	c, err := m.cache(ctx, ix)
	if err != nil || c == nil || len(c.chunk) == 0 {
		return nil
	}
	ectx, cancel := context.WithTimeout(systemCtx(), 10*time.Second)
	defer cancel()
	model, vs, err := m.embed(ectx, []string{strings.TrimSpace(q)}, true)
	if err != nil || model != c.model || len(vs[0]) != c.dim {
		if err != nil && !errors.Is(err, sdk.ErrUnimplemented) {
			m.log.Debug("Suche: Vektor der Anfrage", "err", err.Error())
		}
		return nil
	}
	qv := vs[0]
	best := map[int64]vecHit{}
	bestChunk := map[int64]int64{}
	for i := range c.chunk {
		row := c.data[i*c.dim : (i+1)*c.dim]
		var dot float32
		for j, x := range row {
			dot += qv[j] * float32(x)
		}
		sim := dot * c.scale[i]
		if sim < float32(m.cfg.MinSimilarity) {
			continue
		}
		if h, ok := best[c.entry[i]]; !ok || sim > h.sim {
			best[c.entry[i]] = vecHit{sim: sim}
			bestChunk[c.entry[i]] = c.chunk[i]
		}
	}
	ids := make([]int64, 0, len(best))
	for id := range best {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(a, b int) bool { return best[ids[a]].sim > best[ids[b]].sim })
	if len(ids) > m.cfg.VectorHits {
		ids = ids[:m.cfg.VectorHits]
	}
	// Text des besten Abschnitts je Treffer (für den Auszug).
	hits := make(map[int64]vecHit, len(ids))
	for _, id := range ids {
		var t string
		_ = ix.db.QueryRowContext(ctx, `SELECT text FROM chunk WHERE id = ?`, bestChunk[id]).Scan(&t)
		hits[id] = vecHit{sim: best[id].sim, text: t}
	}
	m.remember2(q, hits)
	return ids
}

// remember2: Abschnitte der letzten Anfragen (für den Auszug in Decorate).
func (m *Module) remember2(q string, hits map[int64]vecHit) {
	m.vec.mu.Lock()
	defer m.vec.mu.Unlock()
	if m.vec.recent == nil {
		m.vec.recent = map[string]map[int64]vecHit{}
	}
	if _, ok := m.vec.recent[q]; !ok {
		m.vec.order = append(m.vec.order, q)
	}
	m.vec.recent[q] = hits
	for len(m.vec.order) > 16 {
		delete(m.vec.recent, m.vec.order[0])
		m.vec.order = m.vec.order[1:]
	}
}

// rememberWords: Treffer im Volltext der letzten Anfragen je Art der Suche (Spalte Fund).
func (m *Module) rememberWords(q, mode string, ids []any) {
	set := make(map[int64]bool, len(ids))
	for _, id := range ids {
		set[toInt64(id)] = true
	}
	k := mode + "\x00" + q
	m.vec.mu.Lock()
	defer m.vec.mu.Unlock()
	if m.vec.words == nil {
		m.vec.words = map[string]map[int64]bool{}
	}
	if _, ok := m.vec.words[k]; !ok {
		m.vec.wordOrder = append(m.vec.wordOrder, k)
	}
	m.vec.words[k] = set
	for len(m.vec.wordOrder) > 16 {
		delete(m.vec.words, m.vec.wordOrder[0])
		m.vec.wordOrder = m.vec.wordOrder[1:]
	}
}

func (m *Module) wordHit(q, mode string, id int64) bool {
	m.vec.mu.Lock()
	defer m.vec.mu.Unlock()
	return m.vec.words[mode+"\x00"+q][id]
}

func (m *Module) vecHitOf(q string, id int64) (vecHit, bool) {
	m.vec.mu.Lock()
	defer m.vec.mu.Unlock()
	h, ok := m.vec.recent[q][id]
	return h, ok
}

// fuse: Rangfolgen zusammenführen (Reciprocal Rank Fusion: je Liste
// gewicht/(60 + Rang)). Treffer, die in mehreren Listen vorn stehen, kommen nach oben.
func fuse(lists [][]any, weights []float64, limit int) []any {
	n := 0
	for _, l := range lists {
		if len(l) > 0 {
			n++
		}
	}
	if n <= 1 {
		for _, l := range lists {
			if len(l) > 0 {
				return l
			}
		}
		return nil
	}
	score := map[int64]float64{}
	var order []int64
	for li, l := range lists {
		for i, x := range l {
			id := toInt64(x)
			if _, ok := score[id]; !ok {
				order = append(order, id)
			}
			score[id] += weights[li] / (60 + float64(i+1))
		}
	}
	sort.SliceStable(order, func(a, b int) bool { return score[order[a]] > score[order[b]] })
	if len(order) > limit {
		order = order[:limit]
	}
	out := make([]any, len(order))
	for i, id := range order {
		out[i] = id
	}
	return out
}

func idsAny(ids []int64) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}
