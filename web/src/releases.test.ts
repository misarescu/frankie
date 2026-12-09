import { expect, test } from "bun:test";
import { flagStateText, isLive, notDeployedText, notesSourceText, otherVersions, notesLines, pipelineStages, proofsText, releaseGate, releaseName, releaseTitle, repoCommits, repositoriesText, unchangedRepos, verificationState, verificationsOf, verificationText, versionText } from "./releases";

const sha = "d48a6d6c0ffee0000000000000000000000000ab";

// M7, D129, D130.
test("a release is named by its version, else its commit", () => {
  expect(releaseName({ sha })).toBe("d48a6d6");
  expect(releaseName({ sha, version: "" })).toBe("d48a6d6");
  expect(releaseName({ sha, version: "v0.1.0" })).toBe("v0.1.0");
});

test("a verification reads as its outcome", () => {
  expect(verificationText(undefined)).toBe("");
  expect(verificationText({ passed: true, summary: "280 tests passed" })).toBe("280 tests passed");
  expect(verificationText({ passed: false, summary: "1 of 280 tests failed" })).toBe("1 of 280 tests failed");
  expect(verificationText({ passed: false, summary: "" })).toBe("failed");
  expect(verificationText({ passed: false, inconclusive: true, summary: "the stage was unreachable" }))
    .toBe("could not judge the release: the stage was unreachable");
  expect(verificationState({ passed: true, summary: "" })).toBe("succeeded");
  expect(verificationState({ passed: false, summary: "" })).toBe("failed");
  expect(verificationState({ passed: false, inconclusive: true, summary: "" })).toBe("inconclusive");
  // A stage with no verify step (production on Goodreads-Clone) proved nothing.
  expect(verificationState({ passed: true, summary: "not verified" })).toBe("skipped");
});

test("the notes say who wrote them", () => {
  expect(notesSourceText("agent")).toContain("release agent");
  expect(notesSourceText("fallback")).toContain("from the issues");
  expect(notesSourceText(undefined)).toBe("");
});

test("the version says what became of it", () => {
  expect(versionText({ status: "succeeded", version: "v0.2.0" })).toBe("v0.2.0");
  expect(versionText({ status: "succeeded", version: "v0.2.0", publish_error: "provider down" })).toBe("v0.2.0, not published: provider down");
  expect(versionText({ status: "succeeded", publish_error: "the tag already names another commit" }))
    .toBe("not versioned: the tag already names another commit");
  expect(versionText({ status: "succeeded" })).toBe("not versioned");
  expect(versionText({ status: "in_progress" })).toBe("versioned once every stage passes");
  expect(versionText({ status: "rolled_back" })).toBe("no version: its issues are in the next release");
  expect(isLive("pending") && isLive("in_progress")).toBe(true);
  expect(isLive("succeeded") || isLive("failed") || isLive("rolled_back")).toBe(false);
});

// M9, D139: a stage waiting at its human gate shows in the pipeline as waiting for a person.
test("the pipeline adds a stage whose gate waits", () => {
  const staged = [{ stage: "staging", status: "succeeded" }];
  expect(pipelineStages(staged, [])).toEqual(staged);
  expect(pipelineStages(staged, ["production"])).toEqual([...staged, { stage: "production", status: "awaiting_human" }]);
  expect(pipelineStages([...staged, { stage: "production", status: "pending" }], ["production"]))
    .toEqual([...staged, { stage: "production", status: "awaiting_human" }]);
});

test("a release with flags shows a verification per flag state", () => {
  const single = { passed: true, summary: "280 tests passed" };
  const off = { passed: true, summary: "280 tests passed", flag_state: "off" as const };
  const on = { passed: false, summary: "1 of 285 tests failed", flag_state: "on" as const };
  expect(verificationsOf({})).toEqual([]);
  expect(verificationsOf({ verification: single })).toEqual([single]);
  // The latest verification is also the deployment's own; the list wins.
  expect(verificationsOf({ verification: on, flag_verifications: [off, on] })).toEqual([off, on]);
  expect(flagStateText(off)).toBe("flags off");
  expect(flagStateText(on)).toBe("flags on");
  expect(flagStateText(single)).toBe("");
});

// M15, D180.
test("a release lists the commit of each repository, the primary's first", () => {
  const primary = { repo: "misarescu/Goodreads-Clone", sha, primary: true };
  const mobile = { repo: "misarescu/GoodreadsCloneMobile", sha: "feedface00000000000000000000000000000000", primary: false };
  expect(repoCommits({ repo: primary.repo, sha, commits: [mobile, primary] })).toEqual([primary, mobile]);
  // A release from before it records the primary's commit alone.
  expect(repoCommits({ repo: primary.repo, sha })).toEqual([primary]);
  expect(repoCommits({ repo: primary.repo, sha, commits: [] })).toEqual([primary]);
});

test("a release says how many repositories it spans only when several", () => {
  const primary = { repo: "misarescu/Goodreads-Clone", sha, primary: true };
  expect(repositoriesText({ repo: primary.repo, sha })).toBe("");
  expect(repositoriesText({ repo: primary.repo, sha, commits: [primary] })).toBe("");
  expect(repositoriesText({ repo: primary.repo, sha, commits: [primary, { repo: "misarescu/GoodreadsCloneMobile", sha: "f", primary: false }] })).toBe("2 repositories");
});

test("a stage says which repositories it did not deploy", () => {
  expect(notDeployedText({})).toBe("");
  expect(notDeployedText({ not_deployed: [] })).toBe("");
  expect(notDeployedText({ not_deployed: ["misarescu/GoodreadsCloneMobile"] })).toBe("misarescu/GoodreadsCloneMobile not deployed by this stage");
});

// M15.1, D186: each repository of a release has its own version.
const api = { repo: "misarescu/Goodreads-Clone", sha, primary: true };
const app = { repo: "misarescu/GoodreadsCloneMobile", sha: "feedface00000000000000000000000000000000", primary: false };

test("a release is titled by the primary's version, else by the versions of the others", () => {
  const both = [{ ...api, version: "v0.3.1" }, { ...app, version: "v0.1.0" }];
  expect(releaseTitle({ sha, version: "v0.3.1", versions: both })).toBe("v0.3.1");
  expect(otherVersions({ versions: both })).toEqual(["GoodreadsCloneMobile v0.1.0"]);
  // Only the mobile client changed: no version for the primary.
  expect(releaseTitle({ sha, versions: [{ ...app, version: "v0.2.0" }] })).toBe("GoodreadsCloneMobile v0.2.0");
  expect(releaseTitle({ sha, versions: [{ ...app, bump: "minor" }] })).toBe("d48a6d6");
  expect(releaseTitle({ sha })).toBe("d48a6d6");
  expect(otherVersions({})).toEqual([]);
});

test("a repository with no version beside another's is unchanged", () => {
  const commits = [api, app];
  expect(unchangedRepos({ repo: api.repo, sha, commits, versions: [{ ...app, version: "v0.2.0" }] })).toEqual([api.repo]);
  expect(unchangedRepos({ repo: api.repo, sha, commits, versions: [{ ...api, version: "v0.3.1" }, { ...app, version: "v0.1.0" }] })).toEqual([]);
  // A release without any version, e.g. one without the release agent, says nothing of the repositories.
  expect(unchangedRepos({ repo: api.repo, sha, commits, versions: [] })).toEqual([]);
  expect(unchangedRepos({ repo: api.repo, sha, commits })).toEqual([]);
});

test("a release waits at the inbox's release gate with its commit", () => {
  const gates = [
    { issue_key: "vfy-6", commit_sha: "aaa", step: "approve" },
    { issue_key: "release-fedcba9", commit_sha: "fedcba9", step: "production" },
  ];
  expect(releaseGate({ sha: "fedcba9" }, gates)).toEqual(gates[1]);
  expect(releaseGate({ sha: "aaa" }, gates)).toBeUndefined();
  expect(releaseGate({ sha: "zzz", commits: [{ repo: "r", sha: "fedcba9", primary: false }] }, gates)).toEqual(gates[1]);
});

// D286: a release row summarizes how many of its issues are verified.
test("a release row summarizes its proofs", () => {
  expect(proofsText({ proofs: { verified: 2, total: 5 } })).toBe("2 of 5 verified");
  expect(proofsText({ proofs: { verified: 0, total: 3 } })).toBe("0 of 3 verified");
  // A release with no issues, or a control plane that sends no counts, says nothing.
  expect(proofsText({ proofs: { verified: 0, total: 0 } })).toBe("");
  expect(proofsText({})).toBe("");
});

test("release notes read as bullets and paragraphs", () => {
  expect(notesLines("Intro\n\n- one\n* two\n  \n• three")).toEqual([
    { bullet: false, text: "Intro" }, { bullet: true, text: "one" }, { bullet: true, text: "two" }, { bullet: true, text: "three" },
  ]);
  expect(notesLines("")).toEqual([]);
});
