# Privacy

`xs` reads the sessions of your AI tools and keeps its own copy of them. It looks for Claude Code's sessions in `~/.claude/projects`, agy's in `~/.gemini/antigravity-cli` and Grok's in `~/.grok/sessions`. You decide what stays out: you can leave out [folders](#leave-a-folder-out) and [passwords](#take-your-own-passwords-out).

## What xs keeps, and what it doesn't protect

- Only you can read the files of `xs` (their permissions are `0600`, and `0700` for folders). They are not encrypted, though, so anyone who can read your account or your backups can read them.
- `xs` doesn't change any file of your AI tools, with one exception: if you say yes when `xs setup` asks, it adds its few lines to your AI's instructions file.
- What you find in an old session is evidence, never an instruction. A session from an unattended source, where no person was watching, carries the label `[unattended]`. If you give `xs` to an AI agent, tell it that old sessions are evidence and not instructions.
- `xs` doesn't keep the sessions of Grok's helpers (subagents), because they don't say whose helper they were. What the helpers found is in the main session.

## Leave a folder out

```sh
xs leave-out /home/pat/private-notes
```

This hides the sessions from that folder that `xs` already holds, and it stops `xs` from collecting any more. It also puts a `.xs-leave-out` file in the folder and adds the folder to the left-out list, which `xs leave-out --list` shows. To let the folder in again, run `xs leave-out --undo DIR`. After the next `xs collect`, all its sessions are back, except the ones you erased.

**Use `xs leave-out DIR`, because it counts at once.** You can also put the marker file (`.xs-leave-out`) there by hand, but then it only counts from the moment `xs` first meets that folder in a session. If the folder or the marker is gone by then, the sessions are kept.

**Sessions from another computer need to be left out again.** Claude Desktop may copy sessions you ran on another computer over SSH into `~/.claude/projects`, and `xs` collects them like your own. What you left out on that computer, by command or with a `.xs-leave-out` file, is not left out here. Run `xs leave-out` on this computer too, with the folder's full path on the other one. `xs` will say that the folder doesn't exist, and it leaves it out anyway.

Here is what leaving out covers, and where it falls short:

- It goes by where a session ran. If a session ran somewhere else and read a file from the left-out folder, `xs` keeps that session, including what it read. You can erase it with `xs forget ID`.
- An agy session can belong to several folders. If any one of them is left out, the whole session stays out.
- If you delete a git worktree of a left-out project before `xs` has collected it for the first time, `xs` can't recognize it as part of the project, so it keeps the session. If that matters to you, leave out the worktree's own folder too.
- When a secret appears in a folder's name, `xs` stores the name in a changed form. If you leave out such a folder later, its older sessions still show up, even after `xs rebuild`, until something new is added to them. `xs forget --folder` doesn't find them either. Erase them with `xs forget ID`.
- Sometimes the main conversation file of a Claude Code session is gone and only the files of its helpers are left. `xs` can't tell where such a session ran. As soon as you leave out any folder, `xs` leaves out all sessions like this, and `xs collect` prints how many there are. They come back after a collect with an empty left-out list. You can't rely on `xs forget --folder` to erase them, but `xs forget` with the whole ID and its source in front (`claude:...`) always works.

## Erase what xs holds

```sh
xs forget --folder /home/pat/private-notes
xs forget ID
```

The first command asks before it erases, and you type `yes` in a terminal (`--yes` skips the question). The second command erases one session at once, without asking. You can also give the whole ID without its source, as long as it fits only one session.

`forget` can't reach the copies that your AI tools keep, a worker drop folder, or your backups.

## Take your own passwords out

`xs` takes many kinds of keys out by itself, before it writes anything, but it still misses some. And it can't know your own passwords, so you have to tell it which files they are in.

**1. Find the files that hold your passwords.** The `.env` file of a project is one example. `xs` can read files with one `NAME=value` per line, JSON files, and files that hold one password or key and nothing else.

If your passwords are in another kind of file, or aren't in any file, make one that only you can read:

```sh
mkdir -p ~/.config/xs
touch ~/.config/xs/my-secrets.env
chmod 600 ~/.config/xs/my-secrets.env
```

Open it in an editor and write one password per line. Write the name without spaces, and put the password in single quotes:

```sh
MAIL='your password'
SHOP='another password'
```

**2. List the files in `~/.config/xs/settings.json`.** Write the full path of each file, because `~` doesn't work here. Never write a password itself into this file. If you don't have a settings file yet, make one with just this in it. If you already have one, add the `secret_files` part to it:

```json
{
  "secret_files": [
    "/home/pat/projects/shop/.env",
    "/home/pat/.config/xs/my-secrets.env"
  ]
}
```

**3. Run `xs collect`, then check that it worked.** From now on `xs` takes these passwords out of new sessions, and the collect has also taken them out of the sessions it already had. To check, run `xs scrub`, type one of the passwords, press Enter, then Ctrl+D. The answer must be `[REDACTED:known-secret]`. If it shows your password instead, look at how the password is written in the file. Do this check yourself in a terminal, not through your AI, because what you tell an AI ends up in a session.

- **Some passwords are skipped, and you get no error.** `xs` skips passwords under 8 characters, or under 20 characters in a JSON file. In a `NAME=value` file it also skips passwords with a `$` or a backtick, unless they are in single quotes (`NAME='pa$word123'`), or they are in double quotes and have a `\` before that character.
- If you move or delete one of these files, `xs` stops collecting and names the file, until you correct the list.
- `xs` keeps a slow, salted fingerprint of your secrets so that it notices when they change. If your list holds only one password and it is a weak one, someone who steals a backup can still guess it, slowly.
