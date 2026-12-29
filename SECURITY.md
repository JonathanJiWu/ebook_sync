# Reporting a security problem

If you find a way to harm people who use ebook_sync, please don't describe it in a public issue.
Report it privately:

1. Open the [Security and quality](https://github.com/JonathanJiWu/ebook_sync/security) tab of
   this repository, and click **Report a vulnerability**.
2. Say which version you have, what someone could do with the fault, and how to repeat it. If it
   takes a special book or file, add one without anything private in it.

If you don't see that button, open an [issue](https://github.com/JonathanJiWu/ebook_sync/issues)
that says only that you found a security problem, and wait to be told where to send the details.

## What gets fixed

The newest release. A fix comes as a new release, and its notes say what was wrong. ebook_sync
doesn't tell you about new releases by itself. To hear of them, click **Watch** at the top of the
[repository](https://github.com/JonathanJiWu/ebook_sync), then **Custom**, **Releases**.

## What is already known

- At home, the Kobo and the PC talk to each other without encryption
  ([what that means for you](docs/SAFETY.md#what-can-still-go-wrong)).
- The Windows program isn't signed. `SHA256SUMS.txt`, next to each release, shows whether the file
  you downloaded is the one that was published.
- Whoever can open your files on your PC can read your library, and whoever has the password of
  your home server can do everything in the app.

[Security notes](docs/DEVELOPMENT.md#security-notes) and
[Security online](docs/ONLINE.md#security) say how ebook_sync protects the rest.
