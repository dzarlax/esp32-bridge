package notice

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

const (
	pubToken = "publisher-token-0123456789abcdef"
	devKey   = "device-api-key"
)

type fixture struct {
	t   *testing.T
	s   *Store
	mux *http.ServeMux
	now time.Time
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{t: t, now: time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)}
	f.s = New([]string{pubToken, ""}, devKey)
	f.s.now = func() time.Time { return f.now }
	f.mux = http.NewServeMux()
	f.s.Register(f.mux)
	return f
}

func (f *fixture) publish(body string, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/notice/v1/publish", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+pubToken)
	req.Header.Set("Content-Type", "application/json")
	for _, m := range mutate {
		m(req)
	}
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	return rec
}

func (f *fixture) current() DisplayResponse {
	req := httptest.NewRequest(http.MethodGet, "/api/notice/v1/current", nil)
	req.Header.Set("X-API-Key", devKey)
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	if rec.Code != 200 {
		f.t.Fatalf("current: %d", rec.Code)
	}
	var out DisplayResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func active(id, urgency, title string, expires time.Time) string {
	b, _ := json.Marshal(map[string]any{"v": 1, "type": "notice", "notice_id": id, "urgency": urgency, "title": title, "body": "Room 4",
		"created_at": "2026-12-07T09:00:00Z", "expires_at": expires.Format(time.RFC3339), "state": "active", "future_field": 7})
	return string(b)
}

func cleared(id string) string {
	return `{"v":1,"type":"notice","notice_id":"` + id + `","state":"cleared"}`
}

func TestPublishShowClearExpire(t *testing.T) {
	f := newFixture(t)
	f.current() // display online
	exp := f.now.Add(30 * time.Minute)
	if r := f.publish(active("42", "urgent", "Meeting in 10 minutes", exp)); r.Code != 204 {
		t.Fatalf("publish %d", r.Code)
	}
	got := f.current().Notices
	if len(got) != 1 || got[0].NoticeID != "42" || got[0].Title != "Meeting in 10 minutes" || got[0].Body != "Room 4" || got[0].ExpiresInMS != 30*60*1000 {
		t.Fatalf("unexpected %+v", got)
	}
	rev := got[0].Rev
	// Idempotent retry: same content keeps the revision.
	f.publish(active("42", "urgent", "Meeting in 10 minutes", exp))
	if got := f.current().Notices; len(got) != 1 || got[0].Rev != rev {
		t.Fatalf("retry changed card %+v", got)
	}
	// Content change replaces in place with a new revision.
	f.publish(active("42", "urgent", "Meeting in 5 minutes", exp))
	if got := f.current().Notices; len(got) != 1 || got[0].Rev == rev || got[0].Title != "Meeting in 5 minutes" {
		t.Fatalf("update %+v", got)
	}
	if r := f.publish(cleared("42")); r.Code != 204 {
		t.Fatalf("clear %d", r.Code)
	}
	if got := f.current().Notices; len(got) != 0 {
		t.Fatalf("not cleared %+v", got)
	}
	// A late active after clear is a no-op.
	if r := f.publish(active("42", "urgent", "Meeting", exp)); r.Code != 204 || len(f.current().Notices) != 0 {
		t.Fatalf("tombstone ignored")
	}
	// Expiry drops the card without a clear.
	f.publish(active("43", "info", "Package arrived", f.now.Add(time.Minute)))
	f.now = f.now.Add(61 * time.Second)
	if got := f.current().Notices; len(got) != 0 {
		t.Fatalf("not expired %+v", got)
	}
	f.s.mu.Lock()
	n := len(f.s.cards)
	f.s.mu.Unlock()
	if n != 0 {
		t.Fatal("expired text kept in memory")
	}
}

func TestOrderingAndLimit(t *testing.T) {
	f := newFixture(t)
	f.current()
	exp := f.now.Add(time.Hour)
	mk := func(id, urg, created string) string {
		b, _ := json.Marshal(map[string]any{"v": 1, "type": "notice", "notice_id": id, "urgency": urg, "title": "t" + id, "created_at": created, "expires_at": exp.Format(time.RFC3339), "state": "active"})
		return string(b)
	}
	f.publish(mk("1", "info", "2026-12-07T09:00:00Z"))
	f.publish(mk("2", "urgent", "2026-12-07T08:00:00Z"))
	f.publish(mk("3", "normal", "2026-12-07T08:30:00Z"))
	f.publish(mk("4", "urgent", "2026-12-07T08:50:00Z"))
	f.publish(mk("5", "info", "2026-12-07T07:00:00Z"))
	got := f.current().Notices
	var ids []string
	for _, c := range got {
		ids = append(ids, c.NoticeID)
	}
	if strings.Join(ids, ",") != "4,2,3,1" {
		t.Fatalf("order %v", ids)
	}
}

func TestStatusCodes(t *testing.T) {
	f := newFixture(t)
	exp := f.now.Add(time.Hour)
	good := active("7", "normal", "Leave now", exp)
	// Display has never polled: retryable 503, not stored.
	if r := f.publish(good); r.Code != 503 {
		t.Fatalf("offline: %d", r.Code)
	}
	// Clearing and already-expired actives succeed while offline.
	if r := f.publish(cleared("99")); r.Code != 204 {
		t.Fatalf("clear unknown: %d", r.Code)
	}
	if r := f.publish(active("8", "normal", "x", f.now.Add(-time.Minute))); r.Code != 204 {
		t.Fatalf("expired active: %d", r.Code)
	}
	f.current()
	if r := f.publish(good); r.Code != 204 {
		t.Fatalf("online: %d", r.Code)
	}
	f.now = f.now.Add(DisplayWindow + time.Second)
	if r := f.publish(active("9", "normal", "y", exp)); r.Code != 503 {
		t.Fatalf("stale display: %d", r.Code)
	}
	f.current()
	cases := []struct {
		name string
		body string
		mut  func(*http.Request)
		code int
	}{
		{"no auth", good, func(r *http.Request) { r.Header.Del("Authorization") }, 401},
		{"bad auth", good, func(r *http.Request) { r.Header.Set("Authorization", "Bearer nope") }, 401},
		{"device key is not a publisher", good, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+devKey) }, 401},
		{"content type", good, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 415},
		{"too large", strings.Repeat(" ", MaxBodyBytes) + good, nil, 413},
		{"malformed", `{"v":1,`, nil, 400},
		{"unsupported v", strings.Replace(good, `"v":1`, `"v":2`, 1), nil, 400},
		{"wrong type", strings.Replace(good, `"type":"notice"`, `"type":"voice"`, 1), nil, 400},
		{"bad id", strings.Replace(good, `"notice_id":"7"`, `"notice_id":"abc"`, 1), nil, 400},
		{"numeric id", strings.Replace(good, `"notice_id":"7"`, `"notice_id":7`, 1), nil, 400},
		{"bad state", strings.Replace(good, `"state":"active"`, `"state":"gone"`, 1), nil, 400},
		{"unknown urgency", strings.Replace(good, `"urgency":"normal"`, `"urgency":"panic"`, 1), nil, 422},
		{"long title", active("7", "normal", strings.Repeat("a", MaxTitleBytes+1), exp), nil, 422},
		{"missing expiry", strings.Replace(good, `"expires_at"`, `"x_expires_at"`, 1), nil, 400},
		{"charset param ok", good, func(r *http.Request) { r.Header.Set("Content-Type", "application/json; charset=utf-8") }, 204},
	}
	for _, c := range cases {
		var mut []func(*http.Request)
		if c.mut != nil {
			mut = append(mut, c.mut)
		}
		r := f.publish(c.body, mut...)
		if r.Code != c.code {
			t.Errorf("%s: got %d want %d", c.name, r.Code, c.code)
		}
		if strings.Contains(r.Body.String(), "Leave now") {
			t.Errorf("%s: error body echoes notice text", c.name)
		}
	}
}

func TestDisabledAndDeviceAuth(t *testing.T) {
	s := New(nil, devKey)
	mux := http.NewServeMux()
	s.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/notice/v1/publish", strings.NewReader("{}")))
	if rec.Code != 404 {
		t.Fatalf("disabled publish %d", rec.Code)
	}
	f := newFixture(t)
	for _, key := range []string{"", "wrong", pubToken} {
		req := httptest.NewRequest(http.MethodGet, "/api/notice/v1/current", nil)
		if key != "" {
			req.Header.Set("X-API-Key", key)
		}
		rec := httptest.NewRecorder()
		f.mux.ServeHTTP(rec, req)
		if rec.Code != 401 {
			t.Fatalf("key %q: %d", key, rec.Code)
		}
	}
}

func TestNoTextInLogsAndEviction(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	f := newFixture(t)
	f.current()
	exp := f.now.Add(time.Hour)
	f.publish(active("1", "urgent", "Secret family plan", exp))
	for i := 2; i <= MaxActive+5; i++ {
		f.publish(active(itoa(i), "info", "Secret family plan", exp))
	}
	if strings.Contains(buf.String(), "Secret") || strings.Contains(buf.String(), "Room 4") {
		t.Fatal("notice text logged")
	}
	f.s.mu.Lock()
	n := len(f.s.cards)
	_, urgentKept := f.s.cards["1"]
	f.s.mu.Unlock()
	if n != MaxActive || !urgentKept {
		t.Fatalf("eviction: n=%d urgentKept=%v", n, urgentKept)
	}
}

func TestExpiryCap(t *testing.T) {
	f := newFixture(t)
	f.current()
	f.publish(active("5", "normal", "Far", f.now.Add(30*24*time.Hour)))
	got := f.current().Notices
	if len(got) != 1 || got[0].ExpiresInMS != MaxLifetime.Milliseconds() {
		t.Fatalf("cap %+v", got)
	}
}

func TestSweeperAndClose(t *testing.T) {
	s := New([]string{pubToken}, devKey)
	s.Start()
	s.Start()
	s.Close()
	s.Close()
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }
