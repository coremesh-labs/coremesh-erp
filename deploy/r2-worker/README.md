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
