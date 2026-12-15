// SPDX-License-Identifier: AGPL-3.0-or-later

package clientcrypto

import (
	"bytes"
	"encoding/hex"
	"testing"

	domaincrypto "github.com/vineethkrishnan/vaultctl/internal/domain/crypto"
)

func aesKeyWrap(kek, plaintext []byte) (tag [8]byte, ciphertext []byte, err error) {
	blob, err := AESKeyWrap(kek, plaintext)
	if err != nil {
		return tag, nil, err
	}
	copy(tag[:], blob.Tag)
	return tag, blob.Ciphertext, nil
}

func TestAESKeyWrap_RFC3394Vector256(t *testing.T) {
	kek, _ := hex.DecodeString("000102030405060708090A0B0C0D0E0F101112131415161718191A1B1C1D1E1F")
	keyData, _ := hex.DecodeString("00112233445566778899AABBCCDDEEFF000102030405060708090A0B0C0D0E0F")
	want, _ := hex.DecodeString("28C9F404C4B810F4CBCCB35CFB87F8263F5786E2D80ED326CBC7F0E71A99F43BFB988B9B7A02DD21")

	blob, err := AESKeyWrap(kek, keyData)
	if err != nil {
		t.Fatalf("wrap: %v", err)
	}
	got := append(append([]byte(nil), blob.Tag...), blob.Ciphertext...)
	if !bytes.Equal(got, want) {
		t.Fatalf("wrap mismatch\n got %X\nwant %X", got, want)
	}
	if blob.Alg != domaincrypto.AlgAES256KW {
		t.Fatalf("alg = %v, want AES-256-KW", blob.Alg)
	}
	unwrapped, err := AESKeyUnwrap(kek, blob)
	if err != nil || !bytes.Equal(unwrapped, keyData) {
		t.Fatalf("unwrap of the vector failed: %v", err)
	}
}

func TestAESKeyWrap_RejectsBadPlaintextSize(t *testing.T) {
	kek := make([]byte, 32)
	for _, size := range []int{0, 7, 31} {
		if _, err := AESKeyWrap(kek, make([]byte, size)); err != ErrAESKWPlaintextSize {
			t.Fatalf("size %d: err = %v, want ErrAESKWPlaintextSize", size, err)
		}
	}
}

func TestAESKeyUnwrap_RoundTrip(t *testing.T) {
	kek := bytes.Repeat([]byte{0x42}, 32)
	plaintext := bytes.Repeat([]byte{0xDE}, 32) // 32 bytes = a 256-bit key

	tag, ciphertext, err := aesKeyWrap(kek, plaintext)
	if err != nil {
		t.Fatalf("wrap: %v", err)
	}

	blob := domaincrypto.EncryptedBlob{
		Version:    domaincrypto.V1,
		Alg:        domaincrypto.AlgAES256KW,
		Nonce:      nil,
		Ciphertext: ciphertext,
		Tag:        tag[:],
	}

	got, err := AESKeyUnwrap(kek, blob)
	if err != nil {
		t.Fatalf("unwrap: %v", err)
	}
	if !bytes.Equal(got, plaintext) {
		t.Fatalf("unwrap mismatch: got %x, want %x", got, plaintext)
	}
}

func TestAESKeyUnwrap_BadKEK(t *testing.T) {
	kek := bytes.Repeat([]byte{0x42}, 32)
	plaintext := bytes.Repeat([]byte{0xDE}, 32)

	tag, ciphertext, err := aesKeyWrap(kek, plaintext)
	if err != nil {
		t.Fatalf("wrap: %v", err)
	}

	blob := domaincrypto.EncryptedBlob{
		Version:    domaincrypto.V1,
		Alg:        domaincrypto.AlgAES256KW,
		Ciphertext: ciphertext,
		Tag:        tag[:],
	}

	badKEK := bytes.Repeat([]byte{0x00}, 32)
	_, err = AESKeyUnwrap(badKEK, blob)
	if err != ErrAESKWIntegrity {
		t.Fatalf("expected integrity error, got: %v", err)
	}
}

func TestAESKeyUnwrap_InvalidKeySize(t *testing.T) {
	blob := domaincrypto.EncryptedBlob{
		Version:    domaincrypto.V1,
		Alg:        domaincrypto.AlgAES256KW,
		Ciphertext: make([]byte, 16),
		Tag:        make([]byte, 8),
	}
	_, err := AESKeyUnwrap(make([]byte, 16), blob)
	if err != ErrInvalidKeySize {
		t.Fatalf("expected ErrInvalidKeySize, got: %v", err)
	}
}
