# Shared clipboard: specification

A shared clipboard for one person's macOS, Windows and Linux desktops, with a server on Ubuntu.

- `sclipd` is the server.
- `sclip` is the desktop agent and its command line. (`clip` is taken by Windows.)
- Language: Go 1.27, one module named `sclip`. Release builds use `CGO_ENABLED=0`; `go test -race` runs with cgo in the test container.

## 1. Behaviour

1. Copying text, files or folders on one desktop makes them available to paste on the others.
2. The server has two independent channels, `text` and `files`. Each holds at most one item: the latest successful copy. There is no history.
3. When a new copy succeeds, the previous item in that channel is removed at once. The other channel is not touched.
4. The copying device shows a popup when its copy has succeeded.
5. A desktop has one clipboard, so agents put the newest item across both channels on it. `sclip get text` and `sclip get files` fetch a specific channel.
6. Not supported: iOS, a web page, history, raw image data, KDE and wlroots compositors on Wayland.

## 2. Limits

All sizes are decimal bytes. Total disk use of the data directory stays at or below 200,000,000 bytes at every moment.

| Constant | Value | Meaning |
|---|---|---|
| `TotalLimit` | 200,000,000 | everything in the data directory |
| `FilesBudget` | 190,000,000 | stored files item plus the files upload in progress |
| `MaxFiles` | 189,000,000 | payload of one files item |
| `MaxText` | 4,000,000 | UTF-8 bytes of one text |
| `MaxInline` | 4,194,304 | largest payload on the control connection |
| `SmallFiles` | 1,000,000 | raw size up to which files travel on the control connection |
| `AutoLimit` | 20,000,000 | raw size up to which agents send and fetch files automatically |

The remainder covers text, item headers, certificate, device records and block rounding.

Budgets count whole files on disk, with header and checksum, including a removed file that a download still has open.

If the stored files item and the incoming one do not fit in `FilesBudget` together, the stored one is removed at the moment the incoming bytes need its space, not before. This is the only case in which an item is removed before its replacement has succeeded.

## 3. Server

Command line:

- `sclipd serve [-addr :8377] [-data /var/lib/sclipd] [-expire 24h] [-v]`
- `sclipd pair [-data DIR]` prints a one-time pairing code, valid for 10 minutes
- `sclipd devices [-data DIR]` lists id, name and pairing time
- `sclipd revoke [-data DIR] ID`
- `sclipd version`

`pair`, `devices` and `revoke` work on files in the data directory. They do not talk to the running server.

### Data directory (0700, files 0600)

```
cert.pem key.pem                   self-signed ECDSA P-256 certificate, created on first use by serve or pair;
                                   the key is saved first, and both are created again if the certificate is missing
pairings/<sha256 of secret>.json   {expires}
devices/<id>.json                  {id, name, token_sha256, paired_at}; id is 32 lowercase hex characters
text.item files.item               current items
*.tmp                              writes in progress, deleted at startup
```

`pair`, `devices` and `revoke` refuse to run when the effective user does not own the data directory, and print the `sudo -u <owner> ...` command to use. Otherwise root would create files the service cannot read.

`created_at` and expiry use the system time; the order does not.

An item file is one line of JSON metadata (`order`, `id`, `created_at`, `device_id`, `device_name`, and for files `names`, `count`, `raw_size`), a newline, the payload, and a 4-byte big-endian CRC-32C of everything before it. The payload is opaque to the server.

Commit: write the `.tmp` file, check under the server's lock that the device's file still exists on disk and that the item has not been superseded, `rename` over `.item`, publish. The rename publishes the new item and removes the old one in one atomic step. A committed item never gets a 409.

Items are not synced to disk. A crash of the server loses nothing; a power failure may lose the last copy. At startup an item with a wrong checksum, or one that cannot be parsed, is deleted. Certificate, key, device and pairing records are written to a temporary name, synced and renamed, and their directory is synced, also after a pairing code or a device was removed.

Items that came on the control connection are also kept in memory, so sending them reads no file; so are items up to `MaxInline` that were loaded at startup.

### Order

The server's clock counts microseconds. It starts at the higher of the system time and the highest stored order plus 1, and then follows the monotonic clock, so it never goes back while the server runs. If a connecting device reports a higher `handled`, the clock moves past it.

Every copy states its age, the microseconds since the copy, and a sequence number that rises with every copy of that device. The agent measures the age with `internal/uptime`, which goes on counting while the computer sleeps, at the moment it writes the frame or the request, and again for every retry. The sequence number is the time of the copy in microseconds on a clock that starts with the agent at the higher of the system time and the last number saved, and follows `uptime`; a retry keeps it. A negative age is refused with 400, and an order is at least 1. Its order is the server's clock when the frame or request began to arrive, minus the age. So that differences in transmission time cannot swap two copies of one device, the server remembers per device the copy with the highest sequence number and its order: a copy with a higher number gets at least that order plus 1, one with a lower number at most that order minus 1.

A slow folder therefore does not overtake a text copied after it, and a retry does not overtake a newer copy. "Latest" is the stored item with the higher order.

Every copy has an id chosen by the device: 16 random bytes in hex. For a copy in a channel:

1. The stored item has the same id and device: reply with its order. The earlier attempt had succeeded and only its reply was lost.
2. The stored item, or an upload in progress with another id, has the same or a higher order: 409.
3. An upload in progress has a lower order, or the same id and device: cancel it, abort its downloads, wait until all of them have closed the file and it is deleted, then continue. A retry with the same id keeps the order of the first attempt.

A cancelled upload gets 409. If the newer upload then fails, neither copy is stored; this is accepted.

### Early removal

When stored item and incoming bytes would exceed `FilesBudget`, check that the uploading device's file still exists, delete the stored `files.item`, announce the change, and continue.

### Connections

HTTP/1.1 and TLS 1.3 only, served by `sclipd` itself, with session tickets. Every request except `/v1/pair` needs `Authorization: Bearer <device id>.<secret>`, checked against the device's file on disk. The device id's format is checked before any file is opened, and the secret's SHA-256 is compared in constant time. Errors are JSON `{"error": "<plain sentence>"}`.

| Request | Result |
|---|---|
| `POST /v1/pair` `{secret, name}` | `{device_id, token}`; body at most 4 KiB; the pairing is claimed by deleting its file, and only the request whose delete succeeds continues; 403 with the same message if unknown, used or expired |
| `GET /v1/connect` with `Connection: Upgrade`, `Upgrade: sclip`, `Sclip-Handled`, `Sclip-Paused` (`1` or `0`) | 101, then the control connection |
| `PUT /v1/files/{id}` | an encoded files payload, sent without Content-Length in pieces of up to one block; headers `Sclip-Age`, `Sclip-Seq` and `Sclip-Meta`, base64url JSON `{names, count, raw_size}` with 1 to 3 names and at most 8 KiB as the server encodes it again; reply `{order}`; 413 if too large, 409 `{error, device_id, device_name}` naming the device whose newer copy took over. Decided before the body is read where possible, and agents send `Expect: 100-continue` |
| `GET /v1/files/{order}` | the payload of the stored item, or of the upload in progress: then bytes are passed on as they arrive, and the final chunk is sent only after the commit. Without a commit the connection is cut without it. 404 if there is neither |

### Control connection

Each device keeps one. Both directions carry frames: length of the head and length of the data, each 4 bytes big-endian, the head (a JSON `Message`, at most 64 KiB), the data (at most `MaxInline`). `internal/proto` defines them.

From the device:

- `put` `{id, channel, age, seq, meta}` with the payload: a copy of text, or of files up to `SmallFiles`, with the same rules for `meta` as above. Answered by `done`.
- `get` `{id, channel}`: answered by `item`. The data is missing if the payload is not kept in memory; the device then uses `GET /v1/files/{order}`.
- `pause` `{paused, order}`: no answer. `order` is the device's `handled`; the payloads of items up to it are not sent on this connection. A state follows when `paused` is false.
- `ping`: answered by `pong`.

From the server:

- `done` `{id, order}` or `{id, error}`, where `error` has `status`, the sentence, and for 409 the other device.
- `item` `{id, item}` with the payload, or `{id, error}` with status 404.
- `state` `{state: {text, files, incoming}, channel}`: sent after connecting and after every change. `incoming` is the large files upload in progress, if any; it appears when its bytes can be downloaded, and every new attempt counts as a change. If the latest stored item is kept in memory, comes from another device, has an order above that of every payload sent on this connection and above `Sclip-Handled`, and the device is not paused, `channel` names it and the data is its payload.
- `pong`.

Frames are handled in the order in which they arrive. One goroutine per connection writes: first all answers that are waiting, then one state if something has changed since the last one. A slow device therefore skips intermediate states and never holds up the others. When 4 answers are waiting, no further frame is read from that device. Everything ready at one time goes through one buffer of 16 KiB and is flushed once, so that small messages leave in one packet. The answer to a `put` is queued before its change is announced. TLS uses full-size records from the start. Writing fails after 30 s without progress, so a device that does not read is disconnected.

A second control connection of the same device closes the first.

There are no periodic messages. Dead connections are found by TCP keep-alive: the device's system probes after 60 s of silence, then every 10 s, 3 times; the server's after 10 min, then every 60 s, 3 times. The server watches `devices/` with inotify; when a device's file disappears, its control connection and its transfers are closed at once.

### Downloads

When an item is removed or replaced, its downloads in progress are aborted (a write deadline in the past unblocks the writer) and the server waits until they have closed the file before counting its space as free. Wait without holding a lock that the download handler needs to finish.

Timeouts: 10 s to read headers; 30 s to receive a pairing request; 30 s without progress on an upload or download; 30 s without progress inside a frame, counted from its first byte; 60 s for an idle HTTP connection. A control connection may be silent for any time.

An item older than `-expire` is removed and the change is announced. Expired pairings are deleted whenever `pair` or `serve` starts.

The log has one line for the start, every pairing, every revoked device whose connection is closed, and every failure inside the server. `serve -v` adds one line per request and per commit: method and route or channel, status, size, duration and device id. Never content, file names, copy ids or tokens.

## 4. Pairing

`sclipd pair` prints base64url(16-byte secret followed by `sha256(certificate DER)`, 32 bytes). On the desktop: `sclip pair HOST:PORT CODE NAME`. The agent accepts only a server whose certificate has exactly that SHA-256, for pairing and for all later connections. It does not use the system's certificate store and ignores the certificate's dates.

The agent stores server address, certificate hash, device id and token in `os.UserConfigDir()/sclip/config.json`, mode 0600.

## 5. Agent

Command line: `sclip pair`, `agent`, `send`, `get text|files`, `pause`, `resume`, `status`, `install`, `uninstall`, `selftest`, `version`.

- `agent` runs in the foreground. Only one instance runs per user.
- `send`, `get`, `pause`, `resume` and `status` talk to the running agent over a Unix domain socket in the config directory (0600), also on Windows. `send` shares what is on the clipboard now, ignoring `AutoLimit`.
- `install` starts the agent at login: an XDG autostart entry on Linux, a LaunchAgent on macOS, and the HKCU `Run` key on Windows. `uninstall` reverses it.
- `selftest` opens two `Clipboard` values and checks that a text (several scripts, an emoji, line breaks) and a file plus a folder written through one are signalled to and read by the other, and that the writer gets no signal. It shows one popup, prints PASS or FAIL per step, and puts the previous text back if there was one. It is for checking a real Mac or Windows PC, with the agent stopped.
- The agent logs to standard error; started without a console it logs to `os.UserCacheDir()/sclip/agent.log`, emptied at each start. Never content, file names or tokens.
- On Windows there are two programs from the same code: `sclip.exe` (console) and `sclipw.exe` (built with `-H windowsgui`, runs only the agent). `install` registers `sclipw.exe` from the same directory.

### State

- `handled`: the highest order this agent has dealt with, kept on disk together with the last sequence number and whether the agent is paused. It is only ever raised. A remote item is applied only if its order is higher.
- `synced`: which stored item the clipboard content is known to match: its digest, channel and order, and `syncedAt`, the server's latest order known at that time. It lets the agent ignore a clipboard manager that puts the same content back.
  - A successful upload sets it, unless a higher order is already known, from the server's state or from `syncedAt`.
  - Writing an item from the server sets it, with `syncedAt` as the higher of its order and the server's latest order.
  - A state from the server clears it when that channel's item is gone or has a higher order, or when the latest order is higher than `syncedAt`. Copying the same content again then counts as a new copy.

Digest: for text, SHA-256 of the text with CRLF turned into LF; for files, SHA-256 of the sorted top-level paths with each entry's relative path, type, size and modification time for the whole tree, read with `Lstat`.

### Connection

The agent keeps the control connection open. When a connection that lasted at least 10 s ends, it dials again at once; after a shorter one or a failed attempt it waits 1 s, doubling up to 60 s. After 401 it stops. Three events make it dial at once and start the delays again: a local copy, a signal from `internal/netwatch` (the network changed or the computer woke up), and `uptime.Slept` having grown by more than 2 s since the connection last received something; this is checked before every copy.

If one of the last two happens while connected, the agent sends `ping` and replaces the connection if not a single byte arrives within 2 s.

### Local copy

1. Read the clipboard as soon as the change is signalled. Each system's `Watch` decides when a change is complete (section 6).
2. Files win over text when both are offered. Ignore content that is neither, a file "cut", and content marked secret.
3. Ignore text whose lines are all paths or `file://` URIs inside this agent's own `incoming` folder. Clipboard managers turn copied files into such text.
4. If paused, stop.
5. Files: scan the tree, and stop as soon as `AutoLimit` is exceeded; then show "Not shared" and stop. Text above `MaxText`: the same.
6. If the digest equals `synced` or that of the copy in progress in this channel, stop. The content is already shared.
7. The copy replaces this agent's older one in the same channel, if any, whether that is waiting, sent or uploading: an upload is cancelled, and a late answer to the older one changes nothing and shows nothing. Cancel any download that is not a `get`. Do not touch a copy in the other channel.
8. Text, and files up to `SmallFiles` whose payload cannot exceed `MaxInline`: encode in memory and send `put`. Larger files: `PUT /v1/files/{id}` on a connection of its own, encoded while it is being sent. Only when the payload could exceed `MaxFiles` (`Tree.MaxPayload`) is it first written to `os.UserCacheDir()/sclip/outgoing/` (0700), so that a payload that is too large is refused before it costs the stored item its space.
9. While any copy of this agent has neither an order, from `done`, from the reply, or from `incoming` with its id, nor failed or been replaced, do not apply remote items. When the order is known, raise `handled` to it.
10. Without a connection the copy waits up to 5 s for one. A `put` without an answer 3 s plus 1 s per 50,000 bytes of payload after it was sent, or 15 s instead of 3 while a large file is being transferred, replaces the connection. On every new connection, all copies without an answer, in both channels, are sent again with the same id and sequence number. A `put` that had no answer in time twice, or a 5xx reply three times, is "Not shared". A `PUT` fails after 15 s without progress; it is repeated after 0, 1 and 2 s and then "Not shared".
11. On success update `synced` and show the popup.

After "Not shared" for want of a connection, no further such popup until the next connection.

`sclip send` does the same without the checks in steps 4 (pause), 5 (`AutoLimit`) and 6, and prints the outcome.

### Remote item

1. Text and small files arrive with the state, once. Apply the item if its order is above `handled`. If it cannot be applied yet, keep it until it is applied or its channel holds another item. If such an item is to be applied and its payload is not at hand, `get` it.
2. Large files, stored or `incoming`, from another device, with an order above `handled` and above that of every stored item: with `raw_size` up to `AutoLimit`, download at once, unpacking while the bytes arrive. Above it, wait for the commit, then set `handled` and show "Files ready". Nothing when paused.
3. A download that ends properly was committed. It is applied if it is still the newest known. It is cancelled when a newer item or a local copy appears, or when its upload disappears without a commit. Give up after 30 s without data. On failure or cancellation delete the partial folder and leave `handled` unchanged. After a failure, if the last state still has the item, try again after 0.5, 1 and 2 s; after that with the next state.
4. Before writing to the clipboard, check that no local change is waiting and that `handled` is still below this order.
5. Write to the clipboard, update `synced` and set `handled` to the order. The digest of received files is computed after the clipboard was written.

`sclip get text|files` fetches that channel's item whatever its order, writes it to the clipboard, updates `synced`, and prints the outcome. It works while paused. When it has finished, a newer item that arrived meanwhile is applied.

At startup and on reconnect the existing local clipboard is never uploaded. If the local clipboard changed while disconnected and that copy was given up, and also on `resume`, `handled` is raised to the highest order of the stored items, not of `incoming`.

Pairing resets `handled`, cancels all copies and downloads, and closes the old connection first. The file with `handled` is written once per copy, after its answer.

### Popups

| When | Title | Text |
|---|---|---|
| text shared | Copied to shared clipboard | `Text, 1,234 characters` |
| files shared | Copied to shared clipboard | `report.pdf, 2.1 MB` or `photos and 2 more, 12.4 MB`; plus `3 links or special files were skipped.` when that applies |
| not shared | Not shared | the reason in one sentence, plus `Run sclip send to share them.` above `AutoLimit` |
| 409 naming another device | Not shared | `A newer copy from <device> took its place.` |
| large files from another device | Files ready on shared clipboard | `photos, 84 MB. Run sclip get files.` |
| names changed on arrival | Files received | `2 names were changed because this system does not allow them.` |

Sizes in popups are uncompressed, in decimal units. No popup when this device's own newer copy took over, or when the same content is copied again. A new popup replaces the agent's previous one where the system allows it. Popups never contain clipboard text.

### Payload

A payload is a sequence of blocks: 4 bytes big-endian, of which the top bit says "compressed" and the rest is the length, then that many bytes. A block holds up to 262,144 raw bytes, compressed with Deflate at its fastest level, or as they are when that does not save at least 1/16. After a block that did not shrink, the next 1, 2, 4 and then always 8 blocks are stored without trying. Raw data below 1,000 bytes in total is not compressed. A block of length 0 without the top bit ends the payload; data after it, or its absence, is an error. A decoder rejects a block that is longer than 262,144 bytes, decodes to more, or has bytes left over; it does not check when the sender chose to compress. Receivers reject text above `MaxText` or with invalid UTF-8.

The raw data of a text is its UTF-8 bytes. The raw data of files is a 4-byte big-endian length, a JSON list of all entries (`{p: path, d: is folder, s: size, m: modification time in ns, x: executable}`, at most 16 MiB), and then the contents of all files in the order of the list.

### Files and folders

- Copied entries are at the top level, with UTF-8 names, `/` separators, a folder before its contents, and explicit entries for all folders.
- The tree is read once, with `Lstat`. Symlinks, sockets, FIFOs, devices, and names that are not valid UTF-8 or contain a backslash are skipped and counted. Nothing left to send is an error.
- A file that has another size or modification time after it was read than in the list ends the copy with "The files changed while they were being read."
- Two top-level entries with the same name from different folders: the second becomes `name (2).ext`.
- Unpack through `os.Root` into `os.UserCacheDir()/sclip/incoming/<random>/` (0700), a new folder for every attempt, directly from the stream. An empty file `<random>.part` beside it exists until the folder is complete. Reject entries that are absolute, have an empty, `.` or `..` segment, or contain a backslash or NUL, and lists that name a path twice or a folder after its contents, or whose sizes are negative or add up to more than the item's `raw_size`. Data after the last file is an error. Restore modification times; folders get 0755, files 0755 or 0644.
- Name rules depend on the target system and are a pure function of (names, target OS), so that they can be tested on Linux. They run before anything is created. First Windows: replace `< > : " | ? *` and control characters with `_`; put `_` before reserved names, also with extensions or trailing spaces before the first dot (`CON`, `PRN`, `AUX`, `NUL`, `COM1`–`COM9`, `LPT1`–`LPT9`); replace a trailing dot or space with `_`. Then Windows and macOS: names in one folder that are equal after NFC and case folding get ` (2)`, ` (3)` and so on before the extension, skipping names that are taken.
- At startup, files left in `outgoing` and folders in `incoming` that have a `.part` file are deleted.
- Staging clean-up at startup and after each files item: keep the newest folder, delete others older than 10 minutes. Pasting may still be reading the previous one.

## 6. Clipboard adapters

```go
type Kind int // None, Text, Files

type Content struct {
	Kind   Kind
	Text   string   // LF line endings
	Paths  []string // absolute
	Secret bool
	Cut    bool
}

type Clipboard interface {
	Watch(ctx context.Context) (<-chan struct{}, error) // changes not made through this Clipboard
	Read(ctx context.Context) (Content, error)
	WriteText(text string) error
	WriteFiles(paths []string) error
	Close() error
}
```

`Watch` signals a change when the content can be read:

- Linux: at once. A second notification for the same copy is harmless, because the content is recognised.
- Windows: when no further change followed for 15 ms. Some programs open and fill the clipboard several times for one copy, and must not find it locked.
- macOS: once the pasteboard has content and has not grown for 30 ms, or 60 ms for files. Programs clear the pasteboard, which changes `changeCount`, and write the items afterwards one by one without another change, and a password manager may add its marker last. After a new count the agent therefore looks at the number of items and at the types of the last one, every 15 ms for the first 0.5 s and then every 100 ms until 5 s have passed. If the copy grows after it was signalled, it is signalled again. If `Read` finds nothing after a change, it looks again after 50 ms, up to 3 times.

No adapter may have a timer or a poll running while nothing happens, except the poll on macOS.

**Linux (X11, and GNOME on Wayland through XWayland).** `github.com/jezek/xgb` with XFixes on `CLIPBOARD`; `PRIMARY` is ignored. Implement ICCCM in both directions, including `TARGETS`, `TIMESTAMP` and `INCR`; refuse `MULTIPLE`. A read gives up after 5 s without progress. A requestor window that disappears during a transfer must not end the agent. Ignore owner changes to the agent's own window. Read `x-special/gnome-copied-files`, then `text/uri-list` (only `file://` URIs with an empty or `localhost` host, percent-decoded), then `UTF8_STRING`, then `text/plain;charset=utf-8`. Offer for files `x-special/gnome-copied-files` (`copy`), `text/uri-list` and `application/x-kde-cutselection` (`0`); for text `UTF8_STRING`, `text/plain;charset=utf-8` and `text/plain`. Secret: `x-kde-passwordManagerHint` is `secret`. Reconnect if the X server goes away. Without `DISPLAY`, fail with a clear message.

**Windows.** Own wrappers for user32, kernel32 and shell32. One thread locked with `runtime.LockOSThread` owns a message-only window with `AddClipboardFormatListener`. Its own changes are recognised by `GetClipboardSequenceNumber`. `OpenClipboard` is retried for up to 1 s. Text is `CF_UNICODETEXT` (LF to CRLF on write, CRLF to LF on read). Read text up to the first NUL, not up to `GlobalSize`. Files are `CF_HDROP` with `Preferred DropEffect` = copy; a drop effect of move without copy means cut, and a missing one means copy. The clipboard is closed on every path. Secret: `ExcludeClipboardContentFromMonitorProcessing` is present, or `CanIncludeInClipboardHistory` or `CanUploadToCloudClipboard` is present with value 0. Memory passed to `SetClipboardData` is freed only if the call fails.

**macOS.** AppKit through `github.com/ebitengine/purego/objc`. Poll `changeCount`: every 100 ms while the last keyboard or mouse event (`CGEventSourceSecondsSinceLastEventType`, combined session state, any input) is at most 3 s old, every second up to 5 min, then every 3 s. Classes, selectors and constant strings are looked up once; its own changes are recognised by the count after writing. Each operation runs on a locked OS thread inside its own autorelease pool. Text is `public.utf8-plain-text`; files are `NSURL` objects written with `writeObjects:` and read as file URLs, converted with `filePathURL` because Finder may supply file-reference URLs. Secret: `org.nspasteboard.ConcealedType` or `org.nspasteboard.TransientType` on the pasteboard or on any of its items.

## 6a. Network and power events

`internal/netwatch` has `Watch(ctx) <-chan struct{}`. It signals when a global address of the computer was added or removed, or when the computer woke up. Renewed and link-local addresses do not count. It waits for events from the system and never polls. If a source is not available, it is left out without an error.

- Linux: a netlink route socket subscribed to IPv4 and IPv6 address changes, and `PrepareForSleep(false)` from `org.freedesktop.login1` on the system bus.
- Windows: `NotifyAddrChange` in a loop (it reports IPv4 changes only), and `PowerRegisterSuspendResumeNotification` with a callback.
- macOS: a route socket (`AF_ROUTE`), new and deleted addresses. The poll of the clipboard adapter calls `netwatch.Tick`, which signals when `uptime.Slept` has grown by more than 2 s. This needs no timer of its own.

It only listens. It never changes a network setting.

`internal/uptime` has `Now()`, the time since the computer started including sleep, and `Slept()`, how much of it the computer slept. Linux: `CLOCK_BOOTTIME` and `CLOCK_MONOTONIC`. Windows: `GetTickCount64` and `QueryUnbiasedInterruptTime`. macOS: `CLOCK_MONOTONIC_RAW` and `CLOCK_UPTIME_RAW` through `clock_gettime_nsec_np`.

## 7. Popup adapters

Popups never delay or stop synchronisation: they are sent from their own goroutine, and a failure is only logged.

- Linux: `org.freedesktop.Notifications` over D-Bus (`github.com/godbus/dbus/v5`), with `replaces_id`. Escape the text for markup.
- Windows: `Shell_NotifyIconW` with `NIF_INFO`, from its own hidden window and thread. The tray icon stays while the agent runs, and is added again on `TaskbarCreated`. Shorten title and text to the structure's limits without splitting a surrogate pair.
- macOS: `osascript` with title and then text passed as arguments, never put into the script source.

## 8. Deployment

`packaging/sclipd.service`: user `sclipd`, `StateDirectory=sclipd` (0700), `MemoryMax=200M`, `GOMEMLIMIT=100MiB`, `NoNewPrivileges`, `ProtectSystem=strict`, `ProtectHome`, `PrivateTmp`, `Restart=on-failure`. Opening the port in a firewall is left to the person who runs the server.
