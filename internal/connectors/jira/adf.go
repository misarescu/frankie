package jira

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// node is one node of an Atlassian Document Format document. Only what the
// converters read or write is modelled; every other node degrades to the text
// of its children.
type node struct {
	Type    string         `json:"type"`
	Attrs   map[string]any `json:"attrs,omitempty"`
	Content []node         `json:"content,omitempty"`
	Marks   []mark         `json:"marks,omitempty"`
	Text    string         `json:"text,omitempty"`
}

type mark struct {
	Type  string         `json:"type"`
	Attrs map[string]any `json:"attrs,omitempty"`
}

// doc wraps blocks as a version 1 document.
type doc struct {
	Type    string `json:"type"`
	Version int    `json:"version"`
	Content []node `json:"content"`
}

// ADFToMarkdown converts an Atlassian Document Format document (the JSON of a
// Jira description or comment body) to Markdown. Paragraphs, headings, lists,
// code blocks, block quotes, rules, hard breaks and the strong, em, strike,
// code and link marks are kept; every other node is reduced to its text. A
// body that is not a document (a v2 plain string) is returned as is.
func ADFToMarkdown(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
	}
	var n node
	if err := json.Unmarshal(raw, &n); err != nil {
		return ""
	}
	return strings.TrimSpace(renderBlocks(n.Content, ""))
}

// renderBlocks writes sibling blocks separated by a blank line.
func renderBlocks(blocks []node, indent string) string {
	var parts []string
	for _, b := range blocks {
		if s := renderBlock(b, indent); strings.TrimSpace(s) != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n\n")
}

func renderBlock(b node, indent string) string {
	switch b.Type {
	case "paragraph":
		return escapeBlockStart(renderInline(b.Content))
	case "heading":
		level := min(max(attrInt(b.Attrs, "level", 1), 1), 6)
		return strings.Repeat("#", level) + " " + strings.ReplaceAll(renderInline(b.Content), "\n", " ")
	case "codeBlock":
		code := plainText(b.Content)
		fence := "```"
		for strings.Contains(code, fence) {
			fence += "`"
		}
		lang, _ := b.Attrs["language"].(string)
		return fence + lang + "\n" + strings.TrimRight(code, "\n") + "\n" + fence
	case "blockquote", "panel", "expand", "nestedExpand":
		inner := renderBlocks(b.Content, "")
		lines := strings.Split(inner, "\n")
		for i, l := range lines {
			lines[i] = strings.TrimRight("> "+l, " ")
		}
		return strings.Join(lines, "\n")
	case "rule":
		return "---"
	case "bulletList", "orderedList":
		return renderList(b)
	case "table":
		var rows []string
		for _, row := range b.Content {
			var cells []string
			for _, cell := range row.Content {
				cells = append(cells, strings.ReplaceAll(strings.TrimSpace(renderBlocks(cell.Content, "")), "\n", " "))
			}
			rows = append(rows, strings.Join(cells, " | "))
		}
		return strings.Join(rows, "\n")
	case "mediaSingle", "mediaGroup", "media":
		return ""
	default:
		if len(b.Content) == 0 {
			return b.Text
		}
		if isInline(b.Content[0]) {
			return renderInline(b.Content)
		}
		return renderBlocks(b.Content, indent)
	}
}

func renderList(l node) string {
	var lines []string
	start := attrInt(l.Attrs, "order", 1)
	for i, item := range l.Content {
		marker := "- "
		if l.Type == "orderedList" {
			marker = strconv.Itoa(start+i) + ". "
		}
		pad := strings.Repeat(" ", len(marker))
		var text string
		for _, b := range item.Content {
			s := renderBlock(b, "")
			if strings.TrimSpace(s) == "" {
				continue
			}
			switch {
			case text == "":
			case b.Type == "bulletList" || b.Type == "orderedList":
				text += "\n"
			default:
				text += "\n\n"
			}
			text += s
		}
		out := strings.Split(text, "\n")
		for j, line := range out {
			if j == 0 {
				out[j] = marker + line
			} else if line != "" {
				out[j] = pad + line
			}
		}
		lines = append(lines, strings.Join(out, "\n"))
	}
	return strings.Join(lines, "\n")
}

func isInline(n node) bool {
	switch n.Type {
	case "text", "hardBreak", "mention", "emoji", "inlineCard", "date", "status":
		return true
	}
	return false
}

// plainText concatenates the text of inline nodes without any marks.
func plainText(nodes []node) string {
	var sb strings.Builder
	for _, n := range nodes {
		switch n.Type {
		case "text":
			sb.WriteString(n.Text)
		case "hardBreak":
			sb.WriteString("\n")
		default:
			sb.WriteString(inlineAtomText(n))
			sb.WriteString(plainText(n.Content))
		}
	}
	return sb.String()
}

// inlineAtomText is the text of a node without a text child: a mention's name,
// an emoji, a card's URL, a date or a status lozenge.
func inlineAtomText(n node) string {
	switch n.Type {
	case "mention", "emoji", "status":
		for _, k := range []string{"text", "shortName"} {
			if s, ok := n.Attrs[k].(string); ok && s != "" {
				return s
			}
		}
	case "inlineCard":
		if s, ok := n.Attrs["url"].(string); ok {
			return s
		}
	case "date":
		if s, ok := n.Attrs["timestamp"].(string); ok {
			if ms, err := strconv.ParseInt(s, 10, 64); err == nil {
				return time.UnixMilli(ms).UTC().Format("2006-01-02")
			}
		}
	}
	return ""
}

func renderInline(nodes []node) string {
	var sb strings.Builder
	for i := 0; i < len(nodes); {
		n := nodes[i]
		if n.Type != "text" {
			switch n.Type {
			case "hardBreak":
				sb.WriteString("  \n")
			case "inlineCard":
				if u := inlineAtomText(n); u != "" {
					sb.WriteString("<" + u + ">")
				}
			default:
				if t := inlineAtomText(n); t != "" {
					sb.WriteString(escapeInline(t))
				} else {
					sb.WriteString(renderInline(n.Content))
				}
			}
			i++
			continue
		}
		outer, ok := outerMark(n)
		if !ok {
			sb.WriteString(renderLeaf(n))
			i++
			continue
		}
		// The run of text nodes that share the outer mark is wrapped once.
		j := i
		var inner []node
		for ; j < len(nodes) && nodes[j].Type == "text" && hasMark(nodes[j], outer); j++ {
			inner = append(inner, withoutMark(nodes[j], outer))
		}
		sb.WriteString(wrapMark(renderInline(inner), outer))
		i = j
	}
	return sb.String()
}

// markOrder is the nesting of marks, outermost first; code is the leaf.
var markOrder = []string{"link", "strike", "strong", "em"}

func outerMark(n node) (mark, bool) {
	if hasMarkType(n, "code") {
		return mark{}, false
	}
	for _, t := range markOrder {
		for _, m := range n.Marks {
			if m.Type == t {
				return m, true
			}
		}
	}
	return mark{}, false
}

func hasMarkType(n node, t string) bool {
	for _, m := range n.Marks {
		if m.Type == t {
			return true
		}
	}
	return false
}

func hasMark(n node, want mark) bool {
	for _, m := range n.Marks {
		if m.Type == want.Type && fmt.Sprint(m.Attrs) == fmt.Sprint(want.Attrs) {
			return true
		}
	}
	return false
}

func withoutMark(n node, drop mark) node {
	var kept []mark
	for _, m := range n.Marks {
		if m.Type != drop.Type {
			kept = append(kept, m)
		}
	}
	n.Marks = kept
	return n
}

// wrapMark wraps rendered text in a mark's Markdown. Whitespace at its edges
// moves outside, which Markdown does not accept inside the marks.
func wrapMark(s string, m mark) string {
	core := strings.TrimSpace(s)
	if core == "" {
		return s
	}
	lead := s[:len(s)-len(strings.TrimLeftFunc(s, unicode.IsSpace))]
	trail := s[len(strings.TrimRightFunc(s, unicode.IsSpace)):]
	switch m.Type {
	case "strike":
		core = "~~" + core + "~~"
	case "strong":
		core = "**" + core + "**"
	case "em":
		core = "_" + core + "_"
	case "link":
		href, _ := m.Attrs["href"].(string)
		core = "[" + core + "](" + escapeURL(href) + ")"
	}
	return lead + core + trail
}

// renderLeaf writes a text node with no mark to nest: plain, or code.
func renderLeaf(n node) string {
	if !hasMarkType(n, "code") {
		return escapeInline(n.Text)
	}
	core := strings.TrimSpace(n.Text)
	if core == "" {
		return n.Text
	}
	lead := n.Text[:len(n.Text)-len(strings.TrimLeftFunc(n.Text, unicode.IsSpace))]
	trail := n.Text[len(strings.TrimRightFunc(n.Text, unicode.IsSpace)):]
	fence := "`"
	for strings.Contains(core, fence) {
		fence += "`"
	}
	pad := ""
	if strings.HasPrefix(core, "`") || strings.HasSuffix(core, "`") {
		pad = " "
	}
	return lead + fence + pad + core + pad + fence + trail
}

func escapeURL(u string) string {
	return strings.NewReplacer("(", "%28", ")", "%29", " ", "%20").Replace(u)
}

// escapeInline backslash-escapes what the inline parser would take for
// markup. An underscore inside a word is left alone, as the parser does.
func escapeInline(s string) string {
	var sb strings.Builder
	rs := []rune(s)
	for i, r := range rs {
		switch r {
		case '\\', '*', '`', '[', ']', '~':
			sb.WriteRune('\\')
		case '_':
			inWord := i > 0 && i+1 < len(rs) && isWordRune(rs[i-1]) && isWordRune(rs[i+1])
			if !inWord {
				sb.WriteRune('\\')
			}
		}
		sb.WriteRune(r)
	}
	return sb.String()
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

var blockStartRE = regexp.MustCompile(`^(\s*)(#{1,6} |[-+>] |\d+[.)] |---+\s*$|` + "```" + `)`)

// escapeBlockStart protects a paragraph line that would read as a block.
func escapeBlockStart(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		loc := blockStartRE.FindStringSubmatchIndex(l)
		if loc == nil {
			continue
		}
		at := loc[3] // after leading whitespace
		if l[at] >= '0' && l[at] <= '9' {
			j := at
			for j < len(l) && l[j] >= '0' && l[j] <= '9' {
				j++
			}
			lines[i] = l[:j] + `\` + l[j:] // "1. x" becomes "1\. x"
			continue
		}
		lines[i] = l[:at] + `\` + l[at:]
	}
	return strings.Join(lines, "\n")
}

func attrInt(attrs map[string]any, key string, def int) int {
	switch v := attrs[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case string:
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

// MarkdownToADF converts Markdown to a version 1 document: paragraphs (their
// lines joined by hard breaks, as git hosts show them), headings, bullet and
// ordered lists with nesting, fenced code blocks, block quotes, rules, and the
// code, strong, em, strike and link marks.
func MarkdownToADF(md string) json.RawMessage {
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(md, "\r\n", "\n"), "\r", "\n"), "\n")
	blocks := parseBlocks(lines)
	if len(blocks) == 0 {
		blocks = []node{{Type: "paragraph"}}
	}
	out, err := json.Marshal(doc{Type: "doc", Version: 1, Content: blocks})
	if err != nil {
		panic(fmt.Sprintf("jira: encode document: %v", err))
	}
	return out
}

var (
	headingRE = regexp.MustCompile(`^ {0,3}(#{1,6})[ \t]+(.*?)(?:[ \t]+#+)?[ \t]*$`)
	fenceRE   = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})[ \t]*([^`\\s]*)")
	bulletRE  = regexp.MustCompile(`^( {0,3})([-*+])[ \t]+(.*)$`)
	orderedRE = regexp.MustCompile(`^( {0,3})(\d{1,9})[.)][ \t]+(.*)$`)
	quoteRE   = regexp.MustCompile(`^ {0,3}>[ ]?(.*)$`)
)

func parseBlocks(lines []string) []node {
	var out []node
	for i := 0; i < len(lines); {
		line := lines[i]
		switch {
		case strings.TrimSpace(line) == "":
			i++
		case fenceRE.MatchString(line):
			m := fenceRE.FindStringSubmatch(line)
			fence, lang := m[1], m[2]
			var code []string
			i++
			for i < len(lines) && !closesFence(lines[i], fence) {
				code = append(code, lines[i])
				i++
			}
			i++ // closing fence, or the end
			n := node{Type: "codeBlock"}
			if lang != "" {
				n.Attrs = map[string]any{"language": lang}
			}
			if len(code) > 0 {
				n.Content = []node{{Type: "text", Text: strings.Join(code, "\n")}}
			}
			out = append(out, n)
		case headingRE.MatchString(line):
			m := headingRE.FindStringSubmatch(line)
			n := node{Type: "heading", Attrs: map[string]any{"level": len(m[1])}, Content: parseInline(m[2])}
			out = append(out, n)
			i++
		case isRule(line):
			out = append(out, node{Type: "rule"})
			i++
		case quoteRE.MatchString(line):
			var inner []string
			for i < len(lines) && quoteRE.MatchString(lines[i]) {
				inner = append(inner, quoteRE.FindStringSubmatch(lines[i])[1])
				i++
			}
			if c := parseBlocks(inner); len(c) > 0 {
				out = append(out, node{Type: "blockquote", Content: c})
			}
		case bulletRE.MatchString(line) || orderedRE.MatchString(line):
			var list node
			list, i = parseList(lines, i)
			out = append(out, list)
		default:
			var para []string
			for i < len(lines) && strings.TrimSpace(lines[i]) != "" && (len(para) == 0 || !startsBlock(lines[i])) {
				para = append(para, strings.TrimRight(lines[i], " \t"))
				i++
			}
			out = append(out, node{Type: "paragraph", Content: parseInline(strings.Join(para, "\n"))})
		}
	}
	return out
}

// isRule reports a thematic break: three or more of -, * or _ and nothing
// else but spaces.
func isRule(line string) bool {
	if indentOf(line) > 3 {
		return false
	}
	t := strings.ReplaceAll(strings.ReplaceAll(line, " ", ""), "\t", "")
	return len(t) >= 3 && (strings.Trim(t, "-") == "" || strings.Trim(t, "*") == "" || strings.Trim(t, "_") == "")
}

func closesFence(line, fence string) bool {
	t := strings.TrimSpace(line)
	return len(t) >= len(fence) && strings.Trim(t, string(fence[0])) == "" && t[0] == fence[0]
}

func startsBlock(line string) bool {
	return headingRE.MatchString(line) || fenceRE.MatchString(line) || isRule(line) ||
		quoteRE.MatchString(line) || bulletRE.MatchString(line) || orderedRE.MatchString(line)
}

// parseList reads the list that starts at lines[i] and returns it with the
// index of the line after it. Items of the other kind end the list.
func parseList(lines []string, i int) (node, int) {
	ordered := orderedRE.MatchString(lines[i]) && !bulletRE.MatchString(lines[i])
	list := node{Type: "bulletList"}
	if ordered {
		list.Type = "orderedList"
		list.Attrs = map[string]any{"order": atoi(orderedRE.FindStringSubmatch(lines[i])[2])}
	}
	for i < len(lines) {
		var m []string
		var width int
		if ordered {
			if m = orderedRE.FindStringSubmatch(lines[i]); m == nil {
				break
			}
			width = len(m[1]) + len(m[2]) + 2
		} else {
			if m = bulletRE.FindStringSubmatch(lines[i]); m == nil || isRule(lines[i]) {
				break
			}
			width = len(m[1]) + 2
		}
		item := []string{m[3]}
		i++
		for i < len(lines) {
			l := lines[i]
			switch {
			case strings.TrimSpace(l) == "":
				// A blank line stays in the item only when indented text follows.
				j := i
				for j < len(lines) && strings.TrimSpace(lines[j]) == "" {
					j++
				}
				if j < len(lines) && indentOf(lines[j]) >= width {
					item = append(item, "")
					i++
					continue
				}
			case indentOf(l) >= width:
				item = append(item, strings.TrimPrefix(l, strings.Repeat(" ", width)))
				i++
				continue
			case !startsBlock(l) && strings.TrimSpace(item[len(item)-1]) != "":
				item = append(item, strings.TrimSpace(l)) // lazy continuation
				i++
				continue
			}
			break
		}
		content := parseBlocks(item)
		if len(content) == 0 {
			content = []node{{Type: "paragraph"}}
		}
		list.Content = append(list.Content, node{Type: "listItem", Content: content})
		for i < len(lines) && strings.TrimSpace(lines[i]) == "" && i+1 < len(lines) && (ordered && orderedRE.MatchString(lines[i+1]) || !ordered && bulletRE.MatchString(lines[i+1])) {
			i++ // a loose list is still one list
		}
	}
	return list, i
}

func indentOf(s string) int { return len(s) - len(strings.TrimLeft(s, " ")) }

func atoi(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 1
	}
	return n
}

// parseInline reads inline Markdown into text nodes with marks and hard
// breaks.
func parseInline(s string) []node {
	return mergeText(inline([]rune(s), nil))
}

func inline(rs []rune, marks []mark) []node {
	var out []node
	var buf []rune
	flush := func() {
		if len(buf) > 0 {
			out = append(out, textNode(string(buf), marks))
			buf = nil
		}
	}
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == '\\' && i+1 < len(rs) && isASCIIPunct(rs[i+1]):
			buf = append(buf, rs[i+1])
			i++
		case r == '\n':
			flush()
			out = append(out, node{Type: "hardBreak"})
		case r == '`':
			n := 1
			for i+n < len(rs) && rs[i+n] == '`' {
				n++
			}
			end := findRun(rs, i+n, '`', n)
			if end < 0 {
				buf = append(buf, []rune(strings.Repeat("`", n))...)
				i += n - 1
				continue
			}
			flush()
			code := string(rs[i+n : end])
			if len(code) > 2 && strings.HasPrefix(code, " ") && strings.HasSuffix(code, " ") && strings.Trim(code, " ") != "" {
				code = code[1 : len(code)-1]
			}
			out = append(out, textNode(code, append(copyMarks(marks), mark{Type: "code"})))
			i = end + n - 1
		case r == '[':
			label, href, next, ok := linkAt(rs, i)
			if !ok {
				buf = append(buf, r)
				continue
			}
			flush()
			out = append(out, inline(label, append(copyMarks(marks), mark{Type: "link", Attrs: map[string]any{"href": href}}))...)
			i = next - 1
		case r == '~' && i+1 < len(rs) && rs[i+1] == '~':
			end := findRun(rs, i+2, '~', 2)
			if end < 0 || end == i+2 {
				buf = append(buf, '~', '~')
				i++
				continue
			}
			flush()
			out = append(out, inline(rs[i+2:end], append(copyMarks(marks), mark{Type: "strike"}))...)
			i = end + 1
		case r == '*' || r == '_':
			n := 1
			if i+1 < len(rs) && rs[i+1] == r {
				n = 2
			}
			if r == '_' && i > 0 && isWordRune(rs[i-1]) {
				buf = append(buf, r)
				continue
			}
			if i+n >= len(rs) || unicode.IsSpace(rs[i+n]) {
				buf = append(buf, r)
				continue
			}
			end := findEmphasisEnd(rs, i+n, r, n)
			if end < 0 {
				buf = append(buf, []rune(strings.Repeat(string(r), n))...)
				i += n - 1
				continue
			}
			flush()
			m := "em"
			if n == 2 {
				m = "strong"
			}
			out = append(out, inline(rs[i+n:end], append(copyMarks(marks), mark{Type: m}))...)
			i = end + n - 1
		default:
			buf = append(buf, r)
		}
	}
	flush()
	return out
}

// findRun finds the next run of exactly n copies of c at or after from.
func findRun(rs []rune, from int, c rune, n int) int {
	for i := from; i < len(rs); i++ {
		if rs[i] == '\\' && c != '`' {
			i++
			continue
		}
		if rs[i] != c {
			continue
		}
		j := i
		for j < len(rs) && rs[j] == c {
			j++
		}
		if j-i == n {
			return i
		}
		i = j - 1
	}
	return -1
}

// findEmphasisEnd finds the closer of an emphasis opened with n copies of c:
// not preceded by a space, and for an underscore not followed by a letter or
// digit. Code spans and escapes are skipped.
func findEmphasisEnd(rs []rune, from int, c rune, n int) int {
	for i := from; i < len(rs); i++ {
		switch rs[i] {
		case '\\':
			i++
		case '`':
			k := 1
			for i+k < len(rs) && rs[i+k] == '`' {
				k++
			}
			if end := findRun(rs, i+k, '`', k); end >= 0 {
				i = end + k - 1
			} else {
				i += k - 1
			}
		case c:
			j := i
			for j < len(rs) && rs[j] == c {
				j++
			}
			if n == 1 && j-i >= 2 && c == '*' {
				// "**" inside "*...*": skip the strong run.
				i = j - 1
				continue
			}
			if j-i >= n && i > from && !unicode.IsSpace(rs[i-1]) {
				if c == '_' && j < len(rs) && isWordRune(rs[j]) {
					i = j - 1
					continue
				}
				return i
			}
			i = j - 1
		}
	}
	return -1
}

// linkAt reads "[label](href)" at rs[i] and returns the label, the href and
// the index after it.
func linkAt(rs []rune, i int) (label []rune, href string, next int, ok bool) {
	depth := 0
	j := i
	for ; j < len(rs); j++ {
		if rs[j] == '\\' {
			j++
			continue
		}
		if rs[j] == '[' {
			depth++
		} else if rs[j] == ']' {
			depth--
			if depth == 0 {
				break
			}
		}
	}
	if j >= len(rs) || j+1 >= len(rs) || rs[j+1] != '(' {
		return nil, "", 0, false
	}
	k := j + 2
	pdepth := 1
	for ; k < len(rs); k++ {
		if rs[k] == '(' {
			pdepth++
		} else if rs[k] == ')' {
			pdepth--
			if pdepth == 0 {
				break
			}
		}
	}
	if k >= len(rs) {
		return nil, "", 0, false
	}
	href = strings.TrimSpace(string(rs[j+2 : k]))
	if sp := strings.IndexAny(href, " \t"); sp >= 0 {
		href = href[:sp] // a title is dropped
	}
	if href == "" {
		return nil, "", 0, false
	}
	return rs[i+1 : j], href, k + 1, true
}

func isASCIIPunct(r rune) bool {
	return r < 128 && strings.ContainsRune("!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~", r)
}

func copyMarks(m []mark) []mark { return append([]mark(nil), m...) }

func textNode(s string, marks []mark) node {
	n := node{Type: "text", Text: s}
	if len(marks) > 0 {
		n.Marks = copyMarks(marks)
	}
	return n
}

// mergeText joins neighbouring text nodes that carry the same marks.
func mergeText(nodes []node) []node {
	var out []node
	for _, n := range nodes {
		if n.Type == "text" && len(out) > 0 {
			prev := &out[len(out)-1]
			if prev.Type == "text" && sameMarks(prev.Marks, n.Marks) {
				prev.Text += n.Text
				continue
			}
		}
		out = append(out, n)
	}
	return out
}

func sameMarks(a, b []mark) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Type != b[i].Type || fmt.Sprint(a[i].Attrs) != fmt.Sprint(b[i].Attrs) {
			return false
		}
	}
	return true
}
