# xs

**A searchable, self-compressing archive of your AI coding sessions.**

It remembers what you and your AI did, whichever AI you use next: Claude Code, agy or Grok.

## Install

For Linux, and for Macs with Apple silicon.

With Homebrew:

```sh
brew install cy130rg/tap/xs
```

The first time, Homebrew asks whether you trust this formula. Answer `y`.

On Debian and Ubuntu:

```sh
curl -fLO https://github.com/Cy130rg/xs/releases/latest/download/xs_amd64.deb
sudo apt install ./xs_amd64.deb
```

[You can also install without root, or build from the source](docs/install-archive.md).

If some of your folders have sessions that should stay private, run this for each of them first:

```sh
xs leave-out FOLDER
```

Then set it up:

```sh
xs setup
```

It shows what it will do and asks before it changes anything. Pressing Enter means yes, so read before you press it. At the end it asks whether to tell your AI about `xs`. **Say yes, or your AI won't know that it can search.** It adds a few lines to your AI's instructions file, such as `~/.claude/CLAUDE.md`.

If you said no, run `xs setup` again, or [add the lines yourself](docs/install.md#tell-your-ai-about-xs).

![Three questions about past work, each answered by one xs search in a terminal.](docs/xs.gif)

## Use

Just ask your AI about something you did before. You can also search yourself:

```sh
xs login bug          in the folder you're in
xs -A login bug       in all folders
xs show ID:SEQ        read a hit
```

`xs` collects your sessions every 15 minutes and keeps them compressed on your own computer. It finds anything in them in about a tenth of a second, and it never uses the network.

**It's easy on your agent's context.** You can start a fresh session instead of dragging a long one along. Looking up something from an old session added about 8,000 tokens, while the old sessions themselves had grown by about 170,000. These numbers are typical of ten questions, measured with Claude Code on one desktop PC.

`xs` takes out known kinds of passwords and keys before it saves anything, but some can get through, and the archive isn't encrypted. The [privacy page](docs/privacy.md) has the details.

## More

**Curious what you can build with an AI?** Our [AI Guides](https://github.com/Cy130rg/guides) show things we've built, such as a dashboard for your computer. Point your AI at one, and it builds yours.

- [Using xs, and what to do when something is wrong](docs/guide.md)
- [Installing on arm64, updating and removing](docs/install.md)
- [The page for your AI](docs/for-your-ai.md)

To read how it works, to contribute, or to port it to another system, start [on GitHub](https://github.com/Cy130rg/xs/blob/main/CONTRIBUTING.md).

All our tools are on [cy130rg.com](https://cy130rg.com). If you have a question, ask it in the [xs Q&A](https://github.com/orgs/Cy130rg/discussions/categories/q-a-xs). Report bugs under [issues](https://github.com/Cy130rg/xs/issues). If you find a security problem, [report it privately](https://github.com/Cy130rg/xs/security/advisories/new).

[Apache 2.0](LICENSE). Copyright 2026 Carson Day.

The libraries built into xs are listed in [THIRD_PARTY_LICENSES](THIRD_PARTY_LICENSES).
