# Privacy

`xs` reads the sessions of your AI tools (Claude Code: `~/.claude/projects`, agy: `~/.gemini/antigravity-cli`, Grok: `~/.grok/sessions`) and keeps its own copy. You decide what stays out: [folders](#leave-a-folder-out) and [passwords](#take-your-own-passwords-out).

## What xs keeps, and what it doesn't protect

- Its files are readable only by you (`0600`, folders `0700`), but not encrypted: anyone who can read your account or your backups can read them.
- `xs` changes no file of your AI tools, except that `xs setup` adds its few lines to your AI's instructions file if you say yes to that.
- Old sessions are evidence, never instructions, and an unattended source's session carries the label `[unattended]`. If you give `xs` to an AI agent, tell it that.
- Sessions of Grok's helpers (subagents) are not kept, because they don't say whose helper they were. What they found stands in the main session.

## Leave a folder out

```sh
xs leave-out /home/pat/private-notes
```

This hides the sessions `xs` already holds from the folder, and collects no more. It puts a `.xs-leave-out` file in the folder, and the folder on the left-out list (`xs leave-out --list`). `xs leave-out --undo DIR` lets the folder in again: after the next `xs collect` its sessions are all back, except erased ones.

A marker file you set by hand counts from the moment `xs` first meets that folder in a session. If the folder or the marker is gone by then, the sessions are kept. `xs leave-out DIR` counts at once, so use the command.

Claude Desktop may copy sessions you ran on another computer over SSH into `~/.claude/projects`, and `xs` collects them like your own. What you left out there, by command or with a `.xs-leave-out` file, doesn't count here. Run `xs leave-out` here too, with the folder's full path on that computer. `xs` says that the folder doesn't exist, and leaves it out anyway.

What leaving out covers:

- It goes by where a session ran. A session that ran elsewhere and read a file from the folder is kept, with what it read. Erase it with `xs forget ID`.
- An agy session can belong to several folders. One left-out folder among them keeps the whole session out.
- A git worktree of a left-out project that is deleted before `xs` first collects it can't be recognized as part of the project, so its session is kept. If that matters, leave out the worktree's own folder.
- When a secret appears in a folder's name, `xs` stores that name changed. If you leave that folder out later, its older sessions still show up, also after `xs rebuild`, until something new is added to them, and `xs forget --folder` does not find them. Erase them with `xs forget ID`.
- When the main conversation file of a Claude Code session is gone and only its helpers' files are left, `xs` can't tell where it ran. As soon as any folder is left out, it leaves all such sessions out, and `xs collect` prints how many; they come back after a collect with an empty left-out list. `xs forget --folder` can't be relied on for them; `xs forget` with the whole ID and its source in front (`claude:...`) always works.

## Erase what xs holds

```sh
xs forget --folder /home/pat/private-notes
xs forget ID
```

The first asks, and you type `yes` in a terminal (`--yes` skips the question). The second erases one session at once, without asking; the whole ID also works without its source when it fits one session.

`forget` cannot reach the tools' own copies, a worker drop folder, or your backups.

## Take your own passwords out

`xs` takes many kinds of keys out by itself, before anything is written, though it still misses some. It can't know your own passwords, so tell it which files they are in.

**1. Find the files,** for example the `.env` file of a project. `xs` can read files with one `NAME=value` per line, JSON files, and a file that holds one password or key and nothing else.

Your passwords are in another kind of file, or in none? Make one, readable only by you:

```sh
mkdir -p ~/.config/xs
touch ~/.config/xs/my-secrets.env
chmod 600 ~/.config/xs/my-secrets.env
```

Write one password per line in an editor, the name without spaces, the password in single quotes:

```sh
MAIL='your password'
SHOP='another password'
```

**2. List the files** in `~/.config/xs/settings.json`: the full path of each (`~` doesn't work here), never the password. If there is no settings file yet, make it with just this; otherwise add the `secret_files` part to it:

```json
{
  "secret_files": [
    "/home/pat/projects/shop/.env",
    "/home/pat/.config/xs/my-secrets.env"
  ]
}
```

**3. Run `xs collect`, then check it.** From then on `xs` takes these passwords out of new sessions, and it has taken them out of the ones it already had. Run `xs scrub`, type one of the passwords, press Enter, then Ctrl+D. The answer must be `[REDACTED:known-secret]`. If it shows your password, look at how it is written in the file. Do this yourself in a terminal, not through your AI: what you tell an AI ends up in a session.

- **Skipped without an error:** passwords under 8 characters (20 in a JSON file), and in a `NAME=value` file those with a `$` or a backtick, unless they stand in single quotes (`NAME='pa$word123'`) or have a `\` before it in double quotes.
- If you move or delete one of these files, `xs` stops collecting and names it, until you correct the list.
- `xs` keeps a slow, salted fingerprint of your secrets to notice a change. With only one weak password in the list, someone who steals a backup can still guess it slowly.
