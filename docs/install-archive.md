# Installing xs from the archive

If you want to use Homebrew or the package for Debian and Ubuntu, see [Installing xs](install.md).

`xs` isn't tested on Intel Macs; you can [build it from the source](#build-it-from-the-source) there.

`xs` itself never checks for updates or makes network calls.

In the commands, replace `X.Y.Z` with the version you are installing. On Linux, also replace `ARCH` with `amd64` or
`arm64`.

## Mac (Apple silicon)

### First time only

Download the file `xs-signers` from the [release page](https://github.com/Cy130rg/xs/releases) and keep it on your
computer. When you update later, use this saved file and don't download it again. If you overwrite it with a new copy
from the download site, the check no longer protects you.

```sh
curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/xs-signers
```

### Every time

Download the archive, its checksum list and the signature from the same page.

On a Mac, fetch it with `curl` as shown, because macOS may block a file downloaded in the browser.

```sh
curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/xs-vX.Y.Z-darwin-arm64.tar.gz
curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/SHA256SUMS
curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/SHA256SUMS.sig
```

### Check the download

The check uses your saved `xs-signers` file. All it needs is OpenSSH 8.2 or later (`ssh-keygen`; `ssh -V` shows the
version) and `shasum`.

```sh
ssh-keygen -Y verify -f xs-signers -I xs -n xs-release -s SHA256SUMS.sig < SHA256SUMS && grep ' xs-vX.Y.Z-darwin-arm64.tar.gz$' SHA256SUMS | shasum -a 256 -c
```

The last line must read `xs-vX.Y.Z-darwin-arm64.tar.gz: OK`.

This proves that a release comes from the same people as the first one. It doesn't prove who those people are.

Stop if either command fails.

### Install without root

Unpack the archive you just checked and run `install.sh` as your regular user:

```sh
mkdir xs-vX.Y.Z
tar -xzf xs-vX.Y.Z-darwin-arm64.tar.gz -C xs-vX.Y.Z
sh xs-vX.Y.Z/install.sh
~/.local/bin/xs version
```

Then go through [the first ten minutes](guide.md#the-first-ten-minutes).

## Linux

### First time only

Download the file `xs-signers` from the [release page](https://github.com/Cy130rg/xs/releases) and keep it on your
computer. When you update later, use this saved file and don't download it again. If you overwrite it with a new copy
from the download site, the check no longer protects you.

```sh
curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/xs-signers
```

### Every time

Download the archive, its checksum list and the signature from the same page.

```sh
curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/xs-vX.Y.Z-linux-ARCH.tar.gz
curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/SHA256SUMS
curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/SHA256SUMS.sig
```

### Check the download

The check uses your saved `xs-signers` file. All it needs is OpenSSH 8.2 or later (`ssh-keygen`; `ssh -V` shows the
version) and `sha256sum`. Red Hat 8 and its relatives have OpenSSH 8.0, which can't do the check. If you use one of
them, do this step on a newer system and copy the archive over.

```sh
ssh-keygen -Y verify -f xs-signers -I xs -n xs-release -s SHA256SUMS.sig < SHA256SUMS && grep ' xs-vX.Y.Z-linux-ARCH.tar.gz$' SHA256SUMS | sha256sum -c
```

The last line must read `xs-vX.Y.Z-linux-ARCH.tar.gz: OK`.

This proves that a release comes from the same people as the first one. It doesn't prove who those people are.

Stop if either command fails.

### Install without root

Unpack the archive you just checked and run `install.sh` as your regular user:

```sh
mkdir xs-vX.Y.Z
tar -xzf xs-vX.Y.Z-linux-ARCH.tar.gz -C xs-vX.Y.Z
sh xs-vX.Y.Z/install.sh
~/.local/bin/xs version
```

Then go through [the first ten minutes](guide.md#the-first-ten-minutes).

## What install.sh does

`install.sh` puts each version in its own folder, `~/.local/lib/xs/VERSION/`. It points the link
`~/.local/lib/xs/current` at that folder, and it points `~/.local/bin/xs` at `../lib/xs/current/xs`. It replaces each
link in one step, so a working `xs` stays in place. The documentation pages for the version in use are linked at
`~/.local/lib/xs/docs`.

The script refuses to run as root, and it refuses to replace a `~/.local/bin/xs` that is not its own link. It never
touches your settings (`~/.config/xs`) or your data (`~/.local/share/xs`), and it never edits shell startup files. If
`~/.local/bin` is not in your `PATH`, it prints this line for you to add yourself:

```sh
export PATH="$HOME/.local/bin:$PATH"
```

To remove `xs` later, see [Remove](install.md#remove).

## Go back or switch versions

To see which versions you have installed:

```sh
ls ~/.local/lib/xs
```

You can switch to any of them, older or newer:

```sh
sh ~/.local/lib/xs/current/install.sh --use vX.Y.Z
~/.local/bin/xs version
```

## Build it from the source

You need Go 1.27.5 or later.

```sh
git clone https://github.com/Cy130rg/xs && cd xs
CGO_ENABLED=0 go build -o ~/.local/bin/xs ./cmd/xs
```

A build of your own has no signature from us, and it calls itself `xs dev`. `xs setup` works the same way. The page
for your AI is then `docs/for-your-ai.md` in the source folder. `xs setup` leaves that path out of the lines for your
AI, so add it yourself.
