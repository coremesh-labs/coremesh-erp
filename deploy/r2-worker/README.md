# Worker vor dem R2-Bucket der Ablage

Die App (PWA) liest die Ablage ohne Schlüssel über diesen Worker; nur der Server
(Modul export, Ziel mit Anbieter R2) schreibt in den Bucket – mit einem R2-Token.

Adresse: `https://vuv.camel-leipzig-14.workers.dev/` (Ablage) und `…/app/` (App).

## Einrichten im Cloudflare-Dashboard (ohne Werkzeuge)

1. **R2 → Bucket erstellen**: Name `vuv`. Öffentlicher Zugriff bleibt **aus**.
2. **R2 → API-Tokens verwalten → API-Token erstellen**: Berechtigung „Object Read & Write“,
   nur Bucket `vuv`. Access Key ID und Secret Access Key notieren (werden nur einmal gezeigt).
3. **Workers & Pages → Erstellen → Worker**: Name `vuv` → Bereitstellen → „Code bearbeiten“:
   Inhalt von `worker.js` einfügen → Bereitstellen.
4. Worker `vuv` → **Einstellungen → Bindungen → Hinzufügen → R2-Bucket**:
   Variablenname `ABLAGE`, Bucket `vuv`.
5. Prüfen: `https://vuv.camel-leipzig-14.workers.dev/app/` zeigt „Nicht gefunden“, bis der Server die
   App hochgeladen hat; `https://vuv.camel-leipzig-14.workers.dev/x` ebenfalls „Nicht gefunden“.

## Rückkanal (seit export 0.10.0)

Der Worker nimmt Nachrichten der App an: `POST /r/<id>` (cm1, Art „message“, höchstens 1 MB)
und legt sie unter `r/` in den Bucket. Lesen kann sie von außen niemand; der Server holt sie mit
seinem R2-Token ab und löscht sie danach. Nach einer Änderung an `worker.js`: im Dashboard
Worker `vuv` → „Code bearbeiten“ → Inhalt ersetzen → Bereitstellen.

## Bestätigungen (seit export 0.12.0, z. B. Empfang einer Mail, mail 0.5.0)

- `GET /c/<Kennung>` – Seite mit Knopf. Die Texte (title, text, button, done, again, dazu from,
  subject, sent) kommen aus `k/<Kennung>`, einem kleinen JSON, das der Server anlegt. Fehlt ein
  Text, gilt die Vorgabe im Worker. Eine Seite wird dafür nicht hochgeladen.
- `POST /c/<Kennung>` – der Knopf (Formular, ohne Skript) → `e/<ms>-<Kennung>-confirm`, einmal je
  Kennung (vermerkt in `k/<Kennung>`). Linkprüfer der Mailprogramme rufen nur GET auf.

Schutz vor Linkprüfern der Mailprogramme (Microsoft Defender, Mimecast …), seit mail 0.5.3:
- Abgeschickt wird nur per Skript nach einem echten Klick und frühestens 2 Sekunden nach dem
  Seitenaufruf, höchstens 24 Stunden danach. Ohne Seite, ohne Skript oder zu schnell erscheint
  „Bitte noch einmal klicken“, und nichts wird gespeichert.
- Verdächtig sind ein automatisierter Browser (navigator.webdriver), eine Browserkennung wie
  HeadlessChrome, bot oder curl und das Netz eines Rechenzentrums bzw. Mailfilters (Cloudflare
  `asOrganization`, etwa Microsoft, Amazon, Proofpoint). Verdächtige Klicks kommen nur als Vermerk
  „automatisch?“ an die Mail, höchstens 5 je Kennung. Sie schließen die Kennung nicht, eine
  spätere echte Bestätigung ersetzt den Vermerk.
- Einstellbar als Variablen des Workers (Dashboard → Einstellungen → Variablen):
  `CONFIRM_MIN_SECONDS`, `CONFIRM_MAX_HOURS`, `SUSPECT_AGENTS` und `SUSPECT_NETS`
  (reguläre Ausdrücke, Teile mit | getrennt). Ohne Variable gilt die Vorgabe in worker.js.

Unbekannte Kennungen zeigen „Link ungültig“. Der Server holt `e/` ab und löscht die Einträge.
Gespeichert werden Kennung, Zeitpunkt, Browserkennung und Netzbetreiber, keine IP-Adresse. `k/` ist von außen
nicht lesbar.

## Sicherheit (seit export 0.18.0)

Nach dem Update **worker.js im Dashboard ersetzen** (Workers → vuv → Code bearbeiten → Inhalt von
`worker.js` einfügen → Deploy). Der alte Worker ignoriert die Signaturen.

- Die App signiert jeden Abruf unter `i/`, `o/`, `m/` mit dem Schlüssel des Geräts (Kopfzeile
  `X-CM1-Signatur`). coremesh legt die Liste der aktiven Geräte und die Regeln unter
  `w/geraete.json` ab; gesperrte Geräte fehlen dort.
- Einstellung am Ziel, Gruppe „Sicherheit“: **prüfen** (Standard: nur melden), **Pflicht**
  (unsignierte Abrufe von `o/` und `m/` abweisen – erst einschalten, wenn alle Geräte die neue App
  haben), **aus**; Zeitfenster für die Uhrzeit der Signatur; TLS-Abgleich (Fingerabdruck der
  Verschlüsselungsverfahren je Gerät, 7 Tage Lernphase, danach nur Hinweise).
- Auffälliges legt der Worker unter `s/` ab; coremesh holt es im Takt ab („Sicherheitsmeldungen“).
  `w/` und `s/` liefert der Worker nie aus.
- App-Dateien: `app/shell.sig` (Prüfsummen, vom Server signiert). Der Service Worker der App
  übernimmt nur eine Fassung mit gültiger Signatur und meldet Abweichungen (Nachricht ALARM).
- Grenze: das allererste Laden der App prüft niemand. Empfehlung: eigene Domain am Worker statt
  `*.workers.dev` und in Cloudflare die Zertifikatsüberwachung (Certificate Transparency
  Monitoring) einschalten – dann fällt ein fremd ausgestelltes Zertifikat auf.

## Alternativ mit wrangler (braucht Node.js)

    npx wrangler login
    npx wrangler deploy

## In coremesh (Weboberfläche)

Export → Einstellungen → Ziele → neues Ziel, Art „Objektspeicher“, Anbieter „Cloudflare R2“:

| Feld | Wert |
|---|---|
| Account-ID | `b13e37b8f6be4158217f34c20c5d5239` |
| Bucket | `vuv` |
| Access Key ID / Secret | aus Schritt 2 |
| Adresse der Ablage | `https://vuv.camel-leipzig-14.workers.dev/` |
| Adresse der App | `https://vuv.camel-leipzig-14.workers.dev/app/` |

Dann „Verbindung prüfen“ und „Startdateien schreiben und aufräumen“ (lädt die App nach `app/`).
