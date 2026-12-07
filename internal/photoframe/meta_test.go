package photoframe

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestDisplayTextFoldsToFontCoverage(t *testing.T) {
	for in, want := range map[string]string{
		"Göreme":              "Goreme",
		"Zarech’ye":           "Zarech'ye",
		"Vračar · Đeram":      "Vračar · Đeram",
		"Москва — «центр»":    "Москва — \"центр\"",
		"Straße  café\tÅland": "Strasse cafe Aland",
		"東京 Tokyo 🎉":          "Tokyo",
		"  ":                  "",
	} {
		if got := DisplayText(in, 64); got != want {
			t.Fatalf("DisplayText(%q) = %q, want %q", in, got, want)
		}
	}
	if got := DisplayText(strings.Repeat("ж", 10), 7); got != "жжж" {
		t.Fatalf("cut inside a rune: %q", got)
	}
}

func TestPairMetaKeepsOnlySharedFacts(t *testing.T) {
	a := Asset{Taken: "2024-08-12", Place: "Durmitor"}
	if m := pairMeta(a, Asset{Taken: "2024-08-03", Place: "Durmitor"}); m == nil || m.Taken != "2024-08-03" || m.Place != "Durmitor" {
		t.Fatalf("same month and place: %+v", m)
	}
	if m := pairMeta(a, Asset{Taken: "2024-09-01"}); m == nil || m.Taken != "" || m.Place != "Durmitor" {
		t.Fatalf("different months, one place: %+v", m)
	}
	if m := pairMeta(a, Asset{Taken: "2021-01-01", Place: "Kotor"}); m != nil {
		t.Fatalf("nothing shared: %+v", m)
	}
	if assetMeta(Asset{ID: "x"}) != nil {
		t.Fatal("empty caption must be omitted")
	}
}

func TestManifestCarriesFrameMeta(t *testing.T) {
	src := &shapeSource{assets: []Asset{
		{ID: "p-red", Revision: "1", Taken: "2024-08-12", Place: "Durmitor"},
		{ID: "p-blue", Revision: "1", Taken: "2024-08-14"},
		{ID: "l-white", Revision: "1", Taken: "2019-07-01", Place: "Kotor"},
		{ID: "tall", Revision: "1"},
	}, opens: map[string]int{}}
	s := New(true, src, 300, 60, 900, 32)
	s.Configure(RenderOptions{Layout: "adaptive", CropLimitPercent: 10}, "sequential")
	s.refresh(context.Background())
	m := s.Manifest()
	if len(m.Frames) != 3 {
		t.Fatalf("frames = %d", len(m.Frames))
	}
	if f := m.Frames[0].Meta; f == nil || f.Taken != "2024-08-12" || f.Place != "Durmitor" {
		t.Fatalf("pair meta %+v", f)
	}
	if f := m.Frames[1].Meta; f == nil || f.Taken != "2019-07-01" || f.Place != "Kotor" {
		t.Fatalf("single meta %+v", f)
	}
	raw, _ := json.Marshal(m.Frames[2])
	if m.Frames[2].Meta != nil || strings.Contains(string(raw), "meta") {
		t.Fatalf("frame without caption must omit meta: %s", raw)
	}
}

func TestImmichListReadsCaptions(t *testing.T) {
	source, _ := newTestSource(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/albums/"+testAlbumID:
			writeJSON(w, map[string]string{"id": testAlbumID})
		case r.URL.Path == "/api/search/metadata":
			var q map[string]any
			_ = json.NewDecoder(r.Body).Decode(&q)
			if q["withExif"] != true {
				t.Error("listing must ask for EXIF")
			}
			a := map[string]any{"id": testAssetID, "type": "IMAGE", "visibility": "timeline", "isArchived": false, "isTrashed": false, "isOffline": false, "checksum": "abc", "updatedAt": "2026-10-29T12:30:00Z", "isEdited": false,
				"localDateTime": "2023-12-07T18:40:00.000Z", "exifInfo": map[string]any{"city": nil, "state": "Göreme", "country": "Turkey"}}
			b := map[string]any{"id": testAssetID2, "type": "IMAGE", "visibility": "timeline", "isArchived": false, "isTrashed": false, "isOffline": false, "checksum": "def", "updatedAt": "2026-10-29T12:30:00Z", "isEdited": false,
				"localDateTime": "garbage"}
			writeJSON(w, map[string]any{"assets": map[string]any{"items": []any{a, b}, "nextCursor": nil}})
		default:
			http.NotFound(w, r)
		}
	})
	assets, err := source.List(context.Background())
	if err != nil || len(assets) != 2 {
		t.Fatal(err, assets)
	}
	if assets[0].Taken != "2023-12-07" || assets[0].Place != "Goreme" {
		t.Fatalf("caption %+v", assets[0])
	}
	if assets[1].Taken != "" || assets[1].Place != "" {
		t.Fatalf("bad metadata must be ignored, not fail: %+v", assets[1])
	}
}
