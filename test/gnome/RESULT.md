# GNOME integration

All eight steps passed using the supplied Linux binaries, headless Mutter, a native GTK Wayland client and a second agent under Xvfb. Exit status 0.

```text
1. PASS Wayland → other, exact text and popup (25 characters, 1 popup)
2. PASS other → Wayland, exact text
3. PASS Wayland → other, file and folder contents
4. PASS other → Wayland, both file formats and folder contents
5. PASS secret suppressed, hint requested=True
6. PASS server commits [0, 1, 2, 3, 4, 4]
7. PASS 3 MB, forward SHA-256 match=True, reverse exact=True
8. PASS 3 s after exit, retained=True, commits=1, popups=1
```

No steps dropped or product faults observed. Steps 5, 6 and 8 now count successful commits from `serve -v`.
