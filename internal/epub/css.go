package epub

import (
	"bytes"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/tdewolff/parse/v2"
	"github.com/tdewolff/parse/v2/css"
)

// refRewriter maps a reference found in a document to the value to write
// instead. ok=false means the reference must not be loaded (remote or unsafe).
type refRewriter func(ref string) (string, bool)

// cssStats counts what SanitizeCSS removed: references to the internet, what
// readers cannot or must not use, and pieces that mean nothing.
type cssStats struct {
	Remote, Unsafe, Broken int
}

// removed counts a reference that was removed.
func (st *cssStats) removed(ref string) {
	if isOnline(ref) {
		st.Remote++
	} else {
		st.Unsafe++
	}
}

// removedURL stands in for a url() that was removed.
const removedURL = "data:,"

// SanitizeCSS removes everything from a stylesheet (or inline style) that could
// load remote content, run code or misbehave on e-ink: @import, @charset,
// @keyframes, remote url()s, expression(), behavior, -moz-binding and
// position: fixed. Local url()s are passed through rewrite.
func SanitizeCSS(src []byte, rewrite refRewriter) ([]byte, cssStats) {
	out, st := sanitizeCSS(src, rewrite)
	// What is left could read differently now that something is gone. Then it
	// is cleaned again.
	for found, tries := st, 0; found != (cssStats{}); tries++ {
		if tries == 3 {
			return nil, st
		}
		out, found = sanitizeCSS(out, func(ref string) (string, bool) { return localRef("", ref, nil) })
	}
	return out, st
}

// Functions that load what a plain string names, or that run code.
var cssDropFunctions = map[string]bool{
	"expression(": true, "image-set(": true, "-webkit-image-set(": true, "image(": true, "src(": true,
	"element(": true, "-moz-element(": true,
}

func sanitizeCSS(src []byte, rewrite refRewriter) ([]byte, cssStats) {
	var st cssStats
	src = bytes.ReplaceAll(src, []byte("<![CDATA["), nil)
	src = bytes.ReplaceAll(src, []byte("]]>"), nil)
	l := css.NewLexer(parse.NewInputBytes(src))
	var out bytes.Buffer
	var (
		prop       string // property of the current declaration
		lastIdent  string // last identifier seen in the current declaration
		identAt    int    // where that identifier starts in out
		skipDecl   bool   // dropping tokens until ; or }
		skipStmt   bool   // dropping an at-rule until ; (or its block)
		importing  bool   // the at-rule is an @import whose address is still to come
		skipBlock  int    // >0 while dropping a block; counts brace depth
		awaitBlock bool   // dropping an at-rule prelude, then its block
		nsRule     bool   // inside @namespace, whose url() is a name, not a fetch
	)
	// gap keeps what comes before and after a dropped piece apart: together
	// they could mean something else.
	gap := func() {
		if b := out.Bytes(); len(b) > 0 && b[len(b)-1] != ' ' {
			out.WriteByte(' ')
		}
	}
	writeURL := func(ref string) {
		switch v, ok := rewrite(ref); {
		case nsRule, ref == removedURL:
			out.WriteString(`url("` + cssEscapeString(ref) + `")`)
		case ok:
			out.WriteString(`url("` + cssEscapeString(v) + `")`)
		default:
			st.removed(ref)
			out.WriteString(`url("` + removedURL + `")`)
		}
	}
	// arguments reads up to the parenthesis that closes a function.
	arguments := func() string {
		var args strings.Builder
		for depth := 1; ; {
			tt, data := l.Next()
			switch tt {
			case css.ErrorToken:
				return args.String()
			case css.LeftParenthesisToken, css.FunctionToken:
				depth++
			case css.RightParenthesisToken:
				depth--
			}
			if depth == 0 {
				return args.String()
			}
			args.Write(data)
		}
	}
	for {
		tt, data := l.Next()
		if tt == css.ErrorToken {
			break
		}
		if skipBlock > 0 {
			switch tt {
			case css.LeftBraceToken:
				skipBlock++
			case css.RightBraceToken:
				skipBlock--
			}
			continue
		}
		if awaitBlock {
			switch tt {
			case css.LeftBraceToken:
				awaitBlock = false
				skipBlock = 1
			case css.SemicolonToken:
				awaitBlock = false
			}
			continue
		}
		if skipStmt {
			switch tt {
			case css.StringToken, css.URLToken:
				if importing {
					importing = false
					if tt == css.StringToken {
						st.removed(unquoteCSSString(string(data)))
					} else {
						st.removed(unquoteCSSURL(string(data)))
					}
				}
			case css.SemicolonToken:
				skipStmt = false
			case css.LeftBraceToken:
				skipStmt = false
				skipBlock = 1
			}
			continue
		}
		if skipDecl {
			switch tt {
			case css.SemicolonToken:
				skipDecl = false
			case css.RightBraceToken:
				skipDecl = false
				out.Write(data)
			}
			continue
		}
		switch tt {
		case css.AtKeywordToken:
			switch kw := cssName(data); {
			case kw == "@import", kw == "@charset":
				st.Broken++ // until its address says more
				skipStmt, importing = true, kw == "@import"
				gap()
				continue
			case strings.HasSuffix(kw, "keyframes"):
				st.Unsafe++
				awaitBlock = true
				gap()
				continue
			case kw == "@namespace":
				nsRule = true
			}
		case css.URLToken:
			writeURL(unquoteCSSURL(string(data)))
			continue
		case css.BadURLToken, css.BadStringToken, css.CDOToken, css.CDCToken:
			st.Broken++
			gap()
			continue
		case css.FunctionToken:
			fn := cssName(data)
			if fn == "url(" {
				// The name is written with escapes. Not every program reads what comes
				// next in the same way, so none may get to see the original.
				st.Broken++
				writeURL(unquoteCSSURL("(" + arguments() + ")"))
				continue
			}
			if cssDropFunctions[fn] {
				st.Unsafe++
				arguments()
				out.WriteString("none")
				continue
			}
		case css.IdentToken:
			lastIdent, identAt = cssName(data), out.Len()
			if prop == "position" && lastIdent == "fixed" {
				out.WriteString("static")
				continue
			}
		case css.ColonToken:
			if prop == "" && lastIdent != "" {
				prop = lastIdent
				if prop == "behavior" || prop == "-moz-binding" || prop == "-ms-behavior" {
					st.Unsafe++
					skipDecl = true
					out.Truncate(identAt)
					prop, lastIdent = "", ""
					continue
				}
			}
		case css.SemicolonToken, css.LeftBraceToken, css.RightBraceToken:
			prop, lastIdent, nsRule = "", "", false
		}
		out.Write(data)
	}
	res := out.Bytes()
	if bytes.ContainsAny(res, "<&") {
		// Keep the stylesheet well-formed when it is embedded in XHTML.
		res = bytes.ReplaceAll(res, []byte("<"), []byte(`\3c `))
		res = bytes.ReplaceAll(res, []byte("&"), []byte(`\26 `))
	}
	return bytes.ReplaceAll(res, []byte("]]>"), []byte("]] >")), st
}

// cssName returns the name that a token stands for: lower case, and without
// escapes such as \75 for u.
func cssName(tok []byte) string { return strings.ToLower(unescapeCSS(string(tok))) }

func unquoteCSSURL(tok string) string {
	s := tok
	if i := strings.IndexByte(s, '('); i >= 0 {
		s = s[i+1:]
	}
	s = strings.TrimSuffix(s, ")")
	s = strings.TrimSpace(s)
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') {
		return unquoteCSSString(s)
	}
	return unescapeCSS(s)
}

func unquoteCSSString(s string) string {
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		s = s[1 : len(s)-1]
	} else if len(s) >= 1 && (s[0] == '"' || s[0] == '\'') {
		s = s[1:]
	}
	return unescapeCSS(s)
}

// unescapeCSS replaces escapes with the characters they stand for.
func unescapeCSS(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' || i+1 >= len(s) {
			b.WriteByte(c)
			continue
		}
		i++
		j := i
		for j < len(s) && j-i < 6 && isHex(s[j]) {
			j++
		}
		if j > i {
			var r rune
			for _, h := range s[i:j] {
				r = r*16 + rune(hexVal(byte(h)))
			}
			if r == 0 {
				r = utf8.RuneError
			}
			b.WriteRune(r)
			switch {
			case strings.HasPrefix(s[j:], "\r\n"):
				j += 2
			case j < len(s) && strings.IndexByte(" \t\n\r\f", s[j]) >= 0:
				j++
			}
			i = j - 1
			continue
		}
		switch s[i] {
		case '\r', '\n', '\f': // a string goes on in the next line
			if strings.HasPrefix(s[i:], "\r\n") {
				i++
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func hexVal(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	default:
		return int(c-'A') + 10
	}
}

// cssEscapeString returns s as it can stand between double quotes in a style
// sheet that is part of a chapter: with escapes for what ends the string, and
// for what XML forbids.
func cssEscapeString(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\r':
		case r == '"', r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < ' ' && r != '\t', r == '<', r == '&', r == 0xFFFE, r == 0xFFFF:
			fmt.Fprintf(&b, `\%x `, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
