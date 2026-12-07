package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/fmflurry/whatsapp-mcp/internal/datadir"
	"github.com/fmflurry/whatsapp-mcp/internal/wa"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const birthdayImageLimit = 16 << 20

type birthdayInput struct {
	Recipient      string `json:"recipient" jsonschema:"Individual phone number or s.whatsapp.net JID"`
	Message        string `json:"message" jsonschema:"Birthday greeting text"`
	ImagePath      string `json:"image_path,omitempty" jsonschema:"Image file in the server outbox or download directory (not a path on the caller machine)"`
	ImageBase64    string `json:"image_base64,omitempty" jsonschema:"Base64 encoded JPEG, PNG or WebP image, at most 16 MiB decoded"`
	ImageURL       string `json:"image_url,omitempty" jsonschema:"Public https URL of a JPEG, PNG or WebP image, at most 16 MiB; the server downloads it"`
	IdempotencyKey string `json:"idempotency_key,omitempty" jsonschema:"Optional retry deduplication key (10 minute window)"`
}

var birthdayJIDUser = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?(?::[0-9]+)?$`)

type birthdaySlot struct {
	id  uint64
	at  time.Time
	jid string
}

// sniffImage identifies JPEG, PNG and WebP by their magic bytes only.
func sniffImage(b []byte) (mime, ext string) {
	switch {
	case bytes.HasPrefix(b, []byte("\xff\xd8\xff")):
		return "image/jpeg", "jpg"
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png", "png"
	case len(b) >= 12 && bytes.Equal(b[:4], []byte("RIFF")) && bytes.Equal(b[8:12], []byte("WEBP")):
		return "image/webp", "webp"
	}
	return "", ""
}

func birthdayRecipient(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if strings.Contains(raw, "@") {
		if !wa.ValidJID(raw) || wa.Server(raw) != wa.ServerUser {
			return "", errors.New("recipient must be an individual s.whatsapp.net JID or phone number")
		}
		user := wa.User(raw)
		part := strings.SplitN(raw, "@", 2)[0]
		if !birthdayJIDUser.MatchString(part) || user == "" {
			return "", errors.New("invalid individual JID")
		}
		return wa.UserJID(user), nil
	}
	digits, ok := wa.NormalizePhone(raw)
	if !ok {
		return "", errors.New("recipient must be an individual phone number or JID")
	}
	return wa.UserJID(digits), nil
}
func (h *handlers) sendBirthday(ctx context.Context, r *mcp.CallToolRequest, in birthdayInput) (*mcp.CallToolResult, sendOutput, error) {
	jid, err := birthdayRecipient(in.Recipient)
	if err != nil {
		return nil, sendOutput{}, err
	}
	key := digest("birthday", "client", in.IdempotencyKey)
	if in.IdempotencyKey == "" {
		key = digest("birthday", jid, in.Message, in.ImagePath, in.ImageBase64, in.ImageURL)
	}
	return attempt(h, ctx, key, func() (*mcp.CallToolResult, sendOutput, error) { return h.sendBirthdayOnce(ctx, jid, in) })
}
func (h *handlers) sendBirthdayOnce(ctx context.Context, jid string, in birthdayInput) (*mcp.CallToolResult, sendOutput, error) {
	if !h.BirthdayAllowlist.Allows(jid) {
		return nil, sendOutput{}, errors.New("recipient is not in the birthday allowlist")
	}
	if strings.TrimSpace(in.Message) == "" {
		return nil, sendOutput{}, errors.New("message must not be blank")
	}
	sources := 0
	for _, v := range []string{in.ImagePath, in.ImageBase64, in.ImageURL} {
		if v != "" {
			sources++
		}
	}
	if sources > 1 {
		return nil, sendOutput{}, errors.New("image_path, image_base64 and image_url are mutually exclusive")
	}
	hasImage := sources == 1
	limit := 4096
	if hasImage {
		limit = 1024
	}
	if utf8.RuneCountInString(in.Message) > limit {
		return nil, sendOutput{}, fmt.Errorf("message must be at most %d characters", limit)
	}
	var data []byte
	var err error
	if in.ImagePath != "" {
		f, _, e := h.openOutgoing(in.ImagePath)
		if e != nil {
			return nil, sendOutput{}, e
		}
		defer f.Close()
		info, e := f.Stat()
		if e != nil || !info.Mode().IsRegular() || datadir.HardLinked(info) {
			return nil, sendOutput{}, errors.New("path must be a regular file inside the outbox or download directory")
		}
		if info.Size() == 0 || info.Size() > birthdayImageLimit {
			return nil, sendOutput{}, errors.New("image must be non-empty and at most 16 MiB")
		}
		data, err = io.ReadAll(io.LimitReader(f, birthdayImageLimit+1))
	} else if in.ImageURL != "" {
		if h.ImageFetcher == nil {
			return nil, sendOutput{}, errors.New("image_url is not available on this server")
		}
		data, err = h.ImageFetcher(ctx, in.ImageURL, birthdayImageLimit)
	} else if hasImage {
		if len(in.ImageBase64) > base64.StdEncoding.EncodedLen(birthdayImageLimit)+4 {
			return nil, sendOutput{}, errors.New("image exceeds 16 MiB")
		}
		data, err = base64.StdEncoding.DecodeString(in.ImageBase64)
		if err != nil {
			data, err = base64.RawStdEncoding.DecodeString(in.ImageBase64)
		}
	}
	if err != nil || (hasImage && (len(data) == 0 || len(data) > birthdayImageLimit)) {
		return nil, sendOutput{}, errors.New("invalid or oversized image")
	}
	var file wa.OutgoingFile
	if hasImage {
		mime, ext := sniffImage(data)
		if mime == "" {
			return nil, sendOutput{}, errors.New("image must be JPEG, PNG or WebP")
		}
		file = wa.OutgoingFile{Data: data, FileName: "birthday." + ext, MimeType: mime, Caption: in.Message}
	}
	st := h.Client.Status()
	if !st.Paired {
		return nil, sendOutput{}, wa.ErrNotPaired
	}
	if st.State != wa.StateConnected {
		return nil, sendOutput{}, wa.ErrNotConnected
	}
	slot, err := h.reserveBirthday(jid)
	if err != nil {
		return nil, sendOutput{}, err
	}
	var sent wa.SentMessage
	if hasImage {
		sent, err = h.Client.SendFile(ctx, jid, file)
	} else {
		sent, err = h.Client.SendText(ctx, jid, in.Message)
	}
	if err != nil {
		if errors.Is(err, wa.ErrNotConnected) || errors.Is(err, wa.ErrNotPaired) || errors.Is(err, wa.ErrNotSent) {
			h.refundBirthday(slot)
		}
		return nil, failedSend(sent, jid, err), h.sendError(err)
	}
	var media *wa.Media
	if hasImage {
		media = &wa.Media{Type: wa.OutgoingMediaType(file.MimeType), MimeType: file.MimeType, FileName: file.FileName, FileLength: uint64(len(data))}
	}
	return nil, h.recordSent(ctx, jid, sent, in.Message, media), nil
}
func (h *handlers) reserveBirthday(jid string) (uint64, error) {
	h.birthdayMu.Lock()
	defer h.birthdayMu.Unlock()
	now := time.Now()
	if h.Now != nil {
		now = h.Now()
	}
	hour, day := h.BirthdayMaxPerHour, h.BirthdayMaxPerRecipientPerDay
	interval := h.BirthdayMinInterval
	if hour <= 0 {
		hour = 20
	}
	if day <= 0 {
		day = 3
	}
	if interval <= 0 {
		interval = 5 * time.Second
	}
	kept := h.birthdaySlots[:0]
	hourly, daily := 0, 0
	for _, s := range h.birthdaySlots {
		if s.at.After(now.Add(-24 * time.Hour)) {
			kept = append(kept, s)
			if s.at.After(now.Add(-time.Hour)) {
				hourly++
			}
			if s.jid == jid {
				daily++
			}
		}
	}
	h.birthdaySlots = kept
	if hourly >= hour || daily >= day {
		return 0, errors.New("birthday send rate limit reached")
	}
	for _, s := range kept {
		if now.Sub(s.at) < interval {
			return 0, errors.New("birthday send minimum interval not elapsed")
		}
	}
	h.birthdayNext++
	h.birthdaySlots = append(h.birthdaySlots, birthdaySlot{h.birthdayNext, now, jid})
	return h.birthdayNext, nil
}
func (h *handlers) refundBirthday(id uint64) {
	h.birthdayMu.Lock()
	defer h.birthdayMu.Unlock()
	for i, s := range h.birthdaySlots {
		if s.id == id {
			h.birthdaySlots = append(h.birthdaySlots[:i], h.birthdaySlots[i+1:]...)
			return
		}
	}
}
