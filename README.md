# Shared clipboard

Copy text, files or folders on one computer and paste them on another. Works on macOS, Windows and Linux desktops, with a small server on Ubuntu.

- The server keeps only the latest text and the latest files. A new copy removes the previous one of its kind; the other kind is not touched.
- The computer you copy on shows a popup once the copy has been shared.
- The server never stores more than 200 MB on disk, and systemd limits it to 200 MB of memory. Items are removed after 24 hours.
- Connections are encrypted. Each computer is paired once with a one-time code and can be removed again. What is stored on the server is not encrypted, so use a server you trust.

## Download

Get the archive for each computer from the [releases](https://github.com/AcceleratorPan/shared-clipboard/releases) and unpack it:

| Computer | Archive ending in |
|---|---|
| Ubuntu server or Linux desktop | `linux-amd64.tar.gz` (or `linux-arm64`) |
| Mac with an Apple chip | `macos-arm64.tar.gz` |
| Mac with an Intel chip | `macos-amd64.tar.gz` |
| Windows | `windows-amd64.zip` (or `windows-arm64`) |

`SHA256SUMS` holds the checksums. `sclip version` and `sclipd version` show which release a program is from. Use the same release on the server and on all computers.

To build the programs yourself you need only Docker: `scripts/build.sh` puts them into one folder per system in `dist/`. Go's downloads are switched off; all libraries are in `vendor/`, and Docker fetches the Go image the first time.

## Set up the server

On the Ubuntu server, in the unpacked folder:

```sh
sudo useradd --system --no-create-home --shell /usr/sbin/nologin sclipd
sudo install -m 755 sclipd /usr/local/bin/
sudo install -m 644 sclipd.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now sclipd
```

The server listens on TCP port 8377. Your computers must be able to reach that port, so open it in the firewall if there is one.

No domain name or certificate is needed. The pairing code contains the fingerprint of the server's own certificate, and a paired computer accepts no other.

## Set up each computer

1. Copy the program to a folder where it can stay: `sclip` on macOS and Linux; `sclip.exe` and `sclipw.exe`, both in the same folder, on Windows. The commands below assume that this folder is in your `PATH`; otherwise open a terminal in it and write `./sclip`, or `.\sclip.exe` on Windows.

2. Check that the clipboard and popups work here: `sclip selftest`. Every line should say PASS, and a popup should appear.

3. On the server, create a code. It works once and expires after 10 minutes:

   ```sh
   sudo -u sclipd sclipd pair
   ```

4. On the computer, pair with the code and a name of your choice:

   ```sh
   sclip pair SERVER:8377 CODE laptop
   ```

5. Start it at every login: `sclip install`. On macOS it also starts right away. On Windows, start `sclipw.exe` once by hand, or log in again. On Linux, log in again.

6. `sclip status` should show `Connected: true`.

**macOS:** if the system refuses to start the program, run `xattr -d com.apple.quarantine sclip`, and if that is not enough, `codesign --force --sign - sclip`. Recent versions may ask whether `sclip` may read the clipboard; it needs that permission.

**Linux:** X11 desktops and GNOME on Wayland are supported. KDE and Sway on Wayland are not.

## Daily use

Copy and paste as usual. These commands are for the rest:

| Command | What it does |
|---|---|
| `sclip send` | Shares what is on the clipboard now. Needed for files over 20 MB. |
| `sclip get files` | Puts the shared files on this clipboard. Needed for files over 20 MB. |
| `sclip get text` | Puts the shared text on this clipboard, for example after files were copied. |
| `sclip pause`, `sclip resume` | Stops and restarts sharing on this computer. |
| `sclip status` | Shows the connection and what is shared. |
| `sclip uninstall` | No longer starts at login. |

To remove a computer, run these on the server:

```sh
sudo -u sclipd sclipd devices
sudo -u sclipd sclipd revoke ID
```

## Good to know

- One text can have up to 4 MB, and one set of files up to 189 MB after compression.
- When the old and the new files do not fit on the server together, the old ones are removed while the new ones are still arriving. If that upload then fails, no files are stored.
- Not shared: files you cut instead of copy, images copied out of a program (such as screenshots), and entries that a password manager marks as secret.
- Symbolic links inside folders are skipped, and the popup says how many. Names that Windows does not allow are changed there, and a popup says so.
- Copying the same content twice in a row shares it once and shows one popup.
- What you copy without a connection waits up to 5 seconds for one. After that a popup says "Not shared"; copy it again once you are connected.
- Files are read while they are being sent. If one changes during that time, nothing is shared and a popup says so.
- A text or files that were shared in the last seconds before a power failure of the server may be lost. A restart or a crash of the server program loses nothing.
- On a Mac that nobody has used for more than 5 minutes, the first copy can take up to 3 seconds to be noticed.

## Problems

- **"agent is not running":** the reason is in the agent's log: `~/.cache/sclip/agent.log` on Linux, `~/Library/Caches/sclip/agent.log` on macOS, `%LocalAppData%\sclip\agent.log` on Windows. The log never contains what you copied. You can also run `sclip agent` in a terminal and read its messages there.
- **Server messages:** `journalctl -u sclipd`. It logs only starts, pairings, removed computers and errors. For one line per copy and request, add `-v` after `serve` in `/etc/systemd/system/sclipd.service`, then run `sudo systemctl daemon-reload` and `sudo systemctl restart sclipd`.
- **"This device is no longer paired":** pair it again with a new code.

## Check your computer

`sclip-check` tests the real program on your computer. Every release passes it on macOS 15 and 26, Windows Server 2025, Windows 11 on ARM and Ubuntu 24.04 before it is published. It needs no server and no second computer: it starts a server of its own that only this computer can reach, plays the other computer, and copies and pastes with the system's own tools.

1. Stop the agent if it runs. Open a terminal in the unpacked folder, where `sclip-check` is next to `sclip`.
2. Run `./sclip-check`, or `.\sclip-check.exe` on Windows, and leave the clipboard alone for a minute or two. Afterwards the text that was on the clipboard is back.
3. Every line should say PASS or SKIP. The end tells how many popups should have appeared.

`sclip-check -install` also tests the start at login; it registers the program and removes it again.

A few things need a person: nobody has yet watched the popups or tried Finder, Explorer, sleep and a real login. After the setup, please try these once on each computer, together with a second one:

1. `sclip selftest`, with the agent stopped, shows only PASS and a popup.
2. Text with line breaks and an emoji, in both directions. The popup appears on the computer you copied on.
3. A file and a folder copied in Finder or Explorer arrive on the other computer, and the other way round.
4. A file you cut in Explorer is not shared.
5. A password copied from your password manager is not shared.
6. After the computer has slept for a few minutes, something copied on the other one arrives within a few seconds.
7. After logging out and in again, `sclip status` shows `Connected: true`.

## Tests

```sh
test/images/build.sh desktop
test/images/build.sh wine
test/all.sh
```

`test/e2e` runs a server and two Linux desktops, `test/gnome` the agent in a GNOME Wayland session, `test/wine` the Windows programs, and `test/native` tries `sclip-check` itself. `test/bench/run.sh DIR` measures the speed and the idle cost of the programs in a folder; it takes about 23 minutes and needs a quiet machine. Each has a `RESULT.md` with its last result. On GitHub, every push builds the archives and runs `sclip-check` from them on real Macs, Windows computers and Linux; a tag such as `v1.0.0` also publishes them. [SPEC.md](SPEC.md) describes the design.

## License

[MIT](LICENSE). The libraries in `vendor/` keep their own licenses; each release archive lists them in `THIRD_PARTY_LICENSES.txt`.
