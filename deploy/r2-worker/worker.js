// Worker vor dem R2-Bucket der Ablage (coremesh export, Anbieter R2).
//
// Liest nur – keine Schlüssel, kein Auflisten. Erlaubt sind:
//   /i/<id>, /o/<sha256>, /m/<sha256>   Dateien der Ablage (verschlüsselt und signiert)
//   /app/…                              die App (PWA), aus app/ im Bucket
//   /                                   → /app/
// Zwischenspeicher-Regeln kommen vom Server (Cache-Control beim Hochladen).
// Bindung: ABLAGE = der Bucket (wrangler.toml bzw. Einstellungen des Workers).

const ALLOWED = /^(i\/[A-Za-z0-9._-]+|[om]\/[0-9a-f]{64}|app\/[A-Za-z0-9._\/-]*)$/;

export default {
  async fetch(request, env) {
    if (request.method !== "GET" && request.method !== "HEAD") {
      return new Response("Nur lesen", { status: 405, headers: { Allow: "GET, HEAD" } });
    }
    const url = new URL(request.url);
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
