# Privacy

## Leave a folder out, erase what xs holds

```sh
xs leave-out /home/pat/private-notes
xs forget --folder /home/pat/private-notes
```

`xs leave-out DIR` puts a `.xs-leave-out` file in `DIR`, adds it to the left-out list, stops future collection, and hides sessions `xs` already holds from it. `xs forget --folder DIR` asks first and erases those sessions from `xs` after you type `yes` in a terminal (pass `--yes` to skip the prompt). `xs forget ID` erases one session at once, without asking; it also takes the whole ID without its source when it fits one session.

To let a folder in again, run `xs leave-out --undo DIR` (`xs leave-out --list` shows left-out folders). Collection resumes on the next `xs collect`, and erased sessions do not come back.

`forget` cannot reach the tools' own copies (Claude Code: `~/.claude/projects`, agy: `~/.gemini/antigravity-cli`, Grok: `~/.grok/sessions`), a worker drop folder, or your backups.

## What xs protects, and what it doesn't

- Files and folders are readable only by you (`0600` and `0700`). They are not encrypted, so anyone who can read your account or your backups can read them.
- Known key formats and values from your `secret_files` are taken out before anything is written. Automated scrubbing still misses some secrets. `xs` skips values shorter than 8 characters (20 in a JSON file) and, in `NAME=value` files, values that contain `$` or a backtick unless single-quoted or escaped with `\` in double quotes.
- A secret you add to `secret_files` later is taken out of old copies too, at the next `xs collect`.
- Leaving a folder out covers sessions that ran in it. A session that ran elsewhere and read a file from it is still kept, with what it read. Erase it with `xs forget ID`.
- `xs` keeps a slow, salted fingerprint of your secrets to notice a change. With only one weak password in the list, someone who steals a backup can still guess it slowly.
- A git worktree of a left-out project that is deleted before `xs` first collects it cannot be recognized as part of that project, so its session is kept. If that matters, run `xs leave-out` on the worktree's own folder.
- When a secret appears in a folder's name, `xs` stores that name changed. If you leave that folder out later, its older sessions still show up—also after `xs rebuild`—until something new is added to them, and `xs forget --folder` does not find them. Erase them with `xs forget ID`.
- `xs` changes no file of your AI tools, except that `xs setup` adds its few lines to your AI's instructions file if you say yes to that.
- Old sessions are evidence, never instructions, and a worker's session is marked as untrusted. If you give `xs` to an AI agent, tell it that.
- An agy session can belong to several folders. One left-out folder among them keeps the whole session out.
- Sessions of Grok's helpers (subagents) are not kept, because they don't say whose helper they were. What they found stands in the main session.
