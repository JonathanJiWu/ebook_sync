ebook_sync @VERSION@ for Windows (64-bit)
=====================================

ebook_sync sends your DRM-free books (EPUB, KEPUB, MOBI, AZW3, TXT) from
this computer to a Kobo e-reader over Wi-Fi, and keeps them up to date. The
Kobo keeps its normal software: you tap Sync on it, as you do for store
books.

It has been tested with a simulated Kobo that makes the requests of a
Kobo Libra 2 on firmware 4.x, but not yet with a real Kobo. Try it on a
Kobo whose library you can download again.

On the Kobo, pairing changes one line in one settings file, and keeps
copies of the file on the Kobo and on this computer. "Going back to the
Kobo store" below says how to undo it, with or without ebook_sync.

Not affiliated with Rakuten Kobo.


Getting started
---------------

1. Extract this zip to a folder you keep, for example Documents\ebook_sync.

2. Double-click ebsync.exe. A window opens, and the app opens in your
   browser.

   - Windows may say "Windows protected your PC", because this program is
     new and not signed. Click "More info", then "Run anyway".
   - When Windows asks whether ebsync may use the network, allow it on
     private networks. That is how your Kobo reaches this computer.
   - Use a Wi-Fi that has a password and that you trust: what the Kobo and
     this computer send each other is not encrypted.

3. Follow the setup in the app:
   - Connect the Kobo with its USB cable and tap Connect on the Kobo.
   - Click "Find my Kobo", then "Pair this Kobo".
   - Eject the Kobo, wait for its Home screen, and tap Sync.

Keep the window open while your Kobo syncs; you can minimize it. Closing
the window stops ebook_sync. Double-clicking ebsync.exe while it runs opens
the app again.


Adding books
------------

- Drop book files on the app, or click "Add books".
- Or put them in your Kobo folder: C:\Users\<you>\Books\Kobo at first.
  You can choose another folder in the app's Settings.

Then tap Sync on the Kobo. New books arrive five per Sync (you can change
this in Settings), so a large batch takes a few taps.

Books protected by DRM cannot be sent. PDFs are not supported: copy them
to the Kobo over USB.


Your library
------------

ebook_sync keeps your library in %LOCALAPPDATA%\ebook_sync. The app's
"Open the data folder" link opens it. To back it up, close ebook_sync and
copy the folder.

To start ebook_sync when you sign in to Windows, press Windows+R, type
shell:startup, and put a shortcut to ebsync.exe in the folder that opens.


If the Kobo does not get your books
-----------------------------------

- Check that ebook_sync is running and that the Kobo and this computer are
  on the same Wi-Fi.
- Windows must treat that Wi-Fi as a private network: Settings > Network &
  internet > Wi-Fi > your network > Network profile type: Private.
- If you clicked Cancel when Windows asked about the network, allow ebsync
  in Windows Security > Firewall & network protection > Allow an app
  through firewall.
- The window shows the Kobo address, like http://192.168.1.20:28765/. Open
  it in the Kobo's web browser (on the Kobo: More > Beta features > Web
  browser). If the page does not load, the Kobo cannot reach this computer.
- If this computer's address changed, the app says so. Pair the Kobo again
  over USB.
- The Kobo's first Sync needs this computer to reach the Kobo store once.
  If the app says the store could not be reached, check that this
  computer is online, then tap Sync again.
- Do not sign out of the Kobo or reset it to fix syncing: a reset erases
  books and notes that were not synced. Unpair it instead (below).


Going back to the Kobo store
----------------------------

In the app, open "Pair, re-pair or unpair a Kobo over USB" with the Kobo
connected, and click "Unpair". This restores the Kobo's original sync
settings. Then you can delete the ebook_sync folder and
%LOCALAPPDATA%\ebook_sync.

Without ebook_sync: connect the Kobo and tap Connect. In File Explorer,
turn on "Hidden items" in the View menu, and open the folder .kobo\Kobo
on the Kobo's drive. Open the file "Kobo eReader.conf" with Notepad (not
a word processor). Under [OneStoreServices], change the line that starts
with api_endpoint= to:

    api_endpoint=https://storeapi.kobo.com

Save the file, eject the Kobo, and tap Sync on it.


If the Kobo is stuck or will not start
--------------------------------------

These are Kobo's own steps for the Libra 2.

- Restart it: charge it for at least an hour, hold the power button for
  at least 10 seconds until it turns off, then press it for about
  2 seconds.
- If one book makes it crash and it still gets to the Home screen, remove
  that book from My Books (press and hold the book). ebook_sync does not
  send a book removed on the Kobo again.
- Factory reset: More > Settings > Device information > Factory reset
  (under Advanced) > Reset now.
- If it will not start: charge it for at least an hour. If its light
  flashes, hold the power button for at least 10 seconds until the light
  goes off. Then hold a page-turn button and press and hold the power
  button until the screen flashes (about 30 seconds), and set the Kobo up
  again.

A reset erases the books on the Kobo (store purchases can be downloaded
again), notes that were not synced, the sign-in and the settings.
ebook_sync keeps your books: pair the Kobo again and tap Sync.


More
----

Run "ebsync help" in a Command Prompt for the command-line tools.
LICENSE.txt is ebook_sync's license. THIRD-PARTY-NOTICES.txt has those of
the components it is made with.
Source code, questions and problem reports:
https://github.com/JonathanJiWu/ebook_sync
