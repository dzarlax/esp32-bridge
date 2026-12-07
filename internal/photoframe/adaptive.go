package photoframe

import (
	"context"
	"encoding/binary"
	"image"
	"math"

	xdraw "golang.org/x/image/draw"
)

const maxCropLossPercent = 10
const backgroundWidth, backgroundHeight = Width / 8, Height / 8
const backgroundBrightness = 55
const shadowWidth, shadowStrength = 28, 45
const blurRadius, blurPasses = 4, 3

type orientedPhoto struct {
	img                        image.Image
	width, height, orientation int
	p3                         bool
}

func (p orientedPhoto) sample(x, y int) (uint32, uint32, uint32) {
	sx, sy := sourcePoint(p.orientation, x, y, p.width, p.height)
	r, g, b, _ := p.img.At(p.img.Bounds().Min.X+sx, p.img.Bounds().Min.Y+sy).RGBA()
	if p.p3 {
		return p3ToSRGB(r, g, b)
	}
	return r, g, b
}

// Compare retained area exactly, after orientation. Equality uses cover.
func cropWithinLimit(width, height int) bool {
	return cropWithinPercent(width, height, maxCropLossPercent)
}
func cropWithinPercent(width, height, percent int) bool {
	source := int64(width) * Height
	target := int64(height) * Width
	if source >= target {
		return 100*target >= int64(100-percent)*source
	}
	return 100*source >= int64(100-percent)*target
}

// Rational pixel centers keep the same scale on both axes, including tiny sources.
func coverSampling(ow, oh, width, height int) (den, step, originX, originY int64) {
	den, step = int64(2*width), int64(2*ow)
	originX = int64(ow)
	originY = int64(oh)*int64(width) - int64(ow)*int64(height) + int64(ow)
	if int64(ow)*int64(height) >= int64(oh)*int64(width) {
		den, step = int64(2*height), int64(2*oh)
		originX = int64(ow)*int64(height) - int64(oh)*int64(width) + int64(oh)
		originY = int64(oh)
	}
	return
}

func writeRGB565(out []byte, x, y int, r, g, b uint32) {
	v := uint16(r>>11)<<11 | uint16(g>>10)<<5 | uint16(b>>11)
	offset := (y*Width + x) * 2
	binary.LittleEndian.PutUint16(out[offset:offset+2], v)
}

// FocusBox is a region of the oriented photo, as fractions of its width and
// height, that a cover crop should keep in view (for example detected faces).
type FocusBox struct{ X1, Y1, X2, Y2 float64 }

func (f *FocusBox) valid() bool {
	return f != nil && f.X1 >= 0 && f.Y1 >= 0 && f.X2 <= 1 && f.Y2 <= 1 && f.X2 > f.X1 && f.Y2 > f.Y1
}

// coverCrop returns the oriented-space rectangle with the dw:dh aspect that a
// cover render keeps: centred on the focus box when there is one, else on the photo.
func coverCrop(ow, oh, dw, dh int, focus *FocusBox) image.Rectangle {
	cw, ch := ow, oh
	if int64(ow)*int64(dh) > int64(oh)*int64(dw) {
		cw = int(math.Round(float64(oh) * float64(dw) / float64(dh)))
	} else {
		ch = int(math.Round(float64(ow) * float64(dh) / float64(dw)))
	}
	cw, ch = max(1, min(cw, ow)), max(1, min(ch, oh))
	cx, cy := float64(ow)/2, float64(oh)/2
	if focus.valid() {
		cx = (focus.X1 + focus.X2) / 2 * float64(ow)
		cy = (focus.Y1 + focus.Y2) / 2 * float64(oh)
	}
	x0 := max(0, min(ow-cw, int(math.Round(cx-float64(cw)/2))))
	y0 := max(0, min(oh-ch, int(math.Round(cy-float64(ch)/2))))
	return image.Rect(x0, y0, x0+cw, y0+ch)
}

// scaled resamples an oriented-space crop to dw x dh with Catmull-Rom. Scaling
// runs on the stored (unrotated) pixels; orientation and Display P3 conversion
// are applied afterwards on the small result.
func (p orientedPhoto) scaled(ctx context.Context, crop image.Rectangle, dw, dh int) (*image.RGBA, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	x1, y1 := sourcePoint(p.orientation, crop.Min.X, crop.Min.Y, p.width, p.height)
	x2, y2 := sourcePoint(p.orientation, crop.Max.X-1, crop.Max.Y-1, p.width, p.height)
	src := image.Rect(min(x1, x2), min(y1, y2), max(x1, x2)+1, max(y1, y2)+1).Add(p.img.Bounds().Min)
	sw, sh := dw, dh
	if p.orientation >= 5 {
		sw, sh = dh, dw
	}
	tmp := image.NewRGBA(image.Rect(0, 0, sw, sh))
	xdraw.CatmullRom.Scale(tmp, tmp.Bounds(), p.img, src, xdraw.Src, nil)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := tmp
	if p.orientation > 1 {
		out = image.NewRGBA(image.Rect(0, 0, dw, dh))
		for y := 0; y < dh; y++ {
			for x := 0; x < dw; x++ {
				sx, sy := sourcePoint(p.orientation, x, y, sw, sh)
				copy(out.Pix[out.PixOffset(x, y):out.PixOffset(x, y)+4], tmp.Pix[tmp.PixOffset(sx, sy):tmp.PixOffset(sx, sy)+4])
			}
		}
	}
	if p.p3 {
		for i := 0; i+3 < len(out.Pix); i += 4 {
			r, g, b := p3ToSRGB(uint32(out.Pix[i])*257, uint32(out.Pix[i+1])*257, uint32(out.Pix[i+2])*257)
			out.Pix[i], out.Pix[i+1], out.Pix[i+2] = uint8(r>>8), uint8(g>>8), uint8(b>>8)
		}
	}
	return out, nil
}

func drawCover(ctx context.Context, canvas *image.RGBA, r image.Rectangle, p orientedPhoto, ow, oh int, focus *FocusBox) error {
	img, err := p.scaled(ctx, coverCrop(ow, oh, r.Dx(), r.Dy(), focus), r.Dx(), r.Dy())
	if err != nil {
		return err
	}
	xdraw.Draw(canvas, r, img, image.Point{}, xdraw.Src)
	return nil
}

// bayer4 is a 4x4 ordered-dither matrix (values 0..15).
var bayer4 = [4][4]uint8{{0, 8, 2, 10}, {12, 4, 14, 6}, {3, 11, 1, 9}, {15, 7, 13, 5}}

// toRGB565 quantizes with ordered dithering, so smooth gradients (skies, the
// blurred fill) do not turn into visible bands on the 16-bit panel. Pure
// black and white stay exact.
func toRGB565(ctx context.Context, canvas *image.RGBA) ([]byte, error) {
	out := make([]byte, FrameBytes)
	for y := 0; y < Height; y++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for x := 0; x < Width; x++ {
			i := canvas.PixOffset(x, y)
			d := uint32(bayer4[y&3][x&3])
			r := min(255, uint32(canvas.Pix[i])+d/2) >> 3
			g := min(255, uint32(canvas.Pix[i+1])+d/4) >> 2
			b := min(255, uint32(canvas.Pix[i+2])+d/2) >> 3
			v := uint16(r)<<11 | uint16(g)<<5 | uint16(b)
			binary.LittleEndian.PutUint16(out[(y*Width+x)*2:], v)
		}
	}
	return out, nil
}

func renderCover(ctx context.Context, p orientedPhoto, ow, oh int) ([]byte, error) {
	canvas := image.NewRGBA(image.Rect(0, 0, Width, Height))
	if err := drawCover(ctx, canvas, canvas.Bounds(), p, ow, oh, nil); err != nil {
		return nil, err
	}
	return toRGB565(ctx, canvas)
}

func containRect(ow, oh int) image.Rectangle {
	width, height := Width, Height
	if int64(ow)*Height >= int64(oh)*Width {
		height = max(1, int(int64(Width)*int64(oh)/int64(ow)))
	} else {
		width = max(1, int(int64(Height)*int64(ow)/int64(oh)))
	}
	left, top := (Width-width)/2, (Height-height)/2
	return image.Rect(left, top, left+width, top+height)
}

func renderAdaptive(ctx context.Context, p orientedPhoto, ow, oh int) ([]byte, error) {
	return renderComposed(ctx, p, ow, oh, RenderOptions{Layout: "adaptive", CropLimitPercent: 10})
}

func renderComposed(ctx context.Context, p orientedPhoto, ow, oh int, options RenderOptions) ([]byte, error) {
	canvas := image.NewRGBA(image.Rect(0, 0, Width, Height))
	if options.Layout == "cover" || (options.Layout == "adaptive" && cropWithinPercent(ow, oh, options.CropLimitPercent)) {
		if err := drawCover(ctx, canvas, canvas.Bounds(), p, ow, oh, options.Focus); err != nil {
			return nil, err
		}
		return toRGB565(ctx, canvas)
	}
	if err := drawContain(ctx, canvas, p, ow, oh); err != nil {
		return nil, err
	}
	return toRGB565(ctx, canvas)
}

// drawContain letterboxes the whole photo over a dark blurred copy of itself,
// with a soft shadow next to the photo so the fill reads as background.
func drawContain(ctx context.Context, canvas *image.RGBA, p orientedPhoto, ow, oh int) error {
	small, err := p.scaled(ctx, coverCrop(ow, oh, backgroundWidth, backgroundHeight, nil), backgroundWidth, backgroundHeight)
	if err != nil {
		return err
	}
	scratch := image.NewRGBA(small.Bounds())
	for range blurPasses {
		if err := blurAxis(ctx, small, scratch, true); err != nil {
			return err
		}
		if err := blurAxis(ctx, scratch, small, false); err != nil {
			return err
		}
	}
	xdraw.BiLinear.Scale(canvas, canvas.Bounds(), small, small.Bounds(), xdraw.Src, nil)
	rect := containRect(ow, oh)
	for y := 0; y < Height; y++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		dy := max(rect.Min.Y-y, y-(rect.Max.Y-1), 0)
		for x := 0; x < Width; x++ {
			dx := max(rect.Min.X-x, x-(rect.Max.X-1), 0)
			d := max(dx, dy)
			factor := backgroundBrightness
			if d < shadowWidth {
				factor = factor * (100 - shadowStrength*(shadowWidth-d)/shadowWidth) / 100
			}
			i := canvas.PixOffset(x, y)
			for c := 0; c < 3; c++ {
				canvas.Pix[i+c] = uint8(int(canvas.Pix[i+c]) * factor / 100)
			}
		}
	}
	return drawCover(ctx, canvas, rect, p, ow, oh, nil)
}

// Three separable box passes approximate a strong Gaussian blur on the small
// background. Clamp at image edges so blur never introduces black padding.
func blurAxis(ctx context.Context, src, dst *image.RGBA, horizontal bool) error {
	bounds := src.Bounds()
	window := 2*blurRadius + 1
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			r, g, b := 0, 0, 0
			for k := -blurRadius; k <= blurRadius; k++ {
				sx, sy := x, y
				if horizontal {
					sx = max(bounds.Min.X, min(bounds.Max.X-1, x+k))
				} else {
					sy = max(bounds.Min.Y, min(bounds.Max.Y-1, y+k))
				}
				i := src.PixOffset(sx, sy)
				r += int(src.Pix[i])
				g += int(src.Pix[i+1])
				b += int(src.Pix[i+2])
			}
			i := dst.PixOffset(x, y)
			dst.Pix[i], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3] = uint8((r+window/2)/window), uint8((g+window/2)/window), uint8((b+window/2)/window), 255
		}
	}
	return nil
}
