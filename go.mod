module github.com/JonathanJiWu/ebook_sync

go 1.26.12

require (
	github.com/fsnotify/fsnotify v1.10.1
	github.com/pgaskin/kepubify/_/html v0.0.0-20211223234002-6ee2cc632cdc
	github.com/pgaskin/kepubify/v4 v4.0.4
	github.com/saintfish/chardet v0.0.0-20230101081208-5e3ef4b5456d
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.3
	github.com/tdewolff/parse/v2 v2.25.0
	golang.org/x/image v0.49.0
	golang.org/x/net v0.65.0
	golang.org/x/text v0.45.0
	modernc.org/sqlite v1.64.0
)

require (
	github.com/beevik/etree v1.8.1 // indirect
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/kr/smartypants v0.1.0 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/ncruces/go-strftime v1.1.0 // indirect
	github.com/pgaskin/kepubify/_/go116-zip.go117 v0.0.0-20210611152744-2d89b3182523 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	modernc.org/libc v1.80.1 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.12.1 // indirect
)

// kepubify's HTML parser, with limits: a crafted chapter could stop the
// program (third_party/kepubify-html/README.md).
replace github.com/pgaskin/kepubify/_/html => ./third_party/kepubify-html
