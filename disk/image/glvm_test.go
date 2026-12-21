package image

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestRouteNonMetalGLVMPluginPreservesHardlinkPeers(t *testing.T) {
	dir := t.TempDir()
	libs := filepath.Join(dir, "System/Library/Frameworks/OpenGL.framework/Versions/A/Libraries")
	if err := os.MkdirAll(libs, 0o755); err != nil {
		t.Fatal(err)
	}
	oldPayload := []byte("legacy-llvm-container-plugin")
	newPayload := []byte("apple-platform-signed-libGLVMPlugin32023")
	peer := filepath.Join(dir, "hardlink-peer")
	if err := os.WriteFile(peer, oldPayload, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(peer, filepath.Join(libs, "libGLVMPlugin.dylib")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(libs, "libGLVMPlugin32023.dylib"), newPayload, 0o755); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := routeNonMetalGLVMPlugin(context.Background(), root, os.Getuid(), os.Getgid(), nil); err != nil {
		t.Fatalf("routeNonMetalGLVMPlugin: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(libs, "libGLVMPlugin.dylib"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, newPayload) {
		t.Fatalf("expected libGLVMPlugin.dylib routed to 32023 payload, got %q", got)
	}
	peerBytes, err := os.ReadFile(peer)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(peerBytes, oldPayload) {
		t.Fatalf("expected hardlink peer untouched, got %q", peerBytes)
	}
}
