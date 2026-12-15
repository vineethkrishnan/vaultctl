# vaultctl Touch ID helper (macOS)

`vaultctl-touchid.app` lets the CLI unlock with a fingerprint instead of the master password. User-facing docs: `docs-site/pages/user-manual/cli.mdx` ("Unlocking with Touch ID").

## Build

```bash
macos/touchid/build.sh [out-dir]   # default: macos/touchid/build
```

Builds a universal (arm64 + x86_64) `vaultctl-touchid.app`, ad-hoc signed. The release workflow runs it on a macOS runner and attaches `vaultctl-touchid_<version>_darwin_universal.zip` to the GitHub release with its `.sha256`, a keyless cosign signature (`.sig`, `.pem`) and, on public repos, a build provenance attestation. CI builds it on every pull request and runs the darwin-only Touch ID tests.

It ships as an app bundle because the Touch ID dialog takes its title and icon from the bundle the process runs from: a bare executable shows its file name and a generic icon. The bundle's `CFBundleName` and `CFBundleDisplayName` are "vaultctl", `LSUIElement` keeps it out of the Dock, and the icon comes from `mobile/assets/icon.png`.

## Protocol

The CLI finds the helper at `<dir of vaultctl>/vaultctl-touchid.app/Contents/MacOS/vaultctl`, falling back to `<dir of vaultctl>/vaultctl-touchid`. It refuses a helper that is not owned by the current user or root, or that is group or world writable. There is deliberately no environment override: whatever runs as the helper receives the stretched key on `vaultctl touchid enable`.

| Command | stdin | stdout | Notes |
|---|---|---|---|
| `available` | - | - | exit 0 when a Secure Enclave and biometry are usable |
| `wrap` | base64 stretched key | JSON envelope | creates a new Secure Enclave key; no fingerprint needed |
| `unwrap <reason>` | JSON envelope | base64 stretched key | shows the Touch ID dialog with `<reason>` |

Exit codes: 2 usage, 3 unavailable, 4 cancelled or not recognised, 5 any other failure (message on stderr). The CLI falls back to the master password on anything but success.

## Cryptography

- `wrap` creates a `SecureEnclave.P256.KeyAgreement` key with `[.privateKeyUsage, .biometryCurrentSet]`, so the private key never leaves the enclave and is only usable after a fingerprint match with the current fingerprint set.
- A fresh ephemeral P-256 key does ECDH with the enclave key's public half; HKDF-SHA256 (salt: ephemeral public key then enclave public key, info `vaultctl touchid wrap v1`) derives a 256-bit key; AES-GCM seals the stretched key.
- The envelope holds the enclave key's opaque handle (`dataRepresentation`, only meaningful to this Mac's enclave), the ephemeral public key and the sealed box. `unwrap` repeats the ECDH from the enclave side, which is what triggers Touch ID.
- No entitlements or keychain access groups are needed; an ad-hoc signature is enough for a Secure Enclave key.

## CLI side

- `vaultctl touchid enable` takes the master password once, checks it opens the vault, calls `wrap`, then calls `unwrap` once to prove a fingerprint gets the key back before saving `touchid.json` (`0600`, next to `session.json`, keyed by user id and server).
- Unlock tries Touch ID first when enrolled. A key that no longer opens the vault (master password changed) deletes the enrollment and falls back to the password.
- Step-up confirmations (export, purge) keep asking for the master password: the server checks an auth hash derived from it, which Touch ID does not hold.

## Not done

- Developer ID signing and notarisation. Ad-hoc signing works because users unzip the release asset themselves; a downloaded, quarantined bundle may need `xattr -d com.apple.quarantine vaultctl-touchid.app` until it is notarised.
- With a Developer ID, the CLI should also check the helper's code signature and team ID before sending it the key; today it relies on file ownership and permissions only.
- Linux (fprintd) and Windows Hello equivalents.
- Driving Touch ID in CI is impossible; the Swift side is checked by hand per release.
