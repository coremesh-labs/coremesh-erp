package bank

import (
	"strconv"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

// TestCashWallet (0.14.0): Geldbörse ohne IBAN, Umsatz von Hand, Bestand zählen.
func TestCashWallet(t *testing.T) {
	e := setup(t)
	if err := e.m.seedAccountTypes(e.ctx); err != nil {
		t.Fatal(err)
	}
	// ohne IBAN nur bei Bargeld / Wallet
	expect(t, e.try(accountObject, map[string]any{"company_code": "1000", "account_id": "x", "designation": "x", "currency": "EUR", "gl_account": "1800"}),
		sdk.ErrInvalidArgument, "IBAN ist Pflicht")
	a := e.create(accountObject, map[string]any{"company_code": "1000", "account_id": "bar", "designation": "Bargeld", "account_type": "CASH",
		"currency": "EUR", "gl_account": "1800"})
	if (a["iban"] != nil && a["iban"] != "") || a["balance"] != "0.00 EUR" {
		t.Fatalf("Börse: %v", a)
	}
	id := "1000|BAR"
	// an einem Girokonto nicht
	e.create(accountObject, map[string]any{"company_code": "1000", "account_id": "giro", "designation": "Giro", "iban": testIBAN, "currency": "EUR", "gl_account": "1800"})
	_, err := e.call(accountObject, addTxnAction, map[string]any{"id": "1000|GIRO", "data": map[string]any{"cash_date": "2026-03-01", "cash_direction": "OUT", "cash_amount": "5"}})
	expect(t, err, sdk.ErrInvalidArgument, "keine Geldbörse")

	r := e.must(accountObject, addTxnAction, map[string]any{"id": id, "data": map[string]any{"cash_date": "2026-03-01", "cash_direction": "IN",
		"cash_amount": "100,00", "cash_purpose": "Anfangsbestand"}})
	if r["txn_no"] != int64(1) || !strings.Contains(r["message"].(string), "noch nicht zugeordnet") {
		t.Fatalf("Erfassen: %v", r)
	}
	e.must(accountObject, addTxnAction, map[string]any{"id": id, "data": map[string]any{"cash_date": "2026-03-02", "cash_direction": "OUT",
		"cash_amount": "12.50", "cash_counterparty": "Bäcker", "cash_target_type": "ACCOUNT", "cash_gl_account": "6855"}})
	if x := e.txn2(id, 2); x["amount"] != "-12.50" || x["status"] != stMatched || x["gl_account"] != "6855" || x["counterparty_name"] != "Bäcker" {
		t.Fatalf("Umsatz 2: %v", x)
	}
	if g := e.must(accountObject, "get", map[string]any{"id": id}); g["balance"] != "87.50 EUR" {
		t.Fatalf("Bestand: %v", g["balance"])
	}
	// Bestand zählen: stimmt / Differenz
	if r := e.must(accountObject, countCashAction, map[string]any{"id": id, "data": map[string]any{"cash_date": "2026-03-02", "cash_counted": "87.50"}}); !strings.Contains(r["message"].(string), "stimmt") {
		t.Fatalf("Zählen: %v", r)
	}
	r = e.must(accountObject, countCashAction, map[string]any{"id": id, "data": map[string]any{"cash_date": "2026-03-03", "cash_counted": "85"}})
	if x := e.txn2(id, 3); x["amount"] != "-2.50" || x["status"] != stOpen || x["counterparty_name"] != "Kassendifferenz" {
		t.Fatalf("Differenz: %v %v", r, x)
	}
}

func (e *env) txn2(id string, no int) map[string]any {
	parts := strings.Split(id, "|")
	return e.must(txnObject, "get", map[string]any{"id": parts[0] + "|" + parts[1] + "|" + strconv.Itoa(no)})
}
