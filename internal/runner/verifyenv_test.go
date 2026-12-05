package runner

import "testing"

func TestValidateVerifyEnv(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		ok   bool
	}{
		{"none", nil, true},
		{"credentials", map[string]string{"TEST_USER": "a", "TEST_USER_PASSWORD": "b", "API_TOKEN": "c", "ADMIN_PASSWORD": "d"}, true},
		{"lower case", map[string]string{"password": "x"}, false},
		{"leading digit", map[string]string{"1PASSWORD": "x"}, false},
		{"dash", map[string]string{"A-B": "x"}, false},
		{"empty name", map[string]string{"": "x"}, false},
		{"path", map[string]string{"PATH": "/tmp"}, false},
		{"home", map[string]string{"HOME": "/tmp"}, false},
		{"proxy", map[string]string{"HTTPS_PROXY": "http://evil"}, false},
		{"gateway key", map[string]string{"ANTHROPIC_AUTH_TOKEN": "x"}, false},
		{"gateway url", map[string]string{"OPENAI_BASE_URL": "http://evil"}, false},
		{"loader", map[string]string{"LD_PRELOAD": "/tmp/x.so"}, false},
		{"node options", map[string]string{"NODE_OPTIONS": "--require /tmp/x.js"}, false},
		{"claude", map[string]string{"CLAUDE_CONFIG_DIR": "/tmp"}, false},
		{"frankie", map[string]string{"FRANKIE_ANYTHING": "x"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateVerifyEnv(tc.env)
			if (err == nil) != tc.ok {
				t.Errorf("ValidateVerifyEnv(%v) = %v, want ok=%v", tc.env, err, tc.ok)
			}
		})
	}
}
