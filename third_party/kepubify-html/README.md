# kepubify's HTML parser, with limits

This folder is a copy of the Go module
`github.com/pgaskin/kepubify/_/html`, version
`v0.0.0-20211223234002-6ee2cc632cdc`. That module is itself a copy of Go's
`golang.org/x/net/html`, with changes by Patrick Gaskin that make it read and
write the XHTML found in e-books. [kepubify](https://github.com/pgaskin/kepubify),
which turns EPUB books into the format Kobo readers prefer, uses it for every
chapter, and so does ebook_sync's own clean-up before that.

## Why it is copied here

The newest version of that module is from 2021, and it lacks the fixes that
`golang.org/x/net/html` has received since. A book with a crafted chapter could
stop the program: a chapter of 54 bytes kept the parser busy for ever, and one
of 6 MB used up all of the computer's memory. Tools that look for known
vulnerabilities do not notice, because the module has a path of its own.

`go.mod` in the root of the repository puts this copy in the module's place
(`replace`), for kepubify too. The copy can go once kepubify uses a parser with
these fixes.

## What is different from the original

Every change is marked `MOD(ebook_sync)`:

- **Limits** (`limits.go`): elements nested more than 512 deep are refused with
  `ErrTooDeep`, as in `golang.org/x/net/html` since v0.45.0 (CVE-2025-47911).
  More than 500,000 elements or 2,000,000 attributes are refused with
  `ErrTooLarge`.
- **An endless loop** is fixed: `</tbody>` in a table row that was never opened
  (CVE-2025-58190, fixed in v0.45.0).
- **A panic inside the parser** is returned as an error, as in v0.45.0.
- **Work that grew with the square of the document's size** is gone: text that
  arrives in many pieces is joined once, at the end (CVE-2026-78661, fixed in
  v0.62.0); attributes of formatting elements are compared by a checksum first;
  and values are compared without copying them (CVE-2024-45338, fixed in
  v0.33.0).
- **Text in CDATA sections** (`<![CDATA[a < b]]>`), which XHTML allows, is kept
  with `ParseOptionCDATA`. The original takes it for a comment. Where it is
  read as text, `&amp;` in it stays as it is.
- **Elements that close themselves** (`<i/>`) are empty, as in XHTML, with
  `ParseOptionLenientSelfClosing`. In the original this holds for `a`, `div`,
  `p`, `script`, `span` and `title`; what follows `<style/>` or `<video/>`, it
  takes for the inside of that element.
- **`<br></br>`** is one line break with the same option, not two.

Apart from these, the result for documents within the limits is the same as the
original's.
The tests, their data and the code generator of the original are left out.

What this parser does not protect against is markup that turns into something
else when it is written and read again. `SanitizeDoc` in `internal/epub` sees
to that.

## To compare it with the original

```sh
go mod download github.com/pgaskin/kepubify/_/html@v0.0.0-20211223234002-6ee2cc632cdc
diff -ru "$(go env GOMODCACHE)/github.com/pgaskin/kepubify/_/html@v0.0.0-20211223234002-6ee2cc632cdc" third_party/kepubify-html
```

## Licences

- `golang.org/x/net/html`: BSD-3-Clause, Copyright 2009 The Go Authors, in
  `golang.org/x/net/LICENSE`. The changes for ebook_sync are under the same
  licence.
- Patrick Gaskin's changes: MIT, as kepubify, in `LICENSE-kepubify`.
