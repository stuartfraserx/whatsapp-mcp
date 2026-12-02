package tools

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fmflurry/whatsapp-mcp/internal/datadir"
)

func TestUploadOutboxFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "outbox")
	h := &handlers{Deps: Deps{OutboxDir: dir, UploadLimit: 8}}
	call := func(name, content string, overwrite bool) (uploadOutboxOutput, error) {
		t.Helper()
		_, out, err := h.uploadOutboxFile(context.Background(), nil, uploadOutboxInput{Filename: name, ContentBase64: content, Overwrite: overwrite})
		return out, err
	}
	encoded := base64.StdEncoding.EncodeToString([]byte("hello"))
	out, err := call("file.txt", " \n"+encoded+"\n", false)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("hello"))
	if out.Path != filepath.Join(dir, "file.txt") || out.Size != 5 || out.SHA256 != fmt.Sprintf("%x", sum) || out.Overwritten {
		t.Fatalf("output: %+v", out)
	}
	info, err := os.Stat(out.Path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || datadir.HardLinked(info) {
		t.Fatalf("file info: %v %v", info, err)
	}
	f, _, err := h.openOutgoing(out.Path)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := call("file.txt", encoded, false); err == nil {
		t.Fatal("existing file accepted")
	}
	out, err = call("file.txt", base64.StdEncoding.EncodeToString([]byte("new")), true)
	if err != nil || !out.Overwritten {
		t.Fatalf("overwrite: %+v %v", out, err)
	}
	data, err := os.ReadFile(out.Path)
	if err != nil || string(data) != "new" {
		t.Fatalf("contents %q: %v", data, err)
	}
	if err := os.Link(out.Path, filepath.Join(dir, "hardlink")); err != nil {
		t.Fatal(err)
	}
	if _, err := call("file.txt", encoded, true); err == nil {
		t.Error("hardlink accepted")
	}
	if err := os.Mkdir(filepath.Join(dir, "folder"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := call("folder", encoded, true); err == nil {
		t.Error("directory accepted")
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("safe"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "symlink")); err != nil {
		t.Fatal(err)
	}
	if _, err := call("symlink", encoded, true); err == nil {
		t.Error("symlink accepted")
	}
	data, _ = os.ReadFile(outside)
	if string(data) != "safe" {
		t.Fatal("followed symlink")
	}
	for _, name := range []string{"", "a/b", `a\b`, "..", "a..b", ".hidden", "a\x00b", "a\nb", "a b", strings.Repeat("x", 201), "é"} {
		if _, err := call(name, encoded, false); err == nil {
			t.Errorf("accepted filename %q", name)
		}
	}
	for _, content := range []string{"", "!!!!", "aGVsbG8", "_____w==", base64.StdEncoding.EncodeToString([]byte("123456789"))} {
		if _, err := call("bad", content, false); err == nil {
			t.Errorf("accepted content %q", content)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".upload-") {
			t.Errorf("temp file remains: %s", e.Name())
		}
	}
}
