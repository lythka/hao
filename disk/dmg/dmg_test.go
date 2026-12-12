package dmg

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao/core/plist"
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

func TestSealRejectsUnsealedAndDetaches(t *testing.T) {
	img := filepath.Join(t.TempDir(), "unsealed.dmg")
	if err := os.WriteFile(img, []byte("raw-dmg"), 0o600); err != nil {
		t.Fatal(err)
	}
	var calls []string
	eng := Engine{
		Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
			calls = append(calls, filepath.Base(name)+" "+args[0])
			entities := []any{
				map[string]any{"dev-entry": "/dev/disk81"},
				map[string]any{"dev-entry": "/dev/disk82s1", "content-hint": "41504653-x"},
			}
			d := map[string]any{"system-entities": entities, "image-path": img}
			switch {
			case filepath.Base(name) == "hdiutil" && args[0] == "attach":
				return plist.Encode(d), nil
			case filepath.Base(name) == "hdiutil" && args[0] == "detach":
				return nil, nil
			case filepath.Base(name) == "hdiutil":
				return plist.Encode(map[string]any{"images": []any{d}}), nil
			case filepath.Base(name) == "diskutil":
				return plist.Encode(map[string]any{"Sealed": false}), nil
			case strings.HasSuffix(name, "apfs_prepare_cryptex"):
				return []byte("created\nRoot hash ABCD\n"), nil
			default:
				return nil, nil
			}
		},
	}
	if _, err := eng.SealCryptex(context.Background(), img); err == nil {
		t.Fatal("expected error for unsealed cryptex")
	}
	if len(calls) == 0 || calls[len(calls)-1] != "hdiutil detach" {
		t.Fatalf("expected final hdiutil detach on failure, got %v", calls)
	}
}

func TestCreateCryptex(t *testing.T) {
	dir := t.TempDir()
	ref := filepath.Join(dir, "ref")
	if err := os.MkdirAll(ref, 0o755); err != nil {
		t.Fatal(err)
	}
	img := filepath.Join(dir, "out.dmg")
	var calls []string
	eng := Engine{
		Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
			calls = append(calls, filepath.Base(name)+" "+args[0])
			switch filepath.Base(name) {
			case "diskutil":
				return plist.Encode(map[string]any{"VolumeName": "CryptexOS"}), nil
			case "hdiutil":
				switch args[0] {
				case "attach":
					return plist.Encode(map[string]any{
						"system-entities": []any{map[string]any{"dev-entry": "/dev/disk77"}},
					}), nil
				case "info":
					return plist.Encode(map[string]any{
						"images": []any{map[string]any{
							"image-path":      img,
							"system-entities": []any{map[string]any{"dev-entry": "/dev/disk77"}},
						}},
					}), nil
				case "detach":
					return nil, nil
				}
			case "newfs_apfs":
				return nil, nil
			}
			return nil, nil
		},
	}
	if err := eng.CreateCryptex(context.Background(), img, 2<<20, ref); err != nil {
		t.Fatalf("CreateCryptex: %v", err)
	}
	if st, err := os.Stat(img); err != nil || st.Size() != 2<<20 {
		t.Fatalf("created image stat: %v, size=%d", err, st.Size())
	}
	if calls[len(calls)-1] != "hdiutil detach" {
		t.Fatalf("expected final detach, got %v", calls)
	}
}
