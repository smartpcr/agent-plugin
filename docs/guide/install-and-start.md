# Install and start dsh

`dsh` is one program. It runs the agent host on this machine and serves its user
interface to your browser. There is no installer and no desktop application.

## Install

1. Download the release archive for your system and unpack it.
2. Put the `dsh` binary (`dsh.exe` on Windows) in a folder on your `PATH`.
3. Check it: `dsh version`.

To uninstall, delete the binary. Your sessions and settings stay in the home
folder (`~/.dsh`, or `$DSH_HOME`, or `--home <dir>`); delete that folder too if
you want them gone.

## Start

```
dsh web
```

The host starts, prints `dsh: open <link>` and opens that link in your browser.
The link signs this browser in as the owner. Then:

- **First run.** The setup page asks for one model provider, its API key and a
  model. Model requests are off until you turn them on under
  **Settings > Data sharing**. Setup refuses to save a key until you do; it
  links there. **Set up later** opens the product without a model, and every page
  shows a link back to setup.
- **Later runs.** The session view opens directly.

Useful options (they go after `web`): `--port <n>` (default 3080; `0` lets the
system pick) and `--bind <address>` (default loopback). To start with plugins and
optional bundles off, put `--safe` before `web`: `dsh --safe web`.

## While it runs

- Closing every tab stops nothing. Run `dsh web` again, or open a bookmark, to
  get back. A second `dsh web` on the same home opens the running host. It does
  not start a second one.
- `dsh status` lists the hosts running on this home.
- **About** (`/about`, owner only) shows the release, the home, the address, the
  peer rule, the sandbox exposures and the third-party notices.
- **Settings > General > This browser** turns on notifications for this browser,
  sends a test, and signs this browser out.

## Stop

Use **Stop the host** in the UI, or press Ctrl+C in the terminal that runs
`dsh web`. Before stopping, the UI lists the work a stop would end: running
commands and agents, queued messages, background jobs and armed schedules. If
the stop fails, the page says why and you can try again.

If the host ended uncleanly, the next start shows a notice that names the crash
report. `dsh crash` prints its path.
