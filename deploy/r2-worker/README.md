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

## Nachverfolgung von Mails (seit export 0.12.0, mail 0.5.0)

- `GET /t/<Kennung>.png` – liefert das Signaturbild des Postfachs (`s/<sha256>.<ext>`) bzw. ein
  unsichtbares Pixel und legt ein Ereignis `e/<ms>-<Kennung>-open` ab.
- `POST /c/<Kennung>` – Empfangsbestätigung von der Seite `app/receipt.html` (Knopf, kein bloßer
  Linkaufruf – Linkprüfer der Mailprogramme lösen nichts aus) → `e/<ms>-<Kennung>-confirm`.

Ereignisse gibt es nur für Kennungen, die der Server beim Senden angelegt hat (`k/<Kennung>`),
höchstens 50 je Kennung. Der Server holt `e/` ab und löscht die Einträge. Gespeichert werden
Kennung, Zeitpunkt und Browserkennung, keine IP-Adresse.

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
