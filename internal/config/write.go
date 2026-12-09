package config

import (
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"github.com/nbharathik/slurm-dashboard/internal/atomicfile"
)

//go:embed default.toml
var defaultFile []byte

// ErrExists means the config file already exists and force was not set.
var ErrExists = errors.New("config file already exists")

// WriteDefault atomically writes the default config (0600). An existing file is
// replaced only with force, and kept as path+".bak" (returned).
func WriteDefault(path string, force bool) (backup string, err error) {
	if _, err := os.Lstat(path); err == nil {
		if !force {
			return "", fmt.Errorf("%s: %w (use --force to replace it; the old file is kept as .bak)", path, ErrExists)
		}
		backup = path + ".bak"
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if st, err := os.Lstat(path); err == nil && st.Mode()&os.ModeSymlink != 0 {
		if target, err := filepath.EvalSymlinks(path); err == nil {
			path = target // keep a symlinked dotfile a symlink, as Save does
			backup = path + ".bak"
		}
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if err := writeAtomic(path, defaultFile); err != nil {
		return "", err
	}
	return backup, nil
}

// writeAtomic replaces path with data (0600), keeping any existing file as
// path+".bak". The copy comes first, so the config is never missing: one
// rename puts the new file in place.
func writeAtomic(path string, data []byte) error {
	if _, err := os.Lstat(path); err == nil {
		old, err := os.ReadFile(path) //nolint:gosec // the user's own config file
		if err != nil {
			return err
		}
		if err := atomicfile.Write(path+".bak", old, 0o600, true); err != nil {
			return err
		}
	}
	return atomicfile.Write(path, data, 0o600, true)
}

// ErrNotSettable means a key is not one sdash writes itself.
var ErrNotSettable = errors.New("not a setting sdash can change")

// newFileHeader starts a config file that Save creates.
const newFileHeader = "# sdash settings. Changed with the Settings screen (,) or by hand;\n# every key is described in 'sdash config' and docs/config.md.\n"

// Save writes one setting from c into the file at path, keeping everything else.
// Only settings the Settings screen may change are written; commands never are.
func Save(path string, c Config, key string) error {
	s, ok := Lookup(key)
	if !ok || !s.Screen {
		return fmt.Errorf("%s: %w", key, ErrNotSettable)
	}
	val, err := s.tomlValue(&c)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(path); err == nil {
		// Check the original path before resolving links or changing permissions.
		if issues := TrustIssues(path); len(issues) > 0 {
			return fmt.Errorf("refusing to save untrusted config %s: %s", path, issues[0].Msg)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target // keep a symlinked dotfile a symlink
	}
	data, err := os.ReadFile(path) //nolint:gosec // the user's own config file
	switch {
	case errors.Is(err, fs.ErrNotExist):
		data = []byte(newFileHeader)
	case err != nil:
		return err
	}
	out := setLine(string(data), key, val)
	var check map[string]any
	if err := toml.Unmarshal([]byte(out), &check); err != nil {
		return fmt.Errorf("%s: could not set %s without breaking the file (%v); edit it with 'sdash config edit'", path, key, err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return writeAtomic(path, []byte(out))
}

var headerLine = regexp.MustCompile(`^\s*\[`)

// setLine sets key = val in the top-level part of a TOML file (above the
// first table).
func setLine(data, key, val string) string {
	if data != "" && !strings.HasSuffix(data, "\n") {
		data += "\n"
	}
	lines := strings.SplitAfter(data, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	end := len(lines)
	inStr := make([]bool, len(lines))
	open := false
	for i, l := range lines {
		inStr[i] = open
		if !open && headerLine.MatchString(l) {
			end = i
			break
		}
		if (strings.Count(l, `"""`)+strings.Count(l, `'''`))%2 == 1 {
			open = !open
		}
	}
	active := regexp.MustCompile(`^(\s*)` + regexp.QuoteMeta(key) + `\s*=\s*`)
	commented := regexp.MustCompile(`^\s*#\s*(` + regexp.QuoteMeta(key) + `\s*=\s*)`)
	replace := func(i int, prefix, rest string, commentCol int) string {
		last := valueEnd(lines, i, rest)
		code, comment := splitComment(strings.TrimRight(rest, "\n"))
		if last > i {
			comment = "" // a multi-line value becomes one line
		}
		line := prefix + val
		if comment != "" && code != "" {
			line += strings.Repeat(" ", max(commentCol-len(line), 1)) + comment
		}
		return strings.Join(append(append(slices.Clone(lines[:i]), line+"\n"), lines[last+1:]...), "")
	}
	for i := range end {
		if m := active.FindStringIndex(lines[i]); m != nil && !inStr[i] {
			rest := lines[i][m[1]:]
			code, _ := splitComment(strings.TrimRight(rest, "\n"))
			return replace(i, lines[i][:m[1]], rest, m[1]+len(code))
		}
	}
	for i := range end {
		if m := commented.FindStringSubmatchIndex(lines[i]); m != nil && !inStr[i] {
			rest := lines[i][m[1]:]
			code, _ := splitComment(strings.TrimRight(rest, "\n"))
			return replace(i, lines[i][m[2]:m[3]], rest, m[1]-m[2]+len(code))
		}
	}
	add := []string{key + " = " + val + "\n"}
	if end < len(lines) {
		add = append(add, "\n")
	}
	return strings.Join(append(append(slices.Clone(lines[:end]), add...), lines[end:]...), "")
}

// splitComment splits a TOML line into code and trailing "# ..." comment, ignoring '#' in strings.
func splitComment(s string) (code, comment string) {
	var quote byte
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case quote == '"' && c == '\\':
			i++
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote = c
		case quote == 0 && c == '#':
			return s[:i], s[i:]
		}
	}
	return s, ""
}

// valueEnd returns the last line of a value that starts on line i with
// rest: an array can continue over several lines.
func valueEnd(lines []string, i int, rest string) int {
	depth := 0
	for j, text := i, rest; j < len(lines); j++ {
		if j > i {
			text = lines[j]
		}
		code, _ := splitComment(text)
		var quote byte
		for k := 0; k < len(code); k++ {
			switch c := code[k]; {
			case quote == '"' && c == '\\':
				k++
			case quote != 0 && c == quote:
				quote = 0
			case quote == 0 && (c == '"' || c == '\''):
				quote = c
			case quote == 0 && c == '[':
				depth++
			case quote == 0 && c == ']':
				depth--
			}
		}
		if depth <= 0 {
			return j
		}
	}
	return i
}
