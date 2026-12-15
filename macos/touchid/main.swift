// SPDX-License-Identifier: AGPL-3.0-or-later

import CryptoKit
import Foundation
import LocalAuthentication

struct Envelope: Codable {
    var version: Int
    var secureEnclaveKey: String
    var ephemeralPublicKey: String
    var sealed: String
}

enum Exit: Int32 {
    case usage = 2
    case unavailable = 3
    case authFailed = 4
    case failed = 5
}

let wrapInfo = Data("vaultctl touchid wrap v1".utf8)

func fail(_ message: String, _ code: Exit) -> Never {
    FileHandle.standardError.write(Data((message + "\n").utf8))
    exit(code.rawValue)
}

func readStdinText() -> String {
    String(decoding: FileHandle.standardInput.readDataToEndOfFile(), as: UTF8.self)
        .trimmingCharacters(in: .whitespacesAndNewlines)
}

func wrappingKey(_ shared: SharedSecret, ephemeralPublic: Data, enclavePublic: Data) -> SymmetricKey {
    shared.hkdfDerivedSymmetricKey(
        using: SHA256.self, salt: ephemeralPublic + enclavePublic,
        sharedInfo: wrapInfo, outputByteCount: 32)
}

func isAvailable() -> (Bool, String) {
    guard SecureEnclave.isAvailable else { return (false, "no secure enclave") }
    var error: NSError?
    guard LAContext().canEvaluatePolicy(.deviceOwnerAuthenticationWithBiometrics, error: &error) else {
        return (false, error?.localizedDescription ?? "touch id unavailable")
    }
    return (true, "ok")
}

func wrap() throws {
    guard let secret = Data(base64Encoded: readStdinText()), !secret.isEmpty else {
        fail("stdin must be the base64 secret", .usage)
    }
    var accessError: Unmanaged<CFError>?
    guard let access = SecAccessControlCreateWithFlags(
        nil, kSecAttrAccessibleWhenUnlockedThisDeviceOnly,
        [.privateKeyUsage, .biometryCurrentSet], &accessError)
    else {
        fail("access control: \(String(describing: accessError?.takeRetainedValue()))", .failed)
    }
    let enclaveKey = try SecureEnclave.P256.KeyAgreement.PrivateKey(accessControl: access)
    let ephemeral = P256.KeyAgreement.PrivateKey()
    let shared = try ephemeral.sharedSecretFromKeyAgreement(with: enclaveKey.publicKey)
    let key = wrappingKey(
        shared, ephemeralPublic: ephemeral.publicKey.x963Representation,
        enclavePublic: enclaveKey.publicKey.x963Representation)
    guard let sealed = try AES.GCM.seal(secret, using: key).combined else {
        fail("seal failed", .failed)
    }
    let envelope = Envelope(
        version: 1,
        secureEnclaveKey: enclaveKey.dataRepresentation.base64EncodedString(),
        ephemeralPublicKey: ephemeral.publicKey.x963Representation.base64EncodedString(),
        sealed: sealed.base64EncodedString())
    FileHandle.standardOutput.write(try JSONEncoder().encode(envelope))
}

func unwrap(reason: String) throws {
    let envelope = try JSONDecoder().decode(Envelope.self, from: Data(readStdinText().utf8))
    guard envelope.version == 1,
        let keyData = Data(base64Encoded: envelope.secureEnclaveKey),
        let ephemeralData = Data(base64Encoded: envelope.ephemeralPublicKey),
        let sealedData = Data(base64Encoded: envelope.sealed)
    else {
        fail("malformed envelope", .usage)
    }
    let context = LAContext()
    context.localizedReason = reason
    let enclaveKey: SecureEnclave.P256.KeyAgreement.PrivateKey
    do {
        enclaveKey = try SecureEnclave.P256.KeyAgreement.PrivateKey(
            dataRepresentation: keyData, authenticationContext: context)
    } catch {
        fail("enclave key unusable (fingerprints changed or other device): \(error)", .authFailed)
    }
    let shared: SharedSecret
    do {
        shared = try enclaveKey.sharedSecretFromKeyAgreement(
            with: P256.KeyAgreement.PublicKey(x963Representation: ephemeralData))
    } catch {
        fail("touch id not confirmed: \(error)", .authFailed)
    }
    let key = wrappingKey(
        shared, ephemeralPublic: ephemeralData,
        enclavePublic: enclaveKey.publicKey.x963Representation)
    let secret = try AES.GCM.open(AES.GCM.SealedBox(combined: sealedData), using: key)
    FileHandle.standardOutput.write(Data(secret.base64EncodedString().utf8))
}

let arguments = Array(CommandLine.arguments.dropFirst())
do {
    switch arguments.first {
    case "available":
        let (ok, detail) = isAvailable()
        print(detail)
        exit(ok ? 0 : Exit.unavailable.rawValue)
    case "wrap":
        try wrap()
    case "unwrap":
        try unwrap(reason: arguments.count > 1 ? arguments[1] : "unlock your vault")
    default:
        fail("usage: vaultctl-touchid available | wrap | unwrap [reason]", .usage)
    }
} catch {
    fail("\(error)", .failed)
}
