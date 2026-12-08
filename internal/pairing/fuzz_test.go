package pairing

import (
	"bytes"
	"strings"
	"testing"
)

// FuzzSetKeys checks the conf edit that pairing makes on the user's Kobo:
// the endpoint reads back as written, exactly once; writing it again changes
// nothing; and putting the original value back (as unpair does) restores the
// file byte for byte whenever the section was there with a canonical key line.
func FuzzSetKeys(f *testing.F) {
	f.Add([]byte(stockConf), "http://192.168.1.2:28765/kobo/abc")
	f.Add([]byte("[OneStoreServices]\napi_endpoint=a\napi_endpoint=b\n"), "x")
	f.Add([]byte("[OneStoreServices]\r\napi_endpoint = old \r\n[Other]\r\napi_endpoint=keep\r\n"), "x")
	f.Add([]byte("[A]\nk=v\n[OneStoreServices]"), "x")
	f.Add([]byte("[OneStoreServices]\nother=1\n[B]\n[OneStoreServices]\napi_endpoint=two blocks\n"), "x")
	f.Add([]byte("no sections at all"), "x")
	f.Add([]byte("\xef\xbb\xbf[OneStoreServices]\napi_endpoint=bom\n"), "y")
	f.Add([]byte{}, "")
	f.Fuzz(func(t *testing.T, conf []byte, value string) {
		if strings.ContainsAny(value, "\r\n") {
			return // an endpoint is one line
		}
		const key = "api_endpoint"
		set := func(b []byte, v *string) []byte { return SetKeys(b, Section, map[string]*string{key: v}) }

		out := set(conf, &value)
		if got, n := GetKey(out, Section, key); got != value || n != 1 {
			t.Fatalf("after SetKeys the key reads %q (%d times), want %q once\nin:  %q\nout: %q", got, n, value, conf, out)
		}
		if again := set(out, &value); !bytes.Equal(again, out) {
			t.Fatalf("setting the same value again changed the file:\n%q\n%q", out, again)
		}

		orig, n := GetKey(conf, Section, key)
		if n > 1 || !canonical(conf, key, orig, n) {
			return
		}
		var restore *string
		if n == 1 {
			restore = &orig
		}
		if back := set(out, restore); !bytes.Equal(back, conf) {
			t.Fatalf("restoring the original value did not restore the file:\nin:   %q\nout:  %q\nback: %q", conf, out, back)
		}
	})
}

// canonical reports whether conf has the section with a newline-terminated
// header and, if the key is there (n == 1), a line exactly "key=value"
// followed by a line end: the form a restore reproduces byte for byte.
func canonical(conf []byte, key, value string, n int) bool {
	cur, header := "", false
	for _, l := range splitLines(conf) {
		if s, ok := sectionName(l); ok {
			if s == Section && !header {
				if !bytes.HasSuffix(l, []byte("\n")) {
					return false
				}
				header = true
			}
			cur = s
			continue
		}
		if cur == Section && n == 1 {
			if k, ok := keyOf(l); ok && k == key {
				return string(lineBody(l)) == key+"="+value && len(l) > len(lineBody(l))
			}
		}
	}
	return header && n == 0
}
