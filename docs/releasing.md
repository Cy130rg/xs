# Releasing (for maintainers)

Release builds never use a signing key stored in the repository, a worker, or
CI. A person signs each release by hand with a hardware key.

1. A maintainer builds the archives, the packages and `SHA256SUMS` from the
   commit to be released, with the exact Go version in `go.mod`:

   ```sh
   go run ./scripts/release -version vX.Y.Z -out ./dist
   ```

2. A second independent build elsewhere from the same commit and Go version must
   produce the exact same `SHA256SUMS` bytes.
3. One maintainer signs `SHA256SUMS` by hand with a hardware key:

   ```sh
   ssh-keygen -Y sign -n xs-release -f KEY SHA256SUMS
   ```

4. The message of the tag `vX.Y.Z` holds the release notes, `SHA256SUMS`,
   `SHA256SUMS.sig` and `xs-signers`. Push `main` first, then the tag in a push
   of its own.
5. [release.yml](../.github/workflows/release.yml) then checks the signature,
   builds everything again, and publishes the release only if every file matches
   the signed list and `xs-signers` is the same as in the last release. Nobody
   uploads a file by hand.

## When a signing key is lost

1. The same day, remove the lost key from the GitHub account, both its push key
   and its sign-in, and from every other account that accepts it.
2. Sign the next releases with the other key and leave `xs-signers` as it is.
   People check with the file from their first download, and `release.yml`
   refuses a changed one. The lost key signs only with its PIN and a touch.
3. If somebody else may know the PIN too, publish nothing until the key is out
   of `xs-signers`. Take out that one line and change the check in `release.yml`
   by hand, in one commit. Sign that release with the other key, so that people
   can check it with the file they already have. Say in the README and in the
   release text which key no longer counts, from which day, and that everyone
   must replace their saved `xs-signers`: the old file still accepts the lost
   key.

A new key goes into `xs-signers` the same way: by hand, in a release signed by a
key that was already in the file.
