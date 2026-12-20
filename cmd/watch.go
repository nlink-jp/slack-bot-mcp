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
	stateDir string // "" means LOS_STATE_DIR
}

// runWatch runs the watch (design §4). Under --format los, stdout carries
// only the los contract's lines; everything else goes to stderr.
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
	switch *format {
	case "los":
	case "jsonl":
		return usagef("--format jsonl is not available in this version yet; use --format los")
	case "":
		return usagef("--format is required: los")
	default:
		return usagef("--format %q: use los", *format)
	}
	if !los.ValidMeans(*means) {
		return usagef("--means %q is not a los means name (lowercase letters, digits, _ and -, starting with a letter or digit, at most 64)", *means)
	}
	if *stateDir != "" {
		return usagef("--state-dir is for --format jsonl; under los the state directory is LOS_STATE_DIR")
	}
	dirPath := ws.stateDir
	if dirPath == "" {
		dirPath = env.Getenv("LOS_STATE_DIR")
	}
	if dirPath == "" {
		return fmt.Errorf("LOS_STATE_DIR is not set: under --format los the los supervisor gives the state directory")
	}
	if !filepath.IsAbs(dirPath) {
		return fmt.Errorf("LOS_STATE_DIR is not an absolute path")
	}
	req, err := tf.request(true)
	if err != nil {
		return err
	}
	tok, err := config.Resolve(env, req)
	if err != nil {
		return err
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
	sink := los.New(los.Options{Means: *means, Out: s.out, In: s.in, Dir: dir, Log: logf})
	return watch.Run(ctx, watch.Options{
		Dir:    dir,
		Bot:    events.Bot{User: who.UserID, ID: who.BotID},
		Slack:  read,
		Sink:   sink,
		Socket: sock,
		Log:    logf,
		Types:  catchup.Types(who.Scopes),
	})
}
