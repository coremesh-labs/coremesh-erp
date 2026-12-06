package bank

import (
	"strconv"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Auszüge im Layout der DKB (Text-Ebene des PDF, pdftotext -layout) – erfunden.
const dkbJanuar = `  Kontoauszug 1/2026                                                              Seite 1 von 1
  Girokonto 1234567890, DE89 3704 0044 0532 0130 00
   Datum      Erläuterung                                                 Betrag Soll EUR         Betrag Haben EUR
              Kontostand am 02.01.2026, Auszug Nr. 12                                                  1.103,42
   09.01.2026 Überweisung                                                     -2.000,00
                 Heinrich Faust Rücklage DATUM 08.01.2026, 21.16 UHR
   15.01.2026 Zahlungseingang                                                                            800,00
                 MARTHE SCHWERDTLEIN EINLAGE AUERBACHS KELLER
   21.01.2026 Echtzeitüberweisung / Wert: 19.01.2026                          -100,00
                 Wagner Studierzimmer
                 Kontostand am 04.02.2026 um 18:04 Uhr                                                  -196,58
   Ihr Dispositionskredit EUR:                         500,00
   Gesamtumsatzsummen                              Summe Soll EUR          Anzahl               Summe Haben EUR
   Deutsche Kreditbank AG   Vorsitzender des Aufsichtsrats
`

const dkbFebruar = `   Datum      Erläuterung                                                 Betrag Soll EUR         Betrag Haben EUR
              Kontostand am 04.02.2026, Auszug Nr. 1                                                    -196,58
   16.02.2026 Zahlungseingang                                                                            800,00
                 MARTHE SCHWERDTLEIN EINLAGE AUERBACHS KELLER
   01.04.2026 Abrechnung 31.03.2026                                                                        0,00
                 siehe Anlage Nr. 1
                 Kontostand am 02.04.2026 um 18:05 Uhr                                                    603,42
`

// TestImportFromDMS (0.17.0): Kontoauszüge als PDF im DMS mit dem Textformat DKB_PDF –
// Umsätze mit Folgezeilen als Verwendungszweck, Wertstellung aus dem Buchungstext,
// Summenprüfung, Betrag 0 entfällt, eingelesene Auszüge stehen nicht mehr zur Wahl.
func TestImportFromDMS(t *testing.T) {
	e := setup(t)
	e.must(setupObject, "setupCompany", map[string]any{"company": 1000})
	e.create(accountObject, map[string]any{"company_code": "1000", "account_id": "DKB", "designation": "Rücklage Walpurgisnacht", "iban": testIBAN,
		"currency": "EUR", "gl_account": "1800", "format": "DKB_PDF"})
	ref := "BankAccount|1000|DKB"
	e.h.dmsDocs = []map[string]any{
		{"id": "D2", "name": "KA_20260305.pdf", "title": "Kontoauszug 2/2026", "doc_date": "2026-03-05", "ref": ref, "text": dkbFebruar},
		{"id": "D1", "name": "KA_20260205.pdf", "title": "Kontoauszug 1/2026", "doc_date": "2026-02-05", "ref": ref, "text": dkbJanuar},
		{"id": "DX", "name": "anderes.pdf", "doc_date": "2026-02-05", "ref": "BankAccount|1000|GIRO", "text": dkbJanuar},
	}
	choices := func() []metamodel.Option {
		resp, err := e.p.Handle(e.ctx, sdk.Request{Object: accountObject, Action: "formState",
			Payload: map[string]any{"id": "1000|DKB", "mode": "action", "action": actImportDMS, "values": map[string]any{}}})
		if err != nil {
			t.Fatal(err)
		}
		var st metamodel.FormState
		if err := sdk.Decode(resp.Payload, &st); err != nil {
			t.Fatal(err)
		}
		return st.Fields["dms_docs"].Options
	}
	opts := choices()
	if len(opts) != 2 || opts[0].Value != "D1" || !strings.HasPrefix(opts[0].Label, "05.02.2026 – Kontoauszug 1/2026") {
		t.Fatalf("Auswahl: %v", opts)
	}

	r := e.must(accountObject, actImportDMS, map[string]any{"id": "1000|DKB", "data": map[string]any{"dms_docs": []any{"D2", "D1"}}})
	if r["rows_new"] != 4 || !strings.HasPrefix(r["message"].(string), "2 Auszüge eingelesen, 4 neue Umsätze") {
		t.Fatalf("Einlesen: %v", r)
	}
	rows, err := e.h.db.Query(`SELECT substr(booking_date, 1, 10), COALESCE(substr(value_date, 1, 10), ''), amount, COALESCE(booking_text, ''), COALESCE(purpose, ''), i.document_id
		FROM bank__transaction t JOIN bank__import i ON i.company_code = t.company_code AND i.import_id = t.import_id
		WHERE t.account_id = 'DKB' ORDER BY txn_no`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var d, v, bt, pu, doc string
		var a int64
		if err := rows.Scan(&d, &v, &a, &bt, &pu, &doc); err != nil {
			t.Fatal(err)
		}
		got = append(got, strings.Join([]string{d, v, sdkAmount(a), bt, pu, doc}, "|"))
	}
	want := []string{
		"2026-01-09||-200000|Überweisung|Heinrich Faust Rücklage DATUM 08.01.2026, 21.16 UHR|D1",
		"2026-01-15||80000|Zahlungseingang|MARTHE SCHWERDTLEIN EINLAGE AUERBACHS KELLER|D1",
		"2026-01-21|2026-01-19|-10000|Echtzeitüberweisung|Wagner Studierzimmer|D1",
		"2026-02-16||80000|Zahlungseingang|MARTHE SCHWERDTLEIN EINLAGE AUERBACHS KELLER|D2",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("Umsätze:\n%s\nerwartet:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if o := choices(); len(o) != 0 {
		t.Fatalf("schon eingelesen, trotzdem zur Wahl: %v", o)
	}

	// Summenprüfung: eine fehlende Zeile fällt auf
	e.h.dmsDocs = append(e.h.dmsDocs, map[string]any{"id": "D3", "name": "KA_kaputt.pdf", "doc_date": "2026-04-05", "ref": ref,
		"text": strings.Replace(dkbFebruar, "   16.02.2026 Zahlungseingang", "   Zahlungseingang", 1)})
	_, err = e.call(accountObject, actImportDMS, map[string]any{"id": "1000|DKB", "data": map[string]any{"dms_docs": []any{"D3"}}})
	expect(t, err, sdk.ErrInvalidArgument, "Auszug mit fehlendem Umsatz")
	if err == nil || !strings.Contains(err.Error(), "Endbestand 603,42") {
		t.Fatalf("Meldung: %v", err)
	}
}

func sdkAmount(v int64) string { return strconv.FormatInt(v, 10) }
