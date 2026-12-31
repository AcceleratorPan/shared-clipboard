# Windows programs under Wine 10

`test/wine/run.sh`, last run on 2026-12-31: all 17 steps passed.

```text
 1 PASS selftest, 9 checks passed
 2 PASS paired Win/Linux True/True, connected True/True, second refused True
 3 PASS Win32 text to server and X11
 4 PASS X11 to CF_UNICODETEXT with CRLF and final NUL
 5 PASS CF_HDROP copy of Unicode file and folder to X11
 6 PASS Windows names, bytes, empty folder, DROPFILES and effect 1
 7 PASS Cut and both privacy markers
 8 PASS Echo check, cumulative commits [0, 1, 2, 3, 4]
 9 PASS pause, send, get files, get text and resume
10 PASS quoted sclipw.exe Run value True, removed True
11 PASS Shell_NotifyIconW add and popup without logged errors True, agent.log present True
12 PASS Linux text committed during 500 ms lock True, Windows retry
13 PASS Missing config.json, sclipw exit 1, agent.log 56 bytes, reason logged True
14 PASS Three clipboard writes in 1807 us, new commits 1, last text on X11 True
15 PASS Windows text delivered after 300 ms open
16 PASS Idle 20 s, CPU ticks 15 to 15, threads 13 to 13
17 PASS netwatch and uptime startup, all six functions exported
```

`sclip.exe` and `sclipw.exe` run with a real Linux server and a real Linux agent. A separate helper program calls the Win32 clipboard functions itself, so that a mistake in the adapter cannot hide itself.

What this does not show:

- **The control channel.** `sclip.exe` talks to the agent over a Unix socket. Wine does not support those (Winsock error 10047), so this test builds the Windows programs with a loopback port in its place. The Unix socket itself is untested on Windows.
- **Popups on screen.** The calls succeed, but nobody has seen the popup.
- **Explorer**, and programs with their own clipboard habits.
- **Sleep and network changes.** The functions that report them are found and registered, but nothing slept or changed its address here.
