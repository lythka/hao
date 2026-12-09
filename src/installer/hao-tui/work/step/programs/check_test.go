package programs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
)

func TestVerifyRefusesAnotherDigest(t *testing.T) {
	content := []byte("launcher")
	sum, err := Hash(context.Background(), bytes.NewReader(content), int64(len(content)))
	if err != nil || sum != fmt.Sprintf("%x", sha256.Sum256(content)) {
		t.Fatal(sum, err)
	}
	digest := func(string) (string, error) { return sum, nil }
	call := func(want string) patch.LateCall {
		return patch.LateCall{Name: "installed.check", Args: map[string]any{"paths": []any{"usr/libexec/hao"}, "sha256": []any{want}}}
	}
	got, err := Verify(call(sum), digest)
	if err != nil || got["usr/libexec/hao"] != sum {
		t.Fatal(got, err)
	}
	if _, err = Verify(call(fmt.Sprintf("%x", sha256.Sum256([]byte("changed")))), digest); err == nil {
		t.Fatal("a file with another digest was accepted")
	}
	if _, err = Hash(context.Background(), bytes.NewReader(content), int64(len(content))+1); err == nil {
		t.Fatal("a file shorter than its size was hashed")
	}
}
