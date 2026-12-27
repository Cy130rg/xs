# Take your own passwords out

`xs` finds many kinds of keys by itself. It can't know your own passwords, so tell it which files they are in.

**1. Find the files.** Any file where you keep passwords or tokens for your work, for example the `.env` file of a project. `xs` can read:

- files with one `NAME=value` per line
- JSON files
- a file that holds one password or key and nothing else

Your passwords are in another kind of file, or in none? Make one, readable only by you:

```sh
mkdir -p ~/.config/xs
touch ~/.config/xs/my-secrets.env
chmod 600 ~/.config/xs/my-secrets.env
```

Open it in an editor and write one password per line. The name is one word without spaces, and the password stands in single quotes:

```sh
MAIL='your password'
SHOP='another password'
```

**2. List the files** in `~/.config/xs/settings.json`. Write the path of the file, never the password. If the settings file doesn't exist yet, make it with just this:

```json
{
  "secret_files": [
    "/home/pat/projects/shop/.env",
    "/home/pat/.config/xs/my-secrets.env"
  ]
}
```

Write each path in full; `~` doesn't work here. If you already have a settings file, add only the `secret_files` part to it.

**3. Run `xs collect`, then check it.** Run `xs scrub`, type one of the passwords, press Enter, then Ctrl+D. The answer must be `[REDACTED:known-secret]`. If it shows your password, `xs` doesn't know it: look at how it is written in the file. Do this yourself in a terminal, not through your AI: what you tell an AI ends up in a session.

From then on these passwords are taken out of new sessions, and `xs collect` has taken them out of the ones `xs` already had.

If you move or delete one of these files, `xs` stops collecting and names it, until you correct the list.

Two kinds of passwords are skipped without an error: short ones (under 8 characters, or under 20 in a JSON file), and those with a `$` or a backtick in a `NAME=value` file, unless they stand in single quotes: `NAME='pa$word123'`. [What else xs can't catch](privacy.md#what-xs-protects-and-what-it-doesnt)
