package bundle

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestRealBundle checks the bundle HAO_REAL_BUNDLE names (made by Python or Go). With HAO_REAL_IMAGE (a raw disk image
// file) it first packs that image into HAO_REAL_OUT (a new folder) and checks the result. It logs sizes and times.
func TestRealBundle(t *testing.T) {
	if img := os.Getenv("HAO_REAL_IMAGE"); img != "" {
		out := os.Getenv("HAO_REAL_OUT")
		if out == "" {
			t.Fatal("HAO_REAL_IMAGE needs HAO_REAL_OUT, a new folder")
		}
		t0 := time.Now()
		if err := Write(t.Context(), nil, img, out, Options{Name: filepath.Base(out), Model: os.Getenv("HAO_REAL_MODEL")}); err != nil {
			t.Fatal(err)
		}
		kv, _ := ReadImage(out)
		t.Logf("Write %s: %.1f s; data %s bytes in %s stream bytes, %s frames (%s data)", img, time.Since(t0).Seconds(),
			kv["data_bytes"], kv["stream_bytes"], kv["frames"], kv["data_frames"])
		t.Setenv("HAO_REAL_BUNDLE", out)
	}
	dir := os.Getenv("HAO_REAL_BUNDLE")
	if dir == "" {
		t.Skip("HAO_REAL_BUNDLE names no bundle")
	}
	t0 := time.Now()
	if err := Check(t.Context(), nil, dir); err != nil {
		t.Fatal(err)
	}
	kv, _ := ReadImage(dir)
	t.Logf("Check %s: %.1f s; compression=%s, data %s bytes in %s stream bytes", dir, time.Since(t0).Seconds(),
		kv["compression"], kv["data_bytes"], kv["stream_bytes"])
}
