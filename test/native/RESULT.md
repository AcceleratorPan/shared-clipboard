# sclip-check in isolated desktops

`test/native/run.sh` exited 0 on 2026-12-31. Each row used a fresh container.

| Run | Checker output | Step 3 latency | Step 16 CPU over 20 s | Popup requests / expected |
|---|---|---:|---:|---:|
| Linux | 15 PASS, 0 FAIL, 2 SKIP | 984 µs | 6.912 ms | 10 / 10 |
| Linux -install | 16 PASS, 0 FAIL, 1 SKIP | 1.385 ms | 7.584 ms | 10 / 10 |
| Wine | 16 PASS, 0 FAIL, 1 SKIP | 16.934 ms | 1.19 s | 11 / 11 |
| Wine -install | 17 PASS, 0 FAIL, 0 SKIP | 18.169 ms | 1.08 s | 11 / 11 |

Steps 1–8 and 10–16 passed in every run. Step 9 passed on Wine and was skipped on Linux because xclip cannot offer both targets. Step 17 passed with `-install` and was skipped otherwise.

The Linux runs counted D-Bus Notify calls. Wine reported Windows 10.0.19043 amd64 and counted Shell_NotifyIconW modifications. Wine used TCP for local control and a copy of the Win32 helper for clipboard access. Native Unix sockets on Windows, PowerShell, macOS and visible popup delivery remain untested.

## Faults injected individually

| Agent fault | Failed steps |
|---|---|
| Last text character dropped on write | 1, 4, 5, 11, 14 |
| Own changes signalled and synced digest ignored | 1, 8, 11. Step 11 saw an extra commit for each of the duplicate, received text and received file. |
| Windows exclusion marker ignored under Wine | 9, with 9 commits instead of 8 and 12 popup requests instead of 11 |
| Pause state not saved | 12 |
| Reconnect removed | 14 |
