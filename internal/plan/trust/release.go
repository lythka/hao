package trust

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/hiddeco/sshsig"
	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"

	"github.com/lythka/hao/internal/core/work"
)

// Namespace is what a release signature is for: a signature the same key made for something else is not accepted.
const Namespace = "hao-release"

// NamespaceDefinitions is the SSHSIG namespace for .haodefs runtime definitions and their index.
const NamespaceDefinitions = "hao-definitions"

// The most a signature, a release.json and a SHA256SUMS may hold.
const (
	sigLimit     = 4 << 10
	releaseLimit = 16 << 20
	sumsLimit    = 1 << 20
)

// userVerified is the security key's flag for its PIN; golang.org/x/crypto/ssh requires the touch, not the PIN.
const userVerified = 0x04

// Verify reports the key that signed DATA with SIG, an armored SSH signature for Namespace by one of KEYS.
func Verify(data, sig []byte, keys Keys) (Key, error) {
	return VerifyNamespace(data, sig, keys, Namespace)
}

// VerifyNamespace reports the key that signed DATA with SIG for the explicit SSHSIG namespace.
func VerifyNamespace(data, sig []byte, keys Keys, namespace string) (Key, error) {
	raw, err := unarmor(string(sig))
	if err != nil {
		return Key{}, err
	}
	s, err := sshsig.ParseSignature(raw)
	if err != nil {
		return Key{}, fmt.Errorf("the signature is not one hao reads: %w", err)
	}
	// The library drops a reserved field and other spellings of the same signature; hao accepts one spelling.
	if !bytes.Equal(s.Marshal(), raw) {
		return Key{}, errors.New("the signature has fields that should be empty")
	}
	if !accepted(s.PublicKey.Type()) {
		return Key{}, fmt.Errorf("the signing key is %s, not ssh-ed25519 or sk-ssh-ed25519", s.PublicKey.Type())
	}
	if s.Namespace != namespace {
		return Key{}, fmt.Errorf("the signature is for %.40q, not %q", s.Namespace, namespace)
	}
	k, ok := keys[string(s.PublicKey.Marshal())]
	if !ok {
		return Key{}, fmt.Errorf("signed with key %s, which this hao does not trust", ssh.FingerprintSHA256(s.PublicKey))
	}
	if s.PublicKey.Type() == ssh.KeyAlgoSKED25519 && s.Signature.Rest[0]&userVerified == 0 {
		return Key{}, errors.New("the security key signed without its PIN")
	}
	if err := sshsig.Verify(bytes.NewReader(data), s, s.PublicKey, s.HashAlgorithm, namespace); err != nil {
		return Key{}, fmt.Errorf("the signature does not match the file (changed after signing, or not signed by hao): %w", err)
	}
	return k, nil
}

// unarmor is what is between the BEGIN and END lines, with nothing else in the file. encoding/pem would skip text before
// and after the block.
func unarmor(text string) ([]byte, error) {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	last := len(lines) - 1
	if last < 2 || lines[0] != "-----BEGIN "+sshsig.PEMType+"-----" || lines[last] != "-----END "+sshsig.PEMType+"-----" {
		return nil, errors.New("the signature file is not an SSH signature")
	}
	b, err := canonical(strings.Join(lines[1:last], ""))
	if err != nil {
		return nil, fmt.Errorf("the signature %w", err)
	}
	return b, nil
}

// Release is a release.json that was checked. Every later step reads Data or Path, never the file that was checked: it
// could have changed since.
type Release struct {
	Data     []byte
	Path     string // a private copy, with its signature or SHA256SUMS beside it, for the parts that read a file
	Key      Key    // the signer; empty when Unsigned is set
	Unsigned string // why a release without a signature is accepted: the owner's words
}

// Close removes the private copy.
func (r *Release) Close() error { return os.RemoveAll(filepath.Dir(r.Path)) }

// Release checks the release.json at PATH against PATH.sig. Without any signature file it is accepted only when its
// version is on the owner's list and the SHA256SUMS beside it names it. Close removes the private copy.
func (t *Trust) Release(path string) (*Release, error) {
	data, err := read(path, releaseLimit)
	if err != nil {
		return nil, refuse("the release file cannot be used", err)
	}
	r := &Release{Data: data}
	beside := map[string][]byte{}
	if _, err := os.Lstat(path + ".sig"); errors.Is(err, fs.ErrNotExist) && t.Unsigned[version(data)] != "" {
		r.Unsigned = t.Unsigned[version(data)]
		sums, err := listed(path, data)
		if err != nil {
			return nil, refuse("this unsigned release was not accepted", err)
		}
		beside["SHA256SUMS"] = sums
	} else {
		sig, key, err := signed(path, data, t.Keys)
		if err != nil {
			return nil, refuse("this release is not signed by hao", err)
		}
		r.Key = key
		beside[filepath.Base(path)+".sig"] = sig
	}
	beside[filepath.Base(path)] = data
	dir, err := os.MkdirTemp("", "hao-release-") // only this user can open it
	if err != nil {
		return nil, refuse("the release could not be copied", err)
	}
	r.Path = filepath.Join(dir, filepath.Base(path))
	for name, b := range beside {
		if err := create(filepath.Join(dir, name), b); err != nil {
			return nil, refuse("the release could not be copied", errors.Join(err, os.RemoveAll(dir)))
		}
	}
	return r, nil
}

// Sums are the sha256 values in the signed SHA256SUMS at PATH, by file name.
func (t *Trust) Sums(path string) (map[string]string, error) {
	data, err := read(path, sumsLimit)
	if err == nil {
		_, _, err = signed(path, data, t.Keys)
	}
	if err != nil {
		return nil, refuse("the release's SHA256SUMS is not signed by hao", err)
	}
	return sums(data), nil
}

// signed checks DATA, which was read from PATH, against PATH.sig.
func signed(path string, data []byte, keys Keys) ([]byte, Key, error) {
	sig, err := read(path+".sig", sigLimit)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, Key{}, fmt.Errorf("there is no signature (%s.sig) beside %s", filepath.Base(path), filepath.Base(path))
	}
	if err != nil {
		return nil, Key{}, err
	}
	key, err := Verify(data, sig, keys)
	return sig, key, err
}

// listed is the SHA256SUMS beside PATH, when it names DATA.
func listed(path string, data []byte) ([]byte, error) {
	name := filepath.Base(path)
	b, err := read(filepath.Join(filepath.Dir(path), "SHA256SUMS"), sumsLimit)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("there is no SHA256SUMS beside %s: download it too", name)
	}
	if err != nil {
		return nil, err
	}
	want, ok := sums(b)[name]
	if !ok {
		return nil, fmt.Errorf("SHA256SUMS does not list %s", name)
	}
	if work.SHA256(data) != want {
		return nil, fmt.Errorf("%s is not the file SHA256SUMS lists (changed or damaged)", name)
	}
	return b, nil
}

func sums(b []byte) map[string]string {
	out := map[string]string{}
	for line := range strings.Lines(string(b)) {
		if f := strings.Fields(line); len(f) == 2 {
			out[strings.TrimLeft(f[1], "*")] = strings.ToLower(f[0])
		}
	}
	return out
}

func version(data []byte) string {
	var r struct {
		Version any `json:"version"`
	}
	if json.Unmarshal(data, &r) != nil {
		return ""
	}
	v, _ := r.Version.(string)
	return v
}

// read is PATH's bytes: a plain file of at most LIMIT bytes, never through a link. A FIFO does not block it.
func read(path string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if errors.Is(err, unix.ELOOP) {
		return nil, fmt.Errorf("%s is a link, not a file", filepath.Base(path))
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a plain file", filepath.Base(path))
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = fmt.Errorf("%s is larger than the %d bytes it may have", filepath.Base(path), limit)
	}
	return b, err
}

func create(path string, b []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	return errors.Join(err, f.Close())
}

func refuse(what string, err error) error {
	s := &work.Stop{What: what, Left: "nothing was downloaded or written", Err: err,
		Do: []string{"download the release again from its GitHub release page"}}
	if err != nil {
		s.Why = err.Error()
	}
	return s
}
