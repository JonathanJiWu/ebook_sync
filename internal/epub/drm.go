package epub

import (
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

const drmMessage = "This book is DRM-protected (%s). ebook_sync only syncs books you can open freely; remove the protection with software you are entitled to use, or buy a DRM-free copy."

// DetectDRM inspects an EPUB for DRM and rejects protected books. Font
// obfuscation alone is allowed.
func DetectDRM(files *Files, pkg *Package) (DRMResult, error) {
	res := DRMResult{Status: "none", ObfuscatedFonts: map[string]bool{}}
	if files.Has("META-INF/rights.xml") {
		return res, model.Rejectf("DRM-001", model.RejectDRM, drmMessage, "Adobe ADEPT")
	}
	if files.Has("META-INF/license.lcpl") {
		return res, model.Rejectf("DRM-002", model.RejectDRM, drmMessage, "Readium LCP")
	}
	if files.Has("META-INF/sinf.xml") {
		return res, model.Rejectf("DRM-003", model.RejectDRM, drmMessage, "Apple FairPlay")
	}
	if enc := files.Get("META-INF/encryption.xml"); enc != nil {
		doc, err := ParseXML(enc)
		if err != nil {
			return res, model.Rejectf("DRM-004", model.RejectDRM, drmMessage, "unreadable encryption manifest")
		}
		fonts := map[string]bool{}
		for _, it := range pkg.Items() {
			if isFontType(it.MediaType) {
				fonts[it.Path] = true
			}
		}
		for _, ed := range doc.FindAll("", "EncryptedData") {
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
			return res, model.Rejectf("DRM-005", model.RejectDRM, drmMessage, "encrypted "+path.Base(target))
		}
		if len(res.ObfuscatedFonts) > 0 {
			res.Status = "font_obfuscation_only"
		}
	}
	// Kobo store KEPUBs keep the container readable but encrypt the chapters.
	for _, it := range pkg.SpineItems() {
		data := files.Get(it.Path)
		if data == nil || imaging.Sniff(data) != "" {
			continue // the reading order can have pictures in it
		}
		if looksEncrypted(data) {
			return res, model.Rejectf("DRM-006", model.RejectDRM, drmMessage, "encrypted chapters, as in Kobo store books")
		}
		break
	}
	return res, nil
}

func isFontType(mt string) bool {
	return strings.HasPrefix(mt, "font/") || strings.Contains(mt, "font") || mt == "application/vnd.ms-opentype"
}

// looksEncrypted reports whether a markup file is binary noise.
func looksEncrypted(b []byte) bool {
	n := min(len(b), 1024)
	if n < 64 {
		return false
	}
	head := b[:n]
	if utf8.Valid(head[:max(0, n-4)]) {
		return false
	}
	bad := 0
	for _, c := range head {
		if c < 0x09 || (c > 0x0D && c < 0x20) {
			bad++
		}
	}
	return bad > n/10 && !strings.Contains(string(head), "<")
}
