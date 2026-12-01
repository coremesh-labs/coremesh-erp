// Command legal ist das Plugin „Recht“ (Modul legal, internal/legal): die
// Beschlusssammlung der Wohnungseigentümergemeinschaften – Versammlungen,
// Beschlüsse (eingetragen unveränderlich, Berichtigung mit Vermerk),
// Beschlussvorschläge und Gespräche mit einem KI-Dienst über die Beschlüsse.
package main

import (
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
	"github.com/coremesh-labs/coremesh/pkg/sdk/plugin"

	"github.com/coremesh-labs/coremesh-erp/cmd/plugins/legal/internal/legal"
)

const version = "0.1.0"

func main() {
	plugin.Main(module.NewPlugin(
		module.Info{Name: "legal", Version: version, Description: "Recht: Beschlusssammlung der WEG, Beschlussvorschläge, KI-Gespräche"},
		legal.New(),
	))
}
