# Coming from the desktop application

The desktop application is replaced by `dsh web` and your browser. This page
lists what changed. The full, checked list is the duty table in
`docs/harness/areas/app-web.md` §6.4 (a test keeps it complete), and §6.5 there
records what is lost.

| You used to | Now |
|---|---|
| Open the application | Run `dsh web`. It opens a browser tab signed in as the owner |
| Keep it in the tray; close the window and work continues | Close tabs freely; the host keeps running in its terminal. Run `dsh web` again to reopen |
| Quit, and get asked about running work | **Stop the host** in the UI lists running commands, agents, queued messages, jobs and armed schedules first. Ctrl+C in the terminal also stops it |
| Welcome window with an API key form | The setup page on first run; **Set up later** works the same |
| Desktop notifications | **Settings > General > This browser**: allow notifications for this browser. You are notified when an approval or a question is waiting, and when a reply finishes; the click opens the session. While something waits, every tab's title starts with ● |
| Install from a disk image or installer | Unpack one binary and put it on `PATH`; deleting it uninstalls |
| In-application update | Not offered in this release. Replace the binary and restart |
| Native folder and save dialogs | The host's directory browser and your browser's downloads |
| Fatal-error dialog with recovery actions | A message in the terminal, a crash report (`dsh crash`), and `dsh --safe web` to start without plugins |
| Start at login | Not built in. Run `dsh` under your system's service manager: see [Running under a service manager](service-manager.md) |
| A window of its own | Install the page as an app where your browser offers it (desktop Firefox does not) |
| `dsh://open` links, embedded browser pane, vendor account pages, dragging files out | Dropped. Use a bookmark, links that open in your browser, and downloads |

Your sessions are not moved automatically. The desktop application and `dsh`
keep separate homes.
