// Written for ebook_sync. Use of this source code is governed by the same
// BSD-style license as the other files here: see the LICENSE file.

// MOD(ebook_sync): this file is not in golang.org/x/net/html. It bounds what
// one document can make the parser do: without it, a few kilobytes of crafted
// markup keep the parser busy for hours or use up the computer's memory.

package html

import (
	"errors"
	"fmt"
	"hash/maphash"
)

const (
	// maxOpenElements is the deepest nesting the parser follows, as in
	// golang.org/x/net/html since v0.45.0.
	maxOpenElements = 512
	// maxFormatting bounds the list of active formatting elements, which
	// also holds a marker for every open table cell and object.
	maxFormatting = 4096
	// maxNodes and maxAttrs bound the size of the tree. Formatting elements
	// left open are created again in every paragraph that follows, so a
	// tree can be far larger than its document.
	maxNodes = 500_000
	maxAttrs = 2_000_000
)

// Errors returned for documents over the limits.
var (
	ErrTooDeep  = errors.New("html: open stack of elements exceeds 512 nodes")
	ErrTooLarge = errors.New("html: document has too many elements")
)

// limitError takes one of these errors out of the parser, which has no
// error returns.
type limitError struct{ err error }

// parserError turns what the parser panicked with into the error to return.
func parserError(v any) error {
	if l, ok := v.(limitError); ok {
		return l.err
	}
	return fmt.Errorf("html: internal error: %v", v)
}

// ParseOptionCDATA controls whether CDATA sections are text in the whole
// document, as they are in XHTML, and not only inside SVG and MathML. HTML
// takes the others for comments.
func ParseOptionCDATA(enable bool) ParseOption {
	return func(p *parser) { p.cdata = enable }
}

// count records a node that is added to the tree.
func (p *parser) count(n *Node) {
	p.nodes++
	p.attrs += len(n.Attr)
	if p.nodes > maxNodes || p.attrs > maxAttrs {
		panic(limitError{ErrTooLarge})
	}
}

// pushOpen pushes n onto the stack of open elements.
func (p *parser) pushOpen(n *Node) {
	p.oe = append(p.oe, n)
	if len(p.oe) > maxOpenElements {
		panic(limitError{ErrTooDeep})
	}
}

// pushFormatting adds n to the list of active formatting elements.
func (p *parser) pushFormatting(n *Node) {
	p.afe = append(p.afe, n)
	if len(p.afe) > maxFormatting {
		panic(limitError{ErrTooDeep})
	}
}

// appendText adds text to a text node that is already in the tree. The
// pieces are joined when parsing ends: adding them one by one to n.Data
// would copy all of it every time.
func (p *parser) appendText(n *Node, text string) {
	if p.text == nil {
		p.text = map[*Node][]byte{}
	}
	b, ok := p.text[n]
	if !ok {
		b = []byte(n.Data)
		n.Data = ""
	}
	p.text[n] = append(b, text...)
}

// joinText gives the text nodes appendText added to their text.
func (p *parser) joinText() {
	for n, b := range p.text {
		n.Data = string(b)
	}
	p.text = nil
}

var attrSeed = maphash.MakeSeed()

// attrHash is the same for two elements with the same attributes, in any
// order. It is kept in the node.
func attrHash(n *Node) uint64 {
	if n.attrHash == 0 {
		h := uint64(1)
		for _, a := range n.Attr {
			h += maphash.Comparable(attrSeed, a)
		}
		n.attrHash = h
	}
	return n.attrHash
}
