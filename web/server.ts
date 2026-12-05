// Serves the web UI and proxies /api to the control plane, so the browser
// talks to one origin (no CORS), cookies and OAuth redirects pass through
// untouched (D147), and server-sent events stream through. Every other path
// is the app (M9, D141): the router reads the URL in the browser.
import index from "./index.html";

function rightmostHeaderValue(raw: string | null): string {
  if (!raw) return "";
  const parts = raw.split(",").map((s) => s.trim()).filter(Boolean);
  return parts.at(-1) ?? "";
}

// Frankie is never framed (M20.1, D263): a preview runs unreviewed code on a
// sibling host of the same site, and a framed Frankie could be clicked for a
// reviewer. Every response of the app and of the proxied /api carries both
// headers; the control plane sets them too.
const FRAME_HEADERS: Record<string, string> = {
  "content-security-policy": "frame-ancestors 'none'",
  "x-frame-options": "DENY",
};

export function withFrameHeaders(h: Headers): Headers {
  const out = new Headers(h);
  for (const [k, v] of Object.entries(FRAME_HEADERS)) out.set(k, v);
  return out;
}

// Bun closes connections idle for idleTimeout seconds (default 10). Event
// streams are quiet for minutes while a toolchain builds, so they are exempt.
export function createServer(
  controlplaneURL: string,
  port: number,
  opts: { idleTimeout?: number; trustProxy?: boolean } = {},
) {
  const trustProxy = opts.trustProxy ?? (process.env.TRUST_PROXY === "true" || process.env.TRUST_PROXY === "1");
  // The HTML bundle can only be a route's value, so headers cannot be set on
  // it directly: it is served by a loopback server that the app route reads.
  // Bundled once and minified in production. In development Bun bundles on
  // each change, without hot module replacement: its module format breaks
  // TanStack Router's circular imports (router-core's router.js and
  // load-client.js), and the app renders nothing.
  const bundle = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    development: process.env.NODE_ENV === "production" ? false : { hmr: false },
    routes: { "/*": index },
  });
  const app = Bun.serve({
    port,
    idleTimeout: opts.idleTimeout,
    routes: {
      "/api/*": async (req, server) => {
        const url = new URL(req.url);
        const headers = new Headers(req.headers);
        const peerIP = server.requestIP(req)?.address ?? "";
        // Never forward client-spoofable alternate IP headers (e.g. when behind
        // a non-Cloudflare Ingress that passes CF-Connecting-IP through).
        headers.delete("cf-connecting-ip");
        headers.delete("true-client-ip");
        headers.delete("x-real-ip");
        if (trustProxy) {
          const proto = rightmostHeaderValue(headers.get("x-forwarded-proto")) || url.protocol.replace(/:$/, "");
          headers.set("x-forwarded-proto", proto);
          const host = rightmostHeaderValue(headers.get("x-forwarded-host")) || req.headers.get("host") || url.host;
          headers.set("x-forwarded-host", host);
          const clientIP = rightmostHeaderValue(headers.get("x-forwarded-for")) || peerIP;
          if (clientIP) {
            headers.set("x-forwarded-for", clientIP);
          } else {
            headers.delete("x-forwarded-for");
          }
        } else {
          // Direct connection: never trust client-supplied forwarding headers so
          // rate limits and origin/scheme checks cannot be spoofed.
          headers.set("x-forwarded-proto", url.protocol.replace(/:$/, ""));
          headers.set("x-forwarded-host", req.headers.get("host") || url.host);
          if (peerIP) {
            headers.set("x-forwarded-for", peerIP);
          } else {
            headers.delete("x-forwarded-for");
          }
        }
        let upstream: Response;
        try {
          upstream = await fetch(controlplaneURL + url.pathname + url.search, {
            method: req.method,
            headers,
            body: req.method === "GET" || req.method === "HEAD" ? undefined : req.body,
            redirect: "manual",
            signal: req.signal,
          });
        } catch (e) {
          // The UI tells the control plane being down from an API error by this.
          return new Response(`the control plane is not reachable: ${(e as Error).message}\n`, { status: 502, headers: withFrameHeaders(new Headers()) });
        }
        if (upstream.headers.get("content-type")?.startsWith("text/event-stream")) server.timeout(req, 0);
        // Pass the body and headers (including Set-Cookie and Location) straight through.
        return new Response(upstream.body, { status: upstream.status, headers: withFrameHeaders(upstream.headers) });
      },
      "/healthz": () => new Response("ok\n", { headers: withFrameHeaders(new Headers()) }),
      "/*": async (req) => {
        const url = new URL(req.url);
        const headers = new Headers(req.headers);
        headers.delete("accept-encoding");
        headers.delete("host");
        headers.delete("cookie");
        const r = await fetch(bundle.url.origin + url.pathname + url.search, {
          method: req.method,
          headers,
          redirect: "manual",
          signal: req.signal,
        });
        const out = withFrameHeaders(r.headers);
        out.delete("content-encoding");
        return new Response(r.body, { status: r.status, headers: out });
      },
    },
  });
  const stop = app.stop.bind(app);
  app.stop = (closeActiveConnections?: boolean) => {
    void bundle.stop(closeActiveConnections);
    return stop(closeActiveConnections);
  };
  return app;
}

if (import.meta.main) {
  const cp = process.env.CONTROLPLANE_URL ?? "http://localhost:8080";
  const server = createServer(cp, Number(process.env.PORT ?? 3000));
  console.log(JSON.stringify({ msg: "serving", url: server.url.href, controlplane: cp }));
}
