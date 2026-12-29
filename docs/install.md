# Installing xs

Choose one way, and only one:

- [Homebrew](#homebrew), on Linux or a Mac with Apple silicon
- the [package for Debian and Ubuntu](#debian-and-ubuntu)
- the [archive](install-archive.md), without root, on any Linux or a Mac with Apple silicon
- your [own build](install-archive.md#build-it-from-the-source), also for Intel Macs

To change to another way, remove the first one, then run `xs setup` again: it
tells you if your AI's instructions still name the old page.

`xs` itself never checks for updates or makes network calls.

If you are an AI doing this for someone: the work isn't done when the program is
installed. Go through [Setup](for-your-ai.md#setup) with the person too.

## Homebrew

On Linux (`amd64` and `arm64`) and on Macs with Apple silicon:

```sh
brew install cy130rg/tap/xs
```

The first time, Homebrew asks whether to trust this formula; answer `y`. Then
[set it up](#set-it-up).

Update with `brew upgrade xs`. To remove it, first stop the timer as in
[Remove](#remove), then `brew uninstall xs`.

## Debian and Ubuntu

With `arm64` in place of `amd64` if `dpkg --print-architecture` says so:

```sh
curl -fLO https://github.com/Cy130rg/xs/releases/latest/download/xs_amd64.deb
sudo apt install ./xs_amd64.deb
```

`apt` may end with a notice, "Download is performed unsandboxed as root ...
Permission denied". `xs` is installed all the same: it only means that `apt`'s own
user can't read your home folder.

Then [set it up](#set-it-up).

To check the file before you install it, get `xs-signers`, `SHA256SUMS` and
`SHA256SUMS.sig` and check the download as on the
[archive page](install-archive.md#linux), with the package's name in place of
the archive's.

An update is the same two lines again. To remove it, first stop the timer as in
[Remove](#remove), then `sudo apt remove xs`.

## Set it up

Nothing is collected yet. [The first ten minutes](guide.md#the-first-ten-minutes)
in the guide: keep private folders out, run `xs setup`, tell your AI.

## Remove

Stop the user timer. If `xs setup` never ran, the first line may report that
there is no such timer.

On Linux:

```sh
systemctl --user disable --now xs-collect.timer
rm -f ~/.config/systemd/user/xs-collect.timer ~/.config/systemd/user/xs-collect.service
systemctl --user daemon-reload
```

On a Mac:

```sh
launchctl bootout gui/$(id -u)/xs-collect
rm -f ~/Library/LaunchAgents/xs-collect.plist ~/Library/Logs/xs-collect.log
```

Then remove the program (your settings and data stay untouched). With Homebrew,
run `brew uninstall xs`; with the Debian or Ubuntu package,
`sudo apt remove xs`; with the archive:

```sh
rm -f ~/.local/bin/xs
rm -rf ~/.local/lib/xs
```

If you let `xs setup` tell your AI about `xs`, take that text out of its
instructions file yourself ([the guide](guide.md#the-first-ten-minutes) shows it).

If you also want to erase your settings and saved transcripts:

```sh
rm -rf ~/.config/xs ~/.local/share/xs
```
