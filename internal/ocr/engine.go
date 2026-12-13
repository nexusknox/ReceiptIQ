package ocr

import (
	"context"
	"image"
)

// Results weaker than this (too few words or too low a mean confidence)
// suggest the receipt is not upright, so other rotations are tried.
const (
	weakMinWords      = 3
	weakMinConfidence = 50.0
)

// Recognize implements Engine: it prepares the image (see Prepare), runs
// Tesseract and, when the result is weak, tries the image rotated by 90,
// 270 and 180 degrees and keeps the best result. The extra runs happen
// only for poor results, so upright receipts cost a single run.
func (t *Tesseract) Recognize(ctx context.Context, data []byte) (*Result, error) {
	// Fail fast, before decoding, when Tesseract is missing.
	if _, err := t.Locate(); err != nil {
		return nil, err
	}
	img, err := Prepare(data)
	if err != nil {
		return nil, err
	}
	best, err := t.recognizeGray(ctx, img)
	if err != nil {
		return nil, err
	}
	for _, deg := range []int{90, 270, 180} {
		if !weak(best) {
			break
		}
		alt, err := t.recognizeGray(ctx, Rotate(img, deg))
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// Keep the upright result rather than failing the receipt.
			t.logger.Debug("rotated OCR attempt failed", "rotation", deg, "err", err)
			break
		}
		alt.Rotation = deg
		if score(alt) > score(best) {
			best = alt
		}
	}
	return best, nil
}

func (t *Tesseract) recognizeGray(ctx context.Context, img *image.Gray) (*Result, error) {
	png, err := EncodePNG(img)
	if err != nil {
		return nil, err
	}
	return t.recognizePNG(ctx, png)
}

func weak(r *Result) bool {
	return r.Words < weakMinWords || r.Confidence < weakMinConfidence
}

// score ranks results: any result with a few words beats one without,
// then higher mean confidence wins.
func score(r *Result) float64 {
	if r.Words < weakMinWords {
		return float64(r.Words)
	}
	return weakMinWords + r.Confidence
}
