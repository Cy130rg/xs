# Installing xs from the archive

For Homebrew or the package for Debian and Ubuntu, see [Installing xs](install.md).

`xs` isn't tested on Intel Macs; you can [build it from the source](#build-it-from-the-source) there.

`xs` itself never checks for updates or makes network calls.

In the commands, replace `X.Y.Z` with the version you are installing, and on
Linux replace `ARCH` with `amd64` or `arm64`.

## Mac (Apple silicon)

### First time only

Download the file `xs-signers` from the [release page](https://github.com/Cy130rg/xs/releases)
and keep it saved on your computer. On later updates, reuse this saved file instead of downloading it
again (overwriting it from the download site would undo the check).

```sh
curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/xs-signers
```

### Every time

Download the archive, its checksum list, and the signature from
the same page.

On a Mac, fetch it with `curl` as shown, because macOS may block a file downloaded in the browser.

```sh
curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/xs-vX.Y.Z-darwin-arm64.tar.gz
curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/SHA256SUMS
curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/SHA256SUMS.sig
```

### Check the download

Checking uses your saved `xs-signers` file and requires only OpenSSH
8.1 or later (`ssh-keygen`; `ssh -V` shows the version) and `shasum`.

```sh
ssh-keygen -Y verify -f xs-signers -I xs -n xs-release -s SHA256SUMS.sig < SHA256SUMS && grep ' xs-vX.Y.Z-darwin-arm64.tar.gz$' SHA256SUMS | shasum -a 256 -c
```

The last line must read `xs-vX.Y.Z-darwin-arm64.tar.gz: OK`.

This proves that a release comes from the same people as the first one, not who
they are.

Stop if either command fails.

### Install without root

Unpack the verified archive and run `install.sh` as your regular user:

```sh
mkdir xs-vX.Y.Z
tar -xzf xs-vX.Y.Z-darwin-arm64.tar.gz -C xs-vX.Y.Z
sh xs-vX.Y.Z/install.sh
~/.local/bin/xs version
```

Then go through [Set it up, and tell your AI](install.md#set-it-up-and-tell-your-ai).

## Linux

### First time only

Download the file `xs-signers` from the [release page](https://github.com/Cy130rg/xs/releases)
and keep it saved on your computer. On later updates, reuse this saved file instead of downloading it
again (overwriting it from the download site would undo the check).

```sh
curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/xs-signers
```

### Every time

Download the archive, its checksum list, and the signature from
the same page.

```sh
curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/xs-vX.Y.Z-linux-ARCH.tar.gz
curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/SHA256SUMS
curl -LO https://github.com/Cy130rg/xs/releases/download/vX.Y.Z/SHA256SUMS.sig
```

### Check the download

Checking uses your saved `xs-signers` file and requires only OpenSSH
8.1 or later (`ssh-keygen`; `ssh -V` shows the version) and `sha256sum`. Red Hat 8
and its relatives have 8.0, which can't check it: do this step on a newer system
and copy the archive over.

```sh
ssh-keygen -Y verify -f xs-signers -I xs -n xs-release -s SHA256SUMS.sig < SHA256SUMS && grep ' xs-vX.Y.Z-linux-ARCH.tar.gz$' SHA256SUMS | sha256sum -c
```

The last line must read `xs-vX.Y.Z-linux-ARCH.tar.gz: OK`.

This proves that a release comes from the same people as the first one, not who
they are.

Stop if either command fails.

### Install without root

Unpack the verified archive and run `install.sh` as your regular user:

```sh
mkdir xs-vX.Y.Z
tar -xzf xs-vX.Y.Z-linux-ARCH.tar.gz -C xs-vX.Y.Z
sh xs-vX.Y.Z/install.sh
~/.local/bin/xs version
```

Then go through [Set it up, and tell your AI](install.md#set-it-up-and-tell-your-ai).

## What install.sh does

`install.sh` puts each version in `~/.local/lib/xs/VERSION/`, points the link
`~/.local/lib/xs/current` at it, and points `~/.local/bin/xs` at
`../lib/xs/current/xs`. Each link is replaced in one step so a working
`xs` stays in place. The documentation pages for the version in use are linked
at `~/.local/lib/xs/docs`.

It refuses to run as root, refuses to replace a `~/.local/bin/xs` that is not
its own link, never touches your settings (`~/.config/xs`) or data
(`~/.local/share/xs`), and never edits shell startup files. If `~/.local/bin`
is not in your `PATH`, it prints the line to add yourself:

```sh
export PATH="$HOME/.local/bin:$PATH"
```

To remove `xs` later, see [Remove](install.md#remove).

## Go back or switch versions

List installed versions:

```sh
ls ~/.local/lib/xs
```

Switch to any installed version (older or newer):

```sh
sh ~/.local/lib/xs/current/install.sh --use vX.Y.Z
~/.local/bin/xs version
```

## Build it from the source

With Go 1.27.5 or later:

```sh
git clone https://github.com/Cy130rg/xs && cd xs
CGO_ENABLED=0 go build -o ~/.local/bin/xs ./cmd/xs
```

Your own build has no signature from us and calls itself `xs dev`. `xs setup`
works the same. The page for your AI is then `docs/for-your-ai.md` in the source
folder; `xs setup` leaves it out of the lines, so add that path yourself.
