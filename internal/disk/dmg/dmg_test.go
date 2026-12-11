package dmg

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao/internal/core/plist"
)

func TestAttachAndSealCryptex(t *testing.T) {
	dir := t.TempDir()
	img := filepath.Join(dir, "cryptex.dmg")
	if err := os.WriteFile(img, []byte("raw-dmg"), 0o644); err != nil {
		t.Fatal(err)
	}
	var calls []string
	eng := Engine{
		Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
			calls = append(calls, filepath.Base(name)+" "+args[0])
			switch {
			case filepath.Base(name) == "hdiutil" && args[0] == "attach":
				return plist.Encode(map[string]any{
					"system-entities": []any{
						map[string]any{"dev-entry": "/dev/disk42"},
						map[string]any{"dev-entry": "/dev/disk42s1", "content-hint": "41504653-0000-11AA-AA11-00306543ECAC"},
					},
				}), nil
			case filepath.Base(name) == "hdiutil" && args[0] == "info":
				return plist.Encode(map[string]any{
					"images": []any{
						map[string]any{
							"image-path": img,
							"system-entities": []any{
								map[string]any{"dev-entry": "/dev/disk42"},
								map[string]any{"dev-entry": "/dev/disk42s1"},
							},
						},
					},
				}), nil
			case filepath.Base(name) == "hdiutil" && args[0] == "detach":
				return nil, nil
			case strings.HasSuffix(name, "apfs_prepare_cryptex"):
				return []byte("Root hash ABCD1234\n"), nil
			case filepath.Base(name) == "diskutil" && args[0] == "info":
				return plist.Encode(map[string]any{"Sealed": true}), nil
			default:
				return nil, nil
			}
		},
	}

	line, err := eng.SealCryptex(context.Background(), img)
	if err != nil {
		t.Fatalf("SealCryptex: %v", err)
	}
	if line != "Root hash ABCD1234" {
		t.Fatalf("got line %q, want Root hash ABCD1234", line)
	}
	if calls[len(calls)-1] != "hdiutil detach" {
		t.Fatalf("expected final detach, got %v", calls)
	}

	mnt := filepath.Join(dir, "mnt")
	detach, err := eng.Attach(context.Background(), img, mnt, false)
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	if err := detach(); err != nil {
		t.Fatalf("detach: %v", err)
	}
}
