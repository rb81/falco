// This file makes an uploaded image small enough to send to a model. A model
// request can carry only a few hundred kilobytes of pictures, so a large photo
// is scaled down and saved as JPEG. A small image is kept exactly as sent.
// Decoding is bounded by a pixel limit so a tiny file cannot expand into
// gigabytes of memory.
package attachments

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif" // registers the GIF decoder
	"image/jpeg"
	_ "image/png" // registers the PNG decoder

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // registers the WebP decoder
)

// Image limits.
const (
	// MaxModelImageBytes is the size an image is brought under when stored.
	MaxModelImageBytes = 200 << 10
	// maxPixels bounds the decoded size of an uploaded image.
	maxPixels = 30_000_000
	// keepSide is the longest side up to which a small file is kept unchanged.
	keepSide = 2048
	// startSide is the longest side a shrunk image starts at.
	startSide = 1280
	// minSide is the smallest longest side tried before giving up.
	minSide = 256
)

// ErrImageTooBig means the picture has too many pixels or cannot be shrunk enough.
var ErrImageTooBig = errors.New("this image is too large or complex; try a smaller one")

// prepareImage returns the bytes and type to store for an uploaded image.
// An image that is already small is returned unchanged; anything else is
// decoded, scaled down and re-encoded as JPEG (transparency becomes white).
func prepareImage(data []byte, mime string) ([]byte, string, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, "", ErrNotAllowed
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width*cfg.Height > maxPixels {
		return nil, "", ErrImageTooBig
	}
	if len(data) <= MaxModelImageBytes && cfg.Width <= keepSide && cfg.Height <= keepSide {
		return data, mime, nil
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, "", ErrNotAllowed
	}
	for side := startSide; side >= minSide; side = side * 3 / 4 {
		flat := flatten(scale(src, side))
		for _, quality := range []int{80, 60} {
			var buf bytes.Buffer
			if err := jpeg.Encode(&buf, flat, &jpeg.Options{Quality: quality}); err != nil {
				return nil, "", ErrImageTooBig
			}
			if buf.Len() <= MaxModelImageBytes {
				return buf.Bytes(), "image/jpeg", nil
			}
		}
	}
	return nil, "", ErrImageTooBig
}

// scale shrinks src so its longest side is at most side; a smaller image is unchanged.
func scale(src image.Image, side int) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= side && h <= side {
		return src
	}
	if w >= h {
		h = max(1, h*side/w)
		w = side
	} else {
		w = max(1, w*side/h)
		h = side
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	xdraw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, b, xdraw.Src, nil)
	return dst
}

// flatten paints src over white, since JPEG has no transparency.
func flatten(src image.Image) image.Image {
	out := image.NewRGBA(src.Bounds())
	draw.Draw(out, out.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(out, out.Bounds(), src, src.Bounds().Min, draw.Over)
	return out
}
