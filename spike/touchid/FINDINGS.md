# Touch ID unlock for the CLI - spike findings

Date: 2026-12-15. Branch `spike/cli-touch-id` (local only).

## Verdict

It works on macOS and is worth shipping. `vaultctl unlock` and every command that needs the vault keys can be unlocked with a fingerprint instead of the master password, the same way `op` does it. Verified live on an Apple-silicon Mac: the system dialog shows "vaultctl" with the vaultctl shield icon and "vaultctl is trying to unlock your vault.", cancelling falls back cleanly, and a touch unlocks and `vaultctl list` works.

## How it works

- A small Swift helper (`spike/touchid/main.swift`, ~120 lines) owns a Secure Enclave P-256 key-agreement key created with `[.privateKeyUsage, .biometryCurrentSet]`. The private key never leaves the enclave and can only be used after a biometric match.
- `vaultctl touchid enable` asks for the master password once, derives the stretched key as today, and hands it to `helper wrap`. The helper does ECDH between the enclave key and a fresh ephemeral key, HKDF-SHA256 (info `vaultctl touchid wrap v1`), and AES-GCM seals the stretched key. The envelope (ephemeral public key, sealed box, enclave key handle) is stored in `touchid.json` (mode 0600) next to the session file, keyed by user id and server.
- On unlock, `stretchedKeyForUnlock` calls `helper unwrap "unlock your vault"`, which shows the Touch ID dialog, opens the envelope and prints the stretched key to the Go process over a pipe. Go then derives the vault keys exactly as it does from a typed password.
- If the envelope no longer opens the vault (master password changed), the enrollment is deleted and the user is told to run `vaultctl touchid enable` again. `vaultctl touchid disable|status` manage it.
- Helper exit codes: 2 usage, 3 unavailable, 4 declined or not recognised, 5 other failure. Anything but success falls back to the master-password prompt.

## Security notes

- What is stored on disk is useless without this Mac's Secure Enclave and an enrolled finger. Copying `touchid.json` elsewhere gives nothing.
- `.biometryCurrentSet` invalidates the key when fingers are added or removed, so a newly enrolled finger cannot unlock. The fallback is the master password, then re-enable.
- No Apple entitlements or keychain access groups are needed; an ad-hoc signature is enough for the Secure Enclave key. This keeps the helper out of notarisation for now, but see packaging below.
- The stretched key crosses a pipe between two processes of the same user. That is the same exposure as the existing in-memory key and the `VAULTCTL_SESSION_KEY` path; nothing new is written to disk.
- gosec flags the `VAULTCTL_TOUCHID_HELPER` override (running an executable from an env-provided path). The helper must be owned by the user or root and not group/world-writable, which limits it, but for production the override should be removed or restricted to dev builds.

## UX findings

- The dialog takes its title and icon from the app bundle the helper runs from, not from the executable name. A bare binary showed "vaultctl-touchid" with a generic exec icon; packaging it as `vaultctl-touchid.app` (CFBundleName and DisplayName "vaultctl", LSUIElement, icon from `mobile/assets/icon.png`) fixed it. `build.sh` does this.
- The reason text is the helper's argument; "unlock your vault" reads well in the dialog ("vaultctl is trying to unlock your vault.").
- Touch ID needs a GUI session. Over SSH or in a context without a console user it returns "unavailable" and the CLI falls back to the master password, which is the right behaviour.

## What production needs

1. Build the helper on a macOS runner in `release.yml` (goreleaser can't cross-compile Swift) for arm64 and amd64, or as a universal binary, and sign it. Ad-hoc works for the enclave key; Developer ID signing plus notarisation avoids Gatekeeper prompts when it is downloaded rather than built locally.
2. Ship it next to the binary: in the darwin release archives as `vaultctl-touchid.app`, and in the Homebrew formula/cask once there is one. The CLI already looks for `<bin dir>/vaultctl-touchid.app/Contents/MacOS/vaultctl` then `<bin dir>/vaultctl-touchid`.
3. Drop or gate the `VAULTCTL_TOUCHID_HELPER` override (gosec finding above).
4. Docs: a short "Unlock with Touch ID" section in the CLI docs, including what invalidates the enrollment (master password change, fingerprint set change).
5. Tests: the Go side is testable with a fake helper script (exit codes 0/3/4/5, stale envelope removed). The Swift side needs a manual check per release; there is no way to drive Touch ID in CI.

## Open decisions

- Should step-up confirmations (export, purge, Update now style actions) accept Touch ID, or keep requiring the master password? The spike only covers unlock. Recommendation: keep the master password for step-up; it is the deliberate "are you sure" moment and the server verifies it.
- Should `touchid enable` be offered automatically after the first successful `vaultctl unlock` on a Mac with Touch ID? Recommendation: one-line hint, not an automatic prompt.
- Linux and Windows equivalents (fprintd, Windows Hello) are separate work and not covered here.
