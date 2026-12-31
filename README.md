# Claude Usage Monitor

A small Windows program that tracks your weekly Claude usage, predicts when it will run out, and has Claude Code chat built in.

![Forecast with the chat box beside it](docs/screenshots/forecast-and-chat.png)

## Run it

Double-click `ClaudeUsageMonitor.exe`. There is nothing to install. Windows may warn that the publisher is unknown, because the program isn't code-signed: choose **More info**, then **Run anyway**.

You need Claude Code installed and signed in with your Claude account. The window uses Microsoft Edge WebView2, which is built into Windows 11 and most Windows 10 PCs. Without it, the monitor opens in your default browser.

Closing or minimizing the window, or pressing **Hide to tray**, keeps the monitor running in the tray, with your weekly percentage on the icon. Use **Quit** in the tray menu or in Settings to stop it.

## Features

- **Forecast:** when usage will run out, or where you'll finish the week, with a likely range. It learns your usual hours, so it doesn't assume you use Claude while you sleep.
- **Per-model limits:** a limit such as Fable gets its own line on the chart, its own run-out forecast and its own alerts. The headline is about whichever limit you'd hit first.
- **Model advice:** when a per-model limit is on course to run out, see how much of that work to move to another model to make it last.
- **Honest gaps:** stretches when the monitor wasn't running are marked as not measured instead of drawn as a confident line.
- **What-if slider:** see how using Claude more or less changes the outcome.
- **Statistics:** points per day, hour-of-week heatmap, split by model, project and conversation, and past weeks. Export to CSV.
- **Every meter Claude Code reports:** weekly, 5-hour session, per-model weekly limits and extra usage.
- **Chat:** real Claude Code in any folder, with model, effort and permission choices, Allow/Deny prompts, Stop, slash commands and saved conversations. While Claude works you can keep typing: Enter queues a message for when the reply ends, Ctrl+Enter sends it now so Claude reads it at its next step.
- **Sign-in warnings:** Claude Code's sign-in ends on a set date, and using it doesn't extend that. The monitor warns you ahead of time (7 days by default), again when it could stop at any moment, and right away if Claude Code is signed out. A button opens Claude Code's own sign-in.
- **Notifications:** usage thresholds, on course to run out, session nearly full, week reset, and Claude Code signing out.
- **Tray and small meter:** a live percentage in the tray and a small always-on-top window.
- **Start with Windows:** off until you turn it on in Settings.

## Screenshots

These use the app's demo mode, so all the data is invented.

**Statistics:** usage per day, when you use Claude Code, and splits by model and project.

![Statistics tab](docs/screenshots/statistics.png)

**Light theme:** a week on course to last, with the what-if slider and every usage meter.

![Forecast in the light theme](docs/screenshots/forecast-light.png)

**Small meter:** stays on top of your other windows.

<img src="docs/screenshots/small-meter.png" alt="Small always-on-top meter" width="380">

## Why monitoring uses none of your usage

Claude Code answers a usage check without involving a model. The monitor starts Claude Code, sends one `get_usage` request, which contains no prompt, and closes it. If that request isn't available, it falls back to Claude Code's `/usage` command.

If Claude Code ever reports model activity or spending during a check, the monitor rejects the reading and pauses checks until you press Refresh.

Only the chat box sends anything to a model, and only when you press Send, Queue or Send now.

The monitor never reads your Claude sign-in tokens. It learns when your sign-in ends from `claude auth status`, which gives the date and no tokens. Statistics read only token counts from Claude Code's history in `%USERPROFILE%\.claude\projects`. Your readings and chats stay in `%LOCALAPPDATA%\ClaudeUsageMonitor`.

## What to expect from the numbers

- Percentages come from Claude Code and include use on claude.ai and other devices.
- Token, model and project figures only cover Claude Code on this PC. Their split in points is an estimate.
- The reset time Claude Code reports overrides the Saturday 4 PM schedule. If they differ, Settings says so.
- Claude Code gives the end of its sign-in as a three-day range, so warnings name both dates. This needs Claude Code 2.1.318 or later.
- `get_usage` is marked experimental by Anthropic and could change. `/usage` is the fallback. If both change, the app shows the last reading and says so.

## Build from source

Requires Go 1.24+ and Python 3 with Pillow.

```
bash build.sh
```

Tests: `go test .` Preview with invented data: `ClaudeUsageMonitor.exe --demo=over` (or `safe`, `tight`, `out`, `new`, `signin`, `signedout`). The demo keeps its data in its own folder.

Libraries in `third_party/`: go-webview2, go-winloader, and golang.org/x/sys, each under its own license. Fonts: Bricolage Grotesque and Instrument Sans, under the SIL Open Font License.
