package askhuman

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/domain"
)

func serveOpenIssue(t *testing.T, ask Ask, open OpenIssue) string {
	t.Helper()
	srv := httptest.NewServer(&Handler{Ask: ask, OpenIssue: open})
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestOpenIssueToolIsListedOnlyWhenOffered(t *testing.T) {
	noAsk := func(context.Context, string) (string, error) { return "", nil }
	noOpen := func(context.Context, domain.AgentIssueRequest) (Opened, error) { return Opened{}, nil }
	tests := []struct {
		name         string
		ask          Ask
		open         OpenIssue
		wantAsk      bool
		wantOpenTool bool
	}{
		{"both", noAsk, noOpen, true, true},
		{"only open_issue", nil, noOpen, false, true},
		{"only ask_human", noAsk, nil, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			url := serveOpenIssue(t, tt.ask, tt.open)
			_, list := post(t, url, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
			if got := strings.Contains(list, `"name":"ask_human"`); got != tt.wantAsk {
				t.Errorf("ask_human listed = %v: %s", got, list)
			}
			if got := strings.Contains(list, `"name":"open_issue"`); got != tt.wantOpenTool {
				t.Errorf("open_issue listed = %v: %s", got, list)
			}
			if !tt.wantOpenTool {
				_, call := post(t, url, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"open_issue","arguments":{"title":"x"}}}`)
				if !strings.Contains(call, `"code":-32602`) {
					t.Errorf("calling an unoffered tool = %s", call)
				}
			}
		})
	}
}

func TestOpenIssueCall(t *testing.T) {
	var got domain.AgentIssueRequest
	url := serveOpenIssue(t, nil, func(_ context.Context, r domain.AgentIssueRequest) (Opened, error) {
		got = r
		return Opened{Key: "gc-12", URL: "https://github.com/o/r/issues/12"}, nil
	})
	_, out := post(t, url, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"open_issue","arguments":{"title":"  Add retry  ","body":"Details"}}}`)
	if got.Type != domain.IssueTask || got.Title != "Add retry" || got.Body != "Details" {
		t.Errorf("request = %+v", got)
	}
	if !strings.Contains(out, "gc-12") || !strings.Contains(out, "issues/12") || !strings.Contains(out, `"isError":false`) {
		t.Errorf("result = %s", out)
	}
}

func TestOpenIssueCallFailures(t *testing.T) {
	calls := 0
	url := serveOpenIssue(t, nil, func(context.Context, domain.AgentIssueRequest) (Opened, error) {
		calls++
		return Opened{}, errors.New("this step opened 5 issues already")
	})
	tests := []struct{ name, args, want string }{
		{"no title", `{"title":" ","body":"b"}`, "the title is empty"},
		{"an epic", `{"type":"epic","title":"t","body":"b"}`, "a task, a bug or a story"},
		{"too long", `{"title":"` + strings.Repeat("x", 300) + `","body":"b"}`, "longer than 256"},
	}
	for _, tt := range tests {
		_, out := post(t, url, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"open_issue","arguments":`+tt.args+`}}`)
		if !strings.Contains(out, tt.want) || !strings.Contains(out, `"isError":true`) {
			t.Errorf("%s: %s", tt.name, out)
		}
	}
	if calls != 0 {
		t.Errorf("a refused request reached the control plane %d times", calls)
	}
	_, out := post(t, url, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"open_issue","arguments":{"title":"t","body":"b"}}}`)
	if !strings.Contains(out, "opened 5 issues already") || !strings.Contains(out, `"isError":true`) || calls != 1 {
		t.Errorf("control plane failure = %s (calls %d)", out, calls)
	}
}
