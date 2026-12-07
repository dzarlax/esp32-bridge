package photoframe

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"io"
	"testing"
)

// shapeSource serves solid PNGs; each asset ID picks its size and colour.
type shapeSource struct {
	assets []Asset
	opens  map[string]int
	focus  map[string]*FocusBox
}

var shapeSpecs = map[string]struct {
	w, h int
	c    color.RGBA
}{
	"p-red":   {300, 450, color.RGBA{255, 0, 0, 255}},
	"p-blue":  {300, 450, color.RGBA{0, 0, 255, 255}},
	"p-green": {300, 400, color.RGBA{0, 255, 0, 255}},
	"l-white": {600, 400, color.RGBA{255, 255, 255, 255}},
	"tall":    {100, 400, color.RGBA{255, 255, 0, 255}},
}

func (s *shapeSource) List(context.Context) ([]Asset, error) { return s.assets, nil }
func (s *shapeSource) Open(ctx context.Context, a Asset) (io.ReadCloser, error) {
	if s.opens != nil {
		s.opens[a.ID]++
	}
	spec := shapeSpecs[a.ID]
	img := image.NewRGBA(image.Rect(0, 0, spec.w, spec.h))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = spec.c.R, spec.c.G, spec.c.B, 255
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(b.Bytes())), nil
}
func (s *shapeSource) Focus(_ context.Context, a Asset) (*FocusBox, bool) {
	f, ok := s.focus[a.ID]
	return f, ok
}

func pixel(data []byte, x, y int) uint16 { return binary.LittleEndian.Uint16(data[(y*Width+x)*2:]) }

func frames(t *testing.T, s *Service) [][]byte {
	t.Helper()
	var out [][]byte
	for _, f := range s.Manifest().Frames {
		data, release, ok := s.Borrow(f.ID)
		if !ok {
			t.Fatal("frame not borrowable")
		}
		out = append(out, append([]byte{}, data...))
		release()
	}
	return out
}

func TestConsecutivePortraitsShareOneFrame(t *testing.T) {
	src := &shapeSource{assets: []Asset{{ID: "p-red", Revision: "1"}, {ID: "p-blue", Revision: "1"}, {ID: "l-white", Revision: "1"}, {ID: "p-green", Revision: "1"}, {ID: "tall", Revision: "1"}}, opens: map[string]int{}}
	s := New(true, src, 300, 60, 900, 32)
	s.Configure(RenderOptions{Layout: "adaptive", CropLimitPercent: 10}, "sequential")
	s.refresh(context.Background())
	got := frames(t, s)
	// red+blue pair, white landscape, green alone (next is too tall to pair), tall alone.
	if len(got) != 4 {
		t.Fatalf("frames = %d, want 4", len(got))
	}
	pair := got[0]
	if pixel(pair, 100, 300) != 0xf800 || pixel(pair, Width-100, 300) != 0x001f {
		t.Fatal("pair halves are not left red, right blue")
	}
	if pixel(pair, Width/2, 300) == 0xf800 || pixel(pair, Width/2, 300) == 0x001f {
		t.Fatal("pair has no gap between the photos")
	}
	if pixel(got[1], Width/2, 300) != 0xffff {
		t.Fatal("landscape frame missing")
	}
	alone := got[2]
	if pixel(alone, Width/2, 300) != 0x07e0 || pixel(alone, 5, 300) == 0x07e0 {
		t.Fatal("single portrait is not centred over a darker fill")
	}
	// Probing a partner must not download any preview twice in one refresh.
	for id, n := range src.opens {
		if n != 1 {
			t.Fatalf("%s opened %d times", id, n)
		}
	}
	// Removing one member of a pair drops the pair frame.
	src.assets = []Asset{{ID: "p-red", Revision: "1"}, {ID: "l-white", Revision: "1"}, {ID: "p-green", Revision: "1"}, {ID: "tall", Revision: "1"}}
	s.refresh(context.Background())
	for _, f := range frames(t, s) {
		if pixel(f, Width-100, 300) == 0x001f {
			t.Fatal("pair with a removed photo is still published")
		}
	}
}

func TestCoverLayoutNeverPairs(t *testing.T) {
	src := &shapeSource{assets: []Asset{{ID: "p-red", Revision: "1"}, {ID: "p-blue", Revision: "1"}}}
	s := New(true, src, 300, 60, 900, 32)
	s.Configure(RenderOptions{Layout: "cover", CropLimitPercent: 10}, "sequential")
	s.refresh(context.Background())
	if got := frames(t, s); len(got) != 2 || pixel(got[0], 100, 300) != pixel(got[0], Width-100, 300) {
		t.Fatal("cover layout paired portraits")
	}
}

func TestCoverCropFollowsFocus(t *testing.T) {
	// 100x400 → 1024x600 keeps a 100x59 band; focus near the bottom moves it down.
	if r := coverCrop(100, 400, Width, Height, nil); r.Min.Y != 171 {
		t.Fatalf("centred crop starts at %d", r.Min.Y)
	}
	r := coverCrop(100, 400, Width, Height, &FocusBox{0.4, 0.85, 0.6, 0.95})
	if r.Min.Y < 330 || r.Max.Y > 400 || r.Max.Y < 380 {
		t.Fatalf("focus crop %v does not cover the face band", r)
	}
	if r := coverCrop(100, 400, Width, Height, &FocusBox{0.4, 0.98, 0.6, 1.2}); r.Min.Y != 171 {
		t.Fatal("invalid focus box was used")
	}
}
