package tools_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fmflurry/whatsapp-mcp/internal/wa"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestBirthdayRestrictedRecipients(t *testing.T) {
	for _, recipient := range []string{"", "Alice", "@s.whatsapp.net", "123@g.us", "status@broadcast", "123@broadcast", "123@newsletter", "123@lid", "123@example.com", "123@@s.whatsapp.net"} {
		t.Run(recipient, func(t *testing.T) {
			e := newEnv(t, func(o *options) { o.sendDisabled = true; o.birthdayEnabled = true })
			e.fail("send_birthday_greeting", map[string]any{"recipient": recipient, "message": "Happy birthday"}, "recipient")
			e.assertNothingSent()
		})
	}
}
func TestBirthdaySendAndDedupe(t *testing.T) {
	for _, recipient := range []string{"15551234567", "+1 555-123-4567", "15551234567@s.whatsapp.net"} {
		t.Run(recipient, func(t *testing.T) {
			e := newEnv(t, func(o *options) { o.sendDisabled = true; o.birthdayEnabled = true })
			args := map[string]any{"recipient": recipient, "message": "Happy birthday", "idempotency_key": "retry"}
			e.ok("send_birthday_greeting", args)
			e.ok("send_birthday_greeting", args)
			if len(e.fake.Sent()) != 1 {
				t.Fatal("deduplication failed")
			}
		})
	}
}
func TestBirthdayImages(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\nrest")
	for _, path := range []bool{false, true} {
		t.Run(map[bool]string{true: "path", false: "base64"}[path], func(t *testing.T) {
			e := newEnv(t, func(o *options) { o.birthdayEnabled = true })
			args := map[string]any{"recipient": "15551234567", "message": "Happy birthday"}
			if path {
				p := filepath.Join(e.outbox, "image.png")
				if err := os.WriteFile(p, png, 0600); err != nil {
					t.Fatal(err)
				}
				args["image_path"] = p
			} else {
				args["image_base64"] = base64.StdEncoding.EncodeToString(png)
			}
			e.ok("send_birthday_greeting", args)
			if len(e.fake.Sent()) != 1 || e.fake.Sent()[0].File == nil {
				t.Fatal("image not sent")
			}
		})
	}
}

func TestBirthdayRegistration(t *testing.T) {
	baseline := listTools(t, newEnv(t, withSendDisabled))
	e := newEnv(t, func(o *options) { o.sendDisabled = true; o.birthdayEnabled = true })
	got := listTools(t, e)
	if len(got) != len(baseline)+1 || got["send_birthday_greeting"] == nil {
		t.Fatal("unexpected tool list")
	}
	for name := range baseline {
		if got[name] == nil {
			t.Fatalf("missing %s", name)
		}
	}
	for _, name := range []string{"send_message", "send_file", "edit_message", "delete_message", "post_status"} {
		if got[name] != nil {
			t.Fatalf("unexpected %s", name)
		}
		_, err := e.cs.CallTool(e.ctx(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
		if err == nil {
			t.Fatalf("call to %s succeeded", name)
		}
	}
}

var (
	pngBytes  = []byte("\x89PNG\r\n\x1a\nrest")
	jpegBytes = []byte("\xff\xd8\xff\xe0rest")
	webpBytes = []byte("RIFF\x00\x00\x00\x00WEBPVP8 ")
)

func birthdayEnv(t *testing.T, mods ...func(*options)) *env {
	t.Helper()
	return newEnv(t, append([]func(*options){func(o *options) { o.sendDisabled = true; o.birthdayEnabled = true }}, mods...)...)
}

func TestBirthdayDisabledByDefault(t *testing.T) {
	e := newEnv(t, withSendDisabled)
	if listTools(t, e)["send_birthday_greeting"] != nil {
		t.Fatal("send_birthday_greeting registered without the flag")
	}
	e.assertNothingSent()
}

func TestBirthdayImageSources(t *testing.T) {
	for name, img := range map[string][]byte{"jpeg": jpegBytes, "png": pngBytes, "webp": webpBytes} {
		e := birthdayEnv(t)
		e.ok("send_birthday_greeting", map[string]any{"recipient": "15551234567", "message": "Feliz cumple", "image_base64": base64.StdEncoding.EncodeToString(img)})
		sent := e.fake.Sent()
		if len(sent) != 1 || sent[0].File == nil || sent[0].File.Caption != "Feliz cumple" || sent[0].File.Data == nil {
			t.Fatalf("%s not sent with caption: %+v", name, sent)
		}
	}
	e := birthdayEnv(t, func(o *options) {
		o.imageFetcher = func(_ context.Context, u string, limit int64) ([]byte, error) {
			if u != "https://example.com/a.png" || limit != 16<<20 {
				return nil, errors.New("unexpected request")
			}
			return pngBytes, nil
		}
	})
	e.ok("send_birthday_greeting", map[string]any{"recipient": "15551234567", "message": "hi", "image_url": "https://example.com/a.png"})
	if s := e.fake.Sent(); len(s) != 1 || s[0].File == nil || s[0].File.MimeType != "image/png" {
		t.Fatalf("url image not sent: %+v", s)
	}
	e = birthdayEnv(t, func(o *options) {
		o.imageFetcher = func(context.Context, string, int64) ([]byte, error) { return nil, errors.New("download failed") }
	})
	e.fail("send_birthday_greeting", map[string]any{"recipient": "15551234567", "message": "hi", "image_url": "https://example.com/a.png"}, "")
	e.assertNothingSent()
	e = birthdayEnv(t, func(o *options) {
		o.imageFetcher = func(context.Context, string, int64) ([]byte, error) {
			return append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 16<<20)...), nil
		}
	})
	e.fail("send_birthday_greeting", map[string]any{"recipient": "15551234567", "message": "hi", "image_url": "https://example.com/a.png"}, "")
	e.assertNothingSent()
	e = birthdayEnv(t)
	e.fail("send_birthday_greeting", map[string]any{"recipient": "15551234567", "message": "hi", "image_url": "https://example.com/a.png"}, "image_url")
	e.assertNothingSent()
}

func TestBirthdayImageRejections(t *testing.T) {
	long := strings.Repeat("a", 1025)
	p := func(name string, data []byte) func(e *env) string {
		return func(e *env) string { return e.writeFile(filepath.Join(e.outbox, name), data) }
	}
	tests := []struct {
		name string
		args func(e *env) map[string]any
	}{
		{"pdf", func(*env) map[string]any {
			return map[string]any{"image_base64": base64.StdEncoding.EncodeToString([]byte("%PDF-1.4 x"))}
		}},
		{"gif", func(*env) map[string]any {
			return map[string]any{"image_base64": base64.StdEncoding.EncodeToString([]byte("GIF89a....."))}
		}},
		{"text", func(*env) map[string]any {
			return map[string]any{"image_base64": base64.StdEncoding.EncodeToString([]byte("hello"))}
		}},
		{"bad base64", func(*env) map[string]any { return map[string]any{"image_base64": "***"} }},
		{"jpg extension, text content", func(e *env) map[string]any {
			return map[string]any{"image_path": p("a.jpg", []byte("not an image"))(e)}
		}},
		{"path outside outbox", func(*env) map[string]any { return map[string]any{"image_path": "/etc/passwd"} }},
		{"two sources", func(e *env) map[string]any {
			return map[string]any{"image_path": p("b.png", pngBytes)(e), "image_base64": base64.StdEncoding.EncodeToString(pngBytes)}
		}},
		{"caption too long", func(*env) map[string]any {
			return map[string]any{"message": long, "image_base64": base64.StdEncoding.EncodeToString(pngBytes)}
		}},
		{"blank message", func(*env) map[string]any { return map[string]any{"message": "  "} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := birthdayEnv(t)
			args := map[string]any{"recipient": "15551234567", "message": "hi"}
			for k, v := range tt.args(e) {
				args[k] = v
			}
			e.fail("send_birthday_greeting", args, "")
			e.assertNothingSent()
		})
	}
}

func TestBirthdayAllowlist(t *testing.T) {
	e := birthdayEnv(t, func(o *options) { o.birthdayAllow = []string{"+1 555 123 4567"} })
	e.ok("send_birthday_greeting", map[string]any{"recipient": "15551234567", "message": "hi"})
	e.fail("send_birthday_greeting", map[string]any{"recipient": "15559999999", "message": "hi"}, "allowlist")
	if len(e.fake.Sent()) != 1 {
		t.Fatal("allowlist bypassed")
	}
}

func TestBirthdayRateLimits(t *testing.T) {
	e := birthdayEnv(t, func(o *options) { o.birthdayHour = 2; o.birthdayDay = 5; o.birthdayInterval = 5 * time.Second })
	e.ok("send_birthday_greeting", map[string]any{"recipient": "15551110001", "message": "a"})
	e.fail("send_birthday_greeting", map[string]any{"recipient": "15551110002", "message": "b"}, "interval")
	e.clock.Advance(10 * time.Second)
	e.ok("send_birthday_greeting", map[string]any{"recipient": "15551110002", "message": "b"})
	e.clock.Advance(10 * time.Second)
	e.fail("send_birthday_greeting", map[string]any{"recipient": "15551110003", "message": "c"}, "rate limit")
	e.clock.Advance(time.Hour)
	e.ok("send_birthday_greeting", map[string]any{"recipient": "15551110003", "message": "c"})

	e = birthdayEnv(t, func(o *options) { o.birthdayHour = 50; o.birthdayDay = 2; o.birthdayInterval = time.Second })
	for i, m := range []string{"one", "two"} {
		_ = i
		e.ok("send_birthday_greeting", map[string]any{"recipient": "15551110001", "message": m})
		e.clock.Advance(2 * time.Second)
	}
	e.fail("send_birthday_greeting", map[string]any{"recipient": "15551110001", "message": "three"}, "rate limit")
	e.ok("send_birthday_greeting", map[string]any{"recipient": "15551110002", "message": "three"})
	e.clock.Advance(25 * time.Hour)
	e.ok("send_birthday_greeting", map[string]any{"recipient": "15551110001", "message": "four"})
}

func TestBirthdayRefundWhenNotSent(t *testing.T) {
	e := birthdayEnv(t, func(o *options) { o.birthdayHour = 1 })
	e.fake.SetSendError(wa.ErrNotSent)
	e.fail("send_birthday_greeting", map[string]any{"recipient": "15551110001", "message": "a"}, "")
	e.fake.SetSendError(nil)
	e.ok("send_birthday_greeting", map[string]any{"recipient": "15551110001", "message": "a"})
}

func TestBirthdayRequiresConnection(t *testing.T) {
	for _, st := range []wa.Status{{Paired: false, State: wa.StateNeedsQR}, {Paired: true, State: wa.StateDisconnected}} {
		st := st
		e := birthdayEnv(t, func(o *options) { o.status = &st })
		e.fail("send_birthday_greeting", map[string]any{"recipient": "15551110001", "message": "a"}, "")
		e.assertNothingSent()
	}
}

func TestBirthdayStatusFlag(t *testing.T) {
	e := birthdayEnv(t)
	var out struct {
		B bool `json:"birthday_send_enabled"`
		S bool `json:"send_enabled"`
	}
	res := e.ok("connection_status", map[string]any{})
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil || !out.B || out.S {
		t.Fatalf("status flags wrong: %+v %v", out, err)
	}
}
