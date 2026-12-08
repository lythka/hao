// Package trust checks a hao release before anything in it is used: release.json and SHA256SUMS carry SSH signatures
// (ssh-keygen -Y sign -n hao-release) by one of the Ed25519 keys hao has with it.
package trust

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/crypto/ssh"
)

// Keys are the signers hao accepts: each key in SSH wire form, and its fingerprint as ssh-keygen -l shows it.
type Keys map[string]Key

// Key is one accepted signer.
type Key struct {
	Fingerprint string
	Candidate   bool // a test build's key, never in a final release
}

// Trust is what a hao tree accepts: its keys, and the releases its owner lets through without a signature.
type Trust struct {
	Keys     Keys
	Unsigned map[string]string // version: the owner's words
}

// Load reads the trust of the hao tree at TOP.
func Load(top string) (*Trust, error) {
	data := filepath.Join(top, "tools", "hao", "data")
	t := &Trust{Keys: Keys{}}
	for _, f := range []struct {
		name      string
		candidate bool
	}{{"release-keys.pub", false}, {"candidate-keys.pub", true}} {
		b, err := os.ReadFile(filepath.Join(data, f.name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, refuse("hao's signing keys cannot be read", err)
		}
		keys, err := ParseKeys(b)
		if err != nil {
			return nil, refuse("hao's signing keys are damaged", err)
		}
		for wire, k := range keys {
			if _, known := t.Keys[wire]; !known {
				k.Candidate = f.candidate
				t.Keys[wire] = k
			}
		}
	}
	if len(t.Keys) == 0 {
		return nil, refuse("this hao carries no signing key", nil)
	}
	// A missing or damaged list lets nothing through.
	var list struct {
		Releases map[string]any `json:"releases"`
	}
	if b, err := os.ReadFile(filepath.Join(data, "unsigned-releases.json")); err == nil && json.Unmarshal(b, &list) == nil {
		t.Unsigned = map[string]string{}
		for version, why := range list.Releases {
			if s, ok := why.(string); ok && s != "" && version != "" {
				t.Unsigned[version] = s
			}
		}
	}
	return t, nil
}

// ParseKeys reads OpenSSH public key lines. Blank lines and # lines are skipped; any other line is an ssh-ed25519 key, or
// the same on a security key, or the whole file is refused.
func ParseKeys(text []byte) (Keys, error) {
	keys := Keys{}
	for line := range strings.Lines(string(text)) {
		f := strings.Fields(line)
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		if len(f) < 2 || !accepted(f[0]) {
			return nil, errors.New("a release key is not an ssh-ed25519 or sk-ssh-ed25519 public key line")
		}
		wire, err := canonical(f[1])
		if err != nil {
			return nil, fmt.Errorf("a release key %w", err)
		}
		k, err := ssh.ParsePublicKey(wire)
		if err != nil {
			return nil, fmt.Errorf("a release key does not parse: %w", err)
		}
		if k.Type() != f[0] || !bytes.Equal(k.Marshal(), wire) {
			return nil, errors.New("a release key line names another type than its key")
		}
		if weak(point(wire)) {
			return nil, errors.New("a release key is a weak (small-order) point")
		}
		keys[string(wire)] = Key{Fingerprint: ssh.FingerprintSHA256(k)}
	}
	if len(keys) == 0 {
		return nil, errors.New("there is no release key in the file")
	}
	return keys, nil
}

func accepted(kind string) bool { return kind == ssh.KeyAlgoED25519 || kind == ssh.KeyAlgoSKED25519 }

// canonical decodes TEXT only in the one spelling encoding gives, so two texts are never the same key or signature.
func canonical(text string) ([]byte, error) {
	b, err := base64.StdEncoding.Strict().DecodeString(text)
	if err != nil || base64.StdEncoding.EncodeToString(b) != text {
		return nil, errors.New("is not canonical base64")
	}
	return b, nil
}

// point is the 32-byte Ed25519 point of a key that parsed.
func point(wire []byte) []byte {
	var k struct {
		Kind  string
		Point []byte
		Rest  []byte `ssh:"rest"`
	}
	if ssh.Unmarshal(wire, &k) != nil {
		return nil
	}
	return k.Point
}

var (
	prime = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 255), big.NewInt(19))
	one   = big.NewInt(1)
	curve = func() *big.Int { // d = -121665/121666
		d := new(big.Int).ModInverse(big.NewInt(121666), prime)
		return d.Mod(d.Mul(d, big.NewInt(-121665)), prime)
	}()
)

// weak reports a point whose key signs nothing in particular (order 1, 2, 4 or 8), or that is no point of the curve.
// crypto/ed25519 accepts such a key. The order divides 8 when doubling three times gives the neutral point, y = 1.
func weak(p []byte) bool {
	if len(p) != 32 {
		return true
	}
	le := slices.Clone(p)
	slices.Reverse(le)
	sign := le[0]>>7 == 1
	le[0] &= 0x7f
	y := new(big.Int).SetBytes(le)
	if y.Cmp(prime) >= 0 {
		return true
	}
	mod := func(x *big.Int) *big.Int { return x.Mod(x, prime) }
	mul := func(a, b *big.Int) *big.Int { return mod(new(big.Int).Mul(a, b)) }
	div := func(a, b *big.Int) *big.Int { return mul(a, new(big.Int).ModInverse(mod(new(big.Int).Set(b)), prime)) }
	yy := mul(y, y)
	xx := div(new(big.Int).Sub(yy, one), new(big.Int).Add(mul(curve, yy), one))
	if xx.Sign() != 0 && new(big.Int).ModSqrt(xx, prime) == nil || xx.Sign() == 0 && sign {
		return true
	}
	for range 3 { // x² and y² of the double, from x² and y²: y' = (y²+x²)/(2+x²-y²)
		y = div(new(big.Int).Add(yy, xx), new(big.Int).Sub(new(big.Int).Add(big.NewInt(2), xx), yy))
		yy = mul(y, y)
		xx = div(new(big.Int).Sub(yy, one), new(big.Int).Add(mul(curve, yy), one))
	}
	return y.Cmp(one) == 0
}

// Fingerprints are the accepted keys, sorted.
func (k Keys) Fingerprints() []string {
	var out []string
	for v := range maps.Values(k) {
		out = append(out, v.Fingerprint)
	}
	slices.Sort(out)
	return out
}
