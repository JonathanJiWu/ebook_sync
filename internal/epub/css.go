package epub

import (
	"bytes"
	"strings"

	"github.com/tdewolff/parse/v2"
	"github.com/tdewolff/parse/v2/css"
)

// refRewriter maps a reference found in a document to the value to write
// instead. ok=false means the reference must not be loaded (remote or unsafe).
type refRewriter func(ref string) (string, bool)

// cssStats counts what SanitizeCSS removed.
type cssStats struct {
	Remote, Imports, Unsafe int
}

// SanitizeCSS removes everything from a stylesheet (or inline style) that could
// load remote content, run code or misbehave on e-ink: @import, @charset,
// @keyframes, remote url()s, expression(), behavior, -moz-binding and
// position: fixed. Local url()s are passed through rewrite.
func SanitizeCSS(src []byte, rewrite refRewriter) ([]byte, cssStats) {
	var st cssStats
	src = bytes.ReplaceAll(src, []byte("<![CDATA["), nil)
	src = bytes.ReplaceAll(src, []byte("]]>"), nil)
	l := css.NewLexer(parse.NewInputBytes(src))
	var out bytes.Buffer
	var (
		prop       string // property of the current declaration (lower case)
		lastIdent  string // last identifier seen in the current declaration
		skipDecl   bool   // dropping tokens until ; or }
		skipStmt   bool   // dropping an at-rule until ; (or its block)
		skipBlock  int    // >0 while dropping a block; counts brace depth
		awaitBlock bool   // dropping an at-rule prelude, then its block
		nsRule     bool   // inside @namespace, whose url() is a name, not a fetch
	)
	writeURL := func(ref string) {
		if nsRule {
			out.WriteString(`url("` + cssEscapeString(ref) + `")`)
			return
		}
		if v, ok := rewrite(ref); ok {
			out.WriteString(`url("` + cssEscapeString(v) + `")`)
		} else {
			st.Remote++
			out.WriteString(`url("data:,")`)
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
			kw := strings.ToLower(string(data))
			switch {
			case kw == "@import":
				st.Imports++
				skipStmt = true
				continue
			case kw == "@charset":
				skipStmt = true
				continue
			case strings.HasSuffix(kw, "keyframes"):
				st.Unsafe++
				awaitBlock = true
				continue
			case kw == "@namespace":
				nsRule = true
			}
		case css.URLToken:
			writeURL(unquoteCSSURL(string(data)))
			continue
		case css.BadURLToken, css.BadStringToken, css.CDOToken, css.CDCToken:
			continue
		case css.FunctionToken:
			fn := strings.ToLower(string(data))
			switch fn {
			case "url(":
				ref := ""
				for {
					t2, d2 := l.Next()
					if t2 == css.ErrorToken || t2 == css.RightParenthesisToken {
						break
					}
					if t2 == css.StringToken {
						ref = unquoteCSSString(string(d2))
					}
				}
				writeURL(ref)
				continue
			case "expression(", "image-set(", "-webkit-image-set(", "element(", "-moz-element(":
				st.Unsafe++
				depth := 1
				for depth > 0 {
					t2, _ := l.Next()
					switch t2 {
					case css.ErrorToken:
						depth = 0
					case css.LeftParenthesisToken, css.FunctionToken:
						depth++
					case css.RightParenthesisToken:
						depth--
					}
				}
				out.WriteString("none")
				continue
			}
		case css.IdentToken:
			id := strings.ToLower(string(data))
			lastIdent = id
			if prop == "position" && id == "fixed" {
				out.WriteString("static")
				continue
			}
		case css.ColonToken:
			if prop == "" && lastIdent != "" {
				prop = lastIdent
				if prop == "behavior" || prop == "-moz-binding" || prop == "-ms-behavior" {
					st.Unsafe++
					skipDecl = true
					// Remove the property name we already wrote.
					trimTrailingIdent(&out, lastIdent)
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
	return res, st
}

func trimTrailingIdent(b *bytes.Buffer, ident string) {
	s := b.Bytes()
	t := bytes.TrimRight(s, " \t\r\n\f")
	if len(t) >= len(ident) && strings.EqualFold(string(t[len(t)-len(ident):]), ident) {
		b.Truncate(len(t) - len(ident))
	}
}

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

// unescapeCSS handles the escapes that appear in practice in url()s.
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
			b.WriteRune(r)
			if j < len(s) && (s[j] == ' ' || s[j] == '\t' || s[j] == '\n') {
				j++
			}
			i = j - 1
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

func cssEscapeString(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\a `, "\r", "", "<", `\3c `, "&", `\26 `)
	return r.Replace(s)
}
