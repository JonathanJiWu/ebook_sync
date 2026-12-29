package epub

import (
	"bytes"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/JonathanJiWu/ebook_sync/internal/imaging"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
)

// Font obfuscation algorithms (not DRM: the key is the book's own identifier).
const (
	algIDPFObfuscation  = "http://www.idpf.org/2008/embedding"
	algAdobeObfuscation = "http://ns.adobe.com/pdf/enc#RC"
)

// DRMResult describes protection found in an EPUB.
type DRMResult struct {
	Status          string          // "none" or "font_obfuscation_only"
	ObfuscatedFonts map[string]bool // zip paths
}

// The message does not say how to get around the protection (plan, D5).
const drmMessage = "This book is copy-protected (%s), so ebook_sync cannot send it. A book that you bought from Kobo is already in your Kobo library."

// DetectDRM inspects an EPUB for DRM and rejects protected books. Font
// obfuscation alone is allowed.
func DetectDRM(files *Files, pkg *Package) (DRMResult, error) {
	res := DRMResult{Status: "none", ObfuscatedFonts: map[string]bool{}}
	if files.Has("META-INF/rights.xml") {
		return res, model.Rejectf("DRM-001", model.RejectDRM, drmMessage, "Adobe DRM")
	}
	if files.Has("META-INF/license.lcpl") {
		return res, model.Rejectf("DRM-002", model.RejectDRM, drmMessage, "Readium LCP")
	}
	if files.Has("META-INF/sinf.xml") {
		return res, model.Rejectf("DRM-003", model.RejectDRM, drmMessage, "Apple FairPlay")
	}
	if enc := files.Get("META-INF/encryption.xml"); enc != nil {
		doc, err := ParseXML(enc)
		var protected []*XNode
		if err == nil {
			protected = doc.FindAll("", "EncryptedData")
		}
		if err != nil || len(protected) == 0 && bytes.Contains(enc, []byte("EncryptedData")) {
			return res, model.Rejectf("DRM-004", model.RejectDRM, drmMessage, "its list of encrypted files cannot be read")
		}
		fonts := map[string]bool{}
		for _, it := range pkg.Items() {
			if isFontType(it.MediaType) {
				fonts[it.Path] = true
			}
		}
		for _, ed := range protected {
			alg := ""
			if m := ed.Find("", "EncryptionMethod"); m != nil {
				alg = m.Get("Algorithm")
			}
			uri := ""
			if cr := ed.Find("", "CipherReference"); cr != nil {
				uri = cr.Get("URI")
			}
			target := Resolve("", uri)
			if (alg == algIDPFObfuscation || alg == algAdobeObfuscation) && (fonts[target] || hasFontExt(target)) {
				res.ObfuscatedFonts[target] = true
				continue
			}
			return res, model.Rejectf("DRM-005", model.RejectDRM, drmMessage, path.Base(target)+" is encrypted")
		}
		if len(res.ObfuscatedFonts) > 0 {
			res.Status = "font_obfuscation_only"
		}
	}
	// Kobo store KEPUBs keep the container readable but encrypt the chapters.
	for _, it := range pkg.SpineItems() {
		// The reading order can have pictures in it.
		if data := files.Get(it.Path); isContentType(it) && imaging.Sniff(data) == "" && looksEncrypted(data) {
			return res, model.Rejectf("DRM-006", model.RejectDRM, drmMessage, "its chapters are encrypted, as in books from the Kobo store")
		}
	}
	return res, nil
}

func isFontType(mt string) bool {
	return strings.HasPrefix(mt, "font/") || strings.Contains(mt, "font") || mt == "application/vnd.ms-opentype"
}

// looksEncrypted reports whether a chapter is noise. About a tenth of that are
// control characters, which a text does not have in any encoding but UTF-16.
func looksEncrypted(b []byte) bool {
	if _, ok := utf16Order(b); ok {
		return false
	}
	n := min(len(b), 1024)
	if n < 64 {
		return false
	}
	head := b[:n]
	if utf8.Valid(head[:n-4]) {
		return false
	}
	bad := 0
	for _, c := range head {
		if c < 0x09 || (c > 0x0D && c < 0x20) {
			bad++
		}
	}
	return bad > n/20
}
