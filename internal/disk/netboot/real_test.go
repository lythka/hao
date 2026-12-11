package netboot

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestRealPull serves the bundle HAO_REAL_BUNDLE on loopback and runs the pinned ssdinstall's pull against it: the
// handshake, then every frame read and checked against the index, nothing written. It logs ssdinstall's DONE line (the
// rate) and the server's CPU time.
func TestRealPull(t *testing.T) {
	dir := os.Getenv("HAO_REAL_BUNDLE")
	if dir == "" {
		t.Skip("HAO_REAL_BUNDLE names no bundle")
	}
	ssdinstall, _ := tools(t)
	kv, err := readBundle(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := serve(t, false, dir)
	go func() {
		for range s.codes {
			s.answers <- true
		}
	}()
	id := dir[strings.LastIndex(dir, "/")+1:]
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, ssdinstall, "pull", s.url+"v1/images/"+id, "--model", kv.kv["model"])
	out, _ := cmd.StdoutPipe()
	cmd.Stderr = cmd.Stdout
	t0 := time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(out)
	for sc.Scan() {
		if l := sc.Text(); strings.HasPrefix(l, "DONE") || strings.HasPrefix(l, "ERROR") {
			t.Log(l)
		}
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	t.Logf("pull of %s: %.1f s, %d bytes sent by this server", id, time.Since(t0).Seconds(), s.Sent())
}
