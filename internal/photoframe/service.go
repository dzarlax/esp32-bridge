package photoframe

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	mrand "math/rand/v2"
	"sort"
	"strings"
	"sync"
	"time"
)

type Asset struct {
	ID, Revision string
	// Optional caption data: local capture date (YYYY-MM-DD) and place name.
	Taken, Place string
}
type Source interface {
	List(context.Context) ([]Asset, error)
	Open(context.Context, Asset) (io.ReadCloser, error)
}

// FocusSource is optionally implemented by a Source that knows where the
// important part of a photo is (faces). A miss only means a centred crop.
type FocusSource interface {
	Focus(context.Context, Asset) (*FocusBox, bool)
}
type Frame struct {
	ID     string     `json:"id"`
	SHA256 string     `json:"sha256"`
	Meta   *FrameMeta `json:"meta,omitempty"`
}

// FrameMeta captions a frame: when (local date) and where the photo was taken.
type FrameMeta struct {
	Taken string `json:"taken,omitempty"`
	Place string `json:"place,omitempty"`
}
type Manifest struct {
	OverlayContextVersion int     `json:"overlay_context_version,omitempty"`
	SceneContextVersion   int     `json:"scene_context_version,omitempty"`
	InfoContextVersion    int     `json:"info_context_version,omitempty"`
	Version               int     `json:"version"`
	State                 string  `json:"state"`
	Generation            string  `json:"generation"`
	Idle                  int     `json:"idle_after_s"`
	Interval              int     `json:"slide_interval_s"`
	Stale                 int     `json:"max_stale_s"`
	Width                 int     `json:"width"`
	Height                int     `json:"height"`
	Format                string  `json:"pixel_format"`
	Bytes                 int     `json:"frame_bytes"`
	Frames                []Frame `json:"frames"`
}
type cached struct {
	frame     Frame
	data      []byte
	published time.Time
	pins      int
}
type Service struct {
	renderOptions     RenderOptions
	sequential        bool
	mu                sync.RWMutex
	manifest          Manifest
	cache             map[string]*cached
	limit             int
	source            Source
	enabled           bool
	transfers         chan struct{}
	byAsset           map[string]string
	lastSourceSuccess time.Time
	cycle             []Asset
	pos               int
	signature         string
	window            []string
	smallSteps        int
	shuffle           func(int, func(int, int))
	// pairs maps a window key of a portrait pair to its two asset keys.
	pairs map[string][2]string
	// shapes caches each asset's displayed size, so pairing needs no refetch.
	shapes map[string][2]int
	// prefetched holds previews read while probing a pair partner during one refresh.
	prefetched map[string][]byte
	// meta captions window entries (asset or pair key); refresh-goroutine only.
	meta map[string]*FrameMeta
}

func New(enabled bool, source Source, idle, interval, stale, limit int) *Service {
	var nonce [16]byte
	_, _ = rand.Read(nonce[:])
	state := "disabled"
	if enabled {
		state = "warming"
		if source == nil {
			state = "unavailable"
		}
	}
	return &Service{renderOptions: RenderOptions{Layout: "adaptive", CropLimitPercent: 10}, manifest: Manifest{Version: 1, State: state, Generation: hex.EncodeToString(nonce[:]), Idle: idle, Interval: interval, Stale: stale, Width: Width, Height: Height, Format: "rgb565le", Bytes: FrameBytes, Frames: []Frame{}}, cache: map[string]*cached{}, limit: limit, source: source, enabled: enabled, transfers: make(chan struct{}, 2), byAsset: map[string]string{}, shuffle: mrand.Shuffle, pairs: map[string][2]string{}, shapes: map[string][2]int{}, meta: map[string]*FrameMeta{}}
}

// Configure is called only before Run; each runtime snapshot owns its service.
func (s *Service) Configure(options RenderOptions, order string) {
	s.renderOptions = options
	if order == "sequential" {
		s.sequential = true
		s.shuffle = func(int, func(int, int)) {}
	}
}
func (s *Service) Manifest() Manifest {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.manifest
	m.Frames = append([]Frame{}, m.Frames...)
	now := time.Now()
	for _, f := range m.Frames {
		if c := s.cache[f.ID]; c != nil {
			c.published = now
		}
	}
	return m
}
func (s *Service) Enabled() bool { return s.enabled }
func (s *Service) Acquire() bool {
	select {
	case s.transfers <- struct{}{}:
		return true
	default:
		return false
	}
}
func (s *Service) Release() { <-s.transfers }

// Borrow pins a payload until the HTTP transfer has finished.
func (s *Service) Borrow(id string) ([]byte, func(), bool) {
	s.mu.Lock()
	v, ok := s.cache[id]
	if !ok || s.lastSourceSuccess.IsZero() || time.Since(s.lastSourceSuccess) >= time.Duration(s.manifest.Stale)*time.Second {
		s.mu.Unlock()
		return nil, nil, false
	}
	v.pins++
	s.mu.Unlock()
	return v.data, func() { s.mu.Lock(); v.pins--; s.mu.Unlock() }, true
}
func (s *Service) Run(ctx context.Context) {
	if !s.enabled || s.source == nil {
		return
	}
	s.refresh(ctx)
	ticker := time.NewTicker(time.Duration(s.manifest.Interval) * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.refresh(ctx)
		}
	}
}
func assetKey(a Asset) string {
	h := sha256.Sum256([]byte(a.ID + "\x00" + a.Revision))
	return hex.EncodeToString(h[:])
}
func (s *Service) refresh(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	s.prefetched = map[string][]byte{}
	defer func() { s.prefetched = nil }()
	assets, err := s.source.List(ctx)
	if err != nil {
		if errors.Is(err, ErrAccessDenied) {
			s.revokeSource()
			return
		}
		s.setState("unavailable")
		return
	}
	s.pruneSource(assets)
	if len(assets) == 0 {
		s.signature = ""
		s.window = nil
		s.cycle = nil
		s.setState("empty")
		return
	}
	// Hash the source listing without publishing source identifiers.
	keys := make([]string, 0, len(assets))
	seen := map[string]bool{}
	unique := make([]Asset, 0, len(assets))
	for _, a := range assets {
		k := assetKey(a)
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
			unique = append(unique, a)
		}
	}
	sort.Strings(keys)
	sig := strings.Join(keys, "")
	if sig != s.signature {
		s.signature = sig
		s.cycle = unique
		s.pos = 0
		s.window = nil
		s.smallSteps = 0
		s.shuffle(len(s.cycle), func(i, j int) { s.cycle[i], s.cycle[j] = s.cycle[j], s.cycle[i] })
		var nonce [16]byte
		_, _ = rand.Read(nonce[:])
		s.mu.Lock()
		s.manifest.Generation = hex.EncodeToString(nonce[:])
		s.manifest.State = "warming"
		s.manifest.Frames = []Frame{}
		s.mu.Unlock()
	}
	previousWindow := append([]string{}, s.window...)
	if len(s.window) > 0 {
		if len(s.cycle) <= 8 {
			previous := s.window[0]
			s.window = append(s.window[1:], s.window[0])
			s.smallSteps++
			if !s.sequential && s.smallSteps >= len(s.window) && len(s.window) > 1 {
				s.shuffle(len(s.window), func(i, j int) { s.window[i], s.window[j] = s.window[j], s.window[i] })
				if s.window[0] == previous {
					s.window[0], s.window[1] = s.window[1], s.window[0]
				}
				s.smallSteps = 0
			}
		} else {
			s.window = s.window[1:]
		}
	}
	target := min(8, len(s.cycle))
	attempts := 0
	for len(s.window) < target && attempts < len(s.cycle) && ctx.Err() == nil {
		if s.pos >= len(s.cycle) {
			last := assetKey(s.cycle[len(s.cycle)-1])
			s.shuffle(len(s.cycle), func(i, j int) { s.cycle[i], s.cycle[j] = s.cycle[j], s.cycle[i] })
			if !s.sequential && len(s.cycle) > 1 && assetKey(s.cycle[0]) == last {
				s.cycle[0], s.cycle[1] = s.cycle[1], s.cycle[0]
			}
			s.pos = 0
		}
		a := s.cycle[s.pos]
		k := assetKey(a)
		attempts++
		if s.inWindow(k) {
			s.pos++
			continue
		}
		if s.pos+1 < len(s.cycle) {
			b := s.cycle[s.pos+1]
			kb := assetKey(b)
			if kb != k && !s.inWindow(kb) {
				pa, err := s.pairable(ctx, a)
				if errors.Is(err, ErrAccessDenied) {
					s.revokeSource()
					return
				}
				pb := false
				if pa {
					pb, err = s.pairable(ctx, b)
					if errors.Is(err, ErrAccessDenied) {
						s.revokeSource()
						return
					}
				}
				if pa && pb {
					pk := pairKey(k, kb)
					s.mu.RLock()
					c := s.cache[s.byAsset[pk]]
					s.mu.RUnlock()
					if c == nil {
						if s.makeRoom() {
							s.window = previousWindow
							break
						}
						left, errA := s.fetch(ctx, a)
						right, errB := s.fetch(ctx, b)
						if errors.Is(errA, ErrAccessDenied) || errors.Is(errB, ErrAccessDenied) {
							s.revokeSource()
							return
						}
						if errA == nil && errB == nil {
							data, e := RenderPair(ctx, left, right, s.focus(ctx, a), s.focus(ctx, b))
							if e == nil {
								s.store(pk, data)
								c = &cached{}
							}
						}
					}
					if c != nil {
						s.pairs[pk] = [2]string{k, kb}
						s.meta[pk] = pairMeta(a, b)
						s.window = append(s.window, pk)
						s.pos += 2
						attempts++
						continue
					}
					// A failed pair falls back to rendering this photo alone.
				}
			}
		}
		s.mu.RLock()
		id := s.byAsset[k]
		c := s.cache[id]
		s.mu.RUnlock()
		if c == nil {
			if s.makeRoom() {
				s.window = previousWindow
				break
			}
			data, e := s.fetch(ctx, a)
			if e != nil {
				if errors.Is(e, ErrAccessDenied) {
					s.revokeSource()
					return
				}
				s.pos++
				continue
			}
			options := s.renderOptions
			options.Focus = s.focus(ctx, a)
			frame, e := RenderWithOptions(ctx, bytes.NewReader(data), options)
			if e != nil {
				s.pos++
				continue
			}
			s.store(k, frame)
		}
		s.meta[k] = assetMeta(a)
		s.window = append(s.window, k)
		s.pos++
	}
	if ctx.Err() != nil {
		s.setState("unavailable")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	frames := make([]Frame, 0, len(s.window))
	meta := make(map[string]*FrameMeta, len(s.window))
	for _, k := range s.window {
		if c := s.cache[s.byAsset[k]]; c != nil {
			f := c.frame
			f.Meta = s.meta[k]
			meta[k] = s.meta[k]
			frames = append(frames, f)
			c.published = time.Now()
		}
	}
	s.meta = meta
	if len(frames) == 0 {
		s.manifest.State = "unavailable"
		s.manifest.Frames = []Frame{}
		return
	}
	s.manifest.Frames = frames
	s.manifest.State = "ready"
}

func pairKey(left, right string) string {
	h := sha256.Sum256([]byte("pair\x00" + left + "\x00" + right))
	return "pair-" + hex.EncodeToString(h[:])
}

// inWindow reports whether an asset is already on screen, alone or in a pair.
func (s *Service) inWindow(k string) bool {
	for _, w := range s.window {
		if w == k {
			return true
		}
		if members, ok := s.pairs[w]; ok && (members[0] == k || members[1] == k) {
			return true
		}
	}
	return false
}

// makeRoom evicts old unpinned frames; true means the cache is still full.
func (s *Service) makeRoom() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for old, v := range s.cache {
		if len(s.cache) < s.limit {
			break
		}
		if v.pins == 0 && now.Sub(v.published) >= 120*time.Second && !frameContains(s.manifest.Frames, old) {
			delete(s.cache, old)
			for ak, aid := range s.byAsset {
				if aid == old {
					delete(s.byAsset, ak)
				}
			}
		}
	}
	return len(s.cache) >= s.limit
}

func (s *Service) store(key string, data []byte) {
	sum := sha256.Sum256(data)
	idHash := sha256.New()
	_, _ = idHash.Write([]byte("rgb565le-1024x600-v1\x00"))
	_, _ = idHash.Write(data)
	id := hex.EncodeToString(idHash.Sum(nil))
	s.mu.Lock()
	if s.cache[id] == nil {
		s.cache[id] = &cached{frame: Frame{ID: id, SHA256: hex.EncodeToString(sum[:])}, data: data}
	}
	s.byAsset[key] = id
	s.mu.Unlock()
}

// fetch reads an asset's preview, reusing one read while probing for a pair.
func (s *Service) fetch(ctx context.Context, a Asset) ([]byte, error) {
	k := assetKey(a)
	if data, ok := s.prefetched[k]; ok {
		delete(s.prefetched, k)
		return data, nil
	}
	r, err := s.source.Open(ctx, a)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return readSource(r)
}

// pairable reports whether an asset is a portrait that goes into a pair. Its
// shape is remembered; a preview read for it is kept for this refresh.
func (s *Service) pairable(ctx context.Context, a Asset) (bool, error) {
	if s.renderOptions.Layout == "cover" {
		return false, nil
	}
	k := assetKey(a)
	shape, known := s.shapes[k]
	if !known {
		data, err := s.fetch(ctx, a)
		if err != nil {
			return false, err
		}
		if s.prefetched != nil {
			s.prefetched[k] = data
		}
		w, h, err := PhotoShape(data)
		if err != nil {
			return false, nil
		}
		shape = [2]int{w, h}
		s.shapes[k] = shape
	}
	return Pairable(shape[0], shape[1], s.renderOptions), nil
}

func (s *Service) focus(ctx context.Context, a Asset) *FocusBox {
	fs, ok := s.source.(FocusSource)
	if !ok {
		return nil
	}
	box, ok := fs.Focus(ctx, a)
	if !ok {
		return nil
	}
	return box
}

// Existing transfers own their borrowed byte slice. Removing the cache entry
// revokes new requests without invalidating those slices or their release hook.
func (s *Service) pruneSource(assets []Asset) {
	allowed := make(map[string]bool, len(assets))
	for _, a := range assets {
		allowed[assetKey(a)] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastSourceSuccess = time.Now()
	retained := make(map[string]bool)
	for key, id := range s.byAsset {
		keep := allowed[key]
		if members, ok := s.pairs[key]; ok {
			keep = allowed[members[0]] && allowed[members[1]]
			if !keep {
				delete(s.pairs, key)
			}
		}
		if !keep {
			delete(s.byAsset, key)
		} else {
			retained[id] = true
		}
	}
	for key := range s.shapes {
		if !allowed[key] {
			delete(s.shapes, key)
		}
	}
	for id := range s.cache {
		if !retained[id] {
			delete(s.cache, id)
		}
	}
	frames := s.manifest.Frames[:0]
	for _, f := range s.manifest.Frames {
		if retained[f.ID] {
			frames = append(frames, f)
		}
	}
	s.manifest.Frames = frames
}

func (s *Service) revokeSource() {
	s.mu.Lock()
	s.cache = map[string]*cached{}
	s.byAsset = map[string]string{}
	s.pairs = map[string][2]string{}
	s.shapes = map[string][2]int{}
	s.lastSourceSuccess = time.Time{}
	s.manifest.State = "unavailable"
	s.manifest.Frames = []Frame{}
	s.mu.Unlock()
	s.signature = ""
	s.window = nil
}
func frameContains(fs []Frame, id string) bool {
	for _, f := range fs {
		if f.ID == id {
			return true
		}
	}
	return false
}
func contains(fs []string, id string) bool {
	for _, f := range fs {
		if f == id {
			return true
		}
	}
	return false
}
func (s *Service) setState(state string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.manifest.State = state
	s.manifest.Frames = []Frame{}
}

// FixtureSource creates synthetic pictures in memory and accepts no filesystem paths.
type FixtureSource struct{}

func (FixtureSource) List(context.Context) ([]Asset, error) {
	return []Asset{{ID: "red", Revision: "1"}, {ID: "green", Revision: "1"}, {ID: "blue", Revision: "1"}}, nil
}
func (FixtureSource) Open(ctx context.Context, a Asset) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var c color.RGBA
	switch a.ID {
	case "red":
		c = color.RGBA{255, 0, 0, 255}
	case "green":
		c = color.RGBA{0, 255, 0, 255}
	case "blue":
		c = color.RGBA{0, 0, 255, 255}
	default:
		return nil, fmt.Errorf("unknown fixture")
	}
	img := image.NewRGBA(image.Rect(0, 0, 32, 24))
	for y := 0; y < 24; y++ {
		for x := 0; x < 32; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(b.Bytes())), nil
}

// assetMeta returns a frame caption for one photo, nil when nothing is known.
func assetMeta(a Asset) *FrameMeta {
	if a.Taken == "" && a.Place == "" {
		return nil
	}
	return &FrameMeta{Taken: a.Taken, Place: a.Place}
}

// pairMeta captions a pair only with what both photos share: the date when
// both were taken in the same month (the earlier day), the place when equal
// or known for one photo only.
func pairMeta(a, b Asset) *FrameMeta {
	m := FrameMeta{}
	if len(a.Taken) == 10 && len(b.Taken) == 10 && a.Taken[:7] == b.Taken[:7] {
		m.Taken = min(a.Taken, b.Taken)
	}
	switch {
	case a.Place == b.Place, b.Place == "":
		m.Place = a.Place
	case a.Place == "":
		m.Place = b.Place
	}
	if m.Taken == "" && m.Place == "" {
		return nil
	}
	return &m
}
