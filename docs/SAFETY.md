# Is ebook_sync safe for my Kobo?

The details behind [Is it safe for my Kobo?](../README.md#is-it-safe-for-my-kobo) in the README:
what ebook_sync changes on a Kobo, how it checks its work, what can still go wrong, how to undo
it, and how to recover a Kobo.

No one can promise that without trying it on a real Kobo, and ebook_sync has not been tried on
one yet. What can be said: it changes one line in one settings file, keeps copies of that file,
and leaves alone any file it does not fully understand. We found no report of a Kobo that stopped
starting because a tool changed this line, though calibre-web, Komga, Kavita, BookLore and
Calibre-Web-Automated all change it. The known ways to make a Kobo unusable are a bad firmware
file, a bad firmware update and, rarely, a bad book.

## What changes on the Kobo

- **Over USB, one line.** `api_endpoint` in the `[OneStoreServices]` section of
  `.kobo/Kobo/Kobo eReader.conf` changes from `https://storeapi.kobo.com` to this computer's
  address. Copies of the file go next to it (`Kobo eReader.conf.ebsync-<time>`) and into the
  data folder on the computer. To count your books, ebook_sync copies the Kobo's library database
  to the computer, reads only the copy, and deletes it.
- **Never written:** the Kobo's database, its firmware, and `.kobo/KoboRoot.tgz` or the other
  files the Kobo installs updates from.
- **Over Wi-Fi,** the Kobo then syncs through ebook_sync. ebook_sync answers for its own books and
  passes everything else to the Kobo store unchanged. From its answers, the Kobo itself saves
  three cover settings in the same file (`image_host`, `image_url_template`,
  `image_url_quality_template`); unpairing puts them back.
- **Firmware updates** should not pass through ebook_sync. The Kobo sends only its requests for
  `storeapi.kobo.com` to `api_endpoint`, and it checks for updates at another Kobo server. That
  comes from other people's notes and has not been confirmed on firmware 4.38.

## How ebook_sync checks its work

- **It reads the file as the Kobo does.** The Kobo's reading software is built on Qt 5.2.1, and
  ebook_sync follows the rules of Qt 5.2.1's settings reader. The tests compare it with a
  statement-by-statement port of Qt's own code, on tricky files and on 21 million generated
  ones. ebook_sync refuses a file the Kobo could read differently, or one with anything the Kobo
  never writes itself (comments, binary data, over 1 MB), and then changes nothing.
- **It checks the edit before writing it.** The new file must differ from the old one only in that
  line, and the Kobo must read every other line exactly as before.
- **Copies first, then the change.** It saves the copies (on the computer, then on the Kobo) and
  reads each one back. Then it writes the new file to a temporary file, flushes it to the disk,
  puts it in place of the old one and reads it back. If any step fails, it puts the original back.
- **Unpairing** restores the changed lines from the copy taken before the first pairing. The tests
  check that the file is then byte for byte what it was.
- **Only a set-up Kobo.** It pairs only a Kobo whose settings file and database are there.
  Firmware other than 4.x needs a second, explicit yes.
- **Syncs stay small.** At most 5 new books per Sync (a setting), and at most 100 pages of
  ebook_sync's own changes in one Sync; the rest waits for the next. Every reply states its
  length: replies without one have been reported to break a Kobo's sync. A download is exactly
  the size the Kobo was told.
- **No made-up settings.** Until the Kobo store has been reached once, ebook_sync answers the
  Kobo's start-of-sync request with an error, as if the Kobo were offline. A partial list of
  settings instead would be saved by the Kobo, and a setting left out of it has been seen to be
  erased.
- **Books are checked** before they are sent. DRM-protected files are refused. Archives,
  chapters, images and fonts have size limits, and pages have limits on elements and nesting.
  Scripts and remote content are removed, and so are control characters in titles and other
  text. The table of contents is written anew and has at most 2,000 entries: a Libra 2 restarted
  over a book with more than 5,000. A picture or font stays only if it really is one, and
  pictures lose their notes and previews. Files that are none of the book's pages, pictures, fonts
  or styles are left out.

## What can still go wrong

- **It has not been tested on a real Kobo.** Everything above runs against a simulated Kobo and
  store (see [Verification](DEVELOPMENT.md#verification)). If you want to be the first to try it,
  [this list](KOBO_TEST.md) says what to do, step by step, and what should happen.
- **A book can crash the Kobo's reader.** That has happened with other tools and with books copied
  by hand: a Kobo Sage that kept restarting because of one book, and a Libra 2 restarted by its
  watchdog while opening a KEPUB with a huge table of contents. The checks above make this less
  likely, not impossible. See [If the Kobo is stuck](#if-the-kobo-is-stuck-or-will-not-start).
- **The Kobo syncs through this computer.** While ebook_sync is not running, Sync fails, store
  purchases included. They arrive with the next Sync that works.
- **Highlights and notes in your own books may not last, and Kobo gets them.** A Kobo that is
  signed in sends them to a server of Kobo's, for your own books too, and then takes over what that
  server answers. ebook_sync has no part in it. With other self-made sync servers, some people
  lost the highlights in their own books. Others kept them, mostly those whose server passes the
  store's answers on, as ebook_sync does. A Kobo also hides the highlights of a chapter if the
  book's list of contents gives anything but the plain address of its page. ebook_sync writes the
  list that way where it can. But some books, many from Project Gutenberg among them, keep several
  chapters on one page, and there it cannot. Nobody has tried all this with ebook_sync yet, so
  don't rely on highlights until you have seen them stay.
- **At home, the connection is not encrypted.** A Kobo talks to its store over https, but to
  ebook_sync on your PC over plain http. Someone who can record the traffic on that Wi-Fi can read
  the books that go over it, and the Kobo's sign-in to the store, which may let them use the store
  in your name for a while. So use a Wi-Fi that has a password and that you trust, and keep the
  Kobo's Wi-Fi off elsewhere: a paired Kobo looks for your PC's address on any network. With
  [a home server](ONLINE.md) the connection is encrypted, wherever the Kobo is.
- **A firmware update can set `api_endpoint` back** to the store. The Kobo then syncs with the store
  as before; pair it again. A Kobo that synced with the store in between gets its books once more,
  except those that you removed from it: ebook_sync cannot tell it from one that was reset. This is
  also so after you unpaired it.
- **After unpairing,** the Kobo's next Sync with the store sends a sync token that ebook_sync
  issued. What the store does with it is not confirmed. We found no report of trouble from
  calibre-web users, whose tokens work the same way. If store syncing misbehaves, sign out on the
  Kobo and in again; that resets the reading progress of sideloaded books.
- **Don't sign out or factory reset to fix a sync problem.** Look at Activity in the app, or unpair.
  A reset erases books, sideloaded files and annotations not yet synced.

## How to undo it

- **In the app:** connect the Kobo by USB, click **Find my Kobo**, then **Unpair**. On the command
  line: `ebsync unpair`.
- **By hand, without ebook_sync:** connect the Kobo by USB and open `.kobo/Kobo/Kobo eReader.conf`
  in a plain text editor such as Notepad (`.kobo` is a hidden folder). Under
  `[OneStoreServices]`, change the `api_endpoint=` line to
  `api_endpoint=https://storeapi.kobo.com`, save, and eject the Kobo. The cover settings come back
  at its next Sync with the store. Don't use a word processor: it can damage the file, and the
  Kobo may then start over with default settings. Copying a `Kobo eReader.conf.ebsync-<time>` backup
  over the file also works, but it undoes any other setting changed since pairing.

## If the Kobo is stuck or will not start

Kobo's own steps for the Libra 2:

1. **Restart it.** Charge it for at least an hour. Hold the power button for at least 10 seconds,
   until it turns off, then press it for about 2 seconds.
2. **If one book makes it crash** and it still reaches the Home screen, remove that book from My
   Books (press and hold the book). ebook_sync does not send a book removed on the Kobo again.
3. **Factory reset from Settings:** More → Settings → Device information → Factory reset (under
   Advanced) → Reset now.
4. **If it will not start:** charge it for at least an hour. If its light is flashing, hold the
   power button for at least 10 seconds until the light goes off. Then hold a page-turn button and
   press and hold the power button until the screen flashes (about 30 seconds), and set the Kobo
   up again.

A reset (3 or 4) erases all books (store purchases can be downloaded again), sideloaded files,
annotations not yet synced, the sign-in and all settings. ebook_sync keeps every book you added:
after setting the Kobo up again, pair it again and tap Sync.

## Sources

Kobo help: [restart](https://help.kobo.com/hc/en-us/articles/360017605134-Fix-common-Kobo-eReader-problems),
[factory reset](https://help.kobo.com/hc/en-us/articles/360017605114-Reset-your-Kobo-eReader),
[Libra 2 that will not start](https://help.kobo.com/hc/en-us/articles/360017765853),
[updates](https://help.kobo.com/hc/en-us/articles/360017478234-Update-your-Kobo-eReader).
Code: [Qt 5.2.1's settings reader](https://github.com/qt/qtbase/blob/v5.2.1/src/corelib/io/qsettings.cpp),
[the Qt version of Kobo add-ons](https://github.com/pgaskin/NickelTC),
[calibre-web's Kobo setup](https://github.com/janeczku/calibre-web/wiki/Kobo-Integration).
Reports and notes, not confirmed by Kobo: [Kobo sync API notes](https://code.bas.es/arne/books/src/branch/main/docs/kobo-api.md)
(lengths, settings saved from Initialization, endpoint reset by updates),
[the image settings](https://github.com/janeczku/calibre-web/issues/1470),
[a Sage crash loop](https://www.mobileread.com/forums/showthread.php?p=4468853),
[a Libra 2 watchdog restart](https://www.mobileread.com/forums/showthread.php?p=4170815),
[a damaged settings file](https://www.mobileread.com/forums/showthread.php?p=4595786),
[signing out](https://github.com/janeczku/calibre-web/issues/3492),
[where highlights go](https://code.bas.es/arne/books/src/branch/main/docs/kobo-annotations-spike-findings.md),
highlights [lost](https://github.com/janeczku/calibre-web/issues/2610) and
[kept](https://www.mobileread.com/forums/showthread.php?t=359946) with other servers
([also with Komga](https://github.com/gotson/komga/discussions/1677)),
highlights [hidden by the list of contents](https://github.com/new-usemame/Calibre-Web-NextGen/issues/1657)
([also on a Libra 2](https://www.mobileread.com/forums/showthread.php?t=344880)).
