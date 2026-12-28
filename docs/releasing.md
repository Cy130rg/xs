# Releasing (for maintainers)

Release builds never use a signing key stored in the repository, a worker, or
CI. A person signs each release by hand with a hardware key.

1. A maintainer builds the archives, the packages and `SHA256SUMS` from the release tag using the exact
   Go version in `go.mod`:

   ```sh
   go run ./scripts/release -version vX.Y.Z -out ./dist
   ```

2. A second independent build elsewhere from the same tag and Go version must
   produce the exact same `SHA256SUMS` bytes.
3. One maintainer signs `SHA256SUMS` by hand with a hardware key:

   ```sh
   ssh-keygen -Y sign -n xs-release -f KEY SHA256SUMS
   ```

4. Publish the archives, the packages, `SHA256SUMS`, `SHA256SUMS.sig` and `xs-signers` on the
   [release page](https://github.com/Cy130rg/xs/releases).

## When a signing key is lost

Remove the lost key from the file `xs-signers`. Another key still in
`xs-signers` signs a note stating which key was removed and why, so users can
verify the update before trusting future releases.
