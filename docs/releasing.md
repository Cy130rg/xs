# Releasing (for maintainers)

A release build never uses a signing key that is stored in the repository, on a worker or in CI. A person signs each
release by hand with a hardware key.

1. A maintainer builds the archives, the packages and `SHA256SUMS` from the commit to be released, with the exact Go
   version in `go.mod`:

   ```sh
   go run ./scripts/release -version vX.Y.Z -out ./dist
   ```

2. A second, independent build somewhere else, from the same commit and Go version, must produce exactly the same
   bytes in `SHA256SUMS`.
3. One maintainer signs `SHA256SUMS` by hand with a hardware key:

   ```sh
   ssh-keygen -Y sign -n xs-release -f KEY SHA256SUMS
   ```

4. Put the release notes, `SHA256SUMS`, `SHA256SUMS.sig` and `xs-signers` in the message of the tag `vX.Y.Z`. Push
   `main` first, then push the tag on its own.
5. [release.yml](../.github/workflows/release.yml) then checks the signature and builds everything again. It publishes
   the release only if every file matches the signed list and `xs-signers` is the same as in the last release. Nobody
   uploads a file by hand.

## When a signing key is lost

1. On the same day, remove the lost key from the GitHub account, both as its push key and as its sign-in, and from
   every other account that accepts it.
2. Sign the next releases with the other key and leave `xs-signers` as it is. People check with the file from their
   first download, and `release.yml` refuses a changed one. The lost key can only sign with its PIN and a touch.
3. If somebody else may know the PIN too, publish nothing until the key is out of `xs-signers`. Take out that one line
   and change the check in `release.yml` by hand, in one commit. Sign that release with the other key, so that people
   can check it with the file they already have. In the README and in the release text, say which key no longer counts
   and from which day. Also say that everyone must replace their saved `xs-signers`, because the old file still accepts
   the lost key.

A new key goes into `xs-signers` the same way: by hand, in a release signed by a key that was already in the file.
