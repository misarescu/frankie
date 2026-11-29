package connectors

import "testing"

func TestSameHookURL(t *testing.T) {
	const url = "https://hooks.example.com/hooks/abc"
	for _, tt := range []struct {
		other string
		want  bool
	}{
		{"https://hooks.example.com/hooks/abc", true},
		{"https://hooks.example.com/hooks/abc/", true},
		{"https://HOOKS.example.com/hooks/abc", true},
		{"http://hooks.example.com/hooks/abc", false},
		{"https://hooks.example.com/hooks/abd", false},
		{"https://other.example.com/hooks/abc", false},
		{"", false},
	} {
		if got := SameHookURL(url, tt.other); got != tt.want {
			t.Errorf("SameHookURL(%q, %q) = %v, want %v", url, tt.other, got, tt.want)
		}
	}
}
