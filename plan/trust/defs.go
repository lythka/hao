package trust

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const (
	DefsSuffix    = ".haodefs"
	DefsFileLimit = 64 << 20
)

var (
	reDefsHeader = regexp.MustCompile(`^hao-defs ([0-9]{1,4}) build=([0-9A-Za-z]{4,16}) version=([0-9]{1,9})$`)
	reDefsDigest = regexp.MustCompile(`^sha256 ([0-9a-f]{64})$`)
)

// DefsHeader is the parsed, body-verified metadata of one `<build>-<version>.haodefs` file.
type DefsHeader struct {
	Format  int    `json:"format"`
	Build   string `json:"build"`
	Version int    `json:"version"`
	SHA256  string `json:"sha256"`
	Path    string `json:"path,omitempty"`
}

// CanonicalName returns the strict installed filename `<build>-<version>.haodefs`.
func (d DefsHeader) CanonicalName() string {
	return fmt.Sprintf("%s-%d%s", d.Build, d.Version, DefsSuffix)
}

// ParseDefs parses and verifies a .haodefs file's header lines and internal body SHA-256.
// Line 1: `hao-defs <format> build=<build> version=<N>`
// Line 2: `sha256 <hex of everything after line 2's newline>`
func ParseDefs(raw []byte) (*DefsHeader, error) {
	if len(raw) == 0 || len(raw) > DefsFileLimit {
		return nil, fmt.Errorf("definitions file size %d out of range", len(raw))
	}
	nl1 := bytes.IndexByte(raw, '\n')
	if nl1 < 0 {
		return nil, errors.New("definitions file missing header line")
	}
	line1 := strings.TrimSuffix(string(raw[:nl1]), "\r")
	m1 := reDefsHeader.FindStringSubmatch(line1)
	if m1 == nil {
		return nil, fmt.Errorf("invalid hao-defs header: %.60q", line1)
	}
	rest1 := raw[nl1+1:]
	nl2 := bytes.IndexByte(rest1, '\n')
	if nl2 < 0 {
		return nil, errors.New("definitions file missing sha256 line")
	}
	line2 := strings.TrimSuffix(string(rest1[:nl2]), "\r")
	m2 := reDefsDigest.FindStringSubmatch(line2)
	if m2 == nil {
		return nil, fmt.Errorf("invalid hao-defs sha256 line: %.60q", line2)
	}
	body := rest1[nl2+1:]
	bodySum := sha256.Sum256(body)
	if hex.EncodeToString(bodySum[:]) != m2[1] {
		return nil, fmt.Errorf("definitions body sha256 mismatch: header has %s, body has %s", m2[1], hex.EncodeToString(bodySum[:]))
	}
	formatNum, _ := strconv.Atoi(m1[1])
	if formatNum == 0 {
		return nil, errors.New("definitions format must be positive")
	}
	verNum, _ := strconv.Atoi(m1[3])
	fullSum := sha256.Sum256(raw)
	return &DefsHeader{
		Format:  formatNum,
		Build:   m1[2],
		Version: verNum,
		SHA256:  hex.EncodeToString(fullSum[:]),
	}, nil
}
