package tools

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/fmflurry/whatsapp-mcp/internal/datadir"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type uploadOutboxInput struct {
	Filename      string `json:"filename" jsonschema:"Basename for the file in the outbox"`
	ContentBase64 string `json:"content_base64" jsonschema:"Standard padded base64 encoded file content"`
	Overwrite     bool   `json:"overwrite,omitempty" jsonschema:"Replace an existing regular single-link file"`
}
type uploadOutboxOutput struct {
	Path        string `json:"path"`
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256"`
	Overwritten bool   `json:"overwritten"`
}

func (h *handlers) uploadOutboxFile(_ context.Context, _ *mcp.CallToolRequest, in uploadOutboxInput) (*mcp.CallToolResult, uploadOutboxOutput, error) {
	var out uploadOutboxOutput
	name := in.Filename
	if name == "" || len(name) > 200 || name[0] == '.' || strings.Contains(name, "..") {
		return nil, out, errors.New("invalid filename")
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return nil, out, errors.New("invalid filename")
		}
	}
	limit := int64(maxFileBytes)
	if h.UploadLimit > 0 && h.UploadLimit < limit {
		limit = h.UploadLimit
	}
	encoded := strings.TrimSpace(in.ContentBase64)
	encoded = strings.ReplaceAll(strings.ReplaceAll(encoded, "\r", ""), "\n", "")
	if int64(len(encoded)) > ((limit+2)/3)*4 {
		return nil, out, errors.New("content exceeds upload size limit")
	}
	data, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return nil, out, errors.New("invalid standard base64 content")
	}
	if len(data) == 0 {
		return nil, out, errors.New("content is empty")
	}
	if int64(len(data)) > limit {
		return nil, out, errors.New("content exceeds upload size limit")
	}
	if h.OutboxDir == "" {
		return nil, out, errors.New("outbox directory is not configured")
	}
	if err := datadir.EnsureDir(h.OutboxDir); err != nil {
		return nil, out, errors.New("cannot prepare outbox directory")
	}
	dir, err := filepath.EvalSymlinks(h.OutboxDir)
	if err != nil {
		return nil, out, errors.New("cannot resolve outbox directory")
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return nil, out, errors.New("cannot resolve outbox directory")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, out, errors.New("cannot open outbox directory")
	}
	defer root.Close()
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return nil, out, errors.New("cannot create temporary file")
	}
	temp := ".upload-" + hex.EncodeToString(random[:])
	f, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, datadir.FilePerm)
	if err != nil {
		return nil, out, errors.New("cannot create temporary file")
	}
	defer root.Remove(temp)
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, out, errors.New("cannot write temporary file")
	}
	// Serialize uploads in this server so competing uploads cannot bypass the existence check.
	h.uploadMu.Lock()
	defer h.uploadMu.Unlock()
	info, err := root.Lstat(name)
	if err == nil {
		if !info.Mode().IsRegular() || datadir.HardLinked(info) {
			return nil, out, errors.New("target must be a regular single-link file")
		}
		if !in.Overwrite {
			return nil, out, errors.New("target already exists")
		}
		out.Overwritten = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, out, errors.New("cannot inspect target")
	}
	if err := root.Rename(temp, name); err != nil {
		return nil, uploadOutboxOutput{}, errors.New("cannot replace target")
	}
	sum := sha256.Sum256(data)
	out.Path = filepath.Join(dir, name)
	out.Size = int64(len(data))
	out.SHA256 = fmt.Sprintf("%x", sum)
	return nil, out, nil
}
