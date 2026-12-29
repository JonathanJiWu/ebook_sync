package epub

import (
	"encoding/base64"
	"net/url"
	"path"
	"strings"

	"github.com/JonathanJiWu/ebook_sync/internal/imaging"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
)

const (
	MaxImageSide = 3200 // plan section 4.3

	// The pixels of all pictures that have to be made smaller, or converted.
	// That takes about two minutes for as many: 500 scanned pages of a large
	// book. Twenty more layers of a picture take as long as the picture.
	maxRedrawnPixels = 4_400_000_000
)

// processImages checks every picture, converts formats the reader may not
// display and scales very large ones down. What is no picture is left out.
func (b *Book) processImages() error {
	var redraw, drawings []*Item
	var pixels, work int64
	for _, it := range b.Pkg.Items() {
		data := b.Files.Get(it.Path)
		if data == nil || isContentType(it) {
			continue // a chapter with a drawing in it is not an image
		}
		f := imaging.Sniff(data)
		if !strings.HasPrefix(it.MediaType, "image/") && f == "" || it.MediaType == "text/css" {
			continue // a stylesheet can have a drawing in an address
		}
		if f == imaging.SVG || f == "" && it.MediaType == "image/svg+xml" {
			drawings = append(drawings, it)
			continue
		}
		w, h, err := b.measure(it, data)
		if err != nil {
			return err
		}
		switch f {
		case imaging.PNG, imaging.JPEG, imaging.GIF:
			tidy, whole, err := imaging.Tidy(data)
			if err != nil {
				b.leaveOut(it, "IMG-003", "Left out the image %s because it is damaged (%v).", it.Path, err)
				continue
			}
			if !whole {
				b.warn("IMG-003", it.Path, "A part of the image %s may be damaged or missing. The rest of it is there.", it.Path)
			}
			// A GIF can be larger than it said.
			if w, h, err = b.measure(it, tidy); err != nil {
				return err
			}
			large := max(w, h) > MaxImageSide
			if !large && hasDrawingName(it) {
				b.rename(it, f)
			}
			b.put(it.Path, tidy)
			it.Node.Set("media-type", imaging.MediaType(f))
			if !large {
				continue
			}
		case "":
			b.leaveOut(it, "IMG-002", "Left out the image %s because its format is unknown: the Kobo could not show it.", it.Path)
			continue
		}
		redraw = append(redraw, it)
		size := int64(w) * int64(h)
		pixels += size
		work += size + size*int64(imaging.Layers(b.Files.Get(it.Path))-1)/20
	}
	if work > maxRedrawnPixels {
		return model.Rejectf("IMG-007", model.RejectTooLarge, "The large images of this book have %d megapixels together, which cannot be processed in a reasonable time.", pixels/1_000_000)
	}
	for _, it := range redraw {
		b.redraw(it)
	}
	// A drawing can show others. So it is their turn once all have their names.
	for _, it := range drawings {
		it.Node.Set("media-type", imaging.MediaType(imaging.SVG))
		if !hasDrawingName(it) {
			b.rename(it, imaging.SVG)
		}
	}
	for _, it := range drawings {
		b.processDrawing(it)
	}
	return nil
}

// hasDrawingName reports whether a reader takes the file for a drawing.
func hasDrawingName(it *Item) bool { return strings.EqualFold(path.Ext(it.Path), ".svg") }

// rename gives a picture a name that ends as its kind does. What refers to it
// follows (localRef), so each picture gets one new name at most.
func (b *Book) rename(it *Item, kind string) {
	ext := map[string]string{imaging.JPEG: ".jpg", imaging.PNG: ".png", imaging.GIF: ".gif", imaging.SVG: ".svg"}[kind]
	stem := strings.TrimSuffix(it.Path, path.Ext(it.Path))
	name := stem + ext
	for i := 2; b.Files.Taken(name); i++ {
		name = stem + "-" + itoa(i) + ext
	}
	b.Files.Put(name, b.Files.Get(it.Path))
	b.Files.Delete(it.Path)
	b.renames[it.Path] = name
	it.Node.Set("href", Relative(b.Pkg.Dir, name))
	it.Path = name
}

// leaveOut takes a file out of the book and says why.
func (b *Book) leaveOut(it *Item, code, format string, args ...any) {
	b.warn(code, it.Path, format, args...)
	b.Files.Delete(it.Path)
	b.Pkg.RemoveItem(it)
}

// measure returns the size of a picture, and refuses the book if it is too
// large.
func (b *Book) measure(it *Item, data []byte) (w, h int, err error) {
	w, h, _, _ = imaging.Config(data)
	px := int64(w) * int64(h)
	b.Measured.MaxImagePixels = max(b.Measured.MaxImagePixels, px)
	if px > imaging.MaxPixels {
		return 0, 0, model.Rejectf("IMG-004", model.RejectTooLarge, "The image %s is %d megapixels; images over %d megapixels cannot be processed safely.", it.Path, px/1_000_000, imaging.MaxPixels/1_000_000)
	}
	return w, h, nil
}

func (b *Book) processDrawing(it *Item) {
	clean, removed, err := SanitizeSVG(b.Files.Get(it.Path), dirOf(it.Path), b.renames)
	if err != nil {
		b.leaveOut(it, "IMG-001", "Removed an SVG image that cannot be parsed (%v).", err)
		return
	}
	if removed > 0 {
		b.info("SAN-003", it.Path, "Removed %d script, animation or remote reference(s) from an SVG image.", removed)
	}
	b.put(it.Path, clean)
}

// redraw writes a picture anew: smaller, or in a format that readers show.
func (b *Book) redraw(it *Item) {
	img, f, err := imaging.Decode(b.Files.Get(it.Path))
	if err != nil {
		if b.checked[it.Path] && !hasDrawingName(it) {
			b.warn("IMG-003", it.Path, "The image %s is very large and could not be made smaller (%v). It may open slowly.", it.Path, err)
		} else {
			b.leaveOut(it, "IMG-003", "Left out the image %s because it is damaged (%v).", it.Path, err)
		}
		return
	}
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	img = imaging.Fit(img, MaxImageSide, MaxImageSide)
	var out []byte
	nf := imaging.PNG
	if f == imaging.JPEG || f == imaging.WebP && !imaging.HasAlpha(img) {
		nf = imaging.JPEG
		out, err = imaging.EncodeJPEG(img, 85)
	} else {
		out, err = imaging.EncodePNG(img)
	}
	if err != nil {
		b.leaveOut(it, "IMG-003", "Left out the image %s because it could not be converted (%v).", it.Path, err)
		return
	}
	if max(w, h) > MaxImageSide {
		b.info("IMG-005", it.Path, "Scaled %s down from %dx%d to fit %d pixels.", it.Path, w, h, MaxImageSide)
	}
	if nf != f {
		b.info("IMG-006", it.Path, "Converted %s to %s so the reader can display it.", it.Path, strings.ToUpper(nf))
	}
	if nf != f || hasDrawingName(it) {
		b.rename(it, nf)
	}
	b.put(it.Path, out)
	it.Node.Set("media-type", imaging.MediaType(nf))
}

// dataImage checks a picture inside an address, as in data:image/png;base64,…
// and writes it anew. ok is false if it is no picture that readers show.
func dataImage(ref string) (addr string, ok bool) {
	kind, data, found := strings.Cut(strings.TrimSpace(ref), ",")
	kind = strings.ToLower(kind)
	if !found || !strings.HasPrefix(kind, "data:image/") {
		return "", false
	}
	b := []byte(data)
	if s, err := url.PathUnescape(data); err == nil {
		b = []byte(s)
	}
	if strings.HasSuffix(strings.TrimSpace(kind), ";base64") {
		text := strings.TrimRight(strings.Join(strings.Fields(string(b)), ""), "=")
		var err error
		if b, err = base64.RawStdEncoding.DecodeString(text); err != nil {
			return "", false
		}
	}
	tidy, _, err := imaging.Tidy(b)
	if err != nil {
		return "", false
	}
	w, h, f, _ := imaging.Config(tidy)
	if int64(w)*int64(h) > imaging.MaxPixels {
		return "", false
	}
	return "data:" + imaging.MediaType(f) + ";base64," + base64.StdEncoding.EncodeToString(tidy), true
}
