# Run ebook_sync online

ebook_sync can run on a server instead of your computer: a NAS at home, or a small container at
a host. It is the same app and the same code. You add books from any browser, your phone
included (on Android, from the Share menu of other apps too), and the Kobo syncs over Wi-Fi from
anywhere, with your computer off. Pairing moves into the browser: Chrome or Edge on a computer
writes the one line on the Kobo that the Windows app writes.

Like the rest of ebook_sync, this is **not yet tested on a real Kobo**. Read
[Is it safe for my Kobo?](../README.md#is-it-safe-for-my-kobo) first: online, pairing changes the
same line, keeps copies of the settings file on the Kobo and on the server, and is undone the
same way.

| | Windows app | Online |
|---|---|---|
| The library lives | on your computer | on the server's disk |
| The Kobo syncs | when your computer is on, on the same Wi-Fi | wherever the Kobo has internet |
| You add books | in the app on that computer, or in its Kobo folder | in the app, from any browser; on Android, with *Share* in other apps |
| Pairing | the app finds the Kobo over USB | Chrome or Edge writes the setting, or you type it in |
| Signing in | a secret link the program opens | a password |
| Cost | free | free on a NAS you have; about $4–5 a month at a host |

A Kobo syncs with one of them at a time: pairing it with the server replaces its pairing with the
Windows app.

## What you need

- A place to run it, with a disk that lasts: [a home NAS](#on-a-home-nas) or another computer
  with Docker that stays on, [Fly.io](#on-flyio), or [Railway](#on-railway).
- An **https** address for it. On a NAS, Tailscale Funnel gives it one for free; Fly.io and
  Railway give you one; with a [domain name](#with-a-domain-name) of your own, Caddy gets one.
- A password of at least 12 characters.
- Chrome or Edge on a computer, to pair the Kobo. Other browsers can show the line to type in by
  hand. For everything else, any current browser will do: the app was also tried in Firefox and in
  WebKit, the engine of Safari, but not yet in Safari itself.

The server reads its settings from the environment:

| Variable | Meaning |
|---|---|
| `EBSYNC_PUBLIC_URL` | The address the browser and the Kobo use, like `https://books.example.com`: no path |
| `EBSYNC_PASSWORD` | The app's password, 12 characters or more. Changing it signs everyone out |
| `PORT` | The port to listen on (8080). Fly.io and Railway set it |
| `EBSYNC_DATA` | The library folder: `/data` in the image. Keep it on a volume |

The container image runs `ebsync host`, which serves the app and the Kobo's sync endpoint on one
port, and answers `/healthz` for health checks. From version 1.1.0, each release publishes it as
`ghcr.io/jonathanjiwu/ebook_sync`, tagged with its version and `latest`, for x86-64 and ARM
(64-bit and 32-bit). To build it yourself from the source instead, with Docker 23 or later, run
`docker build -t ebook_sync .` in the source folder (the [Dockerfile](../Dockerfile) is at its
root) and change the `image:` line of the compose file to `image: ebook_sync`.

## On a home NAS

A NAS that is always on is a good home for ebook_sync: it costs nothing more, and the library
stays at home. The Kobo still has to reach it over the internet, at an https address.
[deploy/tailscale](../deploy/tailscale/) does that with
[Tailscale Funnel](https://tailscale.com/kb/1223/funnel), which is free. Funnel gives the server
an address like `https://books.tail1234.ts.net` and passes the requests on to it. Nothing needs
to be opened on your router, and it works even where your internet provider shares one public
address among many homes. If you have a domain name and can forward ports on your router,
[Caddy](#with-a-domain-name) is the other way.

The NAS needs Docker: Container Manager on a Synology (on the models that offer it), Container
Station on a QNAP, or Docker on Unraid, TrueNAS or OpenMediaVault. The image runs on x86-64 and
ARM processors. Any other computer that stays on and runs Docker will do as well, a Raspberry Pi
included.

1. **Set up Tailscale.** Sign up at [tailscale.com](https://tailscale.com); the free Personal
   plan is enough. In Tailscale's admin console:
   - On the *DNS* page, note your tailnet's name, like `tail1234.ts.net`. MagicDNS must be on,
     as it is in new tailnets. Under *HTTPS Certificates*, click *Enable HTTPS*.
   - On the *Access controls* page, in the Funnel section, click *Add Funnel to policy*.
   - Optionally, under *Settings*, *Keys*, generate an auth key. Without one, you sign in from a
     link in step 4.
2. **Make a folder** for ebook_sync on the NAS, like `docker/ebook_sync`, and put the two files
   of `deploy/tailscale` in it: [docker-compose.yml](../deploy/tailscale/docker-compose.yml) and
   [serve.json](../deploy/tailscale/serve.json).
3. **Fill in docker-compose.yml:**
   - `TS_AUTHKEY`: the auth key, or leave it empty;
   - `EBSYNC_PUBLIC_URL`: `https://books.` and your tailnet's name, like
     `https://books.tail1234.ts.net`;
   - `EBSYNC_PASSWORD`: the app's password. If it has a `$` in it, write it twice: `$$`.
4. **Start it.** On a Synology, open Container Manager, *Project*, *Create*, choose the folder as
   its path, and use the docker-compose.yml that is there. Elsewhere, run `docker compose up -d`
   in the folder, or start the compose file the way your NAS's container app does. If your NAS's
   app takes only the text of a compose file, without a folder, write full paths on the left of
   the colons under `volumes:`. If you left `TS_AUTHKEY` empty, open the log of the *tailscale*
   container, open the link after "To authenticate, visit", and sign in.
5. **Keep it signed in.** In the admin console's *Machines* page, open the menu of the *books*
   machine and choose *Disable key expiry*. Otherwise it signs out after 180 days, and the Kobo's
   Sync fails until you sign it in again.
6. **Open the address**, like `https://books.tail1234.ts.net`, sign in, and
   [pair your Kobo](#pair-your-kobo). A new address can take up to 10 minutes to work. Until it
   does, the app shows that its check of the address failed, and checks again by itself.

If the machine appears in Tailscale as *books-1*, because a machine named *books* existed before,
its address starts with `https://books-1.`: change `EBSYNC_PUBLIC_URL` to match, or delete the old
machine in the admin console and start the project again.

The library is in the `data` folder next to docker-compose.yml: back it up with the NAS's own
backup, which may run while ebook_sync does. To update ebook_sync, pull the image again and
restart: `docker compose pull`, then `docker compose up -d`, in the folder (or your NAS app's way
to update an image). The Kobo can sync only while the NAS is on: while it is off, Sync fails,
store purchases included, and works again with the next Sync once the NAS is back.

Funnel is a beta feature, and Tailscale limits its bandwidth by an amount it does not publish.
Your tailnet's name and the machine's name appear in the public logs of certificates.

## With a domain name

With a domain name and ports 80 and 443 open to the server, [deploy/caddy](../deploy/caddy/) runs
ebook_sync with [Caddy](https://caddyserver.com) in front of it, which gets a certificate for the
name. This works on a NAS at home, a small VPS, or a Raspberry Pi. At home, it needs your
router to forward ports to the NAS, and an internet provider that gives your home its own public
address; if it does not, use [Tailscale Funnel](#on-a-home-nas).

1. Point the name (or a subdomain, like `books.example.com`) at the server's public address. At
   home, a dynamic DNS name works too.
2. Let ports 80 and 443 through to the server: at home, forward them in your router. On a NAS
   whose own pages use them (Synology, QNAP), change the ports in docker-compose.yml to others,
   like `"8880:80"` and `"8443:443"`, and forward the router's ports 80 and 443 to those.
3. Put the two files of `deploy/caddy` in a folder on the server. In both, replace
   `books.example.com` with your name, and fill in the password in docker-compose.yml.
4. In the folder, run `docker compose up -d`.

Another proxy works too if it:

- passes on the `Host` header it was asked for;
- does not compress replies, and passes them on with their `Content-Length` (not chunked); the
  server compresses the app's own pages itself, never what it sends to the Kobo;
- accepts request and reply headers of 8 KB or more (the Kobo's sync headers are long);
- does not redirect the Kobo's requests (a Kobo does not follow redirects);
- accepts uploads as large as the books you add (up to 300 MB).

For nginx, that is:

```nginx
location / {
    proxy_pass http://127.0.0.1:8080;
    proxy_set_header Host $host;
    proxy_buffer_size 128k;
    proxy_buffers 4 256k;
    proxy_busy_buffers_size 256k;
    gzip off;
    client_max_body_size 300m;
}
# In the server block:
large_client_header_buffers 4 16k;
```

ebook_sync marks its replies to the Kobo `Cache-Control: no-transform`, which Cloudflare's proxy
honors by not compressing them. The server
[checks its own address](#check-that-a-kobo-can-reach-the-server) through whatever proxy is in
front of it.

## On Fly.io

[Fly.io](https://fly.io) runs the container on one small machine with a volume, and stops the
machine when nothing uses it: the Kobo's next Sync starts it again within seconds. The settings
are in [fly.toml](../fly.toml). In the commands below, replace `my-books` with a name of your
own: it becomes your address, `https://my-books.fly.dev`.

1. Install `flyctl` and sign up. In PowerShell on Windows:

   ```powershell
   pwsh -Command "iwr https://fly.io/install.ps1 -useb | iex"
   fly auth signup
   ```

   (If `pwsh` is not found, use `powershell`. On macOS or Linux, see
   [Install flyctl](https://fly.io/docs/flyctl/install/).)

2. Get ebook_sync's source: clone the repository, or download it as a ZIP from GitHub (*Code*,
   *Download ZIP*) and extract it. Open a terminal in that folder.

3. Create the app and its volume, set the address and the password, and deploy:

   ```powershell
   fly apps create my-books
   fly volumes create ebsync_data --app my-books --region iad
   fly secrets set --app my-books EBSYNC_PUBLIC_URL=https://my-books.fly.dev EBSYNC_PASSWORD="a long password"
   fly deploy --app my-books --ha=false
   ```

   Fly warns that one volume has no copy on another machine: answer yes. ebook_sync runs on one
   machine, and Fly keeps daily snapshots of the volume for 5 days. The volume must be in the
   region of `primary_region` in `fly.toml` (`iad`, in Virginia): to use another region, change
   both.

4. Open `https://my-books.fly.dev`, sign in, and [pair your Kobo](#pair-your-kobo).

To update ebook_sync later, get the new source and run `fly deploy --app my-books --ha=false`
again. The library stays on the volume.

This machine takes books of up to 100 MB, with up to 66 MB of text and drawings in them. Only some
picture books exceed that. For larger ones (up to 225 MB), set `memory = "1gb"` and
`GOMEMLIMIT = "900MiB"` in `fly.toml`, and deploy again.

Cost: a machine with 512 MB costs about $3.70 a month if it never stops, less when it stops
while idle, and the 1 GB volume $0.15 a month. See [Fly.io pricing](https://fly.io/pricing/).

## On Railway

[Railway](https://railway.com) builds the container from your GitHub repository, in its
dashboard. It does not stop when idle.

1. Sign in to Railway with GitHub. Click *New Project*, *GitHub repo*, and choose your copy of
   ebook_sync (let Railway's GitHub app see it if asked). Choose *Add variables* rather than
   *Deploy Now*, and add `EBSYNC_PASSWORD` with a long password. Railway finds the Dockerfile.
2. Add a volume: right-click the project canvas (or press Ctrl+K) and create a *Volume*, connect
   it to the ebook_sync service, and set its mount path to `/data`.
3. In the service's *Settings*, under *Networking*, *Public Networking*, click *Generate
   Domain*. If it asks for a port, use 8080.
4. In *Variables*, add `EBSYNC_PUBLIC_URL` with that domain: `https://<name>.up.railway.app`.
   Optionally, set *Healthcheck Path* to `/healthz` in *Settings*.
5. Deploy the staged changes. Then open the address, sign in, and
   [pair your Kobo](#pair-your-kobo).

Railway deploys again when you push to the repository. The volume keeps the library; each deploy
has a few seconds of downtime.

Cost: the Hobby plan is $5 a month and includes $5 of usage, which ebook_sync stays within. New
accounts get a 30-day trial with $5 of credit. See [Railway pricing](https://railway.com/pricing).

## Pair your Kobo

1. On a computer, open the server's address in Chrome or Edge and sign in.
2. Connect the Kobo by USB and tap *Connect* on it.
3. Click **Choose my Kobo…** and choose its drive, `KOBOeReader` (or the `.kobo` folder on it).
   Allow the page to edit files there.
4. The page shows the Kobo's model, firmware and what it syncs with now. Click **Pair this
   Kobo**. The server checks the settings file and works out the edit with the same code as the
   Windows app: one line, `api_endpoint`, now pointing at your server. The page keeps a copy of
   the file on the Kobo first (the server keeps one too), writes the edit, reads it back, and puts
   the original back if anything goes wrong.
5. Eject the Kobo, wait for the Home screen, and tap **Sync**. The first book to arrive is a
   short welcome book.

With another browser, open *Change the setting by hand instead*: it shows the line to type into
`.kobo/Kobo/Kobo eReader.conf` in a plain text editor (save a copy of the file first). That line
is the Kobo's key to your library: do not share it. Each Kobo needs a line of its own.

To unpair, click **Re-pair or unpair over USB** on the Kobo's card, choose the Kobo again and
click **Unpair**: the page puts back the line from the oldest copy. By hand, set the line back to
`api_endpoint=https://storeapi.kobo.com`. Unpair before you delete the server: until then, the
Kobo's Sync fails.

## On your phone

Open the server's address in your phone's browser and sign in: the app works there as on a
computer, and **Add books** picks files on the phone. Pairing needs a computer (above).

On an Android phone, install the app, and you can send a book to the Kobo from any app that
shares files:

1. In Chrome, open the server's address and sign in.
2. In Chrome's ⋮ menu, tap **Install app** (on some phones, **Add to Home screen**, then
   **Install**). ebook_sync appears with your other apps.
3. In an app that has the book, such as Files or Chrome's Downloads, tap **Share**, then
   **ebook_sync**. The app opens and adds the book, which reaches the Kobo at its next Sync. For
   a book attached to an email, download the attachment first, and share it from there.

Sharing takes EPUB, KEPUB and MOBI files (with AZW, AZW3 and PRC). Add TXT files with **Add
books**: Android shares links and text as plain text, so an app that took text files would be
offered for every link.

- **ebook_sync is not in the Share menu:** check that it is with your other apps, not only a
  shortcut on the Home screen, and give the phone a minute after installing. If an app shares the
  book as a kind of file ebook_sync does not take, save the book, and share it from Files.
- **The app asks for the password:** sign in, and the shared book is added then. It waited in
  the phone's browser.
- **The app says the book did not reach ebook_sync:** the part of the app that receives shares
  was not running, as after clearing the browser's data. Opening the app starts it again: share
  the book again.
- **On an iPhone or iPad,** Safari can add the app to the Home Screen (*Share*, then *Add to Home
  Screen*), but iOS does not let web apps receive shares: use **Add books**, which picks files
  from the Files app. Nobody has tried ebook_sync on a real one yet.

## Check that a Kobo can reach the server

Soon after it starts, and every 6 hours, the server asks for a test page at its own public
address the way a Kobo asks for its books: over HTTP/1.1, with a long header, accepting
compressed replies. After a failed check it checks again sooner: after 1, 2, 5, 10, 30 and 60
minutes. A proxy that redirects, compresses or chunks the replies, or cuts long headers, can
stop a Kobo's sync; the app then shows a warning that says what to change. The result is in
*Settings*, under *Kobo check*, with *Check again*.

From the Kobo itself: in *More*, *Beta features*, open the web browser and go to the server's
address. If the sign-in page appears, the Kobo can reach the server (you need not sign in). If a
certificate error appears instead, the Kobo does not trust the address's certificate and cannot
sync with it; please report it in the repository's issues. Tailscale, Caddy, Fly.io and Railway
use Let's Encrypt certificates, which the Kobo's firmware is expected to trust, but this is not
yet tested on a device.

## Security

- **Use https.** Over plain http, the password, your books and the Kobo's sync link travel
  unencrypted; the app says so.
- **The password** needs 12 characters or more. After 10 wrong passwords in 15 minutes, signing
  in waits until the oldest is 15 minutes old. Each browser that has signed in before has this
  limit to itself (a second cookie marks it): strangers who try passwords can keep you out of a
  new browser for a while, but not out of those you use. Browsers that are signed in stay so.
- **Sessions** last 30 days, in an HttpOnly, SameSite=Lax cookie (Secure over https). *Sign out*
  ends the session on the server too, and changing `EBSYNC_PASSWORD` signs out every browser.
  Changes need an `X-EBS` header and a same-origin `Origin` (against CSRF), and the app answers
  only at its public address.
- **Requests from strangers** must arrive within 30 seconds, so that slow ones do not pile up. The
  server does not limit how many connections there are: that is left to the host's proxy.
- **The Kobo's sync link** (its `api_endpoint`) carries a 256-bit token that works as a key to
  your library. Pair again to replace it: the old one stops working at the latest when the Kobo
  syncs with the new one. *Forget this Kobo* ends it at once.
- **Shared books** are kept in the phone's browser by the app's service worker, and added by the
  app's own signed-in requests, with the same checks as **Add books**. The server's `/share`
  address, where Android sends them, adds nothing itself.
- **Store traffic** passes through your server to the Kobo store, as with the Windows app. The
  server does not store or log the Kobo's store credentials.
- **On a NAS,** the folder with docker-compose.yml holds the password, and its `tailscale`
  folder holds the keys of the Tailscale machine: keep the folder private. Funnel opens only
  ebook_sync to the internet, not the rest of the NAS.
- **Back up the library.** It holds your books. Fly.io keeps daily snapshots of its volume;
  elsewhere, copy the `data` folder or the volume now and then. The server also keeps seven daily
  copies of its database, on the same disk: if the database is damaged, by a failing disk for
  example, it goes on with the newest one and says so in *Activity*
  ([details](DEVELOPMENT.md#backups-and-a-damaged-library)).
- **Mind the room on the disk.** A book takes about twice the size of its file: the server keeps
  the file you added and the one it made for the Kobo. The app warns when less than 100 MB are left.

## Moving from the Windows app

If your Kobo has no books from ebook_sync yet, start the server and add your books in the
browser. If it has, move the library rather than adding the books again: books added again get
new IDs, and the Kobo would show them twice.

On a NAS or another server with a `data` folder: stop the containers (`docker compose down`, or
stop the project), quit the Windows app, and copy everything in its data folder
(`%LOCALAPPDATA%\ebook_sync`) into the `data` folder next to docker-compose.yml. Start the
containers again, and pair the Kobo from the browser. The server goes on where the Windows app
stopped: the books on the Kobo stay as they are, and only what is new is sent.

ebook_sync cannot yet take a library into a volume on Fly.io or Railway. There, remove
ebook_sync's books on the Kobo before you pair it with the server, then add them in the browser.
