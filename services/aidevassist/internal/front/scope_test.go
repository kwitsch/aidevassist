package front

import (
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

func env(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestScope(t *testing.T) {
	cases := []struct {
		name      string
		env       map[string]string
		wantDir   string
		wantDepth int
	}{
		{"working directory without a project directory", nil, "/work", 0},
		{"project directory of the session", map[string]string{EnvProjectDir: "/repo/"}, "/repo", 0},
		{"relative project directory is ignored", map[string]string{EnvProjectDir: "repo"}, "/work", 0},
		{"nested call", map[string]string{EnvDepth: "2"}, "/work", 2},
		{"unreadable depth counts as nested", map[string]string{EnvDepth: "x"}, "/work", 1},
		{"negative depth counts as nested", map[string]string{EnvDepth: "-1"}, "/work", 1},
	}

	for _, c := range cases {
		got := Scope(env(c.env), "/work", api.ClientMCP, 42)
		if got.ProjectDir != c.wantDir || got.Depth != c.wantDepth || got.Client != api.ClientMCP || got.PID != 42 {
			t.Errorf("%s: scope = %+v, want dir %s and depth %d", c.name, got, c.wantDir, c.wantDepth)
		}
	}
}
