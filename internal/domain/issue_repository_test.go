package domain

import "testing"

// M15.1, D189: the repository an issue's change is made in is the first
// `Repo: <owner/name>` line of its text.
func TestExtractRepo(t *testing.T) {
	tests := []struct {
		name, text, want string
	}{
		{"first line", "Repo: acme/mobile\n\nBuild the screen.", "acme/mobile"},
		{"later line", "Build the screen.\n\nRepo: acme/mobile\nMore.", "acme/mobile"},
		{"backticks", "Repo: `acme/mobile`", "acme/mobile"},
		{"case and spaces", "  repo:   Acme/Mobile  ", "Acme/Mobile"},
		{"crlf", "Repo: acme/mobile\r\nbody", "acme/mobile"},
		{"first of two", "Repo: acme/one\nRepo: acme/two", "acme/one"},
		{"no line", "Build the screen in the repo: soon", ""},
		{"empty value", "Repo:\nbody", ""},
		{"not a name is still returned", "Repo: mobile", "mobile"},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		if got := ExtractRepo(tt.text); got != tt.want {
			t.Errorf("%s: ExtractRepo = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestWithRepoLine(t *testing.T) {
	tests := []struct {
		name, text, repo, want string
	}{
		{"appends", "Build it.\n", "acme/mobile", "Build it.\n\nRepo: acme/mobile\n"},
		{"empty text", "", "acme/mobile", "Repo: acme/mobile\n"},
		{"no repository", "Build it.", "", "Build it."},
		{"already named", "Build it.\nRepo: acme/api", "acme/mobile", "Build it.\nRepo: acme/api"},
	}
	for _, tt := range tests {
		if got := WithRepoLine(tt.text, tt.repo); got != tt.want {
			t.Errorf("%s: WithRepoLine = %q, want %q", tt.name, got, tt.want)
		}
		if tt.repo != "" && ExtractRepo(WithRepoLine(tt.text, tt.repo)) == "" {
			t.Errorf("%s: the written line is not read back", tt.name)
		}
	}
}
