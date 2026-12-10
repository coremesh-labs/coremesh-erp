package ftss

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Suchquellen (FtssSource, Tabelle ftss__source in der Datenbank des Hosts): Welche
// Objects die Suche einliest, welche Felder Titel, Text und Datum ergeben und wie oft
// abgeglichen wird. Eine neue Quelle ist ein Eintrag hier – die anderen Module
// bleiben unverändert. Vorschlagswerte kommen mit dem Schema (seedSources).

type source struct {
	Code, Name, Object, Open, Read  string
	Title, Text, Extra              []string
	DateField, CompanyField         string
	SyncMinutes, TextMax, SortOrder int
	Active                          bool
}

var listSep = regexp.MustCompile(`[\s,;]+`)

func splitList(s string) []string {
	var out []string
	for _, p := range listSep.Split(strings.TrimSpace(s), -1) {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func sourceOf(rec crud.Record) source {
	s := source{
		Code: crud.Str(rec["code"]), Name: crud.Str(rec["name"]), Object: crud.Str(rec["object"]),
		Open: crud.Str(rec["open_object"]), Read: crud.Str(rec["read_action"]),
		Title: splitList(crud.Str(rec["title_fields"])), Text: splitList(crud.Str(rec["text_fields"])),
		Extra: splitList(crud.Str(rec["extra_reads"])), DateField: crud.Str(rec["date_field"]),
		CompanyField: crud.Str(rec["company_field"]), SyncMinutes: toInt(rec["sync_minutes"]),
		TextMax: toInt(rec["text_max"]), SortOrder: toInt(rec["sort_order"]), Active: toBool(rec["is_active"]),
	}
	if s.Open == "" {
		s.Open = s.Object
	}
	if s.Read == "" {
		s.Read = "get"
	}
	if s.TextMax <= 0 {
		s.TextMax = defaultTextMax
	}
	return s
}

const defaultTextMax = 100000

func (m *Module) sourceEntity() *crud.Entity {
	return &crud.Entity{
		Object: sourceObject, Title: "Suchquellen", Icon: "icon-search", Table: "ftss__source", Section: secSettings, Customizing: true,
		Keys: []string{"code"}, Order: "sort_order, code", StatusField: "is_active", TitleField: "name",
		Search: []string{"code", "name", "object"},
		Fields: []crud.Field{
			{Key: "code", Label: "Schlüssel", Type: tText, Required: true, Listable: true, Immutable: true,
				Help: "Großbuchstaben, Ziffern und _, z. B. DMS_DOCUMENT."},
			{Key: "name", Label: "Bezeichnung", Type: tText, Required: true, Listable: true, Help: "So heißt die Art in der Trefferliste, z. B. „Dokument“."},
			{Key: "object", Label: "Object", Type: tText, Required: true, Listable: true, Immutable: true,
				Help: "Object, dessen Datensätze eingelesen werden, z. B. DmsDocument. Änderungen daran kommen über Ereignisse sofort, sonst beim Abgleich."},
			{Key: "read_action", Label: "Lese-Action", Type: tText,
				Help: "Action, die einen Datensatz mit {\"id\": …} liefert. Leer = get."},
			{Key: "open_object", Label: "Öffnen in", Type: tText,
				Help: "Object, dessen Detailansicht ein Treffer öffnet. Leer = das Object der Quelle."},
			{Key: "title_fields", Label: "Titelfelder", Type: tText, Required: true, Listable: true, Wide: true,
				Help: "Felder, die zusammen den Titel des Treffers ergeben (mit Komma getrennt). Titel zählen in der Rangfolge stärker."},
			{Key: "text_fields", Label: "Textfelder", Type: tArea, Wide: true,
				Help: "Felder, deren Inhalt durchsucht wird (mit Komma getrennt). Bei Verweisen zählt auch die Bezeichnung (z. B. Name des Geschäftspartners). Leer = alle Texte des Datensatzes."},
			{Key: "extra_reads", Label: "Weitere Texte", Type: tText, Wide: true,
				Help: "Weitere Actions als Object.Action, die mit derselben id aufgerufen werden und deren Texte dazukommen, z. B. DmsDocumentText.get (erkannter Text)."},
			{Key: "date_field", Label: "Datumsfeld", Type: tText, Listable: true, Help: "Datum des Treffers (Anzeige, Filter)."},
			{Key: "company_field", Label: "Feld Buchungskreis", Type: tText,
				Help: "Feld mit dem Buchungskreis; danach richten sich die Leserechte. Leer = Datensätze ohne Buchungskreis (z. B. Geschäftspartner)."},
			{Key: "sync_minutes", Label: "Abgleich alle (Minuten)", Short: "Abgleich", Type: tNum, Listable: true,
				Help: "So oft liest die Suche alle Datensätze der Quelle und übernimmt Änderungen, die ohne Ereignis kamen. 0 = nur über Ereignisse und „Neu aufbauen“."},
			{Key: "text_max", Label: "Höchste Textlänge (Zeichen)", Type: tNum, Help: "Längere Texte werden gekürzt. Leer = 100.000."},
			{Key: "sort_order", Label: "Reihenfolge", Type: tNum},
			{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true},
			{Key: "entries", Label: "Einträge", Type: tNum, Listable: true, ReadOnly: true, Virtual: true},
			{Key: "synced_at", Label: "Zuletzt abgeglichen", Short: "Abgleich am", Type: tText, Listable: true, ReadOnly: true, Virtual: true},
			{Key: "sync_error", Label: "Fehler beim Abgleich", Type: tText, ReadOnly: true, Virtual: true},
			{Key: "vectors", Label: "Vektoren", Type: tText, Listable: true, ReadOnly: true, Virtual: true,
				Help: "Abschnitte, die für die Suche nach Bedeutung schon gerechnet sind, von allen. Das Rechnen läuft im Hintergrund über das Modul Sprachmodell."},
		},
		Sections: []metamodel.SectionDefinition{
			{Key: "quelle", Title: "Quelle", Fields: []string{"code", "name", "object", "read_action", "open_object", "sort_order", "is_active"}},
			{Key: "felder", Title: "Felder", Fields: []string{"title_fields", "text_fields", "extra_reads", "date_field", "company_field", "text_max"}},
			{Key: "abgleich", Title: "Abgleich", Fields: []string{"sync_minutes", "entries", "synced_at", "sync_error", "vectors"}},
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "rebuild", Kind: metamodel.KindCustom, Label: "Neu aufbauen", Record: true, Bulk: true,
				Confirm: "Alle Datensätze dieser Quelle neu einlesen? Das läuft im Hintergrund und kann einige Minuten dauern."},
				Handle: m.rebuildAction},
		},
		Validate: func(_ context.Context, rec, _ crud.Record) error {
			if !codeRe.MatchString(crud.Str(rec["code"])) {
				return fmt.Errorf("%w: Schlüssel %q: Großbuchstaben, Ziffern und _", sdk.ErrInvalidArgument, rec["code"])
			}
			for _, x := range splitList(crud.Str(rec["extra_reads"])) {
				if o, a, ok := strings.Cut(x, "."); !ok || o == "" || a == "" {
					return fmt.Errorf("%w: Weitere Texte: %q ist nicht Object.Action", sdk.ErrInvalidArgument, x)
				}
			}
			return nil
		},
		AfterUpdate: func(ctx context.Context, rec crud.Record) error {
			if !m.cfg.Sync { // in der Transaktion nicht selbst abgleichen
				m.kick(crud.Str(rec["code"]), true) // Felder geändert: alles neu lesen
			}
			return nil
		},
		Decorate: func(ctx context.Context, rec crud.Record) error {
			if ix := m.index(); ix != nil {
				at, n, e := ix.state(ctx, crud.Str(rec["code"]))
				rec["synced_at"], rec["entries"], rec["sync_error"] = at, n, e
				if m.vectorsOn() {
					done, total := ix.vecProgress(ctx, crud.Str(rec["code"]), m.currentModel(ctx, ix), m.chunk.key())
					v := fmt.Sprintf("%d / %d", done, total)
					m.vec.mu.Lock()
					if note := m.vec.note; note != "" && done < total {
						v += " – " + note
					}
					m.vec.mu.Unlock()
					rec["vectors"] = v
				}
			}
			return nil
		},
	}
}

var codeRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,31}$`)

// seedSources: Vorschlagswerte (nur fehlende Einträge, beim ersten Start einer Fassung).
var seedSources = sdk.SchemaSeed{Table: "ftss__source", Rows: []map[string]any{
	seed(10, "DMS_DOCUMENT", "Dokument", "DmsDocument", "title", "name, file_name, file_account, location, doc_type, partner_id, property, note", "doc_date", "DmsDocumentText.get", 60),
	seed(20, "MAIL_IN", "Mail", "MailMessage", "subject", "von, sender_name, sender_email, recipients, cc, body, partner_id, plan_process, plan_label", "mail_date", "", 30),
	seed(30, "MAIL_OUT", "Mail (Postausgang)", "MailOutgoing", "subject", "recipients, cc, body, partner_id, process_id, contract_id, document_name", "sent_at", "", 30),
	seed(40, "PROCESS", "Vorgang", "Process", "process_id, subject", "short_name, description, next_step, waiting_for, resolution, partner_id, contract_id, object_id, entity_id", "opened_on", "", 30),
	seed(50, "LEGAL_RESOLUTION", "Beschluss", "LegalResolution", "title", "text, top, ballot, result, note, collection_id, meeting_no", "resolution_date", "", 120),
	seed(60, "LEGAL_SOURCE", "Rechtsquelle", "LegalSource", "citation, title", "summary, text, court, file_ref, keywords, note", "decision_date", "", 240),
	seed(70, "CONTRACT", "Vertrag", "Contract", "contract_id, designation", "external_number, customer_number, contract_type, partner_id, note", "valid_from", "", 240),
	seed(75, "TECH_OBJECT", "Technisches Objekt", "TechObject", "equipment_id, designation", "numbers, object_class, type_id, ownership, installed, location_id, note", "", "", 240),
	withCompany(seed(80, "PARTNER", "Geschäftspartner", "BusinessPartner", "name1, name2", "id, search_term, abbreviation, roles", "", "", 240), ""),
}}

func seed(order int, code, name, object, title, text, date, extra string, minutes int) map[string]any {
	return map[string]any{"code": code, "name": name, "object": object, "read_action": "get", "open_object": object,
		"title_fields": title, "text_fields": text, "extra_reads": extra, "date_field": date, "company_field": "company_code",
		"sync_minutes": minutes, "text_max": defaultTextMax, "sort_order": order, "is_active": true}
}

func withCompany(r map[string]any, field string) map[string]any {
	r["company_field"] = field
	return r
}

// activeSources liest die aktiven Quellen (Reihenfolge des Katalogs).
func (m *Module) activeSources(ctx context.Context) ([]source, error) {
	res, err := m.db.Query(ctx, `SELECT code, name, object, open_object, read_action, title_fields, text_fields, extra_reads,
		date_field, company_field, sync_minutes, text_max, sort_order, is_active FROM ftss__source WHERE is_active = ? ORDER BY sort_order, code`, true)
	if err != nil {
		return nil, err
	}
	out := make([]source, 0, len(res.Rows))
	for _, r := range res.Rows {
		rec := crud.Record{}
		for i, c := range res.Columns {
			rec[c] = r[i]
		}
		out = append(out, sourceOf(rec))
	}
	return out, nil
}

// --- Einlesen eines Datensatzes ---------------------------------------------------------

// build liest einen Datensatz der Quelle (Lese-Action und weitere Texte) und macht
// daraus einen Eintrag. sdk.ErrNotFound: Datensatz gibt es nicht (mehr).
func (m *Module) build(ctx context.Context, s source, key string) (entry, error) {
	resp, err := m.services.Call(ctx, s.Object, s.Read, map[string]any{"id": key})
	if err != nil {
		return entry{}, err
	}
	rec, ok := resp.Payload.(map[string]any)
	if !ok {
		if err := sdk.Decode(resp.Payload, &rec); err != nil || rec == nil {
			return entry{}, fmt.Errorf("%s.%s: unerwartete Antwort", s.Object, s.Read)
		}
	}
	labels, _ := rec["_labels"].(map[string]any)
	value := func(f string) string {
		v := strings.TrimSpace(text(rec[f]))
		if l := strings.TrimSpace(crud.Str(labels[f])); l != "" && l != v {
			if v == "" {
				return l
			}
			return v + " " + l
		}
		return v
	}
	var title []string
	for _, f := range s.Title {
		if v := value(f); v != "" {
			title = append(title, v)
		}
	}
	var parts []string
	seen := map[string]bool{}
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v != "" && !seen[v] {
			seen[v] = true
			parts = append(parts, v)
		}
	}
	if len(s.Text) > 0 {
		for _, f := range s.Text {
			add(value(f))
		}
	} else {
		collect(rec, add)
	}
	for _, x := range s.Extra {
		o, a, _ := strings.Cut(x, ".")
		r, err := m.services.Call(ctx, o, a, map[string]any{"id": key})
		if err != nil {
			if !errors.Is(err, sdk.ErrNotFound) {
				m.log.WarnContext(ctx, "Suche: weitere Texte nicht lesbar", "source", s.Code, "read", x, "key", key, "err", err.Error())
			}
			continue
		}
		collect(r.Payload, add)
	}
	e := entry{Source: s.Code, Key: key, Open: s.Open, Title: strings.Join(title, " · "), Text: strings.Join(parts, "\n")}
	if s.CompanyField != "" {
		e.Company = crud.Str(rec[s.CompanyField])
	}
	if s.DateField != "" {
		e.Date = dateOf(rec[s.DateField])
	}
	if e.Title == "" {
		e.Title = key
	}
	if len(e.Text) > s.TextMax {
		e.Text = cut(e.Text, s.TextMax)
	}
	e.Hash = hashOf(e.Company, e.Open, e.Title, e.Text, e.Date)
	return e, nil
}

// text: Wert eines Felds als Text (Listen und Objekte: ihre Texte).
func text(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case map[string]any, []any:
		var parts []string
		collect(x, func(s string) { parts = append(parts, s) })
		return strings.Join(parts, " ")
	}
	return crud.Str(v)
}

// Technische Werte gehören nicht in den Text: Prüfsummen und IDs (Hex), Zeitstempel.
var (
	hexRe  = regexp.MustCompile(`^[0-9a-f]{24,}$`)
	timeRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}`)
)

// collect: alle Texte einer Antwort (Felder, Positionen, Klartexte), Schlüssel sortiert,
// ohne Marker (Felder mit _) außer _labels.
func collect(v any, add func(string)) {
	switch x := v.(type) {
	case string:
		if s := strings.TrimSpace(x); s != "" && !hexRe.MatchString(s) && !timeRe.MatchString(s) {
			add(s)
		}
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			if !strings.HasPrefix(k, "_") || k == "_labels" {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			collect(x[k], add)
		}
	case []any:
		for _, e := range x {
			collect(e, add)
		}
	}
}

// dateOf: Datum JJJJ-MM-TT aus Datum oder Zeitstempel.
func dateOf(v any) string {
	s := crud.Str(v)
	if len(s) >= 10 && s[4] == '-' && s[7] == '-' {
		return s[:10]
	}
	return ""
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n]
}

func hashOf(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// keyOf: Schlüssel einer Zeile wie crud.Entity.RecordID (mehrteilig mit |, Teile escaped).
func keyOf(keys []string, row map[string]any) string {
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = crud.Str(row[k])
	}
	if len(parts) == 1 {
		return parts[0]
	}
	for i := range parts {
		parts[i] = url.QueryEscape(parts[i])
	}
	return strings.Join(parts, "|")
}

func toInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(x))
		return n
	}
	return 0
}

func toBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case int64:
		return x != 0
	case float64:
		return x != 0
	case string:
		return x == "1" || strings.EqualFold(x, "true")
	}
	return false
}
