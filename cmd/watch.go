package cmd

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/nlink-jp/slack-bot-mcp/internal/catchup"
	"github.com/nlink-jp/slack-bot-mcp/internal/config"
	"github.com/nlink-jp/slack-bot-mcp/internal/events"
	jsonlsink "github.com/nlink-jp/slack-bot-mcp/internal/sink/jsonl"
	"github.com/nlink-jp/slack-bot-mcp/internal/sink/los"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
	"github.com/nlink-jp/slack-bot-mcp/internal/socketmode"
	"github.com/nlink-jp/slack-bot-mcp/internal/state"
	"github.com/nlink-jp/slack-bot-mcp/internal/watch"
)

// watchSetup is what the watch runs with; tests replace the Slack URL.
type watchSetup struct {
	api      slackapi.Options
	socket   socketmode.Options
	signals  bool
	stateDir string // "" means the form's own (LOS_STATE_DIR, or --state-dir and its default)
}

// runWatch runs the watch (design §4). Stdout carries only the form's lines
// (the los contract's, or JSON Lines); everything else goes to stderr.
func runWatch(args []string, s streams, env config.Env) error {
	return watchWith(context.Background(), args, s, env, watchSetup{signals: true})
}

func watchWith(ctx context.Context, args []string, s streams, env config.Env, ws watchSetup) error {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	var tf tokenFlags
	tf.add(fs, true)
	format := fs.String("format", "", "los or jsonl")
	means := fs.String("means", los.DefaultMeans, "the los means name that prefixes the kinds")
	stateDir := fs.String("state-dir", "", "the state directory (jsonl form)")
	rest, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 0 {
		return usagef("watch takes no arguments")
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	jsonl := false
	switch *format {
	case "los":
	case "jsonl":
		jsonl = true
	case "":
		return usagef("--format is required: los or jsonl")
	default:
		return usagef("--format %q: use los or jsonl", *format)
	}
	if jsonl && set["means"] {
		return usagef("--means is for --format los")
	}
	if !los.ValidMeans(*means) {
		return usagef("--means %q is not a los means name (lowercase letters, digits, _ and -, starting with a letter or digit, at most 64)", *means)
	}
	if !jsonl && *stateDir != "" {
		return usagef("--state-dir is for --format jsonl; under los the state directory is LOS_STATE_DIR")
	}
	req, err := tf.request(true)
	if err != nil {
		return err
	}
	dirPath := ws.stateDir
	var tok config.Tokens
	if jsonl {
		tok, err = config.Resolve(env, req)
		if err != nil {
			return err
		}
		if dirPath == "" {
			dirPath = *stateDir
		}
		if dirPath == "" {
			root := config.StateRoot(env)
			if root == "" {
				return fmt.Errorf("the home directory is unknown: give --state-dir")
			}
			name := tok.ProfileName
			if name == "" {
				name = "env" // every token came from the environment
			}
			dirPath = filepath.Join(root, name)
		}
		if !filepath.IsAbs(dirPath) {
			return fmt.Errorf("--state-dir is not an absolute path")
		}
	} else {
		if dirPath == "" {
			dirPath = env.Getenv("LOS_STATE_DIR")
		}
		if dirPath == "" {
			return fmt.Errorf("LOS_STATE_DIR is not set: under --format los the los supervisor gives the state directory")
		}
		if !filepath.IsAbs(dirPath) {
			return fmt.Errorf("LOS_STATE_DIR is not an absolute path")
		}
		tok, err = config.Resolve(env, req)
		if err != nil {
			return err
		}
	}

	logf := func(msg string) { fmt.Fprintln(s.err, "slack-bot-mcp watch: "+msg) }
	dir, err := state.Open(dirPath)
	if err != nil {
		return err
	}
	defer dir.Close()
	dir.Log = logf

	read := slackapi.NewReader(tok.Bot, ws.api)
	who, err := authTest(ctx, read)
	if err != nil {
		return fmt.Errorf("checking the bot token from %s: %v; run `slack-bot-mcp doctor` with the same flags", tok.BotFrom, err)
	}
	if !events.ValidUser(who.UserID) || !events.ValidBot(who.BotID) {
		return fmt.Errorf("the token from %s is not a bot token: auth.test names no bot", tok.BotFrom)
	}

	if ws.signals {
		var stop context.CancelFunc
		ctx, stop = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
	}
	sock := ws.socket
	sock.App = slackapi.NewReader(tok.App, ws.api)
	sock.Log = logf
	var sink watch.Sink
	if jsonl {
		sink = jsonlsink.New(jsonlsink.Options{Out: s.out, Log: logf})
	} else {
		sink = los.New(los.Options{Means: *means, Out: s.out, In: s.in, Dir: dir, Log: logf})
	}
	return watch.Run(ctx, watch.Options{
		Dir:      dir,
		Bot:      events.Bot{User: who.UserID, ID: who.BotID},
		Slack:    read,
		Sink:     sink,
		Socket:   sock,
		Log:      logf,
		Types:    catchup.Types(who.Scopes),
		OwnPosts: jsonl,
	})
}
