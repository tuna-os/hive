package rotation

import (
	"os"
	"path/filepath"
	"testing"
)

func writeTmp(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestExtractCopilotConfigToken(t *testing.T) {
	cases := []struct {
		name, content, want string
	}{
		{"copilotTokens string", `{"copilotTokens":{"a":" tok1 "}}`, "tok1"},
		{"copilotTokens masked then real", `{"copilotTokens":{"a":"x***y"}}`, ""},
		{"copilotTokens object", `{"copilotTokens":{"a":{"token":"tok2"}}}`, "tok2"},
		{"copilotTokens object masked", `{"copilotTokens":{"a":{"token":"a***"}}}`, ""},
		{"comment lines skipped", "// comment\n{\"copilotTokens\":{\"a\":\"tok3\"}}", "tok3"},
		{"oauth_token fallback", `{"github.com":{"oauth_token":"tok4"}}`, "tok4"},
		{"oauth_token masked", `{"github.com":{"oauth_token":"***"}}`, ""},
		{"invalid json", `{not json`, ""},
		{"empty", `{}`, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := extractCopilotConfigToken(writeTmp(t, "c.json", c.content)); got != c.want {
				t.Fatalf("got %q want %q", got, c.want)
			}
		})
	}
	if got := extractCopilotConfigToken(filepath.Join(t.TempDir(), "missing.json")); got != "" {
		t.Fatalf("missing file: got %q", got)
	}
}

func TestCopilotProber_ResolveToken(t *testing.T) {
	t.Setenv("COPILOT_GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("HOME", t.TempDir())

	if got := (CopilotProber{Token: "explicit"}).resolveToken(); got != "explicit" {
		t.Fatalf("explicit: %q", got)
	}
	jsonPath := writeTmp(t, "c.json", `{"copilotTokens":{"a":"fromjson"}}`)
	if got := (CopilotProber{CredentialsPath: jsonPath}).resolveToken(); got != "fromjson" {
		t.Fatalf("json: %q", got)
	}
	// .json path with no extractable token falls back to raw file contents.
	rawJSON := writeTmp(t, "raw.json", "  rawvalue \n")
	if got := (CopilotProber{CredentialsPath: rawJSON}).resolveToken(); got != "rawvalue" {
		t.Fatalf("raw json: %q", got)
	}
	plain := writeTmp(t, "tok", "plain\n")
	if got := (CopilotProber{CredentialsPath: plain}).resolveToken(); got != "plain" {
		t.Fatalf("plain: %q", got)
	}
	empty := writeTmp(t, "empty", "  \n")
	if got := (CopilotProber{CredentialsPath: empty}).resolveToken(); got != "" {
		t.Fatalf("empty: %q", got)
	}
	if got := (CopilotProber{CredentialsPath: filepath.Join(t.TempDir(), "nope")}).resolveToken(); got != "" {
		t.Fatalf("missing: %q", got)
	}

	// Environment precedence.
	t.Setenv("GITHUB_TOKEN", "gh3")
	if got := (CopilotProber{}).resolveToken(); got != "gh3" {
		t.Fatalf("GITHUB_TOKEN: %q", got)
	}
	t.Setenv("GH_TOKEN", "gh2")
	if got := (CopilotProber{}).resolveToken(); got != "gh2" {
		t.Fatalf("GH_TOKEN: %q", got)
	}
	t.Setenv("COPILOT_GITHUB_TOKEN", "gh1")
	if got := (CopilotProber{}).resolveToken(); got != "gh1" {
		t.Fatalf("COPILOT_GITHUB_TOKEN: %q", got)
	}
}

func TestCopilotProber_ResolveToken_HomeConfigs(t *testing.T) {
	t.Setenv("COPILOT_GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	for _, rel := range []string{
		filepath.Join(".copilot", "config.json"),
		filepath.Join(".config", "github-copilot", "hosts.json"),
		filepath.Join(".config", "github-copilot", "apps.json"),
	} {
		home := t.TempDir()
		t.Setenv("HOME", home)
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(`{"x":{"oauth_token":"home-tok"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := (CopilotProber{}).resolveToken(); got != "home-tok" {
			t.Fatalf("%s: got %q", rel, got)
		}
	}
}
