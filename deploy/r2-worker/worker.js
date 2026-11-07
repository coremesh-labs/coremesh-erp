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
//   GET  /t/<id>.png                         Nachverfolgung einer Mail (seit export 0.12.0): liefert das
//        Signaturbild (bzw. ein unsichtbares Pixel) und legt e/<ms>-<id>-open ab – nur für
//        Kennungen, die der Server beim Senden als k/<id> angelegt hat.
//   POST /c/<id>                             Empfangsbestätigung (Seite app/receipt.html) → e/<ms>-<id>-confirm
// Zwischenspeicher-Regeln kommen vom Server (Cache-Control beim Hochladen).
// Bindung: ABLAGE = der Bucket (wrangler.toml bzw. Einstellungen des Workers).

const ALLOWED = /^(i\/[A-Za-z0-9._-]+|[om]\/[0-9a-f]{64}|app\/[A-Za-z0-9._\/-]*)$/;
const MESSAGE = /^r\/[A-Za-z0-9_-]{16,64}$/;
const MAX_MESSAGE = 1024 * 1024; // 1 MB
const TRACK_ID = /^[A-Za-z0-9_-]{16,64}$/;
const MAX_EVENTS = 50; // je Kennung höchstens so viele Ereignisse (Schutz vor Missbrauch)
// 1×1 transparentes PNG
const PIXEL = Uint8Array.from(atob("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="), (c) => c.charCodeAt(0));

// trackEvent: Ereignis zu einer bekannten Kennung ablegen; liefert k/<id> (JSON) oder null.
async function trackEvent(env, id, kind, request) {
  const k = await env.ABLAGE.get("k/" + id);
  if (k === null) {
    return null;
  }
  let info = {};
  try {
    info = JSON.parse(await k.text());
  } catch {}
  const listed = await env.ABLAGE.list({ prefix: "e/", limit: 1000 });
  const mine = listed.objects.filter((o) => o.key.includes("-" + id + "-")).length;
  if (mine < MAX_EVENTS) {
    const body = JSON.stringify({ kind, id, at: new Date().toISOString(), agent: (request.headers.get("User-Agent") || "").slice(0, 200) });
    await env.ABLAGE.put("e/" + Date.now() + "-" + id + "-" + kind, body, { httpMetadata: { contentType: "application/json" } });
  }
  return info;
}

// trackImage: Signaturbild der Mail (s/… aus k/<id>) bzw. Pixel; nie zwischenspeichern.
async function trackImage(env, id, request) {
  const headers = new Headers({ "Cache-Control": "no-store, max-age=0", "X-Content-Type-Options": "nosniff" });
  const info = TRACK_ID.test(id) ? await trackEvent(env, id, "open", request) : null;
  if (info && info.img && /^s\/[0-9a-f]{64}\.(png|jpg|gif)$/.test(info.img)) {
    const obj = await env.ABLAGE.get(info.img);
    if (obj !== null) {
      obj.writeHttpMetadata(headers);
      headers.set("Cache-Control", "no-store, max-age=0");
      return new Response(request.method === "HEAD" ? null : obj.body, { status: 200, headers });
    }
  }
  headers.set("Content-Type", "image/png");
  return new Response(request.method === "HEAD" ? null : PIXEL, { status: 200, headers });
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
    if (request.method === "POST" && url.pathname.startsWith("/c/")) {
      const id = url.pathname.slice(3);
      if (!TRACK_ID.test(id) || (await trackEvent(env, id, "confirm", request)) === null) {
        return new Response("Unbekannte Kennung", { status: 404 });
      }
      return new Response("Bestätigt", { status: 201 });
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
    const track = /^t\/([A-Za-z0-9_-]+)\.(png|gif|jpg)$/.exec(key);
    if (track) {
      return trackImage(env, track[1], request);
    }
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
