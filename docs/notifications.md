# Press-Enter suggestions

Some changes only you can make: `/compact`, `/clear`, `/model`, `/effort` or `/rewind` in a running Claude Code
session, or a settings change you have to approve. Trove can offer one of them when you pause after a turn: Enter
applies it, Esc means "not now". The design and what it relies on are in
[decisions/press-enter-notifications.md](decisions/press-enter-notifications.md) (decided 2026-12-13).

Every suggestion asks: no kind is ever applied without Enter, even one you always accept (owner decision,
2026-12-13). Suggestions are **off by default**. `trove setup` offers them, or set:

```toml
[notifications]
suggestions = true     # offer suggestions at task breaks (default false)
desktop = true         # let them use a desktop dialog; also shows a receipt when a session ends (default false)
break_seconds = 20     # how long you must pause after a turn before it counts as a break (5 to 600)
```

## The items

Each is a technique in docs/techniques.md, found by a hook from metadata only and queued for the next break. A kind's
"Don't ask again" turns just that kind off; its name is what `trove notify reset <kind>` takes.

| Kind | Technique | Queued when | Enter | Saving shown |
|---|---|---|---|---|
| `compact_now` | C24 | A turn ends with the context over 60% full (the transcript's usage, measured) and the cache warm (the status line's `prompt_cache.warm` when it is newer, else the time since the last request against the cache lifetime). Dropped when the cache expires, or at the next turn end that no longer qualifies | Copies `/compact keep <task> and the decisions made[, and the names of the failing tests]`. The task words come from the latest prompt's label (fix, refactor, explore, question, else "the current task"); the failing tests from the latest allowlisted test command's exit code. Never from the conversation's text | Estimated: the last request's size, less the first request's (system prompt, tools, memory files) and 10k for the summary. Not offered under 20k |
| `clear_instead` | C25 | A session is resumed, Claude Code says the cache likely expired, and the context is at least the cold-resume guard's size (150k by default). Not while the cold-resume guard (B21) is on for the session: it tells you at the first prompt. Dropped at the first prompt | Copies `/clear` | Estimated: the tokens the next prompt would rewrite, and Claude Code's own dollar estimate when it gives one |
| `rewind_hint` | C23 | `hook_repeat_failure` (C19), on or in shadow, sees the same command fail the same way 3 times in a row. Nothing while C19 is off. Dropped after 30 minutes | A notice: Enter dismisses it. Trove cannot choose the turn to rewind to | None: what a rewind saves cannot be known (rule 9) |
| `switch_model_effort` | C26 | A turn ends after 3 prompts labelled `confirm`, `run_tests` or `question` | With an API key on an Opus model: copies `/model sonnet` (T3: never on a subscription). Otherwise copies `/effort low`, unless effort is already low in your settings or `CLAUDE_CODE_EFFORT_LEVEL` is set (it outranks `/effort`) | None (rule 9). The notice states the cache rebuild cost, estimated: a model switch always rebuilds it; an effort change keeps it on Opus 5.5, Sonnet 5.5, Haiku 5.5 and Fable 5.1 or later with an API key or subscription. `/model <name>` also becomes your default for new sessions |
| `background_off` | C34 | A turn ends with the status line reporting 80% of the 5-hour limit or 90% of the weekly limit used (measured). Once per session | Applies the `background_off` fix: prompt suggestions and session recap off in your user settings, for the next session. `trove undo` reverses it | None: Trove does not see how many background requests Claude Code sent |
| `shrink_claude_md` | C27 | A turn ends and the project's `CLAUDE.md`, `.claude/CLAUDE.md` or `AGENTS.md` is over 2,000 tokens (estimated) and the `context_tidy` fix has something to remove. Once per session | Applies the `context_tidy` fix (see [fixer.md](fixer.md)): deletions by rules, no model call. The notice names `trove fix <id>`, which shows the diff first. `trove undo` reverses it | Estimated: the tokens removed from every request |

The model or effort item is about the next prompts, which Trove cannot see before they are typed, so it reads the
recent ones. The thresholds are placeholders, not set by a benchmark.

## When one is shown

Only at a **task break**:
- a turn ends (Claude Code's `Stop` hook) and no prompt comes for `break_seconds`; or
- a session is resumed and no prompt comes for `break_seconds`.

The hook only starts a small background process (`trove notify wait`) and returns at once, so Claude Code is never
held up. If you type a prompt during the wait, nothing is shown.

Limits:
- **At most one suggestion per break**, the oldest queued first.
- **Not now** (Esc, the "Not now" button, or a dialog left alone for 60 seconds) quiets that kind for 30 minutes. The
  suggestion stays queued.
- **Don't ask again** turns that kind off and drops what was queued for it. `trove notify reset [kind]` turns it back on.
- A queued suggestion expires after a day.

## What Enter does

| Kind of item | Enter | Undo |
|---|---|---|
| Settings change | Trove applies the `trove fix` change it names. If an agent session is active, it is queued and applied with `trove fix --apply-queued`, as `trove fix` does. It takes effect in your next session | `trove undo <fix id>` restores the file byte for byte |
| Command in your session (`/compact …`, `/clear`, `/model …`, `/effort …`) | Trove copies the command to your clipboard, replacing what was there, and brings your terminal forward. You paste it into Claude Code and send it | Nothing to undo: Trove never runs it |

Trove never types into your terminal or runs a command in your session. Claude Code documents no way for another
program to do that (the decision record, section 3). Each suggestion says what it would save, labelled measured or
estimated, when there is a figure.

## Channels

| Where | Channel |
|---|---|
| macOS with a desktop, `desktop = true` | A dialog (`osascript` `display dialog`): **Enter** applies, **Esc** is not now. It takes focus while open. Tried on macOS 26.6.2 on 2026-12-13 |
| Linux with a display, `desktop = true` | `zenity --question`, or `kdialog --yesno` (no "Don't ask again" button there). Their keys are not documented, so a dialog is used only after `trove notify test` saw Enter apply on that machine |
| No desktop, `desktop = false`, an SSH session, or Windows | One line when a turn ends (the `Stop` hook's `systemMessage`) naming `trove apply <id>`. Shown once per suggestion every 30 minutes at most |

Where Claude Code shows a `Stop` hook's `systemMessage` is not documented (code.claude.com/docs/en/hooks, read
2026-12-13). If the line does not appear in your terminal, `trove notify list` and `trove apply <id>` always work.

Clipboard programs: `pbcopy` on macOS, `wl-copy` on Wayland, `xclip -selection clipboard` on X11. Bringing the
terminal forward uses `open -b` with the bundle id your terminal exports (`__CFBundleIdentifier`), on macOS only. It
activates the app, not a particular window or tab.

## Commands

All of them support `--json`.

| Command | What it does |
|---|---|
| `trove notify list` | The queued suggestions, with their ids, savings and commands, and what was decided per kind |
| `trove apply <id>` | What Enter does, from the command line. `--project <folder>` for a settings change about another project |
| `trove notify test` | Shows a sample dialog. Pressing Enter copies `/help` and records that this machine's dialog works (needed on Linux) |
| `trove notify reset [kind]` | Turns a kind you silenced back on (every kind with no argument) |

## What is stored

In `notify/` in the data directory, mode 0600:
- `state.json`: the queued suggestions, and per kind the times shown, the answers and any snooze. Suggestions are
  built by Trove from fixed words, numbers and command templates. A check refuses free text, a multi-line or
  non-slash command, and a fix id that is not one. No prompt text, code, paths or tool output (PRINCIPLES.md rule 7).
- `prompt/<hashed session key>`: an empty file whose time is the session's last prompt, so a waiting break knows
  you went on typing. Removed after a day.

The items also keep, in the session's hook journal: whether the latest allowlisted test command failed (one bit), and
that the CLAUDE.md and background items were checked this session. The recent prompt labels they read are the ones the
journal already holds.

The session's folder goes to the background process as an argument, so a settings change is planned for that
project. It is not stored.

## Manual checks still to run

1. **Stop line:** with `suggestions = true` and `desktop = false`, queue a sample and end a turn. Check where
   Claude Code shows the line. Record the version and what you saw here.
2. **Linux dialogs:** on a GNOME and a KDE desktop, run `trove notify test`, press Enter, and check it reports
   "Enter applied". Then press Esc in a second run and check the answer is `snooze`.
3. **Focus while typing:** with a dialog due, start typing in the terminal just as it appears. The dialog may catch
   an Enter. That only copies a command or applies an undoable change, but record how often it happens.
