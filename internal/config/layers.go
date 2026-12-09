package config

import (
	"errors"
	"io/fs"
	"os"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// SiteFile is the site-wide config an administrator can install. The
// user's own file is read on top of it.
const SiteFile = "/etc/sdash/config.toml"

const crossKeyMsg = "must be below storage_crit"

// readLayer decodes one config file with its invalid and untrusted parts
// removed. ok is false when the file is missing or not valid TOML.
func readLayer(path string, getenv func(string) string) (m map[string]any, issues []Issue, ok bool, err error) {
	trust := TrustIssues(path) // before the read, so the checked file is the one read
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
		return nil, nil, false, err
	}
	_, fileIssues := Parse(data, getenv)
	for _, is := range fileIssues {
		// The pair is checked on the merged config, not against the defaults.
		if is.Key == "storage_warn" && strings.Contains(is.Msg, crossKeyMsg) {
			continue
		}
		is.File = path
		issues = append(issues, is)
	}
	if toml.Unmarshal(data, &m) != nil {
		return nil, issues, false, nil // a syntax error: the file is ignored (reported above)
	}
	for _, is := range issues {
		// A bad hide_partitions entry is dropped alone when the merged list is read.
		if is.Level == Error && is.Key != "" && !keyIs(is.Key, "hide_partitions") {
			deleteKey(m, strings.Split(is.Key, ".")) // an invalid value keeps the lower layer's
		}
	}
	if len(trust) > 0 {
		issues = append(issues, trust...)
		dropCommands(m)
	}
	return m, issues, true, nil
}

// LoadLayers merges config files, lowest first. Tables merge by key, values and
// arrays are replaced; untrusted files lose their commands (see TrustIssues).
func LoadLayers(paths []string, getenv func(string) string) (Config, []Issue, error) {
	merged := map[string]any{}
	var issues []Issue
	var firstErr error
	for _, path := range paths {
		m, fileIssues, ok, err := readLayer(path, getenv)
		if err != nil && firstErr == nil {
			firstErr = err
		}
		issues = append(issues, fileIssues...)
		if !ok {
			continue
		}
		if setsURL(m) {
			dropTLS(merged) // the lower layers' TLS settings were for their own server
		}
		mergeTables(merged, m)
	}
	if len(merged) == 0 {
		return Default(), issues, firstErr
	}
	data, err := toml.Marshal(merged)
	if err != nil {
		return Default(), issues, err
	}
	cfg, merr := Parse(data, getenv)
	for _, is := range merr {
		if is.Key == "storage_warn" && strings.Contains(is.Msg, crossKeyMsg) {
			issues = append(issues, is)
		}
	}
	return cfg, issues, firstErr
}

// utilTable finds the [utilisation] table in any case.
func utilTable(m map[string]any) map[string]any {
	for k, v := range m {
		if keyIs(k, "utilisation") {
			if u, ok := v.(map[string]any); ok {
				return u
			}
		}
	}
	return nil
}

func setsURL(m map[string]any) bool {
	for k := range utilTable(m) {
		if keyIs(k, "prometheus_url") {
			return true
		}
	}
	return false
}

func dropTLS(m map[string]any) {
	u := utilTable(m)
	for k := range u {
		if keyIs(k, "insecure_tls") || keyIs(k, "ca_file") {
			delete(u, k)
		}
	}
}

// deleteKey removes a dotted key path from nested tables.
func deleteKey(m map[string]any, path []string) {
	for len(path) > 1 {
		k, ok := findKey(m, path[0])
		if !ok {
			return
		}
		next, ok := m[k].(map[string]any)
		if !ok {
			return
		}
		m, path = next, path[1:]
	}
	if k, ok := findKey(m, path[0]); ok {
		delete(m, k)
	}
}

// findKey returns the key of m that decoding would treat as name.
func findKey(m map[string]any, name string) (string, bool) {
	if _, ok := m[name]; ok {
		return name, true
	}
	low := strings.ToLower(name) // not EqualFold: decoding folds with ToLower
	for k := range m {
		if strings.ToLower(k) == low {
			return k, true
		}
	}
	return "", false
}

// mergeTables copies src into dst: tables merge recursively, anything else
// replaces. Keys that differ only in case are one key, as decoding sees them.
func mergeTables(dst, src map[string]any) {
	for k, v := range src {
		have, found := findKey(dst, k)
		if !found {
			dst[k] = v
			continue
		}
		sub, isTable := v.(map[string]any)
		old, hasTable := dst[have].(map[string]any)
		if isTable && hasTable {
			mergeTables(old, sub)
			continue
		}
		delete(dst, have)
		dst[k] = v
	}
}

// SetIn reports, for each top-level key, the last of paths that sets it
// with a value that is kept. Files that are missing or not valid TOML are
// skipped.
func SetIn(paths []string) map[string]string {
	out := map[string]string{}
	for _, p := range paths {
		m, _, ok, _ := readLayer(p, os.Getenv)
		if !ok {
			continue
		}
		for k := range m {
			out[strings.ToLower(k)] = p
		}
	}
	return out
}
