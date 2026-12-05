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
// It also holds verify/demo's git, for the workflow and role editor (M14, D169):
// a repository with a few `.factory/` files, and what the editor writes with
// the Git Data API (blobs inline in a tree, a commit, a ref) and the pull request
// it opens:
//
//   GET  /repos/{o}/{r}/commits/{ref}          the commit's SHA as text (main, or a SHA)
//   GET  /repos/{o}/{r}/git/trees/{sha}?recursive=1   the files of a commit
//   GET  /repos/{o}/{r}/contents/{path}?ref=   a file's raw text, 404 when absent
//   GET  /repos/{o}/{r}/git/commits/{sha}      the commit's tree
//   POST /repos/{o}/{r}/git/trees, /git/commits, /git/refs, /pulls
//
// and what Frankie writes when a member creates an issue (M15, D174), which the
// connector reads back by the labels, sub_issue_id and issue_id it sent:
//
//   POST /repos/{o}/{r}/issues                         a new issue (104, 105, ...) with its labels
//   POST /repos/{o}/{r}/issues/{n}/sub_issues          {sub_issue_id}: that issue's parent becomes n
//   POST /repos/{o}/{r}/issues/{n}/dependencies/blocked_by   {issue_id}: n waits for that issue
//
// and the person who plays "the merge queue merged it":
//
//   POST /_control/merge/{branch...}           main becomes that branch's commit
//   GET  /_control/repo                        main, its files, the branches and the pulls (every git call here takes ?repo=verify/other)
//   POST /_control/merge-latest                the newest branch is merged, whatever its name
//   POST /_control/reset                       back to the seed commit, no branches, no pulls (flows)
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
  ].map(([number, title, body]) => [number, { number, title, body, state: "open", updated_at: t0, comments: [], labels: ["factory"] }]),
);
// The epics of scripts/seed-plan.sql (vfy-27 to vfy-29), which the planner's
// breakdown is written under (M15, D178).
for (const [number, title, body] of [
  [150, "Share todo lists with a team", "A person can invite teammates to a todo list and they all see the same todos.\n\nTouches `internal/todo/` and `web/src/lists/`."],
  [151, "Todo reminders by email", "Send a reminder email the morning a todo is due."],
  [152, "Offline mode for the todo app", "The app keeps working without a network and syncs when it is back."],
]) issues.set(number, { number, title, body, state: "open", updated_at: t0, comments: [], labels: ["factory", "epic"] });
// The stories of scripts/seed-split.sql (vfy-30, vfy-31), which a split's
// sub-issues are written under (M15.1, D198).
for (const [number, title, body] of [
  [153, "Show a todo's share link in the mobile app", "A person who shares a todo can copy its link from the mobile app.\n\nThe link comes from `verify/demo` (the todo endpoint returns it) and is shown in `verify/mobile` (the todo screen)."],
  [154, "Mark a todo done from the mobile app", "Marking a todo done in the mobile app updates it everywhere.\n\nChanges `verify/demo` (a `PATCH /todos/{id}` that takes `done`) and `verify/mobile` (the checkbox that calls it)."],
]) issues.set(number, { number, title, body, state: "open", updated_at: t0, comments: [], labels: ["factory", "story"] });
const SEEDED = new Set(issues.keys());
let nextIssue = 104;
// GitHub's numeric id of an issue, which the sub-issue and dependency calls name.
const idOf = (i) => 9000 + i.number;

// ---- git: verify/demo's repository, as a map of commits to their files ----
const seedFiles = {
  // Two stages and the Verify targets of M20 (D217, D252): staging runs on a
  // schedule, after a release and on demand; api only on a schedule and on
  // demand; prod-smoke only on its schedule.
  ".factory/config.yaml": [
    "workflows: {bug: quick-fix}",
    "stages:",
    "  - {name: staging, driver: flux, url: \"https://staging.verify.example.com\"}",
    "  - {name: production, driver: flux, url: \"https://verify.example.com\"}",
    "verify:",
    "  targets:",
    "    - {name: staging, schedule: \"0 3 * * *\", afterRelease: true, budgetUSD: 5}",
    "    - {name: api, url: \"https://api.staging.verify.example.com\", schedule: \"30 */6 * * *\"}",
    "    - {name: prod-smoke, stage: production, onDemand: false, schedule: \"0 7 * * 1\"}",
    "",
  ].join("\n"),
  // The feature map (D251): a README and a file per feature.
  ".factory/verify/README.md": "# Feature map\n\nWhat the verifier tries on each target. One file per feature in features/.\n",
  ".factory/verify/features/search.md": "# Search\n\n- Find a book by title: type a title in the search box, see it in the results.\n",
  ".factory/verify/features/shelves.md": "# Shelves\n\n- Add a shelf, rename it, put a book on it.\n",
  ".factory/verify/features/login.md": "# Sign in\n\n- Sign in with ADMIN_PASSWORD, sign out.\n",
  ".factory/workflows/quick-fix.yaml": [
    "name: quick-fix",
    "version: 1",
    "steps:",
    "  - id: implement",
    "    agent: { role: coder }",
    "  - id: checks",
    "    gate: { type: command, run: [\"mise run lint\", \"mise run test\"], onFail: { goto: implement, maxLoops: 2 } }",
    "  - id: open-change-request",
    "    action: change-request.open",
    "  - id: merge",
    "    action: merge-queue.enqueue",
    "",
  ].join("\n"),
  ".factory/roles/docs-writer.yaml": [
    "name: docs-writer",
    "version: 1",
    "system_prompt_file: prompts/docs-writer.md",
    "allowed_tools: [read, grep, glob, edit, write]",
    "default_model: anthropic/claude-sonnet-5-5",
    "",
  ].join("\n"),
  ".factory/roles/prompts/docs-writer.md": "You write documentation: short, exact, in the repository's own words.\n",
};
const sha = (n) => String(n).padStart(40, "0");
// Each repository has its own commits, branches and pull requests (M15.1: the
// editor works in any repository of a project). verify/other is the primary of
// project oth, which the editor's flow links to vfy as a member.
function makeGit(files) {
  return { seed: files, count: 1, commits: new Map([[sha(1), { files: { ...files }, message: "seed" }]]), main: sha(1), branches: new Map(), pulls: [], trees: new Map() };
}
const gits = new Map([
  [repo, makeGit(seedFiles)],
  ["verify/other", makeGit({
    ".factory/roles/mobile-writer.yaml": [
      "name: mobile-writer",
      "version: 1",
      "system_prompt_file: prompts/mobile-writer.md",
      "allowed_tools: [read, grep, glob, edit, write]",
      "default_model: anthropic/claude-sonnet-4-5",
      "",
    ].join("\n"),
    ".factory/roles/prompts/mobile-writer.md": "You write the mobile app's release notes.\n",
  })],
]);

function headOf(g, ref) {
  return ref === "main" ? g.main : g.branches.get(ref) ?? (g.commits.has(ref) ? ref : null);
}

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
  id: idOf(i),
  user: { login: "verify-seed" },
  labels: (i.labels ?? ["factory"]).map((name) => ({ name })),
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
      if (req.method === "POST" && url.pathname === `/repos/${repo}/issues`) {
        const body = await readJSON(req);
        const i = { number: nextIssue++, title: body.title ?? "", body: body.body ?? "", state: "open", updated_at: t0, comments: [], labels: body.labels ?? [] };
        bump(i);
        issues.set(i.number, i);
        return json(res, 201, wire(i));
      }
      const relation = /^\/repos\/verify\/demo\/issues\/(\d+)\/(sub_issues|dependencies\/blocked_by)$/.exec(url.pathname);
      if (relation && req.method === "POST") {
        const i = issues.get(Number(relation[1]));
        const sent = await readJSON(req);
        const want = Number(relation[2] === "sub_issues" ? sent.sub_issue_id : sent.issue_id);
        const other = [...issues.values()].find((o) => idOf(o) === want);
        if (!i || !other) return json(res, 404, { message: "Not Found" });
        if (relation[2] === "sub_issues") other.parent = i.number;
        else (i.blockedBy ??= []).push(other.number);
        return json(res, 201, wire(i));
      }
      const git = /^\/repos\/(verify\/(?:demo|other))\/(.*)$/.exec(url.pathname);
      if (git && !issue) {
        const [, name, rest] = git;
        const g = gits.get(name);
        let m;
        if (req.method === "GET" && (m = /^commits\/(.+)$/.exec(rest))) {
          const head = headOf(g, decodeURIComponent(m[1]));
          if (!head) return json(res, 404, { message: "Not Found" });
          res.writeHead(200, { "Content-Type": "text/plain" });
          return res.end(head);
        }
        if (req.method === "GET" && (m = /^git\/trees\/([0-9a-f]+)$/.exec(rest))) {
          const c = g.commits.get(m[1]);
          if (!c) return json(res, 404, { message: "Not Found" });
          return json(res, 200, { tree: Object.keys(c.files).sort().map((path) => ({ path, type: "blob" })), truncated: false });
        }
        if (req.method === "GET" && (m = /^contents\/(.+)$/.exec(rest))) {
          const c = g.commits.get(headOf(g, url.searchParams.get("ref") ?? "main") ?? "");
          const text = c?.files[decodeURIComponent(m[1])];
          if (text === undefined) return json(res, 404, { message: "Not Found" });
          res.writeHead(200, { "Content-Type": "text/plain" });
          return res.end(text);
        }
        if (req.method === "GET" && (m = /^git\/commits\/([0-9a-f]+)$/.exec(rest))) {
          if (!g.commits.has(m[1])) return json(res, 404, { message: "Not Found" });
          return json(res, 200, { sha: m[1], tree: { sha: m[1] } });
        }
        if (req.method === "POST" && rest === "git/trees") {
          const body = await readJSON(req);
          const base = g.commits.get(body.base_tree);
          if (!base) return json(res, 422, { message: "bad base_tree" });
          const files = { ...base.files };
          for (const e of body.tree) {
            if (e.sha === null) delete files[e.path];
            else files[e.path] = e.content;
          }
          const id = `tree-${g.trees.size + 1}`;
          g.trees.set(id, files);
          return json(res, 201, { sha: id });
        }
        if (req.method === "POST" && rest === "git/commits") {
          const body = await readJSON(req);
          const files = g.trees.get(body.tree);
          if (!files || !g.commits.has(body.parents?.[0])) return json(res, 422, { message: "bad tree or parent" });
          const id = sha(++g.count);
          g.commits.set(id, { files, message: body.message, parent: body.parents[0] });
          return json(res, 201, { sha: id });
        }
        if (req.method === "POST" && rest === "git/refs") {
          const body = await readJSON(req);
          const name = String(body.ref).replace(/^refs\/heads\//, "");
          if (g.branches.has(name)) return json(res, 422, { message: "Reference already exists" });
          g.branches.set(name, body.sha);
          return json(res, 201, { ref: body.ref, object: { sha: body.sha } });
        }
        if (req.method === "GET" && (m = /^git\/ref\/heads\/(.+)$/.exec(rest))) {
          const head = g.branches.get(decodeURIComponent(m[1]));
          return head ? json(res, 200, { object: { sha: head } }) : json(res, 404, { message: "Not Found" });
        }
        if (req.method === "POST" && rest === "pulls") {
          const body = await readJSON(req);
          const head = g.branches.get(body.head);
          if (!head) return json(res, 422, { message: "head is not a branch" });
          const number = g.pulls.length + 1;
          g.pulls.push({ number, title: body.title, body: body.body, head: body.head, base: body.base, sha: head });
          return json(res, 201, { number, html_url: `https://github.com/${name}/pull/${number}`, head: { sha: head } });
        }
      }
      // The control endpoints act on verify/demo, or on the repository named by ?repo=.
      const cg = gits.get(url.searchParams.get("repo") ?? repo);
      let merge;
      if (req.method === "POST" && (merge = /^\/_control\/merge\/(.+)$/.exec(url.pathname))) {
        const head = cg.branches.get(decodeURIComponent(merge[1]));
        if (!head) return json(res, 404, { message: "no such branch" });
        cg.main = head;
        return json(res, 200, { main: cg.main });
      }
      if (req.method === "POST" && url.pathname === "/_control/merge-latest") {
        const last = [...cg.branches.entries()].pop();
        if (!last) return json(res, 404, { message: "no branch yet" });
        cg.main = last[1];
        return json(res, 200, { main: cg.main, branch: last[0] });
      }
      if (req.method === "POST" && url.pathname === "/_control/reset") {
        for (const [name, g] of gits) gits.set(name, makeGit(g.seed));
        for (const n of [...issues.keys()]) if (!SEEDED.has(n)) issues.delete(n);
        nextIssue = 104;
        return json(res, 200, { main: gits.get(repo).main });
      }
      if (url.pathname === "/_control/repo") {
        return json(res, 200, { main: cg.main, files: cg.commits.get(cg.main).files, branches: Object.fromEntries(cg.branches), pulls: cg.pulls,
          commits: [...cg.commits.entries()].map(([id, c]) => ({ id, message: c.message, parent: c.parent })) });
      }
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
