package process

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
)

// Meldungen aus der App (seit 0.14.0, Modul „Melden“ der App CoreMesh Connect):
//
// Ein Teilnehmer (Mieter, Handwerker, Eigentümer …) meldet ein Anliegen. Die App gibt ihm eine
// Kennung (GUID) und schickt jeden Schritt als eigene Nachricht MELDUNG über den Rückkanal:
// Text, Datei (Bild oder PDF) oder „Datei entfernen“ (ebenfalls nur ein weiterer Eintrag –
// nichts wird gelöscht). Nachrichten ohne Netz wartet die App ab.
//
//   - Process.appReport {company_code, object_id = GUID, data {schritt, betreff, text, datei
//     {name, typ, inhalt (Base64)}, ziel}, author, partner_id, participant_id, device_no, ref,
//     erstellt} → {entry_no, duplicate, message}
//
// Die Meldung landet in „Meldungen aus der App“. Dateien gehen sofort ins DMS (Dokumentart
// aus den Einstellungen, Bezug auf die Meldung). Die Verwaltung legt daraus einen Vorgang an
// oder ordnet sie einem bestehenden zu; alle Einträge gehen dann in den Verlauf des Vorgangs
// (Eintragsart „für Anmerkungen aus der App“), die Dokumente bekommen den Bezug auf den
// Vorgang. Was danach unter derselben Kennung kommt, geht direkt in den Vorgang.

const (
	reportObject        = "ProcessReport"
	reportEntryObject   = "ProcessReportEntry"
	reportSettingObject = "ProcessReportSetting"

	reportNew       = "NEW"
	reportAssigned  = "ASSIGNED"
	reportDiscarded = "DISCARDED"
	reportDone      = "DONE" // seit 0.24.0: erledigt ohne Vorgang

	stepText    = "TEXT"
	stepFile    = "DATEI"
	stepRemove  = "ENTFERNEN"
	stepSettled = "ERLEDIGT" // seit 0.24.0: „Hat sich erledigt“

	noticeAppReport = "APP_REPORT"
)

var (
	reportStates = []metamodel.Option{{Value: reportNew, Label: "neu"}, {Value: reportAssigned, Label: "im Vorgang"},
		{Value: reportDone, Label: "erledigt"},
		{Value: reportDiscarded, Label: "verworfen"}}
	reportSteps = []metamodel.Option{{Value: stepText, Label: "Text"}, {Value: stepFile, Label: "Datei"},
		{Value: stepRemove, Label: "Datei entfernt"}, {Value: stepSettled, Label: "Hat sich erledigt"}}
	guidRe = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)
)

func (m *Module) report() *crud.Entity {
	return &crud.Entity{
		Object: reportObject, Title: "Meldungen aus der App", Icon: "icon-message-circle", Table: "process__report", Section: "Vorgänge",
		Keys: []string{"company_code", "report_id"}, TitleField: "subject", Order: "received_at DESC",
		Filters: []string{"company_code", "status", "partner_id", "process_id"},
		Search:  []string{"subject", "author", "report_id"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Immutable: true, Lookup: lookupCC},
			{Key: "report_id", Label: "Kennung", Type: tText, ReadOnly: true,
				Help: "Vergibt die App beim Anlegen (GUID). Alles, was der Teilnehmer später zu diesem Anliegen schickt, trägt dieselbe Kennung."},
			{Key: "received_at", Label: "Eingegangen", Type: tText, Listable: true, ReadOnly: true},
			{Key: "subject", Label: "Betreff", Type: tText, Listable: true, Wide: true},
			{Key: "story", Label: "Verlauf", Type: metamodel.TypeMarkdown, ReadOnly: true, Virtual: true, Wide: true,
				Help: "Alles, was der Teilnehmer geschickt hat, in der Reihenfolge auf dem Gerät. Bilder und PDFs öffnet „Vorschau“ im Abschnitt Einträge."},
			{Key: "status", Label: "Status", Type: metamodel.TypeSelect, Options: reportStates, Listable: true, ReadOnly: true},
			{Key: "author", Label: "Von", Type: tText, Listable: true, ReadOnly: true},
			{Key: "partner_id", Label: "Partner", Type: tText, Listable: true, ReadOnly: true, Lookup: lookupPartner},
			{Key: "participant_id", Label: "Teilnehmer der App", Short: "Teilnehmer", Type: tText, ReadOnly: true},
			{Key: "device_no", Label: "Gerät", Type: tNum, ReadOnly: true},
			{Key: "process_id", Label: "Vorgang", Type: tText, Listable: true, ReadOnly: true, Lookup: lookupProcess},
			{Key: "created_at", Label: "Angelegt auf dem Gerät", Short: "Angelegt", Type: tText, ReadOnly: true},
			{Key: "changed_at", Label: "Letzter Eingang", Type: tText, ReadOnly: true},
			{Key: "entries", Label: "Einträge", Type: tNum, Listable: true, ReadOnly: true, Virtual: true},
			{Key: "note", Label: "Bemerkung", Type: tArea},
			{Key: "reply", Label: "Antwort an den Meldenden", Short: "Antwort", Type: tArea, ReadOnly: true, Group: "Abschluss",
				Help: "Steht in der App an der Meldung. Die Bemerkung dagegen sieht nur die Verwaltung."},
			{Key: "closed_at", Label: "Abgeschlossen am", Type: tText, ReadOnly: true, Group: "Abschluss"},
			{Key: "closed_by", Label: "Abgeschlossen von", Type: tText, ReadOnly: true, Group: "Abschluss", Lookup: crud.LookupUser,
				Help: "„app“ = der Meldende selbst („Hat sich erledigt“)"},
			{Key: "reply_text", Label: "Antwort an den Meldenden", Type: tArea, ActionOnly: true,
				Help: "Freiwillig. Der Text erscheint in der App an der Meldung und in der Benachrichtigung. Die Meldung bleibt mit ihren Dokumenten hier erhalten; schickt der Teilnehmer noch etwas dazu, ist sie wieder neu."},
			{Key: "new_type", Label: "Vorgangsart", Type: tText, ActionOnly: true, Lookup: catalogLookup("ProcessType"),
				Help: "Vorschlag aus den Einstellungen der Meldungen."},
			{Key: "new_subject", Label: "Betreff des Vorgangs", Help: "Leer = Betreff der Meldung", Type: tText, ActionOnly: true},
			{Key: "assign_process", Label: "Vorgang", Type: tText, ActionOnly: true, Lookup: lookupProcess},
		},
		Sections: []metamodel.SectionDefinition{
			{Key: "eintraege", Title: "Einträge", Relation: &metamodel.Relation{Object: reportEntryObject, ForeignKey: "report_id",
				Match: match("report_id", "report_id"), Columns: []string{"entry_no", "event_local", "kind", "text", "file_name", "size_text", "process_entry_no"}}},
			{Key: "dokumente", Title: "Dokumente", Documents: true},
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "createProcess", Label: "Vorgang anlegen …", Record: true, FormState: true,
				Fields: []string{"new_type", "new_subject"}}, Handle: m.reportCreateProcessAction},
			{ActionConfig: metamodel.ActionConfig{Name: "assign", Label: "Zuordnen …", Record: true, Fields: []string{"assign_process"}},
				Handle: m.reportAssignAction},
			{ActionConfig: metamodel.ActionConfig{Name: "done", Label: "Erledigt …", Icon: "icon-check", Record: true, Fields: []string{"reply_text"}},
				Handle: m.reportCloseAction(reportDone, "Meldung erledigt")},
			{ActionConfig: metamodel.ActionConfig{Name: "discard", Label: "Verwerfen …", Record: true, Fields: []string{"reply_text"}},
				Handle: m.reportCloseAction(reportDiscarded, "Meldung verworfen")},
		},
		NoCreate: true,
		Routes: map[string]module.HandlerFunc{"appReport": m.appReportAction, "appFollowUp": m.reportFollowUpAction,
			"appStatus": m.reportStatusAction},
		Access: &crud.Access{Object: processObject, Records: true, CompanyCode: "company_code"},
		CheckRecord: func(ctx context.Context, action string, rec crud.Record) error {
			return requireWrite(ctx, processObject, action, crud.Str(rec["company_code"]))
		},
		FormState: m.reportFormState,
		Decorate:  m.decorateReport,
	}
}

func (m *Module) reportEntry() *crud.Entity {
	return &crud.Entity{
		Object: reportEntryObject, Title: "Einträge der Meldungen", Icon: "icon-list", Table: "process__report_entry", Section: "Vorgänge",
		Keys: []string{"company_code", "report_id", "entry_no"}, Order: "report_id, entry_no", ReadOnly: true,
		Filters: []string{"company_code", "report_id"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Lookup: lookupCC},
			{Key: "report_id", Label: "Meldung", Type: tText,
				Lookup: &metamodel.Lookup{Object: reportObject, ValueField: "report_id", LabelFields: []string{"subject"}, Filters: map[string]string{"company_code": "company_code"}}},
			{Key: "entry_no", Label: "Nr.", Type: tNum, Listable: true},
			{Key: "event_at", Label: "Zeitpunkt", Help: "Gerät, UTC", Type: tText},
			{Key: "event_local", Label: "Zeitpunkt (Gerät)", Short: "Zeitpunkt", Type: tText, Listable: true, Virtual: true},
			{Key: "received_at", Label: "Eingegangen", Type: tText},
			{Key: "kind", Label: "Art", Type: metamodel.TypeSelect, Options: reportSteps, Listable: true},
			{Key: "text", Label: "Text", Type: tArea, Listable: true},
			{Key: "file_name", Label: "Datei", Type: tText, Listable: true},
			{Key: "content_type", Label: "Dateiart", Type: tText},
			{Key: "size", Label: "Größe (Bytes)", Type: tNum},
			{Key: "size_text", Label: "Größe", Type: tText, Virtual: true},
			{Key: "document_id", Label: "Dokument", Type: tText, Listable: true, Lookup: &metamodel.Lookup{Object: "DmsDocument", ValueField: "id", LabelFields: []string{"name"}}},
			{Key: "target_ref", Label: "Betrifft (Nachricht)", Type: tText},
			{Key: "source_ref", Label: "Nachricht", Type: tText},
			{Key: "process_entry_no", Label: "Verlaufseintrag", Short: "Verlauf", Type: tNum, Listable: true},
		},
		Sections: []metamodel.SectionDefinition{
			{Key: "inhalt", Title: "Inhalt", Viewer: true},
		},
		Routes:   map[string]module.HandlerFunc{metamodel.ContentAction: m.reportEntryContentAction},
		Access:   &crud.Access{Object: processObject, Records: true, CompanyCode: "company_code"},
		Decorate: decorateReportEntry,
	}
}

// decorateReportEntry: Zeitpunkt in Ortszeit, Größe lesbar.
func decorateReportEntry(_ context.Context, rec crud.Record) error {
	rec["event_local"] = localTime(crud.Str(rec["event_at"]))
	if n := toInt(rec["size"]); n > 0 {
		rec["size_text"] = sizeText(n)
	}
	return nil
}

// reportEntryContentAction (metamodel.ContentAction): Datei des Eintrags aus dem DMS
// (Bild, PDF), bei einem Text der Text – für „Vorschau“ und den Abschnitt Inhalt.
func (m *Module) reportEntryContentAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	e := m.set.Entity(reportEntryObject)
	resp, err := e.Get(ctx, map[string]any{"id": in.ID}) // prüft die Berechtigung wie Anzeigen
	if err != nil {
		return sdk.Response{}, err
	}
	var rec map[string]any
	if err := sdk.Decode(resp.Payload, &rec); err != nil {
		return sdk.Response{}, err
	}
	if doc := strings.TrimSpace(crud.Str(rec["document_id"])); doc != "" {
		return m.services.Call(ctx, "DmsDocument", metamodel.ContentAction, map[string]any{"id": doc})
	}
	text := crud.Str(rec["text"])
	if crud.Str(rec["kind"]) == stepRemove {
		text = "Datei entfernt: " + crud.Str(rec["file_name"]) + "\n\n" + text
	}
	return sdk.Response{Payload: metamodel.Content{Content: base64.StdEncoding.EncodeToString([]byte(text)),
		ContentType: "text/plain", FileName: "Eintrag " + crud.Str(rec["entry_no"]) + ".txt"}}, nil
}

func (m *Module) reportSetting() *crud.Entity {
	return &crud.Entity{
		Object: reportSettingObject, Customizing: true, Title: "Meldungen aus der App", Icon: "icon-settings", Table: "process__report_setting",
		Section: "Einstellungen", Keys: []string{"company_code"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "doc_type", Label: "Dokumentart der Bilder und PDFs", Short: "Dokumentart", Type: tText, Required: true, Listable: true, Lookup: lookupDocType,
				Help: "Jede Datei aus der App geht mit dieser Dokumentart ins DMS (Ablage wie bei der Dokumentart) und bekommt den Bezug auf die Meldung, nach dem Zuordnen auch auf den Vorgang."},
			{Key: "notify_user", Label: "Hinweis an", Type: tText, Listable: true, Lookup: crud.LookupUser,
				Help: "Wer einen Hinweis bekommt, wenn eine neue Meldung eingeht. Spätere Einträge einer zugeordneten Meldung gehen an die Verantwortlichen des Vorgangs."},
			{Key: "process_type", Label: "Vorgangsart (Vorschlag)", Short: "Vorgangsart", Type: tText, Listable: true, Lookup: catalogLookup("ProcessType"),
				Help: "Vorschlag bei „Vorgang anlegen …“; änderbar."},
			{Key: "reporter_role", Label: "Rolle des Meldenden am Vorgang", Short: "Rolle", Type: tText, Lookup: catalogLookup("ProcessRole"),
				Help: "Beim Zuordnen kommt der Partner des Meldenden mit dieser Rolle an den Vorgang – so sieht er ihn im Modul „Vorgänge“ der App (Bezugsregel BETEILIGTE). Leer = nicht eintragen."},
			{Key: "archive_days", Label: "Abgeschlossene in der App (Tage)", Short: "Archiv (Tage)", Type: tNum,
				Help: "So lange steht eine erledigte oder verworfene Meldung in der App noch im Archiv; danach verschwindet sie vom Gerät. Hier und im DMS bleibt sie. Leer = 30."},
		},
		Access: &crud.Access{Object: processObject, CompanyCode: "company_code"},
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			if v := crud.Str(rec["archive_days"]); v != "" && toInt(rec["archive_days"]) < 1 {
				return crud.Invalid("Abgeschlossene in der App: mindestens 1 Tag (leer = %d)", reportArchiveDays)
			}
			return m.ensureReportRefObject(ctx, strings.TrimSpace(crud.Str(rec["doc_type"])))
		},
	}
}

// ensureReportRefObject: Das DMS nimmt Bezüge nur auf Objects an, die es kennt –
// „Meldung aus der App“ wird bei der Kategorie der Dokumentart angemeldet
// (Dokumentkategorien → Kaufmännische Objekte), falls noch nicht geschehen.
func (m *Module) ensureReportRefObject(ctx context.Context, docType string) error {
	if docType == "" {
		return nil
	}
	resp, err := m.services.Call(ctx, "DmsDocType", "get", map[string]any{"id": docType})
	if err != nil {
		if errors.Is(err, sdk.ErrUnimplemented) || errors.Is(err, sdk.ErrUnavailable) {
			return nil // ohne DMS nichts anzumelden
		}
		if errors.Is(err, sdk.ErrNotFound) {
			return crud.Invalid("Dokumentart %s gibt es nicht", docType)
		}
		return err
	}
	var dt struct {
		Category string `json:"category"`
	}
	_ = sdk.Decode(resp.Payload, &dt)
	resp, err = m.services.Call(ctx, "DmsCategoryObject", "list", map[string]any{"query": map[string]any{"object": reportObject}})
	if err != nil {
		return err
	}
	var list struct {
		Items []map[string]any `json:"items"`
	}
	_ = sdk.Decode(resp.Payload, &list)
	if len(list.Items) > 0 || dt.Category == "" {
		return nil
	}
	_, err = m.services.Call(ctx, "DmsCategoryObject", "create", map[string]any{"data": map[string]any{
		"category": dt.Category, "object": reportObject, "label": "Meldung aus der App", "list_action": "list",
		"partner_field": "partner_id", "title_field": "subject", "can_create": false, "sort_order": 90}})
	if err != nil {
		return fmt.Errorf("Meldungen aus der App im DMS anmelden (Dokumentkategorie %s): %w", dt.Category, err)
	}
	return nil
}

type reportSettings struct {
	DocType, NotifyUser, ProcessType, ReporterRole string
}

func (m *Module) reportSettings(ctx context.Context, cc string) (reportSettings, error) {
	r, err := m.one(ctx, "SELECT COALESCE(doc_type, ''), COALESCE(notify_user, ''), COALESCE(process_type, ''), COALESCE(reporter_role, '') FROM process__report_setting WHERE company_code = ?", cc)
	if err != nil || r == nil {
		return reportSettings{}, err
	}
	return reportSettings{crud.Str(r[0]), crud.Str(r[1]), crud.Str(r[2]), crud.Str(r[3])}, nil
}

// reportIn: eine Nachricht MELDUNG (Form aller Nachrichten aus der App, siehe export).
type reportIn struct {
	CompanyCode   string `json:"company_code"`
	ObjectID      string `json:"object_id"`
	Author        string `json:"author"`
	PartnerID     string `json:"partner_id"`
	ParticipantID string `json:"participant_id"`
	DeviceNo      int    `json:"device_no"`
	Ref           string `json:"ref"`
	Erstellt      string `json:"erstellt"`
	Data          struct {
		Schritt string `json:"schritt"`
		Betreff string `json:"betreff"`
		Text    string `json:"text"`
		Ziel    string `json:"ziel"`
		Datei   *struct {
			Name   string `json:"name"`
			Typ    string `json:"typ"`
			Inhalt string `json:"inhalt"`
		} `json:"datei"`
	} `json:"data"`
}

func (m *Module) appReportAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in reportIn
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, id, ref := strings.TrimSpace(in.CompanyCode), strings.TrimSpace(in.ObjectID), strings.TrimSpace(in.Ref)
	if err := requireWrite(ctx, processObject, "note", cc); err != nil {
		return sdk.Response{}, err
	}
	if !guidRe.MatchString(id) || ref == "" {
		return sdk.Response{}, crud.Invalid("Meldung aus der App: Kennung und Nachrichten-ID nötig")
	}
	step := strings.ToUpper(strings.TrimSpace(in.Data.Schritt))
	text := strings.TrimSpace(in.Data.Text)
	switch step {
	case stepText:
		if text == "" {
			return sdk.Response{}, crud.Invalid("Meldung %s: Text fehlt", id)
		}
	case stepFile:
		if in.Data.Datei == nil || in.Data.Datei.Inhalt == "" {
			return sdk.Response{}, crud.Invalid("Meldung %s: Datei fehlt", id)
		}
	case stepRemove:
		if strings.TrimSpace(in.Data.Ziel) == "" {
			return sdk.Response{}, crud.Invalid("Meldung %s: welche Datei entfernt wird, fehlt", id)
		}
	case stepSettled:
	default:
		return sdk.Response{}, crud.Invalid("Meldung %s: Schritt %q unbekannt (TEXT, DATEI, ENTFERNEN, ERLEDIGT)", id, in.Data.Schritt)
	}
	if dup, err := m.one(ctx, "SELECT entry_no FROM process__report_entry WHERE company_code = ? AND report_id = ? AND source_ref = ?", cc, id, ref); err != nil {
		return sdk.Response{}, err
	} else if dup != nil {
		return sdk.Response{Payload: map[string]any{"entry_no": toInt(dup[0]), "duplicate": true, "message": fmt.Sprintf("Meldung: schon eingegangen (Eintrag %d)", toInt(dup[0]))}}, nil
	}
	rep, err := m.one(ctx, "SELECT COALESCE(participant_id, ''), COALESCE(process_id, ''), COALESCE(subject, ''), status FROM process__report WHERE company_code = ? AND report_id = ?", cc, id)
	if err != nil {
		return sdk.Response{}, err
	}
	if rep != nil && crud.Str(rep[0]) != strings.TrimSpace(in.ParticipantID) {
		return sdk.Response{}, crud.Invalid("Meldung %s gehört einem anderen Teilnehmer", id)
	}
	cfg, err := m.reportSettings(ctx, cc)
	if err != nil {
		return sdk.Response{}, err
	}
	subject := strings.TrimSpace(in.Data.Betreff)
	if subject == "" && rep != nil {
		subject = crud.Str(rep[2])
	}
	if subject == "" {
		subject = firstLine(text, 80)
	}
	if subject == "" {
		subject = "Meldung aus der App"
	}
	pid := ""
	if rep != nil {
		pid = crud.Str(rep[1])
	}

	// Datei ins DMS – vor der eigenen Transaktion (anderes Modul, eigene Schreibvorgänge)
	var fileName, ctype, docID string
	size := 0
	if step == stepFile {
		raw, err := decodeB64(in.Data.Datei.Inhalt)
		if err != nil {
			return sdk.Response{}, crud.Invalid("Meldung %s: Datei nicht lesbar (%v)", id, err)
		}
		if cfg.DocType == "" {
			return sdk.Response{}, fmt.Errorf("Buchungskreis %s: Dokumentart für Dateien aus der App fehlt (Einstellungen → Meldungen aus der App)", cc)
		}
		fileName = safeFileName(firstNonEmpty(in.Data.Datei.Name, "datei"))
		ctype = firstNonEmpty(strings.TrimSpace(in.Data.Datei.Typ), "application/octet-stream")
		size = len(raw)
		refs := []any{map[string]any{"object": reportObject, "key": cc + "|" + id}}
		if pid != "" {
			refs = append(refs, map[string]any{"object": processObject, "key": cc + "|" + pid})
		}
		resp, err := m.services.Call(ctx, "DmsDocument", "store", map[string]any{"company_code": cc, "content": base64.StdEncoding.EncodeToString(raw),
			"file_name": fileName, "content_type": ctype, "doc_type": cfg.DocType, "doc_date": m.deviceTime(in.Erstellt)[:10],
			"title": "Meldung: " + subject + " – " + fileName, "partner_id": nilIfEmpty(strings.TrimSpace(in.PartnerID)),
			"note": firstNonEmpty(text, "aus der App von "+firstNonEmpty(in.Author, "Teilnehmer")), "refs": refs})
		if err != nil {
			return sdk.Response{}, fmt.Errorf("Meldung %s: Ablage im DMS: %w", id, err)
		}
		var d struct {
			ID string `json:"id"`
		}
		_ = sdk.Decode(resp.Payload, &d)
		docID = d.ID
	}

	var out map[string]any
	err = m.db.InTx(ctx, nil, func(ctx context.Context) error {
		now := m.stamp()
		if rep == nil {
			if err := m.insertRow(ctx, "report", map[string]any{"company_code": cc, "report_id": id, "status": reportNew, "subject": subject,
				"author": nilIfEmpty(strings.TrimSpace(in.Author)), "partner_id": nilIfEmpty(strings.TrimSpace(in.PartnerID)),
				"participant_id": nilIfEmpty(strings.TrimSpace(in.ParticipantID)), "device_no": in.DeviceNo,
				"created_at": m.deviceTime(in.Erstellt), "received_at": now, "changed_at": now}); err != nil {
				return err
			}
			if err := m.notify(ctx, cc, cfg.NotifyUser, "", noticeAppReport, "Meldung aus der App ("+firstNonEmpty(strings.TrimSpace(in.Author), "Teilnehmer")+"): "+subject); err != nil {
				return err
			}
		} else {
			upd := "UPDATE process__report SET changed_at = ?"
			args := []any{now}
			if strings.TrimSpace(in.Data.Betreff) != "" {
				upd += ", subject = ?"
				args = append(args, subject)
			}
			notice := ""
			switch st := crud.Str(rep[3]); {
			case step == stepSettled && st == reportNew: // seit 0.24.0: der Meldende schließt selbst ab
				upd += ", status = ?, closed_at = ?, closed_by = ?, reply = NULL"
				args = append(args, reportDone, now, closedByApp)
				notice = "Hat sich erledigt"
			case step != stepSettled && (st == reportDiscarded || st == reportDone):
				upd += ", status = ?, closed_at = NULL, closed_by = NULL, reply = NULL" // Neues zu einer abgeschlossenen Meldung: wieder vorlegen
				args = append(args, reportNew)
				notice = "Neues zur Meldung"
			}
			if notice != "" {
				if err := m.notify(ctx, cc, cfg.NotifyUser, "", noticeAppReport, notice+" ("+firstNonEmpty(strings.TrimSpace(in.Author), "Teilnehmer")+"): "+subject); err != nil {
					return err
				}
			}
			if _, err := m.db.Exec(ctx, upd+" WHERE company_code = ? AND report_id = ?", append(args, cc, id)...); err != nil {
				return err
			}
		}
		no, err := m.nextReportEntry(ctx, cc, id)
		if err != nil {
			return err
		}
		if step == stepRemove {
			if t, err := m.one(ctx, "SELECT COALESCE(file_name, '') FROM process__report_entry WHERE company_code = ? AND report_id = ? AND source_ref = ?", cc, id, in.Data.Ziel); err != nil {
				return err
			} else if t != nil {
				fileName = crud.Str(t[0])
			}
		}
		if err := m.insertRow(ctx, "report_entry", map[string]any{"company_code": cc, "report_id": id, "entry_no": no, "kind": step,
			"event_at": m.deviceTime(in.Erstellt), "received_at": now, "text": nilIfEmpty(text), "file_name": nilIfEmpty(fileName),
			"content_type": nilIfEmpty(ctype), "size": size, "document_id": nilIfEmpty(docID), "target_ref": nilIfEmpty(strings.TrimSpace(in.Data.Ziel)),
			"source_ref": ref}); err != nil {
			return err
		}
		msg := fmt.Sprintf("Meldung %s: Eintrag %d", subject, no)
		if pid != "" {
			if _, err := m.reportToProcess(ctx, cc, id, pid, no, in.Author); err != nil {
				return err
			}
			msg = fmt.Sprintf("Meldung %s: Eintrag %d, im Vorgang %s", subject, no, pid)
		}
		out = map[string]any{"entry_no": no, "duplicate": false, "message": msg}
		return nil
	})
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: out}, nil
}

func (m *Module) nextReportEntry(ctx context.Context, cc, id string) (int, error) {
	r, err := m.one(ctx, "SELECT COALESCE(MAX(entry_no), 0) FROM process__report_entry WHERE company_code = ? AND report_id = ?", cc, id)
	if err != nil {
		return 0, err
	}
	return toInt(r[0]) + 1, nil
}

// reportToProcess: Einträge der Meldung (ab Nummer from, sonst alle noch nicht übernommenen)
// in den Verlauf des Vorgangs; Hinweis an die Verantwortlichen. Gibt die Anzahl zurück.
func (m *Module) reportToProcess(ctx context.Context, cc, id, pid string, only int, author string) (int, error) {
	kind, err := m.one(ctx, "SELECT code FROM process__entry_kind WHERE company_code = ? AND app_note = ? AND is_active = ? ORDER BY sort_order, code", cc, true, true)
	if err != nil {
		return 0, err
	}
	if kind == nil {
		return 0, crud.Invalid("Buchungskreis %s: keine Eintragsart „für Anmerkungen aus der App“ (Einstellungen → Arten der Verlaufseinträge)", cc)
	}
	q := "SELECT entry_no, kind, COALESCE(text, ''), COALESCE(file_name, ''), COALESCE(document_id, ''), event_at, source_ref FROM process__report_entry WHERE company_code = ? AND report_id = ? AND process_entry_no IS NULL"
	args := []any{cc, id}
	if only > 0 {
		q += " AND entry_no = ?"
		args = append(args, only)
	}
	res, err := m.db.Query(ctx, q+" ORDER BY entry_no", args...)
	if err != nil {
		return 0, err
	}
	who, err := m.one(ctx, "SELECT COALESCE(author, ''), subject FROM process__report WHERE company_code = ? AND report_id = ?", cc, id)
	if err != nil {
		return 0, err
	}
	author = firstNonEmpty(strings.TrimSpace(author), crud.Str(who[0]))
	n := 0
	for _, r := range res.Rows {
		text := crud.Str(r[2])
		switch crud.Str(r[1]) {
		case stepFile:
			text = strings.TrimSpace("Datei " + crud.Str(r[3]) + docRef(crud.Str(r[4])) + "\n" + text)
		case stepRemove:
			text = strings.TrimSpace("Datei entfernt: " + firstNonEmpty(crud.Str(r[3]), "(unbekannt)") + "\n" + text)
		case stepSettled:
			text = strings.TrimSpace("Hat sich erledigt (laut Meldendem)\n" + text)
		}
		no, err := m.nextEntryNo(ctx, cc, pid)
		if err != nil {
			return n, err
		}
		if err := m.insertRow(ctx, "entry", map[string]any{"company_code": cc, "process_id": pid, "entry_no": no, "kind": kind[0],
			"entry_at": m.stamp(), "event_at": crud.Str(r[5]), "text": text, "author": nilIfEmpty(author), "source_ref": crud.Str(r[6])}); err != nil {
			return n, err
		}
		if _, err := m.db.Exec(ctx, "UPDATE process__report_entry SET process_entry_no = ? WHERE company_code = ? AND report_id = ? AND entry_no = ?", no, cc, id, r[0]); err != nil {
			return n, err
		}
		n++
	}
	if n == 0 {
		return 0, nil
	}
	if err := m.journal(ctx, cc, pid, "ENTRY", map[string]any{"kind": kind[0], "author": author, "source": "app", "report": id}); err != nil {
		return n, err
	}
	if err := m.touch(ctx, cc, pid); err != nil {
		return n, err
	}
	row, err := m.one(ctx, "SELECT subject, COALESCE(assignee, ''), COALESCE(deputy, '') FROM process__process WHERE company_code = ? AND process_id = ?", cc, pid)
	if err != nil || row == nil {
		return n, err
	}
	if only > 0 { // später nachgereicht: ohne Zutun im Vorgang
		if err := m.markReaction(ctx, cc, pid, "Meldung aus der App ("+firstNonEmpty(author, "Teilnehmer")+")", m.stamp(), false); err != nil {
			return n, err
		}
	}
	for _, u := range uniq(crud.Str(row[1]), crud.Str(row[2])) {
		if err := m.notify(ctx, cc, u, pid, noticeAppNote, "Meldung aus der App ("+firstNonEmpty(author, "Teilnehmer")+"): "+crud.Str(row[0])); err != nil {
			return n, err
		}
	}
	return n, m.refresh(ctx, cc, pid)
}

func docRef(doc string) string {
	if doc == "" {
		return ""
	}
	return " (Dokument " + doc + ")"
}

// reportKey: Buchungskreis und Kennung aus „1000|<GUID>“; die Meldung muss es geben.
func (m *Module) reportKey(ctx context.Context, key string) (cc, id string, row []any, err error) {
	cc, id, ok := strings.Cut(key, "|")
	if !ok || cc == "" || id == "" {
		return "", "", nil, crud.Invalid("Meldung %q: erwartet Buchungskreis|Kennung", key)
	}
	row, err = m.one(ctx, "SELECT status, COALESCE(process_id, ''), subject, COALESCE(partner_id, ''), COALESCE(author, '') FROM process__report WHERE company_code = ? AND report_id = ?", cc, id)
	if err == nil && row == nil {
		err = crud.Invalid("Meldung %s gibt es nicht", id)
	}
	return cc, id, row, err
}

// reportCreateProcessAction: ProcessReport.createProcess {id, data {new_type, new_subject}} –
// Vorgang mit dem Partner des Meldenden anlegen, Beschreibung = erster Text, dann zuordnen.
func (m *Module) reportCreateProcessAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, id, row, err := m.reportKey(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, processObject, "create", cc); err != nil {
		return sdk.Response{}, err
	}
	if crud.Str(row[1]) != "" {
		return sdk.Response{}, crud.Invalid("Meldung ist schon dem Vorgang %s zugeordnet", crud.Str(row[1]))
	}
	cfg, err := m.reportSettings(ctx, cc)
	if err != nil {
		return sdk.Response{}, err
	}
	typ := firstNonEmpty(trimUpper(in.Data["new_type"]), cfg.ProcessType)
	if typ == "" {
		return sdk.Response{}, crud.Invalid("Vorgangsart fehlt")
	}
	first, err := m.one(ctx, "SELECT COALESCE(text, '') FROM process__report_entry WHERE company_code = ? AND report_id = ? AND kind = ? ORDER BY entry_no", cc, id, stepText)
	if err != nil {
		return sdk.Response{}, err
	}
	data := map[string]any{"company_code": cc, "process_type": typ,
		"subject": firstNonEmpty(strings.TrimSpace(crud.Str(in.Data["new_subject"])), crud.Str(row[2])), "partner_id": nilIfEmpty(crud.Str(row[3]))}
	if first != nil {
		data["description"] = crud.Str(first[0])
	}
	resp, err := m.set.Entity(processObject).Create(ctx, map[string]any{"data": data})
	if err != nil {
		return sdk.Response{}, err
	}
	rec, _ := resp.Payload.(crud.Record)
	pid := crud.Str(rec["process_id"])
	if pid == "" {
		if mm, ok := resp.Payload.(map[string]any); ok {
			pid = crud.Str(mm["process_id"])
		}
	}
	if pid == "" {
		return sdk.Response{}, fmt.Errorf("Vorgang angelegt, aber ohne Nummer")
	}
	n, err := m.assignReport(ctx, cc, id, pid, row, cfg)
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": fmt.Sprintf("Vorgang %s angelegt, %d Einträge im Verlauf", pid, n),
		"navigate": map[string]any{"object": processObject, "id": cc + "|" + pid}}}, nil
}

// reportAssignAction: ProcessReport.assign {id, data {assign_process}}.
func (m *Module) reportAssignAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, id, row, err := m.reportKey(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, processObject, "note", cc); err != nil {
		return sdk.Response{}, err
	}
	pid := strings.TrimSpace(crud.Str(in.Data["assign_process"]))
	if _, p, ok := strings.Cut(pid, "|"); ok {
		pid = p
	}
	if pid == "" {
		return sdk.Response{}, crud.Invalid("Vorgang fehlt")
	}
	if cur := crud.Str(row[1]); cur != "" && cur != pid {
		return sdk.Response{}, crud.Invalid("Meldung ist schon dem Vorgang %s zugeordnet", cur)
	}
	if ok, err := m.one(ctx, "SELECT 1 FROM process__process WHERE company_code = ? AND process_id = ?", cc, pid); err != nil {
		return sdk.Response{}, err
	} else if ok == nil {
		return sdk.Response{}, crud.Invalid("Vorgang %s gibt es nicht", pid)
	}
	cfg, err := m.reportSettings(ctx, cc)
	if err != nil {
		return sdk.Response{}, err
	}
	n, err := m.assignReport(ctx, cc, id, pid, row, cfg)
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": fmt.Sprintf("Meldung dem Vorgang %s zugeordnet, %d Einträge im Verlauf", pid, n)}}, nil
}

// assignReport: Dokumente bekommen den Bezug auf den Vorgang, der Partner kommt mit der Rolle
// an den Vorgang, alle Einträge in den Verlauf.
func (m *Module) assignReport(ctx context.Context, cc, id, pid string, row []any, cfg reportSettings) (int, error) {
	docs, err := m.db.Query(ctx, "SELECT document_id FROM process__report_entry WHERE company_code = ? AND report_id = ? AND document_id IS NOT NULL AND document_id <> ''", cc, id)
	if err != nil {
		return 0, err
	}
	for _, d := range docs.Rows {
		if _, err := m.services.Call(ctx, "DmsDocument", "addRef", map[string]any{"id": crud.Str(d[0]),
			"data": map[string]any{"ref_object": processObject, "ref_key": cc + "|" + pid}}); err != nil {
			return 0, fmt.Errorf("Dokument %s: Bezug auf den Vorgang: %w", crud.Str(d[0]), err)
		}
	}
	var n int
	err = m.db.InTx(ctx, nil, func(ctx context.Context) error {
		if partner := crud.Str(row[3]); partner != "" && cfg.ReporterRole != "" {
			if ok, err := m.one(ctx, "SELECT 1 FROM process__partner WHERE company_code = ? AND process_id = ? AND role_code = ? AND partner_id = ?", cc, pid, cfg.ReporterRole, partner); err != nil {
				return err
			} else if ok == nil {
				if err := m.insertRow(ctx, "partner", map[string]any{"company_code": cc, "process_id": pid, "role_code": cfg.ReporterRole,
					"partner_id": partner, "note": "Meldung aus der App"}); err != nil {
					return err
				}
			}
		}
		if _, err := m.db.Exec(ctx, "UPDATE process__report SET status = ?, process_id = ?, closed_at = NULL, closed_by = NULL, reply = NULL WHERE company_code = ? AND report_id = ?", reportAssigned, pid, cc, id); err != nil {
			return err
		}
		var err error
		n, err = m.reportToProcess(ctx, cc, id, pid, 0, crud.Str(row[4]))
		return err
	})
	return n, err
}

// reportCloseAction: ProcessReport.done / .discard {id, data {reply_text}} – Meldung ohne
// Vorgang abschließen; die Antwort geht über den Stand (appStatus) in die App.
func (m *Module) reportCloseAction(status, done string) module.HandlerFunc {
	return func(ctx context.Context, req sdk.Request) (sdk.Response, error) {
		var in recordInput
		if err := sdk.Decode(req.Payload, &in); err != nil {
			return sdk.Response{}, err
		}
		cc, id, row, err := m.reportKey(ctx, in.ID)
		if err != nil {
			return sdk.Response{}, err
		}
		if err := requireWrite(ctx, processObject, "note", cc); err != nil {
			return sdk.Response{}, err
		}
		if crud.Str(row[1]) != "" {
			return sdk.Response{}, crud.Invalid("Meldung ist dem Vorgang %s zugeordnet – dort weiterbearbeiten", crud.Str(row[1]))
		}
		if _, err := m.db.Exec(ctx, "UPDATE process__report SET status = ?, closed_at = ?, closed_by = ?, reply = ? WHERE company_code = ? AND report_id = ?",
			status, m.stamp(), nilIfEmpty(userOf(ctx)), nilIfEmpty(strings.TrimSpace(crud.Str(in.Data["reply_text"]))), cc, id); err != nil {
			return sdk.Response{}, err
		}
		return sdk.Response{Payload: map[string]any{"message": done}}, nil
	}
}

// reportFormState: Vorschlag der Vorgangsart für „Vorgang anlegen …“.
func (m *Module) reportFormState(ctx context.Context, req metamodel.FormStateRequest) (metamodel.FormState, error) {
	st := metamodel.FormState{Fields: map[string]metamodel.FieldState{}}
	if req.Mode != "action" || req.Action != "createProcess" || req.Values["new_type"] != "" {
		return st, nil
	}
	cc, _, _ := strings.Cut(req.ID, "|")
	if cfg, err := m.reportSettings(ctx, cc); err == nil && cfg.ProcessType != "" {
		v := cfg.ProcessType
		st.Fields["new_type"] = metamodel.FieldState{Value: &v}
	}
	return st, nil
}

// decorateReport: Anzahl der Einträge.
func (m *Module) decorateReport(ctx context.Context, rec crud.Record) error {
	res, err := m.db.Query(ctx, `SELECT entry_no, kind, event_at, COALESCE(text, ''), COALESCE(file_name, ''), COALESCE(content_type, ''),
		COALESCE(size, 0), COALESCE(source_ref, ''), COALESCE(target_ref, '') FROM process__report_entry
		WHERE company_code = ? AND report_id = ? ORDER BY event_at, entry_no`, rec["company_code"], rec["report_id"])
	if err != nil {
		return err
	}
	rec["entries"] = len(res.Rows)
	rec["story"] = reportStory(res.Rows)
	return nil
}

// reportStory: die Einträge als lesbarer Text (Markdown) – Zeit, Art, Text bzw. Datei.
func reportStory(rows [][]any) string {
	names := map[string]string{} // Nachricht → Dateiname (für „entfernt“)
	removed := map[string]bool{}
	for _, r := range rows {
		if crud.Str(r[1]) == stepFile {
			names[crud.Str(r[7])] = crud.Str(r[4])
		}
		if crud.Str(r[1]) == stepRemove {
			removed[crud.Str(r[8])] = true
		}
	}
	var b strings.Builder
	for _, r := range rows {
		head := "**" + localTime(crud.Str(r[2])) + "** · Eintrag " + crud.Str(r[0])
		text := strings.TrimSpace(crud.Str(r[3]))
		switch crud.Str(r[1]) {
		case stepFile:
			what := "Datei"
			if strings.HasPrefix(crud.Str(r[5]), "image/") {
				what = "Foto"
			} else if crud.Str(r[5]) == "application/pdf" {
				what = "PDF"
			}
			line := what + " „" + crud.Str(r[4]) + "“"
			if n := toInt(r[6]); n > 0 {
				line += " (" + sizeText(n) + ")"
			}
			if removed[crud.Str(r[7])] {
				line += " – später entfernt"
			}
			b.WriteString(head + " – " + line + "\n\n")
		case stepRemove:
			name := names[crud.Str(r[8])]
			b.WriteString(head + " – Datei entfernt" + map[bool]string{true: " „" + name + "“", false: ""}[name != ""] + "\n\n")
		case stepSettled:
			b.WriteString(head + " – hat sich erledigt\n\n")
		default:
			b.WriteString(head + "\n\n")
		}
		if text != "" {
			for _, l := range strings.Split(text, "\n") {
				b.WriteString("> " + l + "\n")
			}
			b.WriteString("\n")
		}
	}
	return strings.TrimSpace(b.String())
}

// localTime: RFC3339 (UTC) als „08.11.2026 12:15“ in Ortszeit.
func localTime(s string) string {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(s))
	if err != nil {
		return s
	}
	return t.In(time.Local).Format("02.01.2006 15:04")
}

// sizeText: Bytes lesbar.
func sizeText(n int) string {
	if n >= 1<<20 {
		return strings.Replace(fmt.Sprintf("%.1f MB", float64(n)/(1<<20)), ".", ",", 1)
	}
	return fmt.Sprintf("%d KB", (n+1023)/1024)
}

func firstLine(s string, max int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if r := []rune(s); len(r) > max {
		return strings.TrimSpace(string(r[:max])) + " …"
	}
	return s
}

func decodeB64(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

// safeFileName: nur der Name, ohne Pfad und Steuerzeichen.
func safeFileName(s string) string {
	s = s[strings.LastIndexAny(s, `/\`)+1:]
	s = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`<>:"|?*`, r) {
			return '_'
		}
		return r
	}, s)
	if strings.TrimSpace(s) == "" {
		return "datei"
	}
	return s
}
