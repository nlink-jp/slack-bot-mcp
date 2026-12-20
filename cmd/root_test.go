package cmd

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nlink-jp/slack-bot-mcp/internal/config"
	"github.com/nlink-jp/slack-bot-mcp/internal/term"
)

const (
	testBot = "xoxb-test-0000000000-abcdefghij"
	testApp = "xapp-1-test-2222222222-uvwxyz"
)

func testEnv(t *testing.T) config.Env {
	t.Helper()
	return config.Env{Home: t.TempDir(), Getenv: func(string) string { return "" }}
}

// run runs Main with input on standard input (a pipe, not a terminal).
func run(t *testing.T, env config.Env, input string, args ...string) (int, string, string) {
	t.Helper()
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	go func() { pw.WriteString(input); pw.Close() }()
	var out, errb bytes.Buffer
	code := Main(args, streams{in: pr, out: &out, err: &errb}, env)
	return code, out.String(), errb.String()
}

func TestVersion(t *testing.T) {
	code, out, _ := run(t, testEnv(t), "", "--version")
	if code != 0 || out != "slack-bot-mcp "+Version+"\n" {
		t.Fatalf("--version = %d %q", code, out)
	}
	if code, _, _ := run(t, testEnv(t), "", "--version", "x"); code != 2 {
		t.Errorf("--version with an argument: %d", code)
	}
}

func TestParseFlags(t *testing.T) {
	newFS := func() (*flag.FlagSet, *string, *bool) {
		fs := flag.NewFlagSet("x", flag.ContinueOnError)
		p := fs.String("profile", "", "")
		b := fs.Bool("socket", false, "")
		return fs, p, b
	}
	fs, p, b := newFS()
	rest, err := parseFlags(fs, []string{"add", "--profile", "news", "name", "--socket"})
	if err != nil || *p != "news" || !*b || strings.Join(rest, " ") != "add name" {
		t.Fatalf("parseFlags = %v %v; profile %q socket %v", rest, err, *p, *b)
	}
	fs, _, _ = newFS()
	if _, err := parseFlags(fs, []string{"--profile="}); err == nil || !strings.Contains(err.Error(), "--profile is empty") {
		t.Errorf("an empty value: %v", err)
	}
	fs, _, _ = newFS()
	if _, err := parseFlags(fs, []string{"--profile news"}); err == nil || !strings.Contains(err.Error(), "separate elements") {
		t.Errorf("a flag and its value in one element: %v", err)
	}
	fs, _, _ = newFS()
	if _, err := parseFlags(fs, []string{"--nope"}); err == nil || !strings.Contains(err.Error(), "unknown flag -nope") {
		t.Errorf("an unknown flag: %v", err)
	}
}

func TestProfileAddListRemove(t *testing.T) {
	env := testEnv(t)
	code, _, errs := run(t, env, testBot+"\n"+testApp+"\n", "profile", "add", "news")
	if code != 0 {
		t.Fatalf("add: %d %s", code, errs)
	}
	if strings.Contains(errs, testBot) || strings.Contains(errs, testApp) {
		t.Fatalf("add printed a token: %s", errs)
	}
	path := filepath.Join(env.Home, ".config", "slack-bot-mcp", "config.toml")
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the file: %v %v", info, err)
	}
	// A second profile with no connection token (one line only).
	if code, _, errs := run(t, env, testBot+"\n", "profile", "add", "plain"); code != 0 {
		t.Fatalf("add plain: %s", errs)
	}
	code, out, _ := run(t, env, "", "profile", "list")
	if code != 0 || !strings.Contains(out, "news: bot token, connection token") || !strings.Contains(out, "plain: bot token\n") {
		t.Fatalf("list = %q", out)
	}
	if strings.Contains(out, testBot) {
		t.Fatal("list printed a token")
	}
	// Replacing needs a terminal to confirm.
	if code, _, errs := run(t, env, testBot+"\n", "profile", "add", "news"); code != 1 || !strings.Contains(errs, "exists") {
		t.Errorf("replacing without a terminal: %d %s", code, errs)
	}
	// At a terminal, replacing asks, and anything but y leaves it.
	isTerminal = func(*os.File) bool { return true }
	defer func() { isTerminal = term.IsTerminal }()
	if code, _, errs := run(t, env, "n\n"+testApp+"\n", "profile", "add", "news"); code != 1 || !strings.Contains(errs, "Replace it? [y/N]") || !strings.Contains(errs, "left as it is") {
		t.Errorf("declining: %d %s", code, errs)
	}
	if f, _ := config.Read(path); f.Profiles["news"].AppToken != testApp {
		t.Error("declining changed the profile")
	}
	if code, _, errs := run(t, env, "y\n"+testBot+"\n\n", "profile", "add", "news"); code != 0 {
		t.Errorf("confirming: %d %s", code, errs)
	}
	if f, _ := config.Read(path); f.Profiles["news"].AppToken != "" || f.Profiles["news"].BotToken != testBot {
		t.Error("confirming did not replace the profile")
	}
	isTerminal = term.IsTerminal
	// A wrong token is refused before anything is written.
	if code, _, errs := run(t, env, testApp+"\n", "profile", "add", "bad"); code != 1 || !strings.Contains(errs, "not a bot token") {
		t.Errorf("a connection token as the bot token: %d %s", code, errs)
	}
	if code, _, errs := run(t, env, "", "profile", "remove", "plain"); code != 0 {
		t.Fatalf("remove: %s", errs)
	}
	f, err := config.Read(path)
	if err != nil || len(f.Profiles) != 1 {
		t.Fatalf("after remove: %+v %v", f, err)
	}
	if code, _, _ := run(t, env, "", "profile", "remove", "plain"); code != 1 {
		t.Error("removing an absent profile succeeded")
	}
	if code, _, _ := run(t, env, "", "profile", "add", "a b"); code != 2 {
		t.Error("a bad name was accepted")
	}
}

// Removing the default profile clears default_profile, or the file would no
// longer read.
func TestProfileRemoveDefault(t *testing.T) {
	env := testEnv(t)
	path := filepath.Join(env.Home, ".config", "slack-bot-mcp", "config.toml")
	if err := config.Write(path, &config.File{DefaultProfile: "a", Profiles: map[string]config.Profile{"a": {BotToken: testBot}, "b": {BotToken: testBot}}}); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := run(t, env, "", "profile", "remove", "a"); code != 0 {
		t.Fatalf("remove: %s", errs)
	}
	f, err := config.Read(path)
	if err != nil || f.DefaultProfile != "" {
		t.Fatalf("after removing the default: %+v %v", f, err)
	}
}
