package contract

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

// TestPortal (0.60.0): Webportal am Vertrag – Passwort verschlüsselt, nie in get/list,
// „Zugangsdaten anzeigen“ entschlüsselt, leer = unverändert, löschen, Rechte.
func TestPortal(t *testing.T) {
	e := setup(t)
	e.m.cfg.KeyFile = filepath.Join(t.TempDir(), "keys", "contract.key")
	e.basics()
	id := e.create("Contract", map[string]any{"company_code": "1000", "contract_type": "VS", "designation": "Gebäudeversicherung",
		"partner_id": "INS", "external_number": "POL-4711", "valid_from": "2026-01-01"})["contract_id"].(string)

	if err := e.try(portalObject, map[string]any{"company_code": "1000", "contract_id": id, "name": "Portal", "url": "javascript:alert(1)"}); err == nil {
		t.Fatal("javascript: als Adresse angenommen")
	}
	e.create(portalObject, map[string]any{"company_code": "1000", "contract_id": id, "name": "Kundenportal",
		"url": "kunden.example.de/login", "user_name": " K 99 ", "password": "Geh3im!"})
	e.create(portalObject, map[string]any{"company_code": "1000", "contract_id": id, "name": "Schadenmeldung", "url": "https://schaden.example.de"})
	pid := "1000|" + id + "|1"

	if s := e.m.text(e.ctx, "SELECT secret FROM contract__portal WHERE line_no = 1"); !strings.HasPrefix(s, "x1:") || strings.Contains(s, "Geh3im") {
		t.Fatalf("secret: %q", s)
	}
	got := e.must(portalObject, "get", map[string]any{"id": pid})
	if got["url"] != "https://kunden.example.de/login" || got["user_name"] != "K 99" || got["has_password"] != true || got["password"] != nil {
		t.Fatalf("get: %v", got)
	}
	if fmt.Sprint(got["_links"]) != "map[url:https://kunden.example.de/login]" {
		t.Fatalf("_links: %v", got["_links"])
	}
	show := func(id string) map[string]string {
		r := e.must(portalObject, "showAccess", map[string]any{"id": id})
		out := map[string]string{"message": fmt.Sprint(r["message"])}
		for _, f := range r["copy"].([]map[string]any) {
			out[fmt.Sprint(f["label"])] = fmt.Sprint(f["value"])
		}
		return out
	}
	if r := show(pid); r["Passwort"] != "Geh3im!" || r["Benutzername"] != "K 99" || r["Adresse"] != "https://kunden.example.de/login" {
		t.Fatalf("showAccess: %v", r)
	}
	if r := show("1000|" + id + "|2"); r["Passwort"] != "" || r["message"] != "Kein Passwort gespeichert." {
		t.Fatalf("ohne Passwort: %v", r)
	}
	// ändern ohne Passwort: bleibt
	e.must(portalObject, "update", map[string]any{"id": pid, "data": map[string]any{"note": "Rechnungen als PDF", "password": ""}})
	if show(pid)["Passwort"] != "Geh3im!" {
		t.Fatal("Passwort beim Ändern verloren")
	}
	e.must(portalObject, "update", map[string]any{"id": pid, "data": map[string]any{"password": "Neu-2027"}})
	if show(pid)["Passwort"] != "Neu-2027" {
		t.Fatal("neues Passwort nicht gespeichert")
	}
	e.must(portalObject, "update", map[string]any{"id": pid, "data": map[string]any{"clear_password": true}})
	if got := e.must(portalObject, "get", map[string]any{"id": pid}); got["has_password"] != false {
		t.Fatalf("nach Löschen: %v", got)
	}
	// Anzeigen nur mit Recht zum Ändern
	e.must(portalObject, "update", map[string]any{"id": pid, "data": map[string]any{"password": "x"}})
	e.h.rules["Contract.update"] = []sdk.GrantRule{{CompanyCodes: []string{"2000"}}}
	if _, err := e.call(portalObject, "showAccess", map[string]any{"id": pid}); err == nil {
		t.Fatal("Zugangsdaten ohne Recht angezeigt")
	}
}
