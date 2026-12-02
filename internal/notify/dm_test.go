package notify

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/fmflurry/whatsapp-mcp/internal/wa"
	"github.com/fmflurry/whatsapp-mcp/internal/wa/watest"
)

func newDMNotifier(t *testing.T, cfg string, recent func(context.Context, []string, time.Time) (bool, error), pn map[string]string) (*Notifier, *watest.ManualClock, chan Payload) {
	t.Helper()
	received := make(chan Payload, 10)
	listener := watest.NewListener()
	srv := &httptest.Server{Listener: listener, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p Payload
		_ = jsonDecode(r.Body, &p)
		received <- p
		w.WriteHeader(200)
	})}}
	srv.Start()
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	path := filepath.Join(dir, "webhook.json")
	writeConfig(t, path, cfg)
	clock := watest.NewManualClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	n, err := New(ctx, Options{ConfigPath: path, DataDir: dir, Clock: clock, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), RecentOutgoing: recent,
		Resolve: func(context.Context, wa.Message) Details { return Details{ChatName: "C", PN: pn} }})
	if err != nil {
		t.Fatal(err)
	}
	n.http.Transport = &http.Transport{DialContext: listener.DialContext}
	t.Cleanup(n.Close)
	eventually(t, func() bool { return clock.Timers() > 0 })
	return n, clock, received
}

const dmCfg = `{"enabled":true,"url":"http://127.0.0.1:8765/wake","authorization_header":"Bearer test","debounce_seconds":1,"allowed_senders":["573133992340"],"allowed_groups":["120363045333415172@g.us"],"dm_recent_outgoing_days":7,"dm_allowlist_seed":["573132691976"]}`

func dm(clock *watest.ManualClock, id, jid string) wa.Message {
	return wa.Message{ID: id, ChatJID: jid, SenderJID: jid, Timestamp: clock.Now(), Text: "hola"}
}

func TestDirectRecentOutgoingRule(t *testing.T) {
	var gotSince time.Time
	var gotJIDs []string
	recentOK := map[string]bool{"573136312992@s.whatsapp.net": true}
	n, clock, received := newDMNotifier(t, dmCfg, func(_ context.Context, jids []string, since time.Time) (bool, error) {
		gotSince, gotJIDs = since, jids
		for _, j := range jids {
			if recentOK[j] {
				return true, nil
			}
		}
		return false, nil
	}, map[string]string{"999@lid": "573136312992@s.whatsapp.net"})

	// stranger: no outgoing in 7 days -> ignored
	n.Submit(dm(clock, "a", "573000000001@s.whatsapp.net"))
	eventually(t, func() bool { return n.Status().Ignored["sender_not_allowed"] == 1 })
	if want := clock.Now().Add(-7 * 24 * time.Hour); !gotSince.Equal(want) {
		t.Fatalf("since %v want %v", gotSince, want)
	}
	// recent outgoing (PN chat) -> delivered, reason recent_outgoing
	n.Submit(dm(clock, "b", "573136312992@s.whatsapp.net"))
	eventually(t, func() bool { return n.Status().PendingChats == 1 })
	clock.Advance(time.Second)
	eventually(t, func() bool { return n.Status().Sent == 1 })
	p := <-received
	if p.IsGroup || p.DMReason != "recent_outgoing" || p.ChatJID != "573136312992@s.whatsapp.net" {
		t.Fatalf("payload %+v", p)
	}
	// LID chat resolves to PN for the outgoing lookup
	n.Submit(dm(clock, "c", "999@lid"))
	eventually(t, func() bool { return n.Status().PendingChats == 1 })
	found := false
	for _, j := range gotJIDs {
		found = found || j == "573136312992@s.whatsapp.net"
	}
	if !found {
		t.Fatalf("lookup jids %v", gotJIDs)
	}
	clock.Advance(time.Second)
	eventually(t, func() bool { return n.Status().Sent == 2 })
	<-received
	// from_me still ignored; unknown group still ignored
	m := dm(clock, "d", "573136312992@s.whatsapp.net")
	m.FromMe = true
	n.Submit(m)
	eventually(t, func() bool { return n.Status().Ignored["from_me"] == 1 })
	n.Submit(dm(clock, "e", "1@g.us"))
	eventually(t, func() bool { return n.Status().Ignored["group_not_allowed"] == 1 })
}

func TestDirectAllowlistSeedAndRuntimeEdit(t *testing.T) {
	n, clock, received := newDMNotifier(t, dmCfg, func(context.Context, []string, time.Time) (bool, error) { return false, nil }, nil)
	if st := n.Allowlist().State(); len(st.Phones) != 1 || st.Phones[0] != "573132691976" {
		t.Fatalf("seed %+v", st)
	}
	n.Submit(dm(clock, "a", "573132691976@s.whatsapp.net"))
	eventually(t, func() bool { return n.Status().PendingChats == 1 })
	clock.Advance(time.Second)
	eventually(t, func() bool { return n.Status().Sent == 1 })
	if p := <-received; p.DMReason != "allowlist" {
		t.Fatalf("payload %+v", p)
	}
	// live edit without restart
	n.Submit(dm(clock, "b", "573126909135@s.whatsapp.net"))
	eventually(t, func() bool { return n.Status().Ignored["sender_not_allowed"] == 1 })
	if _, err := n.Allowlist().Patch([]string{"+57 312 690 9135"}, []string{"573132691976"}); err != nil {
		t.Fatal(err)
	}
	n.Submit(dm(clock, "c", "573126909135@s.whatsapp.net"))
	eventually(t, func() bool { return n.Status().PendingChats == 1 })
	n.Submit(dm(clock, "d", "573132691976@s.whatsapp.net"))
	eventually(t, func() bool { return n.Status().Ignored["sender_not_allowed"] == 2 })
	// persisted: reload from disk; seed must not resurrect removed phone
	a, err := NewAllowlist(n.allow.path, []string{"573132691976"})
	if err != nil {
		t.Fatal(err)
	}
	if st := a.State(); len(st.Phones) != 1 || st.Phones[0] != "573126909135" {
		t.Fatalf("persisted %+v", st)
	}
	if _, err := a.Replace([]string{"abc"}); err == nil {
		t.Fatal("invalid phone accepted")
	}
}

func TestDirectRulesDisabledByDefault(t *testing.T) {
	cfg := `{"enabled":true,"url":"http://127.0.0.1:8765/wake","authorization_header":"Bearer test","debounce_seconds":1,"allowed_senders":["573133992340"]}`
	n, clock, _ := newDMNotifier(t, cfg, func(context.Context, []string, time.Time) (bool, error) { return true, nil }, nil)
	n.Submit(dm(clock, "a", "573000000001@s.whatsapp.net"))
	eventually(t, func() bool { return n.Status().Ignored["sender_not_allowed"] == 1 })
}

func jsonDecode(r io.Reader, v any) error { return json.NewDecoder(r).Decode(v) }
