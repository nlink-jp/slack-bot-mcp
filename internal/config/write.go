package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Encode writes f as TOML: default_profile, then each profile in name order.
// Comments of the file read are not kept.
func Encode(f *File) string {
	var b strings.Builder
	b.WriteString("# slack-bot-mcp settings. Written by `slack-bot-mcp profile`; keep it mode 600.\n")
	if f.DefaultProfile != "" {
		fmt.Fprintf(&b, "default_profile = %s\n", quote(f.DefaultProfile))
	}
	for _, name := range f.Names() {
		p := f.Profiles[name]
		fmt.Fprintf(&b, "\n[profiles.%s]\nbot_token = %s\n", name, quote(p.BotToken))
		if p.AppToken != "" {
			fmt.Fprintf(&b, "app_token = %s\n", quote(p.AppToken))
		}
	}
	return b.String()
}

// quote writes a TOML basic string. Names and tokens are printable ASCII
// (checked before they get here), so only " and \ need escaping.
func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// Write replaces the settings file at path with f (design §1.4): the
// directory is made 0700 if missing, a temporary file beside it is written
// 0600 and synced, then renamed over path. The mode is set explicitly, since
// a rename keeps the temporary file's mode, not the old file's.
func Write(path string, f *File) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("cannot make %s: %v", dir, pathErr(err))
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file; it is left as it is", path)
	}
	tmp, err := os.CreateTemp(dir, ".config.toml.*")
	if err != nil {
		return fmt.Errorf("cannot write in %s: %v", dir, pathErr(err))
	}
	name := tmp.Name()
	done := false
	defer func() {
		if !done {
			os.Remove(name)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("cannot set the mode of %s: %v", name, pathErr(err))
	}
	if _, err := tmp.WriteString(Encode(f)); err != nil {
		tmp.Close()
		return fmt.Errorf("cannot write %s: %v", name, pathErr(err))
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("cannot write %s: %v", name, pathErr(err))
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("cannot write %s: %v", name, pathErr(err))
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("cannot replace %s: %v", path, pathErr(err))
	}
	done = true
	return nil
}

// ForWriting returns the file profile changes: the one read now, or a new one
// at WritePath. It refuses when reading uses a file elsewhere, since writing
// to WritePath would then change which file is read (design §1.4).
func ForWriting(env Env) (*File, error) {
	want, err := WritePath(env)
	if err != nil {
		return nil, err
	}
	found, err := Find(env)
	if err != nil {
		return nil, err
	}
	if found == "" {
		return &File{Path: want, Profiles: map[string]Profile{}}, nil
	}
	if found != want {
		return nil, fmt.Errorf("the settings file in use is %s; profile writes only %s, which would then be read instead. Edit %s by hand, or move it to %s", found, want, found, want)
	}
	return Read(found)
}

// ErrExists means a profile of that name is there.
var ErrExists = errors.New("a profile of that name exists")
