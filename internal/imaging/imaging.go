// Package imaging decodes, measures, resizes and re-encodes book images.
package imaging

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math"

	"golang.org/x/image/bmp"
	"golang.org/x/image/draw"
	"golang.org/x/image/tiff"
	"golang.org/x/image/webp"
)

// MaxPixels is the largest image the hub will decode (plan section 4.3).
const MaxPixels = 40_000_000

// ErrTooLarge is returned for images above MaxPixels.
var ErrTooLarge = errors.New("image too large")

// Format names returned by Sniff.
const (
	JPEG = "jpeg"
	PNG  = "png"
	GIF  = "gif"
	WebP = "webp"
	BMP  = "bmp"
	TIFF = "tiff"
	SVG  = "svg"
)

// Sniff identifies an image by its magic bytes ("" if unknown).
func Sniff(b []byte) string {
	switch {
	case len(b) >= 3 && b[0] == 0xFF && b[1] == 0xD8 && b[2] == 0xFF:
		return JPEG
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return PNG
	case bytes.HasPrefix(b, []byte("GIF87a")), bytes.HasPrefix(b, []byte("GIF89a")):
		return GIF
	case len(b) >= 12 && string(b[0:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return WebP
	case bytes.HasPrefix(b, []byte("BM")) && len(b) > 26:
		return BMP
	case bytes.HasPrefix(b, []byte("II*\x00")), bytes.HasPrefix(b, []byte("MM\x00*")):
		return TIFF
	}
	head := b[:min(len(b), 512)]
	if bytes.Contains(head, []byte("<svg")) || (bytes.Contains(head, []byte("<?xml")) && bytes.Contains(b[:min(len(b), 4096)], []byte("<svg"))) {
		return SVG
	}
	return ""
}

// MediaType returns the MIME type of a sniffed format.
func MediaType(format string) string {
	switch format {
	case JPEG:
		return "image/jpeg"
	case PNG:
		return "image/png"
	case GIF:
		return "image/gif"
	case WebP:
		return "image/webp"
	case BMP:
		return "image/bmp"
	case TIFF:
		return "image/tiff"
	case SVG:
		return "image/svg+xml"
	}
	return ""
}

// Config returns the dimensions of a raster image without decoding it. They
// can be known even when there is an error: then this program cannot read the
// image, but a reader may.
func Config(b []byte) (int, int, string, error) {
	f := Sniff(b)
	var cfg image.Config
	var err error
	r := bytes.NewReader(b)
	switch f {
	case JPEG:
		cfg, err = jpeg.DecodeConfig(r)
	case PNG:
		cfg, err = png.DecodeConfig(r)
	case GIF:
		cfg, err = gif.DecodeConfig(r)
	case WebP:
		cfg, err = webp.DecodeConfig(r)
	case BMP:
		cfg, err = bmp.DecodeConfig(r)
	case TIFF:
		cfg, err = tiff.DecodeConfig(r)
	default:
		return 0, 0, f, errors.New("not a raster image")
	}
	if err != nil {
		w, h := headerSize(b, f)
		return w, h, f, err
	}
	return cfg.Width, cfg.Height, f, nil
}

// headerSize reads the size of a PNG or JPEG from its header, and nothing
// else (0, 0 if it is not there).
func headerSize(b []byte, format string) (w, h int) {
	switch format {
	case PNG:
		if len(b) >= 24 && string(b[12:16]) == "IHDR" {
			return int(min(binary.BigEndian.Uint32(b[16:]), math.MaxInt32)), int(min(binary.BigEndian.Uint32(b[20:]), math.MaxInt32))
		}
	case JPEG:
		for p := 2; p+4 <= len(b) && b[p] == 0xFF; {
			marker := b[p+1]
			switch {
			case marker == 0xFF: // padding
				p++
			case marker >= 0xC0 && marker <= 0xCF && marker != 0xC4 && marker != 0xC8 && marker != 0xCC: // a frame
				if p+9 > len(b) {
					return 0, 0
				}
				return int(binary.BigEndian.Uint16(b[p+7:])), int(binary.BigEndian.Uint16(b[p+5:]))
			default:
				p += 2 + max(2, int(binary.BigEndian.Uint16(b[p+2:])))
			}
		}
	}
	return 0, 0
}

// Decode decodes a raster image after checking its size.
func Decode(b []byte) (image.Image, string, error) {
	w, h, f, err := Config(b)
	if err != nil {
		return nil, f, err
	}
	if int64(w)*int64(h) > MaxPixels || w <= 0 || h <= 0 {
		return nil, f, ErrTooLarge
	}
	r := bytes.NewReader(b)
	var img image.Image
	switch f {
	case JPEG:
		img, err = jpeg.Decode(r)
	case PNG:
		img, err = png.Decode(r)
	case GIF:
		img, err = gif.Decode(r)
	case WebP:
		img, err = webp.Decode(r)
	case BMP:
		img, err = bmp.Decode(r)
	case TIFF:
		img, err = tiff.Decode(r)
	}
	return img, f, err
}

// Fit scales img down (never up) to fit within maxW x maxH.
func Fit(img image.Image, maxW, maxH int) image.Image {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= maxW && h <= maxH {
		return img
	}
	scale := min(float64(maxW)/float64(w), float64(maxH)/float64(h))
	nw, nh := max(1, int(float64(w)*scale+0.5)), max(1, int(float64(h)*scale+0.5))
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
	return dst
}

// Flatten composites img onto white, removing transparency.
func Flatten(img image.Image) image.Image {
	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Over)
	return dst
}

// HasAlpha reports whether the image uses transparency.
func HasAlpha(img image.Image) bool {
	if o, ok := img.(interface{ Opaque() bool }); ok {
		return !o.Opaque()
	}
	return true
}

// EncodeJPEG encodes img as a baseline JPEG, flattening transparency.
func EncodeJPEG(img image.Image, quality int) ([]byte, error) {
	if HasAlpha(img) {
		img = Flatten(img)
	}
	var buf bytes.Buffer
	err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality})
	return buf.Bytes(), err
}

// EncodePNG encodes img as PNG.
func EncodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	err := enc.Encode(&buf, img)
	return buf.Bytes(), err
}
