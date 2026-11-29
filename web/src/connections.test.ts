import { expect, test } from "bun:test";
import { authTypeLabel, defaultBaseURL, providerLabel, suggestKeyPrefix } from "./connections";

test("provider labels and defaults cover GitHub, GitLab and Bitbucket", () => {
  expect(providerLabel("github")).toBe("GitHub");
  expect(providerLabel("gitlab")).toBe("GitLab");
  expect(providerLabel("bitbucket")).toBe("Bitbucket");
  expect(authTypeLabel("github_app")).toBe("GitHub App");
  expect(authTypeLabel("token")).toBe("Token");
  expect(defaultBaseURL("github")).toBe("https://github.com");
  expect(defaultBaseURL("gitlab")).toBe("https://gitlab.com");
  expect(defaultBaseURL("bitbucket")).toBe("https://bitbucket.org");
});

test("suggestKeyPrefix derives valid lowercase prefixes from repo paths", () => {
  expect(suggestKeyPrefix("misarescu/Goodreads-Clone")).toBe("gc");
  expect(suggestKeyPrefix("group/sub/payments-service")).toBe("ps");
  expect(suggestKeyPrefix("acme/frankie")).toBe("fran");
  expect(suggestKeyPrefix("acme/42app")).toBe("p42ap");
  expect(suggestKeyPrefix("")).toBe("");
});
