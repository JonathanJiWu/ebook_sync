package pairing

import (
	"bytes"
	"maps"
	"strings"
	"testing"
)

// FuzzSetKeys checks the conf edits that pairing and unpairing make on the
// user's Kobo against qtRead, a port of the reader the Kobo uses:
//
//   - parseLines reads every file it claims to read as Qt 5.2.1 does;
//   - an edit that passes the checks made before writing changes, as the
//     Kobo reads the file, exactly the keys it sets and nothing else;
//   - for every file CheckConf accepts, an endpoint with nothing QSettings
//     reads specially passes those checks, reads back once, and writing it
//     again changes nothing;
//   - putting the original value back (as unpair does) restores the file
//     byte for byte whenever the section was there with a canonical key
//     line.
func FuzzSetKeys(f *testing.F) {
	for _, c := range qtReadingCases {
		f.Add([]byte(c), "http://192.168.1.2:28765/kobo/abc")
	}
	f.Add([]byte("[OneStoreServices]\r\napi_endpoint = old \r\n[Other]\r\napi_endpoint=keep\r\n"), "x")
	f.Add([]byte("[A]\nk=v\n[OneStoreServices]"), "x")
	f.Add([]byte("[OneStoreServices]\nother=1\n[B]\n[OneStoreServices]\napi_endpoint=two blocks\n"), "x")
	f.Add([]byte("no sections at all"), "x")
	f.Add([]byte("[OneStoreServices] ; note\n;api_endpoint=comment\nk=\"a;b\"\napi_endpoint=v ; note\n"), "z")
	f.Add([]byte("[OneStoreServices]\napi_endpoint=a ;c\n  k=v\n"), "z")
	f.Add([]byte("[A]\nk=\"open\n[OneStoreServices]\napi_endpoint=v\n"), "z")
	f.Add([]byte("[A]\nk=v\\\n[OneStoreServices]\r\napi_endpoint=v\r"), "z")
	f.Add([]byte("[A]\n[OneStoreServices]\napi_endpoint=v\n"), "a;b")
	f.Add([]byte{}, "")
	f.Fuzz(func(t *testing.T, conf []byte, value string) {
		if strings.ContainsAny(value, "\r\n") {
			return // an endpoint is one line
		}
		if modelReads(conf) {
			if got, want := modelRead(conf), qtRead(conf); !maps.Equal(got, want) {
				t.Fatalf("parseLines reads %q\nQt 5.2.1 reads   %q\nin: %q", got, want, conf)
			}
		}

		// What the checks let through does on the Kobo exactly what it
		// says, for a pairing edit and for an unpairing one.
		const key = "api_endpoint"
		pair := map[string]*string{key: &value}
		unpair := map[string]*string{key: &value, "image_host": nil, "image_url_template": &value}
		for _, set := range []map[string]*string{pair, unpair} {
			out := SetKeys(conf, Section, set)
			if checkEdit(conf, out, set) != nil {
				continue
			}
			want := qtRead(conf)
			for k, v := range set {
				if v == nil {
					delete(want, Section+"/"+k)
				} else {
					want[Section+"/"+k] = *v
				}
			}
			if got := qtRead(out); !maps.Equal(got, want) {
				t.Fatalf("an edit that passed the checks reads, on the Kobo, as\n%q\nwant\n%q\nin:  %q\nout: %q", got, want, conf, out)
			}
		}

		out := SetKeys(conf, Section, pair)
		if CheckConf(conf) == nil && !strings.ContainsAny(value, ";\"\\\x00") {
			for _, set := range []map[string]*string{pair, unpair} {
				if err := checkEdit(conf, SetKeys(conf, Section, set), set); err != nil {
					t.Fatalf("an edit of a good file failed the checks: %v\nset: %v\nin:  %q", err, set, conf)
				}
			}
			if got, n := GetKey(out, Section, key); got != value || n != 1 {
				t.Fatalf("after SetKeys the key reads %q (%d times), want %q once\nin:  %q\nout: %q", got, n, value, conf, out)
			}
			if again := SetKeys(out, Section, pair); !bytes.Equal(again, out) {
				t.Fatalf("setting the same value again changed the file:\n%q\n%q", out, again)
			}
		}

		orig, n := GetKey(conf, Section, key)
		if CheckConf(conf) != nil || n > 1 || !canonical(conf, key, orig, n) {
			return
		}
		var restore *string
		if n == 1 {
			restore = &orig
		}
		if back := SetKeys(out, Section, map[string]*string{key: restore}); !bytes.Equal(back, conf) {
			t.Fatalf("restoring the original value did not restore the file:\nin:   %q\nout:  %q\nback: %q", conf, out, back)
		}
	})
}

// canonical reports whether conf has the section with a newline-terminated
// header and, if the key is there (n == 1), a line exactly "key=value"
// followed by a line end: the form a restore reproduces byte for byte.
func canonical(conf []byte, key, value string, n int) bool {
	cur, header := "", false
	for _, ln := range parseLines(conf) {
		if ln.header {
			if ln.section == Section && !header {
				if !bytes.HasSuffix(ln.raw, []byte("\n")) {
					return false
				}
				header = true
			}
			cur = ln.section
			continue
		}
		if cur == Section && n == 1 && ln.hasKey && ln.key == key {
			return string(ln.body) == key+"="+value && len(ln.raw) > len(ln.body)
		}
	}
	return header && n == 0
}
