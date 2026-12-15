// SPDX-License-Identifier: AGPL-3.0-or-later

package clientcrypto

import (
	"crypto/aes"
	"encoding/binary"
	"errors"

	domaincrypto "github.com/vineethkrishnan/vaultctl/internal/domain/crypto"
)

// ErrAESKWIntegrity is returned when the AES-KW integrity check fails
// (the recovered IV doesn't match the default IV from RFC 3394 §2.2.3.1).
var ErrAESKWIntegrity = errors.New("clientcrypto: AES-KW integrity check failed")

// defaultIV is the default initial value from RFC 3394 §2.2.3.1.
var defaultIV = [8]byte{0xA6, 0xA6, 0xA6, 0xA6, 0xA6, 0xA6, 0xA6, 0xA6}

// ErrAESKWPlaintextSize is returned when the key to wrap is empty or not a
// multiple of the 8-byte AES-KW block.
var ErrAESKWPlaintextSize = errors.New("clientcrypto: AES-KW plaintext must be a non-empty multiple of 8 bytes")

// AESKeyWrap implements the AES Key Wrap algorithm from RFC 3394 / NIST
// SP 800-38F, the inverse of AESKeyUnwrap. It matches the web client's
// aesKeyWrap: the integrity value A goes in Tag, R1..Rn in Ciphertext.
func AESKeyWrap(kek, plaintext []byte) (domaincrypto.EncryptedBlob, error) {
	if len(kek) != 32 {
		return domaincrypto.EncryptedBlob{}, ErrInvalidKeySize
	}
	if len(plaintext) == 0 || len(plaintext)%8 != 0 {
		return domaincrypto.EncryptedBlob{}, ErrAESKWPlaintextSize
	}
	block, err := aes.NewCipher(kek)
	if err != nil {
		return domaincrypto.EncryptedBlob{}, err
	}

	n := len(plaintext) / 8
	a := defaultIV
	r := make([]byte, len(plaintext))
	copy(r, plaintext)

	var buf [16]byte
	for j := 0; j <= 5; j++ {
		for i := 1; i <= n; i++ {
			copy(buf[:8], a[:])
			copy(buf[8:], r[(i-1)*8:i*8])
			block.Encrypt(buf[:], buf[:])
			copy(a[:], buf[:8])

			var tBytes [8]byte
			binary.BigEndian.PutUint64(tBytes[:], uint64(n*j+i))
			for k := 0; k < 8; k++ {
				a[k] ^= tBytes[k]
			}
			copy(r[(i-1)*8:i*8], buf[8:])
		}
	}
	return domaincrypto.EncryptedBlob{
		Version:    domaincrypto.V1,
		Alg:        domaincrypto.AlgAES256KW,
		Ciphertext: r,
		Tag:        a[:],
	}, nil
}

// AESKeyUnwrap implements the AES Key Unwrap algorithm from RFC 3394 / NIST
// SP 800-38F. It expects a 32-byte KEK and an EncryptedBlob with AlgAES256KW.
// The blob's Tag field carries the 8-byte integrity check value (A) and
// Ciphertext carries the wrapped key blocks (R1..Rn).
func AESKeyUnwrap(kek []byte, blob domaincrypto.EncryptedBlob) ([]byte, error) {
	if len(kek) != 32 {
		return nil, ErrInvalidKeySize
	}
	if blob.Alg != domaincrypto.AlgAES256KW {
		return nil, errors.New("clientcrypto: blob is not AES-256-KW")
	}
	if len(blob.Tag) != 8 {
		return nil, errors.New("clientcrypto: AES-KW tag must be 8 bytes")
	}
	if len(blob.Ciphertext) == 0 || len(blob.Ciphertext)%8 != 0 {
		return nil, errors.New("clientcrypto: AES-KW ciphertext must be a multiple of 8 bytes")
	}

	block, err := aes.NewCipher(kek)
	if err != nil {
		return nil, err
	}

	n := len(blob.Ciphertext) / 8

	// Initialize A and R from the blob
	var a [8]byte
	copy(a[:], blob.Tag)

	r := make([]byte, len(blob.Ciphertext))
	copy(r, blob.Ciphertext)

	// Unwrap: for j = 5 downto 0, for i = n downto 1
	var buf [16]byte
	for j := 5; j >= 0; j-- {
		for i := n; i >= 1; i-- {
			// t = n*j + i
			t := uint64(n*j + i)

			// XOR A with t
			copy(buf[:8], a[:])
			tBytes := [8]byte{}
			binary.BigEndian.PutUint64(tBytes[:], t)
			for k := 0; k < 8; k++ {
				buf[k] ^= tBytes[k]
			}

			// Copy R[i] (0-indexed: R[(i-1)*8 : i*8])
			copy(buf[8:], r[(i-1)*8:i*8])

			// AES decrypt
			block.Decrypt(buf[:], buf[:])

			// Split result
			copy(a[:], buf[:8])
			copy(r[(i-1)*8:i*8], buf[8:])
		}
	}

	// Verify integrity
	if a != defaultIV {
		return nil, ErrAESKWIntegrity
	}

	return r, nil
}
