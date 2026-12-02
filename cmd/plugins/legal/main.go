// Command legal ist das Plugin „Recht“ (Modul legal, internal/legal): die
// Beschlusssammlung der Wohnungseigentümergemeinschaften – Versammlungen,
// Beschlüsse (eingetragen unveränderlich, Berichtigung mit Vermerk),
// Beschlussvorschläge, Gespräche mit einem KI-Dienst über die Beschlüsse und
// Rechtsquellen (Gesetze, Urteile, Kommentare).
package main

import (
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
	"github.com/coremesh-labs/coremesh/pkg/sdk/plugin"

	"github.com/coremesh-labs/coremesh-erp/cmd/plugins/legal/internal/legal"
)

const version = "0.4.0"

func main() {
	plugin.Main(module.NewPlugin(
		module.Info{Name: "legal", Version: version, Description: "Recht: Beschlusssammlung der WEG, Beschlussvorschläge, KI-Gespräche, Rechtsquellen"},
		legal.New(),
	))
}
