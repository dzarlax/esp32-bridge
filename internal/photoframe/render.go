package photoframe

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	_ "golang.org/x/image/webp"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
)

const Width = 1024
const Height = 600
const FrameBytes = Width * Height * 2
const maxSource = 20 << 20
const maxPixels = 24_000_000

// Render decodes a bounded JPEG, PNG or WebP and emits RGB565 little endian.
var renderSlots = make(chan struct{}, 1)

type RenderOptions struct {
	Layout           string
	CropLimitPercent int
	// Focus, when set, moves a cover crop to keep this region (e.g. faces) in view.
	Focus *FocusBox
}

func Render(ctx context.Context, r io.Reader) ([]byte, error) {
	return RenderWithOptions(ctx, r, RenderOptions{Layout: "adaptive", CropLimitPercent: 10})
}

func validOptions(options RenderOptions) bool {
	return (options.Layout == "adaptive" || options.Layout == "contain" || options.Layout == "cover") &&
		options.CropLimitPercent >= 0 && options.CropLimitPercent <= 40
}

func acquireRenderSlot(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case renderSlots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func readSource(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxSource+1))
	if err != nil || len(data) > maxSource {
		return nil, errors.New("source read failed or exceeded limit")
	}
	return data, nil
}

func RenderWithOptions(ctx context.Context, r io.Reader, options RenderOptions) ([]byte, error) {
	if !validOptions(options) {
		return nil, errors.New("invalid render options")
	}
	if err := acquireRenderSlot(ctx); err != nil {
		return nil, err
	}
	defer func() { <-renderSlots }()
	data, err := readSource(r)
	if err != nil {
		return nil, err
	}
	p, ow, oh, err := decodePhoto(data)
	if err != nil {
		return nil, err
	}
	return renderComposed(ctx, p, ow, oh, options)
}

// Gap between the two photos of a portrait pair, and its colour.
const pairGap = 6

var pairGapColor = [3]uint8{0x0b, 0x0d, 0x0f}

// RenderPair places two portrait photos side by side, each cover-cropped
// (around its focus box when given) into half of the frame.
func RenderPair(ctx context.Context, left, right []byte, leftFocus, rightFocus *FocusBox) ([]byte, error) {
	if err := acquireRenderSlot(ctx); err != nil {
		return nil, err
	}
	defer func() { <-renderSlots }()
	lp, lw, lh, err := decodePhoto(left)
	if err != nil {
		return nil, err
	}
	rp, rw, rh, err := decodePhoto(right)
	if err != nil {
		return nil, err
	}
	canvas := image.NewRGBA(image.Rect(0, 0, Width, Height))
	for i := 0; i < len(canvas.Pix); i += 4 {
		canvas.Pix[i], canvas.Pix[i+1], canvas.Pix[i+2], canvas.Pix[i+3] = pairGapColor[0], pairGapColor[1], pairGapColor[2], 255
	}
	half := (Width - pairGap) / 2
	if err := drawCover(ctx, canvas, image.Rect(0, 0, half, Height), lp, lw, lh, leftFocus); err != nil {
		return nil, err
	}
	if err := drawCover(ctx, canvas, image.Rect(Width-half, 0, Width, Height), rp, rw, rh, rightFocus); err != nil {
		return nil, err
	}
	return toRGB565(ctx, canvas)
}

// PhotoShape reads only the header and EXIF orientation of an encoded photo and
// returns its displayed (oriented) size, applying the same checks as Render.
func PhotoShape(data []byte) (int, int, error) {
	_, ow, oh, _, err := checkPhoto(data)
	return ow, oh, err
}

// Pairable reports whether a photo of this displayed size goes into a portrait
// pair under these options: portrait, letterboxed alone, and not extremely tall.
func Pairable(ow, oh int, options RenderOptions) bool {
	if options.Layout == "cover" || oh <= ow || 2*ow < oh {
		return false
	}
	return !(options.Layout == "adaptive" && cropWithinPercent(ow, oh, options.CropLimitPercent))
}

func checkPhoto(data []byte) (format string, ow, oh, orient int, err error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || (format != "jpeg" && format != "png" && format != "webp") || cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxPixels {
		return "", 0, 0, 1, errors.New("unsupported image or dimensions")
	}
	if format == "jpeg" {
		if _, supported := jpegProfile(data); !supported {
			return "", 0, 0, 1, errors.New("unsupported color profile")
		}
	}
	if (format == "png" && bytes.Contains(data, []byte("iCCP"))) || (format == "webp" && webPHasProfile(data)) {
		return "", 0, 0, 1, errors.New("unsupported color profile")
	}
	orient = 1
	if format == "jpeg" {
		orient, err = orientation(data)
		if err != nil {
			return "", 0, 0, 1, err
		}
	}
	ow, oh = cfg.Width, cfg.Height
	if orient >= 5 {
		ow, oh = oh, ow
	}
	return format, ow, oh, orient, nil
}

func decodePhoto(data []byte) (orientedPhoto, int, int, error) {
	format, ow, oh, orient, err := checkPhoto(data)
	if err != nil {
		return orientedPhoto{}, 0, 0, err
	}
	// Only the two pinned libvips sRGB/Display P3 JPEG profiles are supported.
	convertP3 := false
	if format == "jpeg" {
		profile, _ := jpegProfile(data)
		convertP3 = profile == libvipsP3Hash
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return orientedPhoto{}, 0, 0, errors.New("decode failed")
	}
	sw, sh := ow, oh
	if orient >= 5 {
		sw, sh = oh, ow
	}
	return orientedPhoto{img: img, width: sw, height: sh, orientation: orient, p3: convertP3}, ow, oh, nil
}

func webPHasProfile(data []byte) bool {
	for p := 12; p+8 <= len(data); {
		n := uint64(binary.LittleEndian.Uint32(data[p+4 : p+8]))
		if string(data[p:p+4]) == "ICCP" {
			return true
		}
		end := uint64(p) + 8 + n + n%2
		if end > uint64(len(data)) {
			return false // The decoder rejects the malformed image.
		}
		p = int(end)
	}
	return false
}
func sourcePoint(o, x, y, w, h int) (int, int) {
	switch o {
	case 2:
		return w - 1 - x, y
	case 3:
		return w - 1 - x, h - 1 - y
	case 4:
		return x, h - 1 - y
	case 5:
		return y, x
	case 6:
		return y, h - 1 - x
	case 7:
		return w - 1 - y, h - 1 - x
	case 8:
		return w - 1 - y, x
	default:
		return x, y
	}
}

// orientation scans only bounded JPEG segments and validates the TIFF offsets.
func orientation(b []byte) (int, error) {
	if len(b) < 2 || b[0] != 0xff || b[1] != 0xd8 {
		return 1, errors.New("invalid JPEG")
	}
	for p := 2; p+4 <= len(b); {
		if b[p] != 0xff {
			return 1, errors.New("invalid JPEG segment")
		}
		for p < len(b) && b[p] == 0xff {
			p++
		}
		if p >= len(b) {
			break
		}
		marker := b[p]
		p++
		if marker == 0xda || marker == 0xd9 {
			break
		}
		if marker == 0x01 || marker >= 0xd0 && marker <= 0xd7 {
			continue
		}
		if p+2 > len(b) {
			return 1, errors.New("invalid JPEG segment")
		}
		n := int(binary.BigEndian.Uint16(b[p : p+2]))
		if n < 2 || p+n > len(b) {
			return 1, errors.New("invalid JPEG segment")
		}
		seg := b[p+2 : p+n]
		p += n
		if marker != 0xe1 || len(seg) < 6 || !bytes.Equal(seg[:6], []byte("Exif\x00\x00")) {
			continue
		}
		t := seg[6:]
		if len(t) < 8 {
			return 1, errors.New("invalid EXIF")
		}
		var order binary.ByteOrder
		switch string(t[:2]) {
		case "II":
			order = binary.LittleEndian
		case "MM":
			order = binary.BigEndian
		default:
			return 1, errors.New("invalid EXIF")
		}
		if order.Uint16(t[2:4]) != 42 {
			return 1, errors.New("invalid EXIF")
		}
		off := int64(order.Uint32(t[4:8]))
		if off+2 > int64(len(t)) {
			return 1, errors.New("invalid EXIF")
		}
		count := int64(order.Uint16(t[off : off+2]))
		start := off + 2
		if start+count*12 > int64(len(t)) {
			return 1, errors.New("invalid EXIF")
		}
		for i := int64(0); i < count; i++ {
			e := t[start+i*12 : start+(i+1)*12]
			if order.Uint16(e[:2]) == 0x112 {
				if order.Uint16(e[2:4]) != 3 || order.Uint32(e[4:8]) != 1 {
					return 1, errors.New("invalid EXIF orientation")
				}
				v := int(order.Uint16(e[8:10]))
				if v < 1 || v > 8 {
					return 1, errors.New("invalid EXIF orientation")
				}
				return v, nil
			}
		}
		return 1, nil
	}
	return 1, nil
}
