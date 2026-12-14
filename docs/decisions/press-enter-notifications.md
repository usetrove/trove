# Decision: press-Enter notifications

Status: DECIDED 2026-12-13 by the project owner: the proposal in section 5, with the answers under "Decisions" below.
Engine built 2026-12-13 (plan Phase 5.1, [notifications.md](../notifications.md)). The items come in 5.2.

**What was built differently from section 5, and why.** Each change follows the 5.1 prompt, which came after this
record:
- "Not now" snoozes the kind for 30 minutes, and "Don't ask again" turns it off. This replaces "two Not nows in a
  row silence it for the session".
- The no-desktop line is sent from the Stop hook before the live check in section 4 has been run. It is harmless if
  Claude Code shows it somewhere else or not at all: `trove notify list` and `trove apply` always work. The check is
  listed in notifications.md.
- Linux dialogs are used only after `trove notify test` saw Enter return Apply on that machine.

**Decided 2026-12-13 (plan 5.1 question):** no automatic mode. A kind the user always accepts is still asked
about every time; nothing is applied without Enter.

## What the feature is for

Some changes only the user can make: `/compact`, `/clear`, `/model`, `/effort` and `/rewind` in a running Claude Code
session, and edits Trove proposes to settings or CLAUDE.md. Trove should offer them at the right moment so that one
key press, Enter, applies them, and Esc or doing nothing leaves everything as it was. Typing keys into the terminal
on the user's behalf is ruled out: it is fragile and can land in the wrong window. It was not tested.

Everything below was read or tried on 2026-12-13. Local tests ran on macOS 26.6.2, with VS Code as the terminal
host (`TERM_PROGRAM=vscode`).

## 1. macOS

### `display dialog` (tried locally)

Command:

```
osascript -e 'display dialog "…" with title "Trove" buttons {"Not now", "Apply"} default button "Apply" cancel button "Not now" giving up after 60'
```

| Test | What happened |
|---|---|
| Press Enter | `button returned:Apply, gave up:false`, exit 0 |
| Press Esc | `execution error: User canceled. (-128)`, exit 1 |
| Focus while open | The frontmost app became `osascript` (from `lsappinfo front`). The dialog takes keyboard focus from whatever app was in front |
| Focus after | Went back to the app that was in front before (Chrome, in both runs) |

Apple's guide says the same thing about the keys. "pressing the Return key activates [the default button] to close
the dialog". "pressing Escape or Command-Period (.) activates [the cancel button] to close the dialog and produce a
user cancelled error". `giving up after` closes it "after a specified period of inactivity". Source: Mac Automation
Scripting Guide, *Displaying Dialogs and Alerts*
(developer.apple.com/library/archive/documentation/LanguagesUtilities/Conceptual/MacAutomationScriptingGuide/DisplayDialogsandAlerts.html,
page dated 2016-06-13, read 2026-12-13).

**The focus problem.** Because the dialog takes focus, an Enter the user meant for the terminal can land on
"Apply". The proposal (section 5) makes that harmless: Apply never does anything that cannot be undone or that the
user still has to confirm.

### `display notification` (tried locally)

Clicking the banner was supposed to open the dialog. **No banner appeared at all**, and `osascript` still exited 0.
Banners from `osascript` belong to Script Editor in Notification settings. They do not show when that app's
notifications are off or a Focus mode is on, and the script cannot tell that they did not show. The guide lists only
title, subtitle and sound: no input, buttons or actions
(developer.apple.com/library/archive/documentation/LanguagesUtilities/Conceptual/MacAutomationScriptingGuide/DisplayNotifications.html,
read 2026-12-13). It says clicking "Show" on an alert-style notification "opens the app that displayed the
notification". For `osascript` that app is Script Editor, not Trove.

**Conclusion:** a banner cannot carry Enter, cannot open Trove's dialog, and may not show at all. Getting a
clickable banner would need a signed app bundle with its own notification handling. That does not fit one static
pure-Go binary (engineering standards), so it is not proposed.

### Bringing the terminal to the front (tried locally)

macOS terminals export `__CFBundleIdentifier` (here `com.microsoft.VSCode`). `open -b "$__CFBundleIdentifier"`
exited 0, but VS Code was already in front, so this run did not show it switching apps. It activates the whole app,
not a particular window or terminal tab. With several windows open, the user may still have to click the right one.

## 2. Linux (documentation only, not tried)

| Tool | Enter applies? | What the docs say |
|---|---|---|
| `zenity --question --ok-label=Apply --cancel-label="Not now"` | **Probably, not documented** | Exit 0 for OK, 1 for Cancel, 5 for timeout. `--default-cancel` "Give Cancel button focus by default", which implies OK has focus without it. Nothing says Enter activates the focused button or that Esc cancels. Source: zenity(1), zenity 4.0.1, manpages.ubuntu.com/manpages/noble/man1/zenity.1.html (the GNOME help page returned 404) |
| `kdialog --yesno` | **Not documented** | The KDE tutorial (develop.kde.org/docs/administration/kdialog/) does not state the default button, the keys, or the exit codes for `--yesno` |
| `notify-send -A Apply=Apply` | **No** | `-A` "Specifies the actions to display to the user. Implies --wait" and prints the chosen action's name (notify-send(1), libnotify 0.8.9, manpages.debian.org). The freedesktop spec has the default action "usually invoked by clicking the notification", says servers may ignore actions, and never mentions the keyboard (specifications.freedesktop.org/notification/latest/basic-design.html, protocol.html) |

So on Linux the only candidates are zenity first, then kdialog, and both need a check on a real desktop before they
are relied on (rule 8). `notify-send` can be a click target, but it is not an Enter channel.

## 3. Claude Code: can another program run a built-in command in a running session?

**No. Nothing in the documentation lets a separate program run `/compact`, `/clear`, `/model`, `/effort` or
`/rewind` in a running interactive session, or put text into its input box.** Read on 2026-12-13 at code.claude.com:

| Place | What it allows | Why it does not do the job |
|---|---|---|
| Hooks (`/docs/en/hooks`) | Block a prompt, add context, `systemMessage`, `sessionTitle`, `terminalSequence` and similar | No output field runs a command or sets the input. `UserPromptSubmit` "can't replace the prompt; it only injects `additionalContext`". `initialUserMessage` (SessionStart) applies to `-p`, the Agent SDK, VS Code and cloud sessions, not the interactive terminal |
| `claude --resume <id> -p "/compact"` (`/docs/en/headless`, `/docs/en/sessions`) | A separate, non-interactive run | Not the running process. Built-in commands that only work in the terminal interface are not available there. Two writers to one transcript are only warned about. For a background session, "A prompt that starts with `/` or `!` isn't sent" |
| Channels (`/docs/en/channels-reference`) | An MCP server pushes events into a running session | Research preview. A custom server needs `--dangerously-load-development-channels`. Events reach Claude as text, not as commands |
| Cross-session messaging (`/docs/en/cross-session-messaging`) | Messages between sessions on one machine | "a command in the message's text, such as `/compact`, arrives as plain text. Claude Code never executes it." |
| Remote Control (`/docs/en/remote-control`) | A person on claude.ai/code or the Claude app drives the session | Made for people. No local program interface is documented |
| VS Code (`/docs/en/vs-code-settings`) | `vscode://anthropic.claude-code/open?prompt=…`: "The prompt is pre-filled but not submitted automatically." | Only the extension's chat panel, not `claude` running in a terminal |
| JetBrains, settings, Agent SDK | — | No input or command injection into a terminal session. The SDK only drives sessions it owns |
| Mods (`/docs/en/plugins/mods/events`) | Code inside Claude Code that can rewrite text the user submits | Runs inside Claude Code's own process. It is not a way for another program to act on a session, and Trove does not ship a mod |

Some of these pages were read only in part, with long pages partly summarised. One lead is unconfirmed: the
interactive-mode page may put a prompt passed at launch that starts with `/` into the input box for review. It only
concerns a session being started, so it does not change the answer.

## 4. Fallbacks

| Fallback | What the docs or tests say | Use |
|---|---|---|
| Stop hook `systemMessage` | "Warning message shown to the user", but "some events discard them or deliver `systemMessage` somewhere other than the transcript". The Stop section does not say where it shows (`/docs/en/hooks`, read 2026-12-13) | Show a one-line notice in the terminal when a turn ends, **only after a live check** shows it appears there (rule 8). The notice names `trove apply <id>` |
| Status line (`/docs/en/statusline`) | "displays whatever your script prints". Reruns after each assistant message, after `/compact`, and every `refreshInterval` seconds (minimum 1). Output only | A passive marker ("Trove: 1 suggestion, `trove apply`") for users who use Trove's status line. Never the only channel |
| Clipboard | `pbcopy` (macOS), `wl-copy` (Wayland), `xclip -selection clipboard` (X11) all copy standard input. pbcopy wording from ss64.com because Apple's man page was not fetched; wl-copy(1) and xclip(1) from Debian and Ubuntu man pages | Carries a slash command to the terminal; the user pastes it and presses Enter |
| Terminal to front | `open -b "$__CFBundleIdentifier"` on macOS (tried, section 1). Linux has no portable equivalent | After a copy, so the paste lands where it should |
| `trove apply <id>` (and `--json`) | Trove's own command | Always there, whatever the desktop is |

## 5. Proposal

**Channel per platform, first that works:**
1. macOS: `display dialog` through `osascript`, with "Apply" as the default button, "Not now" as the cancel button,
   and `giving up after 60`.
2. Linux with a desktop: `zenity --question`, then `kdialog --yesno`, each used only after a check on a real desktop
   confirms Enter applies and Esc cancels.
3. No desktop (SSH, headless, CI) or no dialog tool: the Stop-hook notice, once checked live, plus `trove apply <id>`;
   otherwise `trove apply` and `trove status` only. Nothing is ever shown in a run nobody watches (`-p`).

**What Enter does:**
- **Settings items** (a setting for the next session, a CLAUDE.md or subagent edit Trove can write itself): Trove
  applies the change through its existing settings writer, which records it in `changes.json` with a backup, so
  `trove undo` reverses it. It takes effect at the next session boundary (rule 5).
- **In-session commands** (`/compact …`, `/clear`, `/model …`, `/effort …`, `/rewind`): Trove copies the ready
  command to the clipboard and brings the terminal app to the front. The dialog says "Copied: paste it into Claude
  Code and press Enter". The user pastes and sends it. Trove never runs it. `/rewind` takes no argument, so the dialog
  says which turn to pick.

So an Enter that lands on the dialog by mistake either does something undoable at the next session or only fills
the clipboard. Neither touches the running session.

**When and how often** (to settle in 5.1):
- Only at a quiet moment: after a turn ends (Stop), never while a tool is running or a prompt is being typed.
- At most one dialog per session per item, a minimum gap between dialogs, and "Not now" twice in a row silences that
  item for the session.
- Off until the user turns it on at setup (it takes focus). Under Autopilot it is listed by name like any other item.

**What it stores:** an item id, its kind and a fixed command template, with no prompt text (rule 7). Anything the
user chose, such as what `/compact` should keep, exists only in the dialog and the clipboard.

## Limits

- The dialog takes focus from the terminal. That is the cost of making Enter mean Apply, and it is why Apply is
  limited to undoable or still-confirmable actions.
- The clipboard copy overwrites what the user had there. The dialog says so.
- Bringing the app to the front is per app on macOS, not per window or tab, and has no portable Linux form.
- No banner or notification-centre path on macOS without a signed app bundle.
- zenity and kdialog key behaviour, and where a Stop `systemMessage` appears, are undocumented until checked live.
- If Claude Code ever documents a way to run built-in commands from outside, this decision should be revisited.
  Channels and cross-session messaging deliver text only today.

## Decisions (owner, 2026-12-13)

1. **A dialog may take focus.** That is accepted, with the safeguards in section 5: Apply only makes an undoable
   change for the next session, or copies a command for the user to send.
2. **In-session commands go to the clipboard by default.** Once the feature is on, Enter on an in-session item copies
   the command and brings the terminal forward, with no separate switch. The dialog says the clipboard is
   overwritten.
3. **The feature is off by default and offered at setup.** The user's yes at setup turns it on. No notification is
   shown before that.
