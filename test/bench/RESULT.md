# Speed and idle cost

`test/bench/run.sh DIR` on 2026-12-31, once with an unreleased prototype and once with version 1.0.0 (built just before the `version` command was added), on the same machine with nothing else running. The complete output is in `results/`.

A server and two Linux X11 desktops run in containers. "Slow network" goes through a relay that adds 25 ms in each direction and allows 50 Mbit/s, so a message and its answer take 50 ms, and 10 MB take at least 1.6 s.

## Time from the copy, in milliseconds (median)

"Popup" is when the copying computer asks its desktop to show the popup. "Ready" is when the content is on the other computer's clipboard.

| Copy | Prototype: popup / ready | 1.0.0: popup / ready |
|---|---:|---:|
| 100 bytes, fast network | 111.7 / 113.5 | 3.6 / 3.5 |
| 100 KB, fast network | 112.9 / 115.7 | 4.3 / 5.0 |
| Folder, fast network | 113.5 / 117.3 | 4.8 / 6.0 |
| 10 MB file, fast network | 210.2 / 299.7 | 95.4 / 95.8 |
| 100 bytes, slow network | 260.9 / 312.4 | 53.3 / 53.4 |
| 100 KB, slow network | 277.8 / 345.5 | 54.2 / 55.2 |
| Folder, slow network | 265.9 / 322.0 | 56.9 / 60.8 |
| 10 MB file, slow network | 1880.0 / 3540.3 | 1717.0 / 1730.4 |
| 100 bytes, slow network, after 50 s idle | 363.6 / 519.1 | 54.0 / 54.0 |
| Folder, slow network, after 50 s idle | 368.6 / 528.2 | 58.5 / 62.4 |

10 copies per row, 5 after an idle time.

## Cost

| | Prototype | 1.0.0 |
|---|---:|---:|
| Idle for 120 s: server CPU / wake-ups | 8.8 ms / 253 | 0.1 ms / 4 |
| Idle for 120 s: agent CPU / wake-ups | 32.2 ms / 792 | 0.1 ms / 4 |
| Idle: data per computer and hour | 7.2 KB | 0 |
| Idle: memory of the server / agent | 9.1 / 6.2 MiB | 9.4 / 6.3 MiB |
| 100-byte copy: server CPU | 2.6 ms | 0.7 ms |
| 100-byte copy: written to the server's disk | 8 KB | 4 KB |
| 10 MB file: server CPU (one copy) | 42.3 ms | 25.5 ms |
| 10 MB file: peak memory of the server | 13.5 MiB | 10.5 MiB |

## What this does not show

- Only Linux was measured. On Windows the agent waits 15 ms after a change, and on macOS 30 ms for text and 60 ms for files, because programs there write the clipboard in several steps. macOS also has to look for changes itself: from every 0.1 s while the computer is in use to every 3 s when nobody has used it for 5 minutes.
- The CPU time for a 10 MB file comes from a single copy.
- OS keep-alive packets carry no data and are not counted.
