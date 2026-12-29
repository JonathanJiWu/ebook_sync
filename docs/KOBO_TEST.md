# Trying ebook_sync on a real Kobo

ebook_sync has only been tested with a simulated Kobo. This is the list for the first tries with
a real one: what to do, and what should happen. It takes about an hour, and then a few days of
normal reading. The simulated Kobo passes every step that it can take part in. What a real one does
with the download in step 17 is not known.

If something goes wrong, stop, and [undo the pairing](SAFETY.md#how-to-undo-it).
[If the Kobo is stuck](SAFETY.md#if-the-kobo-is-stuck-or-will-not-start) has Kobo's own steps.

## Before you start

- Use a Kobo whose books you could download again, and charge it to more than half.
- Tap **Sync** on it once more, so that your notes and your place in each book reach the Kobo
  store.
- Write down its model and software version (More → Settings → Device information), how many books
  are in My Books, and whether it has an add-on such as NickelMenu.
- Connect it by USB, and copy its hidden folder `.kobo` to the computer. It holds the Kobo's
  settings, its book database and your notes, and can be large. (To see it in File Explorer: View →
  Hidden items.)
- Have these books ready, none of them copy-protected: an EPUB of *Pride and Prejudice* from
  [Project Gutenberg](https://www.gutenberg.org/ebooks/1342), a Kindle file, an EPUB with many
  pictures (50 MB or more), and `Test.txt`, a text file you write yourself: the headings
  "Chapter 1", "Chapter 2" and "Chapter 3", each followed by a few pages of any text.

## What to do

The last column has the acceptance test of the [plan](PRODUCT_PLAN.md#83-acceptance-tests) that a
step belongs to. The plan has exact limits for each.

| # | Do this | This should happen | Plan |
|---|---|---|---|
| 1 | [Pair the Kobo](../README.md#set-it-up). Before you eject it, open `.kobo\Kobo\Kobo eReader.conf` on it with Notepad | One line begins with `api_endpoint=`, and has this computer's address. Next to the file is a copy with `.ebsync-` in its name | AT-01 |
| 2 | Eject the Kobo, wait for its Home screen, and tap **Sync** | A short welcome book arrives, and opens. My Books still has all your books, and three books from the store open | AT-01 |
| 3 | Restart the Kobo. Let it sleep, and wake it. Turn its Wi-Fi off and on. Tap **Sync** after each | After each, the top of ebook_sync says "Last Sync just now" | AT-02 |
| 4 | Add *Pride and Prejudice*, and tap **Sync** | Within a minute it is in My Books with its cover, title and author. Its pages turn quickly, you can highlight across the end of a page, and the Kobo shows the time left in the chapter | AT-03 |
| 5 | Put the Kindle file and `Test.txt` in your Kobo folder, and tap **Sync** | Both open. The list of contents leads to the right places, the pictures are there, and no letter looks wrong | AT-04, AT-06 |
| 6 | In the text book, highlight a sentence in Chapter 1 and one in Chapter 2. Stay in Chapter 2, close the book, and tap **Sync**. Look at both sentences again, and close the book in Chapter 2 | Both highlights are still there. In ebook_sync, the book's window says that you are reading it, and how far you are | H9, H12 |
| 7 | Change a few words of Chapter 3 in `Test.txt`, and save it. Tap **Sync**, then tap the book | First ebook_sync says "Version 2 arrives at the next Sync; your place is safe". Then the Kobo downloads the book and opens it where you were. Both highlights are there, and the book is in My Books only once | AT-09, AT-10 |
| 8 | Change a few words of Chapter 2, and save. Tap **Sync** twice | ebook_sync says "Version 3 held back", and the book on the Kobo stays as it is. After **Send the update now** in the book's window, a Sync and a tap, it opens in Chapter 2 | AT-11 |
| 9 | Add 12 books at once, and tap **Sync** until all are there | Five arrive per Sync, each book once | AT-08 |
| 10 | Add the EPUB with many pictures, and tap **Sync**. Turn off the Kobo's Wi-Fi halfway through the download. Turn it on again, and tap the book | The Kobo does not open half a book. The second download completes, and the book opens | AT-12 |
| 11 | Delete a book in ebook_sync, and tap **Sync**. Restore it from the Trash, and tap **Sync** | It leaves My Books, and comes back | AT-14 |
| 12 | Remove a book on the Kobo, and tap **Sync** twice. Then click **Send to this Kobo again** in the book's window, and tap **Sync** | ebook_sync says "Removed on the Kobo", and the book stays away until you send it again | AT-15 |
| 13 | Close ebook_sync, and tap **Sync**. Start it, and tap **Sync** again | The Kobo says that it cannot sync, and its books still open. The second Sync works | AT-16 |
| 14 | Get a free book from the Kobo store, and tap **Sync** | It arrives as before | D10 |
| 15 | In *Pride and Prejudice*, highlight a sentence in each of the first three chapters. Close the book, tap **Sync**, and look at the three again. (Several of its chapters share one page, where a Kobo may hide highlights. Write down which ones are gone) | All three are still there | H12 |
| 16 | Use the Kobo as usual for a few days | Nothing appears twice, your highlights stay, and the battery lasts about as long as before | AT-19 |
| 17 | On the Kobo, remove the download of a book, but keep the book in My Books. Connect the Kobo by USB, click **Pair again**, and eject it. Tap **Sync**, and then that book | No book arrives twice. The Kobo downloads the book again, and it opens. (If not, write that down. **Remove from this Kobo** in the book's window, a Sync, **Send to this Kobo again** and one more Sync bring it back) | AT-26 |
| 18 | Connect it by USB and click **Unpair**. Eject it, and tap **Sync** | The line is `api_endpoint=https://storeapi.kobo.com` again, and the Kobo syncs with the store | AT-01 |

## What to write down

For each step: whether it worked, and what you saw if it did not. For a step that failed, also the
time, a photo of the Kobo's screen, what Activity says, and the file `ebsync.log` from the data
folder (`%LOCALAPPDATA%\ebook_sync`). The log names your books and folders: look through it before
you send it to anyone. Then open an [issue](https://github.com/JonathanJiWu/ebook_sync/issues), or
note the result in the table of [acceptance tests](DEVELOPMENT.md#verification).

A step that goes differently than expected is worth as much as a fault: it answers one of the
plan's [open questions](PRODUCT_PLAN.md#9-open-technical-questions-verify-on-a-libra-2-before-coding).
