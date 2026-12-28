# xs

**A searchable, self-compressing archive of your AI coding sessions.**

It remembers what you and your AI did, whichever AI you use next: Claude Code, agy or Grok.

## Install

For Linux, and for Macs with Apple silicon.

Homebrew:

```sh
brew install cy130rg/tap/xs && xs setup
```

The first time, Homebrew asks whether to trust this formula; answer `y`.

Debian and Ubuntu:

```sh
curl -fLO https://github.com/Cy130rg/xs/releases/latest/download/xs_amd64.deb
sudo apt install ./xs_amd64.deb && xs setup
```

`xs setup` asks before it changes anything. [Install details, arm64, updates, removing](docs/install.md), or [install from the archive or the source](docs/install-archive.md).

![Three questions about past work, each answered by one xs search in a terminal.](docs/xs.gif)

## Use

Just ask your AI about something you did before. Or search yourself:

```sh
xs login bug          in the folder you're in
xs -A login bug       in all folders
xs show ID:SEQ        read a hit
```

It collects your sessions every 15 minutes, keeps them compressed on your own computer, and finds anything in them in about a tenth of a second. It never uses the network.

Known kinds of passwords and keys are taken out before anything is saved, but some can get through, and the archive isn't encrypted: [privacy](docs/privacy.md).

## More

- [Using xs, and what to do when something is wrong](docs/guide.md)
- [The page for your AI](docs/for-your-ai.md)
- [Settings and all flags](docs/settings.md)
- [Keeping secrets out](docs/secrets.md)
- [Adding another AI tool](docs/worker-format.md)
- [How it works](docs/ARCHITECTURE.md) and [contributing](CONTRIBUTING.md)
- [Porting it to another system](CONTRIBUTING.md#porting-it-to-another-system)

All our tools: [cy130rg.com](https://cy130rg.com). Bugs and questions: [issues](https://github.com/Cy130rg/xs/issues). Security problems: [report privately](https://github.com/Cy130rg/xs/security/advisories/new).

[Apache 2.0](LICENSE). Copyright 2026 Carson Day.

The libraries built into xs: [THIRD_PARTY_LICENSES](THIRD_PARTY_LICENSES).
