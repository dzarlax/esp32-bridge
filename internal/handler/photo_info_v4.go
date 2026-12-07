package handler

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"time"

	"esp32-bridge/internal/photoframe"
)

// Info context v4: the display draws the photo-mode info block itself, so the
// Bridge sends data instead of rasters. Selection, hold and expiry rules are the
// ones of the v3 scene (refreshOverlay).
type infoWeather struct {
	Temp      int    `json:"temp"`
	Code      int    `json:"code"`
	IsDay     bool   `json:"is_day"`
	Condition string `json:"condition"`
	Min       *int   `json:"min,omitempty"`
	Max       *int   `json:"max,omitempty"`
	ExpiresAt int64  `json:"expires_at"`
}
type infoEvent struct {
	Title     string `json:"title"`
	Start     int64  `json:"start"`
	End       int64  `json:"end"`
	Partial   bool   `json:"partial"`
	ExpiresAt int64  `json:"expires_at"`
}
type infoContext struct {
	Version    int          `json:"version"`
	Revision   string       `json:"revision"`
	ServerTime int64        `json:"server_time"`
	Clock      overlayClock `json:"clock"`
	Weather    *infoWeather `json:"weather"`
	Event      *infoEvent   `json:"event"`
}

// Display text limits; the firmware rejects longer values.
const (
	infoTitleBytes     = 120
	infoConditionBytes = 32
)

func roundTemp(v float64) int { return int(math.Round(v)) }

func (h *Handler) PhotoContextV4(w http.ResponseWriter, r *http.Request) {
	if !h.overlayAuth(w, r) {
		return
	}
	if h.overlay == nil {
		http.NotFound(w, r)
		return
	}
	s := h.overlay
	select {
	case s.gate <- struct{}{}:
		defer func() { <-s.gate }()
	case <-r.Context().Done():
		return
	}
	device := r.Header.Get("X-Device-ID")
	if s.boundDevice != "" && s.boundDevice != device {
		http.NotFound(w, r)
		return
	}
	s.boundDevice = device
	h.refreshOverlay(r, s)
	if r.Context().Err() != nil {
		return
	}
	now := time.Now()
	result := infoContext{
		Version:    4,
		ServerTime: now.Unix(),
		Clock:      overlayClock{enabled(s.photos.ShowClock), s.screen.Locale, s.screen.Timezone, s.screen.ClockFormat},
	}
	if s.weatherEnabled && enabled(s.photos.ShowWeather) && s.weatherData != nil && s.weatherExpiry.After(now) {
		d := s.weatherData
		wx := &infoWeather{
			Temp:      roundTemp(d.Temp),
			Code:      d.WeatherCode,
			IsDay:     d.IsDay,
			Condition: photoframe.DisplayText(weatherDescription(d.WeatherCode, d.IsDay, s.screen.Locale), infoConditionBytes),
			ExpiresAt: s.weatherExpiry.Unix(),
		}
		if len(d.Daily) > 0 {
			lo, hi := roundTemp(d.Daily[0].TempMin), roundTemp(d.Daily[0].TempMax)
			wx.Min, wx.Max = &lo, &hi
		}
		result.Weather = wx
	}
	if s.calendarEnabled && enabled(s.photos.ShowEvent) && s.eventData != nil && s.eventExpiry.After(now) {
		e := s.eventData
		if title := photoframe.DisplayText(e.title, infoTitleBytes); title != "" {
			result.Event = &infoEvent{Title: title, Start: e.start.Unix(), End: e.end.Unix(), Partial: e.partial, ExpiresAt: s.eventExpiry.Unix()}
		}
	}
	rev, _ := json.Marshal(struct {
		Clock   overlayClock
		Weather *infoWeather
		Event   *infoEvent
	}{result.Clock, result.Weather, result.Event})
	sum := sha256.Sum256(rev)
	result.Revision = hex.EncodeToString(sum[:])
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
