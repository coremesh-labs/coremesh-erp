package export

import (
	"path/filepath"
	"testing"
)

// TestDeviceMigration: Einrichtung aus der Zeit vor 0.9.0 (Schlüssel und Startdatei am
// Teilnehmer) wird Gerät 1 – das Gerät liest danach weiter, ohne neuen Link.
func TestDeviceMigration(t *testing.T) {
	e := faust(t)
	dir := filepath.Join(t.TempDir(), "ablage")
	e.m.cfg.KeyFile = filepath.Join(t.TempDir(), "keys", "master.key")
	e.at("2026-01-10")
	e.create(targetObject, map[string]any{"company_code": "1000", "code": "APP", "name": "Ablage der App", "kind": targetStore, "path": dir,
		"public_url": "https://faust.local:8443/files/ablage", "pwa_url": "https://faust.local:8443/app/"})
	e.create(viewObject, map[string]any{"company_code": "1000", "view_id": "STB", "name": "Steuerbüro", "view_type": "STEUERBUERO", "target": "APP"})
	r := e.create(participantObject, map[string]any{"company_code": "1000", "name": "Wagner", "target": "APP"})
	e.create(partRoleObject, map[string]any{"company_code": "1000", "participant_id": r["participant_id"], "role_no": 1, "role": "STB"})
	wagner := newDevice(t, dir, e.must(participantObject, "setup", map[string]any{"id": "1000|TN-2026-0001"}))
	e.must(viewObject, "compose", map[string]any{"id": "1000|STB", "data": map[string]any{}})
	e.must(runObject, "export", map[string]any{"id": "1000|EX-2026-0001", "data": map[string]any{"export_target": "APP"}})
	before := wagner.start()

	// Stand wie vor 0.9.0: Gerät am Teilnehmer, keine Gerätezeile
	if _, err := e.m.db.Exec(e.ctx, `UPDATE export__participant SET user_key = d.user_key, user_public = d.user_public, start_id = d.start_id,
		start_hash = d.start_hash, start_at = d.start_at, start_version = d.start_version
		FROM export__device d WHERE d.company_code = export__participant.company_code AND d.participant_id = export__participant.participant_id`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.db.Exec(e.ctx, "DELETE FROM export__device"); err != nil {
		t.Fatal(err)
	}
	e.must(participantObject, "update", map[string]any{"id": "1000|TN-2026-0001", "data": map[string]any{"app_context": "Steuerbüro Wagner"}})
	e.must(targetObject, "publish", map[string]any{"id": "1000|APP"})
	st := wagner.start()
	if st.Fassung != before.Fassung+1 || len(st.Datasets) != 1 || st.Teilnehmer["kontext"] != "Steuerbüro Wagner" {
		t.Fatalf("nach der Übernahme: Fassung %d (vorher %d), %+v", st.Fassung, before.Fassung, st)
	}
	d, _ := e.m.one(e.ctx, "SELECT device_no, name, status, start_id FROM export__device WHERE company_code = ? AND participant_id = ?", "1000", "TN-2026-0001")
	if d == nil || toInt(d[0]) != 1 || d[1] != "Gerät 1" || d[2] != devActive || d[3] != wagner.link.Start {
		t.Fatalf("Gerät 1: %v", d)
	}
	// ein zweites Gerät lässt Gerät 1 weiterlaufen
	second := newDevice(t, dir, e.must(participantObject, "setup", map[string]any{"id": "1000|TN-2026-0001"}))
	if len(wagner.start().Datasets) != 1 || len(second.start().Datasets) != 1 {
		t.Fatal("zwei Geräte nach der Übernahme")
	}
	// Teilnehmer sperren: alle Geräte leer; ein neues Gerät belebt die alten nicht
	e.must(participantObject, "lock", map[string]any{"id": "1000|TN-2026-0001"})
	third := newDevice(t, dir, e.must(participantObject, "setup", map[string]any{"id": "1000|TN-2026-0001"}))
	if len(wagner.start().Datasets) != 0 || len(second.start().Datasets) != 0 || len(third.start().Datasets) != 1 {
		t.Fatal("nach dem Sperren und neuem Gerät")
	}
}
