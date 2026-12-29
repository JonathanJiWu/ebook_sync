ebook_sync 1.2.0 comes out of a review of the whole program. It reads today's Kindle files by itself, looks after your library with daily copies, stays quick with thousands of books, and can be used with the keyboard alone. It also fixes faults with which one odd or damaged book could stop ebook_sync, so update from every earlier version.

**Not yet tested with a real Kobo.** ebook_sync has been tested against a simulated Kobo that makes the requests of a Kobo Libra 2 on firmware 4.x. The test suite ran on GitHub's Linux, Windows and macOS runners, and the browser tests of the app, in Chromium, on Linux and Windows. The app was also gone through in Firefox and in WebKit, the engine of Safari. The Windows zip was started there by the release checks, and the container image was started as a server starts it. Try it with a Kobo whose library you can download again: [this list](https://github.com/JonathanJiWu/ebook_sync/blob/v1.2.0/docs/KOBO_TEST.md) says what to do, step by step, and what should happen. [Is it safe for my Kobo?](https://github.com/JonathanJiWu/ebook_sync/blob/v1.2.0/README.md#is-it-safe-for-my-kobo) says what ebook_sync changes on the Kobo, how to undo it, and how to recover a Kobo. Not affiliated with Rakuten Kobo.

## What's new

**Books**

- **Kindle AZW3 files (KF8) are read without another program.** Of a file that holds the book in the old and the new format, the new one is used. A Kindle file that cannot be read says why: copy protection, damage, or another kind of file.
- **Text files (TXT) read better.** Lines that belong together become one paragraph, and poems keep their lines. A list of contents at the start no longer turns into chapters, nor, as a rule, do the page numbers of a scanned book. When ebook_sync is not sure how a file's letters are stored, it shows you a sample and asks.
- **Web pages, RTF and FB2 files are refused,** with the advice to save them as EPUB. Before, they became text books full of codes.
- **One odd or damaged book no longer stops ebook_sync.** Such a file could end the program, and again at every start when it was in your Kobo folder. It is now refused, with the reason, and everything else goes on.
- **Copy-protected books from the Kobo store are recognized.** Many went to the Kobo as empty or odd pages before. ebook_sync cannot send them; a book that you bought from Kobo is in your Kobo library already.
- **Books are cleaned more thoroughly.** Scripts, forms and links to pictures or fonts on the internet are taken out of every part of a book, without losing its text.
- **Damaged pictures and fonts stay behind.** Of a damaged picture, the part that is left is shown. A book that begins with a picture instead of a page is no longer taken for a protected one.
- **A long table of contents no longer strains the Kobo.** One with more than 2,000 entries is shortened evenly: a Kobo Libra 2 has restarted over a book with more than 5,000.
- **Chapters arrive whole.** EPUB files may write an empty element in a short form, which ebook_sync misread: in some books, the rest of the chapter was missing. Labels in drawings are shown again. Old Kindle books got two line breaks for each one, so poems were stretched.
- **No letter goes missing.** Some books say that their letters are stored in one way when they are stored in another. Their accented letters, quotes and dashes disappeared. In a few others, a code stood in place of a sign that the book describes itself.
- **Old Kindle books (MOBI) keep the names of their chapters.** Before, the Kobo listed them as "Section 1", "Section 2" and so on. A file that is made of several pages is no longer cut off after the first one.
- **A book's details are read better.** Authors who share one line ("A & B", "A, B and C") are told apart, an ISBN is found behind a label such as "ISBN-13:", and a "<" in a description no longer swallows the words after it.
- **Convert again.** Books already in your library keep the files they have. To give one the better conversion, click it, then *Convert again*: your Kobo gets it as an update.
- **What you corrected stays corrected.** The title, author, series and cover that you set are kept when you add a new version of the book.

**Your library**

- **A copy of the library's database every day,** kept for the last seven days that ebook_sync ran. If the database is ever damaged, ebook_sync says so when it starts, and puts the newest good copy in its place.
- **A damaged or missing book file is made again** from the file you added, when a Kobo asks for it.
- **What is saved stays saved, also when the power goes a moment later.** Before, the last things you did could be lost, and a book that you then added again could be on the Kobo twice.
- **One question about a file, and one answer.** A text file that needed two answers, one about its letters and one about the book it looks like, could never be added: each answer brought the other question back.
- **30 days in the Trash, then gone.** Books you deleted more than 30 days ago could not be restored any more, but their files and details stayed on the disk for good. They are now deleted.
- **The Kobo folder tells you which files it cannot add,** and why. It can now also be a link to a folder on another disk; before, nothing was added from there.
- **The app warns before the disk with your library is full.**
- **One ebook_sync at a time runs with a library.** A second one waits for the first to stop. If you double-click the program twice, one app opens; before, the second window showed an error.
- **Quick with a large library.** With 5,000 books, adding one takes about a seventh of the time it did, and each step of a Sync about a tenth.

**Your Kobo**

- **Pairing a Kobo again changes only the way to it,** also when you type the new address in by hand, or up to 30 days after you unpaired it. But a Kobo that synced with the Kobo store in between gets its books once more, except those that you removed from it: ebook_sync cannot tell it from one that was reset. Before, every Kobo got every book again, those that you had removed from it too, and an update of the book that you were reading was no longer held back.
- **An update no longer gets lost when a Sync breaks off.** If you went on reading the version you had, ebook_sync took that as a sign that the new one had arrived, and never sent it again.
- **Highlights should show up in more books.** Others found that a Kobo hides the highlights of a chapter if the book's list of contents gives anything but the plain address of its page. ebook_sync now writes the list that way wherever a chapter begins its page. Nobody has checked this on a real Kobo yet: see [what can still go wrong](https://github.com/JonathanJiWu/ebook_sync/blob/v1.2.0/docs/SAFETY.md#what-can-still-go-wrong).
- **The first Sync also works when the Kobo's sign-in at the store has run out.** The Kobo renews it by itself, now that it is told.

**The app**

- **It can be used with the keyboard alone, and with large text.** The focus is visible and stays where you are, and nothing sticks out of the page on a small screen. Fields, buttons and messages are marked up for screen readers, too, but nobody has tried the app with one yet.
- **Nothing you type gets lost** when something else changes in the app at the same time, when saving fails after you closed the book's window, or when you are signed out in the meantime. You are asked before you leave the page with something unsaved, or while it writes to your Kobo.
- **When ebook_sync does not answer, the app says so everywhere,** and never shows an action as done that failed. Before, a book's window hid that message, and so did a server's proxy.
- **More than six open tabs work.** They blocked each other before.
- **When a Kobo keeps breaking off downloads,** the app says that the Kobo may be full.
- **A Help link** at the bottom of the page.

**Online**

- **Signing out ends the session on the server too.** A stranger who tries passwords can no longer lock you out of a browser that you have signed in with before.
- **The app loads faster:** in about a third of the time with 1,000 books, on a connection of 10 Mbit/s.
- **A server with 512 MB of memory is enough** for books of up to about 100 MB. A larger one is refused with that reason. Before, it could stop the server.

It is built with a newer version of Go and of the libraries it uses, in which known security faults are fixed. The zip and the container image now carry the licenses of those components.

## Updating the Windows app

Close the ebook_sync window, extract this zip over the old folder (replace the files), and double-click `ebsync.exe`. Your library, settings and pairing are kept in `%LOCALAPPDATA%\ebook_sync`, so the Kobo does not need pairing again, and no book is sent again.

Files in your Kobo folder that an older version could not read are tried once more at the first start.

Older versions left a copy of the Kobo's own database, `KoboReader-….sqlite`, in the folder `backups` in `%LOCALAPPDATA%\ebook_sync` each time you paired. ebook_sync does not need those files. They say what is on your Kobo and hold the keys to your Kobo account, so delete them.

## Updating a home server

In the folder with `docker-compose.yml`, run `docker compose pull`, then `docker compose up -d`, or use your NAS app's way to update an image. You stay signed in, and the Kobo does not need pairing again. [Run ebook_sync online](https://github.com/JonathanJiWu/ebook_sync/blob/v1.2.0/docs/ONLINE.md) has the steps for a new server.

## Going back to 1.1.0

The library can still be used with 1.1.0: put the old program back in the same way. Books that were added or converted with 1.2.0 stay as they are.

## Install on Windows

1. Download **ebook_sync-1.2.0-windows-x64.zip** below (64-bit Windows 10 or 11) and extract it to a folder you keep.
2. Double-click `ebsync.exe`. A window opens, and the app opens in your browser.
   - The program is not signed, so Windows may say "Windows protected your PC". Click **More info**, then **Run anyway**.
   - When Windows asks whether ebsync may use the network, allow it on **private** networks. That is how your Kobo reaches this computer.
3. Follow the setup in the app: connect the Kobo with its USB cable and tap **Connect** on it, click **Find my Kobo**, then **Pair this Kobo**. Eject the Kobo, wait for its Home screen, and tap **Sync**. The first book to arrive is a short welcome book.

## Known limitations

- Not tried on a real Kobo, nor in Safari, nor on a real phone, nor by people who use a screen reader.
- The app does not tell you when a new version of ebook_sync is out.
- The Windows app's Kobo reaches the computer over plain HTTP on your local network, at an address with a secret token in it. Use it on a network you trust.
- The Kobo's first Sync needs the Kobo store to be reachable once.
- Books with copy protection (DRM) cannot be added. PDFs are not supported.
- A book without a cover gets a plain one with its title and author. Letters other than Latin, Greek and Cyrillic ones are missing there, so the cover of a Chinese book is empty. You can choose a picture for it in the app.
- Online, pairing from the browser needs Chrome or Edge on a computer, and the Kobo needs to trust the address's certificate: see [Check that a Kobo can reach the server](https://github.com/JonathanJiWu/ebook_sync/blob/v1.2.0/docs/ONLINE.md#check-that-a-kobo-can-reach-the-server).
- More in the [notes for developers](https://github.com/JonathanJiWu/ebook_sync/blob/v1.2.0/docs/DEVELOPMENT.md#known-limitations-and-differences-from-the-plan).

## Checking the download

`SHA256SUMS.txt` lists the zip's SHA-256. In PowerShell, `Get-FileHash ebook_sync-1.2.0-windows-x64.zip` should show the same value. The zip and the container image were built by this repository's [CI](https://github.com/JonathanJiWu/ebook_sync/blob/v1.2.0/.github/workflows/ci.yml) from the `v1.2.0` tag. The zip's build is reproducible: `scripts/release-windows.sh 1.2.0` on that commit, with Go 1.26.12, gives the same zip.
