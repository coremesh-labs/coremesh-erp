package agent

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Wirkung einer Freigaberegel.
const (
	effectRead    = "LESEN"
	effectBlocked = "GESPERRT"
	effectChange  = "AENDERN" // Ändern nur als Vorschlag, den die Person bestätigt
	effectGuide   = "ABLAUF"  // Ablauf (Workflow) des Objects führen, Entscheidungen bei der Person (seit 0.8.0)
	effectCreate  = "ANLEGEN" // neue Einträge nur als Vorschlag, den die Person bestätigt (seit 0.7.0)
)

var (
	levels = []metamodel.Option{
		{Value: levelLocal, Label: "Nur im Haus (nichts geht hinaus)"},
		{Value: levelExcerpts, Label: "Auszüge (Kurzfassungen, Fundstellen, Werte)"},
		{Value: levelFull, Label: "Voll (auch Textausschnitte der Unterlagen)"},
	}
	efforts = []metamodel.Option{
		{Value: "low", Label: "gering"}, {Value: "medium", Label: "mittel"}, {Value: "high", Label: "hoch"},
		{Value: "xhigh", Label: "sehr hoch"}, {Value: "max", Label: "höchste"},
	}
	execKinds = []metamodel.Option{
		{Value: execLocal, Label: "Im Haus (Sprachmodell)"},
		{Value: execHosted, Label: "KI-Dienst (Unterlagen gehen hinaus)"},
	}
	cacheTTLs = []metamodel.Option{{Value: ttlShort, Label: "5 Minuten"}, {Value: ttlHour, Label: "1 Stunde"}}

	resultKinds = []metamodel.Option{
		{Value: kindAnswer, Label: "Antwort (Text mit Fundstellen)"},
		{Value: kindSources, Label: "Fundstellen (Liste mit Links)"},
		{Value: kindTable, Label: "Tabelle"},
	}
	runKinds = append(resultKinds[:len(resultKinds):len(resultKinds)],
		metamodel.Option{Value: kindPropose, Label: "Vorschlag"}, metamodel.Option{Value: kindAsk, Label: "Rückfrage"})
	effects = []metamodel.Option{
		{Value: effectRead, Label: "Lesen erlaubt"},
		{Value: effectBlocked, Label: "Gesperrt"},
		{Value: effectChange, Label: "Ändern mit Bestätigung"},
		{Value: effectCreate, Label: "Anlegen mit Bestätigung"},
		{Value: effectGuide, Label: "Ablauf führen"},
	}
	runStatus = []metamodel.Option{
		{Value: stRunning, Label: "läuft"}, {Value: stDone, Label: "fertig"},
		{Value: stError, Label: "Fehler"}, {Value: stCanceled, Label: "abgebrochen"},
	}
	actors = []metamodel.Option{
		{Value: actorPlanner, Label: "Planer"}, {Value: actorExecutor, Label: "Ausführer"}, {Value: actorSystem, Label: "CoreMesh"},
	}

	refProfile = &crud.Ref{Table: "agent__profile", Column: "code", Label: "Einsatzstelle", Object: profileObject, LabelFields: []string{"name"}, ActiveField: "is_active"}
)

var codeRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,31}$`)

func checkCode(rec crud.Record) error {
	if !codeRe.MatchString(crud.Str(rec["code"])) {
		return fmt.Errorf("%w: Schlüssel %q: Großbuchstaben, Ziffern und _", sdk.ErrInvalidArgument, rec["code"])
	}
	return nil
}

func inOptions(opts []metamodel.Option, v string) bool {
	return slices.ContainsFunc(opts, func(o metamodel.Option) bool { return o.Value == v })
}

// --- Einsatzstellen -------------------------------------------------------------------

func (m *Module) profileEntity() *crud.Entity {
	return &crud.Entity{
		Object: profileObject, Title: "Einsatzstellen", Icon: "icon-sliders", Table: "agent__profile", Section: "Einstellungen", Customizing: true,
		Keys: []string{"code"}, Order: "code", StatusField: "is_active", TitleField: "name",
		Fields: []crud.Field{
			{Key: "code", Label: "Schlüssel", Type: tText, Required: true, Listable: true, Immutable: true,
				Help: "Großbuchstaben, Ziffern und _, z. B. FRAGE. Beim Fragen wählbar; ohne Angabe gilt die Einstellung default_profile."},
			{Key: "name", Label: "Bezeichnung", Type: tText, Required: true, Listable: true},
			{Key: "level", Label: "Was hinausgehen darf", Short: "Stufe", Type: tSel, Required: true, Listable: true, Options: levels,
				Help: "Nur im Haus: kein gehosteter Dienst; ein fester Ablauf sucht, liest die besten Treffer mit dem lokalen Modell und antwortet.\nAuszüge: der gehostete Planer sieht nur die Frage und je Schritt Kurzfassung, Fundstellen (Titel, Nummer) und Werte – nie ganze Unterlagen.\nVoll: zusätzlich Textausschnitte der Unterlagen; mit Ausführer „KI-Dienst“ auch Fotos und PDF ohne lesbaren Text (nur bewusst wählen, z. B. bei einem Dienst mit Auftragsverarbeitung).\nVertrauliche Felder (Freigaben) gehen in keinem Fall hinaus."},
			{Key: "planner", Label: "KI-Dienst des Planers", Short: "Planer", Type: tText, Listable: true,
				Help: "Schlüssel eines KI-Dienstes im Modul KI (z. B. ANTROPIC_01). Leer = der erste aktive Dienst. Nicht genutzt bei „Nur im Haus“."},
			{Key: "planner_model", Label: "Modell des Planers", Type: tText, Listable: true,
				Help: "z. B. claude-opus-5-5. Leer = das Modell des KI-Dienstes. Für die Kosten braucht das Modell einen Eintrag unter Preise."},
			{Key: "effort", Label: "Denktiefe des Planers", Type: tSel, Options: efforts,
				Help: "Nur bei Anthropic: wie gründlich der Planer nachdenkt. Höher = bessere Pläne, mehr Token und Zeit. Leer = Vorgabe des Modells."},
			{Key: "cache_ttl", Label: "Zwischenspeicher des Planers", Type: tSel, Options: cacheTTLs,
				Help: "Nur bei Anthropic: So lange hält der Dienst den festen Anfang (Regeln, Module, Freigaben) bereit; jede Nutzung verlängert. In dieser Zeit kostet er bei der nächsten Frage nur einen Bruchteil.\n1 Stunde: das Speichern ist teurer, lohnt sich aber, sobald zwischen zwei Fragen mehr als 5 Minuten liegen. 5 Minuten: für einzelne Fragen. Leer = 1 Stunde."},
			{Key: "executor_kind", Label: "Ausführer", Type: tSel, Options: execKinds,
				Help: "Wer die Schritte abarbeitet und die Antwort schreibt.\nIm Haus: das Sprachmodell auf diesem Rechner (Modul Sprachmodell) – die Unterlagen bleiben im Haus.\nKI-Dienst: ein gehostetes Modell (Modul KI), z. B. claude-haiku-5-5 – schneller und genauer, aber der Ausführer liest die Unterlagen im Wortlaut: sie gehen an den Dienst. Deshalb nur mit der Stufe „Voll“. Leer = im Haus."},
			{Key: "executor_provider", Label: "KI-Dienst des Ausführers", Type: tText,
				Help: "Nur bei Ausführer „KI-Dienst“: Schlüssel eines KI-Dienstes im Modul KI. Leer = derselbe Dienst wie der Planer."},
			{Key: "executor_model", Label: "Modell des Ausführers", Type: tText,
				Help: "Im Haus: Schlüssel eines Modells im Modul Sprachmodell (Zweck Antworten), z. B. QWEN35_4B; leer = das aktive Chat-Modell.\nKI-Dienst: Name des Modells, z. B. claude-haiku-5-5; leer = das Modell des KI-Dienstes. Für die Kosten braucht das Modell einen Eintrag unter Preise."},
			{Key: "executor_effort", Label: "Denktiefe des Ausführers", Type: tSel, Options: efforts,
				Help: "Nur bei Ausführer „KI-Dienst“ (Anthropic): gering = am schnellsten; für das Abarbeiten einzelner Schritte meist genug. Leer = Vorgabe des Modells."},
			{Key: "modules", Label: "Module im Blick", Type: tText, Wide: true,
				Help: "Namen der Module, in denen der Agent arbeiten darf, mit Komma getrennt, z. B. dms, mail, process, contract, partner. Leer = alle Module, die nicht gesperrt sind (Freigaben). Die Suche (ftss) steht immer zur Verfügung."},
			{Key: "result_kind", Label: "Ergebnis (Vorgabe)", Type: tSel, Options: resultKinds,
				Help: "Was am Ende herauskommen soll, wenn die Frage nichts anderes verlangt. Der Planer kann eine andere Art wählen."},
			{Key: "system_text", Label: "Hinweise für den Planer", Type: tArea, Wide: true,
				Help: "Feste Hinweise dieser Installation, z. B. Kurzzeichen der Gebäude oder Buchungskreise. Stehen bei jedem Lauf am Anfang (werden beim Anbieter zwischengespeichert)."},
			{Key: "max_stages", Label: "Höchstens Etappen", Type: tNum, Help: "So oft darf der Planer Ergebnisse ansehen und weiterplanen. Leer = 4."},
			{Key: "max_calls", Label: "Höchstens Werkzeugaufrufe je Schritt", Type: tNum, Help: "Danach liefert das lokale Modell, was es hat. Leer = 5."},
			{Key: "timeout_seconds", Label: "Zeitlimit des Laufs (Sekunden)", Type: tNum, Help: "Leer = 900."},
			{Key: "history_messages", Label: "Gespräch: bisherige Nachrichten für den Planer", Type: tNum,
				Help: "So viele frühere Nachrichten (Ihre und die Antworten, ohne Zwischenschritte) bekommt der Planer im Gespräch mit. Bei „Auszüge“ sind die Antworten auf die Länge der Auszüge gekürzt. Leer = 12."},
			{Key: "keep_days", Label: "Gespräche löschen nach (Tagen)", Type: tNum,
				Help: "So viele Tage nach der letzten Nachricht löscht das System ein Gespräch selbst – außer es trägt den Haken „Aufbewahren“. Kosten und ausgeführte Änderungen bleiben unter „Läufe“ nachvollziehbar. Leer = 90, 0 = nie."},
			{Key: "excerpt_chars", Label: "Länge der Auszüge (Zeichen)", Type: tNum,
				Help: "So lang dürfen Kurzfassungen und Werte sein, die hinausgehen (Stufe Auszüge); bei „Nur im Haus“ die Länge, die je Treffer gelesen wird. Leer = 300."},
			{Key: "description", Label: "Beschreibung", Type: tArea, Wide: true},
			{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true},
		},
		Sections: []metamodel.SectionDefinition{
			{Key: "stelle", Title: "Einsatzstelle", Fields: []string{"code", "name", "level", "result_kind", "description", "is_active"}},
			{Key: "modelle", Title: "Modelle", Fields: []string{"planner", "planner_model", "effort", "cache_ttl", "executor_kind", "executor_provider", "executor_model", "executor_effort"}},
			{Key: "rahmen", Title: "Rahmen", Fields: []string{"modules", "system_text", "max_stages", "max_calls", "timeout_seconds", "excerpt_chars", "history_messages", "keep_days"}},
		},
		Validate: func(_ context.Context, rec, _ crud.Record) error {
			if err := checkCode(rec); err != nil {
				return err
			}
			if !inOptions(levels, crud.Str(rec["level"])) {
				return fmt.Errorf("%w: Stufe %q unbekannt", sdk.ErrInvalidArgument, rec["level"])
			}
			if toInt(rec["keep_days"]) < 0 {
				return fmt.Errorf("%w: Gespräche löschen nach: 0 oder mehr Tage", sdk.ErrInvalidArgument)
			}
			if e := crud.Str(rec["effort"]); e != "" && !inOptions(efforts, e) {
				return fmt.Errorf("%w: Denktiefe %q unbekannt", sdk.ErrInvalidArgument, e)
			}
			if e := crud.Str(rec["executor_effort"]); e != "" && !inOptions(efforts, e) {
				return fmt.Errorf("%w: Denktiefe %q unbekannt", sdk.ErrInvalidArgument, e)
			}
			if t := crud.Str(rec["cache_ttl"]); t != "" && !inOptions(cacheTTLs, t) {
				return fmt.Errorf("%w: Zwischenspeicher %q unbekannt", sdk.ErrInvalidArgument, t)
			}
			switch k := crud.Str(rec["executor_kind"]); k {
			case "", execLocal:
			case execHosted:
				if crud.Str(rec["level"]) != levelFull {
					return fmt.Errorf("%w: Ausführer „KI-Dienst“ liest die Unterlagen im Wortlaut – das geht nur mit der Stufe „Voll“", sdk.ErrInvalidArgument)
				}
			default:
				return fmt.Errorf("%w: Ausführer %q unbekannt", sdk.ErrInvalidArgument, k)
			}
			if k := crud.Str(rec["result_kind"]); k != "" && !inOptions(resultKinds, k) {
				return fmt.Errorf("%w: Ergebnis %q unbekannt", sdk.ErrInvalidArgument, k)
			}
			rec["modules"] = strings.Join(splitList(crud.Str(rec["modules"])), ", ")
			return nil
		},
	}
}

// --- Freigaben ------------------------------------------------------------------------

func (m *Module) ruleEntity() *crud.Entity {
	return &crud.Entity{
		Object: ruleObject, Title: "Freigaben", Icon: "icon-shield", Table: "agent__rule", Section: "Einstellungen", Customizing: true,
		Keys: []string{"code"}, Order: "code", StatusField: "is_active", TitleField: "code",
		Fields: []crud.Field{
			{Key: "code", Label: "Schlüssel", Type: tText, Required: true, Listable: true, Immutable: true},
			{Key: "module", Label: "Modul", Type: tText, Listable: true, Help: "Name des Moduls, z. B. dms. Leer = alle Module."},
			{Key: "object", Label: "Object", Type: tText, Listable: true, Help: "z. B. DmsDocument. Leer = alle Objects des Moduls."},
			{Key: "effect", Label: "Wirkung", Type: tSel, Required: true, Listable: true, Options: effects,
				Help: "Gesperrt: der Agent ruft hier nichts auf.\nLesen erlaubt: Übersicht und Anzeige.\nÄndern mit Bestätigung: der Agent darf die genannten Felder eines Objects zum Ändern vorschlagen; ausgeführt wird erst, wenn die Person im Gespräch „Ausführen“ drückt – mit ihren Rechten und allen Prüfungen des Moduls.\nAnlegen mit Bestätigung: genauso für neue Einträge, z. B. die Seriennummer eines Zählers (TechObjectNumber) oder einen Ablesewert (MeterReading).\nAblauf führen: der Agent darf Dokumente (DmsDocument) durch ihren Workflow führen („Vom Agenten vorbereiten“). Er beantwortet die Schritte selbst und hält an, wo etwas angelegt, gebucht, verworfen oder abgelegt wird – das entscheiden Sie im Gespräch."},
			{Key: "change_fields", Label: "Felder, die der Agent ändern oder füllen darf", Type: tText, Wide: true,
				Help: "Nur bei „Ändern mit Bestätigung“ und „Anlegen mit Bestätigung“ (Object angeben): Feldnamen mit Komma getrennt, z. B. status, waiting_for, follow_up. Beim Anlegen kommen die Pflichtfelder von selbst dazu."},
			{Key: "hidden_fields", Label: "Felder, die nie hinausgehen", Type: tText, Wide: true,
				Help: "Feldnamen mit Komma getrennt, z. B. iban, birth_date. Sie werden aus allen Ergebnissen entfernt, bevor ein Modell sie sieht."},
			{Key: "hint", Label: "Hinweis", Type: tText, Wide: true},
			{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true},
		},
		Validate: func(_ context.Context, rec, _ crud.Record) error {
			if err := checkCode(rec); err != nil {
				return err
			}
			if !inOptions(effects, crud.Str(rec["effect"])) {
				return fmt.Errorf("%w: Wirkung %q unbekannt", sdk.ErrInvalidArgument, rec["effect"])
			}
			rec["module"] = strings.ToLower(strings.TrimSpace(crud.Str(rec["module"])))
			rec["hidden_fields"] = strings.Join(splitList(crud.Str(rec["hidden_fields"])), ", ")
			rec["change_fields"] = strings.Join(splitList(crud.Str(rec["change_fields"])), ", ")
			if e := crud.Str(rec["effect"]); (e == effectCreate || e == effectGuide) && strings.TrimSpace(crud.Str(rec["object"])) == "" {
				return fmt.Errorf("%w: „%s“ braucht ein Object", sdk.ErrInvalidArgument, effects[slices.IndexFunc(effects, func(o metamodel.Option) bool { return o.Value == e })].Label)
			} else if e == effectChange && (strings.TrimSpace(crud.Str(rec["object"])) == "" || crud.Str(rec["change_fields"]) == "") {
				return fmt.Errorf("%w: „Ändern mit Bestätigung“ braucht ein Object und die Felder, die der Agent ändern darf", sdk.ErrInvalidArgument)
			}
			return nil
		},
	}
}

// --- Preise ---------------------------------------------------------------------------

func (m *Module) priceEntity() *crud.Entity {
	return &crud.Entity{
		Object: priceObject, Title: "Preise", Icon: "icon-tag", Table: "agent__price", Section: "Einstellungen", Customizing: true,
		Keys: []string{"code"}, Order: "code", StatusField: "is_active", TitleField: "model",
		Fields: []crud.Field{
			{Key: "code", Label: "Schlüssel", Type: tText, Required: true, Listable: true, Immutable: true},
			{Key: "provider", Label: "KI-Dienst", Type: tText, Listable: true, Help: "Leer = gilt für das Modell bei jedem Dienst."},
			{Key: "model", Label: "Modell", Type: tText, Required: true, Listable: true, Help: "z. B. claude-opus-5-5"},
			{Key: "input_usd", Label: "Eingang (US-$ je 1 Mio. Token)", Short: "Eingang", Type: tNum, Listable: true},
			{Key: "output_usd", Label: "Ausgabe (US-$ je 1 Mio. Token)", Short: "Ausgabe", Type: tNum, Listable: true},
			{Key: "cache_read_usd", Label: "Aus dem Zwischenspeicher gelesen (US-$ je 1 Mio. Token)", Short: "Cache lesen", Type: tNum},
			{Key: "cache_write_usd", Label: "In den Zwischenspeicher geschrieben (US-$ je 1 Mio. Token)", Short: "Cache schreiben", Type: tNum},
			{Key: "cache_write_1h_usd", Label: "Für eine Stunde gespeichert (US-$ je 1 Mio. Token)", Short: "Cache 1 Std.", Type: tNum,
				Help: "Preis für das Speichern mit einer Stunde Dauer (Einsatzstelle, Zwischenspeicher des Planers). Leer = doppelter Preis des Eingangs."},
			{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true},
		},
		Validate: func(_ context.Context, rec, _ crud.Record) error { return checkCode(rec) },
	}
}

// --- Läufe ----------------------------------------------------------------------------

func (m *Module) runEntity() *crud.Entity {
	return &crud.Entity{
		Object: runObject, Title: "Läufe", Icon: "icon-activity", Table: "agent__run", Section: "Agent",
		Keys: []string{"id"}, Order: "id DESC", NoCreate: true, TitleField: "question",
		Filters: []string{"status", "profile"}, Search: []string{"question", "answer"},
		ListScope: m.ownRuns, CheckRecord: m.ownRecord,
		Fields: []crud.Field{
			{Key: "id", Label: "Nummer", Type: tNum, Listable: true, ReadOnly: true},
			{Key: "question", Label: "Frage", Type: tArea, Listable: true, ReadOnly: true, Wide: true, Wrap: true},
			{Key: "status", Label: "Status", Type: tSel, Listable: true, ReadOnly: true, Options: runStatus},
			{Key: "profile", Label: "Einsatzstelle", Type: tText, Listable: true, ReadOnly: true, Ref: refProfile},
			{Key: "answer", Label: "Antwort", Type: tMD, ReadOnly: true, Wide: true},
			{Key: "message", Label: "Meldung", Type: tText, ReadOnly: true, Wide: true},
			{Key: "result_kind", Label: "Ergebnis", Type: tSel, ReadOnly: true, Options: runKinds},
			{Key: "level", Label: "Stufe", Type: tSel, ReadOnly: true, Options: levels},
			{Key: "planner", Label: "Planer", Type: tText, ReadOnly: true},
			{Key: "stages", Label: "Etappen", Type: tNum, ReadOnly: true},
			{Key: "tokens_in", Label: "Token Planer ein", Type: tNum, ReadOnly: true},
			{Key: "tokens_out", Label: "Token Planer aus", Type: tNum, ReadOnly: true},
			{Key: "tokens_local", Label: "Token lokal", Type: tNum, ReadOnly: true},
			{Key: "cost_eur", Label: "Kosten (€)", Short: "€", Type: tNum, Listable: true, ReadOnly: true},
			{Key: "user_id", Label: "Person", Type: tText, ReadOnly: true},
			{Key: "started_at", Label: "Begonnen", Type: tText, Listable: true, ReadOnly: true},
			{Key: "finished_at", Label: "Beendet", Type: tText, ReadOnly: true},
			{Key: "duration_s", Label: "Dauer (s)", Type: tNum, ReadOnly: true},
			{Key: "result_json", Label: "Ergebnis (JSON)", Type: tArea, ReadOnly: true, Wide: true},
			{Key: "ask_question", Label: "Frage", Type: tArea, ActionOnly: true, Wide: true,
				Help: "In eigenen Worten, z. B. „Was hat SISKA zur Akonto-Periode geschrieben?“. Namen, Zeiträume und Nummern helfen."},
			{Key: "ask_profile", Label: "Einsatzstelle", Type: tText, ActionOnly: true, Ref: refProfile,
				Help: "Leer = Vorgabe (Einstellung default_profile)."},
		},
		Sections: []metamodel.SectionDefinition{
			{Key: "frage", Title: "Frage", Fields: []string{"question", "status", "message", "answer"}},
			{Key: "fundstellen", Title: "Fundstellen", Relation: &metamodel.Relation{Object: sourceObject, ForeignKey: "run",
				Columns: []string{"line_no", "title", "object", "note", "checked"}}},
			{Key: "schritte", Title: "Schritte", Collapsed: true, Relation: &metamodel.Relation{Object: stepObject, ForeignKey: "run",
				Columns: []string{"line_no", "stage", "actor", "kind", "domain", "title", "tokens_in", "tokens_out", "duration_ms"}}},
			{Key: "lauf", Title: "Lauf", Collapsed: true, Fields: []string{"profile", "level", "result_kind", "planner", "stages", "tokens_in", "tokens_out",
				"tokens_local", "cost_eur", "user_id", "started_at", "finished_at", "duration_s", "result_json"}},
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "ask", Kind: metamodel.KindCustom, Label: "Fragen …", Fields: []string{"ask_question", "ask_profile"}},
				Handle: m.askAction},
			{ActionConfig: metamodel.ActionConfig{Name: "cancel", Kind: metamodel.KindCustom, Label: "Abbrechen", Record: true, Confirm: "Lauf abbrechen?"},
				Handle: m.cancelAction},
		},
	}
}

// ownRuns: jede Person sieht ihre eigenen Läufe; wer Einsatzstellen pflegen darf, alle.
func (m *Module) ownRuns(ctx context.Context) (string, []any, bool, error) {
	if ok, err := sdk.CheckAccess(ctx, profileObject, "update", ""); err == nil && ok {
		return "", nil, false, nil
	}
	return "user_id = ?", []any{sdk.CallFromContext(ctx).UserID}, false, nil
}

func (m *Module) stepEntity() *crud.Entity {
	return &crud.Entity{
		Object: stepObject, Title: "Schritte der Fragen", Icon: "icon-list", Table: "agent__step", Section: "Agent",
		Keys: []string{"run", "line_no"}, Order: "run DESC, line_no", NoCreate: true, Filters: []string{"run", "actor", "kind"},
		ListScope: m.ownSteps, CheckRecord: m.ownChild("run", "agent__run"),
		Fields: []crud.Field{
			{Key: "run", Label: "Frage", Type: tNum, Listable: true, ReadOnly: true},
			{Key: "line_no", Label: "Nr.", Type: tNum, Listable: true, ReadOnly: true},
			{Key: "stage", Label: "Etappe", Type: tNum, Listable: true, ReadOnly: true},
			{Key: "actor", Label: "Wer", Type: tSel, Listable: true, ReadOnly: true, Options: actors},
			{Key: "kind", Label: "Art", Type: tText, Listable: true, ReadOnly: true},
			{Key: "domain", Label: "Modul", Type: tText, Listable: true, ReadOnly: true},
			{Key: "title", Label: "Was", Type: tText, Listable: true, ReadOnly: true, Wide: true, Wrap: true},
			{Key: "input", Label: "Eingabe", Type: tArea, ReadOnly: true, Wide: true},
			{Key: "output", Label: "Ergebnis", Type: tArea, ReadOnly: true, Wide: true},
			{Key: "sent_out", Label: "Ging hinaus", Type: tArea, ReadOnly: true, Wide: true,
				Help: "Genau dieser Text ging an den gehosteten Planer. Leer = nichts."},
			{Key: "tokens_in", Label: "Token ein", Type: tNum, Listable: true, ReadOnly: true},
			{Key: "tokens_out", Label: "Token aus", Type: tNum, Listable: true, ReadOnly: true},
			{Key: "duration_ms", Label: "Dauer (ms)", Type: tNum, Listable: true, ReadOnly: true},
			{Key: "created_at", Label: "Zeit", Type: tText, ReadOnly: true},
		},
	}
}

func (m *Module) ownSteps(ctx context.Context) (string, []any, bool, error) {
	w, a, none, err := m.ownRuns(ctx)
	if w == "" || err != nil {
		return w, a, none, err
	}
	return "run IN (SELECT id FROM agent__run WHERE " + w + ")", a, none, nil
}

func (m *Module) sourceEntity() *crud.Entity {
	return &crud.Entity{
		Object: sourceObject, Title: "Fundstellen der Fragen", Icon: "icon-link", Table: "agent__source", Section: "Agent",
		Keys: []string{"run", "line_no"}, Order: "run DESC, line_no", NoCreate: true, Filters: []string{"run"},
		ListScope: m.ownSteps, CheckRecord: m.ownChild("run", "agent__run"),
		Fields: []crud.Field{
			{Key: "run", Label: "Frage", Type: tNum, Listable: true, ReadOnly: true},
			{Key: "line_no", Label: "Nr.", Type: tNum, Listable: true, ReadOnly: true},
			{Key: "title", Label: "Fundstelle", Type: tText, Listable: true, ReadOnly: true, Wide: true, Wrap: true},
			{Key: "object", Label: "Object", Type: tText, Listable: true, ReadOnly: true},
			{Key: "entry_id", Label: "Nummer", Type: tText, ReadOnly: true},
			{Key: "note", Label: "Warum", Type: tText, Listable: true, ReadOnly: true, Wide: true, Wrap: true},
			{Key: "checked", Label: "Geprüft", Type: tBool, Listable: true, ReadOnly: true,
				Help: "Ja: die Fundstelle kam in einem Werkzeugergebnis vor. Nein: das Modell hat sie genannt, sie ließ sich aber nicht nachweisen – mit Vorsicht lesen."},
		},
		Decorate: func(_ context.Context, rec crud.Record) error {
			// Link auf den Eintrag (öffnet im neuen Tab, wie Suchtreffer)
			if o, id := crud.Str(rec["object"]), crud.Str(rec["entry_id"]); objectRe.MatchString(o) && id != "" {
				rec["_links"] = map[string]any{"title": "/open/" + o + "/" + id}
				rec["_link_target"] = "_blank"
			}
			return nil
		},
	}
}

var objectRe = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`)

// splitList: „a, b; c“ → [a b c] (klein, ohne Leere, ohne Doppelte).
func splitList(s string) []string {
	var out []string
	for _, x := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\n' }) {
		x = strings.TrimSpace(x)
		if x != "" && !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}
