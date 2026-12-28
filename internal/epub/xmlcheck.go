package epub

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
)

// CheckXML reads a finished XML document the way the strictest reader does,
// which stops at the first fault. It returns that fault.
func CheckXML(r io.Reader) error {
	d := xml.NewDecoder(r)
	type element struct {
		name     xml.Name
		declared []xml.Attr
	}
	var open []element
	roots := 0
	namespaces := map[string][]string{"xml": {NSXML}} // of each prefix, the innermost last
	lookup := func(prefix string) (string, bool) {
		if ns := namespaces[prefix]; len(ns) > 0 {
			return ns[len(ns)-1], true
		}
		return "", prefix == ""
	}
	for first := true; ; first = false {
		tok, err := d.RawToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		line, _ := d.InputPos()
		fault := func(format string, args ...any) error {
			return fmt.Errorf("line %d: "+format, append([]any{line}, args...)...)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if len(open) == 0 {
				if roots++; roots > 1 {
					return fault("a second document begins")
				}
			}
			e := element{name: t.Name}
			for _, a := range t.Attr {
				switch {
				case a.Name.Space == "xmlns" && !namespaceOK(a.Name.Local, a.Value), a.Name.Space == "" && a.Name.Local == "xmlns" && a.Value != "" && !namespaceOK("", a.Value):
					return fault("%q cannot be a namespace", a.Value)
				case a.Name.Space == "xmlns":
					e.declared = append(e.declared, a)
				case a.Name.Space == "" && a.Name.Local == "xmlns":
					e.declared = append(e.declared, xml.Attr{Value: a.Value})
				}
			}
			for _, a := range e.declared {
				namespaces[a.Name.Local] = append(namespaces[a.Name.Local], a.Value)
			}
			if _, ok := lookup(t.Name.Space); !ok || strings.Contains(t.Name.Local, ":") {
				return fault("the prefix of <%s:%s> is not declared", t.Name.Space, t.Name.Local)
			}
			seen := map[xml.Name]bool{}
			for _, a := range t.Attr {
				name := a.Name
				if name.Space != "" && name.Space != "xmlns" {
					ns, ok := lookup(name.Space)
					if !ok {
						return fault("the prefix of %s:%s is not declared", name.Space, name.Local)
					}
					name.Space = ns
				}
				if strings.Contains(name.Local, ":") {
					return fault("%s is no name", name.Local)
				}
				if seen[name] {
					return fault("the attribute %s comes twice", name.Local)
				}
				seen[name] = true
			}
			open = append(open, e)
		case xml.EndElement:
			if len(open) == 0 || open[len(open)-1].name != t.Name {
				return fault("</%s> closes nothing", t.Name.Local)
			}
			for _, a := range open[len(open)-1].declared {
				ns := namespaces[a.Name.Local]
				namespaces[a.Name.Local] = ns[:len(ns)-1]
			}
			open = open[:len(open)-1]
		case xml.CharData:
			if len(open) == 0 && len(bytes.TrimSpace(t)) > 0 {
				return fault("text outside the document")
			}
		case xml.ProcInst:
			if strings.EqualFold(t.Target, "xml") && !first {
				return fault("an XML declaration that is not at the start")
			}
		}
	}
	switch {
	case len(open) > 0:
		return fmt.Errorf("<%s> is not closed", open[len(open)-1].name.Local)
	case roots == 0:
		return errors.New("there is nothing in it")
	}
	return nil
}
