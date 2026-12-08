package pairing

import (
	"bytes"
	"slices"
	"strings"
)

// Section is the conf section that holds the sync endpoint (plan P6).
const Section = "OneStoreServices"

// Keys the hub changes, directly or through initialization (P10). Unpairing
// restores all of them.
var RestoreKeys = []string{"api_endpoint", "image_host", "image_url_template", "image_url_quality_template"}

func splitLines(b []byte) [][]byte {
	if len(b) == 0 {
		return nil
	}
	return bytes.SplitAfter(b, []byte("\n"))
}

func lineBody(l []byte) []byte { return bytes.TrimRight(l, "\r\n") }

func sectionName(l []byte) (string, bool) {
	t := bytes.TrimSpace(lineBody(l))
	if len(t) >= 2 && t[0] == '[' && t[len(t)-1] == ']' {
		return string(t[1 : len(t)-1]), true
	}
	return "", false
}

func keyOf(l []byte) (string, bool) {
	t := lineBody(l)
	i := bytes.IndexByte(t, '=')
	if i < 0 {
		return "", false
	}
	return string(bytes.TrimSpace(t[:i])), true
}

// GetKey returns a key's value in a section, and how many times it occurs.
func GetKey(conf []byte, section, key string) (string, int) {
	cur, val, n := "", "", 0
	for _, l := range splitLines(conf) {
		if s, ok := sectionName(l); ok {
			cur = s
			continue
		}
		if cur != section {
			continue
		}
		if k, ok := keyOf(l); ok && k == key {
			if n == 0 {
				t := lineBody(l)
				val = string(t[bytes.IndexByte(t, '=')+1:])
			}
			n++
		}
	}
	return val, n
}

// SetKeys sets (non-nil) or deletes (nil) keys in one section and leaves
// every other byte of the file untouched. A key that occurs more than once
// in the section is collapsed to one line. Missing keys are added right
// after the section header; a missing section is appended.
func SetKeys(conf []byte, section string, set map[string]*string) []byte {
	eol := "\n"
	if bytes.Contains(conf, []byte("\r\n")) {
		eol = "\r\n"
	}
	lines := splitLines(conf)
	var out bytes.Buffer
	cur := ""
	written := map[string]bool{}
	found := false
	headerAt := -1 // output offset right after the section header
	for _, l := range lines {
		if s, ok := sectionName(l); ok {
			cur = s
			out.Write(l)
			if s == section && !found {
				found = true
				if !bytes.HasSuffix(l, []byte("\n")) {
					out.WriteString(eol)
				}
				headerAt = out.Len()
			}
			continue
		}
		if cur == section {
			if k, ok := keyOf(l); ok {
				if v, managed := set[k]; managed {
					if v != nil && !written[k] {
						term := l[len(lineBody(l)):]
						if len(term) == 0 {
							term = []byte(eol)
						}
						out.WriteString(k + "=" + *v)
						out.Write(term)
					}
					written[k] = true
					continue
				}
			}
		}
		out.Write(l)
	}
	var missing []string
	for k, v := range set {
		if v != nil && !written[k] {
			missing = append(missing, k)
		}
	}
	if len(missing) == 0 {
		return out.Bytes()
	}
	slices.Sort(missing)
	var add strings.Builder
	for _, k := range missing {
		add.WriteString(k + "=" + *set[k] + eol)
	}
	b := out.Bytes()
	if headerAt >= 0 {
		return append(b[:headerAt:headerAt], append([]byte(add.String()), b[headerAt:]...)...)
	}
	if len(b) > 0 && !bytes.HasSuffix(b, []byte("\n")) {
		b = append(b, eol...)
	}
	return append(b, []byte("["+section+"]"+eol+add.String())...)
}
