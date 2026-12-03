// Command mail ist das Plugin des Posteingangs (Modul mail, internal/mail): Mails
// aus einem Postfach (zuerst IMAP, z. B. Gmail mit App-Passwort) sichten,
// aufbereiten und – wie Bankumsätze – Vorgängen, dem Tagebuch eines Mietverhältnisses
// oder dem DMS zuordnen; Unwichtiges und Verarbeitetes gezielt in den Papierkorb des
// Postfachs verschieben. Konzept: coremesh-tasks/questions/Posteingang_Konzept.txt.
package main

import (
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
	"github.com/coremesh-labs/coremesh/pkg/sdk/plugin"

	"github.com/coremesh-labs/coremesh-erp/cmd/plugins/mail/internal/mail"
)

const version = "0.18.0"

func main() {
	plugin.Main(module.NewPlugin(
		module.Info{Name: "mail", Version: version, Description: "Posteingang: Mails sichten, zuordnen (Vorgang, Tagebuch, DMS) und das Postfach aufräumen"},
		mail.New(),
	))
}
