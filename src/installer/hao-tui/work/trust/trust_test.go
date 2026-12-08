package trust

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

const top = "../../../../.."

// fixture is a file of the Python tests: signatures ssh-keygen itself made.
func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(top, "tools/hao/tests/fixtures/signing", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func parse(t *testing.T, text string) Keys {
	t.Helper()
	k, err := ParseKeys([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// signer makes the signatures ssh-keygen will not: other namespaces, reserved fields, security keys without a touch.
type signer struct {
	seed                        byte
	namespace, reserved, hash   string
	security                    bool
	application, keyApplication string
	flags                       byte
	counter                     uint32
}

func plain(seed byte) signer { return signer{seed: seed, namespace: Namespace, hash: "sha512"} }

func security(seed byte) signer {
	s := plain(seed)
	s.security, s.application, s.keyApplication, s.flags, s.counter = true, "ssh:hao-release", "ssh:hao-release", 0x05, 7
	return s
}

func (s signer) key() ed25519.PrivateKey {
	return ed25519.NewKeyFromSeed(bytes.Repeat([]byte{s.seed}, 32))
}

func (s signer) wire() []byte {
	pub := []byte(s.key().Public().(ed25519.PublicKey))
	if s.security {
		return ssh.Marshal(struct {
			Kind string
			Pub  []byte
			App  string
		}{ssh.KeyAlgoSKED25519, pub, s.keyApplication})
	}
	return ssh.Marshal(struct {
		Kind string
		Pub  []byte
	}{ssh.KeyAlgoED25519, pub})
}

func (s signer) line() string {
	kind := ssh.KeyAlgoED25519
	if s.security {
		kind = ssh.KeyAlgoSKED25519
	}
	return kind + " " + base64.StdEncoding.EncodeToString(s.wire()) + " test\n"
}

func (s signer) sign(data []byte) []byte {
	sum := sha512.Sum512(data)
	digest := sum[:]
	if s.hash == "sha256" {
		h := sha256.Sum256(data)
		digest = h[:]
	}
	msg := append([]byte("SSHSIG"), ssh.Marshal(struct {
		Namespace, Reserved, Hash string
		Digest                    []byte
	}{s.namespace, s.reserved, s.hash, digest})...)
	kind, rest := ssh.KeyAlgoED25519, []byte(nil)
	if s.security {
		kind = ssh.KeyAlgoSKED25519
		rest = binary.BigEndian.AppendUint32([]byte{s.flags}, s.counter)
		app, m := sha256.Sum256([]byte(s.application)), sha256.Sum256(msg)
		msg = append(append(app[:], rest...), m[:]...)
	}
	sig := ssh.Marshal(struct {
		Kind string
		Sig  []byte
		Rest []byte `ssh:"rest"`
	}{kind, ed25519.Sign(s.key(), msg), rest})
	blob := append([]byte("SSHSIG\x00\x00\x00\x01"), ssh.Marshal(struct {
		Key                       []byte
		Namespace, Reserved, Hash string
		Sig                       []byte
	}{s.wire(), s.namespace, s.reserved, s.hash, sig})...)
	return armor(blob)
}

func armor(blob []byte) []byte {
	return []byte("-----BEGIN SSH SIGNATURE-----\n" + base64.StdEncoding.EncodeToString(blob) + "\n-----END SSH SIGNATURE-----\n")
}

func TestSSHKeygensOwnSignatures(t *testing.T) {
	keys, data := parse(t, string(fixture(t, "test-key.pub"))), fixture(t, "release.json")
	for _, sig := range []string{"release.json.sig", "sig-sha256"} {
		k, err := Verify(data, fixture(t, sig), keys)
		if err != nil || k.Fingerprint != "SHA256:mKzv3UcvDYUzs6dQuc9E/qAbvOkDKBkwSGLo2d4ZuhA" {
			t.Errorf("%s: %v, %v", sig, k, err)
		}
	}
}

func TestRefusals(t *testing.T) {
	keys, data, good := parse(t, string(fixture(t, "test-key.pub"))), fixture(t, "release.json"), fixture(t, "release.json.sig")
	block, _ := pem.Decode(good)
	blob := block.Bytes
	mine := parse(t, plain(6).line())
	sk, skKeys := security(8), parse(t, security(8).line())
	with := func(s signer, change func(*signer)) []byte { change(&s); return s.sign(data) }
	flip := func(b []byte, at int) []byte { b = bytes.Clone(b); b[(at+len(b))%len(b)] ^= 1; return b }
	skBlock, _ := pem.Decode(sk.sign(data))
	for why, c := range map[string]struct {
		data, sig []byte
		keys      Keys
		says      string
	}{
		"changed file":        {append(bytes.Clone(data), ' '), good, keys, "does not match the file"},
		"flipped byte":        {flip(data, 10), good, keys, "does not match the file"},
		"other namespace":     {data, fixture(t, "sig-other-namespace"), keys, "is for"},
		"rsa key":             {data, fixture(t, "sig-rsa"), keys, "not ssh-ed25519"},
		"unknown key":         {data, good, parse(t, plain(1).line()), "does not trust"},
		"not armored":         {data, []byte("hello"), keys, "not an SSH signature"},
		"text before":         {data, append([]byte("x\n"), good...), keys, "not an SSH signature"},
		"text after":          {data, append(bytes.Clone(good), "x\n"...), keys, "not an SSH signature"},
		"bad base64":          {data, []byte("-----BEGIN SSH SIGNATURE-----\n!!!\n-----END SSH SIGNATURE-----\n"), keys, "base64"},
		"trailing bytes":      {data, armor(append(bytes.Clone(blob), 0)), keys, ""},
		"cut short":           {data, armor(blob[:len(blob)-5]), keys, ""},
		"version 2":           {data, armor(append(append(bytes.Clone(blob[:9]), 2), blob[10:]...)), keys, "version"},
		"reserved field":      {data, with(plain(6), func(s *signer) { s.reserved = "x" }), mine, ""},
		"sha1":                {data, with(plain(6), func(s *signer) { s.hash = "sha1" }), mine, "hash"},
		"no touch":            {data, with(sk, func(s *signer) { s.flags = 4 }), skKeys, ""},
		"no PIN":              {data, with(sk, func(s *signer) { s.flags = 1 }), skKeys, "without its PIN"},
		"neither":             {data, with(sk, func(s *signer) { s.flags = 0 }), skKeys, ""},
		"other application":   {data, with(sk, func(s *signer) { s.application = "ssh:other" }), skKeys, "does not match"},
		"changed application": {data, with(sk, func(s *signer) { s.keyApplication = "ssh:x" }), skKeys, "does not trust"},
		"changed counter":     {data, armor(flip(skBlock.Bytes, -1)), skKeys, "does not match"},
		"kinds mixed":         {data, security(9).sign(data), parse(t, plain(9).line()), "does not trust"},
	} {
		if _, err := Verify(c.data, c.sig, c.keys); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", why, err)
		}
	}
}

// A signature whose reserved field was filled in after signing: the signed bytes still match, the file does not.
func TestAReservedFieldAddedAfterSigning(t *testing.T) {
	s, data := plain(6), []byte("x")
	block, _ := pem.Decode(s.sign(data))
	at := 10 + 4 + len(s.wire()) + 4 + len(Namespace)
	b := append(append(bytes.Clone(block.Bytes[:at]), 0, 0, 0, 1, 'x'), block.Bytes[at+4:]...)
	if _, err := Verify(data, armor(b), parse(t, s.line())); err == nil || !strings.Contains(err.Error(), "should be empty") {
		t.Error(err)
	}
}

func TestEitherOfTwoKeysSigns(t *testing.T) {
	data := []byte("{}\n")
	keys := parse(t, "# one\n"+plain(31).line()+"\n# two\n"+security(32).line())
	if len(keys) != 2 || len(keys.Fingerprints()) != 2 {
		t.Fatal(keys)
	}
	for _, s := range []signer{plain(31), security(32)} {
		if _, err := Verify(data, s.sign(data), keys); err != nil {
			t.Error(err)
		}
	}
	if _, err := Verify(data, plain(33).sign(data), keys); err == nil {
		t.Error("a third key was accepted")
	}
}

func TestKeyFiles(t *testing.T) {
	line := func(point string) string {
		p, _ := hex.DecodeString(point)
		return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(ssh.Marshal(struct {
			K string
			P []byte
		}{ssh.KeyAlgoED25519, p})) + "\n"
	}
	zero := strings.Repeat("00", 31)
	for why, text := range map[string]string{
		"empty": "", "only a comment": "# nothing\n", "rsa": string(fixture(t, "rsa-key.pub")), "not a key": "ssh-ed25519\n",
		"another type named": strings.Replace(plain(9).line(), "ssh-ed25519", ssh.KeyAlgoSKED25519, 1),
		"one bad line":       plain(1).line() + "hello\n",
		// The points of order 1, 4, 2 and 8 (both), a y that is not below the prime, and a y with no x.
		"order 1": line("01" + zero), "order 4": line("00" + zero), "order 2": line("ec" + strings.Repeat("ff", 30) + "7f"),
		"order 8":        line("26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc05"),
		"order 8, other": line("c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac03fa"),
		"not reduced":    line("ee" + strings.Repeat("ff", 30) + "7f"), "not on the curve": line("02" + zero),
	} {
		if k, err := ParseKeys([]byte(text)); err == nil {
			t.Errorf("%s: accepted as %v", why, k)
		}
	}
	if _, err := canonical("QR=="); err == nil { // "QQ==" with other unused bits
		t.Error("a second spelling of the same base64 was accepted")
	}
}

func write(t *testing.T, path string, b []byte) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func stopped(t *testing.T, why string, err error, says string) {
	t.Helper()
	var s *work.Stop
	if !errors.As(err, &s) || !strings.Contains(err.Error(), says) || s.Left == "" || len(s.Do) == 0 {
		t.Errorf("%s: %v", why, err)
	}
}

func TestAReleaseIsReadOnceIntoAPrivateCopy(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	data, d := fixture(t, "release.json"), t.TempDir()
	tr := &Trust{Keys: parse(t, string(fixture(t, "test-key.pub")))}
	path := write(t, filepath.Join(d, "release.json"), data)
	write(t, path+".sig", fixture(t, "release.json.sig"))
	r, err := tr.Release(path)
	if err != nil {
		t.Fatal(err)
	}
	write(t, path, []byte("changed after the check"))
	copied, _ := os.ReadFile(r.Path)
	st, _ := os.Stat(filepath.Dir(r.Path))
	if !bytes.Equal(copied, data) || !bytes.Equal(r.Data, data) || filepath.Dir(r.Path) == d || st.Mode().Perm() != 0o700 {
		t.Errorf("%s, %v", r.Path, st.Mode())
	}
	if _, err := os.Stat(r.Path + ".sig"); err != nil {
		t.Error(err)
	}
	if err := r.Close(); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(r.Path); !errors.Is(err, fs.ErrNotExist) {
		t.Error("Close left the copy")
	}
	write(t, path, data)

	sig := path + ".sig"
	_ = os.Remove(sig)
	_, err = tr.Release(path)
	stopped(t, "no signature", err, "there is no signature")
	_ = os.Symlink(write(t, filepath.Join(d, "elsewhere"), fixture(t, "release.json.sig")), sig)
	_, err = tr.Release(path)
	stopped(t, "signature through a link", err, "is a link")
	_ = os.Remove(sig)
	write(t, sig, bytes.Repeat([]byte("a"), sigLimit+1))
	_, err = tr.Release(path)
	stopped(t, "huge signature", err, "larger than")
	_ = os.Remove(sig)
	_ = unix.Mkfifo(sig, 0o600)
	_, err = tr.Release(path)
	stopped(t, "a pipe", err, "not a plain file")
	_, err = tr.Release(filepath.Join(d, "none.json"))
	stopped(t, "no release", err, "none.json")
	big := filepath.Join(d, "big.json")
	f, _ := os.Create(big)
	_ = f.Truncate(releaseLimit + 1)
	f.Close()
	_, err = tr.Release(big)
	stopped(t, "huge release", err, "larger than")
	if left, _ := os.ReadDir(os.Getenv("TMPDIR")); len(left) != 0 {
		t.Errorf("refused releases left %v", left)
	}
}

func TestUnsignedReleases(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	tr := &Trust{Keys: parse(t, plain(1).line()), Unsigned: map[string]string{"v0.0.1-beta.1": "the owner's words"}}
	listed, other := []byte(`{"version": "v0.0.1-beta.1"}`), []byte(`{"version": "v0.0.1"}`)
	sum := func(b []byte, name string) []byte { return fmt.Appendf(nil, "%x  %s\n", sha256.Sum256(b), name) }
	for why, c := range map[string]struct {
		data, sums, sig []byte
		says            string // "" : accepted
	}{
		"on the list":           {listed, sum(listed, "release.json"), nil, ""},
		"not on the list":       {other, sum(other, "release.json"), nil, "there is no signature"},
		"no sums":               {listed, nil, nil, "no SHA256SUMS"},
		"not in the sums":       {listed, sum(listed, "else.json"), nil, "does not list"},
		"another file in them":  {listed, sum(other, "release.json"), nil, "is not the file SHA256SUMS lists"},
		"a bad signature":       {listed, sum(listed, "release.json"), []byte("hello"), "not an SSH signature"},
		"a foreign signature":   {listed, sum(listed, "release.json"), plain(2).sign(listed), "does not trust"},
		"a version in a number": {[]byte(`{"version": 1}`), nil, nil, "there is no signature"},
		"not JSON":              {[]byte(`no`), nil, nil, "there is no signature"},
	} {
		path := write(t, filepath.Join(t.TempDir(), "release.json"), c.data)
		for name, b := range map[string][]byte{"SHA256SUMS": c.sums, "release.json.sig": c.sig} {
			if b != nil {
				write(t, filepath.Join(filepath.Dir(path), name), b)
			}
		}
		r, err := tr.Release(path)
		if c.says != "" {
			stopped(t, why, err, c.says)
			continue
		}
		if err != nil || r.Unsigned != "the owner's words" || r.Key.Fingerprint != "" {
			t.Fatalf("%s: %+v, %v", why, r, err)
		}
		if b, _ := os.ReadFile(filepath.Join(filepath.Dir(r.Path), "SHA256SUMS")); !bytes.Equal(b, c.sums) {
			t.Error("the checked SHA256SUMS is not beside the copy")
		}
		_ = r.Close()
	}
}

func TestSums(t *testing.T) {
	tr := &Trust{Keys: parse(t, plain(1).line())}
	data := []byte(strings.Repeat("a", 64) + "  release.json\n" + strings.Repeat("B", 64) + " *hao\n")
	path := write(t, filepath.Join(t.TempDir(), "SHA256SUMS"), data)
	_, err := tr.Sums(path)
	stopped(t, "unsigned", err, "there is no signature")
	write(t, path+".sig", plain(1).sign(data))
	got, err := tr.Sums(path)
	if want := map[string]string{"release.json": strings.Repeat("a", 64), "hao": strings.Repeat("b", 64)}; err != nil || !maps.Equal(got, want) {
		t.Error(got, err)
	}
	write(t, path, append(data, ' '))
	_, err = tr.Sums(path)
	stopped(t, "changed", err, "does not match")
}

func TestTheTreesOwnTrust(t *testing.T) {
	tr, err := Load(top)
	if err != nil {
		t.Fatal(err)
	}
	if f := tr.Keys.Fingerprints(); len(f) != 1 || f[0] != "SHA256:HPvLz28RozOa/bJ+7bJ0ha4s27LBEjQ/B3TxSqQCdek" {
		t.Errorf("the tree's keys are %v", f)
	}
	if _, ok := tr.Unsigned["v0.0.1"]; ok || tr.Unsigned["v0.0.1-beta.1"] == "" {
		t.Errorf("accepted unsigned: %v", tr.Unsigned)
	}
	d := t.TempDir()
	if _, err := Load(d); err == nil {
		t.Error("a tree without keys was accepted")
	}
	data := filepath.Join(d, "tools/hao/data")
	write(t, filepath.Join(data, "release-keys.pub"), []byte(plain(1).line()))
	write(t, filepath.Join(data, "candidate-keys.pub"), []byte(plain(1).line()+plain(2).line()))
	tr, err = Load(d)
	if err != nil || len(tr.Keys) != 2 || tr.Keys[string(plain(1).wire())].Candidate || !tr.Keys[string(plain(2).wire())].Candidate {
		t.Errorf("%+v, %v", tr, err)
	}
}

// HAO_TEST_RELEASE is a staged release.json and HAO_TEST_KEY the public key that signed it, which is not hao's own.
func TestAStagedRelease(t *testing.T) {
	path, key := os.Getenv("HAO_TEST_RELEASE"), os.Getenv("HAO_TEST_KEY")
	if path == "" || key == "" {
		t.Skip("HAO_TEST_RELEASE and HAO_TEST_KEY are not set")
	}
	text, err := os.ReadFile(key)
	if err != nil {
		t.Fatal(err)
	}
	test := &Trust{Keys: parse(t, string(text))}
	r, err := test.Release(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	sums, err := test.Sums(filepath.Join(filepath.Dir(path), "SHA256SUMS"))
	if err != nil || sums["release.json"] != fmt.Sprintf("%x", sha256.Sum256(r.Data)) {
		t.Errorf("SHA256SUMS: %v", err)
	}
	t.Logf("signed by %s", r.Key.Fingerprint)
	real, err := Load(top)
	if err != nil {
		t.Fatal(err)
	}
	_, err = real.Release(path)
	stopped(t, "the real keys", err, "does not trust")
	t.Log(err)
	bad := write(t, filepath.Join(t.TempDir(), "release.json"), append([]byte{r.Data[0] ^ 1}, r.Data[1:]...))
	sig, _ := os.ReadFile(path + ".sig")
	write(t, bad+".sig", sig)
	_, err = test.Release(bad)
	stopped(t, "a flipped byte", err, "does not match")
	t.Log(err)
}
