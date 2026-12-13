package ocr

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	stddraw "image/draw"
	_ "image/jpeg" // register decoders for image.Decode
	"image/png"
	"math"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

// Image preprocessing is deliberately modest. It fixes the problems that
// most often make Tesseract fail on phone photos and small scans, without
// image-processing heuristics that help some receipts and hurt others:
//
//   - the EXIF orientation of JPEG photos is applied (Tesseract ignores
//     it, so a portrait phone photo would otherwise be read sideways)
//   - the image becomes 8-bit grayscale, flattened onto white so
//     transparent PNGs do not turn black
//   - small images are scaled up, because Tesseract needs text roughly
//     20-30 pixels high; very large ones are scaled down to bound memory
//     and run time
//   - the result is a PNG, so Tesseract never depends on its own WebP or
//     JPEG support (which varies between builds)
//
// Binarization and deskewing are left to Tesseract, which does both.

const (
	// MaxPixels is the largest image decoded, matching the upload check.
	MaxPixels = 80_000_000
	// minLongSide: images whose longer side is shorter are scaled up.
	minLongSide = 1600
	// maxUpscale bounds the scale-up factor.
	maxUpscale = 3.0
	// maxOCRPixels: larger images are scaled down to this many pixels.
	maxOCRPixels = 24_000_000
)

// Prepare decodes an encoded JPEG, PNG or WebP image and returns it ready
// for OCR: upright, grayscale and at a workable size.
func Prepare(data []byte) (*image.Gray, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrImage, err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > MaxPixels {
		return nil, fmt.Errorf("%w: %dx%d pixels is outside the supported size", ErrImage, cfg.Width, cfg.Height)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrImage, err)
	}
	gray := toGray(img)
	if format == "jpeg" {
		gray = orient(gray, jpegOrientation(data))
	}
	return rescale(gray), nil
}

// EncodePNG encodes a grayscale image for Tesseract.
func EncodePNG(img *image.Gray) ([]byte, error) {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("encode png: %w", err)
	}
	return buf.Bytes(), nil
}

// toGray converts img to grayscale. JPEG images are decoded as YCbCr, whose
// Y (luma) plane already is the grayscale image, so it is copied directly.
func toGray(img image.Image) *image.Gray {
	b := img.Bounds()
	out := image.NewGray(image.Rect(0, 0, b.Dx(), b.Dy()))
	switch src := img.(type) {
	case *image.Gray:
		for y := 0; y < b.Dy(); y++ {
			copy(out.Pix[y*out.Stride:y*out.Stride+b.Dx()], src.Pix[src.PixOffset(b.Min.X, b.Min.Y+y):])
		}
		return out
	case *image.YCbCr:
		for y := 0; y < b.Dy(); y++ {
			copy(out.Pix[y*out.Stride:y*out.Stride+b.Dx()], src.Y[src.YOffset(b.Min.X, b.Min.Y+y):])
		}
		return out
	}
	// Anything else (RGB, palette, with alpha): flatten onto white.
	stddraw.Draw(out, out.Bounds(), image.NewUniform(color.White), image.Point{}, stddraw.Src)
	stddraw.Draw(out, out.Bounds(), img, b.Min, stddraw.Over)
	return out
}

// rescale scales small images up and huge images down.
func rescale(img *image.Gray) *image.Gray {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	long := max(w, h)
	scale := 1.0
	switch {
	case long < minLongSide:
		scale = min(float64(minLongSide)/float64(long), maxUpscale)
	case int64(w)*int64(h) > maxOCRPixels:
		scale = math.Sqrt(float64(maxOCRPixels) / (float64(w) * float64(h)))
	}
	if scale == 1.0 {
		return img
	}
	nw, nh := max(int(float64(w)*scale), 1), max(int(float64(h)*scale), 1)
	out := image.NewGray(image.Rect(0, 0, nw, nh))
	if scale > 1 {
		// Catmull-Rom keeps upscaled glyph edges sharp.
		draw.CatmullRom.Scale(out, out.Bounds(), img, img.Bounds(), draw.Src, nil)
	} else {
		draw.ApproxBiLinear.Scale(out, out.Bounds(), img, img.Bounds(), draw.Src, nil)
	}
	return out
}

// Rotate returns img rotated clockwise by 90, 180 or 270 degrees. Other
// angles return img unchanged.
func Rotate(img *image.Gray, degrees int) *image.Gray {
	switch degrees {
	case 90:
		return transform(img, true, func(x, y, w, h int) (int, int) { return y, h - 1 - x })
	case 180:
		return transform(img, false, func(x, y, w, h int) (int, int) { return w - 1 - x, h - 1 - y })
	case 270:
		return transform(img, true, func(x, y, w, h int) (int, int) { return w - 1 - y, x })
	}
	return img
}

// orient applies an EXIF orientation (1-8) so the image is upright.
func orient(img *image.Gray, orientation int) *image.Gray {
	switch orientation {
	case 2: // mirrored horizontally
		return transform(img, false, func(x, y, w, h int) (int, int) { return w - 1 - x, y })
	case 3:
		return Rotate(img, 180)
	case 4: // mirrored vertically
		return transform(img, false, func(x, y, w, h int) (int, int) { return x, h - 1 - y })
	case 5: // transpose
		return transform(img, true, func(x, y, w, h int) (int, int) { return y, x })
	case 6:
		return Rotate(img, 90)
	case 7: // transverse
		return transform(img, true, func(x, y, w, h int) (int, int) { return w - 1 - y, h - 1 - x })
	case 8:
		return Rotate(img, 270)
	}
	return img
}

// transform builds a new image whose pixel (x, y) is the source pixel
// src(x, y) returns. w and h are the source dimensions; swap exchanges
// width and height for quarter turns.
func transform(img *image.Gray, swap bool, src func(x, y, w, h int) (int, int)) *image.Gray {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	dw, dh := w, h
	if swap {
		dw, dh = h, w
	}
	out := image.NewGray(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		row := out.Pix[y*out.Stride:]
		for x := 0; x < dw; x++ {
			sx, sy := src(x, y, w, h)
			row[x] = img.Pix[img.PixOffset(b.Min.X+sx, b.Min.Y+sy)]
		}
	}
	return out
}
