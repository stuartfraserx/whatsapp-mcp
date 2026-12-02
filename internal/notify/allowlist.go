package notify

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/fmflurry/whatsapp-mcp/internal/securefile"
	"github.com/fmflurry/whatsapp-mcp/internal/wa"
)

// AllowlistFile is the persisted, runtime-editable direct-chat allowlist.
const AllowlistFile = "dm_allowlist.json"

// Allowlist is a runtime-editable set of customer phones (digits only) whose
// direct chats may wake the webhook. It is safe for concurrent use.
type Allowlist struct {
	mu        sync.RWMutex
	path      string
	phones    map[string]struct{}
	updatedAt time.Time
}

// AllowlistState is the JSON shape stored on disk and served by the API.
type AllowlistState struct {
	Phones    []string `json:"phones"`
	UpdatedAt string   `json:"updated_at,omitempty"`
}

// NewAllowlist loads path (missing file = empty list). Pass seed to create the
// file with initial phones only when it does not exist yet.
func NewAllowlist(path string, seed []string) (*Allowlist, error) {
	a := &Allowlist{path: path, phones: map[string]struct{}{}}
	b, err := securefile.Read(path, false)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if len(seed) > 0 {
			if _, err := a.Replace(seed); err != nil {
				return nil, err
			}
		}
		return a, nil
	case err != nil:
		return nil, err
	}
	var st AllowlistState
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, errors.New("invalid allowlist JSON")
	}
	for _, p := range st.Phones {
		if d, ok := wa.NormalizePhone(p); ok {
			a.phones[d] = struct{}{}
		}
	}
	a.updatedAt, _ = time.Parse(time.RFC3339, st.UpdatedAt)
	return a, nil
}

func normalizeAll(phones []string) (map[string]struct{}, error) {
	out := make(map[string]struct{}, len(phones))
	for _, p := range phones {
		d, ok := wa.NormalizePhone(p)
		if !ok {
			return nil, errors.New("invalid phone number")
		}
		out[d] = struct{}{}
	}
	return out, nil
}

// Contains reports whether digits is on the list.
func (a *Allowlist) Contains(digits string) bool {
	if a == nil {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	_, ok := a.phones[digits]
	return ok
}

// State returns a sorted snapshot.
func (a *Allowlist) State() AllowlistState {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.stateLocked()
}

func (a *Allowlist) stateLocked() AllowlistState {
	st := AllowlistState{Phones: make([]string, 0, len(a.phones))}
	for p := range a.phones {
		st.Phones = append(st.Phones, p)
	}
	sort.Strings(st.Phones)
	if !a.updatedAt.IsZero() {
		st.UpdatedAt = a.updatedAt.UTC().Format(time.RFC3339)
	}
	return st
}

// Replace sets the whole list atomically.
func (a *Allowlist) Replace(phones []string) (AllowlistState, error) {
	set, err := normalizeAll(phones)
	if err != nil {
		return AllowlistState{}, err
	}
	return a.commit(func(map[string]struct{}) map[string]struct{} { return set })
}

// Patch adds and removes phones atomically.
func (a *Allowlist) Patch(add, remove []string) (AllowlistState, error) {
	adds, err := normalizeAll(add)
	if err != nil {
		return AllowlistState{}, err
	}
	rems, err := normalizeAll(remove)
	if err != nil {
		return AllowlistState{}, err
	}
	return a.commit(func(cur map[string]struct{}) map[string]struct{} {
		next := make(map[string]struct{}, len(cur)+len(adds))
		for p := range cur {
			next[p] = struct{}{}
		}
		for p := range adds {
			next[p] = struct{}{}
		}
		for p := range rems {
			delete(next, p)
		}
		return next
	})
}

func (a *Allowlist) commit(f func(map[string]struct{}) map[string]struct{}) (AllowlistState, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	next := f(a.phones)
	prevPhones, prevAt := a.phones, a.updatedAt
	a.phones, a.updatedAt = next, time.Now()
	st := a.stateLocked()
	b, _ := json.MarshalIndent(st, "", "  ")
	if err := writeAtomic(a.path, b); err != nil {
		a.phones, a.updatedAt = prevPhones, prevAt
		return AllowlistState{}, errors.New("could not persist allowlist")
	}
	return st, nil
}

func writeAtomic(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".dm_allowlist.*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
