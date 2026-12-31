# sclip-check

## On real computers

GitHub's machines, 2026-12-31, commit 4a99e9c, with `-install` and the archives as they are released:

| System | Result | Text to the other computer after the copy | CPU in 20 s idle |
|---|---|---:|---:|
| macOS 26.7, Apple chip | 16 PASS, 1 SKIP | 833 ms | 30 ms |
| macOS 15.8, Apple chip | 16 PASS, 1 SKIP | 916 ms | 15 ms |
| macOS 15.8, Intel | 16 PASS, 1 SKIP | 2687 ms | 68 ms |
| Windows Server 2025 | 17 PASS | before the tool ended | 16 ms |
| Windows 11 on ARM | 17 PASS | before the tool ended | 47 ms |
| Ubuntu 24.04, amd64 | 16 PASS, 1 SKIP | 0.5 ms | 7 ms |
| Ubuntu 24.04, arm64 | 16 PASS, 1 SKIP | 1.0 ms | 9 ms |

- The time counts from the moment the copying tool has ended.
- Nobody uses the keyboard or mouse of these Macs, so the agent looks at the clipboard only every 1 to 3 seconds. While someone uses the Mac it looks every 0.1 s.
- Skipped: the cut file on macOS, which has no cut marker, and the secret text on Linux.
- Popups were requested, but nobody saw them. Finder, Explorer, sleep and a real login were not part of this.

macOS changes its count when a program clears the clipboard, before the items are there. In earlier runs `osascript` quit right after copying files; the clipboard then held only some or none of them, for the system's own tool as well as for the agent. The check now keeps it open, as Finder does.

## In isolated desktops

`test/native/run.sh` exited 0 on 2026-12-31. Each row used a fresh container.

| Run | Checker output | Step 3 latency | Step 16 CPU over 20 s | Popup requests / expected |
|---|---|---:|---:|---:|
| Linux | 15 PASS, 0 FAIL, 2 SKIP | 984 µs | 6.912 ms | 10 / 10 |
| Linux -install | 16 PASS, 0 FAIL, 1 SKIP | 1.385 ms | 7.584 ms | 10 / 10 |
| Wine | 16 PASS, 0 FAIL, 1 SKIP | 16.934 ms | 1.19 s | 11 / 11 |
| Wine -install | 17 PASS, 0 FAIL, 0 SKIP | 18.169 ms | 1.08 s | 11 / 11 |

Steps 1–8 and 10–16 passed in every run. Step 9 passed on Wine and was skipped on Linux because xclip cannot offer both targets. Step 17 passed with `-install` and was skipped otherwise.

The Linux runs counted D-Bus Notify calls. Wine reported Windows 10.0.19043 amd64 and counted Shell_NotifyIconW modifications. Wine used TCP for local control and a copy of the Win32 helper for clipboard access. The runs above cover native Unix sockets on Windows, PowerShell and macOS.

## Faults injected individually

| Agent fault | Failed steps |
|---|---|
| Last text character dropped on write | 1, 4, 5, 11, 14 |
| Own changes signalled and synced digest ignored | 1, 8, 11. Step 11 saw an extra commit for each of the duplicate, received text and received file. |
| Windows exclusion marker ignored under Wine | 9, with 9 commits instead of 8 and 12 popup requests instead of 11 |
| Pause state not saved | 12 |
| Reconnect removed | 14 |
