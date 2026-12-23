package mail

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Briefsendungen (seit 0.25.0, Konzept questions/Briefversand_Einschreiben_Konzept.txt):
// Briefe, die per Post (Einschreiben), Bote oder persönlich hinausgehen. Je Sendung
// Versandart, Sendungsnummer, Einlieferung, Empfänger, Bezug und die versandten Dokumente
// im DMS. Solange ein Einschreiben nicht als zugestellt erfasst ist, erinnert der
// Posteingang daran, den Status bei der Post abzufragen (Dashboard, Liste „Status
// abfragen“); die Statusseite legt der Anwender als PDF ab („Statusseite ablegen …“).
// Kein automatischer Abruf. Alle Fristen und Abstände stehen im Katalog der Versandarten.

const (
	shipmentObject = "MailShipment"
	shipKindObject = "MailShipmentKind"

	shipPosted      = "POSTED"
	shipDelivered   = "DELIVERED"
	shipUndelivered = "UNDELIVERABLE"
	shipReturned    = "RETURNED"

	actShipStatus = "statusDoc"
	actShipProof  = "proofDoc"
)

var shipStatus = []metamodel.Option{
	{Value: shipPosted, Label: "eingeliefert", Tone: metamodel.ToneInfo},
	{Value: shipDelivered, Label: "zugestellt", Tone: metamodel.ToneSuccess},
	{Value: shipUndelivered, Label: "nicht zustellbar", Tone: metamodel.ToneDanger},
	{Value: shipReturned, Label: "zurück an Absender", Tone: metamodel.ToneDanger},
}

var lookupShipKind = &metamodel.Lookup{Object: shipKindObject, ValueField: "code", LabelFields: []string{"name"}}

// --- Katalog der Versandarten ------------------------------------------------------

func (m *Module) shipmentKind() *crud.Entity {
	return &crud.Entity{
		Object: shipKindObject, Customizing: true, Title: "Versandarten (Briefsendungen)", Icon: "icon-truck", Table: "mail__shipment_kind", Section: "Einstellungen",
		Keys: []string{"code"}, Order: "sort_order, code", StatusField: "is_active", TitleField: "name", Search: []string{"code", "name"},
		Fields: []crud.Field{
			{Key: "code", Label: "Schlüssel", Help: "z. B. EINWURF", Short: "Schlüssel", Type: tText, Required: true, Listable: true, Immutable: true},
			{Key: "name", Label: "Bezeichnung", Type: tText, Required: true, Listable: true},
			{Key: "track", Label: "Status abfragen", Help: "Erinnern, den Status bei der Post abzufragen, bis die Zustellung erfasst ist", Short: "Abfragen", Type: tBool, Listable: true},
			{Key: "first_days", Label: "Erste Abfrage nach", Help: "Werktage nach der Einlieferung (Montag bis Samstag)", Short: "Erste", Type: tNum, Listable: true},
			{Key: "every_days", Label: "Danach alle", Help: "Werktage bis zur nächsten Abfrage, solange nicht zugestellt", Short: "Danach", Type: tNum, Listable: true},
			{Key: "warn_days", Label: "Warnung vor Fristende", Help: "So viele Werktage vor der Frist warnt das Dashboard, wenn noch keine Zustellung erfasst ist", Short: "Warnung", Type: tNum},
			{Key: "track_url", Label: "Sendungsverfolgung", Help: "Adresse mit Platzhalter {number} für die Sendungsnummer (ohne Leerzeichen)", Short: "Link", Type: tText, Wide: true},
			{Key: "status_doc_type", Label: "Dokumentart Statusseite", Help: "Damit kommt die abgelegte Statusseite ins DMS", Short: "Dokumentart Status", Type: tText, Lookup: lookupDocType},
			{Key: "proof_doc_type", Label: "Dokumentart Nachweis", Help: "Für Umschlagfoto, Einlieferungsbeleg, Rückschein, Zeugenvermerk", Short: "Dokumentart Nachweis", Type: tText, Lookup: lookupDocType},
			{Key: "sort_order", Label: "Reihenfolge", Type: tNum},
			{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true},
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "examples", Label: "Beispiele anlegen", Icon: "icon-plus"}, Handle: m.shipKindExamplesAction},
		},
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			rec["code"] = trimUpper(rec["code"])
			if old == nil && !codeRe.MatchString(crud.Str(rec["code"])) {
				return crud.Invalid("Schlüssel %q: Großbuchstaben, Ziffern und _ (höchstens 24 Zeichen)", crud.Str(rec["code"]))
			}
			if u := strings.TrimSpace(crud.Str(rec["track_url"])); u != "" && !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
				return crud.Invalid("Sendungsverfolgung: Adresse mit https:// beginnen")
			}
			for _, k := range []string{"track_url", "status_doc_type", "proof_doc_type"} {
				rec[k] = nilIfEmpty(crud.Str(rec[k]))
			}
			rec["changed_at"], rec["changed_by"] = m.stamp(), nilIfEmpty(userOf(ctx))
			return nil
		},
	}
}

// shipKindExamples: Vorschläge, im Katalog änderbar. Die Sendungsverfolgung der Post
// läuft über die Seite von DHL (Sendungsnummer = piececode).
var shipKindExamples = []struct {
	code, name, url, statusType, proofType string
	track                                  bool
	first, every, warn                     int
}{
	{"EINWURF", "Einschreiben Einwurf", "https://www.dhl.de/de/privatkunden/pakete-empfangen/verfolgen.html?piececode={number}", "LETTER", "LETTER", true, 2, 1, 3},
	{"EINSCHREIBEN", "Einschreiben (Übergabe)", "https://www.dhl.de/de/privatkunden/pakete-empfangen/verfolgen.html?piececode={number}", "LETTER", "LETTER", true, 2, 2, 5},
	{"RUECKSCHEIN", "Einschreiben mit Rückschein", "https://www.dhl.de/de/privatkunden/pakete-empfangen/verfolgen.html?piececode={number}", "LETTER", "LETTER", true, 3, 2, 6},
	{"BRIEF", "Brief", "", "", "LETTER", false, 0, 0, 0},
	{"BOTE", "Bote", "", "", "LETTER", false, 0, 0, 0},
	{"ZEUGE", "Persönlich mit Zeuge", "", "", "LETTER", false, 0, 0, 0},
}

func (m *Module) shipKindExamplesAction(ctx context.Context, _ sdk.Request) (sdk.Response, error) {
	if ok, err := sdk.CheckAccess(ctx, shipKindObject, "create", ""); err != nil || !ok {
		return sdk.Response{}, fmt.Errorf("%w: keine Berechtigung für %s.create", sdk.ErrPermissionDenied, shipKindObject)
	}
	n := 0
	for i, e := range shipKindExamples {
		if r, err := m.one(ctx, "SELECT code FROM mail__shipment_kind WHERE code = ?", e.code); err != nil {
			return sdk.Response{}, err
		} else if r != nil {
			continue
		}
		if err := m.insertRow(ctx, "mail__shipment_kind", map[string]any{"code": e.code, "name": e.name, "track": e.track, "first_days": e.first, "every_days": e.every,
			"warn_days": e.warn, "track_url": nilIfEmpty(e.url), "status_doc_type": nilIfEmpty(e.statusType), "proof_doc_type": nilIfEmpty(e.proofType),
			"sort_order": (i + 1) * 10, "is_active": true, "changed_at": m.stamp(), "changed_by": nilIfEmpty(userOf(ctx))}); err != nil {
			return sdk.Response{}, err
		}
		n++
	}
	return sdk.Response{Payload: map[string]any{"message": fmt.Sprintf("%d Versandarten angelegt", n)}}, nil
}

type shipKind struct {
	Code, Name, URL, StatusType, ProofType string
	Track                                  bool
	First, Every, Warn                     int
}

func (m *Module) loadShipKind(ctx context.Context, code string) (*shipKind, error) {
	r, err := m.one(ctx, `SELECT code, COALESCE(name, ''), COALESCE(track_url, ''), COALESCE(status_doc_type, ''), COALESCE(proof_doc_type, ''), track,
		COALESCE(first_days, 0), COALESCE(every_days, 0), COALESCE(warn_days, 0) FROM mail__shipment_kind WHERE code = ?`, code)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, crud.Invalid("Versandart %q fehlt im Katalog (Einstellungen → Versandarten)", code)
	}
	return &shipKind{Code: crud.Str(r[0]), Name: crud.Str(r[1]), URL: crud.Str(r[2]), StatusType: crud.Str(r[3]), ProofType: crud.Str(r[4]), Track: toBool(r[5]),
		First: toInt(r[6]), Every: toInt(r[7]), Warn: toInt(r[8])}, nil
}

// trackLink: Sendungsverfolgung mit der Sendungsnummer (ohne Leerzeichen).
func (k *shipKind) trackLink(number string) string {
	n := strings.Join(strings.Fields(number), "")
	if k == nil || k.URL == "" || n == "" {
		return ""
	}
	return strings.ReplaceAll(k.URL, "{number}", url.QueryEscape(n))
}

// addWorkdays: Werktage Montag bis Samstag (Post); Feiertage zählen mit – einen
// Feiertagskalender gibt es noch nicht.
func addWorkdays(d time.Time, n int) time.Time {
	for n > 0 {
		d = d.AddDate(0, 0, 1)
		if d.Weekday() != time.Sunday {
			n--
		}
	}
	return d
}

// --- Sendung -----------------------------------------------------------------------

func (m *Module) shipment() *crud.Entity {
	return &crud.Entity{
		Object: shipmentObject, Title: "Briefsendungen", Icon: "icon-mail", Table: "mail__shipment", Section: "Posteingang",
		Keys: []string{"company_code", "ship_id"}, Order: "company_code, posted_on DESC, ship_id DESC", TitleField: "subject",
		Filters: []string{"company_code", "status", "kind", "partner_id", "contract_id", "process_id", "check_due"},
		Search:  []string{"ship_id", "tracking_no", "subject", "note"},
		ListLayout: &metamodel.ListLayout{Lead: []string{"status", "posted_on"},
			Lines:  [][]string{{"partner_id"}, {"subject"}, {"kind", "tracking_no"}, {"next_check", "deadline"}},
			Labels: []string{"kind", "tracking_no", "next_check", "deadline"}},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Immutable: true, Lookup: lookupCC},
			{Key: "ship_id", Label: "Nummer", Type: tText, ReadOnly: true, Listable: true},
			{Key: "status", Label: "Status", Type: tSel, ReadOnly: true, Listable: true, Options: shipStatus},
			{Key: "kind", Label: "Versandart", Type: tText, Required: true, Listable: true, Lookup: lookupShipKind},
			{Key: "tracking_no", Label: "Sendungsnummer", Help: "Vom Aufkleber, z. B. RZ 05 035 120 3DE; Klick öffnet die Sendungsverfolgung", Short: "Sendungsnr.", Type: tText, Listable: true},
			{Key: "posted_on", Label: "Eingeliefert am", Short: "Eingeliefert", Type: tDate, Required: true, Listable: true},
			{Key: "partner_id", Label: "Empfänger", Type: tText, Required: true, Listable: true, Lookup: lookupPartner},
			{Key: "subject", Label: "Inhalt", Help: "Worum es geht, z. B. Nebenkostenabrechnung 2025", Type: tText, Required: true, Listable: true, Wide: true},
			{Key: "contract_id", Label: "Bezug: Vertrag", Short: "Vertrag", Type: tText, Lookup: lookupContract, Group: "Bezug"},
			{Key: "process_id", Label: "Bezug: Vorgang", Short: "Vorgang", Type: tText, Lookup: lookupProcess, Group: "Bezug"},
			{Key: "doc_id", Label: "Versandtes Dokument", Help: "Die Versandfassung im DMS, am besten mit dem Foto des Umschlags als letzter Seite", Short: "Dokument", Type: tText,
				Lookup: lookupDocument, Group: "Bezug"},
			{Key: "deadline", Label: "Frist", Help: "Bis dahin muss die Sendung zugegangen sein; das Dashboard warnt vorher (Versandart)", Type: tDate, Listable: true, Group: "Frist"},
			{Key: "deadline_text", Label: "Frist für", Help: "z. B. Zugang der Abrechnung (§ 556 Abs. 3 BGB)", Type: tText, Wide: true, Group: "Frist"},
			{Key: "risk_from", Label: "Warnung ab", Help: "Ab diesem Tag meldet das Dashboard „Frist in Gefahr“, solange keine Zustellung erfasst ist", Type: tDate, ReadOnly: true, Group: "Frist"},
			{Key: "next_check", Label: "Nächste Statusabfrage", Short: "Abfrage", Type: tDate, Listable: true, Group: "Stand"},
			{Key: "last_check", Label: "Letzte Statusabfrage", Type: tDate, ReadOnly: true, Group: "Stand"},
			{Key: "delivered_on", Label: "Zugestellt am", Short: "Zugestellt", Type: tDate, ReadOnly: true, Listable: true, Group: "Stand"},
			{Key: "nachweise", Label: "Nachweise im DMS", Type: tArea, ReadOnly: true, Virtual: true, Group: "Stand"},
			{Key: "note", Label: "Notiz", Type: tArea, Wide: true},
			{Key: "check_due", Label: "Status abfragen", Type: tSel, FilterOnly: true,
				Options: []metamodel.Option{{Value: "due", Label: "fällig"}, {Value: "risk", Label: "Frist in Gefahr"}}},
			// Eingaben der Aktionen
			{Key: "ship_file", Label: "PDF bzw. Bild", Help: "Statusseite der Sendungsverfolgung: im Browser „Drucken → Als PDF speichern“", Type: metamodel.TypeFile,
				Required: true, ActionOnly: true, Binary: true},
			{Key: "ship_new_status", Label: "Status laut Post", Type: tSel, ActionOnly: true, Options: shipStatus},
			{Key: "ship_delivered_on", Label: "Zugestellt am", Help: "Laut Statusseite; nur bei „zugestellt“", Type: tDate, ActionOnly: true},
			{Key: "ship_title", Label: "Titel", Help: "Leer = Vorschlag, z. B. „Einlieferungsbeleg“ oder „Foto des Umschlags“", Type: tText, ActionOnly: true},
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: actShipStatus, Label: "Statusseite ablegen …", Icon: "icon-upload", Record: true,
				Fields: []string{"ship_file", "ship_new_status", "ship_delivered_on"}}, Handle: m.shipDocAction(true)},
			{ActionConfig: metamodel.ActionConfig{Name: actShipProof, Label: "Nachweis ablegen …", Icon: "icon-paperclip", Record: true,
				Fields: []string{"ship_file", "ship_title"}}, Handle: m.shipDocAction(false)},
			{ActionConfig: metamodel.ActionConfig{Name: "checked", Label: "Abgefragt, noch unterwegs", Icon: "icon-clock", Record: true}, Handle: m.shipCheckedAction},
		},
		FilterExpr: map[string]func(v any) (string, []any){"check_due": func(v any) (string, []any) {
			today := m.now().In(time.Local).Format(time.DateOnly)
			if crud.Str(v) == "risk" {
				return "status = ? AND risk_from IS NOT NULL AND risk_from <= ?", []any{shipPosted, today}
			}
			return "status = ? AND next_check IS NOT NULL AND next_check <= ?", []any{shipPosted, today}
		}},
		Decorate: func(ctx context.Context, rec crud.Record) error {
			k, _ := m.loadShipKind(ctx, crud.Str(rec["kind"]))
			links := map[string]any{}
			if l := k.trackLink(crud.Str(rec["tracking_no"])); l != "" {
				links["tracking_no"] = l
			}
			rec["_links"] = links
			var docs []string
			for _, id := range attachIDs(crud.Str(rec["proof_docs"])) {
				docs = append(docs, m.docLabel(ctx, id))
			}
			rec["nachweise"] = strings.Join(docs, "\n")
			if crud.Str(rec["status"]) != shipPosted {
				rec["_hidden_actions"] = []any{"checked"}
			}
			return nil
		},
		Access: access(),
		CheckRecord: func(ctx context.Context, action string, rec crud.Record) error {
			return requireWrite(ctx, shipmentObject, action, crud.Str(rec["company_code"]))
		},
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			cc := crud.Str(rec["company_code"])
			rec["kind"] = trimUpper(rec["kind"])
			k, err := m.loadShipKind(ctx, crud.Str(rec["kind"]))
			if err != nil {
				return err
			}
			rec["tracking_no"] = nilIfEmpty(strings.Join(strings.Fields(strings.ToUpper(crud.Str(rec["tracking_no"]))), " "))
			if k.Track && rec["tracking_no"] == nil {
				return crud.Invalid("%s: Sendungsnummer fehlt", k.Name)
			}
			for _, f := range []string{"process_id", "contract_id"} {
				rec[f] = nilIfEmpty(strings.TrimPrefix(strings.TrimSpace(crud.Str(rec[f])), cc+"|"))
			}
			for _, f := range []string{"doc_id", "deadline", "deadline_text", "note", "next_check"} {
				rec[f] = nilIfEmpty(crud.Str(rec[f]))
			}
			posted, err := time.ParseInLocation(time.DateOnly, crud.Str(rec["posted_on"]), time.Local)
			if err != nil {
				return crud.Invalid("Eingeliefert am: Datum fehlt")
			}
			if old == nil {
				rec["ship_id"] = m.newShipID(ctx, cc, posted.Year())
				rec["status"], rec["created_at"], rec["created_by"] = shipPosted, m.stamp(), nilIfEmpty(userOf(ctx))
			}
			// Erinnerung: erste Abfrage aus dem Katalog, wenn nicht von Hand gesetzt
			if crud.Str(rec["status"]) == shipPosted && k.Track {
				if rec["next_check"] == nil {
					rec["next_check"] = addWorkdays(posted, max(k.First, 0)).Format(time.DateOnly)
				}
			} else if crud.Str(rec["status"]) != shipPosted || !k.Track {
				rec["next_check"] = nil
			}
			rec["risk_from"] = nil
			if d, err := time.ParseInLocation(time.DateOnly, crud.Str(rec["deadline"]), time.Local); err == nil {
				rec["risk_from"] = subWorkdays(d, k.Warn).Format(time.DateOnly)
			}
			rec["changed_at"], rec["changed_by"] = m.stamp(), nilIfEmpty(userOf(ctx))
			return nil
		},
	}
}

func subWorkdays(d time.Time, n int) time.Time {
	for n > 0 {
		d = d.AddDate(0, 0, -1)
		if d.Weekday() != time.Sunday {
			n--
		}
	}
	return d
}

// newShipID: BS-JJJJ-NNNN je Buchungskreis (Jahr der Einlieferung).
func (m *Module) newShipID(ctx context.Context, cc string, year int) string {
	prefix := fmt.Sprintf("BS-%d-", year)
	n := 0
	if r, err := m.one(ctx, "SELECT MAX(ship_id) FROM mail__shipment WHERE company_code = ? AND ship_id LIKE ?", cc, prefix+"%"); err == nil && r != nil {
		fmt.Sscanf(strings.TrimPrefix(crud.Str(r[0]), prefix), "%d", &n)
	}
	return fmt.Sprintf("%s%04d", prefix, n+1)
}

type shipRow struct {
	CC, ID, Kind, Number, Partner, Contract, Process, Subject, Status, Proofs, Doc string
	Posted                                                                         time.Time
}

func (m *Module) loadShipment(ctx context.Context, id string) (*shipRow, error) {
	cc, sid, err := splitKey(id, "Briefsendung")
	if err != nil {
		return nil, err
	}
	r, err := m.one(ctx, `SELECT kind, COALESCE(tracking_no, ''), COALESCE(partner_id, ''), COALESCE(contract_id, ''), COALESCE(process_id, ''), COALESCE(subject, ''),
		status, COALESCE(proof_docs, ''), COALESCE(doc_id, ''), COALESCE(posted_on, '') FROM mail__shipment WHERE company_code = ? AND ship_id = ?`, cc, sid)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, crud.Invalid("Briefsendung %s gibt es nicht", id)
	}
	s := &shipRow{CC: cc, ID: sid, Kind: crud.Str(r[0]), Number: crud.Str(r[1]), Partner: crud.Str(r[2]), Contract: crud.Str(r[3]), Process: crud.Str(r[4]),
		Subject: crud.Str(r[5]), Status: crud.Str(r[6]), Proofs: crud.Str(r[7]), Doc: crud.Str(r[8])}
	s.Posted, _ = time.ParseInLocation(time.DateOnly, crud.Str(r[9]), time.Local)
	return s, nil
}

// nextCheck: nächste Abfrage ab heute nach dem Katalog (nil = keine mehr).
func (m *Module) nextCheck(k *shipKind, status string) any {
	if status != shipPosted || !k.Track {
		return nil
	}
	return addWorkdays(m.now().In(time.Local), max(k.Every, 1)).Format(time.DateOnly)
}

// shipCheckedAction: MailShipment.checked – abgefragt, noch nicht zugestellt (ohne PDF).
func (m *Module) shipCheckedAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	s, err := m.loadShipment(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, shipmentObject, "checked", s.CC); err != nil {
		return sdk.Response{}, err
	}
	k, err := m.loadShipKind(ctx, s.Kind)
	if err != nil {
		return sdk.Response{}, err
	}
	next := m.nextCheck(k, s.Status)
	if _, err := m.db.Exec(ctx, "UPDATE mail__shipment SET last_check = ?, next_check = ?, changed_at = ?, changed_by = ? WHERE company_code = ? AND ship_id = ?",
		m.now().In(time.Local).Format(time.DateOnly), next, m.stamp(), nilIfEmpty(userOf(ctx)), s.CC, s.ID); err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": fmt.Sprintf("%s: nächste Abfrage am %s", s.ID, germanDate(crud.Str(next)))}}, nil
}

// shipDocAction: Statusseite (status=true) bzw. Nachweis als Dokument ins DMS, Bezüge wie
// die Sendung; die Statusseite setzt den Status und beendet bzw. verschiebt die Erinnerung.
func (m *Module) shipDocAction(status bool) func(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	return func(ctx context.Context, req sdk.Request) (sdk.Response, error) {
		var in recordInput
		if err := sdk.Decode(req.Payload, &in); err != nil {
			return sdk.Response{}, err
		}
		s, err := m.loadShipment(ctx, in.ID)
		if err != nil {
			return sdk.Response{}, err
		}
		act := map[bool]string{true: actShipStatus, false: actShipProof}[status]
		if err := requireWrite(ctx, shipmentObject, act, s.CC); err != nil {
			return sdk.Response{}, err
		}
		k, err := m.loadShipKind(ctx, s.Kind)
		if err != nil {
			return sdk.Response{}, err
		}
		d := in.Data
		raw, err := base64.StdEncoding.DecodeString(crud.Str(d["ship_file"]))
		if err != nil || len(raw) == 0 {
			return sdk.Response{}, crud.Invalid("Datei fehlt")
		}
		fname := firstNonEmpty(crud.Str(d["ship_file_name"]), "nachweis.pdf")
		docType := firstNonEmpty(map[bool]string{true: k.StatusType, false: k.ProofType}[status], k.ProofType)
		if docType == "" {
			return sdk.Response{}, crud.Invalid("Versandart %s: Dokumentart für %s fehlt im Katalog", k.Code, map[bool]string{true: "die Statusseite", false: "den Nachweis"}[status])
		}
		newStatus, delivered := s.Status, ""
		title := strings.TrimSpace(crud.Str(d["ship_title"]))
		if status {
			if v := trimUpper(d["ship_new_status"]); v != "" {
				newStatus = v
			}
			if newStatus == shipDelivered {
				delivered = strings.TrimSpace(crud.Str(d["ship_delivered_on"]))
				if delivered == "" {
					return sdk.Response{}, crud.Invalid("Zugestellt am: Datum laut Statusseite fehlt")
				}
			}
			title = fmt.Sprintf("Sendungsverfolgung %s vom %s: %s", s.Number, germanDate(m.now().In(time.Local).Format(time.DateOnly)), optionLabel(shipStatus, newStatus))
		} else if title == "" {
			title = "Nachweis " + k.Name + " " + s.Number
		}
		var refs []ref
		if s.Contract != "" {
			refs = append(refs, ref{"Contract", s.CC + "|" + s.Contract, "Contract " + s.Contract})
		}
		if s.Process != "" {
			refs = append(refs, ref{"Process", s.CC + "|" + s.Process, "Process " + s.Process})
		}
		ctype := map[string]string{".pdf": "application/pdf", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png"}[strings.ToLower(path.Ext(fname))]
		if ctype == "" {
			return sdk.Response{}, crud.Invalid("%s: PDF oder Bild (JPG, PNG) erwartet", fname)
		}
		note := fmt.Sprintf("Briefsendung %s (%s, Sendungsnummer %s): %s", s.ID, k.Name, firstNonEmpty(s.Number, "–"), s.Subject)
		id, name, err := m.storeDoc(ctx, s.CC, raw, fname, ctype, docType, m.now(), title, s.Partner, note, refs)
		if err != nil {
			return sdk.Response{}, err
		}
		proofs := strings.TrimSpace(strings.Join(append(attachIDs(s.Proofs), id), "\n"))
		set := "proof_docs = ?, changed_at = ?, changed_by = ?"
		args := []any{proofs, m.stamp(), nilIfEmpty(userOf(ctx))}
		msg := "Abgelegt: " + name
		if status {
			next := m.nextCheck(k, newStatus)
			set += ", status = ?, last_check = ?, next_check = ?, delivered_on = ?"
			args = append(args, newStatus, m.now().In(time.Local).Format(time.DateOnly), next, nilIfEmpty(delivered))
			if newStatus == shipDelivered {
				msg += fmt.Sprintf(" – zugestellt am %s, Erinnerung beendet", germanDate(delivered))
			} else if next != nil {
				msg += " – nächste Abfrage am " + germanDate(crud.Str(next))
			}
		}
		args = append(args, s.CC, s.ID)
		if _, err := m.db.Exec(ctx, "UPDATE mail__shipment SET "+set+" WHERE company_code = ? AND ship_id = ?", args...); err != nil {
			return sdk.Response{}, err
		}
		return sdk.Response{Payload: map[string]any{"message": msg}}, nil
	}
}

func optionLabel(opts []metamodel.Option, v string) string {
	for _, o := range opts {
		if o.Value == v {
			return o.Label
		}
	}
	return v
}

func germanDate(s string) string {
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return t.Format("02.01.2006")
	}
	return s
}

// shipmentFigures: für das Dashboard – fällige Statusabfragen und Fristen in Gefahr je Buchungskreis.
func (m *Module) shipmentFigures(ctx context.Context) (due, risk map[string]int64, err error) {
	today := m.now().In(time.Local).Format(time.DateOnly)
	due, risk = map[string]int64{}, map[string]int64{}
	res, err := m.db.Query(ctx, `SELECT company_code,
			SUM(CASE WHEN next_check IS NOT NULL AND next_check <= ? THEN 1 ELSE 0 END),
			SUM(CASE WHEN risk_from IS NOT NULL AND risk_from <= ? THEN 1 ELSE 0 END)
		FROM mail__shipment WHERE status = ? GROUP BY 1`, today, today, shipPosted)
	if err != nil {
		return nil, nil, err
	}
	for _, r := range res.Rows {
		due[crud.Str(r[0])], risk[crud.Str(r[0])] = int64(toInt(r[1])), int64(toInt(r[2]))
	}
	return due, risk, nil
}
