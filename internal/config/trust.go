package config

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// getuid is the user whose files are trusted; tests replace it.
var getuid = os.Getuid

// TrustIssues reports why a config file (or its directories) is writable by others.
// LoadLayers then drops its commands, since editors could run programs as this user.
func TrustIssues(path string) []Issue {
	issue := func(why string) []Issue {
		return []Issue{{File: path, Level: Error, Msg: why + "; its storage commands, notify_command, profiles and monitoring address are ignored (check ownership and write permissions on the file and its parent directories)"}}
	}
	fi, err := os.Stat(path)
	if err != nil {
		return issue("cannot check config permissions: " + err.Error())
	}
	if !fi.Mode().IsRegular() {
		return issue("the config is not a regular file")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return issue("cannot resolve config path: " + err.Error())
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return issue("cannot resolve config links: " + err.Error())
	}
	// Check the link location, every hop of its chain and the target,
	// including their ancestors.
	paths := []string{abs, resolved}
	for p, n := abs, 0; n < 40; n++ {
		if l, err := os.Lstat(p); err != nil || l.Mode()&fs.ModeSymlink == 0 {
			break
		}
		dest, err := os.Readlink(p)
		if err != nil {
			break
		}
		if !filepath.IsAbs(dest) {
			dest = filepath.Join(filepath.Dir(p), dest)
		}
		paths = append(paths, dest)
		p = dest
	}
	for _, p := range paths {
		for parent := filepath.Dir(p); ; parent = filepath.Dir(parent) {
			dir, err := os.Stat(parent)
			if err != nil {
				return issue("cannot check config directory: " + err.Error())
			}
			if why := untrusted(fi, dir, getuid()); why != "" {
				return issue(why)
			}
			if parent == filepath.Dir(parent) {
				break
			}
		}
	}
	return nil
}

// untrusted explains why a file with these modes and owners is not safe to
// take commands from, or returns "".
func untrusted(file, dir fs.FileInfo, uid int) string {
	owner := func(fi fs.FileInfo) int {
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			return int(st.Uid)
		}
		return uid
	}
	switch m := file.Mode().Perm(); {
	case m&0o002 != 0:
		return fmt.Sprintf("the file is writable by everyone (mode %04o)", m)
	case m&0o020 != 0:
		return fmt.Sprintf("the file is writable by its group (mode %04o)", m)
	case owner(file) != uid && owner(file) != 0:
		return fmt.Sprintf("the file belongs to another user (uid %d)", owner(file))
	case owner(dir) != uid && owner(dir) != 0:
		return fmt.Sprintf("a parent directory belongs to another user (uid %d)", owner(dir))
	case dir.Mode().Perm()&0o002 != 0 && dir.Mode()&fs.ModeSticky == 0:
		return "a parent directory is writable by everyone"
	case dir.Mode().Perm()&0o020 != 0 && dir.Mode()&fs.ModeSticky == 0:
		return "a parent directory is writable by its group"
	}
	return ""
}

// dropCommands removes what runs programs, or points Slurm at another
// slurm.conf, from one decoded layer. Keys match in any case, as decoding does.
func dropCommands(m map[string]any) {
	for k, v := range m {
		switch {
		case keyIs(k, "notify_command"), keyIs(k, "profiles"):
			delete(m, k)
		case keyIs(k, "utilisation"):
			// Where your job IDs are sent, and how that connection is checked.
			if u, ok := v.(map[string]any); ok {
				for uk := range u {
					if keyIs(uk, "prometheus_url") || keyIs(uk, "ca_file") || keyIs(uk, "insecure_tls") {
						delete(u, uk)
					}
				}
			}
		case keyIs(k, "storage"):
			if entries, ok := v.([]any); ok {
				m[k] = safeStorage(entries)
			}
		}
	}
}

func safeStorage(entries []any) []any {
	kept := []any{}
	for _, e := range entries {
		if t, ok := e.(map[string]any); ok && runsCommand(t) {
			continue
		}
		kept = append(kept, e)
	}
	return kept
}

// keyIs matches the way go-toml maps keys to fields: lower-cased.
func keyIs(k, name string) bool { return strings.ToLower(k) == name }

func runsCommand(t map[string]any) bool {
	for k, v := range t {
		if keyIs(k, "command") && v != nil {
			return true
		}
		if s, ok := v.(string); ok && keyIs(k, "backend") && strings.ToLower(s) == "command" {
			return true
		}
	}
	return false
}
