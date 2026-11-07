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
//   POST /c/<id>                             bestätigen → e/<ms>-<id>-confirm (einmal je Kennung).
//        Gegen Linkprüfer der Mailprogramme: Absenden nur per Skript nach echtem Klick, frühestens
//        CONFIRM_MIN_SECONDS nach dem Seitenaufruf; verdächtige Aufrufe (automatisierter Browser,
//        Browserkennung, Netz eines Rechenzentrums bzw. Mailfilters) werden nur als „automatisch?“
//        vermerkt und schließen die Kennung nicht.
// Zwischenspeicher-Regeln kommen vom Server (Cache-Control beim Hochladen).
// Bindung: ABLAGE = der Bucket (wrangler.toml bzw. Einstellungen des Workers).

const ALLOWED = /^(i\/[A-Za-z0-9._-]+|[om]\/[0-9a-f]{64}|app\/[A-Za-z0-9._\/-]*)$/;
const MESSAGE = /^r\/[A-Za-z0-9_-]{16,64}$/;
const MAX_MESSAGE = 1024 * 1024; // 1 MB
const CONFIRM_ID = /^[A-Za-z0-9_-]{16,64}$/;
// Einstellbar als Variablen des Workers (Dashboard → Einstellungen → Variablen):
const CONFIRM_MIN_SECONDS = 2; // Mindestzeit zwischen Seitenaufruf und Klick
const CONFIRM_MAX_HOURS = 24; // so lange gilt eine aufgerufene Seite
const SUSPECT_AGENTS = "HeadlessChrome|PhantomJS|Puppeteer|Playwright|bot|crawl|spider|preview|scan|python|curl|wget|Go-http|Java/|okhttp|libwww";
const SUSPECT_NETS = "Microsoft|Amazon|Google Cloud|Google LLC|DigitalOcean|OVH|Hetzner|Linode|Akamai|Proofpoint|Mimecast|Barracuda|Cisco|Trend Micro|Sophos|Forcepoint|Zscaler|Palo Alto";
const MAX_SUSPECT = 5; // höchstens so viele verdächtige Bestätigungen je Kennung
// Vorgaben der Bestätigungsseite; k/<id> kann jeden Text ersetzen (title, text, button, done, again).
const CONFIRM_TEXT = {
  title: "Bestätigung",
  text: "Mit einem Klick bestätigen Sie den Erhalt.",
  button: "Bestätigen",
  done: "Vielen Dank – bestätigt.",
  again: "Das wurde bereits bestätigt – vielen Dank.",
  unknown: "Dieser Link ist ungültig oder abgelaufen.",
  privacy: "Gespeichert werden nur die Kennung, der Zeitpunkt, die Browserkennung und der Netzbetreiber.",
  retry: "Bitte noch einmal auf den Knopf klicken.",
  noscript: "Zum Bestätigen bitte JavaScript zulassen.",
};

function esc(s) {
  return String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);
}

// confirmPage: state = form | retry | done | again | unknown.
function confirmPage(info, state, status) {
  const t = { ...CONFIRM_TEXT, ...(info || {}) };
  const rows = [];
  if (t.from) rows.push(`<tr><th>Von</th><td>${esc(t.from)}</td></tr>`);
  if (t.subject) rows.push(`<tr><th>Betreff</th><td>${esc(t.subject)}</td></tr>`);
  if (t.sent) rows.push(`<tr><th>Gesendet</th><td>${esc(t.sent)}</td></tr>`);
  let main;
  if (state === "form" || state === "retry") {
    // Absenden nur per Skript nach echtem Klick (isTrusted); t = Zeitpunkt des Seitenaufrufs.
    main = `<p>${esc(t.text)}</p>${state === "retry" ? `<p class="err">${esc(t.retry)}</p>` : ""}
<form method="post" id="f"><input type="hidden" name="t" value="${Date.now()}"><input type="hidden" name="w" value="">
<button type="button" id="b" disabled>${esc(t.button)}</button></form><noscript><p class="err">${esc(t.noscript)}</p></noscript>
<script>(function(){var f=document.getElementById("f"),b=document.getElementById("b");b.disabled=false;
b.addEventListener("click",function(e){if(!e.isTrusted)return;b.disabled=true;f.w.value=navigator.webdriver?"1":"0";f.submit();});})();</script>`;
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
  let form;
  try {
    form = await request.formData();
  } catch {
    return confirmPage(info, "retry", 400);
  }
  const shown = Number(form.get("t") || "0");
  const age = Date.now() - shown;
  const minMs = Number(env.CONFIRM_MIN_SECONDS ?? CONFIRM_MIN_SECONDS) * 1000;
  const maxMs = Number(env.CONFIRM_MAX_HOURS ?? CONFIRM_MAX_HOURS) * 3600 * 1000;
  if (!shown || age < minMs || age > maxMs || form.get("w") === null || form.get("w") === "") {
    return confirmPage(info, "retry", 400); // ohne Seite, ohne Skript, zu schnell oder zu alt
  }
  const agent = (request.headers.get("User-Agent") || "").slice(0, 200);
  const net = String((request.cf && request.cf.asOrganization) || "").slice(0, 100);
  const suspect = [];
  if (form.get("w") === "1") suspect.push("automatisierter Browser");
  if (agent === "" || new RegExp(env.SUSPECT_AGENTS || SUSPECT_AGENTS, "i").test(agent)) suspect.push("Browserkennung");
  if (net && new RegExp(env.SUSPECT_NETS || SUSPECT_NETS, "i").test(net)) suspect.push("Netz " + net);
  const at = new Date().toISOString();
  const event = { kind: "confirm", id, at, agent, net, seconds: Math.round(age / 1000) };
  if (suspect.length) {
    event.suspect = suspect.join(", ");
    info.suspect_count = (info.suspect_count || 0) + 1;
    if (info.suspect_count > MAX_SUSPECT) {
      return confirmPage(info, "done", 200);
    }
  } else {
    info.confirmed_at = at;
  }
  let ms = Date.now();
  while ((await env.ABLAGE.head("e/" + ms + "-" + id + "-confirm")) !== null) {
    ms++; // zwei Klicks in derselben Millisekunde
  }
  await env.ABLAGE.put("e/" + ms + "-" + id + "-confirm", JSON.stringify(event), { httpMetadata: { contentType: "application/json" } });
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
