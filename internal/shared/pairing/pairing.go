// Package pairing holds the pairing requests a peer polls until the
// operator approves or denies them. Nothing outlives the process.
package pairing

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"maps"
	"net"
	"slices"
	"sync"
	"time"
)

const (
	pendingTTL = 5 * time.Minute
	// MaxPending caps the waiting requests; the endpoint is unauthenticated.
	MaxPending = 16
	// MaxPendingFrom caps those of one source but loopback, so one host
	// cannot take every place; the apps beside monbooru share loopback.
	MaxPendingFrom = 4
)

type State string

const (
	Pending  State = "pending"
	Approved State = "approved"
	Denied   State = "denied"
	Removed  State = "removed"
)

// Nothing is issued until the claim, so an approval the peer never
// collects mints no token.
type Request struct {
	ID  string
	App string
	// Label tells apart two peers of one app, such as two workers.
	Label     string
	Source    string
	Scopes    []string
	State     State
	Claimed   bool
	CreatedAt time.Time
}

func (r *Request) request() *Request { return r }

func (r Request) ExpiresAt() time.Time { return r.CreatedAt.Add(pendingTTL) }

type requestPtr[T any] interface {
	*T
	request() *Request
}

// T is a Request, or a struct embedding one.
type Store[T any, P requestPtr[T]] struct {
	mu sync.Mutex
	m  map[string]P
}

func NewStore[T any, P requestPtr[T]]() *Store[T, P] {
	return &Store[T, P]{m: map[string]P{}}
}

func pairID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Store[T, P]) sweepLocked() {
	cutoff := time.Now().Add(-pendingTTL)
	maps.DeleteFunc(s.m, func(_ string, p P) bool {
		return p.request().CreatedAt.Before(cutoff)
	})
}

// With all false, only the ones under label.
func (s *Store[T, P]) dropPendingLocked(app, label string, all bool) {
	maps.DeleteFunc(s.m, func(_ string, p P) bool {
		r := p.request()
		return r.State == Pending && r.App == app && (all || r.Label == label)
	})
}

// A second request from the same app and label replaces its pending one,
// under a new id: one noisy peer would otherwise fill the cap for the TTL,
// and two rows would approve into two tokens under one name.
func (s *Store[T, P]) Create(req T) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()
	p := P(&req)
	r := p.request()
	s.dropPendingLocked(r.App, r.Label, false)
	pending, from := 0, 0
	capped := r.Source != "" && !isLoopback(r.Source)
	for _, q := range s.m {
		if q := q.request(); q.State == Pending {
			pending++
			if capped && q.Source == r.Source {
				from++
			}
		}
	}
	if pending >= MaxPending || from >= MaxPendingFrom {
		return "", false
	}
	r.ID, r.State, r.CreatedAt = pairID(), Pending, time.Now()
	s.m[r.ID] = p
	return r.ID, true
}

func isLoopback(source string) bool {
	ip := net.ParseIP(source)
	return ip != nil && ip.IsLoopback()
}

func (s *Store[T, P]) DropPending(app string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropPendingLocked(app, "", true)
}

// In the order they arrived, so a card stays where it was between polls.
func (s *Store[T, P]) ListPending() []T {
	return s.list(func(r *Request) bool { return r.State == Pending })
}

func (s *Store[T, P]) list(keep func(*Request) bool) []T {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()
	var ps []P
	for _, p := range s.m {
		if keep(p.request()) {
			ps = append(ps, p)
		}
	}
	slices.SortFunc(ps, func(a, b P) int {
		return cmp.Or(a.request().CreatedAt.Compare(b.request().CreatedAt), cmp.Compare(a.request().ID, b.request().ID))
	})
	out := make([]T, len(ps))
	for i, p := range ps {
		out[i] = *p
	}
	return out
}

func (s *Store[T, P]) ListApproved() []T {
	return s.list(func(r *Request) bool { return r.State == Approved && !r.Claimed })
}

func (s *Store[T, P]) Get(id string) (T, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.m[id]; ok {
		return *p, true
	}
	var zero T
	return zero, false
}

// SetState moves a pending request only, so a decision is final.
func (s *Store[T, P]) SetState(id string, st State) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.m[id]
	if !ok || p.request().State != Pending {
		return false
	}
	p.request().State = st
	return true
}

// Claim wins once per approval, so two polls cannot both collect a token.
func (s *Store[T, P]) Claim(id string) (T, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.m[id]
	if !ok || p.request().State != Approved || p.request().Claimed {
		var zero T
		return zero, false
	}
	p.request().Claimed = true
	return *p, true
}

// Unclaim lets a later poll retry a claim whose token could not be minted.
func (s *Store[T, P]) Unclaim(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.m[id]; ok {
		p.request().Claimed = false
	}
}

func (s *Store[T, P]) Remove(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, id)
}

// Embedding it lets an app's own offer body pass to DecodeOffer.
type RequestBody struct {
	App             string   `json:"app"`
	Label           string   `json:"label,omitempty"`
	URL             string   `json:"url,omitempty"`
	RequestedScopes []string `json:"requested_scopes"`
	PeerToken       string   `json:"peer_token,omitempty"`
	Version         string   `json:"version,omitempty"`
}

type Accepted struct {
	RequestID string `json:"request_id"`
	Status    State  `json:"status"`
}

type StatusBody struct {
	Status State  `json:"status"`
	Token  string `json:"token,omitempty"`
}
