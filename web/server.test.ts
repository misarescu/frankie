import { describe, expect, test } from "bun:test";
import { createServer } from "./server";

describe("web /api proxy (D147)", () => {
  test("strips spoofed forwarding headers when trustProxy is disabled", async () => {
    let seenProto: string | null = null;
    let seenHost: string | null = null;
    let seenXFF: string | null = null;
    let seenCF: string | null = null;
    const upstream = Bun.serve({
      port: 0,
      fetch(req) {
        seenProto = req.headers.get("x-forwarded-proto");
        seenHost = req.headers.get("x-forwarded-host");
        seenXFF = req.headers.get("x-forwarded-for");
        seenCF = req.headers.get("cf-connecting-ip");
        return new Response("ok");
      },
    });
    const web = createServer(upstream.url.origin, 0);
    try {
      const resp = await fetch(`${web.url.origin}/api/auth/login`, {
        headers: {
          "X-Forwarded-Proto": "https",
          "X-Forwarded-Host": "evil.example.com",
          "X-Forwarded-For": "203.0.113.99",
          "CF-Connecting-IP": "198.51.100.77",
        },
      });
      expect(resp.status).toBe(200);
      expect(seenProto).toBe("http");
      expect(seenHost).toBe(web.url.host);
      expect(seenXFF).not.toBe("203.0.113.99");
      expect(seenCF).toBeNull();
    } finally {
      web.stop(true);
      upstream.stop(true);
    }
  });

  test("strips CF-Connecting-IP and passes rightmost forwarded headers when trustProxy is enabled", async () => {
    let seenProto: string | null = null;
    let seenHost: string | null = null;
    let seenXFF: string | null = null;
    let seenCF: string | null = null;
    let seenRealIP: string | null = null;
    const upstream = Bun.serve({
      port: 0,
      fetch(req) {
        const u = new URL(req.url);
        seenProto = req.headers.get("x-forwarded-proto");
        seenHost = req.headers.get("x-forwarded-host");
        seenXFF = req.headers.get("x-forwarded-for");
        seenCF = req.headers.get("cf-connecting-ip");
        seenRealIP = req.headers.get("x-real-ip");
        if (u.pathname === "/api/auth/sso/google/start") {
          const headers = new Headers({ Location: "https://accounts.google.com/o/oauth2/v2/auth?state=abc" });
          headers.append("Set-Cookie", "frankie_oauth_state=signed; Path=/api/auth/sso; HttpOnly; SameSite=Lax");
          return new Response(null, { status: 302, headers });
        }
        return new Response("ok");
      },
    });
    const web = createServer(upstream.url.origin, 0, { trustProxy: true });
    try {
      const resp = await fetch(`${web.url.origin}/api/auth/sso/google/start`, {
        redirect: "manual",
        headers: {
          "X-Forwarded-Proto": "http, https",
          "X-Forwarded-Host": "evil.example.com, frankie.example.com",
          "X-Forwarded-For": "198.51.100.1, 203.0.113.42",
          "CF-Connecting-IP": "198.51.100.77",
          "X-Real-IP": "198.51.100.88",
        },
      });
      expect(resp.status).toBe(302);
      expect(resp.headers.get("location")).toBe("https://accounts.google.com/o/oauth2/v2/auth?state=abc");
      expect(resp.headers.get("set-cookie")).toContain("frankie_oauth_state=signed");
      expect(seenProto).toBe("https");
      expect(seenHost).toBe("frankie.example.com");
      expect(seenXFF).toBe("203.0.113.42");
      expect(seenCF).toBeNull();
      expect(seenRealIP).toBeNull();
    } finally {
      web.stop(true);
      upstream.stop(true);
    }
  });
});

// M18: index.html is bundled when the server starts; a file it names that the
// image leaves out makes every page an empty 200 (3d747d5's favicon.svg).
describe("web image", () => {
  test("ships every local file index.html references", async () => {
    const html = await Bun.file(new URL("./index.html", import.meta.url)).text();
    const dockerfile = await Bun.file(new URL("../deploy/images/web/Dockerfile", import.meta.url)).text();
    const copied = dockerfile.split("\n").filter((l) => l.startsWith("COPY ")).flatMap((l) => l.split(/\s+/).slice(1, -1)).map((p) => p.replace(/^web\//, ""));
    const refs = [...html.matchAll(/(?:href|src)="\.\/([^"]+)"/g)].map((m) => m[1]!);
    expect(refs.length).toBeGreaterThan(0);
    for (const ref of refs) {
      expect(copied.some((c) => ref === c || ref.startsWith(c.replace(/\/?$/, "/")))).toBe(true);
    }
  });
});

// M20.1 (D263): a preview shares Frankie's site, so Frankie is never framed.
describe("web frame headers (M20.1)", () => {
  test("the app, the proxied /api and the error answer all refuse framing", async () => {
    const upstream = Bun.serve({ port: 0, fetch: () => new Response("ok", { headers: { "Content-Security-Policy": "default-src 'self'" } }) });
    const web = createServer(upstream.url.origin, 0);
    const down = createServer("http://127.0.0.1:1", 0);
    try {
      for (const [origin, path] of [[web.url.origin, "/"], [web.url.origin, "/projects/x/board"], [web.url.origin, "/api/me"], [web.url.origin, "/healthz"], [down.url.origin, "/api/me"]] as const) {
        const resp = await fetch(origin + path);
        expect(resp.headers.get("x-frame-options")).toBe("DENY");
        expect(resp.headers.get("content-security-policy")).toBe("frame-ancestors 'none'");
      }
      const app = await fetch(`${web.url.origin}/`);
      expect(app.status).toBe(200);
      expect(await app.text()).toContain("<script");
    } finally {
      web.stop(true);
      down.stop(true);
      upstream.stop(true);
    }
  });
});
