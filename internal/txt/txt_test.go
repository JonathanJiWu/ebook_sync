package txt

import (
	"errors"
	"fmt"
	"html"
	"math/rand/v2"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/simplifiedchinese"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/testbooks"
)

func TestTextMeta(t *testing.T) {
	prose := "\n\nIt was a cold evening and the lamp burned over the grey water."
	for _, c := range []struct {
		name, file, text, title, author string
	}{
		{"header block wins", "whatever - else.txt", "Title: Pride and Prejudice\nAuthor: Jane Austen\nRelease date: 1998" + prose, "Pride and Prejudice", "Jane Austen"},
		{"author - title by default", "Mara Quill - The Lighthouse Keeper.txt", "Chapter 1" + prose, "The Lighthouse Keeper", "Mara Quill"},
		{"a byline shows title - author", "Notes from the Harbour - Ines Calder.txt", "Notes from the Harbour\n\nby Ines Calder" + prose, "Notes from the Harbour", "Ines Calder"},
		{"a byline confirms author - title", "Ines Calder - Notes from the Harbour.txt", "NOTES FROM THE HARBOUR\nBy Ines Calder" + prose, "Notes from the Harbour", "Ines Calder"},
		{"first line is the title", "Small Hours - Theo Brandt.txt", "Small Hours" + prose, "Small Hours", "Theo Brandt"},
		{"series number marks the title", "Salt Roads (Coast #2) - Ana Ruiz.txt", "Prologue" + prose, "Salt Roads (Coast #2)", "Ana Ruiz"},
		{"title page without a dash", "harbour_notes.txt", "Notes from the Harbour\nby Ines Calder" + prose, "harbour notes", "Ines Calder"},
		{"bare file name", "draft.txt", "It was a cold evening.", "draft", ""},
		{"no stem", ".txt", "Lonely Title\nby Some One" + prose, "Lonely Title", "Some One"},
	} {
		title, author := textMeta(c.text, c.file)
		if title != c.title || author != c.author {
			t.Errorf("%s: got %q by %q, want %q by %q", c.name, title, author, c.title, c.author)
		}
	}
}

// page is one page file of a converted book: its name in the table of
// contents, and its headings, paragraphs and rules in order.
type page struct {
	label string
	parts []string
}

var (
	navRE  = regexp.MustCompile(`<li><a href="([^"]*)">([^<]*)</a></li>`)
	partRE = regexp.MustCompile(`(?s)<(h1|h2|p)>(.*?)</(?:h1|h2|p)>|<(hr) class="scene"/>`)
)

func pages(res *Result) []page {
	labels := map[string]string{}
	for _, m := range navRE.FindAllStringSubmatch(string(res.Files.Get("OEBPS/nav.xhtml")), -1) {
		labels["OEBPS/"+m[1]] = html.UnescapeString(m[2])
	}
	var out []page
	for _, name := range res.Files.Order {
		if !strings.HasPrefix(name, "OEBPS/text/") {
			continue
		}
		_, body, _ := strings.Cut(string(res.Files.Get(name)), "<body>")
		p := page{label: labels[name]}
		for _, m := range partRE.FindAllStringSubmatch(body, -1) {
			p.parts = append(p.parts, strings.TrimSpace(m[1]+m[3]+" "+html.UnescapeString(m[2])))
		}
		out = append(out, p)
	}
	return out
}

func convert(t testing.TB, text, name string) *Result {
	t.Helper()
	res, err := Convert([]byte(text), name, "")
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return res
}

// Acceptance test AT-04 of the plan: an English novel in the encoding of old
// Windows programs, with curly quotes, long dashes and lines cut to fit a
// screen.
func TestWesternBook(t *testing.T) {
	paragraphs := []string{
		"“You’re late,” said the ferryman, and he didn’t look up — not once — while the café’s last lamp went out behind us and the river took its colour from the sky.",
		"It was the kind of evening on which nobody in Honfleur crossed without a reason, and mine, I’m sorry to say, was a letter I hadn’t yet dared to open…",
		"“Then we’ll wait,” she said. “We’ve waited thirty years; what’s another hour?”",
	}
	roman := func(n int) string {
		return strings.Repeat("X", n/10) + []string{"", "I", "II", "III", "IV", "V", "VI", "VII", "VIII", "IX"}[n%10]
	}
	var book strings.Builder
	var want []page
	for n := 1; n <= 30; n++ {
		heading := "CHAPTER " + roman(n)
		book.WriteString(heading + "\r\n\r\n")
		p := page{label: heading, parts: []string{"h1 " + heading}}
		for i := range 10 {
			text := paragraphs[(n+i)%len(paragraphs)]
			p.parts = append(p.parts, "p "+text)
			line := ""
			for _, word := range strings.Fields(text) {
				if line != "" && utf8.RuneCountInString(line+" "+word) > 70 {
					book.WriteString(line + "\r\n")
					line = ""
				}
				line = strings.TrimSpace(line + " " + word)
			}
			book.WriteString(line + "\r\n\r\n")
		}
		want = append(want, p)
	}
	data, err := charmap.Windows1252.NewEncoder().String(book.String())
	if err != nil {
		t.Fatal(err)
	}
	res := convert(t, data, "The Crossing.txt")
	if res.Encoding != "windows-1252" || res.Confidence < ConfidenceThreshold || len(res.Findings) > 0 {
		t.Errorf("read as %s with confidence %v: %v", res.Encoding, res.Confidence, res.Findings)
	}
	got := pages(res)
	if res.Strategy != "headings" || len(got) != len(want) {
		t.Fatalf("%d pages (%s), want %d", len(got), res.Strategy, len(want))
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Fatalf("page %d is\n%q\nwant\n%q", i+1, got[i], want[i])
		}
	}
}

// Acceptance test AT-05 of the plan: a Chinese novel the way such files go
// around. It is in GB18030, its lines are cut after 37 characters, two wide
// spaces begin a paragraph, and there are hardly any empty lines.
func TestChineseBook(t *testing.T) {
	paragraphs := []string{
		"此开卷第一回也。作者自云：因曾历过一番梦幻之后，故将真事隐去，而借“通灵”之说，撰此《石头记》一书也。故曰“甄士隐”云云。但书中所记何事何人？自又云：“今风尘碌碌，一事无成，忽念及当日所有之女子，一一细考较去，觉其行止见识，皆出于我之上。何我堂堂须眉，诚不若彼裙钗哉？实愧则有余，悔又无益之大无可如何之日也！”",
		"列位看官：你道此书从何而来？说起根由虽近荒唐，细按则深有趣味。待在下将此来历注明，方使阅者了然不惑。",
		"原来女娲氏炼石补天之时，于大荒山无稽崖练成高经十二丈、方经二十四丈顽石三万六千五百零一块。娲皇氏只用了三万六千五百块，只单单剩了一块未用，便弃在此山青埂峰下。谁知此石自经煅炼之后，灵性已通，因见众石俱得补天，独自己无材不堪入选，遂自怨自叹，日夜悲号惭愧。",
		"一日，正当嗟悼之际，俄见一僧一道远远而来，生得骨骼不凡，丰神迥异，说说笑笑来至峰下，坐于石边高谈快论。",
	}
	digits := []string{"", "一", "二", "三", "四", "五", "六", "七", "八", "九"}
	number := func(n int) string {
		switch {
		case n < 10:
			return digits[n]
		case n < 20:
			return "十" + digits[n-10]
		}
		return digits[n/10] + "十" + digits[n%10]
	}
	var book strings.Builder
	var want []page
	for n := 1; n <= 40; n++ {
		heading := "第" + number(n) + "章　石头记之" + number(n)
		book.WriteString(heading + "\r\n")
		if n%2 == 0 {
			book.WriteString("----------------------------------------\r\n")
		}
		p := page{label: heading, parts: []string{"h1 " + heading}}
		for i := range 12 {
			text := paragraphs[(n+i)%len(paragraphs)]
			p.parts = append(p.parts, "p "+text)
			line := []rune("　　" + text)
			for len(line) > 37 {
				book.WriteString(string(line[:37]) + "\r\n")
				line = line[37:]
			}
			book.WriteString(string(line) + "\r\n")
		}
		want = append(want, p)
	}
	data, err := simplifiedchinese.GB18030.NewEncoder().String(book.String())
	if err != nil {
		t.Fatal(err)
	}
	res := convert(t, data, "曹雪芹 - 石头记.txt")
	if res.Encoding != "gb18030" || res.Confidence < ConfidenceThreshold || len(res.Findings) > 0 {
		t.Errorf("read as %s with confidence %v: %v", res.Encoding, res.Confidence, res.Findings)
	}
	got := pages(res)
	if res.Strategy != "headings" || len(got) != len(want) {
		t.Fatalf("%d pages (%s), want %d", len(got), res.Strategy, len(want))
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Fatalf("page %d is\n%q\nwant\n%q", i+1, got[i], want[i])
		}
	}
}

// A text that decodes into characters no text has was read with the wrong
// encoding. The user is asked then, however sure the detection is.
func TestWrongEncoding(t *testing.T) {
	german := strings.Repeat("Über die Brücke führte früher ein Weg für müde Füße, und an seinem Ende stand eine Mühle.\n\n", 30)
	dos, err := charmap.CodePage850.NewEncoder().String(german)
	if err != nil {
		t.Fatal(err)
	}
	japanese := strings.Repeat("吾輩は猫である。名前はまだ無い。どこで生れたかとんと見当がつかぬ。\n\n", 30)
	broken := japanese[:300] + strings.Repeat("\xff\xfe\xfd", 30) + japanese[300:]
	// In these two, every wrong letter is one that windows-1252 has, too.
	french, err := charmap.CodePage850.NewEncoder().String(strings.Repeat("Elle était assise près de la fenêtre et ne disait rien. Le père lisait son journal, et la soirée se passa comme toutes les autres.\n\n", 30))
	if err != nil {
		t.Fatal(err)
	}
	mac, err := charmap.Macintosh.NewEncoder().String(german)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ text, encoding string }{
		"DOS": {dos, "ibm850"}, "French DOS": {french, "ibm850"}, "Mac": {mac, "macintosh"}, "damaged": {broken, "utf-8"},
	} {
		res, err := Convert([]byte(c.text), "x.txt", "")
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if res.Confidence >= ConfidenceThreshold || len(res.Findings) == 0 {
			t.Errorf("%s: read as %s with confidence %v", name, res.Encoding, res.Confidence)
		}
		if res.Encoding != c.encoding && !slices.Contains(res.Candidates, c.encoding) {
			t.Errorf("%s: %q is not among the choices %q", name, c.encoding, res.Candidates)
		}
		// Once the user has chosen, that is the end of it.
		if res, err := Convert([]byte(c.text), "x.txt", c.encoding); err != nil || !res.Confirmed || res.Confidence != 1 {
			t.Errorf("%s, confirmed: %+v, %v", name, res, err)
		}
	}
}

// Right letters do not raise a doubt, whatever signs stand next to them.
func TestRightEncoding(t *testing.T) {
	for name, text := range map[string]string{
		"English": "“Don’t wait…for me,” he said—or so I’ve heard—and left the café at 5£ a head™; the rest • of us • stayed.",
		"German":  "„Die Straße führt über Žižkov“, sagte Šimon – und schwieg. ‚Schön‘, dachte ich: § 5 gilt für alle.",
		"Spanish": "—¿Qué dices? —preguntó el niño—. ¡Mañana iré al colegio!, dijo Œdipe à Ÿ.",
	} {
		data, err := charmap.Windows1252.NewEncoder().String(strings.Repeat(text+"\n\n", 60))
		if err != nil {
			t.Fatal(err)
		}
		_, sure, _ := Detect([]byte(data))
		if res := convert(t, data, "x.txt"); res.Encoding != "windows-1252" || res.Confidence != sure {
			t.Errorf("%s: read as %s with confidence %v, the detector is sure by %v", name, res.Encoding, res.Confidence, sure)
		}
	}
}

// The same file always gets the same answer.
func TestDetectIsStable(t *testing.T) {
	for name, data := range map[string]string{
		"noise":  "\x80\x81\x90 a \xa0\xb0",
		"French": strings.ReplaceAll("L'\xe9t\xe9 \xe9tait d\xe9j\xe0 l\xe0, et la for\xeat dormait. ", " ", "  "),
		"Polish": "Za\xbf\xf3\xb3\xe6 g\xea\xb6l\xb1 ja\xbc\xf1, i tyle.",
	} {
		enc, sure, others := Detect([]byte(data))
		for range 200 {
			if e, s, o := Detect([]byte(data)); e != enc || s != sure || !slices.Equal(o, others) {
				t.Errorf("%s: %s (%v) or %q, and then %s (%v) or %q", name, enc, sure, others, e, s, o)
				break
			}
		}
	}
}

const (
	evening = "It was a cold evening and the lamp burned low over the grey water, while somebody walked up and down on the pier, waiting."
	morning = "In the morning the boats were gone, and the whole town stood along the wall and looked out over the empty harbour."
)

// What starts a chapter, and what only looks like it.
func TestHeadings(t *testing.T) {
	two := func(first, second string) string {
		return first + evening + "\n\n" + morning + "\n\n" + second + morning + "\n"
	}
	body := func(label string, parts ...string) page { return page{label, parts} }
	e, m := "p "+evening, "p "+morning
	for _, c := range []struct {
		name, text string
		want       []page
	}{
		{"a paragraph right below", two("Chapter 1\n", "Chapter 2\n"),
			[]page{body("Chapter 1", "h1 Chapter 1", e, m), body("Chapter 2", "h1 Chapter 2", m)}},
		{"a title below", two("CHAPTER I.\nDown the Rabbit-Hole\n\n", "CHAPTER II.\nThe Pool of Tears\n\n"),
			[]page{body("CHAPTER I. Down the Rabbit-Hole", "h1 CHAPTER I. Down the Rabbit-Hole", e, m), body("CHAPTER II. The Pool of Tears", "h1 CHAPTER II. The Pool of Tears", m)}},
		{"lines around it", two("===========\nChapter One\n===========\n\n", "Chapter Twenty-Two\n\n* * *\n\n"),
			[]page{body("Chapter One", "h1 Chapter One", e, m), body("Chapter Twenty-Two", "h1 Chapter Twenty-Two", m)}},
		{"parts and chapters", two("PART THE FIRST\n\nChapter 1\n\n", "Part B: Later\n\nBook Two\n\nPrologue\n\n"),
			[]page{body("PART THE FIRST", "h1 PART THE FIRST"), body("Chapter 1", "h1 Chapter 1", e, m), body("Part B: Later", "h1 Part B: Later"), body("Book Two", "h1 Book Two"), body("Prologue", "h1 Prologue", m)}},
		{"sentences that begin with such words", two("Chapter 1\n\n", "Part of me wanted to run.\n\nBook a room for two.\n\nChapter 2\n\n"),
			[]page{body("Chapter 1", "h1 Chapter 1", e, m, "p Part of me wanted to run.", "p Book a room for two."), body("Chapter 2", "h1 Chapter 2", m)}},
		{"nothing between two lines", "Chapter 1\n\n" + evening + "\n\n***\n\n***\n\n" + morning + "\n\n====\n\nChapter 2\n\n" + morning + "\n\n----\n",
			[]page{body("Chapter 1", "h1 Chapter 1", e, "hr", m), body("Chapter 2", "h1 Chapter 2", m)}},
		{"the end", two("Chapter I\n\n", "Chapter II\n\n") + "\nEPILOGUE\n",
			[]page{body("Chapter I", "h1 Chapter I", e, m), body("Chapter II", "h1 Chapter II", m), body("EPILOGUE", "h1 EPILOGUE")}},
	} {
		if got := pages(convert(t, c.text, "x.txt")); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n%q\nwant\n%q", c.name, got, c.want)
		}
	}
}

// A number on a line of its own can be a chapter, a stanza or a page.
func TestNumbers(t *testing.T) {
	roman := strings.Fields("I II III IV V VI VII VIII IX X XI XII")
	chapter := strings.Repeat(evening+"\n\n"+morning+"\n\n", 8) // 1,900 letters
	numbered := func(first int, body string) string {
		var b strings.Builder
		for n := range 12 {
			fmt.Fprintf(&b, "%d\n\n%s", first+n, body)
		}
		return b.String()
	}
	const stanza = "The lamp is low,\nthe water grey,\nand all the boats\nhave gone away.\n\n"
	stanzas, chapters, narrators := "The Lamp\n\n", "The Lamp\n\nby Ines Calder\n\n", ""
	for i, n := range roman {
		stanzas += n + "\n\n" + stanza
		chapters += n + "\n\n" + chapter
		narrators += n + "\n\n" + []string{"MARGARET", "JOHN"}[i%2] + "\n\n" + chapter
	}
	// Twelve chapters on 33 pages, with something between two pages.
	scanned := func(between func(n int) string) string {
		var b strings.Builder
		line := 0
		for _, n := range roman {
			b.WriteString("\n" + n + "\n\n")
			for _, s := range strings.Split(wrap(strings.Repeat(evening+" "+morning+" ", 20), 60, ""), "\n") {
				b.WriteString(s + "\n")
				if line++; line%30 == 0 {
					b.WriteString("\n" + between(6+line/30) + "\n\n")
				}
			}
		}
		return b.String()
	}
	below := func(n int) string { return strconv.Itoa(n) + "\n\nTHE LAMP" }
	above := func(n int) string { return "THE LAMP\n\n" + strconv.Itoa(n) }
	inTurns := func(n int) string { return []func(int) string{below, above}[n%2](n) }
	two := func(n int) string {
		return strconv.Itoa(n) + "\n\n" + []string{"INES CALDER", "The Lamp on the Pier."}[n%2]
	}
	both := func(n int) string {
		return "The Lamp on the Pier.\n\n" + strconv.Itoa(n) + "\n\nINES CALDER\n\nThe Lamp"
	}
	const longTitle = "The Lamp on the Pier at Port Erin, and Other Stories of the Sea."
	longBelow := func(n int) string { return strconv.Itoa(n) + "\n\n" + longTitle }
	longAbove := func(n int) string { return longTitle + "\n\n" + strconv.Itoa(n) }
	twoAbove := func(n int) string { return "INES CALDER\n\nTHE LAMP\n\n" + strconv.Itoa(n) }
	// Two of three titles are unreadable.
	unreadable := func(layout string) func(n int) string {
		return func(n int) string {
			const noise = "|!lI.,;:'/~^<>()[]{}#&%$@=+|!lI.,;:'/~^<>()"
			first, second := noise[n*7%26:][:9], noise[n*11%26:][:12]
			if n%3 == 0 {
				first, second = "INES CALDER", "THE LAMP"
			}
			return strings.NewReplacer("A", first, "B", second, "N", strconv.Itoa(n)).Replace(layout)
		}
	}
	// Three titles on each page. One of them is misread, in turns.
	oneMisread := func(misread func(title string, n int) string) string {
		return scanned(func(n int) string {
			titles := []string{"INA CALDER", "THE LAMP ON THE PIER", "TWO NOVELS"}
			titles[n%3] = misread(titles[n%3], n)
			return titles[0] + "\n\n" + strconv.Itoa(n) + "\n\n" + titles[1] + "\n\n" + titles[2]
		})
	}
	wrong := func(title string, n int) string { // three of ten letters
		letters := []byte(title)
		for i := range letters {
			if (i+n)%10 < 3 {
				letters[i] = '#'
			}
		}
		return string(letters)
	}
	noStart := func(title string, n int) string { return title[1+n/3%2:] }
	noEnd := func(title string, n int) string { return title[:len(title)-1-n/3%2] }
	pictures := "" // one line on each page
	for i := range 12 {
		pictures += fmt.Sprintf("%d\n\n%s\n\n", i+1, []string{
			fmt.Sprintf("Boat number %d came back one day,", i), "with nobody on it at all;", "and the whole town came run-", "ning down to look at the sea.",
		}[i%4])
	}
	uncut := "" // one line for each paragraph, and titles of which two in three are misread
	for i := range 24 {
		title := "THE LAMP"
		if i%3 > 0 {
			title = fmt.Sprintf("THE L%dMP", i)
		}
		uncut += fmt.Sprintf("%s And there it was, the\n\nINES CALDER: %s\n\n%d\n\n%[2]s\n\nlast of the boats.\n\n", evening, title, i+1)
	}
	talk := func(last string) (s string) { // ten lines on each page
		for i := range 12 {
			for j := range 9 {
				s += fmt.Sprintf("“That is boat number %d,” she said.\n\n", 10*i+j)
			}
			s += fmt.Sprintf(last, 10*i+9) + "\n\nINES CALDER\n\nTHE LAMP\n\n" + strconv.Itoa(i+1) + "\n\nlamp in his hand.\n\n"
		}
		return s
	}
	// Twelve chapters that begin with one of the lines, and end with one, in turns.
	framed := func(starts, text, ends string) (s string) {
		first, last := strings.Split(starts, "|"), strings.Split(ends, "|")
		for i := range 12 {
			s += fmt.Sprintf("%d\n\n%s\n\n%s%s\n\n", i+1, first[i%len(first)], text, last[i%len(last)])
		}
		return s
	}
	// Twelve chapters that end and begin in unusual ways.
	odd := func(text, start, end string, numbers ...int) string {
		var b strings.Builder
		for i := range 12 {
			n := i + 1
			if numbers != nil {
				n = numbers[i]
			}
			fmt.Fprintf(&b, "%d\n\n", n)
			if i%2 == 1 {
				b.WriteString(start)
			}
			b.WriteString(text)
			if i%2 == 0 {
				b.WriteString(end)
			}
		}
		return b.String()
	}
	twelve := strings.Fields("1 2 3 4 5 6 7 8 9 10 11 12")
	chinese := strings.Repeat("他慢慢地走过了那条小路，看见远处的灯光。海上的风越来越大，他想起了许多年前的那个夜晚。\n\n", 40)
	hebrew := strings.Repeat("הוא הלך לאט בשביל הקטן וראה את האור הרחוק. הרוח מן הים התחזקה, והוא נזכר בלילה ההוא לפני שנים רבות.\n\n", 20)
	// Twelve chapters of sentences that are all different. Every line has an empty
	// line after it, or none has.
	prose := func(words []string, space, stop string, seed, sentences int) string {
		rnd := rand.New(rand.NewPCG(uint64(seed), 0))
		text := ""
		for range sentences {
			sentence := ""
			for range 12 + rnd.IntN(9) {
				sentence += space + words[rnd.IntN(len(words))]
			}
			first, size := utf8.DecodeRuneInString(sentence[len(space):])
			text += space + string(unicode.ToUpper(first)) + sentence[len(space)+size:] + stop
		}
		return text[len(space):]
	}
	english := strings.Fields("the lamp burned low over grey water while somebody walked up and down on a pier and waited for boats")
	signs := strings.Split("他慢慢地走过了那条小路看见远处的灯光海上的风越来越大", "")
	thai := "" // nothing marks the end of a sentence
	for i := range 96 {
		if i%8 == 0 {
			thai += fmt.Sprintf("%d\n\n", i/8+1)
		}
		thai += prose(strings.Fields("เช้า วัน นั้น เรือ ออก จาก ท่า แล้ว เขา เดิน กลับ บ้าน ตาม ทาง ริม ทะเล กับ น้องชาย ของ มา รอ เมื่อคืน"), "", "", i, 4) + "\n\n"
	}
	inLines := func(text string, lines, width int) (out []string) {
		for line := range slices.Chunk([]rune(text)[:lines*width-1], width) {
			out = append(out, string(line))
		}
		out[lines-1] += "。"
		return out
	}
	airy, dense, airyChinese := "", "", ""
	for i := range 12 {
		text := prose(english, " ", ".", i, 30)
		airy += fmt.Sprintf("%d\n\n", i+1) + strings.ReplaceAll(wrap(text, 60, ""), "\n", "\n\n")
		dense += fmt.Sprintf("%d\n", i+1) + wrap(text, 36, "")
		airyChinese += fmt.Sprintf("%d\n\n", i+1)
		airyChinese += strings.Join(inLines(prose(signs, "", "。", i, 100), 60, 26), "\n\n")
		airyChinese += "\n\n欲知后事如何，且听下回分解。\n\n" // as in every chapter of a classic novel
	}
	oneLine := "" // of a text on each page
	for i, line := range strings.Split(wrap(prose(english, " ", ".", 1, 5), 36, ""), "\n")[:12] {
		oneLine += fmt.Sprintf("%d\n\n%s\n\n", i+1, line)
	}
	// Twelve chapters without empty lines. The first line of each paragraph is indented,
	// and the last one is long, too. The number stands above each chapter, or, with
	// titles or without, below every page of 30 lines.
	solid := func(paragraph func(chapter, n int) []string) (chapters string, pages func(between string) string) {
		var all []string
		for i := range 12 {
			chapters += fmt.Sprintf("%d\n", i+1)
			for j := range 8 {
				lines := paragraph(i, j)
				chapters += strings.Join(lines, "\n") + "\n"
				all = append(all, lines...)
			}
		}
		return chapters, func(between string) (s string) {
			for i, line := range all {
				s += line + "\n"
				if i%30 == 29 {
					s += strings.ReplaceAll(between, "N", strconv.Itoa(i/30+1)) + "\n"
				}
			}
			return s
		}
	}
	paragraph := func(i, j int) []string {
		lines := strings.Split(wrap(prose(english, " ", ".", 100*i+j, 9), 60, "    "), "\n")[:7]
		lines[6] = strings.TrimSuffix(lines[6], ".") + "."
		return lines
	}
	inChinese := func(i, j int) []string { return inLines("　　"+prose(signs, "", "。", 100*i+j, 24), 7, 36) }
	solidChapters, solidPages := solid(paragraph)
	solidChinese, solidChinesePages := solid(inChinese)
	// Some paragraphs end with a number that had no room on the line above.
	counted, _ := solid(func(i, j int) []string {
		lines := paragraph(i, j)
		if j == 3 {
			lines = append(lines[:6], []string{"“And that is all I know about the boats,” said", "“And the rest of the story you will find in our", "He looked for the house for hours. It was number"}[i%3],
				[]string{"I.", "Chapter 2.", "12."}[i%3])
		}
		return lines
	})
	// Every chapter ends with the same two lines, or nearly the same one.
	sameNote, _ := solid(func(i, j int) []string {
		if j < 7 {
			return inChinese(i, j)
		}
		return append(inChinese(i, j), "　　未完待续。如果您喜欢这部作品，欢迎您来起点中文网投推荐票和月票，", "您的支持，就是我最大的动力。")
	})
	const longNote = "求推荐票，求收藏，求月票，请大家多多支持本书，每天早上和晚上各有一章，新的一卷马上就要开始了，谢谢各位书友"
	// Or with a verse, or the number has a full stop.
	verses, _ := solid(func(i, j int) []string {
		if j < 7 {
			return paragraph(i, j)
		}
		return append(paragraph(i, j), "    "+paragraph(i, 9)[2])
	})
	withStops := regexp.MustCompile(`(?m)^(\d+)$`).ReplaceAllString(solidChapters, "$1.")
	nextTime, _ := solid(func(i, j int) []string {
		if j < 7 {
			return inChinese(i, j)
		}
		return append(inChinese(i, j)[:6], inChinese(i, 9)[1], fmt.Sprintf("且听第%c回分解。", []rune("二三四五六七八九十百千万")[i]))
	})
	newPages := "" // every chapter begins on a new page, so its number stands below that of the page
	for i := range 12 {
		newPages += roman[i] + "\n"
		for j := range 8 {
			lines := inChinese(i, j)
			switch j {
			case 4:
				lines[0] += fmt.Sprintf("\n%d", 2*i+1)
			case 7:
				lines[6] = lines[6][len(lines[6])/3*2:] + fmt.Sprintf("\n%d", 2*i+2)
			}
			newPages += strings.Join(lines, "\n") + "\n"
		}
	}
	cut := "" // every second page ends inside a sentence
	for i, n := range []rune("一二三四五六七八九十百千") {
		cut += fmt.Sprintf("%d\n\n%s%s他慢慢地走过了那条小路，看见远处的第%c座%s\n\n", i+1, []string{"", "的灯光。"}[i%2], chinese, n, []string{"", "灯光。"}[i%2])
	}
	narrow, brackets := "", "" // pages with lines of 22 signs
	for i := range 12 {
		page := []rune(strings.Repeat("他慢慢地走过了那条小路，看见远处的灯光。海上的风越来越大，他想起了许多年前的那个夜晚。", 16)[3*7*i:])
		narrow += fmt.Sprintf("%d\n\n", i+1)
		for line := range slices.Chunk(page[:22*26], 22) {
			narrow += string(line) + "\n"
			brackets += string(line) + "\n"
		}
		narrow += "\n"
		brackets += fmt.Sprintf("\n《海上的灯光》\n\n%d\n\n", i+1)
	}

	for _, c := range []struct {
		name, text     string
		labels         []string // in the table of contents
		h1, h2, number int      // number: paragraphs with nothing but a number
	}{
		{"chapters", numbered(1, chapter), strings.Fields("1 2 3 4 5 6 7 8 9 10 11 12"), 12, 0, 0},
		{"chapters after a title page", chapters, append([]string{"Opening"}, roman...), 12, 0, 0},
		{"chapters of an excerpt", numbered(30, chapter), strings.Fields("30 31 32 33 34 35 36 37 38 39 40 41"), 12, 0, 0},
		{"chapters that begin again in the second part", "Part One\n\n" + numbered(1, chapter) + "Part Two\n\n" + numbered(1, chapter),
			strings.Split("Part One|1|2|3|4|5|6|7|8|9|10|11|12|Part Two|1|2|3|4|5|6|7|8|9|10|11|12", "|"), 26, 0, 0},
		{"two chapters", "1\n\n" + chapter + "2\n\n" + chapter, []string{"1", "2"}, 2, 0, 0},
		{"two chapters and one sentence", "1\n\n" + chapter + "And then, at last, he saw\n\n2\n\nwhat nobody had seen before.\n\n" + chapter, []string{"1", "2"}, 2, 0, 0},
		{"chapters that end with a name", odd(chapter, "", "Your loving friend, Margaret\n\n"), twelve, 12, 0, 0},
		{"chapters that begin in the middle", odd(chapter, "and so it went on. ", ""), twelve, 12, 0, 0},
		{"chapters that begin in the middle and end with a name", framed("and so it went on.", chapter, "Robert|Margaret|Anna|Ines Calder|Peter|John|Mary Ann"), twelve, 12, 0, 0},
		{"chapters with prime numbers", odd(chapter, "", "", 2, 3, 5, 7, 11, 13, 17, 19, 23, 29, 31, 37), strings.Fields("2 3 5 7 11 13 17 19 23 29 31 37"), 12, 0, 0},
		{"Chinese chapters, to be continued", odd(chinese, "", "未完待续\n\n"), twelve, 12, 0, 0},
		{"Thai chapters, without full stops", thai, twelve, 12, 0, 0},
		{"chapters with an empty line after every line", airy, twelve, 12, 0, 0},
		{"chapters in short lines, without empty lines", dense, twelve, 12, 0, 0},
		{"Chinese chapters with an empty line after every line", airyChinese, twelve, 12, 0, 0},
		{"chapters without empty lines, of paragraphs that end with a long line", solidChapters, twelve, 12, 0, 0},
		{"Chinese chapters without empty lines, of paragraphs that end with a long line", solidChinese, twelve, 12, 0, 0},
		{"Chinese chapters that all end with the same words", framed("海上的灯光还亮着。", chinese, "求推荐票，求收藏，求月票，请大家多多支持"), twelve, 12, 0, 0},
		{"Chinese chapters that all end with the same long line", framed("海上的灯光还亮着。", chinese, longNote), twelve, 12, 0, 0},
		{"Chinese chapters that all end with the same long line and one more", framed("海上的灯光还亮着。", chinese, longNote+"\n\n（本章完）"), twelve, 12, 0, 0},
		{"Chinese chapters that end with the same long line in turns", framed("海上的灯光还亮着。", chinese, longNote+"|"), twelve, 12, 0, 0},
		{"chapters without empty lines, that end with a verse", verses, twelve, 12, 0, 0},
		{"chapters without empty lines, with a full stop after the number", withStops, strings.Fields("1. 2. 3. 4. 5. 6. 7. 8. 9. 10. 11. 12."), 12, 0, 0},
		{"chapters without empty lines, of paragraphs that end with a number", counted, twelve, 12, 0, 0},
		{"Chinese chapters without empty lines, that all end with the same two lines", sameNote, twelve, 12, 0, 0},
		{"Chinese chapters without empty lines, that all end with nearly the same line", nextTime, twelve, 12, 0, 0},
		{"Chinese chapters without empty lines, that begin on new pages", newPages, roman, 12, 0, 12},
		{"pages without empty lines", solidPages("N"), []string{"Part 1"}, 0, 0, 0},
		{"pages without empty lines, with a running title above the number", solidPages("THE LAMP\nN"), []string{"Part 1"}, 0, 0, 22},
		{"pages without empty lines, with a running title of two lines above the number", solidPages("The Lamp on the Pier\nand Other Stories\nN"), []string{"Part 1"}, 0, 0, 22},
		{"pages without empty lines, with a running title below the number", solidPages("N\nTHE LAMP"), []string{"Part 1"}, 0, 0, 0},
		{"pages without empty lines, with a long running title below the number", solidPages("N\nThe Lamp on the Pier at Port Erin, and Other Stories"), []string{"Part 1"}, 0, 0, 0},
		{"Chinese pages without empty lines", solidChinesePages("N"), []string{"Part 1"}, 0, 0, 0},
		{"Chinese pages without empty lines, with the number twice", solidChinesePages("N\nN"), []string{"Part 1"}, 0, 0, 22},
		{"Chinese pages without empty lines, with a running title above the number", solidChinesePages("海上的灯光\nN"), []string{"Part 1"}, 0, 0, 22},
		{"Chinese chapters, the first of which has no full stop at the end", framed("海上的灯光还亮着。", chinese, "他慢慢地走过了那条小路，看见远处的灯光，海上的风越来越大|||||||||||"), twelve, 12, 0, 0},
		{"Chinese pages", cut, []string{"Part 1"}, 0, 0, 12},
		{"Chinese pages of cut lines", narrow, []string{"Part 1"}, 0, 0, 12},
		{"Chinese pages with a running title in brackets above the number", brackets, []string{"Part 1"}, 0, 0, 12},
		{"stanzas", stanzas, []string{"Part 1"}, 0, 12, 0},
		{"verses in chapters", "Chapter 1\n\n" + numbered(1, morning+"\n\n") + "Chapter 2\n\n" + numbered(1, morning+"\n\n"), []string{"Chapter 1", "Chapter 2"}, 2, 24, 0},
		{"pages in chapters", scanned(strconv.Itoa), roman, 12, 0, 32},
		{"pages with a running title below the number", scanned(below), roman, 12, 0, 32},
		{"pages with a running title above the number", scanned(above), roman, 12, 0, 32},
		{"pages with a long running title below the number", scanned(longBelow), roman, 12, 0, 32},
		{"pages with a long running title above the number", scanned(longAbove), roman, 12, 0, 32},
		{"pages with a running title in turns", scanned(inTurns), roman, 12, 0, 32},
		{"pages with two running titles in turns", scanned(two), roman, 12, 0, 32},
		{"pages with running titles on both sides", scanned(both), roman, 12, 0, 32},
		{"pages with two lines above the number", scanned(twoAbove), roman, 12, 0, 32},
		{"pages with two lines above the number, most of them unreadable", scanned(unreadable("A\n\nB\n\nN")), roman, 12, 0, 32},
		{"pages with a line above and one below the number, most of them unreadable", scanned(unreadable("A\n\nN\n\nB")), roman, 12, 0, 32},
		{"pages with three running titles, one of which has wrong letters", oneMisread(wrong), roman, 12, 0, 32},
		{"pages with three running titles, one of which has no beginning", oneMisread(noStart), roman, 12, 0, 32},
		{"pages with three running titles, one of which has no end", oneMisread(noEnd), roman, 12, 0, 32},
		{"chapters told by two people", narrators, roman, 12, 0, 0},
		{"letters with the date first", framed("18 May 1880", chapter, "Your affectionate brother,\n\nRobert"), twelve, 12, 0, 0},
		{"letters with the place and the date at the end", framed("Dear Margaret,|18 May 1880|“Come home,” you say.", chapter, "Written at the harbour of Port Erin in January|Written in the house at the end of the pier|Written on the last day of the year at home|Written by the light of the old lamp in May"), twelve, 12, 0, 0},
		{"letters that begin with a quote", framed("“Come home,” you say, and I will.", chapter, "Your affectionate brother,\n\nRobert"), twelve, 12, 0, 0},
		{"letters in Chinese", framed("亲爱的玛格丽特：", chinese, "你亲爱的兄弟和最忠实的朋友，\n\n罗伯特"), twelve, 12, 0, 0},
		{"chapters that end with a verse and a name, and begin with a dash", framed("– Is it late already? she said.", chapter, "and all the boats have gone away\n\nINES CALDER"), twelve, 12, 0, 0},
		{"chapters that end with a verse, and begin with a quote", framed("“Come home,” she said.", chapter, "and all the boats have gone away"), twelve, 12, 0, 0},
		{"letters that begin and end in many ways", framed("18 May 1880|Dear Margaret,|“Come home,” you say.|My dear brother,|– Is it late already?|Dear Robert,", chapter,
			"and all the boats have gone away|and nobody ever came back to us|and the sea was as black as the sky|and the lamp burned until the morning|and that was the last of the summer"), twelve, 12, 0, 0},
		{"letters in Chinese from many people", framed("亲爱的玛格丽特：", chinese, "玛格丽特|罗伯特|约翰|安娜|彼得|玛丽"), twelve, 12, 0, 0},
		{"letters in Chinese with a last sentence that has no end", framed("亲爱的玛格丽特：", chinese, "代我向你的父亲母亲和所有的朋友们问好，祝大家身体健康\n\n玛格丽特|希望我们很快能够在上海再次见面，到时候再慢慢告诉你一切\n\n罗伯特|孩子们每天都在海边的小路上等着你回来，他们都很想念你\n\n约翰"), twelve, 12, 0, 0},
		{"letters in Chinese with the date and the place at the end", framed("亲爱的玛格丽特：", chinese,
			"罗伯特\n\n一九三二年一月二十三日于上海|罗伯特\n\n民国二十一年十二月二十五日夜，南京|安娜\n\n一九三三年八月十五日于北平寓所"), twelve, 12, 0, 0},
		{"chapters in Chinese that end with a verse", framed("海上的灯光还亮着。", chinese, "春风得意马蹄疾，一日看尽长安花|山重水复疑无路，柳暗花明又一村|独在异乡为异客，每逢佳节倍思亲|海内存知己，天涯若比邻，"), twelve, 12, 0, 0},
		{"letters in Hebrew", framed("מרגרט היקרה,", hebrew, "אחיך האוהב, רוברט, ירושלים|שלך בידידות ובאהבה, אחיך הנאמן|תל אביב, כ״ה בכסלו שנת תרצ״ב, לילה|להתראות בקרוב, ונשיקות לילדים|נכתב בחיפה, בבית הקטן על שפת הים"), twelve, 12, 0, 0},
		{"letters in German", framed("Liebe Margarete,\n\nich habe lange nicht geschrieben. ", chapter,
			"In Liebe, Dein Bruder Robert|Viele Grüße aus dem kalten Hamburg|Mit herzlichen Grüßen an die Kinder|Es umarmt Dich Deine Schwester Anna"), twelve, 12, 0, 0},
		{"chapters, two of which begin in the middle of a sentence", framed("|what nobody had seen before.||and so it went on.|||who it was.||and so it went on.|||", chapter,
			"And then, at last, he saw|||||And she never told anybody|||||"), twelve, 12, 0, 0},
		{"pages with one line each", pictures, []string{"Part 1"}, 0, 0, 12},
		{"pages with one line of a text each", oneLine, []string{"Part 1"}, 0, 0, 12},
		{"pages of uncut lines", uncut, []string{"Part 1"}, 0, 0, 24},
		{"pages of talk", talk("“And number %d,” said the man with the"), []string{"Part 1"}, 0, 0, 12},
		{"pages of talk, with a longer end", talk("“And number %d?”\n\nHe looked at all the boats there.\nThen he held up the one with the"), []string{"Part 1"}, 0, 0, 12},
		{"any numbers", strings.Repeat("12\n\n"+chapter+"7\n\n"+chapter+"365\n\n"+chapter, 4), []string{"Part 1"}, 0, 0, 12},
	} {
		var labels []string
		h1, h2, number := 0, 0, 0
		for _, p := range pages(convert(t, c.text, "x.txt")) {
			labels = append(labels, p.label)
			for _, part := range p.parts {
				kind, text, _ := strings.Cut(part, " ")
				switch {
				case kind == "h1":
					h1++
				case kind == "h2":
					h2++
				case strings.Trim(text, "0123456789") == "":
					number++
				}
			}
		}
		if !slices.Equal(labels, c.labels) || h1 != c.h1 || h2 != c.h2 || number != c.number {
			t.Errorf("%s: pages %q with %d headings, %d headings inside, %d lone numbers; want %q, %d, %d, %d", c.name, labels, h1, h2, number, c.labels, c.h1, c.h2, c.number)
		}
	}
}

// Without chapters, the book is cut into parts of a good length, between two
// scenes if it has any.
func TestParts(t *testing.T) {
	scene := strings.Repeat(evening+"\n\n"+morning+"\n\n", 40) // 9,400 letters
	const chinese = "此开卷第一回也。作者自云：因曾历过一番梦幻之后，故将真事隐去，而借通灵之说，撰此石头记一书也。\n\n"
	for _, c := range []struct {
		name, text, strategy string
		parts, breaks        int
	}{
		{"a story of three scenes", evening + "\n\n* * *\n\n" + morning + "\n\n* * *\n\n" + evening, "separators", 1, 2},
		{"twelve long scenes", strings.TrimSuffix(strings.Repeat(scene+"* * *\n\n", 12), "* * *\n\n"), "separators", 3, 9},
		{"one endless scene", strings.Repeat(scene, 12), "fixed_size", 3, 0},
		{"a Chinese one", strings.Repeat(chinese, 2000), "fixed_size", 3, 0},
	} {
		res := convert(t, c.text, "x.txt")
		got, breaks := pages(res), 0
		for i, p := range got {
			if want := fmt.Sprintf("Part %d", i+1); p.label != want {
				t.Errorf("%s: a part is called %q, want %q", c.name, p.label, want)
			}
			for _, part := range p.parts {
				if part == "hr" {
					breaks++
				}
			}
		}
		if res.Strategy != c.strategy || len(got) != c.parts || breaks != c.breaks {
			t.Errorf("%s: %s, %d parts, %d breaks inside; want %s, %d, %d", c.name, res.Strategy, len(got), breaks, c.strategy, c.parts, c.breaks)
		}
	}
}

// A list of contents at the start is a page to read, not a page for every
// chapter with nothing on it.
func TestListOfContents(t *testing.T) {
	var list, book strings.Builder
	list.WriteString("CONTENTS\n\n")
	want := []page{{label: "Opening", parts: []string{"p The Whale", "p CONTENTS"}}}
	for i := 1; i <= 12; i++ {
		heading := fmt.Sprintf("CHAPTER %d. Boat Number %d.", i, i)
		list.WriteString(heading + "\n\n")
		want[0].parts = append(want[0].parts, "p "+heading)
		book.WriteString(heading + "\n\n" + evening + "\n\n")
		want = append(want, page{label: heading, parts: []string{"h1 " + heading, "p " + evening}})
	}
	if got := pages(convert(t, "The Whale\n\n"+list.String()+book.String(), "whale.txt")); !reflect.DeepEqual(got, want) {
		t.Errorf("the pages are\n%q\nwant\n%q", got, want)
	}
}

func wrap(text string, width int, indent string) string {
	var b strings.Builder
	line := indent
	for i, w := range strings.Fields(text) {
		if i > 0 && len(line)+1+len(w) > width {
			b.WriteString(line + "\n")
			line = w
			continue
		}
		if i > 0 {
			line += " "
		}
		line += w
	}
	return b.String() + line + "\n"
}

// Lines that were cut at the edge of a page are joined; lines that end where
// their writer wanted them to end are kept.
func TestLines(t *testing.T) {
	notes := []string{
		"The first of the boats came back at noon, with nobody on it.",
		"Nobody said a word.",
		"By then the whole town had come down to the harbour, and the baker had closed.",
		"“That is my brother’s boat,” said the woman with the lamp.",
		"It was.",
		"They pulled it up on the stones and looked at the sails and the ropes, all in good order.",
		"The second boat never came.",
		"In the evening they lit the lamp again, and it burned until the morning.",
		"Some say it is still burning.",
		"I have seen it myself, from the hill behind the church.",
	}
	paragraphsOf := func(lines []string) (out []string) {
		for _, l := range lines {
			out = append(out, "p "+l)
		}
		return out
	}
	const poem = "The lamp is low,\nthe water grey,\nand all the boats\nhave gone away."
	e, m := "p "+evening, "p "+morning
	const zh1 = "此开卷第一回也。作者自云：因曾历过一番梦幻之后，故将真事隐去，而借通灵之说，撰此石头记一书也。故曰甄士隐云云。但书中所记何事何人？"
	const zh2 = "原来女娲氏炼石补天之时，于大荒山无稽崖练成高经十二丈、方经二十四丈顽石三万六千五百零一块。娲皇氏只用了三万六千五百块，只单单剩了一块未用。"
	cut25 := func(s string) string {
		var b strings.Builder
		for i, r := range []rune(s) {
			if i > 0 && i%25 == 0 {
				b.WriteByte('\n')
			}
			b.WriteRune(r)
		}
		return b.String() + "\n"
	}
	for _, c := range []struct {
		name, text string
		reflowed   bool
		want       []string
	}{
		{"a poem in a novel", wrap(evening, 60, "") + "\n" + wrap(morning, 60, "") + "\n" + poem + "\n\n" + wrap(evening, 60, ""), true,
			[]string{e, m, "p " + strings.ReplaceAll(poem, "\n", "<br/>"), e}},
		{"a poem", poem + "\n\n" + poem, false,
			[]string{"p " + strings.ReplaceAll(poem, "\n", "<br/>"), "p " + strings.ReplaceAll(poem, "\n", "<br/>")}},
		{"paragraphs marked by their first line", strings.Repeat(wrap(evening, 60, "    ")+wrap(morning, 60, "    "), 3), true,
			[]string{e, m, e, m, e, m}},
		{"marked paragraphs, partly narrower", strings.Repeat(wrap(evening, 80, "    ")+wrap(morning, 80, "    "), 4) + strings.Repeat(wrap(evening, 56, "    "), 2), true,
			[]string{e, m, e, m, e, m, e, m, e, e}},
		{"paragraphs that begin with one space", strings.Repeat(wrap(evening+" "+morning, 72, " ")+wrap(morning+" "+evening, 72, " "), 3), true,
			[]string{e + " " + morning, m + " " + evening, e + " " + morning, m + " " + evening, e + " " + morning, m + " " + evening}},
		{"paragraphs that begin with no-break spaces", strings.Repeat(wrap(evening, 60, "\u00a0\u00a0")+wrap(morning, 60, "\u00a0\u00a0"), 3), true,
			[]string{e, m, e, m, e, m}},
		{"paragraphs that begin with a wide space", strings.Repeat(wrap(evening, 60, "\u2003")+wrap(morning, 60, "\u2003"), 3), true,
			[]string{e, m, e, m, e, m}},
		{"paragraphs that begin with a space and a tab", strings.Repeat(wrap(evening, 60, " \t")+wrap(morning, 60, " \t"), 3), true,
			[]string{e, m, e, m, e, m}},
		{"paragraphs without any mark", strings.Repeat(wrap(evening, 60, "")+wrap(morning, 60, ""), 3), true,
			[]string{e, m, e, m, e, m}},
		{"Chinese paragraphs without any mark", strings.Repeat(cut25(zh1)+cut25(zh2), 3), true,
			[]string{"p " + zh1, "p " + zh2, "p " + zh1, "p " + zh2, "p " + zh1, "p " + zh2}},
		{"every paragraph on one line", strings.Repeat(evening+"\nYes.\n"+morning+"\n", 2), false,
			[]string{e, "p Yes.", m, e, "p Yes.", m}},
		{"short paragraphs on one line each", strings.Join(notes, "\n"), false, paragraphsOf(notes)},
		{"scenes of paragraphs on one line each", strings.Repeat(evening+"\nYes.\n"+morning+"\n\n", 2), false,
			[]string{e, "p Yes.", m, e, "p Yes.", m}},
		{"words cut at a hyphen or dash", strings.Repeat(wrap(evening, 60, "")+"\n", 3) + "It was the well-known lamp of the well-to-do lady at the blue-\npainted door — the one that somebody had lit for the boats —\nand it burned low that night—as it had done before—\nor so. And then there were the boats of the other town --\nor what was left of them--\nand of ours.\n", true,
			[]string{e, e, e, "p It was the well-known lamp of the well-to-do lady at the blue-painted door — the one that somebody had lit for the boats — and it burned low that night—as it had done before—or so. And then there were the boats of the other town -- or what was left of them--and of ours."}},
		{"every paragraph on one line and indented", strings.Repeat("\t"+evening+"\n\tYes.\n", 2), false,
			[]string{e, "p Yes.", e, "p Yes."}},
		{"line ends of other systems", evening + "\r\r" + morning + "\u2028\u2028" + evening, false, []string{e, m, e}},
		{"a scene break without empty lines", strings.Repeat(wrap(evening, 60, "")+"* * *\n"+wrap(morning, 60, "")+"\n", 1), true,
			[]string{e, "hr", m}},
		{"a new page", evening + "\f" + morning, false, []string{e, m}},
		{"a control character", "Good \x00eve\x07ning.\n\n" + evening + strings.Repeat("\n\n"+morning, 20) + "\x1a", false,
			append([]string{"p Good evening.", e}, strings.Split(strings.Repeat(m+"\x00", 20), "\x00")[:20]...)},
	} {
		res := convert(t, c.text, "x.txt")
		var got []string
		for _, p := range pages(res) {
			got = append(got, p.parts...)
		}
		if !reflect.DeepEqual(got, c.want) || res.Reflowed != c.reflowed {
			t.Errorf("%s (reflowed %v):\n%q\nwant\n%q", c.name, res.Reflowed, got, c.want)
		}
	}
}

// letters is what must never get lost: everything but space and the marks
// that lines between scenes are made of.
func letters(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == 0xFEFF || r == 0xFFFE || r == 0xFFFF || strings.ContainsRune("*#~=_-", r) {
			return -1
		}
		return r
	}, s)
}

func lettersOf(res *Result) string {
	var b strings.Builder
	for _, p := range pages(res) {
		for _, part := range p.parts {
			_, text, _ := strings.Cut(part, " ")
			b.WriteString(strings.ReplaceAll(text, "<br/>", " "))
		}
	}
	return letters(b.String())
}

// A line without end becomes several paragraphs, and all of it arrives.
func TestLongLines(t *testing.T) {
	for name, unit := range map[string]string{
		"words": "In the beginning was the word. ", "one word": "beginning", "Chinese": "此开卷第一回也。", "one Chinese sentence": "此开卷第一回也", "brackets": "<",
	} {
		text := strings.Repeat(unit, 400<<10/len(unit))
		res := convert(t, text, "x.txt")
		if got, want := lettersOf(res), letters(text); got != want {
			t.Errorf("%s: the book has %d letters, the file has %d", name, len(got), len(want))
		}
		for _, p := range pages(res) {
			for _, part := range p.parts {
				if len(part) > maxParagraph+10 {
					t.Errorf("%s: a paragraph has %d bytes", name, len(part))
				}
				if name == "words" && !strings.HasSuffix(part, "word.") {
					t.Errorf("%s: a paragraph ends in %q", name, part[len(part)-20:])
				}
			}
		}
	}
}

// Files that would take all the time or memory there is, or make a book that
// the rest of the program or the Kobo cannot handle.
func TestHostileFiles(t *testing.T) {
	size := MaxFile
	if testbooks.RaceDetector {
		size = MaxFile / 20 // it is there to find races, not to wait for
	}
	fill := func(unit string) string { return strings.Repeat(unit, size/len(unit)-1) }
	some := func(unit string) string { return strings.Repeat(unit, size/len(unit)/5) }
	for _, c := range []struct {
		name, text, code string // the code it is refused with, or "" if it becomes a book
	}{
		{"over the limit", strings.Repeat("a", MaxFile+1), "TXT-004"},
		{"nothing but empty lines", fill("\n"), "TXT-002"},
		{"nothing but marks", "***", "TXT-002"},
		{"a letter on every line", fill("a\n"), "TXT-004"},
		{"one endless verse", fill(strings.Repeat("a\n", 15) + "\n"), "TXT-004"},
		{"numbered lines", fill("1\n\n"), "TXT-004"},
		{"numbered verses", some("1\n\nIn the beginning was the word.\n\n"), ""},
		{"a heading for every sentence", some("Chapter 1\n\nIn the beginning was the word.\n\n"), ""},
		{"lines between scenes", fill("a\n***\n"), "TXT-004"},
		{"lines and nothing between them", "a" + some("\n***\n"), ""},
		{"one long line", some("In the beginning was the word. "), ""},
		{"one long line of brackets", fill("<"), "TXT-004"},
		{"a picture", "\xff\xd8\xff\xe0" + fill("\x00\x10JFIF\x00\x01\x02"), "TXT-005"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var res *Result
			var err error
			testbooks.Within(t, 30*time.Second, func() { res, err = Convert([]byte(c.text), "x.txt", "") })
			if err != nil {
				var rej *model.Reject
				if !errors.As(err, &rej) || rej.Code != c.code {
					t.Fatalf("got %v, want %q", err, c.code)
				}
				return
			}
			if c.code != "" && !testbooks.RaceDetector {
				t.Fatalf("it became a book, want %s", c.code)
			}
			for _, name := range res.Files.Order {
				if got := len(res.Files.Get(name)); got > 2<<20 {
					t.Errorf("%s has %d bytes", name, got)
				}
			}
			if n := len(res.Files.Order); n > 9_900 {
				t.Errorf("%d files", n)
			}
		})
	}
}

// Whatever a file holds, its text arrives in the book, in order.
func FuzzConvert(f *testing.F) {
	f.Add("Chapter 1\n"+evening+"\n\n"+morning, "x.txt")
	f.Add("===\nI\n===\n\n* * *\n\nII\n\nIII\n\nIV\n\nV\n\nyes\n", "x.txt")
	f.Add(strings.Repeat(wrap(evening, 60, "    "), 5)+"第一章\n　　此开卷第一回也。\n作者自云", "a - b.txt")
	f.Add("a\r\rb\fc\x00\u2028d\u0085e\ufeff\v\uffff", "")
	f.Add(strings.Repeat("a\n", 40)+"\n\n\n&<>\"'", "x")
	f.Add("***", "x")
	f.Fuzz(func(t *testing.T, text, name string) {
		if !utf8.ValidString(text) {
			t.Skip()
		}
		res, err := Convert([]byte(text), name, "")
		if err != nil {
			var rej *model.Reject
			if !errors.As(err, &rej) {
				t.Fatal(err)
			}
			return
		}
		if got, want := lettersOf(res), letters(text); got != want {
			t.Errorf("the book says\n%q\nand the file\n%q", got, want)
		}
	})
}
