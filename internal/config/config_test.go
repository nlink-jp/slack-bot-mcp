package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	bot  = "xoxb-test-0000000000-abcdefghij"
	bot2 = "xoxb-test-1111111111-klmnopqrst"
	app  = "xapp-1-test-2222222222-uvwxyz"
)

func testEnv(t *testing.T, vars map[string]string) Env {
	t.Helper()
	home := t.TempDir()
	return Env{Home: home, Getenv: func(k string) string { return vars[k] }}
}

func writeFile(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func dotConfig(env Env) string {
	return filepath.Join(env.Home, ".config", "slack-bot-mcp", "config.toml")
}
func appSupport(env Env) string {
	return filepath.Join(env.Home, "Library", "Application Support", "slack-bot-mcp", "config.toml")
}

const good = `default_profile = "news"
[profiles.news]
bot_token = "` + bot + `"
app_token = "` + app + `"
[profiles.other]
bot_token = "` + bot2 + `"
`

func noSecret(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		return
	}
	for _, s := range []string{bot, bot2, app, "test-0000", "test-2222"} {
		if strings.Contains(err.Error(), s) {
			t.Fatalf("the error quotes a token: %v", err)
		}
	}
}

func TestSearchOrder(t *testing.T) {
	env := testEnv(t, nil)
	xdg := filepath.Join(env.Home, "xdg")
	env.Getenv = func(k string) string {
		if k == "XDG_CONFIG_HOME" {
			return xdg
		}
		return ""
	}
	got := SearchPaths(env)
	want := []string{filepath.Join(xdg, "slack-bot-mcp", "config.toml"), dotConfig(env), appSupport(env)}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("SearchPaths = %v, want %v", got, want)
	}
	// Only the first that exists is read.
	writeFile(t, appSupport(env), good, 0o600)
	if p, _ := Find(env); p != appSupport(env) {
		t.Errorf("Find = %q, want the Application Support file", p)
	}
	writeFile(t, dotConfig(env), good, 0o600)
	if p, _ := Find(env); p != dotConfig(env) {
		t.Errorf("Find = %q, want ~/.config", p)
	}
	writeFile(t, want[0], good, 0o600)
	if p, _ := Find(env); p != want[0] {
		t.Errorf("Find = %q, want XDG_CONFIG_HOME", p)
	}
	// A relative XDG_CONFIG_HOME is ignored (the XDG spec).
	env.Getenv = func(k string) string {
		if k == "XDG_CONFIG_HOME" {
			return "relative"
		}
		return ""
	}
	if got := SearchPaths(env); len(got) != 2 {
		t.Errorf("a relative XDG_CONFIG_HOME was used: %v", got)
	}
}

func TestReadRefusals(t *testing.T) {
	for _, c := range []struct {
		name, body string
		mode       os.FileMode
		want       string
	}{
		{"mode 0644", good, 0o644, "chmod 600"},
		{"mode 0640", good, 0o640, "chmod 600"},
		{"unknown key", "colour = \"red\"\n" + good, 0o600, "unknown keys: colour"},
		{"unknown profile key", "[profiles.a]\nbot_token = \"" + bot + "\"\nbot = \"x\"\n", 0o600, "unknown keys: profiles.a.bot"},
		{"no bot token", "[profiles.a]\napp_token = \"" + app + "\"\n", 0o600, "has no bot_token"},
		{"tokens swapped", "[profiles.a]\nbot_token = \"" + app + "\"\n", 0o600, "this is a connection token, not a bot token"},
		{"bad prefix", "[profiles.a]\nbot_token = \"xoxp-0000000000\"\n", 0o600, "starts with xoxb-"},
		{"space in token", "[profiles.a]\nbot_token = \"xoxb-000 0000\"\n", 0o600, "no spaces"},
		{"short token", "[profiles.a]\nbot_token = \"xoxb-\"\n", 0o600, "8 to 512"},
		{"bad profile name", "[profiles.\"a b\"]\nbot_token = \"" + bot + "\"\n", 0o600, "profile name"},
		{"default names nothing", "default_profile = \"x\"\n[profiles.a]\nbot_token = \"" + bot + "\"\n", 0o600, "names no profile"},
		{"not TOML", "bot_token = \"" + bot + "\n", 0o600, "not valid TOML"},
		{"wrong type", "default_profile = 3\n", 0o600, "wrong type"},
		{"token as a key", "[profiles.a]\nbot_token = \"" + bot + "\"\n\"" + bot2 + "\" = 1\n", 0o600, "(hidden)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := testEnv(t, nil)
			writeFile(t, dotConfig(env), c.body, c.mode)
			_, err := Read(dotConfig(env))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Read = %v, want an error containing %q", err, c.want)
			}
			noSecret(t, err)
		})
	}
}

func TestReadRefusesLinksAndLargeFiles(t *testing.T) {
	env := testEnv(t, nil)
	real := filepath.Join(env.Home, "real.toml")
	writeFile(t, real, good, 0o600)
	if err := os.MkdirAll(filepath.Dir(dotConfig(env)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, dotConfig(env)); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(dotConfig(env)); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("a link was read: %v", err)
	}
	// A link found first is refused, not skipped for the next file.
	writeFile(t, appSupport(env), good, 0o600)
	if p, _ := Find(env); p != dotConfig(env) {
		t.Errorf("Find skipped the link: %q", p)
	}
	big := filepath.Join(env.Home, "big.toml")
	writeFile(t, big, good+"# "+strings.Repeat("x", MaxFileSize)+"\n", 0o600)
	if _, err := Read(big); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("a large file was read: %v", err)
	}
}

func TestResolve(t *testing.T) {
	vars := map[string]string{"LOS_KEY_BOT": bot2, "LOS_KEY_APP": app, "EMPTY": "", "SLACK_BOT_TOKEN": "xoxb-should-never-be-read"}
	env := testEnv(t, vars)
	writeFile(t, dotConfig(env), good, 0o600)

	t.Run("default profile", func(t *testing.T) {
		tok, err := Resolve(env, Request{NeedApp: true})
		if err != nil || tok.Bot != bot || tok.App != app || tok.ProfileName != "news" {
			t.Fatalf("Resolve = %+v, %v", tok, err)
		}
		if !strings.Contains(tok.BotFrom, "profile news") {
			t.Errorf("BotFrom = %q", tok.BotFrom)
		}
	})
	t.Run("named profile without an app token", func(t *testing.T) {
		tok, err := Resolve(env, Request{Profile: "other"})
		if err != nil || tok.Bot != bot2 || tok.App != "" {
			t.Fatalf("Resolve = %+v, %v", tok, err)
		}
		_, err = Resolve(env, Request{Profile: "other", NeedApp: true})
		if err == nil || !strings.Contains(err.Error(), "has no app_token") {
			t.Fatalf("watch without an app token: %v", err)
		}
	})
	t.Run("named profile absent", func(t *testing.T) {
		_, err := Resolve(env, Request{Profile: "nope"})
		if err == nil || !strings.Contains(err.Error(), "has no profile nope") {
			t.Fatalf("Resolve = %v", err)
		}
	})
	t.Run("environment named", func(t *testing.T) {
		tok, err := Resolve(env, Request{BotEnv: "LOS_KEY_BOT", AppEnv: "LOS_KEY_APP", NeedApp: true})
		if err != nil || tok.Bot != bot2 || tok.App != app || tok.ProfileName != "" {
			t.Fatalf("Resolve = %+v, %v", tok, err)
		}
		if tok.BotFrom != "the environment variable LOS_KEY_BOT" {
			t.Errorf("BotFrom = %q", tok.BotFrom)
		}
	})
	t.Run("environment named but empty", func(t *testing.T) {
		for _, name := range []string{"EMPTY", "ABSENT"} {
			_, err := Resolve(env, Request{BotEnv: name})
			if err == nil || !strings.Contains(err.Error(), name+" is not set or is empty") {
				t.Errorf("%s: %v", name, err)
			}
		}
	})
	t.Run("environment holds the wrong kind", func(t *testing.T) {
		_, err := Resolve(env, Request{BotEnv: "LOS_KEY_APP"})
		if err == nil || !strings.Contains(err.Error(), "LOS_KEY_APP") {
			t.Fatalf("Resolve = %v", err)
		}
		noSecret(t, err)
	})
	t.Run("fixed names are never read", func(t *testing.T) {
		empty := testEnv(t, vars)
		_, err := Resolve(empty, Request{})
		if !errors.Is(err, ErrNoToken) {
			t.Fatalf("with SLACK_BOT_TOKEN set and nothing named: %v", err)
		}
	})
	t.Run("no default profile", func(t *testing.T) {
		e := testEnv(t, nil)
		writeFile(t, dotConfig(e), "[profiles.a]\nbot_token = \""+bot+"\"\n", 0o600)
		_, err := Resolve(e, Request{})
		if err == nil || !strings.Contains(err.Error(), "--profile") {
			t.Fatalf("Resolve = %v", err)
		}
	})
	t.Run("profile named, no file", func(t *testing.T) {
		e := testEnv(t, nil)
		_, err := Resolve(e, Request{Profile: "news"})
		if err == nil || !strings.Contains(err.Error(), "there is no settings file") {
			t.Fatalf("Resolve = %v", err)
		}
	})
}

func TestWriteRoundTrip(t *testing.T) {
	env := testEnv(t, nil)
	f, err := ForWriting(env)
	if err != nil {
		t.Fatal(err)
	}
	f.Profiles["news"] = Profile{BotToken: bot, AppToken: app}
	f.Profiles["b"] = Profile{BotToken: bot2}
	f.DefaultProfile = "news"
	if err := Write(f.Path, f); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(f.Path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %04o, want 0600", info.Mode().Perm())
	}
	dir, _ := os.Stat(filepath.Dir(f.Path))
	if dir.Mode().Perm() != 0o700 {
		t.Errorf("directory mode = %04o, want 0700", dir.Mode().Perm())
	}
	got, err := Read(f.Path)
	if err != nil {
		t.Fatal(err)
	}
	if got.DefaultProfile != "news" || got.Profiles["news"] != (Profile{bot, app}) || got.Profiles["b"] != (Profile{BotToken: bot2}) {
		t.Fatalf("read back %+v", got)
	}
	// Replacing keeps the mode even when the old file had another one.
	if err := os.Chmod(f.Path, 0o400); err != nil {
		t.Fatal(err)
	}
	delete(got.Profiles, "b")
	if err := Write(got.Path, got); err != nil {
		t.Fatal(err)
	}
	info, _ = os.Stat(f.Path)
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode after replacing = %04o, want 0600", info.Mode().Perm())
	}
	entries, _ := os.ReadDir(filepath.Dir(f.Path))
	if len(entries) != 1 {
		t.Errorf("a temporary file was left: %v", entries)
	}
}

func TestForWritingRefusesAnotherFile(t *testing.T) {
	env := testEnv(t, nil)
	writeFile(t, appSupport(env), good, 0o600)
	_, err := ForWriting(env)
	if err == nil || !strings.Contains(err.Error(), "would then be read instead") {
		t.Fatalf("ForWriting = %v", err)
	}
}

// upload_file may not send from the settings directories or the state (design
// §3.4).
func TestProtected(t *testing.T) {
	env := testEnv(t, nil)
	xdg := filepath.Join(env.Home, "xdg")
	env.Getenv = func(k string) string {
		if k == "XDG_CONFIG_HOME" {
			return xdg
		}
		return ""
	}
	got := strings.Join(Protected(env), "|")
	want := strings.Join([]string{
		filepath.Join(xdg, "slack-bot-mcp"),
		filepath.Dir(dotConfig(env)),
		filepath.Dir(appSupport(env)),
		StateRoot(env),
	}, "|")
	if got != want {
		t.Fatalf("Protected = %s, want %s", got, want)
	}
	if p := Protected(Env{Getenv: func(string) string { return "" }}); len(p) != 0 {
		t.Errorf("no home, yet %v", p)
	}
}
