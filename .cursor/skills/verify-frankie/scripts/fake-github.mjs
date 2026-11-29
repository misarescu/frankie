#!/usr/bin/env node
// fake-github: the one stand-in verify-frankie puts behind the control plane
// for the issue endpoints that editing a spec uses (M12, D153, D157). It
// speaks the part of GitHub's REST API the connector reads and writes:
//
//   GET   /repos/{owner}/{repo}/issues/{n}            the issue, with updated_at
//   PATCH /repos/{owner}/{repo}/issues/{n}            body and state; bumps updated_at
//   POST  /repos/{owner}/{repo}/issues/{n}/comments   recorded, listed below
//
// and, for the person who plays "someone else edits the issue on GitHub":
//
//   POST /_control/edit/{owner}/{repo}/{n}   {"body": "..."}  edits the body, bumps updated_at
//   GET  /_control/state                     every issue and the comments Frankie posted
//
// Usage: node fake-github.mjs <port>. State lives in memory for the life of
// the process. The issues below are the ones scripts/seed-spec-edit.sql
// points vfy-23, vfy-24 and vfy-25 at: keep both in step.
import http from "node:http";

const port = Number(process.argv[2]);
if (!port) {
  console.error("usage: fake-github.mjs <port>");
  process.exit(2);
}

const repo = "verify/demo";
const t0 = "2026-11-28T09:00:00Z";
const issues = new Map(
  [
    [101, "Filter todos by tag", "Users can filter the todo list by tag.\n\nTouches `internal/todo/list.go`."],
    [102, "Export todos as CSV", "Add GET /todos.csv returning every todo as CSV."],
    [103, "Soft-delete todos", "Deleting a todo marks it deleted instead of removing the row."],
  ].map(([number, title, body]) => [number, { number, title, body, state: "open", updated_at: t0, comments: [] }]),
);

let last = Date.parse(t0);
// bump gives each change a strictly later second, like GitHub's updated_at.
function bump(issue) {
  last = Math.max(last + 1000, Math.floor(Date.now() / 1000) * 1000);
  issue.updated_at = new Date(last).toISOString().replace(/\.\d{3}Z$/, "Z");
}

const json = (res, code, body) => {
  res.writeHead(code, { "Content-Type": "application/json" });
  res.end(JSON.stringify(body));
};

const wire = (i) => ({
  number: i.number,
  title: i.title,
  body: i.body,
  state: i.state,
  html_url: `https://github.com/${repo}/issues/${i.number}`,
  repository_url: `http://127.0.0.1:${port}/repos/${repo}`,
  updated_at: i.updated_at,
  user: { login: "verify-seed" },
  labels: [{ name: "factory" }],
});

async function readJSON(req) {
  const chunks = [];
  for await (const c of req) chunks.push(c);
  const text = Buffer.concat(chunks).toString("utf8");
  return text ? JSON.parse(text) : {};
}

http
  .createServer(async (req, res) => {
    const url = new URL(req.url, `http://127.0.0.1:${port}`);
    const issue = /^\/repos\/verify\/demo\/issues\/(\d+)(\/comments)?$/.exec(url.pathname);
    const control = /^\/_control\/edit\/verify\/demo\/(\d+)$/.exec(url.pathname);
    try {
      if (url.pathname === "/_control/state") {
        return json(res, 200, [...issues.values()]);
      }
      if (control && req.method === "POST") {
        const i = issues.get(Number(control[1]));
        if (!i) return json(res, 404, { message: "Not Found" });
        i.body = (await readJSON(req)).body ?? i.body;
        bump(i);
        return json(res, 200, wire(i));
      }
      if (issue) {
        const i = issues.get(Number(issue[1]));
        if (!i) return json(res, 404, { message: "Not Found" });
        if (issue[2]) {
          if (req.method !== "POST") return json(res, 405, { message: "Method Not Allowed" });
          i.comments.push((await readJSON(req)).body ?? "");
          return json(res, 201, { id: i.comments.length });
        }
        if (req.method === "GET") return json(res, 200, wire(i));
        if (req.method === "PATCH") {
          const patch = await readJSON(req);
          if (typeof patch.body === "string") i.body = patch.body;
          if (typeof patch.state === "string") i.state = patch.state;
          bump(i);
          return json(res, 200, wire(i));
        }
      }
      json(res, 404, { message: "Not Found" });
    } catch (e) {
      json(res, 500, { message: String(e) });
    }
  })
  .listen(port, "127.0.0.1", () => console.log(`fake-github on 127.0.0.1:${port}`));
