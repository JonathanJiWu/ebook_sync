package epub

import (
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/JonathanJiWu/ebook_sync/internal/imaging"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
)

// Resource limits (plan section 4.3).
const (
	MaxImageSide = 3200
	MaxFontBytes = 10 << 20
	MaxFonts     = 30

	// The largest stylesheet that a book keeps, and that ebook_sync reads.
	// Fonts inside a stylesheet make it large, but do not stay.
	MaxStylesheetBytes = 2 << 20
	maxStylesheetInput = 16 << 20
)

// Book is an EPUB on its way through the pipeline.
type Book struct {
	Files       *Files
	Pkg         *Package
	DRM         DRMResult
	Docs        map[string]*Doc // sanitized content documents by zip path
	Findings    []model.Finding
	Measured    model.Measured
	FixedLayout bool
	CoverPath   string // zip path of the cover image, "" if none
	renames     map[string]string
	pages       map[string]string // zip path of an image in the reading order -> the page made for it
	checked     map[string]bool   // files that a step has read and found fit, or written: only they stay
}

// Open applies the safety gate to an EPUB file, parses its package and checks
// for DRM.
func Open(data []byte, lim Limits) (*Book, error) {
	files, err := ReadZip(data, lim)
	if err != nil {
		return nil, err
	}
	return OpenFiles(files)
}

// OpenFiles is Open for an archive already in memory (used by the converters).
func OpenFiles(files *Files) (*Book, error) {
	pkg, findings, err := FindPackage(files)
	if err != nil {
		return nil, err
	}
	drm, err := DetectDRM(files, pkg)
	if err != nil {
		return nil, err
	}
	return &Book{Files: files, Pkg: pkg, DRM: drm, Docs: map[string]*Doc{}, Findings: findings, FixedLayout: pkg.FixedLayout(),
		renames: map[string]string{}, pages: map[string]string{}, checked: map[string]bool{}}, nil
}

func (b *Book) warn(code, p, format string, args ...any) {
	b.Findings = append(b.Findings, model.NewFinding(code, model.SevWarn, p, format, args...))
}

func (b *Book) info(code, p, format string, args ...any) {
	b.Findings = append(b.Findings, model.NewFinding(code, model.SevInfo, p, format, args...))
}

// put adds or replaces a file that may stay as it is now.
func (b *Book) put(name string, data []byte) {
	b.Files.Put(name, data)
	b.checked[name] = true
}

// Normalize repairs, sanitizes and measures the book in place.
func (b *Book) Normalize() error {
	b.removeJunk()
	b.listFiles()
	if err := b.cleanManifest(); err != nil {
		return err
	}
	if err := b.processImages(); err != nil {
		return err
	}
	b.processFonts()
	if err := b.processDocs(); err != nil {
		return err
	}
	b.processStylesheets()
	b.makeContents()
	b.tidyOthers()
	b.findCover()
	b.fixPackage()
	return nil
}

// removeJunk deletes operating-system and tool litter.
func (b *Book) removeJunk() {
	listed := map[string]*Item{}
	for _, it := range b.Pkg.Items() {
		if listed[it.Path] == nil {
			listed[it.Path] = it
		}
	}
	for _, name := range append([]string(nil), b.Files.Order...) {
		base := path.Base(name)
		lb := strings.ToLower(base)
		junk := strings.HasPrefix(name, "__MACOSX/") || strings.HasPrefix(base, "._") ||
			lb == ".ds_store" || lb == "thumbs.db" || lb == "desktop.ini" ||
			base == "iTunesMetadata.plist" || base == "iTunesArtwork.plist" || base == "calibre_bookmarks.txt"
		if !junk {
			continue
		}
		b.Files.Delete(name)
		if it := listed[name]; it != nil {
			b.Pkg.RemoveItem(it)
		}
	}
}

// listFiles lists the images, stylesheets, fonts and scripts that the book
// contains but does not list. A chapter can use them all the same, so they
// need the same checks as the others.
func (b *Book) listFiles() {
	listed := map[string]bool{}
	for _, it := range b.Pkg.Items() {
		if name, ok := b.Files.Lookup(it.Path); ok {
			listed[name] = true
		}
	}
	n := 0
	for _, name := range slices.Clone(b.Files.Order) {
		if listed[name] || strings.HasPrefix(name, "META-INF/") {
			continue
		}
		mt := extTypes[strings.ToLower(path.Ext(name))]
		if f := imaging.Sniff(b.Files.Get(name)); f != "" && f != imaging.SVG {
			mt = imaging.MediaType(f)
		} else if strings.HasPrefix(mt, "image/") && mt != "image/svg+xml" {
			continue // not really an image
		}
		if mt == "image/svg+xml" || mt == "text/css" || mt == "application/javascript" || strings.HasPrefix(mt, "image/") || strings.HasPrefix(mt, "font/") {
			b.Pkg.AddItem(b.Pkg.UniqueID("ebsync-file"), name, mt, "")
			n++
		}
	}
	if n > 0 {
		b.info("EPUB-019", "", "The book did not list %d of its files; added them to the list.", n)
	}
}

func isContentType(it *Item) bool {
	switch it.MediaType {
	case "application/xhtml+xml", "text/html":
		return true
	}
	switch strings.ToLower(path.Ext(it.Href)) {
	case ".htm", ".html", ".xhtml":
		return true
	}
	return false
}

var extTypes = map[string]string{
	".xhtml": "application/xhtml+xml", ".html": "application/xhtml+xml", ".htm": "application/xhtml+xml",
	".css": "text/css", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png",
	".gif": "image/gif", ".svg": "image/svg+xml", ".webp": "image/webp", ".ncx": "application/x-dtbncx+xml",
	".ttf": "font/ttf", ".otf": "font/otf", ".woff": "font/woff", ".woff2": "font/woff2",
	".js": "application/javascript", ".smil": "application/smil+xml", ".xpgt": "application/adobe-page-template+xml",
}

// cleanManifest removes broken and remote items and repairs media types and the spine.
func (b *Book) cleanManifest() error {
	gone := map[*XNode]bool{}
	first := map[string]*Item{}  // zip path -> the item that lists it
	again := map[string]string{} // id of a second listing -> id of the first
	for _, it := range b.Pkg.Items() {
		if it.Path == "" {
			b.warn("EPUB-020", it.Href, "Removed a resource that lives on the internet (%s).", it.Href)
			gone[it.Node] = true
			continue
		}
		real, ok := b.Files.Lookup(it.Path)
		if !ok {
			b.warn("EPUB-021", it.Path, "The book lists %s but does not contain it; removed the reference.", it.Path)
			gone[it.Node] = true
			continue
		}
		if real != it.Path {
			it.Node.Set("href", Relative(b.Pkg.Dir, real))
			it.Path = real
		}
		if f := first[real]; f != nil {
			for _, p := range strings.Fields(it.Properties) {
				if !f.HasProperty(p) {
					f.Properties = strings.TrimSpace(f.Properties + " " + p)
					f.Node.Set("properties", f.Properties)
				}
			}
			again[it.ID] = f.ID
			gone[it.Node] = true
			continue
		}
		first[real] = it
		mt := it.MediaType
		if mt == "" || mt == "application/octet-stream" || mt == "text/plain" {
			if t := extTypes[strings.ToLower(path.Ext(real))]; t != "" {
				it.Node.Set("media-type", t)
				mt = t
			}
		}
		if isContentType(it) && mt != "application/xhtml+xml" {
			it.Node.Set("media-type", "application/xhtml+xml")
		}
		if mt == "application/javascript" || mt == "text/javascript" || mt == "application/x-javascript" {
			b.Files.Delete(real)
			gone[it.Node] = true
			b.info("EPUB-022", real, "Removed a script file.")
		}
	}
	b.Pkg.Manifest.RemoveAll(func(n *XNode) bool { return gone[n] })
	if len(again) > 0 {
		b.Pkg.redirect(again)
	}
	items := map[string]*Item{}
	for _, it := range b.Pkg.Items() {
		items[it.ID] = it
	}
	n := 0
	pages := map[string]*Item{} // image id -> the page made for it
	b.Pkg.Spine.RemoveAll(func(ref *XNode) bool {
		if !ref.Is("", "itemref") {
			return false
		}
		it, ok := items[ref.Get("idref")]
		switch {
		case !ok:
			return true
		case isContentType(it):
			n++
			return false
		case strings.HasPrefix(it.MediaType, "image/"):
			if pages[it.ID] == nil {
				pages[it.ID] = b.wrapImage(it)
				b.pages[it.Path] = pages[it.ID].Path
			}
			ref.Set("idref", pages[it.ID].ID)
			n++
			return false
		}
		b.warn("EPUB-023", it.Path, "Removed %s from the reading order: the reader cannot display %s.", it.Path, it.MediaType)
		return true
	})
	if n == 0 {
		return model.Rejectf("EPUB-005", model.RejectDamaged, "This book has no readable chapters.")
	}
	return nil
}

// wrapImage creates an XHTML page showing an image that was placed directly in the spine.
func (b *Book) wrapImage(it *Item) *Item {
	dir := dirOf(it.Path)
	name := strings.TrimSuffix(path.Base(it.Path), path.Ext(it.Path))
	zp := path.Join(dir, "ebsync-page-"+name+".xhtml")
	for i := 2; b.Files.Taken(zp); i++ {
		zp = path.Join(dir, "ebsync-page-"+name+"-"+itoa(i)+".xhtml")
	}
	page := `<?xml version="1.0" encoding="utf-8"?>
<!DOCTYPE html>
<html xmlns="http://www.w3.org/1999/xhtml"><head><title>` + xmlAttrEscape(name) + `</title><style type="text/css">body{margin:0;padding:0;text-align:center}img{max-width:100%;max-height:100%}</style></head>
<body><div><img src="` + xmlAttrEscape(path.Base(it.Path)) + `" alt=""/></div></body></html>
`
	b.Files.Put(zp, []byte(page))
	return b.Pkg.AddItem(b.Pkg.UniqueID("ebsync-page"), zp, "application/xhtml+xml", "")
}

// processImages checks image sizes, converts formats the reader may not
// display and scales very large images down.
func (b *Book) processImages() error {
	for _, it := range b.Pkg.Items() {
		data := b.Files.Get(it.Path)
		if data == nil || isContentType(it) {
			continue // a chapter with a drawing in it is not an image
		}
		f := imaging.Sniff(data)
		if !strings.HasPrefix(it.MediaType, "image/") && f == "" {
			continue
		}
		if f == imaging.SVG || it.MediaType == "image/svg+xml" {
			clean, removed, err := SanitizeSVG(data, dirOf(it.Path), b.renames)
			if err != nil {
				b.warn("IMG-001", it.Path, "Removed an SVG image that cannot be parsed (%v).", err)
				b.Files.Delete(it.Path)
				b.Pkg.RemoveItem(it)
				continue
			}
			if removed > 0 {
				b.info("SAN-003", it.Path, "Removed %d script, animation or remote reference(s) from an SVG image.", removed)
			}
			b.put(it.Path, clean)
			continue
		}
		if f == "" {
			b.warn("IMG-002", it.Path, "The image %s is in an unknown format and may not display.", it.Path)
			b.checked[it.Path] = true
			continue
		}
		w, h, _, err := imaging.Config(data)
		px := int64(w) * int64(h)
		if px > b.Measured.MaxImagePixels {
			b.Measured.MaxImagePixels = px
		}
		if px > imaging.MaxPixels {
			return model.Rejectf("IMG-004", model.RejectTooLarge, "The image %s is %d megapixels; images over %d megapixels cannot be processed safely.", it.Path, px/1_000_000, imaging.MaxPixels/1_000_000)
		}
		if err != nil {
			b.warn("IMG-003", it.Path, "The image %s is damaged and may not display (%v).", it.Path, err)
			b.checked[it.Path] = true
			continue
		}
		convert := f == imaging.WebP || f == imaging.BMP || f == imaging.TIFF
		scale := max(w, h) > MaxImageSide
		if !convert && !scale {
			if mt := imaging.MediaType(f); mt != it.MediaType {
				it.Node.Set("media-type", mt)
			}
			b.checked[it.Path] = true
			continue
		}
		img, _, err := imaging.Decode(data)
		if err != nil {
			b.warn("IMG-003", it.Path, "The image %s is damaged and may not display (%v).", it.Path, err)
			b.checked[it.Path] = true
			continue
		}
		img = imaging.Fit(img, MaxImageSide, MaxImageSide)
		var out []byte
		nf := f
		switch {
		case f == imaging.JPEG:
			out, err = imaging.EncodeJPEG(img, 85)
		case f == imaging.WebP && !imaging.HasAlpha(img):
			nf = imaging.JPEG
			out, err = imaging.EncodeJPEG(img, 85)
		default:
			nf = imaging.PNG
			out, err = imaging.EncodePNG(img)
		}
		if err != nil {
			b.warn("IMG-003", it.Path, "The image %s could not be converted (%v).", it.Path, err)
			b.checked[it.Path] = true
			continue
		}
		if scale {
			b.info("IMG-005", it.Path, "Scaled %s down from %dx%d to fit %d pixels.", it.Path, w, h, MaxImageSide)
		}
		np := it.Path
		ext := map[string]string{imaging.JPEG: ".jpg", imaging.PNG: ".png"}[nf]
		if nf != f {
			stem := strings.TrimSuffix(it.Path, path.Ext(it.Path))
			np = stem + ext
			for i := 2; b.Files.Taken(np); i++ {
				np = stem + "-" + itoa(i) + ext
			}
			b.info("IMG-006", it.Path, "Converted %s to %s so the reader can display it.", it.Path, strings.ToUpper(nf))
			b.Files.Delete(it.Path)
			b.renames[it.Path] = np
			it.Node.Set("href", Relative(b.Pkg.Dir, np))
		}
		b.put(np, out)
		it.Node.Set("media-type", imaging.MediaType(nf))
	}
	return nil
}

func hasFontExt(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".ttf", ".otf", ".woff", ".woff2", ".ttc":
		return true
	}
	return false
}

func fontMagicOK(b []byte) bool {
	if len(b) < 4 {
		return false
	}
	switch string(b[:4]) {
	case "\x00\x01\x00\x00", "true", "OTTO", "wOFF", "wOF2", "ttcf", "typ1":
		return true
	}
	return false
}

// processFonts enforces font limits; obfuscated fonts are left untouched.
func (b *Book) processFonts() {
	count := 0
	for _, it := range b.Pkg.Items() {
		if !isFontType(it.MediaType) && !hasFontExt(it.Path) {
			continue
		}
		data := b.Files.Get(it.Path)
		reason := ""
		switch {
		case len(data) > MaxFontBytes:
			reason = "it is larger than 10 MB"
		case !b.DRM.ObfuscatedFonts[it.Path] && !fontMagicOK(data):
			reason = "it is not a valid font file"
		case count >= MaxFonts:
			reason = "the book has more than 30 fonts"
		}
		if reason != "" {
			b.warn("FNT-001", it.Path, "Removed the font %s because %s; the reader will use its own font instead.", it.Path, reason)
			b.Files.Delete(it.Path)
			b.Pkg.RemoveItem(it)
			continue
		}
		b.checked[it.Path] = true
		count++
	}
}

// stylesheets returns the files that are stylesheets, going by their names,
// by what the book says they are, and by how its chapters use them.
func (b *Book) stylesheets() []string {
	used := map[string]bool{}
	for _, d := range b.Docs {
		for _, name := range d.Styles {
			if real, ok := b.Files.Lookup(name); ok {
				used[real] = true
			}
		}
	}
	types := map[string]string{}
	for _, it := range b.Pkg.Items() {
		types[it.Path] = it.MediaType
	}
	var out []string
	for _, name := range b.Files.Order {
		ext := strings.ToLower(path.Ext(name))
		mt := firstNonEmpty(types[name], extTypes[ext])
		// A link can name something else by mistake.
		other := strings.HasPrefix(name, "META-INF/") || strings.Contains(mt, "xml") || strings.HasPrefix(mt, "image/") || isFontType(mt)
		if ext == ".css" || mt == "text/css" || used[name] && !other {
			out = append(out, name)
		}
	}
	return out
}

// processStylesheets sanitizes every stylesheet in the archive.
func (b *Book) processStylesheets() {
	for _, name := range b.stylesheets() {
		tooLarge := func() {
			b.warn("CSS-001", name, "Removed the stylesheet %s because it is larger than %d MB, which can crash the reader. The book may look plainer.", name, MaxStylesheetBytes>>20)
			b.put(name, nil)
		}
		if len(b.Files.Get(name)) > maxStylesheetInput {
			tooLarge()
			continue
		}
		src, _, err := ToUTF8(b.Files.Get(name))
		if err != nil {
			src = b.Files.Get(name)
		}
		dir := dirOf(name)
		rw := func(ref string) (string, bool) {
			if !isLocalRef(ref) {
				return "", isDataImage(ref) && ref != ""
			}
			frag := ""
			if i := strings.IndexByte(ref, '#'); i >= 0 {
				frag = ref[i:]
			}
			if nt, ok := b.renames[Resolve(dir, ref)]; ok {
				return Relative(dir, nt) + frag, true
			}
			return ref, true
		}
		clean, st := SanitizeCSS(src, func(ref string) (string, bool) {
			v, ok := rw(ref)
			if !ok && isDataImage(ref) {
				return ref, true
			}
			return v, ok
		})
		if len(clean) > MaxStylesheetBytes {
			tooLarge()
			continue
		}
		if st.Remote > 0 {
			b.warn("SAN-001", name, "Removed %d reference(s) to content on the internet from a stylesheet.", st.Remote)
		}
		if st.Unsafe > 0 {
			b.info("SAN-004", name, "Removed %d unsupported or unsafe rule(s) from a stylesheet.", st.Unsafe)
		}
		b.put(name, clean)
	}
}

// processDocs sanitizes every content document (listed or not).
func (b *Book) processDocs() error {
	listed := map[string]bool{}
	for _, it := range b.Pkg.Items() {
		if isContentType(it) {
			listed[it.Path] = true
		}
	}
	var names []string
	total := 0
	for _, name := range b.Files.Order {
		ext := strings.ToLower(path.Ext(name))
		if (listed[name] || ext == ".xhtml" || ext == ".html" || ext == ".htm") && !strings.HasPrefix(name, "META-INF/") {
			names = append(names, name)
			total += len(b.Files.Get(name))
		}
	}
	if total > MaxChaptersBytes {
		return model.Rejectf("EPUB-027", model.RejectTooLarge, "This book has %d MB of text in its chapters; the limit is %d MB.", total>>20, MaxChaptersBytes>>20)
	}
	for _, name := range names {
		d, findings, err := SanitizeDoc(name, b.Files.Get(name), b.renames)
		if err != nil {
			return err
		}
		b.Findings = append(b.Findings, findings...)
		b.put(name, d.Bytes)
		if listed[name] {
			b.Docs[name] = d
		}
		b.Measured.MaxXHTMLBytes = max(b.Measured.MaxXHTMLBytes, int64(len(d.Bytes)))
		b.Measured.MaxDOMNodes = max(b.Measured.MaxDOMNodes, int64(d.Nodes))
		b.Measured.MaxDOMDepth = max(b.Measured.MaxDOMDepth, int64(d.Depth))
	}
	return nil
}

// SpineTexts returns the text of each chapter for fingerprinting. A chapter
// that the reading order repeats counts once.
func (b *Book) SpineTexts() []SpineText {
	var out []SpineText
	seen := map[string]bool{}
	for _, it := range b.Pkg.SpineItems() {
		d := b.Docs[it.Path]
		if d == nil || seen[it.Path] {
			continue
		}
		seen[it.Path] = true
		out = append(out, SpineText{Href: Relative(b.Pkg.Dir, it.Path), Paragraphs: d.Paragraphs, Markup: d.Bytes})
	}
	return out
}

// findCover locates the cover image and marks it the way Nickel and Adobe expect.
func (b *Book) findCover() {
	isImage := func(it *Item) bool {
		return it != nil && strings.HasPrefix(it.MediaType, "image/") && it.MediaType != "image/svg+xml"
	}
	var cover *Item
	for _, it := range b.Pkg.Items() {
		if it.HasProperty("cover-image") && isImage(it) {
			cover = it
			break
		}
	}
	if cover == nil {
		if id := b.Pkg.MetaName("cover"); id != "" {
			if it := b.Pkg.ItemByID(id); isImage(it) {
				cover = it
			} else if it == nil {
				if it2 := b.Pkg.ItemByPath(Resolve(b.Pkg.Dir, id)); isImage(it2) {
					cover = it2
				}
			} else if d := b.Docs[it.Path]; d != nil && len(d.Images) > 0 {
				cover = b.Pkg.ItemByPath(d.Images[0])
			}
		}
	}
	if cover == nil {
		for _, ref := range b.Pkg.Root.FindAll("", "reference") {
			if !strings.EqualFold(ref.Get("type"), "cover") {
				continue
			}
			target := Resolve(b.Pkg.Dir, ref.Get("href"))
			if it := b.Pkg.ItemByPath(target); isImage(it) {
				cover = it
			} else if d := b.Docs[target]; d != nil && len(d.Images) > 0 {
				cover = b.Pkg.ItemByPath(d.Images[0])
			}
			break
		}
	}
	if cover == nil {
		var cands []*Item
		for _, it := range b.Pkg.Items() {
			if isImage(it) && (strings.Contains(strings.ToLower(it.ID), "cover") || strings.Contains(strings.ToLower(path.Base(it.Path)), "cover")) {
				cands = append(cands, it)
			}
		}
		sort.SliceStable(cands, func(i, j int) bool { return len(b.Files.Get(cands[i].Path)) > len(b.Files.Get(cands[j].Path)) })
		if len(cands) > 0 {
			cover = cands[0]
		}
	}
	if cover == nil {
		if sp := b.Pkg.SpineItems(); len(sp) > 0 {
			if d := b.Docs[sp[0].Path]; d != nil && d.TextChars < 300 && len(d.Images) > 0 {
				if it := b.Pkg.ItemByPath(d.Images[0]); isImage(it) {
					cover = it
				}
			}
		}
	}
	if cover == nil || !isImage(cover) {
		return
	}
	b.CoverPath = cover.Path
	cover.Node.Set("properties", "cover-image")
	if b.Pkg.MetaName("cover") != cover.ID {
		b.Pkg.SetMetaName("cover", cover.ID)
	}
}

// fixPackage takes out what leads nowhere, and makes sure the package can
// carry the hub's identifier.
func (b *Book) fixPackage() {
	b.dropDeadReferences()
	if b.Pkg.UniqueIdentifier() == nil {
		b.Pkg.Root.Set("unique-identifier", BookIDElementID)
		b.info("EPUB-025", b.Pkg.Path, "The book had no unique identifier; it now uses its ebook_sync identifier.")
	}
	if b.Pkg.Version != "2.0" && !strings.HasPrefix(b.Pkg.Version, "3") {
		b.warn("EPUB-026", b.Pkg.Path, "Unusual EPUB version %q.", b.Pkg.Version)
	}
}
