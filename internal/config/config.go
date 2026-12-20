// Package config finds and reads the settings file and decides the tokens
// (design §1.2, §1.3). Token values never appear in an error: a message says
// where a token was read, never what it holds.
package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/nlink-jp/toml"
)

// MaxFileSize is the largest settings file read (design §1.2).
const MaxFileSize = 1 << 20

// Env is what the package reads from the process, so that a test can give its
// own (design for testability).
type Env struct {
	Getenv func(string) string
	Home   string // the home directory; "" when unknown
}

// OSEnv is the process's own environment.
func OSEnv() Env {
	home, _ := os.UserHomeDir()
	return Env{Getenv: os.Getenv, Home: home}
}

// Profile is one named pair of tokens. AppToken is "" when the profile has
// none (it is needed only by watch).
type Profile struct {
	BotToken string
	AppToken string
}

// File is a settings file as read.
type File struct {
	Path           string
	DefaultProfile string
	Profiles       map[string]Profile
}

// Names returns the profile names in order.
func (f *File) Names() []string {
	names := make([]string, 0, len(f.Profiles))
	for n := range f.Profiles {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

var profileName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ValidName reports whether s can name a profile.
func ValidName(s string) bool { return profileName.MatchString(s) }

const appName = "slack-bot-mcp"

// SearchPaths is the order in which settings files are looked for. Only the
// first that exists is read (design §1.2).
func SearchPaths(env Env) []string {
	var out []string
	if x := env.Getenv("XDG_CONFIG_HOME"); x != "" && filepath.IsAbs(x) {
		out = append(out, filepath.Join(x, appName, "config.toml"))
	}
	if env.Home != "" {
		out = append(out,
			filepath.Join(env.Home, ".config", appName, "config.toml"),
			filepath.Join(env.Home, "Library", "Application Support", appName, "config.toml"))
	}
	return out
}

// StateRoot is where the jsonl form's watch keeps its state by default, a
// directory per profile (design §4.1): ~/Library/Application Support/
// slack-bot-mcp/state. "" when the home directory is unknown.
func StateRoot(env Env) string {
	if env.Home == "" {
		return ""
	}
	return filepath.Join(env.Home, "Library", "Application Support", appName, "state")
}

// Protected are the directories upload_file may never send a file from
// (design §3.4): the three a settings file is looked for in, and the jsonl
// form's state. Only absolute paths are listed.
func Protected(env Env) []string {
	var out []string
	for _, p := range SearchPaths(env) {
		out = append(out, filepath.Dir(p))
	}
	if r := StateRoot(env); r != "" {
		out = append(out, r)
	}
	return out
}

// WritePath is where profile writes: ~/.config/slack-bot-mcp/config.toml
// (design §1.4).
func WritePath(env Env) (string, error) {
	if env.Home == "" {
		return "", errors.New("the home directory is unknown")
	}
	return filepath.Join(env.Home, ".config", appName, "config.toml"), nil
}

// Find returns the first settings file in SearchPaths that exists, or "" when
// none does. Something that exists but is not a regular file is still found:
// Read refuses it, rather than reading the next one in its place.
func Find(env Env) (string, error) {
	for _, p := range SearchPaths(env) {
		if _, err := os.Lstat(p); err == nil {
			return p, nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("cannot look at %s: %v", p, pathErr(err))
		}
	}
	return "", nil
}

type fileTOML struct {
	DefaultProfile *string                `toml:"default_profile"`
	Profiles       map[string]profileTOML `toml:"profiles"`
}

type profileTOML struct {
	BotToken *string `toml:"bot_token"`
	AppToken *string `toml:"app_token"`
}

// Read reads one settings file (design §1.2).
func Read(path string) (*File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read the settings file %s: %v", path, pathErr(err))
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("the settings file %s is not a regular file (a link or a directory is refused)", path)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("the settings file %s can be read by others (mode %04o); it holds tokens: run chmod 600 %s", path, info.Mode().Perm(), path)
	}
	if info.Size() > MaxFileSize {
		return nil, fmt.Errorf("the settings file %s is larger than %d bytes", path, MaxFileSize)
	}
	fh, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read the settings file %s: %v", path, pathErr(err))
	}
	defer fh.Close()
	// The file may have grown since Lstat: read no more than the bound.
	data, err := io.ReadAll(io.LimitReader(fh, MaxFileSize+1))
	if err != nil {
		return nil, fmt.Errorf("cannot read the settings file %s: %v", path, pathErr(err))
	}
	if len(data) > MaxFileSize {
		return nil, fmt.Errorf("the settings file %s is larger than %d bytes", path, MaxFileSize)
	}
	var raw fileTOML
	if _, err := toml.Decode(string(data), &raw); err != nil {
		return nil, fmt.Errorf("the settings file %s: %s", path, tomlError(err))
	}
	f := &File{Path: path, Profiles: map[string]Profile{}}
	if raw.DefaultProfile != nil {
		f.DefaultProfile = *raw.DefaultProfile
		if !ValidName(f.DefaultProfile) {
			return nil, fmt.Errorf("the settings file %s: default_profile is not a profile name (letters, digits, _ and -, at most 64)", path)
		}
	}
	for name, p := range raw.Profiles {
		if !ValidName(name) {
			return nil, fmt.Errorf("the settings file %s: a profile name has characters other than letters, digits, _ and -, or is longer than 64", path)
		}
		where := fmt.Sprintf("profiles.%s in %s", name, path)
		if p.BotToken == nil {
			return nil, fmt.Errorf("%s has no bot_token", where)
		}
		if err := CheckToken(Bot, *p.BotToken); err != nil {
			return nil, fmt.Errorf("bot_token of %s: %v", where, err)
		}
		prof := Profile{BotToken: *p.BotToken}
		if p.AppToken != nil {
			if err := CheckToken(App, *p.AppToken); err != nil {
				return nil, fmt.Errorf("app_token of %s: %v", where, err)
			}
			prof.AppToken = *p.AppToken
		}
		f.Profiles[name] = prof
	}
	if f.DefaultProfile != "" {
		if _, ok := f.Profiles[f.DefaultProfile]; !ok {
			return nil, fmt.Errorf("the settings file %s: default_profile %s names no profile", path, f.DefaultProfile)
		}
	}
	return f, nil
}

// tomlError says what is wrong with the file by its place and its key names
// only. A message of the decoder can quote what the file holds, and the file
// holds tokens.
func tomlError(err error) string {
	var pe *toml.ParseError
	var de *toml.DecodeError
	var uk *toml.UnknownKeysError
	switch {
	case errors.As(err, &uk):
		names := make([]string, 0, len(uk.Keys))
		for _, k := range uk.Keys {
			names = append(names, keyName(k))
		}
		return "unknown keys: " + strings.Join(names, ", ")
	case errors.As(err, &de):
		if len(de.Key) == 0 {
			return fmt.Sprintf("line %d does not have the shape of a settings file", de.Line)
		}
		return fmt.Sprintf("line %d: key %s has the wrong type", de.Line, keyName(de.Key))
	case errors.As(err, &pe):
		return fmt.Sprintf("line %d, column %d is not valid TOML", pe.Line, pe.Column)
	}
	return "not valid TOML"
}

// keyName writes a key for a message, hiding a part that looks like a token
// (one pasted where a name belongs).
func keyName(k toml.Key) string {
	parts := make([]string, len(k))
	for i, p := range k {
		if looksLikeToken(p) || len(p) > 64 {
			p = "(hidden)"
		}
		parts[i] = p
	}
	return strings.Join(parts, ".")
}

func looksLikeToken(s string) bool {
	return strings.HasPrefix(s, "xox") || strings.HasPrefix(s, "xapp")
}

// pathErr drops the operation and path an *fs.PathError repeats.
func pathErr(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// Kind is which of the two tokens.
type Kind int

const (
	Bot Kind = iota // xoxb, for the Web API
	App             // xapp, for Socket Mode only
)

func (k Kind) prefix() string {
	if k == Bot {
		return "xoxb-"
	}
	return "xapp-"
}

func (k Kind) String() string {
	if k == Bot {
		return "bot token"
	}
	return "connection token"
}

// CheckToken checks a token's shape (design §1.3): its prefix, printable ASCII
// without spaces, 8 to 512 characters. The message never holds the value.
func CheckToken(k Kind, s string) error {
	if len(s) < 8 || len(s) > 512 {
		return fmt.Errorf("a %s is 8 to 512 characters; this one is %d", k, len(s))
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return fmt.Errorf("a %s has only printable ASCII and no spaces; this one has another character at position %d", k, i+1)
		}
	}
	if !strings.HasPrefix(s, k.prefix()) {
		if strings.HasPrefix(s, Kind(1-k).prefix()) {
			return fmt.Errorf("this is a %s, not a %s (it starts with %s)", Kind(1-k), k, Kind(1-k).prefix())
		}
		return fmt.Errorf("a %s starts with %s", k, k.prefix())
	}
	return nil
}

// Request says which tokens a command needs and where it was told to read
// them (design §1.3).
type Request struct {
	Profile string // --profile; "" when not given
	BotEnv  string // --bot-token-env; "" when not given
	AppEnv  string // --app-token-env; "" when not given
	NeedApp bool   // the connection token is required
}

// Tokens are the decided tokens and where each came from.
type Tokens struct {
	Bot, App         string
	BotFrom, AppFrom string // for messages: "the environment variable X" or "profile p in <path>"
	ProfileName      string // the profile used, "" when every token came from the environment
	ConfigPath       string // the settings file read, "" when none was
}

// ErrNoToken means no token was named and no settings file exists.
var ErrNoToken = errors.New("no token: add a profile with `slack-bot-mcp profile add <name>`, or name environment variables with --bot-token-env and --app-token-env")

// Resolve decides the tokens (design §1.3). The environment is read only for
// the variables named; a fixed name such as SLACK_BOT_TOKEN is never read.
func Resolve(env Env, req Request) (Tokens, error) {
	var t Tokens
	var file *File
	var prof *Profile
	loadProfile := func() error {
		if prof != nil {
			return nil
		}
		path, err := Find(env)
		if err != nil {
			return err
		}
		if path == "" {
			if req.Profile != "" {
				return fmt.Errorf("profile %s: there is no settings file (looked in %s)", req.Profile, strings.Join(SearchPaths(env), ", "))
			}
			return ErrNoToken
		}
		if file, err = Read(path); err != nil {
			return err
		}
		name := req.Profile
		if name == "" {
			name = file.DefaultProfile
		}
		if name == "" {
			return fmt.Errorf("the settings file %s has no default_profile; name a profile with --profile", path)
		}
		p, ok := file.Profiles[name]
		if !ok {
			return fmt.Errorf("the settings file %s has no profile %s", path, name)
		}
		prof = &p
		t.ProfileName = name
		t.ConfigPath = path
		return nil
	}
	fromEnv := func(k Kind, name string) (string, string, error) {
		from := "the environment variable " + name
		v := env.Getenv(name)
		if v == "" {
			return "", "", fmt.Errorf("%s is not set or is empty", from)
		}
		if err := CheckToken(k, v); err != nil {
			return "", "", fmt.Errorf("the %s in %s: %v", k, from, err)
		}
		return v, from, nil
	}

	var err error
	if req.BotEnv != "" {
		if t.Bot, t.BotFrom, err = fromEnv(Bot, req.BotEnv); err != nil {
			return Tokens{}, err
		}
	} else {
		if err := loadProfile(); err != nil {
			return Tokens{}, err
		}
		t.Bot, t.BotFrom = prof.BotToken, fmt.Sprintf("profile %s in %s", t.ProfileName, t.ConfigPath)
	}

	if req.AppEnv != "" {
		if t.App, t.AppFrom, err = fromEnv(App, req.AppEnv); err != nil {
			return Tokens{}, err
		}
	} else if req.NeedApp || req.BotEnv == "" {
		// The connection token comes from the profile. A command that does
		// not need it reads it only when the profile is open anyway.
		if err := loadProfile(); err != nil {
			return Tokens{}, err
		}
		if prof.AppToken != "" {
			t.App, t.AppFrom = prof.AppToken, fmt.Sprintf("profile %s in %s", t.ProfileName, t.ConfigPath)
		} else if req.NeedApp {
			return Tokens{}, fmt.Errorf("profile %s in %s has no app_token (the connection token watch needs)", t.ProfileName, t.ConfigPath)
		}
	}
	return t, nil
}
