// Package notice implements the voice-gateway notice display protocol v1:
// POST /api/notice/v1/publish (gateway -> Bridge) and the display-facing
// GET /api/notice/v1/current (HomeDash polls it).
//
// Notice text describes the family's calendar and plans. It is kept in memory
// only, dropped at expiry and never logged or echoed in error bodies.
package notice

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	MaxBodyBytes  = 4096
	MaxTitleBytes = 200
	MaxBodyText   = 1000
	maxIDBytes    = 20
	// MaxActive bounds memory; the least important card is evicted first.
	MaxActive = 32
	// MaxDisplayed is how many cards the display receives per poll.
	MaxDisplayed  = 4
	maxTombstones = 1024
	// MaxLifetime caps expires_at so a bad timestamp cannot pin text in memory.
	MaxLifetime = 48 * time.Hour
	// tombstoneMin is how long a clear is remembered at least (protocol: 24 h).
	tombstoneMin = 24 * time.Hour
	// DisplayWindow: a display that has not polled within this window counts as
	// offline, and active notices are answered with 503 so the gateway retries.
	DisplayWindow = 60 * time.Second
	sweepEvery    = 15 * time.Second
)

// Card is one active notice as the Bridge holds it.
type Card struct {
	ID        string
	Rev       uint64 // bumps when content changes; lets the display re-show a dismissed id
	Urgency   string
	Title     string
	Body      string
	Truncated bool
	CreatedAt time.Time
	ExpiresAt time.Time
	received  time.Time
}

// Store holds active notices and clear tombstones.
type Store struct {
	tokens []string
	apiKey string
	now    func() time.Time

	mu         sync.Mutex
	cards      map[string]*Card
	tombstones map[string]time.Time
	rev        uint64
	lastPoll   time.Time
	stop       chan struct{}
	closed     bool
}

// New creates a store. publisherTokens authenticate the gateway (empty entries
// are ignored); deviceKey authenticates displays (the Bridge API_KEY). With no
// publisher token both endpoints answer 404, like an older Bridge.
func New(publisherTokens []string, deviceKey string) *Store {
	var tokens []string
	for _, t := range publisherTokens {
		// The display key must never double as a publisher credential.
		if t != "" && t != deviceKey {
			tokens = append(tokens, t)
		}
	}
	return &Store{tokens: tokens, apiKey: deviceKey, now: time.Now, cards: map[string]*Card{}, tombstones: map[string]time.Time{}}
}

// Enabled reports whether the publish endpoint accepts requests.
func (s *Store) Enabled() bool { return len(s.tokens) > 0 && s.apiKey != "" }

// Start runs the expiry sweeper until Close.
func (s *Store) Start() {
	s.mu.Lock()
	if s.stop != nil || s.closed {
		s.mu.Unlock()
		return
	}
	s.stop = make(chan struct{})
	stop := s.stop
	s.mu.Unlock()
	go func() {
		t := time.NewTicker(sweepEvery)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				s.mu.Lock()
				s.pruneLocked(s.now())
				s.mu.Unlock()
			case <-stop:
				return
			}
		}
	}()
}

// Close stops the sweeper and drops all notice text.
func (s *Store) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	if s.stop != nil {
		close(s.stop)
	}
	s.cards = map[string]*Card{}
	s.tombstones = map[string]time.Time{}
}

func (s *Store) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/notice/v1/publish", s.handlePublish)
	mux.HandleFunc("GET /api/notice/v1/current", s.handleCurrent)
}

type request struct {
	V         *int    `json:"v"`
	Type      *string `json:"type"`
	NoticeID  *string `json:"notice_id"`
	State     *string `json:"state"`
	Urgency   *string `json:"urgency"`
	Title     *string `json:"title"`
	Body      *string `json:"body"`
	Truncated *bool   `json:"truncated"`
	CreatedAt *string `json:"created_at"`
	ExpiresAt *string `json:"expires_at"`
}

// status codes are chosen per the protocol: 4xx (except 408/429) is permanent.
type reject struct {
	code int
	msg  string
}

func (r reject) Error() string { return r.msg }

func fail(w http.ResponseWriter, code int, msg string) {
	// Error bodies are fixed strings: never echo notice text.
	http.Error(w, msg, code)
}

func (s *Store) authorizePublisher(r *http.Request) bool {
	const prefix = "Bearer "
	v := r.Header.Get("Authorization")
	if len(r.Header.Values("Authorization")) != 1 || !strings.HasPrefix(v, prefix) || len(v) == len(prefix) {
		return false
	}
	got := []byte(v[len(prefix):])
	ok := 0
	for _, t := range s.tokens {
		ok |= subtle.ConstantTimeCompare(got, []byte(t))
	}
	return ok == 1
}

func (s *Store) handlePublish(w http.ResponseWriter, r *http.Request) {
	if !s.Enabled() {
		http.NotFound(w, r)
		return
	}
	if !s.authorizePublisher(r) {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		fail(w, http.StatusUnsupportedMediaType, "content type must be application/json")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, MaxBodyBytes+1))
	if err != nil {
		fail(w, http.StatusBadRequest, "unreadable body")
		return
	}
	if len(raw) > MaxBodyBytes {
		fail(w, http.StatusRequestEntityTooLarge, "body too large")
		return
	}
	req, err := parse(raw)
	if err != nil {
		var rj reject
		if errors.As(err, &rj) {
			fail(w, rj.code, rj.msg)
		} else {
			fail(w, http.StatusBadRequest, "invalid notice")
		}
		return
	}
	code, outcome := s.apply(req)
	log.Printf("notice: id=%s state=%s outcome=%s", *req.NoticeID, *req.State, outcome)
	if code == http.StatusServiceUnavailable {
		fail(w, code, "display unavailable")
		return
	}
	w.WriteHeader(code)
}

var errBad = reject{http.StatusBadRequest, "invalid notice"}

func parse(raw []byte) (request, error) {
	var req request
	if !utf8.Valid(raw) {
		return req, errBad
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	if err := dec.Decode(&req); err != nil {
		return req, errBad
	}
	if dec.More() {
		return req, errBad
	}
	if req.V == nil || *req.V != 1 {
		return req, reject{http.StatusBadRequest, "unsupported version"}
	}
	if req.Type == nil || *req.Type != "notice" || req.NoticeID == nil || req.State == nil {
		return req, errBad
	}
	id := *req.NoticeID
	if len(id) == 0 || len(id) > maxIDBytes {
		return req, errBad
	}
	if _, err := strconv.ParseInt(id, 10, 64); err != nil {
		return req, errBad
	}
	switch *req.State {
	case "cleared":
		return req, nil
	case "active":
	default:
		return req, errBad
	}
	if req.Urgency == nil || req.Title == nil || req.ExpiresAt == nil {
		return req, errBad
	}
	switch *req.Urgency {
	case "info", "normal", "urgent":
	default:
		return req, reject{http.StatusUnprocessableEntity, "unknown urgency"}
	}
	if strings.TrimSpace(*req.Title) == "" {
		return req, errBad
	}
	if len(*req.Title) > MaxTitleBytes || (req.Body != nil && len(*req.Body) > MaxBodyText) {
		return req, reject{http.StatusUnprocessableEntity, "text too long"}
	}
	if _, err := time.Parse(time.RFC3339, *req.ExpiresAt); err != nil {
		return req, errBad
	}
	if req.CreatedAt != nil && *req.CreatedAt != "" {
		if _, err := time.Parse(time.RFC3339, *req.CreatedAt); err != nil {
			return req, errBad
		}
	}
	return req, nil
}

func (s *Store) displayOnlineLocked(now time.Time) bool {
	return !s.lastPoll.IsZero() && now.Sub(s.lastPoll) <= DisplayWindow
}

func (s *Store) apply(req request) (int, string) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return http.StatusServiceUnavailable, "closed"
	}
	s.pruneLocked(now)
	id := *req.NoticeID
	if *req.State == "cleared" {
		until := now.Add(tombstoneMin)
		if c := s.cards[id]; c != nil && c.ExpiresAt.After(until) {
			until = c.ExpiresAt
		}
		_, existed := s.cards[id]
		delete(s.cards, id)
		s.addTombstoneLocked(id, until)
		if existed {
			return http.StatusNoContent, "cleared"
		}
		return http.StatusNoContent, "cleared_unknown"
	}
	expires, _ := time.Parse(time.RFC3339, *req.ExpiresAt)
	if !expires.After(now) {
		delete(s.cards, id)
		return http.StatusNoContent, "already_expired"
	}
	if until, ok := s.tombstones[id]; ok && now.Before(until) {
		return http.StatusNoContent, "ignored_cleared"
	}
	if !s.displayOnlineLocked(now) {
		return http.StatusServiceUnavailable, "display_offline"
	}
	if max := now.Add(MaxLifetime); expires.After(max) {
		expires = max
	}
	next := Card{ID: id, Urgency: *req.Urgency, Title: *req.Title, ExpiresAt: expires.UTC(), received: now}
	if req.Body != nil {
		next.Body = *req.Body
	}
	if req.Truncated != nil {
		next.Truncated = *req.Truncated
	}
	if req.CreatedAt != nil && *req.CreatedAt != "" {
		next.CreatedAt, _ = time.Parse(time.RFC3339, *req.CreatedAt)
	}
	if next.CreatedAt.IsZero() {
		next.CreatedAt = now
	}
	if old := s.cards[id]; old != nil {
		if old.Urgency == next.Urgency && old.Title == next.Title && old.Body == next.Body && old.Truncated == next.Truncated && old.ExpiresAt.Equal(next.ExpiresAt) {
			return http.StatusNoContent, "unchanged"
		}
		s.rev++
		next.Rev = s.rev
		next.received = old.received
		*old = next
		return http.StatusNoContent, "updated"
	}
	if len(s.cards) >= MaxActive {
		s.evictLocked()
	}
	s.rev++
	next.Rev = s.rev
	s.cards[id] = &next
	return http.StatusNoContent, "shown"
}

func (s *Store) addTombstoneLocked(id string, until time.Time) {
	if len(s.tombstones) >= maxTombstones {
		var oldest string
		var oldestAt time.Time
		for k, v := range s.tombstones {
			if oldest == "" || v.Before(oldestAt) {
				oldest, oldestAt = k, v
			}
		}
		delete(s.tombstones, oldest)
	}
	s.tombstones[id] = until
}

func rank(u string) int {
	switch u {
	case "urgent":
		return 2
	case "normal":
		return 1
	}
	return 0
}

// less orders cards for display: most urgent, then newest.
func less(a, b *Card) bool {
	if ra, rb := rank(a.Urgency), rank(b.Urgency); ra != rb {
		return ra > rb
	}
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.After(b.CreatedAt)
	}
	return a.Rev > b.Rev
}

func (s *Store) evictLocked() {
	var victim *Card
	for _, c := range s.cards {
		if victim == nil || less(victim, c) {
			victim = c
		}
	}
	if victim != nil {
		delete(s.cards, victim.ID)
	}
}

func (s *Store) pruneLocked(now time.Time) {
	for id, c := range s.cards {
		if !c.ExpiresAt.After(now) {
			delete(s.cards, id)
		}
	}
	for id, until := range s.tombstones {
		if !until.After(now) {
			delete(s.tombstones, id)
		}
	}
}

// DisplayCard is the display-facing representation. Expiry is relative so the
// display can enforce it with its monotonic clock even if its RTC is wrong.
type DisplayCard struct {
	NoticeID    string `json:"notice_id"`
	Rev         uint64 `json:"rev"`
	Urgency     string `json:"urgency"`
	Title       string `json:"title"`
	Body        string `json:"body,omitempty"`
	Truncated   bool   `json:"truncated,omitempty"`
	ExpiresInMS int64  `json:"expires_in_ms"`
}

type DisplayResponse struct {
	V       int           `json:"v"`
	Notices []DisplayCard `json:"notices"`
}

// Current returns the cards a display should show, best first, and records
// the poll as display liveness.
func (s *Store) Current() DisplayResponse {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastPoll = now
	s.pruneLocked(now)
	list := make([]*Card, 0, len(s.cards))
	for _, c := range s.cards {
		list = append(list, c)
	}
	sort.Slice(list, func(i, j int) bool { return less(list[i], list[j]) })
	out := DisplayResponse{V: 1, Notices: []DisplayCard{}}
	for i, c := range list {
		if i >= MaxDisplayed {
			break
		}
		ms := c.ExpiresAt.Sub(now).Milliseconds()
		if ms < 1 {
			continue
		}
		out.Notices = append(out.Notices, DisplayCard{NoticeID: c.ID, Rev: c.Rev, Urgency: c.Urgency, Title: c.Title, Body: c.Body, Truncated: c.Truncated, ExpiresInMS: ms})
	}
	return out
}

func (s *Store) handleCurrent(w http.ResponseWriter, r *http.Request) {
	if !s.Enabled() {
		http.NotFound(w, r)
		return
	}
	key := r.Header.Get("X-API-Key")
	if key == "" || len(r.Header.Values("X-API-Key")) != 1 || subtle.ConstantTimeCompare([]byte(key), []byte(s.apiKey)) != 1 {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	if r.URL.Query().Has("key") {
		http.Error(w, `{"error":"query_key_not_supported"}`, http.StatusBadRequest)
		return
	}
	resp := s.Current()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(resp)
}
