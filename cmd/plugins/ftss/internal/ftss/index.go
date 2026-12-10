package ftss

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	_ "modernc.org/sqlite"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Der Index ist eine eigene SQLite-Datei des Moduls, nicht die Datenbank des Hosts:
// Er ist abgeleitet (aus den Quellen jederzeit neu aufzubauen), gehört nicht in die
// Sicherung und braucht FTS5 – auch wenn die Hauptdaten in PostgreSQL liegen.
//
//   - entry: ein Eintrag je Datensatz einer Quelle; title/text zur Anzeige,
//     title_n/text_n gefaltet (klein, ä → ae, ß → ss) für die Suche.
//   - words: FTS5 über title_n, text_n (Wörter, Präfixsuche „umlauf*“).
//   - tri:   FTS5 mit Trigrammen (Wortteile, „beschluss“ in „Umlaufbeschluss“).
//   - meta:  Stand je Quelle (letzter Abgleich, Fehler).
//   - chunk: Abschnitte der Einträge mit ihrem Vektor (seit Fassung 2, siehe vector.go und
//     chunk.go; seq -1 = Abschnitt für das ganze Dokument, ver = Zerlegung);
//     ändert sich Titel oder Text eines Eintrags, fallen seine Abschnitte weg und
//     entstehen neu.
//
// Passt indexSchema nicht zur Datei (neue Fassung des Moduls), wird sie gelöscht und
// neu angelegt; der nächste Abgleich füllt sie wieder.

// indexSchema: Fassung des Aufbaus der Datei.
const indexSchema = "2"

var indexDDL = []string{
	`CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT)`,
	`CREATE TABLE entry (
		id INTEGER PRIMARY KEY,
		source_code TEXT NOT NULL,
		entity_key TEXT NOT NULL,
		company_code TEXT NOT NULL DEFAULT '',
		open_object TEXT NOT NULL DEFAULT '',
		title TEXT NOT NULL DEFAULT '',
		text TEXT NOT NULL DEFAULT '',
		doc_date TEXT,
		title_n TEXT NOT NULL DEFAULT '',
		text_n TEXT NOT NULL DEFAULT '',
		row_hash TEXT NOT NULL DEFAULT '',
		hash TEXT NOT NULL DEFAULT '',
		indexed_at TEXT NOT NULL DEFAULT '',
		UNIQUE (source_code, entity_key))`,
	`CREATE TABLE source_state (source_code TEXT PRIMARY KEY, synced_at TEXT, entries INTEGER, error TEXT)`,
	`CREATE TABLE chunk (
		id INTEGER PRIMARY KEY,
		entry_id INTEGER NOT NULL,
		seq INTEGER NOT NULL,
		text TEXT NOT NULL,
		model TEXT NOT NULL DEFAULT '',
		v BLOB,
		ver TEXT NOT NULL DEFAULT '')`,
	`CREATE INDEX chunk_entry ON chunk (entry_id)`,
	`CREATE INDEX chunk_model ON chunk (model)`,
	`CREATE TRIGGER chunk_ad AFTER DELETE ON entry BEGIN DELETE FROM chunk WHERE entry_id = old.id; END`,
	`CREATE TRIGGER chunk_au AFTER UPDATE OF title, text ON entry WHEN old.title <> new.title OR old.text <> new.text
		BEGIN DELETE FROM chunk WHERE entry_id = old.id; END`,
}

// ftsIndexes: Volltext-Verzeichnisse über entry (Name → Zerlegung).
var ftsIndexes = [][2]string{{"words", "unicode61 remove_diacritics 2"}, {"tri", "trigram"}}

func ftsDDL() []string {
	var out []string
	for _, f := range ftsIndexes {
		n, tok := f[0], f[1]
		out = append(out,
			fmt.Sprintf(`CREATE VIRTUAL TABLE %s USING fts5(title_n, text_n, content='entry', content_rowid='id', tokenize='%s')`, n, tok),
			fmt.Sprintf(`CREATE TRIGGER %s_ai AFTER INSERT ON entry BEGIN INSERT INTO %s(rowid, title_n, text_n) VALUES (new.id, new.title_n, new.text_n); END`, n, n),
			fmt.Sprintf(`CREATE TRIGGER %s_ad AFTER DELETE ON entry BEGIN INSERT INTO %s(%s, rowid, title_n, text_n) VALUES ('delete', old.id, old.title_n, old.text_n); END`, n, n, n),
			fmt.Sprintf(`CREATE TRIGGER %s_au AFTER UPDATE ON entry BEGIN INSERT INTO %s(%s, rowid, title_n, text_n) VALUES ('delete', old.id, old.title_n, old.text_n); INSERT INTO %s(rowid, title_n, text_n) VALUES (new.id, new.title_n, new.text_n); END`, n, n, n, n),
		)
	}
	return out
}

// index ist die geöffnete Indexdatei.
type index struct {
	path string
	db   *sql.DB
	mu   sync.Mutex // Schreiben nacheinander (Ereignisse, Abgleich)
}

// openIndex öffnet die Datei und legt sie bei fehlender oder alter Fassung neu an.
func openIndex(ctx context.Context, path string) (*index, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("Suchindex %s: %w", path, err)
	}
	ix, err := openFile(path)
	if err != nil {
		return nil, err
	}
	var v string
	_ = ix.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'schema'`).Scan(&v)
	if v == indexSchema {
		// Spalte ver (Zerlegung der Abschnitte, seit 0.2.6) nachtragen – ohne die Datei
		// neu aufzubauen; alte Abschnitte (ver '') werden nach und nach neu zerlegt.
		var n int
		_ = ix.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('chunk') WHERE name = 'ver'`).Scan(&n)
		if n == 0 {
			if _, err := ix.db.ExecContext(ctx, `ALTER TABLE chunk ADD COLUMN ver TEXT NOT NULL DEFAULT ''`); err != nil {
				ix.db.Close()
				return nil, fmt.Errorf("Suchindex %s: %w", path, err)
			}
		}
		return ix, nil
	}
	// Neu anlegen: Datei löschen (auch -wal, -shm) und Aufbau einspielen.
	ix.db.Close()
	for _, suf := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(path + suf); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("Suchindex %s: %w", path, err)
		}
	}
	if ix, err = openFile(path); err != nil {
		return nil, err
	}
	for _, s := range append(append(indexDDL, ftsDDL()...), `INSERT INTO meta (key, value) VALUES ('schema', '`+indexSchema+`')`) {
		if _, err := ix.db.ExecContext(ctx, s); err != nil {
			ix.db.Close()
			return nil, fmt.Errorf("Suchindex anlegen: %w", err)
		}
	}
	return ix, nil
}

func openFile(path string) (*index, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(10000)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("Suchindex %s: %w", path, err)
	}
	return &index{path: path, db: db}, nil
}

func (ix *index) close() error {
	if ix == nil || ix.db == nil {
		return nil
	}
	return ix.db.Close()
}

// --- module.DB über die Indexdatei (für die Übersicht der Treffer) -------------------

type indexDB struct{ ix func() *index }

func (d indexDB) Name() string { return "ftss-index" }

func (d indexDB) Query(ctx context.Context, q string, args ...any) (*sdk.QueryResult, error) {
	ix := d.ix()
	if ix == nil {
		return nil, fmt.Errorf("%w: Suchindex nicht geöffnet", sdk.ErrUnavailable)
	}
	rows, err := ix.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	out := &sdk.QueryResult{Columns: cols}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		for i, v := range vals {
			if b, ok := v.([]byte); ok {
				vals[i] = string(b)
			}
		}
		out.Rows = append(out.Rows, vals)
	}
	return out, rows.Err()
}

func (d indexDB) Exec(context.Context, string, ...any) (sdk.ExecResult, error) {
	return sdk.ExecResult{}, fmt.Errorf("%w: Treffer entstehen nur aus den Quellen", sdk.ErrPermissionDenied)
}

func (d indexDB) InTx(ctx context.Context, _ *sql.TxOptions, fn func(context.Context) error) error {
	return fn(ctx)
}

// --- Schreiben ------------------------------------------------------------------------

// entry ist ein Eintrag des Index.
type entry struct {
	Source, Key, Company, Open string
	Title, Text, Date          string
	RowHash, Hash              string
}

// put legt den Eintrag an oder ersetzt ihn (gleiche Quelle und Schlüssel).
func (ix *index) put(ctx context.Context, e entry, now string) error {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	_, err := ix.db.ExecContext(ctx, `INSERT INTO entry (source_code, entity_key, company_code, open_object, title, text, doc_date, title_n, text_n, row_hash, hash, indexed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (source_code, entity_key) DO UPDATE SET company_code = excluded.company_code, open_object = excluded.open_object,
			title = excluded.title, text = excluded.text, doc_date = excluded.doc_date, title_n = excluded.title_n, text_n = excluded.text_n,
			row_hash = excluded.row_hash, hash = excluded.hash, indexed_at = excluded.indexed_at`,
		e.Source, e.Key, e.Company, e.Open, e.Title, e.Text, nullIfEmpty(e.Date), fold(e.Title), fold(e.Text), e.RowHash, e.Hash, now)
	return err
}

func (ix *index) remove(ctx context.Context, source, key string) error {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	_, err := ix.db.ExecContext(ctx, `DELETE FROM entry WHERE source_code = ? AND entity_key = ?`, source, key)
	return err
}

// hashes: Schlüssel → (row_hash, hash) der Einträge einer Quelle.
func (ix *index) hashes(ctx context.Context, source string) (map[string][2]string, error) {
	rows, err := ix.db.QueryContext(ctx, `SELECT entity_key, row_hash, hash FROM entry WHERE source_code = ?`, source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][2]string{}
	for rows.Next() {
		var k, rh, h string
		if err := rows.Scan(&k, &rh, &h); err != nil {
			return nil, err
		}
		out[k] = [2]string{rh, h}
	}
	return out, rows.Err()
}

// setRowHash merkt den Zeilenstand eines unveränderten Eintrags.
func (ix *index) setRowHash(ctx context.Context, source, key, rowHash string) error {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	_, err := ix.db.ExecContext(ctx, `UPDATE entry SET row_hash = ? WHERE source_code = ? AND entity_key = ?`, rowHash, source, key)
	return err
}

// clearSource entfernt alle Einträge einer Quelle (Quelle gelöscht oder inaktiv).
func (ix *index) clearSource(ctx context.Context, source string) error {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if _, err := ix.db.ExecContext(ctx, `DELETE FROM entry WHERE source_code = ?`, source); err != nil {
		return err
	}
	_, err := ix.db.ExecContext(ctx, `DELETE FROM source_state WHERE source_code = ?`, source)
	return err
}

// forget setzt die Zeilenstände einer Quelle zurück: Der nächste Abgleich liest alle neu.
func (ix *index) forget(ctx context.Context, source string) error {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	_, err := ix.db.ExecContext(ctx, `UPDATE entry SET row_hash = '', hash = '' WHERE source_code = ?`, source)
	return err
}

func (ix *index) setState(ctx context.Context, source, at string, errText string) error {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	_, err := ix.db.ExecContext(ctx, `INSERT INTO source_state (source_code, synced_at, entries, error)
		VALUES (?, ?, (SELECT COUNT(*) FROM entry WHERE source_code = ?), ?)
		ON CONFLICT (source_code) DO UPDATE SET synced_at = excluded.synced_at, entries = excluded.entries, error = excluded.error`,
		source, at, source, nullIfEmpty(errText))
	return err
}

// state: letzter Abgleich, Zahl der Einträge und Fehler einer Quelle.
func (ix *index) state(ctx context.Context, source string) (at string, n int64, errText string) {
	var a, e sql.NullString
	var c sql.NullInt64
	_ = ix.db.QueryRowContext(ctx, `SELECT synced_at, entries, error FROM source_state WHERE source_code = ?`, source).Scan(&a, &c, &e)
	return a.String, c.Int64, e.String
}

// --- Suchen ---------------------------------------------------------------------------

// rank liefert die ids der Treffer in Rangfolge, in Stufen:
//
//  1. alle Begriffe nah beieinander (höchstens near Wörter Abstand) – bei mehreren Begriffen,
//  2. alle Begriffe irgendwo im Titel oder Text (Wörter mit Präfix, „umlauf*“),
//  3. alle Begriffe als Wortteile (Trigramme, „beschluss“ in „Umlaufbeschluss“).
//
// Innerhalb einer Stufe nach Relevanz (bm25; Titel zählen titleWeight-fach). Text in
// Anführungszeichen ist eine Wortfolge ("Hausgeldabrechnung 2022").
func (ix *index) rank(ctx context.Context, q string, limit int, titleWeight float64, near int) ([]any, error) {
	return ix.rankOpt(ctx, q, limit, titleWeight, near, !exactQuery(q))
}

// rankOpt: wie rank; some: findet keine Stufe etwas, Treffer mit einigen der
// Begriffe (ODER, die meisten bzw. seltensten Begriffe zuerst) – für Fragen in
// natürlicher Sprache, in denen nicht jedes Wort im Text steht.
func (ix *index) rankOpt(ctx context.Context, q string, limit int, titleWeight float64, near int, some bool) ([]any, error) {
	ts, ex := parseQuery(q)
	if len(ts) == 0 {
		return nil, nil // nur Ausschlüsse: keine Suche
	}
	// Ausschlüsse an jede Stufe: Wörter mit Präfix (Zahlen ganz), Wortfolgen als Folge.
	var not string
	for _, t := range ex {
		if lastIsNumber(t) {
			not += ` NOT "` + t + `"`
		} else {
			not += ` NOT "` + t + `"*`
		}
	}
	seen := map[int64]bool{}
	var out []any
	add := func(index, match string) error {
		if match == "" || len(out) >= limit {
			return nil
		}
		rows, err := ix.db.QueryContext(ctx, fmt.Sprintf(`SELECT rowid FROM %s WHERE %s MATCH ? ORDER BY bm25(%s, ?, 1.0) LIMIT ?`, index, index, index),
			match, titleWeight, limit)
		if err != nil {
			return fmt.Errorf("Suche %q: %w", q, err)
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			if !seen[id] && len(out) < limit {
				seen[id] = true
				out = append(out, id)
			}
		}
		return rows.Err()
	}
	var words, tri []string
	for _, t := range ts {
		// Zahlen als ganze Zahl („2022“ nicht in „20221120“); Teile von Nummern
		// findet die Stufe der Wortteile.
		if lastIsNumber(t) {
			words = append(words, `"`+t+`"`)
		} else {
			words = append(words, `"`+t+`"*`)
		}
		if utf8.RuneCountInString(t) >= 3 {
			tri = append(tri, `"`+t+`"`)
		}
	}
	if len(ts) > 1 && near > 0 {
		if err := add("words", fmt.Sprintf("NEAR(%s, %d)", strings.Join(words, " "), near)+not); err != nil {
			return nil, err
		}
	}
	if err := add("words", "("+strings.Join(words, " AND ")+")"+not); err != nil {
		return nil, err
	}
	// Wortteile nur, wenn jeder Begriff mindestens drei Zeichen hat (sonst fände
	// die Trigrammsuche zu wenig Einschränkung).
	if len(tri) == len(ts) {
		// Ausschluss auch als Wortteil, sofern mindestens drei Zeichen lang.
		var triNot string
		for _, t := range ex {
			if utf8.RuneCountInString(t) >= 3 {
				triNot += ` NOT "` + t + `"`
			}
		}
		if err := add("tri", "("+strings.Join(tri, " AND ")+")"+triNot); err != nil {
			return nil, err
		}
	}
	if some && len(out) == 0 && len(ts) > 1 {
		if err := add("words", "("+strings.Join(words, " OR ")+")"+not); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// lastIsNumber: das (letzte) Wort des Begriffs besteht nur aus Ziffern.
func lastIsNumber(t string) bool {
	w := t[strings.LastIndex(t, " ")+1:]
	return w != "" && strings.Trim(w, "0123456789") == ""
}

// terms: die gesuchten Begriffe (ohne ausgeschlossene), siehe parseQuery.
func terms(q string) []string {
	inc, _ := parseQuery(q)
	return inc
}

// parseQuery zerlegt die Suche in Begriffe, die vorkommen müssen, und Begriffe, die
// nicht vorkommen dürfen (vorangestelltes -). + vor einem Begriff ist erlaubt (alle
// Begriffe müssen ohnehin vorkommen). Text in Anführungszeichen ("…" oder „…“) ist eine
// Wortfolge. Gefaltet; Buchstaben und Ziffern, alles andere trennt.
func parseQuery(q string) (inc, exc []string) {
	split := func(s string) []string {
		return strings.FieldsFunc(fold(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	}
	seen := map[string]bool{}
	var skipped []string
	add := func(t string, minus bool) {
		if t == "" || seen[t] {
			return
		}
		seen[t] = true
		if minus {
			exc = append(exc, t)
		} else {
			inc = append(inc, t)
		}
	}
	rs := []rune(strings.NewReplacer("„", `"`, "“", `"`, "”", `"`).Replace(q))
	for i := 0; i < len(rs); {
		if unicode.IsSpace(rs[i]) {
			i++
			continue
		}
		minus, plus := false, false
		if rs[i] == '+' || rs[i] == '-' {
			minus, plus = rs[i] == '-', rs[i] == '+'
			i++
		}
		if i < len(rs) && rs[i] == '"' {
			j := i + 1
			for j < len(rs) && rs[j] != '"' {
				j++
			}
			add(strings.Join(split(string(rs[i+1:j])), " "), minus)
			i = j + 1
			continue
		}
		j := i
		for j < len(rs) && !unicode.IsSpace(rs[j]) && rs[j] != '"' {
			j++
		}
		for _, w := range split(string(rs[i:j])) {
			if !minus && !plus && stopWords()[w] {
				skipped = append(skipped, w) // Füllwort: nur, wenn sonst nichts bleibt
				continue
			}
			add(w, minus)
		}
		i = j
	}
	if len(inc) == 0 {
		for _, w := range skipped {
			add(w, false)
		}
	}
	return inc, exc
}

// Füllwörter („wer“, „die“, „um“ …) sucht die Suche nicht mit, solange andere Begriffe
// bleiben; mit + davor schon. Die Liste kommt aus der Einstellung stop_words.
var (
	stopMu  sync.RWMutex
	stopSet map[string]bool
)

func stopWords() map[string]bool {
	stopMu.RLock()
	defer stopMu.RUnlock()
	return stopSet
}

func setStopWords(list string) {
	set := map[string]bool{}
	for _, w := range strings.FieldsFunc(fold(list), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		set[w] = true
	}
	stopMu.Lock()
	stopSet = set
	stopMu.Unlock()
}

// defaultStopWords: Vorgabe für stop_words (deutsche Füllwörter).
const defaultStopWords = "der die das den dem des ein eine einen einem einer eines und oder aber auch " +
	"ist sind war waren wird werden wurde wurden hat haben hatte sein bin bist " +
	"ich du er sie es wir ihr mich mir dich dir sich uns euch " +
	"wer was wie wo wann warum wieso welche welcher welches womit wofuer " +
	"in im ins an am auf aus bei mit nach von vom zu zum zur fuer ueber um unter vor durch gegen ohne bis " +
	"nicht kein keine noch schon nur sehr so dass da dann denn wenn als ob gibt es gab mal bitte"

// fold: wie die Suche des SDK (crud.FoldText) – klein, ä → ae, ß → ss.
func fold(s string) string { return crud.FoldText(s) }

// termRe: ein Begriff im gefalteten Text (Gruppe 1); die Wörter einer Wortfolge dürfen
// durch Leerzeichen und Satzzeichen getrennt sein. Kurze Begriffe (bis 3 Zeichen, z. B.
// „im“) nur am Wortanfang – sonst stünde „Sch«im»mel“ im Auszug.
func termRe(t string) *regexp.Regexp {
	ws := strings.Split(t, " ")
	for i, w := range ws {
		ws[i] = regexp.QuoteMeta(w)
	}
	body := "(" + strings.Join(ws, `[^\pL\pN]+`) + ")"
	if utf8.RuneCountInString(t) <= 3 {
		body = `(?:^|[^\pL\pN])` + body
	}
	return regexp.MustCompile(body)
}

// snippet: Auszug aus text an der Stelle, an der die meisten Begriffe beieinander
// stehen; alle Begriffe darin in « ». Gefaltet wird Zeichen für Zeichen, damit die
// Stellen im Original bleiben.
func snippet(text string, terms []string, width int) string {
	if text == "" {
		return ""
	}
	var folded strings.Builder
	var origAt []int // Byte im gefalteten Text → Byte im Original
	for i, r := range text {
		f := fold(string(r))
		for range len(f) {
			origAt = append(origAt, i)
		}
		folded.WriteString(f)
	}
	origAt = append(origAt, len(text))
	ft := folded.String()
	type hit struct{ term, from, to int } // Stellen im Original
	var hits []hit
	for i, t := range terms {
		for _, loc := range termRe(t).FindAllStringSubmatchIndex(ft, -1) {
			hits = append(hits, hit{i, origAt[loc[2]], origAt[loc[3]]})
		}
	}
	if len(hits) == 0 {
		return clip(text, 0, width)
	}
	sort.Slice(hits, func(a, b int) bool { return hits[a].from < hits[b].from })
	// Fenster ab jedem Treffer: so viele verschiedene Begriffe wie möglich.
	best, bestN := 0, 0
	for i, h := range hits {
		in := map[int]bool{}
		for _, g := range hits[i:] {
			if g.to-h.from > width {
				break
			}
			in[g.term] = true
		}
		if len(in) > bestN {
			best, bestN = i, len(in)
		}
	}
	start := hits[best].from
	end := start
	for _, g := range hits[best:] {
		if g.to-start > width {
			break
		}
		end = g.to
	}
	from := max(0, start-width/3)
	for from > 0 && !utf8.RuneStart(text[from]) {
		from--
	}
	to := min(len(text), max(end, start+width-width/3))
	for to < len(text) && !utf8.RuneStart(text[to]) {
		to++
	}
	var b strings.Builder
	pos := from
	for _, g := range hits {
		if g.from < pos || g.to > to {
			continue
		}
		b.WriteString(text[pos:g.from] + "«" + text[g.from:g.to] + "»")
		pos = g.to
	}
	b.WriteString(text[pos:to])
	out := strings.Join(strings.Fields(b.String()), " ")
	if from > 0 {
		out = "… " + out
	}
	if to < len(text) {
		out += " …"
	}
	return out
}

func clip(s string, from, width int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= width {
		return s
	}
	r := []rune(s)
	return string(r[from:width]) + " …"
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
