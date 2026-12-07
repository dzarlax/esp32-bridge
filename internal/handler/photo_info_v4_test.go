package handler

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"esp32-bridge/internal/model"
	"esp32-bridge/internal/settings"
)

func infoRequest(h *Handler, device string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", "/api/photo-frame/v4/context", nil)
	r.Header.Set("X-API-Key", "secret")
	r.Header.Set("X-Device-ID", device)
	w := httptest.NewRecorder()
	h.PhotoContextV4(w, r)
	return w
}

func TestInfoContextCarriesDataNotRasters(t *testing.T) {
	h := New(nil, "secret", "", "", nil, nil, nil)
	h.SetPhotoOverlaySettings(settings.Screen{Locale: "ru", Timezone: "Europe/Belgrade", ClockFormat: "24h"}, settings.Photos{}, true, true)
	now := time.Now()
	s := h.overlay
	s.weatherData = &model.WeatherData{Temp: 3.6, IsDay: true, WeatherCode: 3, Daily: []model.WeatherDaily{{TempMin: -1.4, TempMax: 6.5}}}
	s.weatherExpiry = now.Add(10 * time.Minute)
	s.lastWeather = now
	s.eventData = &photoEvent{title: "Тренировка «Göreme» – " + strings.Repeat("x", 200), start: now.Add(50 * time.Minute), end: now.Add(2 * time.Hour), partial: true}
	s.eventExpiry = now.Add(5 * time.Minute)
	s.lastCalendar = now
	device := strings.Repeat("b", 32)
	w := infoRequest(h, device)
	var c infoContext
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &c) != nil || c.Version != 4 || len(c.Revision) != 64 {
		t.Fatalf("bad context %d %s", w.Code, w.Body.String())
	}
	if c.Clock.Locale != "ru" || !c.Clock.Enabled || c.Clock.Timezone != "Europe/Belgrade" {
		t.Fatal(c.Clock)
	}
	if c.Weather == nil || c.Weather.Temp != 4 || c.Weather.Code != 3 || c.Weather.Condition != "Облачно" || c.Weather.Min == nil || *c.Weather.Min != -1 || *c.Weather.Max != 7 || c.Weather.ExpiresAt != s.weatherExpiry.Unix() {
		t.Fatalf("weather %+v", c.Weather)
	}
	e := c.Event
	if e == nil || !e.Partial || e.Start != s.eventData.start.Unix() || e.ExpiresAt != s.eventExpiry.Unix() || len(e.Title) > infoTitleBytes || !strings.HasPrefix(e.Title, "Тренировка \"Goreme\" - x") {
		t.Fatalf("event %+v", e)
	}
	if strings.Contains(w.Body.String(), "render_id") || strings.Contains(w.Body.String(), "blocks") {
		t.Fatal("v4 must not reference rasters")
	}
	again := infoRequest(h, device)
	var c2 infoContext
	if json.Unmarshal(again.Body.Bytes(), &c2) != nil || c2.Revision != c.Revision {
		t.Fatal("revision is not stable")
	}
	if infoRequest(h, strings.Repeat("c", 32)).Code != 404 {
		t.Fatal("another device must not read the bound context")
	}
}

func TestInfoContextDropsExpiredAndDisabled(t *testing.T) {
	h := New(nil, "secret", "", "", nil, nil, nil)
	off := false
	h.SetPhotoOverlaySettings(settings.Screen{Locale: "en", Timezone: "UTC", ClockFormat: "12h"}, settings.Photos{ShowEvent: &off}, true, true)
	now := time.Now()
	s := h.overlay
	s.weatherData = &model.WeatherData{Temp: 20}
	s.weatherExpiry = now.Add(-time.Second)
	s.lastWeather = now
	s.eventData = &photoEvent{title: "Hidden", start: now.Add(time.Hour), end: now.Add(2 * time.Hour)}
	s.eventExpiry = now.Add(time.Minute)
	s.lastCalendar = now
	w := infoRequest(h, strings.Repeat("d", 32))
	var c infoContext
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &c) != nil || c.Weather != nil || c.Event != nil {
		t.Fatalf("expired weather or disabled event leaked: %s", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"weather":null`) || !strings.Contains(w.Body.String(), `"event":null`) {
		t.Fatal("missing data must be explicit null")
	}
	r := httptest.NewRequest("GET", "/api/photo-frame/v4/context", nil)
	r.Header.Set("X-Device-ID", strings.Repeat("d", 32))
	rec := httptest.NewRecorder()
	h.PhotoContextV4(rec, r)
	if rec.Code != 401 {
		t.Fatal("unauthenticated request", rec.Code)
	}
}
