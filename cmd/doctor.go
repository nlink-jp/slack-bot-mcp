package cmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/nlink-jp/slack-bot-mcp/internal/config"
	"github.com/nlink-jp/slack-bot-mcp/internal/manifest"
	"github.com/nlink-jp/slack-bot-mcp/internal/slackapi"
	"github.com/nlink-jp/slack-bot-mcp/internal/socketmode"
	"github.com/nlink-jp/slack-bot-mcp/internal/tools"
)

// runDoctor checks the setup and says what to do (design §1.5). It reports
// false when a check failed. No token value is ever printed.
func runDoctor(args []string, s streams, env config.Env) (bool, error) {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	var tf tokenFlags
	tf.add(fs, true)
	socket := fs.Bool("socket", false, "also open one Socket Mode connection with the connection token")
	rest, err := parseFlags(fs, args)
	if err != nil {
		return false, err
	}
	if len(rest) != 0 {
		return false, usagef("doctor takes no arguments")
	}
	req, err := tf.request(false)
	if err != nil {
		return false, err
	}
	var probe prober
	if *socket {
		probe = func(ctx context.Context, app string) (int, error) {
			return socketmode.Probe(ctx, socketmode.Options{App: slackapi.NewReader(app, slackapi.Options{})})
		}
	}
	return doctor(context.Background(), env, req, slackapi.Options{}, probe, s.out), nil
}

// prober opens one Socket Mode connection with the connection token and
// returns Slack's num_connections (socketmode.Probe).
type prober func(ctx context.Context, app string) (int, error)

// toolScopes says which permission shows which tool (design §3.2), for the
// line about what a missing permission hides.
var toolScopes = map[string][]string{
	"chat:write":         {"post_message", "update_message", "delete_message"},
	"reactions:write":    {"add_reaction"},
	"channels:history":   {"read_channel, read_thread and search_joined for public channels", "the watch's mentions in public channels"},
	"groups:history":     {"read_channel, read_thread and search_joined for private channels", "the watch's mentions in private channels"},
	"im:history":         {"read_channel, read_thread and search_joined for DMs", "the watch's DMs"},
	"channels:read":      {"list_channels for public channels", "search_joined's default search and the watch's read-back of mentions in public channels"},
	"groups:read":        {"list_channels for private channels", "search_joined's default search and the watch's read-back of mentions in private channels"},
	"im:read":            {"list_channels for DMs", "search_joined's default search and the watch's read-back of DMs"},
	"reactions:read":     {"the watch's reactions"},
	"app_mentions:read":  {"the watch's mention events (mentions in channels whose history the bot reads still arrive)"},
	"users:read":         {"get_user"},
	"files:write":        {"upload_file"},
	"search:read.public": {"search_slack"},
}

func doctor(ctx context.Context, env config.Env, req config.Request, opts slackapi.Options, probe prober, out io.Writer) bool {
	good := true
	say := func(ok bool, format string, args ...any) {
		mark := "ok  "
		if !ok {
			mark, good = "FAIL", false
		}
		fmt.Fprintf(out, "%s %s\n", mark, fmt.Sprintf(format, args...))
	}
	fmt.Fprintln(out, versionLine())

	// 1. The settings file and where each token comes from.
	if path, err := config.Find(env); err != nil {
		say(false, "settings file: %v", err)
	} else if path == "" {
		fmt.Fprintf(out, "     no settings file (looked in %s)\n", strings.Join(config.SearchPaths(env), ", "))
	} else if _, err := config.Read(path); err != nil {
		// Not the end: tokens named by environment variables do not
		// read the file, as mcp and watch would not (design §1.5).
		say(false, "settings file: %v", err)
	} else if fi, err := os.Stat(path); err == nil {
		say(true, "settings file %s (mode %o)", path, fi.Mode().Perm())
	}
	tok, err := config.Resolve(env, req)
	if err != nil {
		say(false, "tokens: %v", err)
		return false
	}
	say(true, "bot token from %s", tok.BotFrom)
	if tok.App != "" {
		say(true, "connection token from %s", tok.AppFrom)
	} else {
		fmt.Fprintln(out, "     no connection token: the watch cannot run with these flags; mcp does not need it")
	}

	// 2. auth.test.
	who, err := authTest(ctx, slackapi.NewReader(tok.Bot, opts))
	if err != nil {
		say(false, "Slack refused or did not answer the bot token: %v", err)
		var se *slackapi.Error
		if errors.As(err, &se) && se.Kind == slackapi.KindAuth {
			fmt.Fprintln(out, "     the token may be revoked or the app removed; copy the Bot User OAuth Token again from the app's OAuth & Permissions page")
		}
		return false
	}
	say(true, "Slack accepts the bot token: workspace %s, bot user %s (%s), bot %s", who.Team, who.User, who.UserID, who.BotID)

	// 3. Permissions against the bundled manifest.
	if who.Scopes == nil {
		say(false, "Slack did not say the token's permissions (no X-Oauth-Scopes header); the tools cannot be chosen")
		return false
	}
	var missing []string
	for _, s := range manifest.BotScopes() {
		if !slices.Contains(who.Scopes, s) {
			missing = append(missing, s)
		}
	}
	if len(missing) == 0 {
		say(true, "the token has every permission of the bundled manifest")
	} else {
		fmt.Fprintf(out, "     permissions of the bundled manifest the token lacks (removed on purpose, or the app needs reinstalling):\n")
		for _, s := range missing {
			hides := toolScopes[s]
			if len(hides) == 0 {
				fmt.Fprintf(out, "       %s\n", s)
			} else {
				fmt.Fprintf(out, "       %s — without it: %s\n", s, strings.Join(hides, ", "))
			}
		}
	}

	// 4. The tools that would be shown.
	fmt.Fprintf(out, "     tools shown: %s\n", strings.Join(tools.Names(who.Scopes), ", "))

	// 5. One Socket Mode connection, only with --socket: while it is open,
	// the app's events may be split with it.
	if probe != nil && tok.App == "" {
		say(false, "--socket needs the connection token (app_token in the profile, or --app-token-env)")
	} else if probe != nil {
		switch n, err := probe(ctx, tok.App); {
		case err != nil:
			say(false, "cannot open a Socket Mode connection with the connection token: %v", err)
			var se *slackapi.Error
			if errors.As(err, &se) && se.Kind == slackapi.KindAuth {
				fmt.Fprintln(out, "     copy the App-Level Token (connections:write) again from the app's Basic Information page")
			}
		case n >= 2:
			say(true, "Socket Mode connects; Slack counts %d connections for the app", n)
			fmt.Fprintln(out, "     other connections are counted: a running watch, or a connection closed moments ago. With a watch running, events are split between connections")
		case n < 0:
			say(true, "Socket Mode connects; Slack did not say how many connections it counts")
		default:
			say(true, "Socket Mode connects; Slack counts 1 connection for the app (this one)")
		}
	}

	// 6. The limit of reading again (architecture §5.4).
	fmt.Fprintln(out, "     note: after a long gap, the watch cannot recover mentions inside threads that began before the gap")
	return good
}
