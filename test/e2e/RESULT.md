# One server and two Linux desktops

All 21 steps passed with the supplied Linux binaries. `test/e2e/run.sh` exited 0. No product faults were observed.

```text
 1 PASS Multilingual text and popup
 2 PASS Reverse text and replacement
 3 PASS Folder, empty directory, executable and skipped link
 4 PASS Independent channels and explicit gets
 5 PASS Single-file replacement
 6 PASS No loops (commits 0, 1, 2, 3, 3, 4)
 7 PASS Clipboard manager takeovers (2 takeovers, 2 commits)
 8 PASS 30 MB opt-in transfer and SHA-256
 9 PASS 120/150/185 MB SHA-256 and 195 MB refusal (overlap=True, apparent 185016731, allocated 185036800, unlinked peak 0, sclipd peak 13086720, container peak 210083840, oom_kill 0, 146 samples, max gap 26.8 ms)
10 PASS SIGKILL, recovery and reconnect (61211800 bytes in flight, channel empty)
11 PASS Offline copy, reconnect and explicit recopy
12 PASS Secret selection ignored
13 PASS Pause in both directions and resume
14 PASS Revocation (1.04 s to popup)
15 PASS 20 copies at 300 ms intervals
16 PASS Server and agent log privacy
17 PASS Live file delivery before commit (5767079 bytes received with 5898575 bytes on server)
18 PASS Sender SIGKILL during live delivery (5767075 bytes received before sender stopped)
19 PASS Lost reply, exactly one popup and commit
20 PASS Server SIGKILL preserves both channels and automatic sync
21 PASS Pause survives agent restart and resume restores sharing
```

No steps dropped. Copy counts now measure successful commits logged by `serve -v`. Item checks decode the block payload and verify CRC-32C over the header and encoded payload. Step 11 waits for the offline copy to fail before restarting the server. Steps 15 and 17–21 run before revocation, and log privacy is checked last.

Step 9 includes the sixth new check. A relay held a second download of the 120 MB item open while beta sent its 150 MB replacement. The server aborted the old download. The peaks were **185,016,731 apparent bytes** and **185,036,800 allocated bytes**, including any open, unlinked data files seen at each sample. No sample found such a file. The server process peaked at 13,086,720 resident bytes. The container peak includes file cache.

In step 17 beta started unpacking an 18 MB file before commit, pasted matching bytes and left no `.part`. In step 18 beta kept its clipboard and removed partial data after alpha was killed. The previous server item remained intact. In step 19 the relay discarded the reply to a text copy and closed the connection. The text arrived with one commit and one success popup.
