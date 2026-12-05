# Running dsh under a service manager

`dsh` installs no service. If you want the host to start at login or at boot, so
that schedules fire while no terminal is open, run `dsh web` under your system's
own service manager.

What to know first:

- Run it as your own user, never as root or SYSTEM. The home (`~/.dsh` or
  `--home`) belongs to that user.
- The host prints `dsh: open <link>` to its log. On Linux, with no display and
  over SSH, it opens no browser. To sign a browser in, run `dsh web` in a terminal
  on the same home: it finds the running host and opens it.
- A stop from the UI, or the service manager's stop, ends the host. A stop from
  the UI exits with status zero. Configure the service to restart only on
  failure, so a deliberate stop is not undone.
- `dsh status` shows the running host; `dsh crash` names the last crash report.

## Linux (systemd, per user)

`~/.config/systemd/user/dsh.service`:

```ini
[Unit]
Description=dsh host

[Service]
ExecStart=%h/bin/dsh web
Restart=on-failure

[Install]
WantedBy=default.target
```

Then run `systemctl --user enable --now dsh`. To start it at boot, before you log
in, also run `loginctl enable-linger $USER`.

## macOS (launchd)

Create `~/Library/LaunchAgents/dev.dsh.host.plist` with these settings:

- `ProgramArguments`: `/usr/local/bin/dsh` and `web`.
- `RunAtLoad`: true.
- `KeepAlive`: `{ SuccessfulExit = false }`.

Load it with
`launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/dev.dsh.host.plist`.

## Windows (Task Scheduler)

Create a task with these settings:

- It runs at log on, as your user.
- Its action is `dsh.exe web`.
- "If the task fails, restart every 1 minute" is on.
