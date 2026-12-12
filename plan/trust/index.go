package trust

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type definitionEntry struct {
	DefsHeader
	Size int    `json:"size"`
	URL  string `json:"url"`
}

// Version zero is valid. An absent or null version must not silently become zero.
func (e *definitionEntry) UnmarshalJSON(data []byte) error {
	type entry definitionEntry
	e.Version = -1
	return json.Unmarshal(data, (*entry)(e))
}

type definitionsIndex struct {
	Kind    string            `json:"kind"`
	Format  int               `json:"format"`
	Entries []definitionEntry `json:"definitions"`
}

func isHTTPS(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil
}

func readIndex(top, path string) ([]definitionEntry, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	sig, err := os.ReadFile(path + ".sig")
	if err == nil {
		keys, err := Load(top)
		if err != nil {
			return nil, err
		}
		if _, err := VerifyNamespace(raw, sig, keys.Keys, NamespaceDefinitions); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var idx definitionsIndex
	if err := json.Unmarshal(raw, &idx); err != nil {
		return nil, err
	}
	if idx.Kind != "hao-definitions-index" || idx.Format != 1 || idx.Entries == nil {
		return nil, errors.New("invalid definitions index")
	}
	validBuild := regexp.MustCompile(`^[0-9A-Za-z]{4,16}$`)
	seen := map[string]bool{}
	for _, e := range idx.Entries {
		if seen[e.CanonicalName()] || !validBuild.MatchString(e.Build) || e.Version < 0 || e.Version > 999999999 || e.Format < 1 || e.Format > 9999 || e.Size < 1 || e.Size > DefsFileLimit || !reDefsDigest.MatchString("sha256 "+e.SHA256) || !isHTTPS(e.URL) || e.Path != "" {
			return nil, fmt.Errorf("invalid or duplicate definitions entry %q", e.CanonicalName())
		}
		seen[e.CanonicalName()] = true
	}
	return idx.Entries, nil
}

// WriteDefinitionsIndex verifies every file before creating an unsigned publication directory.
func WriteDefinitionsIndex(top, out string, files []string, current, base string) ([]string, error) {
	if !isHTTPS(base) {
		return nil, errors.New("definitions require an HTTPS base URL")
	}
	idx := definitionsIndex{Kind: "hao-definitions-index", Format: 1}
	if current != "" {
		entries, err := readIndex(top, current)
		if err != nil {
			return nil, err
		}
		idx.Entries = entries
	}
	seen := map[string]string{}
	for _, e := range idx.Entries {
		seen[e.CanonicalName()] = e.SHA256
	}
	fresh := map[string][]byte{}
	for _, path := range files {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		h, err := ParseDefs(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		name := h.CanonicalName()
		if old, ok := seen[name]; ok {
			if old != h.SHA256 {
				return nil, fmt.Errorf("%s already published with different content, bump the version", name)
			}
			continue
		}
		seen[name] = h.SHA256
		fresh[name] = raw
		idx.Entries = append(idx.Entries, definitionEntry{*h, len(raw), base + "/" + name})
	}
	slices.SortFunc(idx.Entries, func(a, b definitionEntry) int {
		if n := strings.Compare(a.Build, b.Build); n != 0 {
			return n
		}
		return a.Version - b.Version
	})
	raw, err := json.MarshalIndent(idx, "", " ")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(out), 0755); err != nil {
		return nil, err
	}
	if err := os.Mkdir(out, 0755); err != nil {
		return nil, err
	}
	var names []string
	for _, e := range idx.Entries {
		name := e.CanonicalName()
		if data, ok := fresh[name]; ok {
			if err := os.WriteFile(filepath.Join(out, name), data, 0644); err != nil {
				return nil, err
			}
			names = append(names, name)
		}
	}
	return names, os.WriteFile(filepath.Join(out, "definitions.json"), append(raw, '\n'), 0644)
}
