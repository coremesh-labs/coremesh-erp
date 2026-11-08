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
//
// Sicherheit (seit export 0.18.0):
//   Signierte Abrufe: die App schickt bei i/, o/, m/ den Kopf X-CM1-Signatur: "<Gerät> <Zeit ms>
//   <Signatur>" (Ed25519 über "cm1-get\n<Gerät>\n<Pfad>\n<Zeit>"). Der Worker prüft gegen
//   w/geraete.json (legt der Server ab: aktive Geräte, Regeln des Ziels). Falsche Signatur,
//   unbekanntes oder gesperrtes Gerät, Zeit außerhalb des Fensters → 403 und Meldung unter s/.
//   Regel "REQUIRED": o/ und m/ nur noch signiert. i/ und app/ gehen immer ohne (Einrichtung).
//   TLS-Merkmale: je Gerät die angebotenen Verschlüsselungsverfahren (w/tls/<Gerät>); neue Liste
//   bei gleicher Browserkennung → Warnung (Abfang-Proxy?), sonst Hinweis. In den ersten
//   LEARN_DAYS Tagen nur Hinweise (Chrome mischt zufällige GREASE-Werte ein; der Worker lernt sie).
//   Meldungen holt der Server ab (s/…), w/ und s/ sind von außen nicht lesbar.
// Zwischenspeicher-Regeln kommen vom Server (Cache-Control beim Hochladen).
// Bindung: ABLAGE = der Bucket (wrangler.toml bzw. Einstellungen des Workers).

const ALLOWED = /^(i\/[A-Za-z0-9._-]+|[om]\/[0-9a-f]{64}|app\/[A-Za-z0-9._\/-]*)$/;
const MESSAGE = /^r\/[A-Za-z0-9_-]{16,64}$/;
const MAX_MESSAGE = 12 * 1024 * 1024; // 12 MB (Bilder und PDFs aus dem Modul „Melden“, export 0.19.0)
const CONFIRM_ID = /^[A-Za-z0-9_-]{16,64}$/;
// Einstellbar als Variablen des Workers (Dashboard → Einstellungen → Variablen):
const CONFIRM_MIN_SECONDS = 2; // Mindestzeit zwischen Seitenaufruf und Klick
const CONFIRM_MAX_HOURS = 24; // so lange gilt eine aufgerufene Seite
const SUSPECT_AGENTS = "HeadlessChrome|PhantomJS|Puppeteer|Playwright|bot|crawl|spider|preview|scan|python|curl|wget|Go-http|Java/|okhttp|libwww";
const SUSPECT_NETS = "Microsoft|Amazon|Google Cloud|Google LLC|DigitalOcean|OVH|Hetzner|Linode|Akamai|Proofpoint|Mimecast|Barracuda|Cisco|Trend Micro|Sophos|Forcepoint|Zscaler|Palo Alto";
const MAX_SUSPECT = 5; // höchstens so viele verdächtige Bestätigungen je Kennung
const SIG_HEADER = "X-CM1-Signatur";
const LEARN_DAYS = 7; // TLS-Merkmale: so lange nur Hinweise
const MAX_FPS = 32; // gemerkte TLS-Listen je Gerät
const ALARM_REPEAT_MS = 10 * 60 * 1000; // gleiche Meldung höchstens alle 10 Minuten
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

// ---------- Sicherheit ----------

let config = { at: 0, cfg: null };
const pubKeys = new Map(); // Gerät → CryptoKey
const tlsState = new Map(); // Gerät → {at, state}
const recentAlarms = new Map(); // Kennung → Zeitpunkt

async function workerConfig(env) {
  if (Date.now() - config.at < 60000) return config.cfg;
  let cfg = null;
  const o = await env.ABLAGE.get("w/geraete.json");
  if (o !== null) {
    try {
      cfg = await o.json();
    } catch {}
  }
  config = { at: Date.now(), cfg };
  return cfg;
}

function b64url(s) {
  const b = atob(s.replace(/-/g, "+").replace(/_/g, "/") + "===".slice((s.length + 3) % 4));
  return Uint8Array.from(b, (c) => c.charCodeAt(0));
}

async function deviceKey(name, pub) {
  const k = name + " " + pub;
  if (!pubKeys.has(k)) {
    pubKeys.set(k, await crypto.subtle.importKey("raw", b64url(pub), { name: "Ed25519" }, false, ["verify"]));
  }
  return pubKeys.get(k);
}

function requestInfo(request) {
  const cf = request.cf || {};
  return {
    agent: (request.headers.get("User-Agent") || "").slice(0, 300),
    netz: String(cf.asOrganization || "").slice(0, 120),
    land: String(cf.country || "").slice(0, 8),
  };
}

// alarm: Meldung unter s/ ablegen (gleiche Meldung höchstens alle 10 Minuten je Worker-Instanz).
async function alarm(env, request, a, dedupe) {
  const now = Date.now();
  const last = recentAlarms.get(dedupe);
  if (last && now - last < ALARM_REPEAT_MS) return;
  recentAlarms.set(dedupe, now);
  const body = { ...requestInfo(request), ...a, zeit: new Date(now).toISOString() };
  const id = crypto.randomUUID().slice(0, 8);
  await env.ABLAGE.put("s/" + now + "-" + id + ".json", JSON.stringify(body), { httpMetadata: { contentType: "application/json" } });
}

function deny(text) {
  return new Response(text, { status: 403, headers: { "Cache-Control": "no-store" } });
}

// checkSignature: null = in Ordnung, sonst die Antwort (403).
async function checkSignature(request, env, ctx, key) {
  const cfg = await workerConfig(env);
  const rules = (cfg && cfg.regeln) || {};
  if (!cfg || rules.signatur === "OFF") return null;
  const header = request.headers.get(SIG_HEADER);
  const info = requestInfo(request);
  if (!header) {
    if (rules.signatur === "REQUIRED" && /^[om]\//.test(key)) {
      ctx.waitUntil(alarm(env, request, { art: "UNSIGNED", gewicht: "INFO", grund: "Abruf ohne Signatur abgelehnt", pfad: key }, "u|" + info.agent + "|" + info.netz));
      return deny("Signatur fehlt");
    }
    return null;
  }
  const [dev, time, sig] = header.split(" ");
  const pub = dev && cfg.geraete ? cfg.geraete[dev] : undefined;
  if (!pub) {
    ctx.waitUntil(alarm(env, request, { art: "UNKNOWN_DEVICE", gewicht: "WARN", grund: "Gerät unbekannt oder gesperrt", key: dev, pfad: key }, "d|" + dev));
    return deny("Gerät unbekannt");
  }
  const window = Number(rules.fenster_s || 300) * 1000;
  if (!/^\d+$/.test(time || "") || Math.abs(Date.now() - Number(time)) > window) {
    ctx.waitUntil(alarm(env, request, { art: "TIME", gewicht: "INFO", grund: "Zeitstempel außerhalb des Zeitfensters (Uhr des Geräts falsch oder alte Anfrage wiederholt)", key: dev, pfad: key,
      mehr: { zeit_geraet: time } }, "t|" + dev));
    return deny("Zeit");
  }
  let ok = false;
  try {
    const text = new TextEncoder().encode("cm1-get\n" + dev + "\n" + key + "\n" + time);
    ok = await crypto.subtle.verify({ name: "Ed25519" }, await deviceKey(dev, pub), b64url(sig || ""), text);
  } catch {
    ok = false;
  }
  if (!ok) {
    ctx.waitUntil(alarm(env, request, { art: "SIGNATURE", gewicht: "WARN", grund: "Signatur des Abrufs falsch (veränderte Anfrage?)", key: dev, pfad: key }, "s|" + dev + "|" + key));
    return deny("Signatur");
  }
  if (rules.tls) ctx.waitUntil(watchTls(env, request, dev, key));
  return null;
}

// watchTls: angebotene Verschlüsselungsverfahren je Gerät; neue Liste bei gleicher Browserkennung → Warnung.
async function watchTls(env, request, dev, key) {
  const cf = request.cf || {};
  if (!cf.tlsClientCiphersSha1) return;
  const fp = (cf.tlsVersion || "") + "|" + cf.tlsClientCiphersSha1;
  const agent = (request.headers.get("User-Agent") || "").slice(0, 300);
  const path = "w/tls/" + encodeURIComponent(dev) + ".json";
  let cached = tlsState.get(dev);
  if (!cached || Date.now() - cached.at > ALARM_REPEAT_MS) {
    const o = await env.ABLAGE.get(path);
    let state = null;
    if (o !== null) {
      try {
        state = await o.json();
      } catch {}
    }
    cached = { at: Date.now(), state };
    tlsState.set(dev, cached);
  }
  const st = cached.state;
  if (!st) {
    cached.state = { seit: Date.now(), agent, fps: [fp] };
    await env.ABLAGE.put(path, JSON.stringify(cached.state));
    return;
  }
  if (st.fps.includes(fp)) {
    if (st.agent !== agent) {
      st.agent = agent;
      await env.ABLAGE.put(path, JSON.stringify(st));
    }
    return;
  }
  const learning = Date.now() - st.seit < LEARN_DAYS * 86400000;
  const sameAgent = st.agent === agent;
  await alarm(env, request, {
    art: "TLS", gewicht: sameAgent && !learning ? "WARN" : "INFO", key: dev, pfad: key,
    grund: sameAgent ? "Andere Verschlüsselungsverfahren bei gleicher Browserkennung (Abfang-Proxy?)" + (learning ? " – Lernphase" : "")
      : "Andere Verschlüsselungsverfahren, Browserkennung ebenfalls geändert (Update?)",
    mehr: { vorher: st.fps.length + " bekannte Listen", neu: fp, browser_vorher: st.agent },
  }, "tls|" + dev + "|" + fp);
  st.fps = [fp, ...st.fps].slice(0, MAX_FPS);
  st.agent = agent;
  await env.ABLAGE.put(path, JSON.stringify(st));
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
  async fetch(request, env, ctx) {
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
    if (!key.startsWith("app/")) {
      const denied = await checkSignature(request, env, ctx, key);
      if (denied) return denied;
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
