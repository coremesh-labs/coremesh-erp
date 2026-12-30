package bank

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

const testIBAN = "DE89370400440532013000"

// csvFile: Aufbau wie der CSV-Export der Commerzbank (neuester Umsatz zuerst) – erfundene Daten.
func csvFile(rows ...string) string {
	return "\ufeffBuchungstag;Wertstellung;Umsatzart;Buchungstext;Betrag;Währung;IBAN Kontoinhaber;Kategorie;Sender;Empfänger;Verwendungszweck\r\n" +
		strings.Join(rows, "\r\n")
}

func row(date, typ, text, amount, sender, receiver, purpose string) string {
	return strings.Join([]string{date, date, typ, text, amount, "EUR", testIBAN, "", sender, receiver, purpose}, ";")
}

var february = csvFile(
	row("10.02.2026", "Zinsen/Entgelte", "Kontoführung", "-9,90", "", "", "Entgelt Februar"),
	row("05.02.2026", "Überweisung", "Stadtwerke Musterstadt IBAN: DE02120300000000202051 End-to-End-Ref.: E2E-77", "-80", "", "Stadtwerke Musterstadt", "Rechnung RE-4711"),
	row("03.02.2026", "Dauerauftrag", "Max Beispiel End-to-End-Ref.: NOTPROVIDED", "200", "Max Beispiel", "", "Nebenkosten Februar"),
	row("01.02.2026", "Überweisung", "Anna Muster End-to-End-Ref.: A1", "800", "Anna Muster", "", "Miete MV-2026-0001 Februar"),
	row("01.02.2026", "Überweisung", "Anna Muster End-to-End-Ref.: A1", "800", "Anna Muster", "", "Miete MV-2026-0001 Februar"),
)

func (e *env) txn(no int) map[string]any {
	e.t.Helper()
	return e.must(txnObject, "get", map[string]any{"id": "1000|GIRO|" + string(rune('0'+no))})
}

func TestBankImportMatchPost(t *testing.T) {
	e := setup(t)
	if r := e.must(setupObject, "setupCompany", map[string]any{"company": 1000}); r["formats"] != 3 {
		t.Fatalf("Einrichtung: %v", r)
	}
	expect(t, e.try(accountObject, map[string]any{"company_code": "1000", "account_id": "x", "designation": "x", "iban": "DE89370400440532013001",
		"currency": "EUR", "gl_account": "1800"}), sdk.ErrInvalidArgument, "IBAN mit falscher Prüfziffer")
	a := e.create(accountObject, map[string]any{"company_code": "1000", "account_id": "giro", "designation": "Girokonto", "iban": "de89 3704 0044 0532 0130 00",
		"currency": "EUR", "gl_account": "1800", "format": "coba"})
	if a["account_id"] != "GIRO" || a["iban"] != testIBAN || a["gl_account"] != "1800" || a["document_type_in"] != "DZ" {
		t.Fatalf("Bankkonto: %v", a)
	}
	id := map[string]any{"id": "1000|GIRO"}
	other := strings.ReplaceAll(february, testIBAN, "DE02120300000000202051")
	_, err := e.call(accountObject, "importFile", map[string]any{"id": "1000|GIRO", "data": map[string]any{"file": other}})
	expect(t, err, sdk.ErrInvalidArgument, "Datei eines anderen Kontos")

	r := e.must(accountObject, "importFile", map[string]any{"id": "1000|GIRO", "data": map[string]any{"file": february, "file_name": "feb.csv"}})
	if r["rows_new"] != 5 || !strings.Contains(r["message"].(string), "3 zugeordnet, 1 Vorschläge, 1 offen") {
		t.Fatalf("Einlesen: %v", r)
	}
	// Reihenfolge der Zahlungen: ältester zuerst; zwei gleiche Mieten am selben Tag bleiben zwei Umsätze
	want := []struct{ date, amount, status, source, target string }{
		{"2026-02-01", "800.00", stMatched, "REFERENCE", "MV-2026-0001"},
		{"2026-02-01", "800.00", stMatched, "REFERENCE", "MV-2026-0001"},
		{"2026-02-03", "200.00", stProposed, "NAME", "MV-2026-0001"}, // Mitmieter des Vertrags
		{"2026-02-05", "-80.00", stMatched, "INVOICE", ""},
		{"2026-02-10", "-9.90", stOpen, "", ""},
	}
	for i, w := range want {
		x := e.txn(i + 1)
		if x["booking_date"] != w.date || x["amount"] != w.amount || x["status"] != w.status || str(x["match_source"]) != w.source || str(x["contract_id"]) != w.target {
			t.Errorf("Umsatz %d: %v", i+1, x)
		}
	}
	if x := e.txn(4); x["invoice_id"] != "ER-2026-00001" || x["counterparty_iban"] != "DE02120300000000202051" || x["end_to_end_ref"] != "E2E-77" {
		t.Errorf("Rechnung/IBAN/Referenz: %v", x)
	}
	if r := e.must(accountObject, "importFile", map[string]any{"id": "1000|GIRO", "data": map[string]any{"file": february}}); r["rows_new"] != 0 || r["rows_duplicate"] != 5 {
		t.Fatalf("doppelt eingelesen: %v", r)
	}

	// Buchen hält am Vorschlag an
	r = e.must(accountObject, "post", id)
	if r["posted"] != 2 || !strings.Contains(r["message"].(string), "angehalten bei Umsatz 3") {
		t.Fatalf("Buchen 1: %v", r)
	}
	d := e.h.drafts[0]
	if d["document_type"] != "DZ" || d["posting_date"] != "2026-02-01" || d["reference"] != "A1" {
		t.Fatalf("Beleg: %v", d)
	}
	lines := e.h.items["D1"]
	if lines[0]["account_number"] != "1800" || lines[0]["shkzg"] != "S" || lines[1]["account_number"] != "1200" || lines[1]["shkzg"] != "H" ||
		lines[1]["sd_customer_id"] != "P1" || lines[1]["rent_contract_id"] != "MV-2026-0001" || lines[1]["amount"] != "800.00" {
		t.Fatalf("Positionen: %v", lines)
	}
	if x := e.txn(1); x["status"] != stPosted || x["document_number"] != "150000001" || !strings.Contains(str(x["posting_trace"]), "S 1800 800.00 / H 1200") {
		t.Fatalf("Vermerk: %v", x)
	}
	_, err = e.call(txnObject, "reset", map[string]any{"id": "1000|GIRO|1"})
	expect(t, err, sdk.ErrInvalidArgument, "gebuchter Umsatz")

	// seit 0.12.2: ignoriert lässt sich zurücknehmen (nur „Zuordnung aufheben“ sichtbar)
	e.must(txnObject, "ignore", map[string]any{"id": "1000|GIRO|5"})
	if x := e.txn(5); x["status"] != stIgnored || x["_locked"] == true || !strings.Contains(fmt.Sprint(x["_hidden_actions"]), "assign") ||
		strings.Contains(fmt.Sprint(x["_hidden_actions"]), "reset") {
		t.Fatalf("ignoriert: %v", x)
	}
	e.must(txnObject, "reset", map[string]any{"id": "1000|GIRO|5"})
	if x := e.txn(5); x["status"] != stOpen {
		t.Fatalf("wieder offen: %v", x)
	}

	acc := e.must(txnObject, "accept", map[string]any{"id": "1000|GIRO|3"})
	if x := e.txn(3); x["status"] != stMatched || x["partner_id"] != "P1" || x["role_code"] != "TENANT" || x["match_source"] != "MANUAL" {
		t.Fatalf("übernommen: %v", x)
	}
	if !strings.Contains(str(acc["message"]), "Regel") {
		t.Fatalf("Übernehmen schlägt eine Regel vor: %v", acc)
	}
	// ein neuer Lauf bewertet den übernommenen Umsatz nicht neu
	e.must(accountObject, "match", id)
	if x := e.txn(3); x["status"] != stMatched || x["match_source"] != "MANUAL" {
		t.Fatalf("nach erneutem Zuordnen: %v", x)
	}
	_, err = e.call(txnObject, "assign", map[string]any{"id": "1000|GIRO|5", "data": map[string]any{"target_type": "ACCOUNT", "gl_account": "9999"}})
	expect(t, err, sdk.ErrInvalidArgument, "unbekanntes Sachkonto")
	if r := e.must(txnObject, "assign", map[string]any{"id": "1000|GIRO|5", "data": map[string]any{"target_type": "ACCOUNT", "gl_account": "6855"}}); r["rule_no"] != int64(0) {
		t.Fatalf("Entgelt ohne Gegenseite lernt keine Regel: %v", r)
	}
	if r = e.must(accountObject, "post", id); r["posted"] != 3 {
		t.Fatalf("Buchen 2: %v", r)
	}
	if d := e.h.drafts[3]; d["document_type"] != "KZ" {
		t.Fatalf("Zahlungsausgang: %v", d)
	}
	if l := e.h.items["D4"]; l[0]["shkzg"] != "H" || l[1]["account_number"] != "2900" || l[1]["shkzg"] != "S" || l[1]["supplier_id"] != "P3" ||
		l[1]["rent_contract_id"] != "RV-2026-0001" {
		t.Fatalf("Rechnung bezahlt (mit Vertrag der Rechnung): %v", l)
	}
	// Migration 0.7.0: Vertrag an gebuchten Umsätzen nachtragen (Rechnung → ihr Vertrag), einmal;
	// beim ersten Aufruf des Plugins lief sie schon (noch ohne Umsätze)
	e.h.db.Exec(`DELETE FROM bank__migration`)
	if err := e.m.migrateContracts(e.ctx); err != nil {
		t.Fatal(err)
	}
	// Die Attrappe liefert jede Belegnummer in 2026 (gebucht 03.02.) und 2025: das
	// Buchungsdatum des Umsatzes entscheidet; ohne Treffer bleibt der Beleg unberührt.
	if got := strings.Join(e.h.added, ";"); got != "1000|2026|150000003 MV-2026-0001" {
		t.Fatalf("nachgetragen: %v", e.h.added)
	}
	// 0.9.1: dieselben Umsätze korrigieren einen nachgetragenen abweichenden Vertrag
	if got := strings.Join(e.h.fixed, ";"); got != "1000|2026|150000003 MV-2026-0001" {
		t.Fatalf("korrigiert: %v", e.h.fixed)
	}
	n, nf := len(e.h.added), len(e.h.fixed)
	if err := e.m.migrateContracts(e.ctx); err != nil || len(e.h.added) != n || len(e.h.fixed) != nf {
		t.Fatalf("zweiter Lauf: %v %v", err, e.h.added)
	}
	if d, l := e.h.drafts[4], e.h.items["D5"]; d["document_type"] != "SA" || l[1]["account_number"] != "6855" || l[1]["shkzg"] != "S" || l[1]["sd_customer_id"] != nil {
		t.Fatalf("Entgelt: %v %v", d, l)
	}

	// Buchung stornieren: Beleg storniert, Umsatz wieder zugeordnet; Sachkonto mit Vertragsbezug
	_, err = e.call(txnObject, "unpost", map[string]any{"id": "1000|GIRO|3"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.call(txnObject, "unpost", map[string]any{"id": "1000|GIRO|3"})
	expect(t, err, sdk.ErrInvalidArgument, "nicht mehr gebucht")
	if x := e.txn(3); x["status"] != stMatched || x["document_number"] != nil || !strings.Contains(str(x["posting_trace"]), "storniert durch Beleg 190000001") {
		t.Fatalf("storniert: %v", x)
	}
	if len(e.h.reversed) != 1 || !strings.HasPrefix(e.h.reversed[0], "1000|2026|15000000") {
		t.Fatalf("Storno im Hauptbuch: %v", e.h.reversed)
	}
	_, err = e.call(txnObject, "assign", map[string]any{"id": "1000|GIRO|3", "data": map[string]any{"target_type": "ACCOUNT", "gl_account": "6855", "contract_id": "GIBTSNICHT"}})
	expect(t, err, sdk.ErrInvalidArgument, "unbekannter Bezugsvertrag")
	e.must(txnObject, "assign", map[string]any{"id": "1000|GIRO|3", "data": map[string]any{"target_type": "ACCOUNT", "gl_account": "1200", "contract_id": "MV-2026-0001"}})
	if r = e.must(accountObject, "post", id); r["posted"] != 1 {
		t.Fatalf("neu gebucht: %v", r)
	}
	if l := e.h.items[fmt.Sprintf("D%d", len(e.h.drafts))]; l[1]["account_number"] != "1200" || l[1]["rent_contract_id"] != "MV-2026-0001" || l[0]["rent_contract_id"] != nil {
		t.Fatalf("Sachkonto mit Vertragsbezug: %v", l)
	}

	// Lernen: von Hand zugeordnet → Regelvorschlag; erst bestätigt ordnet sie zu
	march := csvFile(row("12.02.2026", "Lastschrift", "Abschlag", "-45", "", "Stadtwerke Musterstadt", "Abschlag Strom"))
	r = e.must(accountObject, "importFile", map[string]any{"id": "1000|GIRO", "data": map[string]any{"file": march}})
	if x := e.txn(6); x["status"] != stProposed || x["partner_id"] != "P3" || x["match_source"] != "NAME" {
		t.Fatalf("Name: %v", x)
	}
	a6 := e.must(txnObject, "assign", map[string]any{"id": "1000|GIRO|6", "data": map[string]any{"target_type": "PARTNER", "partner_id": "P3"}})
	no := a6["rule_no"].(int64)
	rule := e.must(ruleObject, "get", map[string]any{"id": "1000|" + str(no)})
	if rule["status"] != ruleProposed || rule["counterparty_name"] != "stadtwerke musterstadt" || rule["direction"] != "OUT" || rule["role_code"] != "CREDITOR" {
		t.Fatalf("gelernte Regel: %v", rule)
	}
	april := csvFile(row("12.03.2026", "Lastschrift", "Abschlag", "-45", "", "Stadtwerke Musterstadt", "Abschlag Strom"))
	e.must(accountObject, "importFile", map[string]any{"id": "1000|GIRO", "data": map[string]any{"file": april}})
	// seit 0.8.0: der Regelvorschlag ordnet als Vorschlag zu (vor der Namenssuche)
	if x := e.txn(7); x["status"] != stProposed || x["match_source"] != "RULE" || toInt(x["rule_no"]) != no {
		t.Fatalf("Regelvorschlag: %v", x)
	}
	e.must(ruleObject, "confirm", map[string]any{"id": "1000|" + str(no)})
	e.must(accountObject, "match", id)
	if x := e.txn(7); x["status"] != stMatched || x["match_source"] != "RULE" || toInt(x["rule_no"]) != no {
		t.Fatalf("bestätigte Regel: %v", x)
	}
	if r := e.must(ruleObject, "get", map[string]any{"id": "1000|" + str(no)}); toInt(r["hits"]) != 1 {
		t.Fatalf("Treffer: %v", r)
	}
	expect(t, e.try(ruleObject, map[string]any{"company_code": "1000", "target_type": "ACCOUNT", "gl_account": "6855"}),
		sdk.ErrInvalidArgument, "Regel ohne Bedingung")
	if r := e.create(ruleObject, map[string]any{"company_code": "1000", "purpose_contains": "Entgelt", "target_type": "ACCOUNT", "gl_account": "6855"}); r["status"] != ruleConfirmed {
		t.Fatalf("von Hand angelegte Regel: %v", r)
	}
}

func TestImportFormat(t *testing.T) {
	e := setup(t)
	e.create(formatObject, map[string]any{"company_code": "1000", "code": "simple", "name": "Einfach", "delimiter": ",", "decimal_separator": ".",
		"date_format": "YYYY-MM-DD", "debit_values": "D"})
	expect(t, e.try(columnObject, map[string]any{"company_code": "1000", "format": "SIMPLE", "target": "purpose", "source": "3", "transform": "EXTRACT",
		"pattern": "Ref"}), sdk.ErrInvalidArgument, "Auszug ohne Gruppe")
	for _, c := range []map[string]any{
		{"target": "booking_date", "source": "Date"}, {"target": "amount", "source": "Amount"}, {"target": "debit_credit", "source": "DC"},
		{"target": "counterparty_name", "source": "Name", "transform": "UPPER"},
	} {
		c["company_code"], c["format"] = "1000", "SIMPLE"
		e.create(columnObject, c)
	}
	f, err := e.m.loadFormat(e.ctx, "1000", "SIMPLE")
	if err != nil {
		t.Fatal(err)
	}
	rows, errs, err := f.parse("Date,Amount,DC,Name\n2026-03-02,\"1,250.50\",D,max beispiel\n2026-03-01,10,C,x\n2026-13-01,1,C,y\n", 2)
	if err != nil || len(errs) != 1 || !strings.Contains(errs[0], "Zeile 4") {
		t.Fatalf("Fehler: %v %v", err, errs)
	}
	if len(rows) != 2 || rows[0].BookingDate != "2026-03-01" || rows[1].Amount != -125050 || rows[1].Fields["counterparty_name"] != "MAX BEISPIEL" {
		t.Fatalf("Zeilen: %+v", rows)
	}
	if _, _, err := f.parse("Datum,Betrag\n", 2); err == nil {
		t.Fatal("fehlende Spalte nicht gemeldet")
	}
}

func str(v any) string {
	if v == nil {
		return ""
	}
	switch n := v.(type) {
	case float64:
		return strings.TrimSuffix(strings.TrimRight(strings.TrimRight(sprintf(n), "0"), "."), ".")
	case int64:
		return sprintf(n)
	}
	return sprintf(v)
}

// TestImportCommandRows: Die Konsole schickt eine .csv als Zeilen (Spaltenname → Wert).
func TestImportCommandRows(t *testing.T) {
	e := setup(t)
	e.must(setupObject, "setupCompany", map[string]any{"company": "1000"})
	e.create(accountObject, map[string]any{"company_code": "1000", "account_id": "GIRO", "designation": "Girokonto", "iban": testIBAN,
		"currency": "EUR", "gl_account": "1800", "format": "COBA"})
	rows := []any{map[string]any{"Buchungstag": "01.02.2026", "Wertstellung": "01.02.2026", "Umsatzart": "Überweisung", "Buchungstext": "x; y",
		"Betrag": "1.250,50", "Währung": "EUR", "IBAN Kontoinhaber": testIBAN, "Kategorie": "", "Sender": "Anna Muster", "Empfänger": "",
		"Verwendungszweck": "Miete"}}
	r := e.must(importSvc, "import", map[string]any{"company": 1000, "account": "giro", "file": rows})
	if r["rows_new"] != 1 {
		t.Fatalf("Einlesen: %v", r)
	}
	if x := e.txn(1); x["amount"] != "1250.50" || x["booking_text"] != "x; y" || x["counterparty_name"] != "Anna Muster" {
		t.Fatalf("Umsatz: %v", x)
	}
}

// TestCostObject (0.6.0): Objekt als Kostenträger an Regel und Umsatz, beim Buchen
// auf der Gegenzeile (Feldstatus „eines davon Pflicht“ zählt als erlaubt).
func TestCostObject(t *testing.T) {
	e := setup(t)
	e.must(setupObject, "setupCompany", map[string]any{"company": "1000"})
	e.create(accountObject, map[string]any{"company_code": "1000", "account_id": "GIRO", "designation": "Girokonto", "iban": testIBAN,
		"currency": "EUR", "gl_account": "1800", "format": "COBA"})
	expect(t, e.try(ruleObject, map[string]any{"company_code": "1000", "purpose_contains": "Blumen", "target_type": "ACCOUNT", "gl_account": "5600",
		"asset_id": "GIBTSNICHT"}), sdk.ErrInvalidArgument, "unbekanntes Objekt")
	e.create(ruleObject, map[string]any{"company_code": "1000", "purpose_contains": "Blumen", "target_type": "ACCOUNT", "gl_account": "5600", "asset_id": "AL001"})
	e.must(accountObject, "importFile", map[string]any{"id": "1000|GIRO", "data": map[string]any{"file": csvFile(row("03.03.2026", "Lastschrift", "Blumen Gretchen", "-30", "", "Blumen Gretchen", "Strauß"))}})
	if x := e.txn(1); x["status"] != stMatched || x["asset_id"] != "AL001" {
		t.Fatalf("Regel mit Objekt: %v", x)
	}
	if r := e.must(accountObject, "post", map[string]any{"id": "1000|GIRO"}); r["posted"] != 1 {
		t.Fatalf("gebucht: %v", r)
	}
	if l := e.h.items[fmt.Sprintf("D%d", len(e.h.drafts))]; l[1]["account_number"] != "5600" || l[1]["asset_id"] != "AL001" || l[0]["asset_id"] != nil {
		t.Fatalf("Kostenträger auf der Gegenzeile: %v", l)
	}
}

// TestReplaceAccount (0.5.2): ein inaktiviertes Bankkonto gibt seine IBAN frei,
// das Konto lässt sich unter neuer Kennung ersetzen.
func TestReplaceAccount(t *testing.T) {
	e := setup(t)
	acc := map[string]any{"company_code": "1000", "account_id": "GIRO", "designation": "Girokonto", "iban": testIBAN, "currency": "EUR", "gl_account": "1800"}
	e.create(accountObject, acc)
	acc["account_id"] = "CB0532013000"
	expect(t, e.try(accountObject, acc), sdk.ErrInvalidArgument, "IBAN eines aktiven Kontos")
	e.must(accountObject, "deactivate", map[string]any{"id": "1000|GIRO"})
	if a := e.create(accountObject, acc); a["account_id"] != "CB0532013000" {
		t.Fatalf("Ersatzkonto: %v", a)
	}
	// 0.13.2: das stillgelegte Konto lässt sich trotzdem umbenennen
	r := e.must(accountObject, "update", map[string]any{"id": "1000|GIRO", "data": map[string]any{"designation": "Girokonto (alt)"}})
	if r["designation"] != "Girokonto (alt)" {
		t.Fatalf("Umbenennen: %v", r)
	}
}

func TestFindIBAN(t *testing.T) {
	for text, want := range map[string]string{
		"Stadtwerke IBAN: DE02120300000000202051 End-to-End-Ref.: X": "DE02120300000000202051",
		"Ref DE02 1203 0000 0000 2020 51 Miete":                      "DE02120300000000202051",
		"End-to-End-Ref.: DE12345678901234":                          "", // zu kurz für DE
		"NL91ABNA0417164300 Zahlung":                                 "NL91ABNA0417164300",
	} {
		if got := findIBAN(text); got != want {
			t.Errorf("%q: %q, erwartet %q", text, got, want)
		}
	}
}

// TestRefundToTenant: Auszahlung an einen Mieter ist eine Debitorenzahlung (DZ).
func TestRefundToTenant(t *testing.T) {
	e := setup(t)
	e.must(setupObject, "setupCompany", map[string]any{"company": "1000"})
	e.create(accountObject, map[string]any{"company_code": "1000", "account_id": "GIRO", "designation": "Girokonto", "iban": testIBAN,
		"currency": "EUR", "gl_account": "1800", "format": "COBA"})
	e.must(accountObject, "importFile", map[string]any{"id": "1000|GIRO", "data": map[string]any{
		"file": csvFile(row("02.03.2026", "Überweisung", "Rückzahlung", "-50", "", "Anna Muster", "Guthaben MV-2026-0001"))}})
	if r := e.must(accountObject, "post", map[string]any{"id": "1000|GIRO"}); r["posted"] != 1 {
		t.Fatalf("Buchen: %v", r)
	}
	if d, l := e.h.drafts[0], e.h.items["D1"]; d["document_type"] != "DZ" || l[1]["shkzg"] != "S" || l[1]["sd_customer_id"] != "P1" {
		t.Fatalf("Rückzahlung: %v %v", d, l)
	}
}

// TestIBANDirection: Auszahlung an die IBAN eines Mieters ist nur ein Vorschlag.
func TestIBANDirection(t *testing.T) {
	e := setup(t)
	e.must(setupObject, "setupCompany", map[string]any{"company": "1000"})
	e.create(accountObject, map[string]any{"company_code": "1000", "account_id": "GIRO", "designation": "Girokonto", "iban": testIBAN,
		"currency": "EUR", "gl_account": "1800", "format": "COBA"})
	testRoles["P9"] = "TENANT"
	testPartners = append(testPartners, map[string]any{"id": "P9", "name1": "Neun", "name2": ""})
	t.Cleanup(func() { delete(testRoles, "P9"); testPartners = testPartners[:len(testPartners)-1] })
	e.h.bankIBAN = "DE75512108001245126199"
	e.must(accountObject, "importFile", map[string]any{"id": "1000|GIRO", "data": map[string]any{"file": csvFile(
		row("02.03.2026", "Überweisung", "IBAN DE75512108001245126199", "-30", "", "Irgendwer", "Auslage"),
		row("01.03.2026", "Überweisung", "IBAN DE75512108001245126199", "30", "Irgendwer", "", "Miete"))}})
	if x := e.txn(1); x["status"] != stMatched || x["match_source"] != "IBAN" {
		t.Fatalf("Eingang vom Mieter: %v", x)
	}
	if x := e.txn(2); x["status"] != stProposed || !strings.Contains(str(x["match_note"]), "Richtung") {
		t.Fatalf("Auszahlung an Mieter: %v", x)
	}
}

// TestOpenOnlyFilter: „Nur offene“ blendet zugeordnete, gebuchte und ignorierte Umsätze aus.
func TestOpenOnlyFilter(t *testing.T) {
	e := setup(t)
	e.must(setupObject, "setupCompany", map[string]any{"company": 1000})
	e.create(accountObject, map[string]any{"company_code": "1000", "account_id": "giro", "designation": "Girokonto", "iban": testIBAN,
		"currency": "EUR", "gl_account": "1800", "format": "coba"})
	e.must(importSvc, "import", map[string]any{"company": 1000, "account": "giro", "file": february})
	for no, st := range map[int]string{2: stProposed, 3: stMatched, 4: stIgnored} {
		if _, err := e.h.db.Exec("UPDATE bank__transaction SET status = ? WHERE txn_no = ?", st, no); err != nil {
			t.Fatal(err)
		}
	}
	count := func(q map[string]any) int {
		t.Helper()
		return len(e.must(txnObject, "list", map[string]any{"query": q})["items"].([]any))
	}
	var want int
	if err := e.h.db.QueryRow("SELECT COUNT(*) FROM bank__transaction WHERE status IN (?, ?)", stOpen, stProposed).Scan(&want); err != nil {
		t.Fatal(err)
	}
	all, open := count(map[string]any{"company_code": "1000"}), count(map[string]any{"company_code": "1000", "open_only": "true"})
	if open != want || want == 0 || all-open < 2 {
		t.Fatalf("alle %d, nur offene %d", all, open)
	}
	if n := count(map[string]any{"company_code": "1000", "open_only": "false"}); n != all {
		t.Fatalf("Schalter aus: %d", n)
	}
}

// TestProposedRuleContract (0.8.0): Mieter mit zwei laufenden Verträgen (Miete und
// Kaution) – die Namenssuche fände nur den Partner; der Regelvorschlag auf den
// Mietvertrag ordnet als Vorschlag zum Vertrag zu, von Hand geändert gilt er sicher.
func TestProposedRuleContract(t *testing.T) {
	saved := testContracts
	testContracts = append(append([]any{}, saved...), map[string]any{"contract_id": "MV-2026-0009", "partner_id": "P1", "contract_type": "MV",
		"status": "ACTIVE", "valid_from": "2026-01-01", "valid_to": "9999-12-31"})
	defer func() { testContracts = saved }()
	e := setup(t)
	e.must(setupObject, "setupCompany", map[string]any{"company": "1000"})
	e.create(accountObject, map[string]any{"company_code": "1000", "account_id": "GIRO", "designation": "Girokonto", "iban": testIBAN,
		"currency": "EUR", "gl_account": "1800", "format": "COBA"})
	rows := []any{map[string]any{"Buchungstag": "01.02.2026", "Wertstellung": "01.02.2026", "Umsatzart": "Überweisung", "Buchungstext": "",
		"Betrag": "950,00", "Währung": "EUR", "IBAN Kontoinhaber": testIBAN, "Kategorie": "", "Sender": "Anna Muster", "Empfänger": "",
		"Verwendungszweck": "BG WG01"}}
	e.must(importSvc, "import", map[string]any{"company": 1000, "account": "giro", "file": rows})
	if x := e.txn(1); x["target_type"] != tgPartner || x["match_source"] != "NAME" {
		t.Fatalf("ohne Regel nur der Partner: %v", x)
	}
	for _, q := range []string{
		`INSERT INTO bank__rule (company_code, rule_no, account_id, status, direction, counterparty_name, target_type, contract_id, partner_id, role_code, hits)
			VALUES ('1000', 10, 'GIRO', 'PROPOSED', 'IN', 'anna muster', 'CONTRACT', 'MV-2026-0001', 'P1', 'TENANT', 0)`,
		`INSERT INTO bank__rule (company_code, rule_no, account_id, status, direction, counterparty_name, target_type, partner_id, role_code, hits)
			VALUES ('1000', 20, 'GIRO', 'PROPOSED', 'IN', 'anna muster', 'PARTNER', 'P1', 'TENANT', 0)`,
	} {
		if _, err := e.h.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	id := map[string]any{"id": "1000|GIRO"}
	e.must(accountObject, "match", id)
	if x := e.txn(1); x["status"] != stProposed || x["target_type"] != tgContract || x["contract_id"] != "MV-2026-0001" || toInt(x["rule_no"]) != 10 {
		t.Fatalf("Regelvorschlag Vertrag vor Partner: %v", x)
	}
	e.must(ruleObject, "update", map[string]any{"id": "1000|10", "data": map[string]any{"note": "Miete"}})
	e.must(accountObject, "match", id)
	if x := e.txn(1); x["status"] != stMatched || x["contract_id"] != "MV-2026-0001" || x["match_source"] != "RULE" {
		t.Fatalf("geänderte Regel gilt: %v", x)
	}
}

// TestAccountType (0.10.0): Kontoart aus dem Katalog, Vorschlag beim Start, Reihenfolge der Liste.
func TestAccountType(t *testing.T) {
	e := setup(t)
	if err := e.m.seedAccountTypes(e.ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	e.h.db.QueryRow(`SELECT COUNT(*) FROM bank__account_type`).Scan(&n)
	if n != 4 { // seit 0.14.0 mit Bargeld / Wallet
		t.Fatalf("Vorschlag: %d", n)
	}
	acc := func(id, iban, typ string) error {
		_, err := e.call(accountObject, "create", map[string]any{"data": map[string]any{"company_code": "1000", "account_id": id, "designation": id,
			"iban": iban, "currency": "EUR", "gl_account": "1800", "account_type": typ}})
		return err
	}
	if err := acc("A1", "DE30123456780000001513", "xx"); err == nil {
		t.Fatal("unbekannte Kontoart")
	}
	if err := acc("A1", "DE30123456780000001513", "deposit"); err != nil {
		t.Fatal(err)
	}
	if err := acc("Z9", "DE90123456780000001500", "GIRO"); err != nil {
		t.Fatal(err)
	}
	r := e.must(accountObject, "list", map[string]any{"query": map[string]any{"company_code": "1000", "account_type": "DEPOSIT"}})
	items, _ := r["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("Filter: %v", r)
	}
	r = e.must(accountObject, "list", map[string]any{"query": map[string]any{"company_code": "1000"}})
	items, _ = r["items"].([]any)
	var ids []string
	for _, it := range items {
		ids = append(ids, it.(map[string]any)["account_id"].(string))
	}
	if i, j := slices.Index(ids, "Z9"), slices.Index(ids, "A1"); i < 0 || j < 0 || i > j {
		t.Fatalf("Geschäftskonto vor Kautionskonto: %v", ids)
	}
	// 0.10.1: Regel nur mit Bankkonto (alle Umsätze des Kautionskontos)
	rule := func(acc string) error {
		_, err := e.call(ruleObject, "create", map[string]any{"data": map[string]any{"company_code": "1000", "account_id": acc,
			"target_type": "ACCOUNT", "gl_account": "6855"}})
		return err
	}
	if err := rule(""); err == nil {
		t.Fatal("Regel ohne Bedingung")
	}
	if err := rule("A1"); err != nil {
		t.Fatalf("Regel nur mit Bankkonto: %v", err)
	}
	if !(ruleDef{Account: "A1"}).matches(&txnRow{Account: "A1", Amount: -5}) || (ruleDef{Account: "A1"}).matches(&txnRow{Account: "Z9", Amount: 5}) {
		t.Fatal("Treffer nur auf dem Bankkonto")
	}
}

// TestIgnoredPosted (0.13.0): Ein ignorierter Umsatz vor einem gebuchten ist „ignoriert und
// gebucht“ – gesperrt, nicht mehr zurückzunehmen; nach dem letzten gebuchten bleibt er offen
// für „Zuordnung aufheben“. Die Migration schließt bestehende ebenso ab.
func TestIgnoredPosted(t *testing.T) {
	e := setup(t)
	e.must(setupObject, "setupCompany", map[string]any{"company": 1000})
	e.create(accountObject, map[string]any{"company_code": "1000", "account_id": "giro", "designation": "Girokonto", "iban": testIBAN,
		"currency": "EUR", "gl_account": "1800", "format": "coba"})
	e.must(accountObject, "importFile", map[string]any{"id": "1000|GIRO", "data": map[string]any{"file": february, "file_name": "feb.csv"}})
	e.must(txnObject, "ignore", map[string]any{"id": "1000|GIRO|1"}) // vor dem gebuchten Umsatz 2
	e.must(txnObject, "ignore", map[string]any{"id": "1000|GIRO|5"}) // nach allem
	if r := e.must(accountObject, "post", map[string]any{"id": "1000|GIRO"}); r["posted"] != 1 {
		t.Fatalf("Buchen: %v", r)
	}
	if x := e.txn(1); x["status"] != stIgnoredPosted || x["_locked"] != true {
		t.Fatalf("ignoriert und gebucht: %v", x)
	}
	_, err := e.call(txnObject, "reset", map[string]any{"id": "1000|GIRO|1"})
	expect(t, err, sdk.ErrInvalidArgument, "abgeschlossen")
	if x := e.txn(5); x["status"] != stIgnored {
		t.Fatalf("nach dem letzten gebuchten: %v", x)
	}
	// Migration: bestehender ignorierter Umsatz vor einem gebuchten
	e.h.db.Exec(`UPDATE bank__transaction SET status = ? WHERE txn_no = 1`, stIgnored)
	if err := e.m.Migrate(e.ctx); err != nil {
		t.Fatal(err)
	}
	if x := e.txn(1); x["status"] != stIgnoredPosted {
		t.Fatalf("Migration: %v", x)
	}
}

// TestParseDecimalSwiss (0.13.3): Schweizer Tausender-Apostroph.
func TestParseDecimalSwiss(t *testing.T) {
	for in, want := range map[string]int64{"1'430.00": 143000, "15’177.29": 1517729, "4.50": 450, "-1'000": -100000} {
		if got, err := parseDecimal(in, ".", 2); err != nil || got != want {
			t.Errorf("%q: %d, %v – erwartet %d", in, got, err, want)
		}
	}
}

// TestParseFrame (0.14.1): Vorspann vor der Kopfzeile und Nachspann nach einer
// Leerzeile (comdirect: Zeitraum, Kontostand, Depot) werden ohne skip_lines übersprungen.
func TestParseFrame(t *testing.T) {
	f := &formatDef{Code: "COBA", Delimiter: ";", DateFormat: "DD.MM.YYYY", DecimalSep: ",", Columns: []columnDef{
		{Target: "booking_date", Source: "Buchungstag"}, {Target: "amount", Source: "Umsatz in EUR"}, {Target: "purpose", Source: "Buchungstext"}}}
	text := ";\r\n\"Umsätze Girokonto\";\"Zeitraum: 01.01.2026 - 06.12.2026\";\r\n\"Neuer Kontostand\";\"1.273,36 EUR\";\r\n\r\n" +
		"\"Buchungstag\";\"Vorgang\";\"Buchungstext\";\"Umsatz in EUR\";\r\n" +
		"\"03.12.2026\";\"Überweisung\";\"Miete\";\"-493,36\";\r\n\"02.12.2026\";\"Lastschrift\";\"Strom\";\"-48,00\";\r\n\r\n" +
		"\"Alter Kontostand\";\"3.082,84 EUR\";\r\n\r\n\"Umsätze Depot\";\"Zeitraum: 01.01.2026 - 06.12.2026\";\r\n\r\n\"Keine Umsätze vorhanden.\";\r\n"
	rows, errs, err := f.parse(text, 2)
	if err != nil || len(errs) > 0 || len(rows) != 2 {
		t.Fatalf("%v %v %d", err, errs, len(rows))
	}
	if rows[0].Line != 6 && rows[1].Line != 6 {
		t.Errorf("Zeilennummer der Datei: %+v", rows)
	}
}

// TestUndoImport (0.15.0): Einlesung zurücknehmen löscht ihre Umsätze, solange
// keiner gebucht ist; danach lässt sich die Datei neu einlesen.
func TestUndoImport(t *testing.T) {
	e := setup(t)
	e.must(setupObject, "setupCompany", map[string]any{"company": 1000})
	e.create(accountObject, map[string]any{"company_code": "1000", "account_id": "giro", "designation": "Girokonto", "iban": testIBAN,
		"currency": "EUR", "gl_account": "1800", "format": "coba"})
	e.must(accountObject, "importFile", map[string]any{"id": "1000|GIRO", "data": map[string]any{"file": february}})
	r := e.must(importObject, "undo", map[string]any{"id": "1000|GIRO-0001"})
	if !strings.Contains(r["message"].(string), "5 Umsätze gelöscht") {
		t.Fatalf("zurückgenommen: %v", r)
	}
	if r := e.must(accountObject, "importFile", map[string]any{"id": "1000|GIRO", "data": map[string]any{"file": february}}); r["rows_new"] != 5 {
		t.Fatalf("neu eingelesen: %v", r)
	}
	e.must(accountObject, "post", map[string]any{"id": "1000|GIRO"})
	_, err := e.call(importObject, "undo", map[string]any{"id": "1000|GIRO-0002"})
	expect(t, err, sdk.ErrInvalidArgument, "gebuchte Umsätze")
}

// TestSplit (0.16.0): Sammelauftrag in einzelne Umsätze aufteilen.
func TestSplit(t *testing.T) {
	e := setup(t)
	e.must(setupObject, "setupCompany", map[string]any{"company": 1000})
	e.create(accountObject, map[string]any{"company_code": "1000", "account_id": "giro", "designation": "Girokonto", "iban": testIBAN,
		"currency": "EUR", "gl_account": "1800", "format": "coba"})
	e.must(accountObject, "importFile", map[string]any{"id": "1000|GIRO", "data": map[string]any{"file": february, "file_name": "feb.csv"}})
	x := e.txn(1)
	amtOf := func(no int) int64 {
		var v int64
		e.h.db.QueryRow(`SELECT amount FROM bank__transaction WHERE txn_no = ?`, no).Scan(&v)
		return v
	}
	amt := amtOf(1)
	abs := amt
	if abs < 0 {
		abs = -abs
	}
	_, err := e.call(txnObject, "split", map[string]any{"id": "1000|GIRO|1", "data": map[string]any{"split_lines": "1,00; A"}})
	expect(t, err, sdk.ErrInvalidArgument, "zwei Zeilen")
	_, err = e.call(txnObject, "split", map[string]any{"id": "1000|GIRO|1", "data": map[string]any{"split_lines": "1,00; A\n1,00; B"}})
	expect(t, err, sdk.ErrInvalidArgument, "Summe")
	lines := fmt.Sprintf("1,00; Erster; Teil eins\n%s; Zweiter", formatAmount(abs-100, 2))
	r := e.must(txnObject, "split", map[string]any{"id": "1000|GIRO|1", "data": map[string]any{"split_lines": lines}})
	nos := fmt.Sprint(r["txn_nos"])
	if nos != "[1 6]" {
		t.Fatalf("Teile: %v", r)
	}
	sign := int64(1)
	if amt < 0 {
		sign = -1
	}
	if a := e.txn(1); amtOf(1) != sign*100 || a["counterparty_name"] != "Erster" || a["status"] != stOpen {
		t.Fatalf("Teil 1: %v", a)
	}
	b := e.txn(6)
	if amtOf(6) != sign*(abs-100) || b["counterparty_name"] != "Zweiter" || b["booking_date"] != x["booking_date"] {
		t.Fatalf("Teil 2: %v", b)
	}
	// erneutes Einlesen erkennt den Umsatz weiter
	r = e.must(accountObject, "importFile", map[string]any{"id": "1000|GIRO", "data": map[string]any{"file": february, "file_name": "feb.csv"}})
	if toInt(r["rows_new"]) != 0 {
		t.Fatalf("erneut eingelesen: %v", r)
	}
}

// TestSkipPending (0.18.0): vorgemerkte Umsätze ohne Buchungstag (offene Überweisung)
// lässt das Format auf Wunsch aus; sonst weist es die Datei ab.
func TestSkipPending(t *testing.T) {
	e := setup(t)
	e.must(setupObject, "setupCompany", map[string]any{"company": "1000"})
	e.create(accountObject, map[string]any{"company_code": "1000", "account_id": "GIRO", "designation": "Girokonto", "iban": testIBAN,
		"currency": "EUR", "gl_account": "1800", "format": "COBA"})
	pending := strings.Join([]string{"", "", "Überweisung", "Hexenküche Rechnung 13", "-66,60", "EUR", testIBAN, "", "", "Hexenküche", ""}, ";")
	file := csvFile(pending, row("18.12.2026", "Überweisung", "Gretchen Miete", "460", "Gretchen", "", "Miete Dezember"))
	r := e.must(accountObject, "importFile", map[string]any{"id": "1000|GIRO", "data": map[string]any{"file": file}})
	if r["rows_new"] != 1 || r["rows_pending"] != 1 || !strings.Contains(fmt.Sprint(r["message"]), "1 vorgemerkte") {
		t.Fatalf("Einlesen mit vorgemerktem Umsatz: %v", r)
	}
	// Schalter aus: Datei wird abgewiesen
	e.must(formatObject, "update", map[string]any{"id": "1000|COBA", "data": map[string]any{"skip_no_date": false}})
	_, err := e.call(accountObject, "importFile", map[string]any{"id": "1000|GIRO", "data": map[string]any{"file": file}})
	expect(t, err,
		sdk.ErrInvalidArgument, "ohne Auslassen")
}

// TestSkipPendingValue (0.19.0): comdirect schreibt „offen“ statt eines Buchungstags –
// Werte aus „Buchungstag vorgemerkter Umsätze“ gelten wie ein leerer Buchungstag.
func TestSkipPendingValue(t *testing.T) {
	e := setup(t)
	e.must(setupObject, "setupCompany", map[string]any{"company": "1000"})
	e.create(accountObject, map[string]any{"company_code": "1000", "account_id": "GIRO", "designation": "Girokonto", "iban": testIBAN,
		"currency": "EUR", "gl_account": "1800", "format": "COBA"})
	pending := strings.Join([]string{"offen", "--", "Kartenverfügung", "Auerbachs Keller", "-4,05", "EUR", testIBAN, "", "", "Auerbachs Keller", ""}, ";")
	file := csvFile(pending, row("18.12.2026", "Überweisung", "Gretchen Miete", "460", "Gretchen", "", "Miete Dezember"))
	// ohne Wert: „offen“ ist kein Datum → abgewiesen
	_, err := e.call(accountObject, "importFile", map[string]any{"id": "1000|GIRO", "data": map[string]any{"file": file}})
	expect(t, err, sdk.ErrInvalidArgument, "offen ohne Wert")
	e.must(formatObject, "update", map[string]any{"id": "1000|COBA", "data": map[string]any{"pending_values": " Offen , vorgemerkt "}})
	r := e.must(accountObject, "importFile", map[string]any{"id": "1000|GIRO", "data": map[string]any{"file": file}})
	if r["rows_new"] != 1 || r["rows_pending"] != 1 {
		t.Fatalf("Einlesen mit „offen“: %v", r)
	}
}

// TestCashBack (0.20.0): Kartenzahlung mit Bargeldauszahlung – das Einlesen
// trennt den Bargeldanteil laut Muster des Formats ab und ordnet ihn der
// Geldbörse zu; der Einkauf bleibt zum Zuordnen. Erneutes Einlesen erkennt beide.
func TestCashBack(t *testing.T) {
	e := setup(t)
	e.must(setupObject, "setupCompany", map[string]any{"company": "1000"})
	e.create(accountObject, map[string]any{"company_code": "1000", "account_id": "BAR", "designation": "Portemonnaie", "account_type": "CASH",
		"currency": "EUR", "gl_account": "6855"})
	e.create(accountObject, map[string]any{"company_code": "1000", "account_id": "GIRO", "designation": "Girokonto", "iban": testIBAN,
		"currency": "EUR", "gl_account": "1800", "format": "COBA", "cash_account": "bar"})
	file := csvFile(
		row("23.12.2026", "Lastschrift", "Auerbachs Keller", "-207,38", "", "Auerbachs Keller", "Kartenzahlung mit Bar-Ausz. Bargeldauszahlung: 200,00 EUR"),
		row("24.12.2026", "Lastschrift", "Auerbachs Keller", "-200,00", "", "Auerbachs Keller", "Bargeldauszahlung: 200,00 EUR"),
		row("24.12.2026", "Lastschrift", "Hexenküche", "-12,50", "", "Hexenküche", "Kartenzahlung"))
	r := e.must(accountObject, "importFile", map[string]any{"id": "1000|GIRO", "data": map[string]any{"file": file}})
	if toInt(r["rows_new"]) != 3 || toInt(r["rows_cash"]) != 1 {
		t.Fatalf("Einlesen: %v", r)
	}
	var cash, buy, withdraw int
	for no := 1; no <= 4; no++ {
		x := e.txn(no)
		switch fmt.Sprint(x["amount"], "|", x["match_source"]) {
		case "-7.38|<nil>":
			buy++
		case "-200.00|" + srcCash:
			if x["status"] != stMatched || x["gl_account"] != "6855" {
				t.Fatalf("Bargeldanteil: %v", x)
			}
			cash++
		case "-200.00|<nil>": // reine Abhebung (Betrag = Bargeldanteil) bleibt ein Umsatz
			withdraw++
		}
	}
	if buy != 1 || cash != 1 || withdraw != 1 {
		t.Fatalf("Einkauf %d, Bargeld %d, Abhebung %d", buy, cash, withdraw)
	}
	r = e.must(accountObject, "importFile", map[string]any{"id": "1000|GIRO", "data": map[string]any{"file": file}})
	if toInt(r["rows_new"]) != 0 {
		t.Fatalf("erneut eingelesen: %v", r)
	}
	// Geldbörse muss eine Geldbörse sein
	expect(t, e.try(accountObject, map[string]any{"company_code": "1000", "account_id": "GIRO2", "designation": "x", "iban": "DE02120300000000202051",
		"currency": "EUR", "gl_account": "1800", "cash_account": "GIRO"}), sdk.ErrInvalidArgument, "Bankkonto als Geldbörse")
}
