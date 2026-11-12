package contract

import (
	"testing"
	"time"
)

// TestPaymentHints: wir zahlen – fällig in den nächsten Tagen und nicht ausgeglichen;
// wir erhalten – seit einigen Tagen fällig und nicht bezahlt. Die Tage stehen in den Einstellungen.
func TestPaymentHints(t *testing.T) {
	e := setup(t)
	e.basics()
	today := time.Now().Format(time.DateOnly)
	contract := func(id, dir string) {
		if _, err := e.m.db.Exec(e.ctx, `INSERT INTO contract__contract (company_code, contract_id, external_number, contract_type, designation, direction, currency, status, valid_from, valid_to)
			VALUES ('1000', ?, ?, 'WH', ?, ?, 'EUR', 'ACTIVE', '2026-01-01', '9999-12-31')`, id, id, id, dir); err != nil {
			t.Fatal(err)
		}
	}
	seq := 0
	posting := func(id, doc string, dueIn int, amount int64) {
		seq++
		if _, err := e.m.db.Exec(e.ctx, `INSERT INTO contract__posting (company_code, contract_id, condition_type, object_id, position, period_from,
			sequence, kind, period_to, due_date, amount, currency, account_number, status, draft_id, document_id, document_number, recorded_at)
			VALUES ('1000', ?, 'HV', '', 1, '2026-01-01', ?, 'ORIGINAL', '2026-01-31', ?, ?, 'EUR', '6000', 'POSTED', 'D', ?, ?, 'x')`,
			id, seq, addDays(today, dueIn), amount, "1000|2026|"+doc, doc); err != nil {
			t.Fatal(err)
		}
	}
	contract("P1", dirPayable)
	contract("R1", dirReceivable)
	posting("P1", "100", 4, 10000)  // in 4 Tagen fällig, offen → Hinweis
	posting("P1", "101", 9, 20000)  // erst in 9 Tagen → noch nicht
	posting("P1", "102", -2, 30000) // schon fällig, ausgeglichen → nicht
	posting("R1", "200", -4, 40000) // seit 4 Tagen fällig, offen → Hinweis
	posting("R1", "201", -1, 50000) // erst seit gestern → noch nicht
	open := func(docs ...string) {
		e.h.openItems = nil
		for _, d := range docs {
			e.h.openItems = append(e.h.openItems, map[string]any{"fiscal_year": 2026, "document_number": d, "open_minor": 1})
		}
	}
	open("100", "101", "200", "201")

	pay, rec, err := e.m.paymentHints(e.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if pay.N != 1 || pay.Sums["EUR"] != 10000 || pay.Cutoff != addDays(today, defaultPayableDays) {
		t.Fatalf("wir zahlen: %+v", pay)
	}
	if rec.N != 1 || rec.Sums["EUR"] != 40000 || rec.Cutoff != addDays(today, -defaultReceivableDays) {
		t.Fatalf("wir erhalten: %+v", rec)
	}
	// der Eintrag der Einstellungen ist entstanden; andere Tage ändern die Auswahl
	if _, err := e.m.db.Exec(e.ctx, "UPDATE contract__payment_hint SET payable_days = 10, receivable_days = 1 WHERE company_code = '1000'"); err != nil {
		t.Fatal(err)
	}
	if pay, rec, _ = e.m.paymentHints(e.ctx, nil); pay.N != 2 || rec.N != 2 {
		t.Fatalf("mit 10 und 1 Tagen: %d / %d", pay.N, rec.N)
	}
	// Filter der Sollstellungen liefert dieselben Zeilen
	for mode, want := range map[string]int{hintPayable: 2, hintReceivable: 2} {
		l := e.must(postingObject, "list", map[string]any{"query": map[string]any{"payment_hint": mode}})
		if got := len(l["items"].([]any)); got != want {
			t.Fatalf("Filter %s: %d statt %d", mode, got, want)
		}
	}
	// bezahlt: kein Hinweis mehr
	open()
	if pay, rec, _ = e.m.paymentHints(e.ctx, nil); pay.N != 0 || rec.N != 0 {
		t.Fatalf("ausgeglichen: %d / %d", pay.N, rec.N)
	}
}
