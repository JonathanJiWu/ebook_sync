// Command ebsync runs the ebook_sync hub and manages its library.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/JonathanJiWu/ebook_sync/internal/desktop"
	"github.com/JonathanJiWu/ebook_sync/internal/gateway"
	"github.com/JonathanJiWu/ebook_sync/internal/hub"
	"github.com/JonathanJiWu/ebook_sync/internal/library"
	"github.com/JonathanJiWu/ebook_sync/internal/model"
	"github.com/JonathanJiWu/ebook_sync/internal/pairing"
	"github.com/JonathanJiWu/ebook_sync/internal/pipeline"
	"github.com/JonathanJiWu/ebook_sync/internal/store"
	"github.com/JonathanJiWu/ebook_sync/internal/web"
)

// version is set at build time: -ldflags "-X main.version=v1.0.0".
var version = "dev"

const usage = `ebsync: sync DRM-free books to a Kobo over Wi-Fi.

Usage: ebsync [--data DIR] [command] [arguments]

  (no command)          run the hub and open the app; if it already runs, open the app
  serve                 run the hub: the Kobo endpoint, the app and the folder watcher
  host                  run the hub online: the app and the Kobo endpoint on one port,
                        at EBSYNC_PUBLIC_URL, behind the password in EBSYNC_PASSWORD
  pair                  point a USB-connected Kobo at this computer (one time)
  unpair                restore the Kobo's original settings over USB
  add FILE...           add books to the library
  resolve ID DECISION   decide on a file that needs input (new, update, dismiss, encoding:NAME)
  list                  list the library
  show BOOK             show a book's revisions and delivery status
  rm BOOK               move a book to the Trash
  restore BOOK          restore a book from the Trash
  rollback BOOK REV     publish an earlier revision again
  convert FILE          convert one file to KEPUB (or --epub) without adding it
  devices               list paired Kobos
  doctor                check the setup
  recover               put the newest daily copy of the library's database in the
                        place of a damaged one
  version               print the version

BOOK is a book ID or a unique prefix of one. The library lives in
` + "`ebsync --data`" + ` (default: %s).
`

func main() {
	data := flag.String("data", hub.DefaultDataDir(), "data directory")
	showVersion := flag.Bool("version", false, "print the version")
	flag.Usage = func() { fmt.Fprintf(os.Stderr, usage, hub.DefaultDataDir()) }
	flag.Parse()
	if *showVersion {
		fmt.Println("ebsync", version)
		return
	}
	if flag.NArg() == 0 {
		// No command, as when the program is double-clicked.
		if err := launch(*data); err != nil {
			fmt.Fprintf(os.Stderr, "\nebook_sync stopped: %v\n", err)
			pauseIfOwnConsole()
			os.Exit(1)
		}
		return
	}
	cmd, args := flag.Arg(0), flag.Args()[1:]
	var err error
	switch cmd {
	case "serve":
		err = serve(*data, args)
	case "host":
		err = host(*data, args)
	case "pair":
		err = pair(*data, args)
	case "unpair":
		err = unpair(*data, args)
	case "add":
		err = add(*data, args)
	case "resolve":
		err = resolve(*data, args)
	case "list", "ls":
		err = list(*data)
	case "show":
		err = show(*data, args)
	case "rm", "delete":
		err = rm(*data, args)
	case "restore":
		err = restore(*data, args)
	case "rollback":
		err = rollback(*data, args)
	case "convert":
		err = convert(args)
	case "devices":
		err = devices(*data)
	case "doctor":
		err = doctor(*data)
	case "recover":
		err = recoverLibrary(*data)
	case "version":
		fmt.Println("ebsync", version)
	case "help", "-h", "--help":
		flag.Usage()
	default:
		fmt.Fprintf(os.Stderr, "ebsync: unknown command %q\n\n", cmd)
		flag.Usage()
		pauseIfOwnConsole()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "ebsync %s: %v\n", cmd, err)
		pauseIfOwnConsole()
		os.Exit(1)
	}
}

func open(data string) (*hub.Hub, error) {
	return hub.Open(data, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
}

// launch runs the hub and opens the app, or opens the app of the hub that
// already runs: double-clicking the program again brings the app back.
func launch(data string) error {
	setConsoleTitle("ebook_sync")
	cfg, err := hub.LoadConfig(data)
	if err != nil {
		return err
	}
	if hubAnswers(cfg.UIPort) {
		return openRunning(data, cfg.UIPort)
	}
	err = serve(data, []string{"--open"})
	if errors.Is(err, hub.ErrPortInUse) {
		// The program was double-clicked again before it had started.
		for range 20 {
			if hubAnswers(cfg.UIPort) {
				return openRunning(data, cfg.UIPort)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	var broken *store.Broken
	if errors.As(err, &broken) && broken.Copies && ownConsole() {
		// Whoever double-clicked the program has no command line.
		fmt.Printf("\nebook_sync cannot start: the library's database, %s, %s.\n\n", broken.Path, broken.Problem)
		fmt.Println("There are daily copies of it. If the newest one takes its place, only the")
		fmt.Println("books and changes since then are missing.")
		fmt.Print("Type yes and press Enter to do that, or only press Enter to change nothing: ")
		answer, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if !strings.EqualFold(strings.TrimSpace(answer), "yes") {
			return err
		}
		if err := recoverLibrary(data); err != nil {
			return err
		}
		return serve(data, []string{"--open"})
	}
	return err
}

// openRunning opens the app of the hub that already runs.
func openRunning(data string, port int) error {
	secret, err := hub.ReadUISecret(data)
	if err != nil {
		return fmt.Errorf("ebook_sync is already running, but not with the library in %s: %w", data, err)
	}
	fmt.Println("ebook_sync is already running. Opening the app in your browser.")
	showApp(fmt.Sprintf("http://127.0.0.1:%d/?k=%s", port, secret))
	if ownConsole() {
		time.Sleep(4 * time.Second) // time to read the message before the window closes
	}
	return nil
}

// recoverLibrary puts the newest daily copy of the library's database in the
// place of a damaged one.
func recoverLibrary(data string) error {
	// A version up to 1.1.0 does not mark the library as in use.
	cfg, _ := hub.LoadConfig(data)
	if hubAnswers(cfg.UIPort) || (os.Getenv("EBSYNC_PUBLIC_URL") != "" && answers(hostPort(), "/healthz", "ok\n")) {
		return errors.New("ebook_sync is running: stop it first")
	}
	done, err := store.Recover(data, time.Now())
	if err != nil {
		return err
	}
	fmt.Printf("\nThe library is as it was on %s.\n", done.Day.Format("2 January 2006"))
	fmt.Println("Books and changes since then are missing. Books in the Kobo folder come back by")
	fmt.Println("themselves; add the others again. A Kobo paired since then must be paired again.")
	fmt.Printf("The damaged database is in %s. You can delete that folder.\n", done.Kept)
	return nil
}

// showApp opens the app in the browser, or says where it is.
func showApp(link string) {
	if err := desktop.Open(link); err != nil {
		fmt.Printf("Open this link in your browser: %s\n", link)
	}
}

func serve(data string, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	folder := fs.String("folder", "", "the Kobo folder to watch (default from config.json)")
	port := fs.Int("port", 0, "Kobo endpoint port (default 28765)")
	uiPort := fs.Int("ui-port", 0, "app port on 127.0.0.1 (default 28766)")
	noWatch := fs.Bool("no-watch", false, "don't watch the Kobo folder")
	openUI := fs.Bool("open", false, "open the app in a browser")
	verbose := fs.Bool("v", false, "log every request")
	_ = fs.Parse(args)
	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	var logOut io.Writer = os.Stderr
	if f, err := openLog(data, time.Now); err == nil {
		defer f.Close()
		logOut = io.MultiWriter(os.Stderr, f)
	}
	h, err := hub.Open(data, slog.New(slog.NewTextHandler(logOut, &slog.HandlerOptions{Level: level})))
	if err != nil {
		return err
	}
	defer h.Close()
	if *folder != "" {
		h.Cfg.KoboFolder = *folder
	}
	if *port != 0 {
		h.Cfg.GatewayPort = *port
	}
	if *uiPort != 0 {
		h.Cfg.UIPort = *uiPort
	}
	if *noWatch {
		h.Cfg.Watch = false
	}
	secret, err := h.UISecret()
	if err != nil {
		return err
	}
	cfg := h.Config()
	link := fmt.Sprintf("http://127.0.0.1:%d/?k=%s", cfg.UIPort, secret)
	h.OnListening = func() {
		printBanner(data, cfg, link)
		if *openUI {
			showApp(link)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ui := web.New(h, secret, cfg.UIPort)
	ui.Version = version
	err = h.Serve(ctx, ui)
	if err == nil {
		fmt.Println("ebook_sync stopped.")
	}
	return err
}

// host runs the hub online, as in a container on a hosting service: the app
// and the Kobo's endpoint share one port behind the host's HTTPS proxy, the
// app asks for a password, and Kobos are paired from the browser.
func host(data string, args []string) error {
	fs := flag.NewFlagSet("host", flag.ExitOnError)
	publicURL := fs.String("public-url", os.Getenv("EBSYNC_PUBLIC_URL"), "the address the app and the Kobo reach this server at, like https://books.example.com (default $EBSYNC_PUBLIC_URL)")
	listen := fs.String("listen", "", "the address to listen on (default :$PORT, or :8080)")
	verbose := fs.Bool("v", false, "log every request")
	_ = fs.Parse(args)
	origin, err := hub.ParseOrigin(*publicURL)
	if err != nil {
		return err
	}
	password := os.Getenv("EBSYNC_PASSWORD")
	if utf8.RuneCountInString(password) < web.MinPasswordLength {
		return fmt.Errorf("set EBSYNC_PASSWORD to the password of the app, at least %d characters long", web.MinPasswordLength)
	}
	addr := *listen
	if addr == "" {
		addr = ":" + hostPort()
	}
	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	h, err := hub.Open(data, log)
	var broken *store.Broken
	if errors.As(err, &broken) && broken.Copies {
		// Most servers have no one to ask, and no command line.
		fmt.Printf("The library's database, %s, %s.\n", broken.Path, broken.Problem)
		if err := recoverLibrary(data); err != nil {
			return err
		}
		h, err = hub.Open(data, log)
	}
	if err != nil {
		return err
	}
	defer h.Close()
	h.Cfg.Watch = false
	h.Online = &hub.Online{Origin: origin}
	h.G.SetOrigin(origin)
	secret, err := h.UISecret()
	if err != nil {
		return err
	}
	ui := web.New(h, secret, 0)
	ui.Version = version
	ui.Online = &web.Online{Origin: origin, Password: password}
	h.OnListening = func() {
		fmt.Printf("\n  ebook_sync %s is running online.\n\n", version)
		fmt.Printf("  App and Kobo address:  %s\n", origin)
		fmt.Printf("  Listening on:          %s\n", addr)
		fmt.Printf("  Library data:          %s\n\n", data)
		if !h.Online.Secure() {
			fmt.Println("  The address is not https: the password, your books and the Kobo's sync")
			fmt.Println("  link travel unencrypted. Use it only on a network you trust.")
			fmt.Println()
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err = h.ServeOnline(ctx, addr, ui)
	if err == nil {
		fmt.Println("ebook_sync stopped.")
	}
	return err
}

// hostPort is the port of a hub that runs online: $PORT, as hosting services
// set it, or 8080.
func hostPort() string {
	if p := os.Getenv("PORT"); p != "" {
		return p
	}
	return "8080"
}

func printBanner(data string, cfg hub.Config, link string) {
	fmt.Printf("\n  ebook_sync %s is running.\n\n", version)
	fmt.Printf("  App:           %s\n", link)
	fmt.Printf("  Kobo folder:   %s\n", cfg.KoboFolder)
	fmt.Printf("                 (books you put in this folder are added to your library)\n")
	fmt.Printf("  Library data:  %s\n", data)
	addrs := pairing.LANAddresses()
	for _, a := range addrs {
		fmt.Printf("  Kobo address:  http://%s:%d/  (open it in the Kobo's web browser to test the connection)\n", a, cfg.GatewayPort)
	}
	if len(addrs) == 0 {
		fmt.Println("  Kobo address:  none yet. Connect this computer to the same Wi-Fi as your Kobo.")
	}
	fmt.Println()
	if runtime.GOOS == "windows" {
		fmt.Println("  If Windows asks whether ebsync may use the network, allow it on private")
		fmt.Println("  networks: that is how your Kobo reaches this computer.")
		fmt.Println()
	}
	if ownConsole() {
		fmt.Println("  Keep this window open while your Kobo syncs. Close it to stop ebook_sync.")
	} else {
		fmt.Println("  Press Ctrl+C to stop.")
	}
	fmt.Println()
}

func volume(path string) (*pairing.Volume, error) {
	if path != "" {
		return pairing.Open(pairing.CleanRoot(path))
	}
	vols := pairing.FindVolumes()
	switch len(vols) {
	case 0:
		return nil, errors.New("no Kobo found; connect it by USB, tap Connect on it, or pass --volume")
	case 1:
		return vols[0], nil
	}
	var roots []string
	for _, v := range vols {
		roots = append(roots, v.Root)
	}
	return nil, fmt.Errorf("several Kobos found (%s); pass --volume", strings.Join(roots, ", "))
}

func pair(data string, args []string) error {
	fs := flag.NewFlagSet("pair", flag.ExitOnError)
	vol := fs.String("volume", "", "the Kobo's mount point")
	ip := fs.String("ip", "", "this computer's IPv4 address on the Kobo's network")
	force := fs.Bool("force", false, "pair a firmware version that is not verified")
	_ = fs.Parse(args)
	v, err := volume(*vol)
	if err != nil {
		return err
	}
	h, err := open(data)
	if err != nil {
		return err
	}
	defer h.Close()
	fmt.Printf("Found Kobo %s, serial %s, firmware %s at %s\n", v.Model, v.Serial, v.Firmware, v.Root)
	res, err := h.Pair(v, *ip, *force)
	switch {
	case errors.Is(err, hub.ErrUnverifiedFirmware):
		return fmt.Errorf("%v; run again with --force to pair anyway", err)
	case errors.Is(err, hub.ErrNoAddress):
		return fmt.Errorf("%v, or give this computer's address with --ip", err)
	case err != nil:
		return err
	}
	for _, w := range res.Warnings {
		fmt.Println("Note:", w)
	}
	if res.Baseline.Error == "" {
		fmt.Printf("Before pairing: %s and %s.\n", plural(res.Baseline.StoreBooks, "store book"), plural(res.Baseline.SideloadedBooks, "sideloaded book"))
	}
	fmt.Printf("Paired. The Kobo now syncs with %s\nBackups: %s (on the Kobo) and %s\n\n", res.Endpoint, res.Result.DeviceBackup, res.Result.LaptopBackup)
	fmt.Println("Next: eject the Kobo, make sure `ebsync serve` is running, wait for the Home screen, and tap Sync.")
	return nil
}

func unpair(data string, args []string) error {
	fs := flag.NewFlagSet("unpair", flag.ExitOnError)
	vol := fs.String("volume", "", "the Kobo's mount point")
	_ = fs.Parse(args)
	v, err := volume(*vol)
	if err != nil {
		return err
	}
	h, err := open(data)
	if err != nil {
		return err
	}
	defer h.Close()
	from, err := h.Unpair(v)
	if err != nil {
		return err
	}
	if from == "" {
		fmt.Printf("No backup was on the Kobo, so its sync endpoint was set back to %s.\n", pairing.StoreEndpoint)
	} else {
		fmt.Printf("Restored the Kobo's sync settings from %s.\n", filepath.Base(from))
	}
	fmt.Println("Eject the Kobo; it syncs with the Kobo store again.")
	return nil
}

func add(data string, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: ebsync add FILE [FILE ...]")
	}
	h, err := open(data)
	if err != nil {
		return err
	}
	defer h.Close()
	failed := 0
	for _, p := range args {
		b, err := pipeline.ReadFile(p)
		if err != nil {
			fmt.Printf("%s: %v\n", p, err)
			failed++
			continue
		}
		res, err := h.L.Ingest(library.IngestRequest{Data: b, Filename: filepath.Base(p), CreatedBy: "drop"})
		if err != nil {
			return err
		}
		switch res.Outcome {
		case library.OutcomePublished:
			fmt.Printf("%s: added as %s (rev %d)\n", p, short(res.BookID), res.Rev)
		case library.OutcomeNeedsInput:
			fmt.Printf("%s: %s\n  Decide with: ebsync resolve %d new|update|dismiss", p, res.Message, res.IntakeID)
			if res.Reason == library.ReasonTxtEncoding {
				fmt.Printf("|encoding:NAME (candidates: %v)", res.Options["encodings"])
			}
			fmt.Println()
		default:
			fmt.Printf("%s: %s\n", p, res.Message)
			if res.Outcome == library.OutcomeRejected || res.Outcome == library.OutcomeFailed {
				failed++
			}
		}
	}
	if failed > 0 {
		return fmt.Errorf("%s not added", plural(failed, "file"))
	}
	return nil
}

func resolve(data string, args []string) error {
	if len(args) != 2 {
		return errors.New("usage: ebsync resolve INTAKE_ID new|update|dismiss|encoding:NAME")
	}
	id, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil {
		return err
	}
	h, err := open(data)
	if err != nil {
		return err
	}
	defer h.Close()
	res, err := h.L.ResolveIntake(id, args[1])
	if err != nil {
		return err
	}
	fmt.Println(res.Message)
	return nil
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func findBook(h *hub.Hub, prefix string) (*library.Book, error) {
	books, err := h.L.Books(nil, "")
	if err != nil {
		return nil, err
	}
	var found []*library.Book
	for _, b := range books {
		if strings.HasPrefix(b.BookID, strings.ToLower(prefix)) {
			found = append(found, b)
		}
	}
	switch len(found) {
	case 0:
		return nil, fmt.Errorf("no book %q", prefix)
	case 1:
		return found[0], nil
	}
	return nil, fmt.Errorf("%q matches %d books; use more characters", prefix, len(found))
}

func list(data string) error {
	h, err := open(data)
	if err != nil {
		return err
	}
	defer h.Close()
	books, err := h.L.Books(nil, "")
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tTITLE\tAUTHORS\tREV\tFORMAT\tSTATUS")
	for _, b := range books {
		if b.Rec == nil {
			continue
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\t%s\n", short(b.BookID), clip(b.Rec.Metadata.Title, 48), clip(strings.Join(b.Rec.Metadata.AuthorNames(), ", "), 28),
			b.CurrentRev, b.Rec.Artifact.Format, b.Status)
	}
	return tw.Flush()
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func show(data string, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: ebsync show BOOK")
	}
	h, err := open(data)
	if err != nil {
		return err
	}
	defer h.Close()
	b, err := findBook(h, args[0])
	if err != nil {
		return err
	}
	m := b.Rec.Metadata
	fmt.Printf("%s\n  by %s\n  id %s · %s · rev %d (content %d) · %s, %d bytes\n", m.Title, strings.Join(m.AuthorNames(), ", "), b.BookID, b.Status,
		b.CurrentRev, b.Rec.ContentRev, b.Rec.Artifact.Format, b.Rec.Artifact.Size)
	revs, err := h.L.Revisions(b.BookID)
	if err != nil {
		return err
	}
	fmt.Println("\nRevisions (newest first):")
	for _, r := range revs {
		line := fmt.Sprintf("  rev %d  %s  %s  %s", r.Rev, r.CreatedAt, strings.Join(r.ChangeKinds, ","), r.State)
		if r.DiffFromParent != nil {
			line += fmt.Sprintf("  (%.1f%% of paragraphs, anchor risk %s)", r.DiffFromParent.TextChangeRatio*100, r.DiffFromParent.AnchorRisk)
		}
		fmt.Println(line)
	}
	ids, _ := gateway.DeviceIDs(h.S.DB)
	for _, d := range ids {
		st, err := h.L.DeviceState(nil, d)
		if err != nil {
			return err
		}
		for _, e := range st.Entries {
			if e.Book.BookID != b.BookID {
				continue
			}
			status := "on the Kobo"
			switch {
			case e.NeedsNew:
				status = "waiting for Sync"
			case e.NeedsContent:
				status = fmt.Sprintf("update to rev %d waiting for Sync", b.CurrentRev)
			}
			if e.Policy != library.PolicyDeliver {
				status += " (held: " + e.HoldReason + ")"
			}
			fmt.Printf("\nKobo %s: %s\n", short(d), status)
		}
	}
	return nil
}

func rm(data string, args []string) error {
	fs := flag.NewFlagSet("rm", flag.ExitOnError)
	yes := fs.Bool("yes", false, "delete even if the book is being read")
	_ = fs.Parse(args)
	if fs.NArg() != 1 {
		return errors.New("usage: ebsync rm [--yes] BOOK")
	}
	h, err := open(data)
	if err != nil {
		return err
	}
	defer h.Close()
	b, err := findBook(h, fs.Arg(0))
	if err != nil {
		return err
	}
	if err := h.L.Trash(b.BookID, *yes); errors.Is(err, library.ErrNeedsConfirm) {
		return errors.New("this book is being read on your Kobo; run again with --yes to delete it anyway")
	} else if err != nil {
		return err
	}
	fmt.Printf("Moved %q to the Trash; `ebsync restore` brings it back within %d days. It leaves your Kobo at the next Sync.\n", b.Rec.Metadata.Title, library.TrashDays)
	return nil
}

func restore(data string, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: ebsync restore BOOK")
	}
	h, err := open(data)
	if err != nil {
		return err
	}
	defer h.Close()
	b, err := findBook(h, args[0])
	if err != nil {
		return err
	}
	if err := h.L.Restore(b.BookID); err != nil {
		return err
	}
	fmt.Printf("Restored %q. It returns to your Kobo at the next Sync.\n", b.Rec.Metadata.Title)
	return nil
}

func rollback(data string, args []string) error {
	if len(args) != 2 {
		return errors.New("usage: ebsync rollback BOOK REV")
	}
	rev, err := strconv.Atoi(args[1])
	if err != nil {
		return err
	}
	h, err := open(data)
	if err != nil {
		return err
	}
	defer h.Close()
	b, err := findBook(h, args[0])
	if err != nil {
		return err
	}
	rec, err := h.L.Rollback(b.BookID, rev)
	if err != nil {
		return err
	}
	fmt.Printf("Published rev %d with the content of rev %d.\n", rec.Rev, rev)
	return nil
}

func convert(args []string) error {
	fs := flag.NewFlagSet("convert", flag.ExitOnError)
	out := fs.String("o", "", "output file, replaced if it is there (default: a new file next to the input)")
	asEPUB := fs.Bool("epub", false, "write EPUB for the Adobe renderer instead of KEPUB")
	encoding := fs.String("encoding", "", "encoding of a text file, for one that is not recognized")
	_ = fs.String("mobitool", "", "not needed any more: AZW3 (KF8) books are read without another program")
	_ = fs.Parse(args)
	in := fs.Arg(0)
	if in != "" {
		_ = fs.Parse(fs.Args()[1:]) // options may also follow the file
	}
	if in == "" || fs.NArg() != 0 {
		return errors.New("usage: ebsync convert [-o OUT] [--epub] [--encoding NAME] FILE")
	}
	data, err := pipeline.ReadFile(in)
	if err != nil {
		return err
	}
	a, r, err := hub.Convert(data, filepath.Base(in), *asEPUB, pipeline.Options{TxtEncoding: *encoding})
	var rej *model.Reject
	if errors.As(err, &rej) {
		return fmt.Errorf("%s (%s)", rej.Message, rej.Code)
	}
	if err != nil {
		return err
	}
	dest := *out
	if dest == "" {
		dest = convertedName(in, a.Format)
		if _, err := os.Lstat(dest); err == nil {
			return fmt.Errorf("%s already exists; to replace it, name it with -o", dest)
		}
	} else if sameFile(in, dest) {
		return fmt.Errorf("%s is the book itself; choose another name for the new one", dest)
	}
	if err := store.WriteFile(dest, a.Data, 0o644); err != nil {
		return err
	}
	fmt.Printf("%s → %s (%s, %d bytes): %q by %s\n", in, dest, a.Format, len(a.Data), r.Metadata.Title, strings.Join(r.Metadata.AuthorNames(), ", "))
	for _, f := range a.Validation.Findings {
		if f.Severity != model.SevInfo {
			fmt.Printf("  %s %s: %s\n", f.Severity, f.Code, f.Message)
		}
	}
	return nil
}

// convertedName names the book made from the file in, next to it. A Kobo
// book does not get its own name again.
func convertedName(in, format string) string {
	base := strings.TrimSuffix(in, filepath.Ext(in))
	if ext := filepath.Ext(base); strings.EqualFold(ext, ".kepub") {
		base = strings.TrimSuffix(base, ext)
	}
	if format != model.FormatKEPUB {
		return base + ".converted.epub"
	}
	if name := base + ".kepub.epub"; !strings.EqualFold(name, in) {
		return name
	}
	return base + ".converted.kepub.epub"
}

func sameFile(a, b string) bool {
	fa, err := os.Stat(a)
	if err != nil {
		return false
	}
	fb, err := os.Stat(b)
	return err == nil && os.SameFile(fa, fb)
}

func devices(data string) error {
	h, err := open(data)
	if err != nil {
		return err
	}
	defer h.Close()
	rows, err := h.S.DB.Query(`SELECT device_id, name, serial, firmware, endpoint_url, COALESCE(bound_at,''), COALESCE(last_sync_at,''), revoked FROM devices ORDER BY created_at`)
	if err != nil {
		return err
	}
	defer rows.Close()
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tSERIAL\tFIRMWARE\tENDPOINT\tSTATUS\tLAST SYNC")
	for rows.Next() {
		var id, name, serial, fw, ep, bound, last string
		var revoked int
		if err := rows.Scan(&id, &name, &serial, &fw, &ep, &bound, &last, &revoked); err != nil {
			return err
		}
		status := "paired"
		switch {
		case revoked != 0:
			status = "forgotten"
		case bound == "":
			status = "waiting for first Sync"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", short(id), name, serial, fw, ep, status, last)
	}
	return tw.Flush()
}

func doctor(data string) error {
	ok := func(good bool, msg string, a ...any) {
		mark := "ok  "
		if !good {
			mark = "FAIL"
		}
		fmt.Printf("[%s] %s\n", mark, fmt.Sprintf(msg, a...))
	}
	h, err := open(data)
	if err != nil {
		ok(false, "open the library in %s: %v", data, err)
		return err
	}
	defer h.Close()
	ok(true, "library at %s", data)
	books, _ := h.L.Books(nil, "active")
	ok(true, "%s in the library", plural(len(books), "book"))
	if fi, err := os.Stat(h.Cfg.KoboFolder); err == nil && fi.IsDir() {
		ok(true, "Kobo folder %s", h.Cfg.KoboFolder)
	} else {
		ok(false, "Kobo folder %s does not exist yet (it is created when the hub starts)", h.Cfg.KoboFolder)
	}
	if addrs := pairing.LANAddresses(); len(addrs) > 0 {
		ok(true, "private network address(es): %s", strings.Join(addrs, ", "))
	} else {
		ok(false, "no private network address; connect this computer to the same Wi-Fi as the Kobo")
	}
	for _, p := range []int{h.Cfg.GatewayPort, h.Cfg.UIPort} {
		l, err := net.Listen("tcp", fmt.Sprintf(":%d", p))
		if err == nil {
			l.Close()
			ok(true, "port %d is free (the hub is not running)", p)
			continue
		}
		if hubAnswers(p) {
			ok(true, "port %d is in use by the running hub", p)
		} else {
			ok(false, "port %d is in use by another program; set another port in %s", p, filepath.Join(data, "config.json"))
		}
	}
	c := &http.Client{Timeout: 5 * time.Second}
	if resp, err := c.Get(h.Cfg.Upstream + "/v1/initialization"); err == nil {
		resp.Body.Close()
		ok(true, "the Kobo store answers (%s)", resp.Status)
	} else {
		ok(false, "the Kobo store is unreachable: %v (a Kobo's first Sync needs it; after that, hub books still sync while store books wait)", err)
	}
	if ids, _ := gateway.DeviceIDs(h.S.DB); len(ids) > 0 {
		ok(true, "%s", plural(len(ids), "paired Kobo"))
	} else {
		ok(false, "no paired Kobo yet; run `ebsync pair` with the Kobo connected by USB")
	}
	for _, v := range pairing.FindVolumes() {
		conf, err := os.ReadFile(v.ConfPath())
		if err != nil {
			ok(false, "Kobo at %s: cannot read its settings: %v", v.Root, err)
			continue
		}
		ep, n := pairing.GetKey(conf, pairing.Section, "api_endpoint")
		paired := strings.Contains(ep, "/kobo/")
		ok(paired && n == 1, "Kobo at %s (serial %s, firmware %s): api_endpoint %s", v.Root, v.Serial, v.Firmware, hub.RedactEndpoint(ep))
	}
	return nil
}

// hubAnswers reports whether the program on a local port is this hub: both
// the Kobo endpoint and the app answer "/" with a page titled ebook_sync.
func hubAnswers(port int) bool {
	return answers(strconv.Itoa(port), "/", "<title>ebook_sync</title>")
}

// answers reports whether a page of the program on a local port has a text.
func answers(port, page, text string) bool {
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Get("http://127.0.0.1:" + port + page)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return strings.Contains(string(b), text)
}
