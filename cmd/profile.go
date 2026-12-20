package cmd

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/nlink-jp/slack-bot-mcp/internal/config"
	"github.com/nlink-jp/slack-bot-mcp/internal/term"
)

// runProfile is profile add | list | remove (design §1.4).
func runProfile(args []string, s streams, env config.Env) error {
	fs := flag.NewFlagSet("profile", flag.ContinueOnError)
	rest, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		return usagef("say add, list or remove")
	}
	switch rest[0] {
	case "list":
		if len(rest) != 1 {
			return usagef("list takes no name")
		}
		return profileList(s, env)
	case "add", "remove":
		if len(rest) != 2 {
			return usagef("%s takes one profile name", rest[0])
		}
		if !config.ValidName(rest[1]) {
			return usagef("%q is not a profile name (letters, digits, _ and -, at most 64)", rest[1])
		}
		if rest[0] == "add" {
			return profileAdd(rest[1], s, env)
		}
		return profileRemove(rest[1], s, env)
	}
	return usagef("unknown profile command %q", rest[0])
}

func profileList(s streams, env config.Env) error {
	path, err := config.Find(env)
	if err != nil {
		return err
	}
	if path == "" {
		fmt.Fprintf(s.out, "no settings file (looked in %s)\n", strings.Join(config.SearchPaths(env), ", "))
		return nil
	}
	f, err := config.Read(path)
	if err != nil {
		return err
	}
	fmt.Fprintln(s.out, path)
	if len(f.Profiles) == 0 {
		fmt.Fprintln(s.out, "  no profiles")
	}
	for _, name := range f.Names() {
		tokens := "bot token"
		if f.Profiles[name].AppToken != "" {
			tokens += ", connection token"
		}
		mark := ""
		if name == f.DefaultProfile {
			mark = "  (default)"
		}
		fmt.Fprintf(s.out, "  %s: %s%s\n", name, tokens, mark)
	}
	return nil
}

// isTerminal is term.IsTerminal; a test answers for it.
var isTerminal = term.IsTerminal

func profileAdd(name string, s streams, env config.Env) error {
	f, err := config.ForWriting(env)
	if err != nil {
		return err
	}
	in := bufio.NewReader(s.in)
	interactive := isTerminal(s.in)
	if _, ok := f.Profiles[name]; ok {
		if !interactive {
			return fmt.Errorf("profile %s exists in %s; to replace it, run this in a terminal and confirm, or remove it first", name, f.Path)
		}
		fmt.Fprintf(s.err, "Profile %s exists in %s. Replace it? [y/N] ", name, f.Path)
		answer, err := term.ReadLine(in)
		if err != nil {
			return err
		}
		if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
			return errors.New("left as it is")
		}
	}
	read := func(prompt string) (string, error) {
		if interactive {
			fmt.Fprint(s.err, prompt)
		}
		line, err := term.ReadSecret(s.in, in)
		if interactive {
			fmt.Fprintln(s.err)
		}
		return strings.TrimSpace(line), err
	}
	bot, err := read("Bot token (xoxb-…, not shown): ")
	if err != nil {
		return fmt.Errorf("reading the bot token: %v", err)
	}
	if err := config.CheckToken(config.Bot, bot); err != nil {
		return err
	}
	app, err := read("Connection token (xapp-…, for watch; empty to skip, not shown): ")
	if errors.Is(err, io.EOF) && !interactive {
		app, err = "", nil // piped input with no second line: no connection token
	}
	if err != nil {
		return fmt.Errorf("reading the connection token: %v", err)
	}
	if app != "" {
		if err := config.CheckToken(config.App, app); err != nil {
			return err
		}
	}
	f.Profiles[name] = config.Profile{BotToken: bot, AppToken: app}
	if err := config.Write(f.Path, f); err != nil {
		return err
	}
	fmt.Fprintf(s.err, "Saved profile %s in %s (mode 600).\n", name, f.Path)
	if f.DefaultProfile == "" {
		fmt.Fprintf(s.err, "There is no default_profile: name the profile with --profile %s, or add default_profile = \"%s\" to the file.\n", name, name)
	}
	return nil
}

func profileRemove(name string, s streams, env config.Env) error {
	f, err := config.ForWriting(env)
	if err != nil {
		return err
	}
	if _, ok := f.Profiles[name]; !ok {
		return fmt.Errorf("%s has no profile %s", f.Path, name)
	}
	delete(f.Profiles, name)
	if f.DefaultProfile == name {
		f.DefaultProfile = ""
		fmt.Fprintf(s.err, "%s was the default; there is no default_profile now.\n", name)
	}
	if err := config.Write(f.Path, f); err != nil {
		return err
	}
	fmt.Fprintf(s.err, "Removed profile %s from %s.\n", name, f.Path)
	return nil
}
