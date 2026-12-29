# ebook_sync

**Send your own books to your Kobo over Wi-Fi.** Add a book on your computer, tap **Sync** on
your Kobo, and the book is in My Books, with its cover. Books from the Kobo store keep coming as
before.

![The ebook_sync app: six books, five already on the Kobo and one that arrives at the next Sync](docs/images/library.png)

> [!WARNING]
> **New, and not yet tried on a real Kobo.** ebook_sync has only been tested with a simulated
> Kobo Libra 2. Try it first with a Kobo whose books you could download again.
> [Is it safe for my Kobo?](#is-it-safe-for-my-kobo) says what it changes and how to undo it.

## How it works

![You add your books to ebook_sync, on your PC or a home server. Your Kobo gets them over Wi-Fi when you tap Sync. Books you bought from the Kobo store come through as before.](docs/images/how-it-works.svg)

Your Kobo normally syncs with the Kobo store. After you pair it with ebook_sync, it syncs with
ebook_sync instead, which adds your own books and passes everything else on to the Kobo store.
Pairing is done once, over USB, and can be undone.

Nothing is installed on the Kobo. It keeps its normal software, and you use its normal **Sync**.

## What you need

- **A Kobo e-reader.** So far ebook_sync has been tested only with a (simulated) Kobo Libra 2.
  It tells you if your model hasn't been tested.
- **A Windows PC** on the same Wi-Fi as your Kobo, with ebook_sync running while the Kobo syncs.
  Rather not keep a PC on? Use a [home server](#use-it-from-anywhere-with-a-home-server) instead.
  On a Mac or Linux, you can [build it yourself](docs/DEVELOPMENT.md#build-from-source).
- **Books without copy protection (DRM),** as EPUB, Kindle (MOBI, AZW3) or TXT files.

## Set it up

**1. Download and start ebook_sync.** From the
[latest release](https://github.com/JonathanJiWu/ebook_sync/releases/latest), download the file
that ends in `windows-x64.zip`. Unzip it into a folder you'll keep, such as
`Documents\ebook_sync`, and double-click `ebsync.exe`. A small window opens, and ebook_sync opens
in your web browser.

- If Windows says "Windows protected your PC", click **More info**, then **Run anyway**. It says
  that because the program is new and not signed.
- When Windows asks about network access, allow it on **private networks**. That is how your
  Kobo reaches your PC.

![The setup steps in ebook_sync: connect your Kobo by USB, eject it and tap Sync, add books](docs/images/setup.png)

**2. Pair your Kobo.** Plug the Kobo into your PC with its USB cable, and tap **Connect** on the
Kobo's screen. In ebook_sync, click **Find my Kobo**, then **Pair this Kobo**.

![Paired: ebook_sync lists what to do next on the Kobo](docs/images/paired.png)

**3. Eject the Kobo and tap Sync.** In File Explorer, right-click the KOBOeReader drive and click
**Eject**. Unplug the Kobo, wait for its Home screen, check that Wi-Fi is on, and tap **Sync**. A
short welcome book arrives: you're all set.

Keep the small ebook_sync window open while your Kobo syncs (you can minimize it). Closing it
stops ebook_sync. `README-Windows.txt`, in the zip, says how to start ebook_sync with Windows.

## Add books

- Click **Add books**, or drag book files onto the ebook_sync page.
- Or save them in your Kobo folder, `C:\Users\<you>\Books\Kobo`. ebook_sync adds what you put
  there by itself, and tells you if it can't add a file. You can choose another folder in
  Settings.

Then tap **Sync** on your Kobo. In ebook_sync, each book says where it is:

- **Arrives at the next Sync:** ready for your Kobo.
- **On Kobo:** on your Kobo, in My Books.

Up to 5 new books arrive per Sync, so for a big batch, tap Sync a few times. You can change that
number in Settings. Kobos also sync on their own from time to time, so books can turn up without
a tap.

Later on:

- **Fix a book's details:** click it to change its title, author, series or cover.
- **Update a book:** add the new version. ebook_sync replaces the old one on your Kobo instead of
  adding a copy. If the update changes the chapter you're reading, ebook_sync holds it until you
  say so.
- **Delete a book:** it leaves your Kobo at the next Sync, and you can restore it from the Trash
  for 30 days. A book you remove on the Kobo itself is not sent again.

PDFs aren't supported: copy them to the Kobo over USB, as before.

## If books don't arrive

- Check that ebook_sync is running, and that your Kobo and your PC are on the same Wi-Fi.
- Windows must treat that Wi-Fi as private: Settings → Network & internet → Wi-Fi → your network
  → Network profile type: **Private**.
- If you clicked Cancel when Windows asked about network access, allow ebsync in Windows Security
  → Firewall & network protection → Allow an app through firewall.
- Look at ebook_sync: the top of the page says when your Kobo last synced, and **Activity** lists
  what happened.

`README-Windows.txt` in the zip has more tips.

## Use it from anywhere, with a home server

If you have a computer at home that is always on, such as a NAS, ebook_sync can run there instead
of on your PC. Then:

- your Kobo gets your books wherever it has internet, even with your PC off;
- you add books from any web browser, behind a password;
- on an Android phone, you can install ebook_sync as an app and send it books from other apps:
  tap **Share**, then **ebook_sync**.

<p><img src="docs/images/phone.png" width="300" alt="ebook_sync on an Android phone, just after a book was shared to it: Salt and Iron.epub, added to your library"></p>

The [home server guide](docs/ONLINE.md) has the steps: on a NAS for free, with nothing to change
on your router, or on a small paid host.

## Is it safe for my Kobo?

ebook_sync is built to be careful, but no one can promise it is safe until it has been tried on
real Kobos, and it hasn't been yet. Here is what we know:

- **Pairing changes one line in one settings file on the Kobo:** the address it syncs with.
  ebook_sync saves a copy of the file first, on the Kobo and on your PC.
- **ebook_sync never writes to the Kobo's software, its book database or its update files.** New
  books arrive through the Kobo's own Sync, as store books do.
- **Other apps, such as calibre-web and Komga, change the same line,** and we found no report of
  a Kobo that stopped working because of it. The known causes of a Kobo that won't start are a
  bad software update and, rarely, a bad book. ebook_sync checks every book before sending it, to
  make that less likely.
- **While ebook_sync isn't running, your Kobo can't sync,** not even with the Kobo store. Store
  purchases arrive at the next Sync that works.
- **Highlights and notes in your own books may not last.** With other apps like this, some people
  lost theirs, and others kept them. Nobody has tried it with ebook_sync, so
  [don't rely on them yet](docs/SAFETY.md#what-can-still-go-wrong).
- **At home, what your Kobo and your PC send each other is not encrypted,** and that includes the
  Kobo's sign-in to the Kobo store. Use a Wi-Fi that has a password and that you trust, and keep
  the Kobo's Wi-Fi off elsewhere. With a
  [home server](#use-it-from-anywhere-with-a-home-server), the connection is encrypted.
- **A Kobo software update may undo the pairing.** The Kobo then syncs with the Kobo store as
  before. Pair it again.
- **Don't sign out of your Kobo or reset it to fix a sync problem:** that erases books and notes
  that haven't synced. Unpair it instead.

**To undo it,** plug the Kobo into your PC by USB and tap **Connect**. In ebook_sync, open
**Pair, re-pair or unpair a Kobo over USB**, click **Find my Kobo**, then **Unpair**. The Kobo's
settings go back to how they were. You can also
[undo it by hand](docs/SAFETY.md#how-to-undo-it), without ebook_sync. Do one of these before you
delete ebook_sync: until then, your Kobo can't sync.

**If your Kobo gets stuck or won't start,** follow
[Kobo's own steps](docs/SAFETY.md#if-the-kobo-is-stuck-or-will-not-start). ebook_sync keeps every
book you added: pair again and tap Sync to get them back.

[docs/SAFETY.md](docs/SAFETY.md) has all the details, with sources.

## Where your books and data go

- **Your books stay with you,** on your PC (or your home server) and on your Kobo. There is no
  account, and ebook_sync sends nothing to the people who make it.
- **Kobo still gets what your Kobo always sent it.** ebook_sync passes that on, and takes out what is
  about your own books. Highlights and notes are the exception: your Kobo sends them to Kobo by
  another way, [also those in your own books](docs/SAFETY.md#what-can-still-go-wrong).
- **To remove ebook_sync,** [unpair your Kobo](#is-it-safe-for-my-kobo) first. Then delete the
  ebook_sync folder, and `%LOCALAPPDATA%\ebook_sync`, which holds your library. What is in your Kobo
  folder stays.

## What it can't do yet

- It hasn't been tried on a real Kobo.
- Books with copy protection (DRM) can't be added, and PDFs aren't supported.
- The download is for Windows only. It has no installer or tray icon, and isn't signed.
- If your PC gets a new address on your Wi-Fi, the Kobo can't reach it until you pair the Kobo
  again. ebook_sync tells you when that happens. Your books on the Kobo stay as they are.
- Sending books from a phone needs the home server and an Android phone (an iPhone can't share
  to web apps), and hasn't been tried on a real phone yet.

The [full list](docs/DEVELOPMENT.md#known-limitations-and-differences-from-the-plan) is in the
notes for developers.

## Questions and problems

Open an [issue](https://github.com/JonathanJiWu/ebook_sync/issues). Say what you did, what you saw,
and which version you have: it is at the bottom of the ebook_sync page. **Open the data folder**,
next to it, leads to the file `ebsync.log`, which often shows what went wrong. It can name your
books and folders, so look through it before you share it.

If you found a security problem, please [report it privately](SECURITY.md).

## For developers

Building it yourself (for Windows, Mac or Linux), the command line, how it works inside, and the
tests: [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md).

## License

[MIT](LICENSE). ebook_sync is made with the work of others, under
[their own licenses](THIRD-PARTY-NOTICES.txt). Not affiliated with Rakuten Kobo.
