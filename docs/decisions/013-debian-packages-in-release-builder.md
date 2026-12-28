# 013: Debian Packages in the Release Builder

## Decision

1. `scripts/release` writes `xs_amd64.deb` and `xs_arm64.deb` (no version in
   the name, so the README's install lines never change) alongside the three
   `.tar.gz` archives during the same build, using the exact same compiled
   Linux `xs` binary bytes for each machine. Their checksums follow the three
   archives in `SHA256SUMS`.
2. Each `.deb` is written in pure Go (`scripts/release/deb.go`) as an `ar`
   archive with three members in order:
   - `debian-binary` (`2.0\n`)
   - `control.tar.gz` containing only `./control` (`Package`, `Version`,
     `Architecture`, `Maintainer`, `Installed-Size`, `Section`, `Priority`,
     `Homepage`, `Description`, with no `Depends`)
   - `data.tar.gz` containing `./usr/bin/xs` (`0755`), `./usr/share/xs/README.md`
     and `releaseDocPages` under `./usr/share/xs/docs/` (`0644`), and
     `LICENSE` as `./usr/share/doc/xs/copyright` alongside `NOTICE` and
     `THIRD_PARTY_LICENSES` (`0644`), with an explicit `0755` directory entry
     emitted before every file beneath it.
3. All `ar`, `tar`, and `gzip` headers use deterministic metadata shared with
   `writeArchive`: timestamps at `0`, owner/group `0` (`root`), empty gzip
   name/comment/extra fields, and `OS = 255`.
4. The builder does not call `dpkg-deb`, does not add any packaging library, and
   does not include `install.sh`, unit files, or maintainer scripts (`preinst`,
   `postinst`, `prerm`, `postrm`).

## Why

- Building both `.deb` packages in the same pass as the archives lets a single
  signature on `SHA256SUMS` cover every download and guarantees the packaged
  binary matches the archive binary byte for byte.
- Writing the `ar`, `tar`, and `gzip` layers in pure Go keeps builds repeatable
  across machines without adding dependencies or requiring `dpkg-deb` at build
  time.
- Omitting maintainer scripts avoids running package-supplied code as root
  during install, upgrade, or removal.
