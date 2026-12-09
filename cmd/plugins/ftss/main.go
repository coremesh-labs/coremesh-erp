// Command ftss ist das Plugin „Suche“ (Modul ftss, internal/ftss): eine
// Volltextsuche (seit 0.2.0 auch nach Bedeutung) über die Inhalte anderer Module (Dokumente, Mails, Vorgänge,
// Beschlüsse …). Welche Objects mit welchen Feldern durchsucht werden, steht im
// Katalog der Suchquellen; der Index ist eine eigene SQLite-Datei (FTS5) und
// wird aus den Quellen neu aufgebaut.
package main

import (
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
	"github.com/coremesh-labs/coremesh/pkg/sdk/plugin"

	"github.com/coremesh-labs/coremesh-erp/cmd/plugins/ftss/internal/ftss"
)

const version = "0.2.1"

func main() {
	plugin.Main(module.NewPlugin(
		module.Info{Name: "ftss", Version: version, Description: "Suche: Volltext über Dokumente, Mails, Vorgänge und weitere Quellen"},
		ftss.New(),
	))
}
