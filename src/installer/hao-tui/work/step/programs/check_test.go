package programs

import (
	"bytes"
	"context"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
)

func TestVerifyRefusesAnotherDigest(t *testing.T) {
	content := []byte("launcher")
	sum, err := work.HashAt(context.Background(), bytes.NewReader(content), 0, int64(len(content)), nil)
	if err != nil || sum != work.SHA256(content) {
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
	if _, err = Verify(call(work.SHA256([]byte("changed"))), digest); err == nil {
		t.Fatal("a file with another digest was accepted")
	}
	if _, err = work.HashAt(context.Background(), bytes.NewReader(content), 0, int64(len(content))+1, nil); err == nil {
		t.Fatal("a file shorter than its size was hashed")
	}
}
