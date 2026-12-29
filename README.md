# xs

**A searchable, self-compressing archive of your AI coding sessions.**

It remembers what you and your AI did, whichever AI you use next: Claude Code, agy or Grok.

## Install

For Linux, and for Macs with Apple silicon.

Homebrew:

```sh
brew install cy130rg/tap/xs
```

The first time, Homebrew asks whether to trust this formula; answer `y`.

Debian and Ubuntu:

```sh
curl -fLO https://github.com/Cy130rg/xs/releases/latest/download/xs_amd64.deb
sudo apt install ./xs_amd64.deb
```

[Without root, or from the source](docs/install-archive.md)

Then, for each folder whose sessions should stay private:

```sh
xs leave-out FOLDER
```

And set it up:

```sh
xs setup
```

It asks before it changes anything. At the end it offers to tell your AI about `xs`; say yes.

![Three questions about past work, each answered by one xs search in a terminal.](docs/xs.gif)

## Use

Just ask your AI about something you did before. Or search yourself:

```sh
xs login bug          in the folder you're in
xs -A login bug       in all folders
xs show ID:SEQ        read a hit
```

It collects your sessions every 15 minutes, keeps them compressed on your own computer, and finds anything in them in about a tenth of a second. It never uses the network.

**Easy on your agent's context.** Start a fresh session instead of dragging a long one along. Looking up something from an old session added about 8,000 tokens; the old sessions themselves had grown by about 170,000 (typical of ten questions, measured with Claude Code on one desktop PC).

Known kinds of passwords and keys are taken out before anything is saved, but some can get through, and the archive isn't encrypted: [privacy](docs/privacy.md).

## More

- [Using xs, and what to do when something is wrong](docs/guide.md)
- [Installing: arm64, updates, removing](docs/install.md)
- [The page for your AI](docs/for-your-ai.md)

How it works, contributing, porting it to another system: [on GitHub](https://github.com/Cy130rg/xs/blob/main/CONTRIBUTING.md).

All our tools: [cy130rg.com](https://cy130rg.com). Bugs and questions: [issues](https://github.com/Cy130rg/xs/issues). Security problems: [report privately](https://github.com/Cy130rg/xs/security/advisories/new).

[Apache 2.0](LICENSE). Copyright 2026 Carson Day.

The libraries built into xs: [THIRD_PARTY_LICENSES](THIRD_PARTY_LICENSES).
