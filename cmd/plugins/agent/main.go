// Command agent ist das Plugin „Agent“ (Modul agent, internal/agent): Fragen in eigenen
// Worten an die Unterlagen. Ein gehostetes Modell (Modul ai, Ai.chat) plant die Schritte,
// das lokale Sprachmodell (Modul llm, Llm.chat) führt sie mit den Aktionen der Module aus;
// die Unterlagen bleiben im Haus. Konzept: coremesh-tasks/questions/Agent_Konzept.txt.
package main

import (
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
	"github.com/coremesh-labs/coremesh/pkg/sdk/plugin"

	"github.com/coremesh-labs/coremesh-erp/cmd/plugins/agent/internal/agent"
)

const version = "0.4.1"

func main() {
	plugin.Main(module.NewPlugin(
		module.Info{Name: "agent", Version: version, Description: "Agent: Fragen an die Unterlagen – gehostet geplant, im Haus oder per KI-Dienst ausgeführt"},
		agent.New(),
	))
}
