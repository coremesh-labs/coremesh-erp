package legal

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// KI-Gespräche über die Beschlüsse einer WEG.
//
// „KI fragen …“ an der Beschlusssammlung: KI-Dienst wählen (einer der eingerichteten),
// Frage in freiem Text. Mit der Frage gehen alle Beschlüsse dieser Sammlung an den Dienst
// (eingetragene immer; Entwürfe, offene Beschlussvorschläge und verknüpfte Rechtsquellen laut
// Einstellungen). Die
// Anfrage läuft über das KI-Modul (Ai.run) mit der Text-Anfrage aus den Einstellungen –
// Systemanweisung und Aufgabe sind dort pflegbar. Frage und Antwort stehen als KI-Gespräch
// an der Sammlung; wer sie gestellt hat (bzw. wer die Sammlung pflegen darf), kann sie löschen.

// aiRequestCode: Vorschlag für die KI-Anfrage (Einstellungen Recht, Feld „KI-Anfrage für Gespräche“).
const aiRequestCode = "WEG_BESCHLUSS"

// Vorschlagstexte der KI-Anfrage – nach dem Anlegen im KI-Modul änderbar.
const (
	aiSeedName   = "Fragen zur Beschlusssammlung einer WEG"
	aiSeedSystem = "Du unterstützt eine Hausverwaltung bei der Arbeit mit der Beschlusssammlung einer Wohnungseigentümergemeinschaft (deutsches Wohnungseigentumsrecht). " +
		"Antworte auf Deutsch, sachlich und knapp. Stütze dich auf die mitgegebenen Beschlüsse und nenne die laufende Nummer und das Datum der Beschlüsse, auf die du dich beziehst. " +
		"Sind Rechtsquellen mitgegeben, stütze rechtliche Aussagen auf sie und nenne die Fundstelle mit ihrem Stand. " +
		"Erfinde keine Beschlüsse und keine Fundstellen. Wenn die Beschlüsse die Frage nicht beantworten, sage das. Du ersetzt keine Rechtsberatung – weise bei rechtlichen Wertungen darauf hin."
	aiSeedTask = "Beantworte die Frage des Benutzers anhand der Beschlusssammlung. Die Beschlüsse stehen unten als Zusatzzeilen, die Frage unter „Eingang“."
)

const (
	chatDone  = "DONE"
	chatError = "ERROR"
)

var chatStates = []metamodel.Option{{Value: chatDone, Label: "beantwortet", Tone: metamodel.ToneSuccess}, {Value: chatError, Label: "Fehler", Tone: metamodel.ToneDanger}}

func (m *Module) chat() *crud.Entity {
	return &crud.Entity{
		Object: chatObject, Title: "KI-Gespräche", Icon: "icon-message-square", Table: "legal__chat", Section: secCollection, ReadOnly: true,
		Keys: []string{"company_code", "collection_id", "chat_no"}, Order: "company_code, collection_id, chat_no DESC", TitleField: "question",
		Filters: []string{"company_code", "collection_id", "status", "asked_by"}, Search: []string{"question", "answer"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, ReadOnly: true, Lookup: lookupCC},
			{Key: "collection_id", Label: "Beschlusssammlung", Short: "Sammlung", Type: tText, Listable: true, ReadOnly: true, Lookup: lookupCollection},
			{Key: "chat_no", Label: "Nummer", Short: "Nr.", Type: tNum, ReadOnly: true},
			{Key: "asked_at_text", Label: "Gefragt am", Type: tText, Listable: true, ReadOnly: true, Virtual: true},
			{Key: "asked_by", Label: "Gefragt von", Type: tText, Listable: true, ReadOnly: true, Lookup: crud.LookupUser},
			{Key: "provider", Label: "KI-Dienst", Type: tText, Listable: true, ReadOnly: true, Lookup: lookupProvider},
			{Key: "question", Label: "Frage", Type: tArea, Listable: true, ReadOnly: true, Wide: true},
			{Key: "answer", Label: "Antwort", Type: tMD, ReadOnly: true, Wide: true},
			{Key: "status", Label: "Status", Type: tSel, Listable: true, ReadOnly: true, Options: chatStates},
			{Key: "resolutions", Label: "Mitgegebene Beschlüsse", Short: "Beschlüsse", Type: tNum, ReadOnly: true,
				Help: "So viele Beschlüsse (und ggf. Vorschläge) der Sammlung gingen mit der Frage an den KI-Dienst."},
			{Key: "log_id", Label: "Protokoll im KI-Modul", Type: tText, ReadOnly: true},
			{Key: "asked_at", Label: "Zeitstempel", Type: tText, ReadOnly: true},
		},
		Sections: []metamodel.SectionDefinition{
			{Key: "gespraech", Title: "KI-Gespräch", Fields: []string{"collection_id", "asked_at_text", "asked_by", "provider", "status", "question", "answer", "resolutions", "log_id"}},
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "remove", Label: "Löschen", Icon: "icon-trash", Record: true, Bulk: true,
				Confirm: "Frage und Antwort löschen? Das lässt sich nicht rückgängig machen."}, Handle: m.removeChatAction},
		},
		Access: access(),
		Decorate: func(_ context.Context, rec crud.Record) error {
			rec["asked_at_text"] = localStamp(crud.Str(rec["asked_at"]))
			return nil
		},
	}
}

// chatContext: die Beschlüsse der Sammlung als Zeilen für den KI-Dienst.
func (m *Module) chatContext(ctx context.Context, cc, col string, drafts, proposals, sources bool) ([]string, int, error) {
	e := m.set.Entity(resolutionObject)
	res, err := m.db.Query(ctx, "SELECT resolution_no FROM legal__resolution WHERE company_code = ? AND collection_id = ? ORDER BY COALESCE(entry_no, 999999999), resolution_no", cc, col)
	if err != nil {
		return nil, 0, err
	}
	name := crud.Str(col)
	if row, err := m.one(ctx, "SELECT designation FROM legal__collection WHERE company_code = ? AND collection_id = ?", cc, col); err == nil && row != nil {
		name = crud.Str(row[0])
	}
	lines := []string{"Beschlusssammlung: " + name}
	n := 0
	src := &chatSources{m: m, cc: cc, col: col, seen: map[int64]bool{}}
	addRefs := func(key string, no any) error {
		if !sources {
			return nil
		}
		refs, err := src.refs(ctx, key, no)
		lines = append(lines, refs...)
		return err
	}
	for _, r := range res.Rows {
		rec, err := e.Load(ctx, crud.Record{"company_code": cc, "collection_id": col, "resolution_no": r[0]})
		if err != nil {
			return nil, 0, err
		}
		kind := m.statusKind(ctx, "resolution_status", cc, crud.Str(rec["status"]))
		if kind == kindDraft && !drafts {
			continue
		}
		head := fmt.Sprintf("--- Beschluss lfd. Nr. %d", toInt(rec["entry_no"]))
		if kind == kindDraft {
			head = "--- ENTWURF (noch nicht eingetragen, kein gefasster Beschluss)"
		}
		lines = append(lines, head, "Status: "+m.catalogName(ctx, "resolution_status", cc, crud.Str(rec["status"])))
		lines = append(lines, strings.Split(m.summary(ctx, rec), "\n")...)
		if v := m.voteText(ctx, rec); v != "" {
			lines = append(lines, "Stimmverhältnis: "+v)
		}
		if note := strings.TrimSpace(crud.Str(rec["note"])); note != "" {
			lines = append(lines, "Vermerke: "+strings.ReplaceAll(note, "\n", "; "))
		}
		if err := addRefs("resolution_no", r[0]); err != nil {
			return nil, 0, err
		}
		n++
	}
	if proposals {
		pr, err := m.db.Query(ctx, `SELECT p.proposal_no, p.title, COALESCE(p.draft_text, ''), COALESCE(p.occasion, ''), COALESCE(p.goal, '') FROM legal__proposal p
			JOIN legal__proposal_status s ON s.company_code = p.company_code AND s.code = p.status
			WHERE p.company_code = ? AND p.collection_id = ? AND s.kind IN (?, ?) ORDER BY p.proposal_no`, cc, col, propOpen, propReady)
		if err != nil {
			return nil, 0, err
		}
		for _, r := range pr.Rows {
			lines = append(lines, fmt.Sprintf("--- BESCHLUSSVORSCHLAG Nr. %d (noch kein Beschluss)", toInt(r[0])), "Thema: "+crud.Str(r[1]))
			for i, label := range []string{"Entwurf des Wortlauts", "Anlass", "Ziel"} {
				if t := strings.TrimSpace(crud.Str(r[2+i])); t != "" {
					lines = append(lines, label+": "+strings.ReplaceAll(t, "\n", " "))
				}
			}
			if err := addRefs("proposal_no", r[0]); err != nil {
				return nil, 0, err
			}
			n++
		}
	}
	more, err := src.lines(ctx)
	if err != nil {
		return nil, 0, err
	}
	return append(lines, more...), n, nil
}

// askAction: LegalCollection.ask – Frage mit allen Beschlüssen der Sammlung an den KI-Dienst.
func (m *Module) askAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	ce := m.set.Entity(collectionObject)
	key, err := ce.ParseID(in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	coll, err := ce.Load(ctx, key)
	if err != nil {
		return sdk.Response{}, err
	}
	cc, col := crud.Str(coll["company_code"]), crud.Str(coll["collection_id"])
	if err := requireWrite(ctx, collectionObject, "ask", cc); err != nil {
		return sdk.Response{}, err
	}
	question := strings.TrimSpace(crud.Str(in.Data["ask_question"]))
	if question == "" {
		return sdk.Response{}, crud.Invalid("Frage fehlt")
	}
	provider := trimUpper(in.Data["ask_provider"])
	request, drafts, proposals, sources, err := m.settingOf(ctx, cc)
	if err != nil {
		return sdk.Response{}, err
	}
	if request == "" {
		return sdk.Response{}, crud.Invalid("In den Einstellungen des Moduls Recht fehlt die KI-Anfrage für Gespräche (Recht → Einstellungen → Einstellungen Recht)")
	}
	lines, n, err := m.chatContext(ctx, cc, col, drafts, proposals, sources)
	if err != nil {
		return sdk.Response{}, err
	}
	payload := map[string]any{"request": request, "text": question, "context": lines, "company_code": cc}
	if provider != "" {
		payload["provider"] = provider
	}
	status, answer, logID := chatDone, "", ""
	resp, err := m.services.Call(ctx, "Ai", "run", payload)
	if err != nil {
		if errors.Is(err, sdk.ErrNotFound) {
			return sdk.Response{}, crud.Invalid("KI-Anfrage %s gibt es im KI-Modul nicht – „Buchungskreis einrichten“ im Modul Recht legt sie an (KI → Anfragen)", request)
		}
		return sdk.Response{}, err
	}
	var out struct {
		LogID   string `json:"log_id"`
		Status  string `json:"status"`
		Message string `json:"message"`
		Text    string `json:"text"`
	}
	_ = sdk.Decode(resp.Payload, &out)
	answer, logID = strings.TrimSpace(out.Text), out.LogID
	if out.Status == "ERROR" || answer == "" {
		status, answer = chatError, strings.TrimSpace("Der KI-Dienst hat nicht geantwortet: "+out.Message)
	}
	var no int64
	err = m.db.InTx(ctx, nil, func(ctx context.Context) error {
		if no, err = m.nextNo(ctx, "legal__chat", "chat_no", cc, col); err != nil {
			return err
		}
		_, err := m.db.Exec(ctx, `INSERT INTO legal__chat (company_code, collection_id, chat_no, asked_at, asked_by, provider, question, answer, status, log_id, resolutions)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, cc, col, no, m.stamp(), nilIfEmpty(userOf(ctx)), nilIfEmpty(provider), question, answer, status, nilIfEmpty(logID), n)
		return err
	})
	if err != nil {
		return sdk.Response{}, err
	}
	msg := fmt.Sprintf("Antwort liegt vor (%d Beschlüsse mitgegeben).", n)
	if status == chatError {
		msg = answer
	}
	return sdk.Response{Payload: map[string]any{"id": in.ID, "chat_no": no, "status": status, "answer": answer, "message": msg,
		"open": map[string]any{"object": chatObject, "id": fmt.Sprintf("%s|%s|%d", cc, col, no)}}}, nil
}

// removeChatAction: LegalChat.remove – Frage und Antwort löschen (auch als Sammelaktion, je Zeile ein Aufruf).
func (m *Module) removeChatAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	e := m.set.Entity(chatObject)
	key, err := e.ParseID(in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	rec, err := e.Load(ctx, key)
	if err != nil {
		return sdk.Response{}, err
	}
	cc := crud.Str(rec["company_code"])
	// Eigene Fragen darf jeder löschen, der die Sammlung liest; fremde, wer sie pflegen darf.
	if crud.Str(rec["asked_by"]) != userOf(ctx) || userOf(ctx) == "" {
		if err := requireWrite(ctx, chatObject, "remove", cc); err != nil {
			return sdk.Response{}, err
		}
	}
	if _, err := m.db.Exec(ctx, "DELETE FROM legal__chat WHERE company_code = ? AND collection_id = ? AND chat_no = ?", cc, rec["collection_id"], rec["chat_no"]); err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": "KI-Gespräch gelöscht"}}, nil
}

// setupAI legt die KI-Anfrage für Gespräche an, wenn sie fehlt; liefert einen Hinweis für die Meldung.
func (m *Module) setupAI(ctx context.Context) string {
	if _, err := m.services.Call(ctx, "AiRequest", "get", map[string]any{"id": aiRequestCode}); err == nil {
		return "KI-Anfrage " + aiRequestCode + " vorhanden"
	} else if !errors.Is(err, sdk.ErrNotFound) {
		return "KI-Modul nicht erreichbar – die KI-Anfrage " + aiRequestCode + " bitte später anlegen (erneut einrichten)"
	}
	if _, err := m.services.Call(ctx, "AiRequest", "create", map[string]any{"data": map[string]any{"code": aiRequestCode, "name": aiSeedName, "kind": "TEXT",
		"system_text": aiSeedSystem, "task_text": aiSeedTask, "retention_days": 30}}); err != nil {
		return "KI-Anfrage " + aiRequestCode + " nicht angelegt: " + err.Error()
	}
	return "KI-Anfrage " + aiRequestCode + " angelegt (KI → Anfragen)"
}
