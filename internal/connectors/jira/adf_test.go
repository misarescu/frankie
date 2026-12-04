package jira

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestADFToMarkdown(t *testing.T) {
	tests := []struct {
		name string
		adf  string
		want string
	}{
		{"null", `null`, ""},
		{"plain string body", `"hello"`, "hello"},
		{"paragraph with marks", `{"type":"doc","content":[{"type":"paragraph","content":[
			{"type":"text","text":"a "},{"type":"text","text":"bold","marks":[{"type":"strong"}]},
			{"type":"text","text":" and "},{"type":"text","text":"it","marks":[{"type":"em"}]},
			{"type":"text","text":" and "},{"type":"text","text":"code","marks":[{"type":"code"}]},
			{"type":"text","text":" "},{"type":"text","text":"site","marks":[{"type":"link","attrs":{"href":"https://x.test/a"}}]}]}]}`,
			"a **bold** and _it_ and `code` [site](https://x.test/a)"},
		{"heading and rule", `{"type":"doc","content":[{"type":"heading","attrs":{"level":2},"content":[{"type":"text","text":"Title"}]},{"type":"rule"}]}`,
			"## Title\n\n---"},
		{"lists", `{"type":"doc","content":[
			{"type":"bulletList","content":[
				{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"one"}]},
					{"type":"bulletList","content":[{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"inner"}]}]}]}]},
				{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"two"}]}]}]},
			{"type":"orderedList","attrs":{"order":3},"content":[
				{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"c"}]}]},
				{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"d"}]}]}]}]}`,
			"- one\n  - inner\n- two\n\n3. c\n4. d"},
		{"code block and quote", `{"type":"doc","content":[
			{"type":"codeBlock","attrs":{"language":"go"},"content":[{"type":"text","text":"x := 1"}]},
			{"type":"blockquote","content":[{"type":"paragraph","content":[{"type":"text","text":"quoted"}]}]}]}`,
			"```go\nx := 1\n```\n\n> quoted"},
		{"hard break", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"a"},{"type":"hardBreak"},{"type":"text","text":"b"}]}]}`,
			"a  \nb"},
		{"unknown nodes degrade to text", `{"type":"doc","content":[{"type":"paragraph","content":[
			{"type":"text","text":"hi "},{"type":"mention","attrs":{"id":"1","text":"@Ann"}},
			{"type":"text","text":" see "},{"type":"inlineCard","attrs":{"url":"https://x.test/b"}}]},
			{"type":"somethingNew","content":[{"type":"paragraph","content":[{"type":"text","text":"inside"}]}]}]}`,
			"hi @Ann see <https://x.test/b>\n\ninside"},
		{"table degrades to rows", `{"type":"doc","content":[{"type":"table","content":[
			{"type":"tableRow","content":[{"type":"tableCell","content":[{"type":"paragraph","content":[{"type":"text","text":"a"}]}]},{"type":"tableCell","content":[{"type":"paragraph","content":[{"type":"text","text":"b"}]}]}]}]}]}`,
			"a | b"},
		{"markup in text is escaped", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"a*b_c [d]"}]}]}`,
			`a\*b_c \[d\]`},
		{"line that looks like a list is escaped", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"- not a list"}]}]}`,
			`\- not a list`},
		{"space inside a mark moves out", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"x "},{"type":"text","text":" b ","marks":[{"type":"strong"}]},{"type":"text","text":"y"}]}]}`,
			"x  **b** y"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ADFToMarkdown(json.RawMessage(tt.adf)); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestMarkdownToADFShape(t *testing.T) {
	raw := MarkdownToADF("# Head\n\nSome **bold** text\nsecond line\n\n- a\n- b\n\n1. x\n\n```go\ncode\n```\n\n> q\n\n---")
	var d struct {
		Type    string `json:"type"`
		Version int    `json:"version"`
		Content []struct {
			Type string `json:"type"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	if d.Type != "doc" || d.Version != 1 {
		t.Fatalf("not a v1 doc: %s", raw)
	}
	var types []string
	for _, c := range d.Content {
		types = append(types, c.Type)
	}
	if got, want := strings.Join(types, ","), "heading,paragraph,bulletList,orderedList,codeBlock,blockquote,rule"; got != want {
		t.Errorf("blocks = %s, want %s", got, want)
	}
	if !strings.Contains(string(raw), `"type":"hardBreak"`) {
		t.Errorf("lines of a paragraph should be joined by a hard break: %s", raw)
	}
}

func TestMarkdownToADFEmptyIsOneParagraph(t *testing.T) {
	if got := string(MarkdownToADF("  \n")); got != `{"type":"doc","version":1,"content":[{"type":"paragraph"}]}` {
		t.Errorf("got %s", got)
	}
}

func TestMarkdownRoundTrip(t *testing.T) {
	tests := []struct{ name, md string }{
		{"paragraph", "Just a paragraph."},
		{"two paragraphs", "One.\n\nTwo."},
		{"marks", "a **bold** and _it_ and `code` and ~~gone~~ [site](https://x.test/a) done"},
		{"nested marks", "**bold _and italic_ text** and [_linked_](https://x.test)"},
		{"headings", "# One\n\n## Two\n\n###### Six"},
		{"bullets nested", "- one\n  - inner a\n  - inner b\n- two"},
		{"ordered", "1. first\n2. second\n3. third"},
		{"ordered from 5", "5. five\n6. six"},
		{"list item with two blocks", "- intro\n\n  more text\n- next"},
		{"mixed nesting", "1. step\n   - detail\n   - detail two\n2. step two"},
		{"code block", "```go\nfunc main() {\n}\n```"},
		{"code block no lang", "```\nplain\n```"},
		{"quote", "> quoted line\n>\n> second"},
		{"rule between", "above\n\n---\n\nbelow"},
		{"hard break", "line one  \nline two"},
		{"backtick in code", "``a`b``"},
		{"escapes", `a\*b \[c\] \_d\_ snake_case_word`},
		{"literal block starts", `\- not a list` + "\n\n" + `1\. not ordered` + "\n\n" + `\# not a heading`},
		{"code in list", "- run:\n\n  ```\n  mise run test\n  ```"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			adf := MarkdownToADF(tt.md)
			got := ADFToMarkdown(adf)
			if got != tt.md {
				t.Errorf("round trip changed the text:\n got: %q\nwant: %q\n adf: %s", got, tt.md, adf)
			}
			// The converted text is stable: a second trip changes nothing.
			if again := ADFToMarkdown(MarkdownToADF(got)); again != got {
				t.Errorf("second trip changed it: %q", again)
			}
		})
	}
}

func TestMarkdownToADFLooseListIsOneList(t *testing.T) {
	var d struct {
		Content []struct {
			Type string `json:"type"`
		} `json:"content"`
	}
	if err := json.Unmarshal(MarkdownToADF("- a\n\n- b\n\n- c"), &d); err != nil {
		t.Fatal(err)
	}
	if len(d.Content) != 1 || d.Content[0].Type != "bulletList" {
		t.Errorf("content = %+v", d.Content)
	}
}

func TestMarkdownToADFUnclosedMarkupStaysText(t *testing.T) {
	for _, md := range []string{"a * b", "2 * 3 * 4", "**open", "`open", "[not a link]", "[x](", "a_b_c", "~~ x"} {
		got := ADFToMarkdown(MarkdownToADF(md))
		if strings.ReplaceAll(strings.ReplaceAll(got, `\`, ""), "  ", " ") != strings.ReplaceAll(md, `\`, "") {
			t.Errorf("%q came back as %q", md, got)
		}
	}
}
