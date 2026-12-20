// Package cmd is the command line (design §1.1). Arguments are read with the
// standard library's flag package; a flag after the first non-flag is read
// too.
package cmd

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/nlink-jp/slack-bot-mcp/internal/config"
)

// Version is set at build time (Makefile).
var Version = "dev"

// streams are the command's standard streams. Under mcp, out is the JSON-RPC
// channel and nothing else may write to it.
type streams struct {
	in       *os.File
	out, err io.Writer
}

// Execute runs the command line and exits.
func Execute() {
	os.Exit(Main(os.Args[1:], streams{in: os.Stdin, out: os.Stdout, err: os.Stderr}, config.OSEnv()))
}

const usage = `usage:
  slack-bot-mcp mcp     [--profile <name>] [--bot-token-env <name>]
  slack-bot-mcp watch   [--profile <name>] [--bot-token-env <name>] [--app-token-env <name>]
                        --format los|jsonl [--means <name>] [--state-dir <path>]
  slack-bot-mcp profile add <name> | list | remove <name>
  slack-bot-mcp doctor  [--profile <name>] [--bot-token-env <name>] [--app-token-env <name>] [--socket]
  slack-bot-mcp --version
`

// Main runs one command and returns its exit status.
func Main(args []string, s streams, env config.Env) int {
	if len(args) == 0 {
		fmt.Fprint(s.err, usage)
		return 2
	}
	var err error
	switch args[0] {
	case "--version", "-version":
		if len(args) != 1 {
			fmt.Fprint(s.err, usage)
			return 2
		}
		fmt.Fprintln(s.out, versionLine())
		return 0
	case "mcp":
		err = runMCP(args[1:], s, env)
	case "watch":
		err = runWatch(args[1:], s, env)
	case "profile":
		err = runProfile(args[1:], s, env)
	case "doctor":
		var ok bool
		ok, err = runDoctor(args[1:], s, env)
		if err == nil && !ok {
			return 1
		}
	case "-h", "--help", "help":
		fmt.Fprint(s.out, usage)
		return 0
	default:
		fmt.Fprintf(s.err, "unknown command %q\n%s", args[0], usage)
		return 2
	}
	if err != nil {
		var ue usageError
		if errors.As(err, &ue) {
			fmt.Fprintf(s.err, "slack-bot-mcp %s: %v\n%s", args[0], err, usage)
			return 2
		}
		fmt.Fprintf(s.err, "slack-bot-mcp %s: %v\n", args[0], err)
		return 1
	}
	return 0
}

func versionLine() string { return "slack-bot-mcp " + Version }

// usageError is a mistake in the command line.
type usageError struct{ error }

func usagef(format string, args ...any) error { return usageError{fmt.Errorf(format, args...)} }

// parseFlags reads fs's flags from args wherever they are, and returns the
// rest. A string flag given an empty value is refused (knowledge "A named
// settings file that is absent is an error").
func parseFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(io.Discard)
	var rest []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, flagError(err)
		}
		args = fs.Args()
		if len(args) == 0 {
			break
		}
		rest = append(rest, args[0])
		args = args[1:]
	}
	var empty []string
	fs.Visit(func(f *flag.Flag) {
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
			return
		}
		if f.Value.String() == "" {
			empty = append(empty, "--"+f.Name)
		}
	})
	if len(empty) > 0 {
		return nil, usagef("%s is empty; give a value or leave the flag out", strings.Join(empty, ", "))
	}
	return rest, nil
}

// flagError rewrites the flag package's error. A flag and its value written
// as one element (a registration's args do not pass through a shell) shows
// up as an unknown flag whose name holds a space.
func flagError(err error) error {
	msg := err.Error()
	if name, ok := strings.CutPrefix(msg, "flag provided but not defined: "); ok {
		if strings.Contains(name, " ") {
			return usagef("unknown flag %q: put the flag and its value in separate elements of args (no shell splits them)", name)
		}
		return usagef("unknown flag %s", name)
	}
	return usagef("%s", msg)
}

// tokenFlags are the flags that say where the tokens come from.
type tokenFlags struct {
	profile, botEnv, appEnv string
}

func (t *tokenFlags) add(fs *flag.FlagSet, app bool) {
	fs.StringVar(&t.profile, "profile", "", "the profile in the settings file")
	fs.StringVar(&t.botEnv, "bot-token-env", "", "read the bot token from this environment variable")
	if app {
		fs.StringVar(&t.appEnv, "app-token-env", "", "read the connection token from this environment variable")
	}
}

func (t *tokenFlags) request(needApp bool) (config.Request, error) {
	if t.profile != "" && !config.ValidName(t.profile) {
		return config.Request{}, usagef("--profile %q is not a profile name (letters, digits, _ and -, at most 64)", t.profile)
	}
	return config.Request{Profile: t.profile, BotEnv: t.botEnv, AppEnv: t.appEnv, NeedApp: needApp}, nil
}
