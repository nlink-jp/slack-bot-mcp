package cmd

import (
	"context"
	"flag"
	"fmt"
	"log/slog"

	"github.com/nlink-jp/mcptool"
	"github.com/nlink-jp/mcptool/serve"

	"github.com/nlink-jp/slack-bot-mcp/internal/config"
	"github.com/nlink-jp/slack-bot-mcp/internal/ratewin"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi/writer"
	"github.com/nlink-jp/slack-bot-mcp/internal/tools"
)

// workers lets a read answer while a slow call (a rate-limit wait) runs.
const workers = 4

// runMCP serves the MCP tools over stdio (design §3.1). It checks the token
// before the handshake, so a client that cannot start the server sees why on
// standard error.
func runMCP(args []string, s streams, env config.Env) error {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	var tf tokenFlags
	tf.add(fs, false)
	rest, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 0 {
		return usagef("mcp takes no arguments")
	}
	req, err := tf.request(false)
	if err != nil {
		return err
	}
	tok, err := config.Resolve(env, req)
	if err != nil {
		return err
	}
	return serveMCP(context.Background(), tok, slackapi.Options{}, config.Protected(env), s)
}

func serveMCP(ctx context.Context, tok config.Tokens, opts slackapi.Options, protected []string, s streams) error {
	logger := slog.New(slog.NewTextHandler(s.err, &slog.HandlerOptions{Level: slog.LevelWarn}))
	srv, err := newMCPServer(ctx, tok, opts, protected, logger)
	if err != nil {
		return err
	}
	return serve.Run(ctx, srv, serve.Options{Stdin: s.in, Stdout: s.out, Logger: logger})
}

// newGate gives the window every tool call of this process goes through
// (design §2.2); a test replaces it to see the calls.
var newGate = func() func(context.Context, string) error {
	return ratewin.NewGate(ratewin.Clock{}).Wait
}

// newMCPServer checks the bot token and registers the tools, reading and
// writing through one gate.
func newMCPServer(ctx context.Context, tok config.Tokens, opts slackapi.Options, protected []string, logger *slog.Logger) (*mcptool.Server, error) {
	if opts.Gate == nil {
		opts.Gate = newGate()
	}
	read := slackapi.NewReader(tok.Bot, opts)
	who, err := authTest(ctx, read)
	if err != nil {
		return nil, fmt.Errorf("checking the bot token from %s: %v; run `slack-bot-mcp doctor` with the same flags", tok.BotFrom, err)
	}
	srv, err := mcptool.New(mcptool.Info{Name: "slack-bot-mcp", Version: Version, Instructions: tools.Instructions},
		mcptool.Options{Workers: workers, Logger: logger})
	if err != nil {
		return nil, err
	}
	if err := tools.Register(srv, tools.Slack{Read: read, Write: writer.New(tok.Bot, opts), Protected: protected}, who.Scopes); err != nil {
		return nil, err
	}
	return srv, nil
}

// identity is what auth.test says about the token.
type identity struct {
	Team, TeamID, User, UserID, BotID string
	Scopes                            []string
}

func authTest(ctx context.Context, r *slackapi.Reader) (identity, error) {
	resp, err := r.Call(ctx, slackapi.AuthTest, nil)
	if err != nil {
		return identity{}, err
	}
	var a struct {
		Team   string `json:"team"`
		TeamID string `json:"team_id"`
		User   string `json:"user"`
		UserID string `json:"user_id"`
		BotID  string `json:"bot_id"`
	}
	if err := resp.Decode(&a); err != nil {
		return identity{}, err
	}
	return identity{Team: a.Team, TeamID: a.TeamID, User: a.User, UserID: a.UserID, BotID: a.BotID, Scopes: resp.Scopes}, nil
}
