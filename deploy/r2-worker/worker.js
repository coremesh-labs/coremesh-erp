// Worker vor dem R2-Bucket der Ablage (coremesh export, Anbieter R2).
//
// Keine Schlüssel, kein Auflisten. Erlaubt sind:
//   GET  /i/<id>, /o/<sha256>, /m/<sha256>   Dateien der Ablage (verschlüsselt und signiert)
//   GET  /app/…                              die App (PWA), aus app/ im Bucket
//   GET  /                                   → /app/
//   POST /r/<id>                             Rückkanal: Nachricht eines Geräts an den Server
//        (cm1, Art message, verschlüsselt für den Server, signiert vom Gerät). Der Worker
//        prüft nur Form und Größe und legt sie in r/ ab; lesen kann er sie nicht, prüfen
//        (Gerät, Signatur, Berechtigung) tut der Server beim Abholen. Schon vorhanden: 200.
//   GET  /c/<id>                             Bestätigung (seit export 0.12.0, z. B. Empfang einer Mail):
//        Seite mit Knopf; Texte aus k/<id> (JSON, legt der Server an), sonst Vorgaben.
//   POST /c/<id>                             bestätigen → e/<ms>-<id>-confirm (einmal je Kennung);
//        Linkprüfer der Mailprogramme rufen nur GET auf und bestätigen daher nichts.
// Zwischenspeicher-Regeln kommen vom Server (Cache-Control beim Hochladen).
// Bindung: ABLAGE = der Bucket (wrangler.toml bzw. Einstellungen des Workers).

const ALLOWED = /^(i\/[A-Za-z0-9._-]+|[om]\/[0-9a-f]{64}|app\/[A-Za-z0-9._\/-]*)$/;
const MESSAGE = /^r\/[A-Za-z0-9_-]{16,64}$/;
const MAX_MESSAGE = 1024 * 1024; // 1 MB
const CONFIRM_ID = /^[A-Za-z0-9_-]{16,64}$/;
// Vorgaben der Bestätigungsseite; k/<id> kann jeden Text ersetzen (title, text, button, done, again).
const CONFIRM_TEXT = {
  title: "Bestätigung",
  text: "Mit einem Klick bestätigen Sie den Erhalt.",
  button: "Bestätigen",
  done: "Vielen Dank – bestätigt.",
  again: "Das wurde bereits bestätigt – vielen Dank.",
  unknown: "Dieser Link ist ungültig oder abgelaufen.",
  privacy: "Gespeichert werden nur die Kennung, der Zeitpunkt und die Browserkennung.",
};

function esc(s) {
  return String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);
}

// confirmPage: HTML ohne Skript; state = form | done | again | unknown.
function confirmPage(info, state, status) {
  const t = { ...CONFIRM_TEXT, ...(info || {}) };
  const rows = [];
  if (t.from) rows.push(`<tr><th>Von</th><td>${esc(t.from)}</td></tr>`);
  if (t.subject) rows.push(`<tr><th>Betreff</th><td>${esc(t.subject)}</td></tr>`);
  if (t.sent) rows.push(`<tr><th>Gesendet</th><td>${esc(t.sent)}</td></tr>`);
  let main;
  if (state === "form") {
    main = `<p>${esc(t.text)}</p><form method="post"><button type="submit">${esc(t.button)}</button></form>`;
  } else {
    main = `<p class="${state === "unknown" ? "err" : "ok"}">${esc(t[state])}</p>`;
  }
  const html = `<!DOCTYPE html><html lang="de"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="referrer" content="no-referrer"><meta name="robots" content="noindex"><title>${esc(t.title)}</title>
<style>:root{color-scheme:light dark}body{font-family:system-ui,Arial,sans-serif;max-width:34rem;margin:3rem auto;padding:0 1rem;line-height:1.5}
table{border-collapse:collapse;margin:1rem 0}th{text-align:left;padding:.2rem 1rem .2rem 0;font-weight:600}td{padding:.2rem 0}
button{font-size:1.1rem;padding:.7rem 1.4rem;border-radius:8px;border:0;background:#2f6fd6;color:#fff;cursor:pointer}
.ok{color:#1a7f37;font-weight:600}.err{color:#b42318}small{color:#777}</style></head>
<body><h1>${esc(t.title)}</h1>${rows.length ? "<table>" + rows.join("") + "</table>" : ""}${main}<p><small>${esc(t.privacy)}</small></p></body></html>`;
  return new Response(html, { status, headers: { "Content-Type": "text/html; charset=utf-8", "Cache-Control": "no-store", "X-Content-Type-Options": "nosniff" } });
}

// confirm: GET zeigt die Seite, POST bestätigt (einmal; vermerkt in k/<id>).
async function confirm(request, env, id) {
  const k = CONFIRM_ID.test(id) ? await env.ABLAGE.get("k/" + id) : null;
  if (k === null) {
    return confirmPage(null, "unknown", 404);
  }
  let info = {};
  try {
    info = JSON.parse(await k.text());
  } catch {}
  if (info.confirmed_at) {
    return confirmPage(info, "again", 200);
  }
  if (request.method !== "POST") {
    return confirmPage(info, "form", 200);
  }
  const at = new Date().toISOString();
  const body = JSON.stringify({ kind: "confirm", id, at, agent: (request.headers.get("User-Agent") || "").slice(0, 200) });
  await env.ABLAGE.put("e/" + Date.now() + "-" + id + "-confirm", body, { httpMetadata: { contentType: "application/json" } });
  info.confirmed_at = at;
  await env.ABLAGE.put("k/" + id, JSON.stringify(info), { httpMetadata: { contentType: "application/json" } });
  return confirmPage(info, "done", 200);
}

// postMessage: Form prüfen (cm1-Kopf: Art message, Pfad = Adresse, signiert), ablegen.
async function postMessage(request, env, key) {
  const len = Number(request.headers.get("Content-Length") || "0");
  if (len > MAX_MESSAGE) {
    return new Response("Zu groß", { status: 413 });
  }
  const body = new Uint8Array(await request.arrayBuffer());
  if (body.length > MAX_MESSAGE) {
    return new Response("Zu groß", { status: 413 });
  }
  const magic = new TextDecoder().decode(body.subarray(0, 4));
  if (body.length < 8 || magic !== "cm1\n") {
    return new Response("Kein cm1", { status: 400 });
  }
  const hlen = new DataView(body.buffer, body.byteOffset + 4, 4).getUint32(0);
  if (hlen > 65536 || body.length < 8 + hlen) {
    return new Response("Kopf", { status: 400 });
  }
  let head;
  try {
    head = JSON.parse(new TextDecoder().decode(body.subarray(8, 8 + hlen)));
  } catch {
    return new Response("Kopf", { status: 400 });
  }
  if (head.kind !== "message" || head.path !== key || !head.signed_by || !head.key) {
    return new Response("Keine Nachricht", { status: 400 });
  }
  if ((await env.ABLAGE.head(key)) !== null) {
    return new Response("Schon da", { status: 200 }); // zweiter Versuch derselben Nachricht
  }
  await env.ABLAGE.put(key, body, { httpMetadata: { contentType: "application/octet-stream" } });
  return new Response("Angenommen", { status: 201 });
}

export default {
  async fetch(request, env) {
    const url = new URL(request.url);
    if (url.pathname.startsWith("/c/") && (request.method === "GET" || request.method === "POST")) {
      return confirm(request, env, url.pathname.slice(3));
    }
    if (request.method === "POST") {
      const key = decodeURIComponent(url.pathname).replace(/^\/+/, "");
      if (!MESSAGE.test(key)) {
        return new Response("Nicht gefunden", { status: 404 });
      }
      return postMessage(request, env, key);
    }
    if (request.method !== "GET" && request.method !== "HEAD") {
      return new Response("Nicht erlaubt", { status: 405, headers: { Allow: "GET, HEAD, POST" } });
    }
    let key = decodeURIComponent(url.pathname).replace(/^\/+/, "");
    if (key === "" || key === "app") {
      return Response.redirect(url.origin + "/app/", 302);
    }
    if (key.startsWith("app/") && (key.endsWith("/") || key === "app/")) {
      key += "index.html";
    }
    if (!ALLOWED.test(key) || key.includes("..")) {
      return new Response("Nicht gefunden", { status: 404 });
    }
    const obj = await env.ABLAGE.get(key, { onlyIf: request.headers, range: request.headers });
    if (obj === null) {
      return new Response("Nicht gefunden", { status: 404 });
    }
    const headers = new Headers();
    obj.writeHttpMetadata(headers);
    headers.set("ETag", obj.httpEtag);
    headers.set("X-Content-Type-Options", "nosniff");
    if (!headers.has("Cache-Control")) {
      headers.set("Cache-Control", "no-cache");
    }
    if (!("body" in obj)) {
      return new Response(null, { status: 304, headers });
    }
    let status = 200;
    if (obj.range && request.headers.has("Range")) {
      status = 206;
      const r = obj.range;
      const start = r.offset ?? 0;
      const end = r.length !== undefined ? start + r.length - 1 : obj.size - 1;
      headers.set("Content-Range", `bytes ${start}-${end}/${obj.size}`);
    }
    return new Response(request.method === "HEAD" ? null : obj.body, { status, headers });
  },
};
