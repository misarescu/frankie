package domain

import (
	"regexp"
	"strings"
)

// An issue names the repository its change is made in with a `Repo:
// <owner/name>` line in its text, as it names its flag (D189). The project must
// link that repository; the run then works in it alone, on its own `.factory/`.

var repoLineRE = regexp.MustCompile(`(?mi)^[ \t]*repo:[ \t]*(.*?)[ \t]*\r?$`)

// ExtractRepo reads the repository an issue's text names: the value of its
// first `Repo:` line (backticks around it are allowed), as written. It is ""
// when there is no such line or its value is empty. Whether the project links
// that repository is for the store to say, so a value that is no repository
// name still comes back, and the issue is refused at start with the reason.
func ExtractRepo(text string) string {
	m := repoLineRE.FindStringSubmatch(text)
	if m == nil {
		return ""
	}
	return strings.TrimSpace(strings.Trim(m[1], "`"))
}

// RepoLine is the line that makes an issue's text name a repository, for text
// Frankie writes (D174).
func RepoLine(fullName string) string { return "Repo: " + fullName }

// WithRepoLine adds the repository's line to an issue's text, unless the text
// names one already. An empty repository leaves the text as it is.
func WithRepoLine(text, fullName string) string {
	if fullName == "" || ExtractRepo(text) != "" {
		return text
	}
	if strings.TrimSpace(text) == "" {
		return RepoLine(fullName) + "\n"
	}
	return strings.TrimRight(text, "\n") + "\n\n" + RepoLine(fullName) + "\n"
}
