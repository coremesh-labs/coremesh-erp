// Command llm ist das Plugin „Sprachmodell“ (Modul llm, internal/llm): Es betreibt
// lokale Sprachmodelle mit dem eingebetteten llama.cpp-Server (llama-server) und bietet
// anderen Modulen Vektoren (embed) und Antworten (chat) an. Welche Modelle laufen, steht
// im Katalog „Modelle“; die Modelldateien lädt das Modul einmal nach data/models.
package main

import (
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
	"github.com/coremesh-labs/coremesh/pkg/sdk/plugin"

	"github.com/coremesh-labs/coremesh-erp/cmd/plugins/llm/internal/llm"
)

const version = "0.1.1"

func main() {
	plugin.Main(module.NewPlugin(
		module.Info{Name: "llm", Version: version, Description: "Sprachmodell: lokale Modelle (llama.cpp) für Vektoren und Antworten"},
		llm.New(),
	))
}
