package dms

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
)

// Übernahme in Form 2: eigener Workflow aus den Parametern (Text → Eingabe mit
// Bedingung, Bestätigen → Ja/Nein, Wert setzen → inaktiv mit Hinweis), wartende
// Dokumente bleiben am Schritt und bekommen ihren Ablauf; ERP: 040 → 060.
func TestMigrateLegacyWorkflow(t *testing.T) {
	e := setup(t)
	e.company()
	e.create(workflowObject, map[string]any{"code": "OLD", "name": "Alt"})
	e.create(stepObject, map[string]any{"workflow": "OLD", "step": "010", "name": "Titel", "kind": kInput, "input_type": inText, "target": "title"})
	e.create(inboxObject, map[string]any{"company_code": "2000", "code": "old", "name": "Alt", "path": e.in, "workflow": "OLD"})
	up := e.must(inboxObject, "upload", map[string]any{"id": "2000|OLD", "data": map[string]any{
		"file": base64.StdEncoding.EncodeToString(pdf("alt")), "file_name": "a.pdf"}})
	id := fmt.Sprint(up["id"])
	// Form bis 0.11.x
	for _, q := range []string{
		`UPDATE dms__workflow SET format = NULL WHERE code = 'OLD'`,
		`UPDATE dms__step SET kind = 'TEXT', input_type = NULL WHERE workflow = 'OLD'`,
		`INSERT INTO dms__step (workflow, step, name, kind, is_active) VALUES ('OLD', '020', 'Ok?', 'CONFIRM', 1), ('OLD', '030', 'Setzen', 'SET', 1)`,
		`INSERT INTO dms__step_param (workflow, step, param, locale, value, is_active) VALUES
			('OLD', '010', 'question', '', 'Titel?', 1), ('OLD', '010', 'question', 'en', 'Title?', 1),
			('OLD', '010', 'when', '', 'ref:Contract', 1), ('OLD', '020', 'question', '', 'Passt?', 1)`,
		`INSERT INTO dms__step_option (workflow, step, outcome, next_step, is_active) VALUES ('OLD', '010', 'ENTERED', '020', 1), ('OLD', '020', 'YES', '030', 1)`,
	} {
		if _, err := e.h.db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// ERP: Dokument wartete bei der früheren Bestätigung der Erkennung
	e.create(inboxObject, map[string]any{"company_code": "2000", "code": "erp", "name": "ERP", "path": e.in + "/erp", "workflow": "ERP"})
	up = e.must(inboxObject, "upload", map[string]any{"id": "2000|ERP", "data": map[string]any{
		"file": base64.StdEncoding.EncodeToString(pdf("erp")), "file_name": "e.pdf"}})
	erpID := fmt.Sprint(up["id"])
	e.h.db.Exec(`UPDATE dms__document SET wf_step = '040' WHERE id = ?`, erpID)
	e.h.db.Exec(`DELETE FROM dms__document_step`)
	e.h.db.Exec(`UPDATE dms__workflow SET format = NULL WHERE code = 'ERP'`)

	if err := e.m.migrateWorkflows(e.ctx); err != nil {
		t.Fatal(err)
	}
	steps := e.one(`SELECT GROUP_CONCAT(step || ':' || kind || ':' || COALESCE(input_type, '') || ':' || is_active, ',') FROM (SELECT * FROM dms__step WHERE workflow = 'OLD' ORDER BY step)`)
	if steps != "010:INPUT:TEXT:1,020:INPUT:YESNO:1,030:CHECK::0" {
		t.Fatalf("Schritte: %v", steps)
	}
	if q := e.one(`SELECT question FROM dms__step WHERE workflow = 'OLD' AND step = '010'`); q != "Titel?" {
		t.Errorf("Frage: %v", q)
	}
	if v := e.one(`SELECT value FROM dms__step_text WHERE workflow = 'OLD' AND step = '010' AND locale = 'en'`); v != "Title?" {
		t.Errorf("Übersetzung: %v", v)
	}
	if c := e.one(`SELECT role || ' ' || left_expr || ' ' || operator FROM dms__step_condition WHERE workflow = 'OLD' AND step = '010'`); c != "APPLIES {ref.Contract} NOT_EMPTY" {
		t.Errorf("Bedingung: %v", c)
	}
	if d := e.one(`SELECT description FROM dms__step WHERE workflow = 'OLD' AND step = '030'`); !strings.HasPrefix(fmt.Sprint(d), legacyInactiveTag) {
		t.Errorf("inaktiv: %v", d)
	}
	if f := e.one(`SELECT COUNT(*) FROM dms__workflow WHERE format = ?`, wfFormat); f != int64(3) {
		t.Errorf("Form 2: %v", f)
	}
	doc := e.must(docObject, "get", map[string]any{"id": id})
	if doc["wf_step"] != "010" || doc["wf_status"] != wfWaiting || e.one(`SELECT status FROM dms__document_step WHERE document_id = ? AND step = '010'`, id) != stepWaiting {
		t.Fatalf("wartendes Dokument: %v %v", doc["wf_step"], doc["wf_status"])
	}
	doc = e.must(docObject, "get", map[string]any{"id": erpID})
	if doc["wf_step"] != "060" || doc["wf_status"] != wfWaiting || !strings.Contains(fmt.Sprint(doc["wf_log"]), "wartet bei Schritt 060") {
		t.Fatalf("ERP: %v %v", doc["wf_step"], doc["wf_status"])
	}
	if n := e.one(`SELECT COUNT(*) FROM dms__document_step WHERE document_id = ? AND status = ?`, erpID, stepDone); n == int64(0) {
		t.Errorf("Ablauf ERP ohne erledigte Schritte")
	}
	// wiederholbar: nichts mehr zu tun
	if err := e.m.migrateWorkflows(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.one(`SELECT COUNT(*) FROM dms__step WHERE workflow = 'OLD'`); n != int64(3) {
		t.Errorf("zweiter Lauf: %v", n)
	}
}

// Probelauf: Workflow läuft für die Dokumente im Eingang, bleibt beim ersten
// Benutzerschritt ohne Vorschlag stehen, nichts wird geändert.
func TestDryRun(t *testing.T) {
	e := setup(t)
	e.company()
	e.create(inboxObject, map[string]any{"company_code": "2000", "code": "pdf", "name": "PDF", "path": e.in, "workflow": "STANDARD"})
	e.run.text = "Bescheid vom 15.02.2025"
	up := e.must(inboxObject, "upload", map[string]any{"id": "2000|PDF", "data": map[string]any{
		"file": base64.StdEncoding.EncodeToString(pdf("probe")), "file_name": "p.pdf"}})
	id := fmt.Sprint(up["id"])
	e.must(docObject, "continue", map[string]any{"id": id, "data": map[string]any{"wf_choice": "NOTICE"}})
	before := e.must(docObject, "get", map[string]any{"id": id})
	steps := e.one(`SELECT COUNT(*) FROM dms__document_step WHERE document_id = ?`, id)
	r := e.must(workflowObject, "dryRun", map[string]any{"id": "STANDARD", "data": map[string]any{}})
	msg := fmt.Sprint(r["message"])
	rows := fmt.Sprint(r["table"].(map[string]any)["rows"])
	if !strings.Contains(msg, "Probelauf STANDARD, 1 Dokumente (nichts geändert)") || !strings.Contains(msg, "Schritt 030 Dokumentart wählen wartet: kein Vorschlag") ||
		!strings.Contains(rows, "Datum im Text suchen") {
		t.Fatalf("Probelauf: %s\n%s", msg, rows)
	}
	after := e.must(docObject, "get", map[string]any{"id": id})
	for _, k := range []string{"wf_step", "wf_status", "wf_log", "doc_type", "doc_date"} {
		if fmt.Sprint(before[k]) != fmt.Sprint(after[k]) {
			t.Errorf("%s geändert: %v → %v", k, before[k], after[k])
		}
	}
	if n := e.one(`SELECT COUNT(*) FROM dms__document_step WHERE document_id = ?`, id); n != steps {
		t.Errorf("Ablauf geändert: %v → %v", steps, n)
	}
	_, err := e.call(workflowObject, "dryRun", map[string]any{"id": "ERP", "data": map[string]any{}})
	if err == nil || !strings.Contains(err.Error(), "Keine Dokumente im Eingang") {
		t.Fatalf("ohne Dokumente: %v", err)
	}
}

// TestMigrateFormat4: Workflow ERP in Form 3 bekommt Schritt 142 „Vorhandene Rechnung
// wählen“, 140 führt dorthin; geänderte Workflows bleiben, wie sie sind.
func TestMigrateFormat4(t *testing.T) {
	e := setup(t)
	if _, err := e.m.ensureWorkflow(e.ctx, erpWorkflow); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DELETE FROM dms__step_condition WHERE workflow = 'ERP' AND step = '142'`, `DELETE FROM dms__step_mapping WHERE workflow = 'ERP' AND step = '142'`,
		`DELETE FROM dms__step_text WHERE workflow = 'ERP' AND step = '142'`, `DELETE FROM dms__step_option WHERE workflow = 'ERP' AND step = '142'`,
		`DELETE FROM dms__step_param WHERE workflow = 'ERP' AND step = '142'`, `DELETE FROM dms__step WHERE workflow = 'ERP' AND step = '142'`,
		`UPDATE dms__step_option SET next_step = '145' WHERE workflow = 'ERP' AND step = '140'`, `UPDATE dms__workflow SET format = 3`} {
		if _, err := e.h.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.m.migrateWorkflows(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.one(`SELECT next_step FROM dms__step_option WHERE workflow = 'ERP' AND step = '140' AND outcome = 'SELECTED'`); n != "142" {
		t.Fatalf("140 →: %v", n)
	}
	if o := e.one(`SELECT GROUP_CONCAT(outcome || '>' || next_step, ',') FROM (SELECT * FROM dms__step_option WHERE workflow = 'ERP' AND step = '142' ORDER BY outcome)`); o != "SELECTED>155,SKIPPED>145" {
		t.Fatalf("142: %v", o)
	}
	if n := e.one(`SELECT COUNT(*) FROM dms__step_mapping WHERE workflow = 'ERP' AND step = '142' AND role = 'FILTER'`); n != int64(3) {
		t.Fatalf("Filter: %v", n)
	}
	// zweiter Lauf ändert nichts
	if err := e.m.migrateWorkflows(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.one(`SELECT COUNT(*) FROM dms__step WHERE workflow = 'ERP' AND step = '142'`); n != int64(1) {
		t.Fatalf("142 doppelt: %v", n)
	}
}

// Form 5 (0.14.0): ERP und STANDARD bekommen 025–027 Duplikat suchen, wenn 020 noch auf 030 führt.
func TestMigrateFormat5(t *testing.T) {
	e := setup(t)
	e.company()
	for _, q := range []string{
		`DELETE FROM dms__step_option WHERE step IN ('025', '026', '027')`,
		`DELETE FROM dms__step_text WHERE step IN ('025', '026', '027')`,
		`DELETE FROM dms__step WHERE step IN ('025', '026', '027')`,
		`UPDATE dms__step_option SET next_step = '030' WHERE step = '020'`,
		`UPDATE dms__workflow SET format = 4`,
	} {
		if _, err := e.h.db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// STANDARD von Hand geändert: 020 führt woandershin – bleibt
	e.h.db.Exec(`UPDATE dms__step_option SET next_step = '040' WHERE workflow = 'STANDARD' AND step = '020' AND outcome = 'FAILED'`)
	if err := e.m.migrateWorkflows(e.ctx); err != nil {
		t.Fatal(err)
	}
	if v := e.one(`SELECT GROUP_CONCAT(step || ':' || kind, ',') FROM (SELECT * FROM dms__step WHERE workflow = 'ERP' AND step IN ('025', '026', '027') ORDER BY step)`); v != "025:DUPLICATE,026:INPUT,027:ACTION" {
		t.Fatalf("ERP: %v", v)
	}
	if v := e.one(`SELECT GROUP_CONCAT(DISTINCT next_step) FROM dms__step_option WHERE workflow = 'ERP' AND step = '020'`); v != "025" {
		t.Fatalf("ERP 020: %v", v)
	}
	if v := e.one(`SELECT COUNT(*) FROM dms__step WHERE workflow = 'STANDARD' AND step = '025'`); fmt.Sprint(v) != "0" {
		t.Fatalf("STANDARD geändert, sollte bleiben: %v", v)
	}
	if v := e.one(`SELECT COUNT(*) FROM dms__workflow WHERE format <> ?`, wfFormat); fmt.Sprint(v) != "0" {
		t.Fatalf("Form: %v", v)
	}
}

// Form 6 (0.16.2): ERP bekommt 141 Titel, wenn 140 noch auf 142 führt.
func TestMigrateFormat6(t *testing.T) {
	e := setup(t)
	e.company()
	for _, q := range []string{
		`DELETE FROM dms__step_option WHERE workflow = 'ERP' AND step = '141'`,
		`DELETE FROM dms__step_text WHERE workflow = 'ERP' AND step = '141'`,
		`DELETE FROM dms__step_condition WHERE workflow = 'ERP' AND step = '141'`,
		`DELETE FROM dms__step WHERE workflow = 'ERP' AND step = '141'`,
		`UPDATE dms__step_option SET next_step = '142' WHERE workflow = 'ERP' AND step = '140'`,
		`UPDATE dms__workflow SET format = 5`,
	} {
		if _, err := e.h.db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := e.m.migrateWorkflows(e.ctx); err != nil {
		t.Fatal(err)
	}
	if v := e.one(`SELECT kind || ':' || target || ':' || if_set FROM dms__step WHERE workflow = 'ERP' AND step = '141'`); v != "INPUT:title:ASK" {
		t.Fatalf("141: %v", v)
	}
	if v := e.one(`SELECT next_step FROM dms__step_option WHERE workflow = 'ERP' AND step = '140'`); v != "141" {
		t.Fatalf("140 → %v", v)
	}
}

// TestMigrateFormat7: Schritt 142 bietet auch gebuchte Rechnungen an.
func TestMigrateFormat7(t *testing.T) {
	e := setup(t)
	e.company()
	for _, q := range []string{
		`UPDATE dms__step_mapping SET value = 'OPEN' WHERE workflow = 'ERP' AND step = '142' AND field = 'status'`,
		`UPDATE dms__step SET question = 'Gibt es die Rechnung schon? Offene Rechnungen von {partner}' WHERE workflow = 'ERP' AND step = '142'`,
		`UPDATE dms__workflow SET format = 6`,
	} {
		if _, err := e.h.db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := e.m.migrateWorkflows(e.ctx); err != nil {
		t.Fatal(err)
	}
	if v := e.one(`SELECT value FROM dms__step_mapping WHERE workflow = 'ERP' AND step = '142' AND field = 'status'`); v != invoiceStatuses {
		t.Fatalf("Filter: %v", v)
	}
	if v := e.one(`SELECT label_fields FROM dms__step WHERE workflow = 'ERP' AND step = '142'`); v != invoiceLabels {
		t.Fatalf("Anzeige: %v", v)
	}
	if v := e.one(`SELECT value FROM dms__step_text WHERE workflow = 'ERP' AND step = '142' AND text_key = 'question' AND locale = 'en'`); v != invoiceQuestion[1] {
		t.Fatalf("Frage en: %v", v)
	}
}

// TestMigrateFormat8: „Vorgang mit KI anlegen“ (120) legt auch Angebote an.
func TestMigrateFormat8(t *testing.T) {
	e := setup(t)
	e.company()
	for _, q := range []string{
		`DELETE FROM dms__step_mapping WHERE workflow = 'ERP' AND step = '120' AND (field = 'PurchaseQuote' OR field LIKE 'quote.%')`,
		`UPDATE dms__workflow SET format = 7`,
	} {
		if _, err := e.h.db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := e.m.migrateWorkflows(e.ctx); err != nil {
		t.Fatal(err)
	}
	if v := e.one(`SELECT value FROM dms__step_mapping WHERE workflow = 'ERP' AND step = '120' AND role = 'REQUEST' AND field = 'PurchaseQuote'`); v != aiPurchaseQuote {
		t.Fatalf("Anfrage: %v", v)
	}
	if v := e.one(`SELECT COUNT(*) FROM dms__step_mapping WHERE workflow = 'ERP' AND step = '120' AND field LIKE 'quote.%'`); fmt.Sprint(v) != "2" {
		t.Fatalf("Vorgaben: %v", v)
	}
	if v := e.one(`SELECT format FROM dms__workflow WHERE code = 'ERP'`); fmt.Sprint(v) != fmt.Sprint(wfFormat) {
		t.Fatalf("Form: %v", v)
	}
	// wiederholt: nichts doppelt
	if err := e.m.migrateWorkflows(e.ctx); err != nil {
		t.Fatal(err)
	}
	if v := e.one(`SELECT COUNT(*) FROM dms__step_mapping WHERE workflow = 'ERP' AND step = '120' AND field = 'PurchaseQuote'`); fmt.Sprint(v) != "1" {
		t.Fatalf("doppelt: %v", v)
	}
}

// TestMigrateFormat9: „Vorgang wählen“ in vorhandene Workflows (Form 8) einfügen –
// einmalig, Optionen führen zum neuen Schritt.
func TestMigrateFormat9(t *testing.T) {
	e := setup(t)
	e.company()
	for _, q := range []string{
		`DELETE FROM dms__step_text WHERE workflow = 'STANDARD' AND step = '028'`,
		`DELETE FROM dms__step_mapping WHERE workflow = 'STANDARD' AND step = '028'`,
		`DELETE FROM dms__step_option WHERE workflow = 'STANDARD' AND step = '028'`,
		`DELETE FROM dms__step WHERE workflow = 'STANDARD' AND step = '028'`,
		`UPDATE dms__step_option SET next_step = '030' WHERE workflow = 'STANDARD' AND next_step = '028'`,
		`UPDATE dms__workflow SET format = 8`,
	} {
		if _, err := e.h.db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := e.m.migrateWorkflows(e.ctx); err != nil {
		t.Fatal(err)
	}
	if v := e.one(`SELECT source_object FROM dms__step WHERE workflow = 'STANDARD' AND step = '028'`); v != "Process" {
		t.Fatalf("Schritt: %v", v)
	}
	if v := e.one(`SELECT COUNT(*) FROM dms__step_option WHERE workflow = 'STANDARD' AND next_step = '028'`); fmt.Sprint(v) != "3" {
		t.Fatalf("Optionen zum neuen Schritt: %v", v)
	}
	if v := e.one(`SELECT COUNT(*) FROM dms__step WHERE workflow = 'ERP' AND source_object = 'Process'`); fmt.Sprint(v) != "1" {
		t.Fatalf("ERP (schon aus der Vorlage): %v", v)
	}
	if v := e.one(`SELECT format FROM dms__workflow WHERE code = 'STANDARD'`); fmt.Sprint(v) != fmt.Sprint(wfFormat) {
		t.Fatalf("Form: %v", v)
	}
	// gelöscht und wiederholt: kommt nicht wieder
	e.h.db.Exec(`DELETE FROM dms__step_text WHERE workflow = 'STANDARD' AND step = '028'`)
	e.h.db.Exec(`DELETE FROM dms__step_mapping WHERE workflow = 'STANDARD' AND step = '028'`)
	e.h.db.Exec(`DELETE FROM dms__step_option WHERE workflow = 'STANDARD' AND step = '028'`)
	e.h.db.Exec(`DELETE FROM dms__step WHERE workflow = 'STANDARD' AND step = '028'`)
	if err := e.m.migrateWorkflows(e.ctx); err != nil {
		t.Fatal(err)
	}
	if v := e.one(`SELECT COUNT(*) FROM dms__step WHERE workflow = 'STANDARD' AND step = '028'`); fmt.Sprint(v) != "0" {
		t.Fatalf("wieder eingefügt: %v", v)
	}
}

// TestMigrateFormat10 (0.31.0): Schritte 095–098 Barauslage im Workflow ERP, Optionen
// von 080, 084, 090 führen zu 095; einmalig.
func TestMigrateFormat10(t *testing.T) {
	e := setup(t)
	e.company()
	for _, q := range []string{
		`DELETE FROM dms__step_text WHERE workflow = 'ERP' AND step IN ('095', '096', '097', '098')`,
		`DELETE FROM dms__step_mapping WHERE workflow = 'ERP' AND step IN ('095', '096', '097', '098')`,
		`DELETE FROM dms__step_condition WHERE workflow = 'ERP' AND step IN ('095', '096', '097', '098')`,
		`DELETE FROM dms__step_option WHERE workflow = 'ERP' AND step IN ('095', '096', '097', '098')`,
		`DELETE FROM dms__step WHERE workflow = 'ERP' AND step IN ('095', '096', '097', '098')`,
		`UPDATE dms__step_option SET next_step = '100' WHERE workflow = 'ERP' AND next_step = '095'`,
		`UPDATE dms__workflow SET format = 9`,
	} {
		if _, err := e.h.db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := e.m.migrateWorkflows(e.ctx); err != nil {
		t.Fatal(err)
	}
	if v := e.one(`SELECT COUNT(*) FROM dms__step WHERE workflow = 'ERP' AND step IN ('095', '096', '097', '098')`); fmt.Sprint(v) != "4" {
		t.Fatalf("Schritte: %v", v)
	}
	if v := e.one(`SELECT GROUP_CONCAT(step || outcome, ',') FROM (SELECT * FROM dms__step_option WHERE workflow = 'ERP' AND next_step = '095' ORDER BY step, outcome)`); v != "080EMPTY,080SKIPPED,084FAILED,090YES" {
		t.Fatalf("Optionen: %v", v)
	}
	if v := e.one(`SELECT format FROM dms__workflow WHERE code = 'ERP'`); fmt.Sprint(v) != fmt.Sprint(wfFormat) {
		t.Fatalf("Form: %v", v)
	}
}

// TestMigrateFormat11 (0.32.0): KI-Anfragen der Eingangsrechnung um Kunden-, Projekt- und
// Zahlungsnummer ergänzen – eigene Felder bleiben, nichts doppelt.
func TestMigrateFormat11(t *testing.T) {
	e := setup(t)
	e.company()
	e.h.aiObjects = []map[string]any{
		{"request": aiSupplierInvoice, "line_no": 1, "object": "SupplierInvoice", "fields": "supplier_reference,invoice_date,project_number"},
		{"request": aiSupplierInvoice, "line_no": 2, "object": "SupplierInvoiceItem", "fields": "item_text"},
		{"request": aiInvoiceHead, "line_no": 1, "object": "SupplierInvoice", "fields": "supplier_reference"},
	}
	if _, err := e.h.db.Exec(`UPDATE dms__workflow SET format = 10`); err != nil {
		t.Fatal(err)
	}
	if err := e.m.migrateWorkflows(e.ctx); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"supplier_reference,invoice_date,project_number,customer_number,payment_reference", "item_text",
		"supplier_reference,customer_number,project_number,payment_reference"} {
		if got := e.h.aiObjects[i]["fields"]; got != want {
			t.Errorf("%d: %v", i, got)
		}
	}
	if v := e.one(`SELECT COUNT(*) FROM dms__workflow WHERE format <> ?`, wfFormat); fmt.Sprint(v) != "0" {
		t.Fatalf("Form: %v", v)
	}
}

// TestMigrateFormat12 (0.38.2): „Vertrag bestätigen“ (075) fragt, sobald der Partner
// feststeht; leere Auswahl weiter zu 080; eigene Bedingungen bleiben unberührt.
func TestMigrateFormat12(t *testing.T) {
	e := setup(t)
	e.company()
	e.h.db.Exec(`UPDATE dms__step_condition SET left_expr = '{proposal.ref:Contract}', description = 'kein Vertrag erkannt' WHERE workflow = 'ERP' AND step = '075' AND line_no = 10`)
	e.h.db.Exec(`DELETE FROM dms__step_option WHERE workflow = 'ERP' AND step = '075' AND outcome = 'EMPTY'`)
	e.h.db.Exec(`UPDATE dms__step SET question = 'Gehört die Rechnung zu diesem Vertrag?' WHERE workflow = 'ERP' AND step = '075'`)
	e.h.db.Exec(`UPDATE dms__workflow SET format = 11`)
	if err := e.m.migrateWorkflows(e.ctx); err != nil {
		t.Fatal(err)
	}
	if v := e.one(`SELECT left_expr FROM dms__step_condition WHERE workflow = 'ERP' AND step = '075' AND line_no = 10`); v != "{doc.partner_id}" {
		t.Fatalf("Bedingung: %v", v)
	}
	if v := e.one(`SELECT next_step FROM dms__step_option WHERE workflow = 'ERP' AND step = '075' AND outcome = 'EMPTY'`); v != "080" {
		t.Fatalf("leere Auswahl: %v", v)
	}
	if v := e.one(`SELECT question FROM dms__step WHERE workflow = 'ERP' AND step = '075'`); v != q075[0] {
		t.Fatalf("Frage: %v", v)
	}
	if v := e.one(`SELECT COUNT(*) FROM dms__workflow WHERE format <> ?`, wfFormat); fmt.Sprint(v) != "0" {
		t.Fatalf("Form: %v", v)
	}
}

// TestMigrateFormat14: ERP 100/120 nennen das Objekt beim Namen; eigene Texte bleiben.
func TestMigrateFormat14(t *testing.T) {
	e := setup(t)
	e.company()
	for _, s := range []string{
		`UPDATE dms__workflow SET format = 13`,
		`UPDATE dms__step SET name = 'Kaufmännisches Objekt wählen', question = 'Zu welchem Vorgang gehört es?' WHERE workflow = 'ERP' AND step = '100'`,
		`UPDATE dms__step_option SET label = 'Vorgang anlegen' WHERE workflow = 'ERP' AND step = '100' AND outcome = 'CREATE'`,
		`UPDATE dms__step SET question = 'Eigene Frage?' WHERE workflow = 'ERP' AND step = '120'`,
	} {
		if _, err := e.h.db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.m.migrateWorkflows(e.ctx); err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]string{
		`SELECT name FROM dms__step WHERE workflow = 'ERP' AND step = '100'`:                                nameStep100,
		`SELECT question FROM dms__step WHERE workflow = 'ERP' AND step = '100'`:                            qErpObject[0],
		`SELECT label FROM dms__step_option WHERE workflow = 'ERP' AND step = '100' AND outcome = 'CREATE'`: lblNewObject,
		`SELECT question FROM dms__step WHERE workflow = 'ERP' AND step = '120'`:                            "Eigene Frage?",
		`SELECT COUNT(*) FROM dms__workflow WHERE format <> 17`:                                             "0",
	} {
		if v := e.one(q); fmt.Sprint(v) != want {
			t.Fatalf("%s: %v", q, v)
		}
	}
}

// TestMigrateFormat15: der Vertrag am Dokument ist keine feste Vorgabe der Rechnung mehr;
// die Vorgabe des Wirtschaftsplans bleibt.
func TestMigrateFormat15(t *testing.T) {
	e := setup(t)
	e.company()
	const count = `SELECT COUNT(*) FROM dms__step_mapping WHERE workflow = 'ERP' AND value = '{refid.Contract}' AND role = 'DEFAULT'`
	if v := e.one(count); fmt.Sprint(v) != "1" {
		t.Fatalf("neu angelegt: %v", v)
	}
	for _, s := range []string{
		`UPDATE dms__workflow SET format = 14`,
		`UPDATE dms__step_mapping SET field = 'invoice.framework_contract', value = '{refid.Contract}' WHERE workflow = 'ERP' AND step = '150' AND role = 'DEFAULT' AND field = 'invoice.supplier_id'`,
	} {
		if _, err := e.h.db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.m.migrateWorkflows(e.ctx); err != nil {
		t.Fatal(err)
	}
	if v := e.one(count + ` AND field = 'plan.contract_id'`); fmt.Sprint(v) != "1" || fmt.Sprint(e.one(count)) != "1" {
		t.Fatalf("Vorgaben: %v %v", v, e.one(count))
	}
	if v := e.one(`SELECT COUNT(*) FROM dms__workflow WHERE format <> ?`, wfFormat); fmt.Sprint(v) != "0" {
		t.Fatalf("Form: %v", v)
	}
}

// TestMigrateFormat16: 120 und 150 lassen das Ergebnis der KI prüfen (einmal), 142 und 150
// führen über 155 „Daten der Rechnung übernehmen“ zur Ablage.
func TestMigrateFormat16(t *testing.T) {
	e := setup(t)
	e.company()
	for _, s := range []string{
		`UPDATE dms__workflow SET format = 15`,
		`DELETE FROM dms__step_mapping WHERE workflow = 'ERP' AND role = 'REFINE'`,
		`DELETE FROM dms__step_option WHERE workflow = 'ERP' AND step = '155'`,
		`DELETE FROM dms__step WHERE workflow = 'ERP' AND step = '155'`,
		`UPDATE dms__step_option SET next_step = '160' WHERE workflow = 'ERP' AND next_step = '155'`,
	} {
		if _, err := e.h.db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		if err := e.m.migrateWorkflows(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	for q, want := range map[string]string{
		`SELECT GROUP_CONCAT(step || ' ' || value) FROM (SELECT * FROM dms__step_mapping WHERE workflow = 'ERP' AND role = 'REFINE' ORDER BY step)`: "120 SupplierInvoice.refineDraft,150 SupplierInvoice.refineDraft",
		`SELECT GROUP_CONCAT(step || outcome) FROM (SELECT * FROM dms__step_option WHERE workflow = 'ERP' AND next_step = '155' AND step < '151' ORDER BY step)`: "142SELECTED",
		`SELECT next_step FROM dms__step_option WHERE workflow = 'ERP' AND step = '150' AND outcome = 'CREATED'`:                                                "151", // Format 17
		`SELECT GROUP_CONCAT(outcome || next_step) FROM (SELECT * FROM dms__step_option WHERE workflow = 'ERP' AND step = '155' ORDER BY outcome)`:              "FAILED160,SUCCESS160",
		`SELECT COUNT(*) FROM dms__workflow WHERE format <> 17`:                                                                                                 "0",
	} {
		if v := e.one(q); fmt.Sprint(v) != want {
			t.Errorf("%s: %v", q, v)
		}
	}
}

// TestMigrateFormat17: nach 150 die Prüfung gegen den Vertrag (151–157) – nur wo frei
// und 150 noch auf 155 führt; zweimal ohne Wirkung.
func TestMigrateFormat17(t *testing.T) {
	e := setup(t)
	e.company()
	for _, s := range []string{
		`UPDATE dms__workflow SET format = 16`,
		`DELETE FROM dms__step_option WHERE workflow = 'ERP' AND step IN ('151', '152', '153', '154', '156', '157')`,
		`DELETE FROM dms__step_mapping WHERE workflow = 'ERP' AND step IN ('151', '152', '153', '154', '156', '157')`,
		`DELETE FROM dms__step_condition WHERE workflow = 'ERP' AND step IN ('151', '152', '153', '154', '156', '157')`,
		`DELETE FROM dms__step_param WHERE workflow = 'ERP' AND step IN ('151', '152', '153', '154', '156', '157')`,
		`DELETE FROM dms__step_text WHERE workflow = 'ERP' AND step IN ('151', '152', '153', '154', '156', '157')`,
		`DELETE FROM dms__step WHERE workflow = 'ERP' AND step IN ('151', '152', '153', '154', '156', '157')`,
		`UPDATE dms__step_option SET next_step = '155' WHERE workflow = 'ERP' AND step = '150' AND outcome = 'CREATED'`,
	} {
		if _, err := e.h.db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		if err := e.m.migrateWorkflows(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	for q, want := range map[string]string{
		`SELECT GROUP_CONCAT(step) FROM (SELECT step FROM dms__step WHERE workflow = 'ERP' AND step BETWEEN '151' AND '157' ORDER BY step)`:            "151,152,153,154,155,156,157",
		`SELECT next_step FROM dms__step_option WHERE workflow = 'ERP' AND step = '150' AND outcome = 'CREATED'`:                                      "151",
		`SELECT GROUP_CONCAT(outcome || next_step) FROM (SELECT * FROM dms__step_option WHERE workflow = 'ERP' AND step = '152' ORDER BY outcome)`:   "NO157,SKIPPED155,YES153",
		`SELECT COUNT(*) FROM dms__step_mapping WHERE workflow = 'ERP' AND step = '151' AND role = 'RESULT'`:                                          "2",
		`SELECT COUNT(*) FROM dms__workflow WHERE format <> 17`:                                                                                       "0",
	} {
		if v := e.one(q); fmt.Sprint(v) != want {
			t.Errorf("%s: %v", q, v)
		}
	}
}
